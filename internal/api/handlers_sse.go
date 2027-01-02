// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/memlimit"
)

const (
	sseRetryMs                    = 3000
	defaultSSEHeartbeatInterval   = 15 * time.Second
	maxSSEHeartbeatVerifyFailures = 3
)

type sseRecord struct {
	ID             uint64
	Type           string
	Raw            []byte
	target         sseEventTarget
	hub            *sseHub
	inRing         bool // guarded by hub.mu
	accountedBytes int  // guarded by hub.mu
	redactOnce     sync.Once
	redactedRaw    []byte
	opRedactOnce   sync.Once
	opRedactedRaw  []byte
	Perfdata       bool
}

func (r *sseRecord) RedactedRaw() []byte {
	r.redactOnce.Do(func() {
		r.redactedRaw = redactStreamEventJSON(r.Raw)
		if r.hub != nil {
			r.hub.accountRedactedBytes(r, extraRedactedBytes(r.Raw, r.redactedRaw))
		}
	})
	return r.redactedRaw
}

func (r *sseRecord) OperatorRedactedRaw() []byte {
	r.opRedactOnce.Do(func() {
		r.opRedactedRaw = redactStreamEventJSONForOperator(r.Raw)
		if r.hub != nil {
			r.hub.accountRedactedBytes(r, extraRedactedBytes(r.Raw, r.opRedactedRaw))
		}
	})
	return r.opRedactedRaw
}

type sseClient struct {
	ch              chan *sseRecord
	resyncCh        chan struct{}
	done            chan struct{}
	doneOnce        sync.Once
	needsResync     atomic.Bool
	includePerfdata bool
	username        string
	role            string
}

func (c *sseClient) closeDone() {
	c.doneOnce.Do(func() {
		close(c.done)
	})
}

type sseHub struct {
	instanceID string
	events     EventSubscriber
	maxPerUser int
	maxGlobal  int

	mu sync.Mutex
	sseRing
	closed          bool
	clients         map[*sseClient]struct{}
	byUser          map[string]int
	perfdataClients atomic.Int32
	upstreamCancel  func()
	droppedClients  atomic.Int64
}

func newSSEHub(events EventSubscriber, maxPerUser, maxGlobal int) *sseHub {
	if maxPerUser <= 0 {
		maxPerUser = defaultMaxSSEPerUser
	}
	if maxGlobal <= 0 {
		maxGlobal = memlimit.Scale(defaultMaxSSEGlobal)
	}
	instID, err := randomURLToken(8)
	if err != nil {
		instID = strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return &sseHub{
		instanceID: instID,
		events:     events,
		maxPerUser: maxPerUser,
		maxGlobal:  maxGlobal,
		sseRing:    newSSERing(sseRingCapacity, maxSSERingBytes),
		clients:    make(map[*sseClient]struct{}),
		byUser:     make(map[string]int),
	}
}

func (h *sseHub) InstanceID() string {
	return h.instanceID
}

func (h *sseHub) ActiveClients() int {
	h.mu.Lock()
	n := len(h.clients)
	h.mu.Unlock()
	return n
}

func (h *sseHub) DroppedClients() int64 {
	return h.droppedClients.Load()
}

func (h *sseHub) LatestID() uint64 {
	h.mu.Lock()
	id := h.latestID()
	h.mu.Unlock()
	return id
}

func (h *sseHub) drainAndCloseClientsLocked() []*sseClient {
	toClose := make([]*sseClient, 0, len(h.clients))
	for cli := range h.clients {
		toClose = append(toClose, cli)
		delete(h.clients, cli)
	}
	clear(h.byUser)
	h.perfdataClients.Store(0)
	return toClose
}

// Close cancels the upstream Broker subscription and closes all connected SSE clients.
func (h *sseHub) Close() {
	h.mu.Lock()
	h.closed = true
	cancelUpstream := h.upstreamCancel
	h.upstreamCancel = nil
	toClose := h.drainAndCloseClientsLocked()
	h.mu.Unlock()

	for _, cli := range toClose {
		cli.closeDone()
	}
	if cancelUpstream != nil {
		cancelUpstream()
	}
}

func (h *sseHub) onUpstreamClosed() {
	h.mu.Lock()
	h.upstreamCancel = nil
	if len(h.clients) > 0 || !h.closed {
		h.markGap()
	}
	toClose := h.drainAndCloseClientsLocked()
	h.mu.Unlock()

	for _, cli := range toClose {
		cli.closeDone()
	}
}

func (h *sseHub) formatEventID(seq uint64) string {
	return formatSSEEventID(h.instanceID, seq)
}

func (h *sseHub) accountRedactedBytes(rec *sseRecord, delta int) {
	if delta <= 0 {
		return
	}
	h.mu.Lock()
	h.accountExtraBytes(rec, delta)
	h.mu.Unlock()
}

// Record stores non-perfdata events into the bounded replay ring buffer with a monotonic ID,
// and broadcasts to all active SSE clients without blocking. Viewer redaction is computed
// lazily at most once per record when consumed by a viewer. Slow clients whose buffers
// overflow are marked for resync.
func (h *sseHub) Record(ev domain.StreamEvent) uint64 {
	perf := isPerfdataEvent(ev.Type)
	if perf && h.perfdataClients.Load() == 0 {
		return 0
	}
	ev, raw, target, err := prepareSSEEvent(ev)
	if err != nil {
		return 0
	}

	h.mu.Lock()
	var rec *sseRecord
	if perf {
		// Exclude high-volume perfdata from the 4096-entry state replay ring so
		// perfdata floods never evict state events or advance state event IDs.
		rec = &sseRecord{
			Type:     ev.Type,
			Raw:      raw,
			target:   target,
			Perfdata: true,
		}
	} else {
		rec = &sseRecord{
			Type:   ev.Type,
			Raw:    raw,
			target: target,
			hub:    h,
		}
		h.record(rec)
	}
	for cli := range h.clients {
		if perf && !cli.includePerfdata {
			continue
		}
		select {
		case cli.ch <- rec:
		default:
			h.droppedClients.Add(1)
			cli.needsResync.Store(true)
			select {
			case cli.resyncCh <- struct{}{}:
			default:
			}
		}
	}
	h.mu.Unlock()
	return rec.ID
}

// Replay returns buffered non-perfdata events strictly after lastEventID (`<instanceID>:<seq>`).
// If lastEventID is malformed, belongs to a different Broker instance, precedes a
// zero-client subscription gap, falls before the oldest retained ID (ring overflow),
// or is ahead of latestID (sequence reset), needResync is true along with the reason.
func (h *sseHub) Replay(lastEventID string) (items []*sseRecord, needResync bool, reason string, oldestID, latestID uint64) {
	inst, lastID, ok := parseSSEEventID(lastEventID)
	if !ok {
		return nil, true, "invalid_last_event_id", 0, 0
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if inst != h.instanceID {
		return nil, true, "instance_mismatch", 0, h.latestID()
	}
	return h.replayAfter(lastID)
}

func (h *sseHub) Subscribe(username string, includePerfdata bool) (*sseClient, func(), string) {
	return h.SubscribeWithRole(username, "", includePerfdata)
}

func (h *sseHub) SubscribeWithRole(username, role string, includePerfdata bool) (*sseClient, func(), string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return nil, nil, "SSE hub is shutting down"
	}
	if len(h.clients) >= h.maxGlobal {
		return nil, nil, "global SSE connection limit reached"
	}
	if h.byUser[username] >= h.maxPerUser {
		return nil, nil, "per-user SSE connection limit reached"
	}

	cli := &sseClient{
		ch:              make(chan *sseRecord, 256),
		resyncCh:        make(chan struct{}, 1),
		done:            make(chan struct{}),
		includePerfdata: includePerfdata,
		username:        username,
		role:            role,
	}
	h.clients[cli] = struct{}{}
	h.byUser[username]++
	if includePerfdata {
		h.perfdataClients.Add(1)
	}

	// Lazily start a single shared upstream broker subscription and keep it alive
	// across brief zero-client windows (e.g., single user pressing F5) until Close().
	if h.events != nil && h.upstreamCancel == nil {
		ch, cancel := h.events.Subscribe()
		h.upstreamCancel = cancel
		go func() {
			for ev := range ch {
				h.Record(ev)
			}
			h.onUpstreamClosed()
		}()
	}

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			h.mu.Lock()
			if _, ok := h.clients[cli]; ok {
				delete(h.clients, cli)
				if cli.includePerfdata {
					h.perfdataClients.Add(-1)
				}
				if h.byUser[cli.username] <= 1 {
					delete(h.byUser, cli.username)
				} else {
					h.byUser[cli.username]--
				}
			}
			h.mu.Unlock()
			cli.closeDone()
		})
	}
	return cli, unsubscribe, ""
}

type sseStreamSession struct {
	server                    *Server
	w                         http.ResponseWriter
	r                         *http.Request
	rc                        *http.ResponseController
	flusher                   http.Flusher
	cli                       *sseClient
	claims                    *Claims
	scope                     *catalog.Scope
	isAdmin                   bool
	isOperator                bool
	lastEmitted               uint64
	consecutiveVerifyFailures int
}

func (sess *sseStreamSession) writeFrame(format string, args ...any) bool {
	_ = sess.rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := fmt.Fprintf(sess.w, format, args...); err != nil { // #nosec G705 -- text/event-stream SSE frame (non-HTML) with constant/quoted fields
		return false
	}
	sess.flusher.Flush()
	return true
}

func (sess *sseStreamSession) writeRecordNoFlush(rec *sseRecord) bool {
	var payload []byte
	switch {
	case sess.isAdmin:
		payload = rec.Raw
	case sess.isOperator:
		payload = rec.OperatorRedactedRaw()
	default:
		payload = rec.RedactedRaw()
	}
	if rec.Perfdata || rec.ID == 0 {
		// Omit id: on unbuffered live perfdata so the browser's Last-Event-ID
		// stays pinned to the latest replayable state event.
		_, err := fmt.Fprintf(sess.w, "event: update\ndata: %s\n\n", payload) // #nosec G705 -- text/event-stream SSE frame (non-HTML) with JSON-encoded payload
		return err == nil
	}
	_, err := fmt.Fprintf(sess.w, "id: %s\nevent: update\ndata: %s\n\n", sess.server.sseHub.formatEventID(rec.ID), payload) // #nosec G705 -- text/event-stream SSE frame (non-HTML) with JSON-encoded payload
	return err == nil
}

func (sess *sseStreamSession) emitRecord(rec *sseRecord) bool {
	_ = sess.rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if !sess.writeRecordNoFlush(rec) {
		return false
	}
	sess.flusher.Flush()
	return true
}

// emitPending writes a single queued SSE record if it has not already been
// emitted and falls within the caller's contact scope, updating lastEmitted.
func (sess *sseStreamSession) emitPending(rec *sseRecord) (wrote, ok bool) {
	if !rec.Perfdata && rec.ID <= sess.lastEmitted {
		return false, true
	}
	if eventInScope(sess.scope, rec.target) {
		if !sess.writeRecordNoFlush(rec) {
			return false, false
		}
		wrote = true
	}
	if !rec.Perfdata {
		sess.lastEmitted = rec.ID
	}
	return wrote, true
}

func (sess *sseStreamSession) emitBatch(first *sseRecord) bool {
	_ = sess.rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	wrote, ok := sess.emitPending(first)
	if !ok {
		return false
	}
drainBatch:
	for range 31 {
		select {
		case next := <-sess.cli.ch:
			w, ok := sess.emitPending(next)
			if !ok {
				return false
			}
			wrote = wrote || w
		default:
			break drainBatch
		}
	}
	if wrote {
		sess.flusher.Flush()
	}
	return true
}

func (sess *sseStreamSession) replaySince(lastIDHeader string) bool {
	if lastIDHeader == "" {
		return true
	}
	replayed, needResync, reason, oldestID, latestID := sess.server.sseHub.Replay(lastIDHeader)
	if needResync {
		return sess.writeFrame("event: resync\ndata: {\"reason\":%q,\"oldest_id\":%d,\"latest_id\":%d}\n\n", reason, oldestID, latestID)
	}
	for _, rec := range replayed {
		if !eventInScope(sess.scope, rec.target) {
			sess.lastEmitted = rec.ID
			continue
		}
		if !sess.emitRecord(rec) {
			return false
		}
		sess.lastEmitted = rec.ID
	}
	return true
}

func (sess *sseStreamSession) emitSlowConsumerResync() bool {
	sess.cli.needsResync.Store(false)
	select {
	case <-sess.cli.resyncCh:
	default:
	}
drainLoop:
	for range cap(sess.cli.ch) {
		select {
		case <-sess.cli.ch:
		default:
			break drainLoop
		}
	}
	return sess.writeFrame("event: resync\ndata: {\"reason\":\"slow_consumer\",\"latest_id\":%d}\n\n", sess.server.sseHub.LatestID())
}

func (sess *sseStreamSession) handleHeartbeat(ctx context.Context) bool {
	if sess.claims != nil {
		err := sess.server.verifyTokenVersion(ctx, sess.claims)
		if err == nil {
			// The contact of the user or the configuration may have changed.
			sess.scope, err = sess.server.refreshScope(ctx, sess.claims, sess.scope)
		}
		if err != nil {
			if errors.Is(err, errTokenRevoked) {
				_ = sess.writeFrame("event: session_expired\ndata: {\"reason\":\"token_revoked\"}\n\n")
				return false
			}
			sess.consecutiveVerifyFailures++
			sess.server.logger.Warn("SSE heartbeat token version check failed",
				"request_id", RequestIDFromContext(ctx),
				"consecutive_failures", sess.consecutiveVerifyFailures,
				"err", err,
			)
			if sess.consecutiveVerifyFailures >= maxSSEHeartbeatVerifyFailures {
				_ = sess.writeFrame("event: session_expired\ndata: {\"reason\":\"auth_verification_unavailable\"}\n\n")
				return false
			}
		} else {
			sess.consecutiveVerifyFailures = 0
		}
	}
	// A named event, because a page cannot see a comment: without it, a proxy that keeps the
	// connection open after this Broker died leaves the page LIVE on old states.
	return sess.writeFrame(": ping\nevent: heartbeat\ndata: {}\n\n")
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeProblemReq(w, r, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}

	claims := currentClaims(r)
	username := ""
	role := "viewer"
	var sessionExp time.Time
	if claims != nil {
		username = claims.Username
		if claims.Role != "" {
			role = claims.Role
		}
		if claims.Exp > 0 {
			sessionExp = time.Unix(claims.Exp, 0).UTC()
		}
	}

	scope, sErr := s.resolveScope(r.Context(), claims)
	if sErr != nil {
		s.writeBadGatewayError(w, r, "failed to resolve contact visibility scope", sErr)
		return
	}

	q := r.URL.Query()
	incPerf := strings.ToLower(strings.TrimSpace(q.Get("include_perfdata")))
	includePerfdata := incPerf == "true" || incPerf == "1"

	cli, unsubscribe, limitErr := s.sseHub.SubscribeWithRole(username, role, includePerfdata)
	if limitErr != "" {
		w.Header().Set("Retry-After", "5")
		writeProblemReq(w, r, http.StatusTooManyRequests, "sse_limit_exceeded", limitErr)
		return
	}
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	sess := &sseStreamSession{
		server:     s,
		w:          w,
		r:          r,
		rc:         http.NewResponseController(w),
		flusher:    flusher,
		cli:        cli,
		claims:     claims,
		scope:      scope,
		isAdmin:    isAdminRole(role),
		isOperator: isOperatorRole(role),
	}

	// Send retry hint and immediate connected frame so clients transition to LIVE right away.
	if !sess.writeFrame("retry: %d\nevent: connected\ndata: {\"status\":\"live\"}\n\n", sseRetryMs) {
		return
	}

	// Honor Last-Event-ID replay (or emit event: resync on overflow/gap/instance mismatch/invalid ID).
	lastIDHeader := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if lastIDHeader == "" {
		lastIDHeader = strings.TrimSpace(q.Get("last_event_id"))
	}
	if !sess.replaySince(lastIDHeader) {
		return
	}

	// Terminate the SSE stream cleanly when the user's JWT expires.
	var expCh <-chan time.Time
	var expTimer *time.Timer
	if !sessionExp.IsZero() {
		remaining := time.Until(sessionExp)
		if remaining <= 0 {
			_ = sess.writeFrame("event: session_expired\ndata: {\"reason\":\"token_expired\"}\n\n")
			return
		}
		expTimer = time.NewTimer(remaining)
		defer expTimer.Stop()
		expCh = expTimer.C
	}

	hbInterval := s.sseHeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = defaultSSEHeartbeatInterval
	}
	heartbeat := time.NewTicker(hbInterval)
	defer heartbeat.Stop()

	for {
		if cli.needsResync.Load() && !sess.emitSlowConsumerResync() {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-cli.done:
			return
		case <-expCh:
			_ = sess.writeFrame("event: session_expired\ndata: {\"reason\":\"token_expired\"}\n\n")
			return
		case <-cli.resyncCh:
			if !sess.emitSlowConsumerResync() {
				return
			}
		case <-heartbeat.C:
			if !sess.handleHeartbeat(r.Context()) {
				return
			}
		case rec := <-cli.ch:
			if !sess.emitBatch(rec) {
				return
			}
		}
	}
}
