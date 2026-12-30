// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	sseRingCapacity               = 4096
	maxSSEEventBytes              = 128 << 10 // 128 KiB per-event cap for SSE ring and broadcast
	maxSSERingBytes               = 16 << 20  // 16 MiB total byte budget across replay ring (Raw + cached redacted)
	sseRetryMs                    = 3000
	defaultSSEHeartbeatInterval   = 15 * time.Second
	maxSSEHeartbeatVerifyFailures = 3
)

var compactInitialSyncData = json.RawMessage(`{"reason":"initial_sync"}`)

type sseRecord struct {
	ID             uint64
	Type           string
	Raw            []byte
	hub            *sseHub
	inRing         bool // guarded by hub.mu
	accountedBytes int  // guarded by hub.mu
	redactOnce     sync.Once
	redactedRaw    []byte
	opRedactOnce   sync.Once
	opRedactedRaw  []byte
	Perfdata       bool
}

func extraRedactedBytes(raw, redacted []byte) int {
	if len(redacted) == 0 {
		return 0
	}
	if len(raw) > 0 && &redacted[0] == &raw[0] {
		return 0
	}
	if len(redactedStreamEnvelope) > 0 && &redacted[0] == &redactedStreamEnvelope[0] {
		return 0
	}
	return len(redacted)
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

	mu              sync.Mutex
	ring            []*sseRecord
	ringHead        int // next write index in ring
	ringCount       int // number of valid elements in ring (<= sseRingCapacity)
	ringBytes       int // total Raw + cached redacted bytes currently held in ring
	maxRingBytes    int // byte budget across ring (defaults to maxSSERingBytes)
	nextID          uint64
	gapEpoch        uint64
	gapSeq          uint64
	hasGap          bool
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
		maxGlobal = defaultMaxSSEGlobal
	}
	instID, err := randomURLToken(8)
	if err != nil {
		instID = strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return &sseHub{
		instanceID:   instID,
		events:       events,
		maxPerUser:   maxPerUser,
		maxGlobal:    maxGlobal,
		ring:         make([]*sseRecord, sseRingCapacity),
		maxRingBytes: maxSSERingBytes,
		clients:      make(map[*sseClient]struct{}),
		byUser:       make(map[string]int),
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
	id := h.nextID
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
		h.hasGap = true
		h.gapEpoch++
		h.gapSeq = h.nextID
	}
	toClose := h.drainAndCloseClientsLocked()
	h.mu.Unlock()

	for _, cli := range toClose {
		cli.closeDone()
	}
}

func (h *sseHub) formatEventID(seq uint64) string {
	return h.instanceID + ":" + strconv.FormatUint(seq, 10)
}

func parseSSEEventID(raw string) (instance string, seq uint64, ok bool) {
	raw = strings.TrimSpace(raw)
	inst, seqStr, found := strings.Cut(raw, ":")
	if !found || inst == "" || seqStr == "" {
		return "", 0, false
	}
	parsed, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		return "", 0, false
	}
	return inst, parsed, true
}

func isPerfdataEvent(evType string) bool {
	lt := strings.ToLower(strings.TrimSpace(evType))
	return lt == "perfdata" || strings.HasPrefix(lt, "perfdata_") || strings.HasPrefix(lt, "perfdata.")
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func compactOversizedSSEEvent(ev domain.StreamEvent) (domain.StreamEvent, []byte, error) {
	origType := truncateUTF8Bytes(ev.Type, 64)
	source := truncateUTF8Bytes(ev.Source, 128)
	compactData, err := json.Marshal(struct {
		OriginalType string `json:"original_type,omitempty"`
		Reason       string `json:"reason"`
		Truncated    bool   `json:"truncated"`
	}{
		OriginalType: origType,
		Reason:       "oversized_event",
		Truncated:    true,
	})
	if err != nil {
		return domain.StreamEvent{}, nil, err
	}
	compactEv := domain.StreamEvent{
		Type:      "resync_object",
		Source:    source,
		Timestamp: ev.Timestamp,
		Data:      compactData,
	}
	raw, err := json.Marshal(compactEv)
	return compactEv, raw, err
}

func marshalBoundedSSEEvent(ev domain.StreamEvent) (domain.StreamEvent, []byte, error) {
	if ev.Type == string(domain.BrokInitialSync) {
		compactEv := domain.StreamEvent{
			Type:      string(domain.BrokInitialSync),
			Source:    truncateUTF8Bytes(ev.Source, 128),
			Timestamp: ev.Timestamp,
			Data:      compactInitialSyncData,
		}
		raw, err := json.Marshal(compactEv)
		return compactEv, raw, err
	}
	if len(ev.Data) > maxSSEEventBytes {
		return compactOversizedSSEEvent(ev)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return domain.StreamEvent{}, nil, err
	}
	if len(raw) > maxSSEEventBytes {
		return compactOversizedSSEEvent(ev)
	}
	return ev, raw, nil
}

func (h *sseHub) evictOldestLocked() {
	if h.ringCount <= 0 {
		return
	}
	oldestIdx := (h.ringHead - h.ringCount + sseRingCapacity) % sseRingCapacity
	if old := h.ring[oldestIdx]; old != nil {
		h.ringBytes -= old.accountedBytes
		old.inRing = false
		old.accountedBytes = 0
		h.ring[oldestIdx] = nil
	}
	h.ringCount--
	if h.ringBytes < 0 || h.ringCount == 0 {
		h.ringBytes = 0
	}
}

func (h *sseHub) evictOverBudgetLocked() {
	budget := h.maxRingBytes
	if budget <= 0 {
		budget = maxSSERingBytes
	}
	for h.ringCount > 0 && h.ringBytes > budget {
		h.evictOldestLocked()
	}
}

func (h *sseHub) accountRedactedBytes(rec *sseRecord, delta int) {
	if delta <= 0 {
		return
	}
	h.mu.Lock()
	if rec.inRing {
		rec.accountedBytes += delta
		h.ringBytes += delta
		h.evictOverBudgetLocked()
	}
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
	ev, raw, err := marshalBoundedSSEEvent(ev)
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
			Perfdata: true,
		}
	} else {
		h.nextID++
		rec = &sseRecord{
			ID:             h.nextID,
			Type:           ev.Type,
			Raw:            raw,
			hub:            h,
			inRing:         true,
			accountedBytes: len(raw),
		}
		if h.ringCount == sseRingCapacity {
			h.evictOldestLocked()
		}
		h.ring[h.ringHead] = rec
		h.ringHead = (h.ringHead + 1) % sseRingCapacity
		h.ringCount++
		h.ringBytes += rec.accountedBytes
		h.evictOverBudgetLocked()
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

	latestID = h.nextID
	if inst != h.instanceID {
		return nil, true, "instance_mismatch", 0, latestID
	}
	if h.ringCount == 0 {
		if lastID > latestID {
			return nil, true, "sequence_reset", 0, latestID
		}
		if h.hasGap && lastID <= h.gapSeq {
			return nil, true, "subscription_gap", 0, latestID
		}
		if latestID > 0 && lastID < latestID {
			return nil, true, "buffer_overflow", 0, latestID
		}
		return nil, false, "", 0, latestID
	}

	oldestIdx := (h.ringHead - h.ringCount + sseRingCapacity) % sseRingCapacity
	oldestID = h.ring[oldestIdx].ID

	if lastID > latestID {
		return nil, true, "sequence_reset", oldestID, latestID
	}
	if oldestID > 0 && lastID < oldestID-1 {
		return nil, true, "buffer_overflow", oldestID, latestID
	}
	if h.hasGap && lastID <= h.gapSeq {
		return nil, true, "subscription_gap", oldestID, latestID
	}

	for i := 0; i < h.ringCount; i++ {
		rec := h.ring[(oldestIdx+i)%sseRingCapacity]
		if rec.ID <= lastID {
			continue
		}
		items = append(items, rec)
	}
	return items, false, "", oldestID, latestID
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
	isAdmin := isAdminRole(role)
	isOperator := isOperatorRole(role)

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

	rc := http.NewResponseController(w)
	writeFrame := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	writeRecordNoFlush := func(rec *sseRecord) bool {
		var payload []byte
		switch {
		case isAdmin:
			payload = rec.Raw
		case isOperator:
			payload = rec.OperatorRedactedRaw()
		default:
			payload = rec.RedactedRaw()
		}
		if rec.Perfdata || rec.ID == 0 {
			// Omit id: on unbuffered live perfdata so the browser's Last-Event-ID
			// stays pinned to the latest replayable state event.
			_, err := fmt.Fprintf(w, "event: update\ndata: %s\n\n", payload)
			return err == nil
		}
		_, err := fmt.Fprintf(w, "id: %s\nevent: update\ndata: %s\n\n", s.sseHub.formatEventID(rec.ID), payload)
		return err == nil
	}
	emitRecord := func(rec *sseRecord) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if !writeRecordNoFlush(rec) {
			return false
		}
		flusher.Flush()
		return true
	}

	// Send retry hint and immediate connected frame so clients transition to LIVE right away.
	if !writeFrame("retry: %d\nevent: connected\ndata: {\"status\":\"live\"}\n\n", sseRetryMs) {
		return
	}

	// Honor Last-Event-ID replay (or emit event: resync on overflow/gap/instance mismatch/invalid ID).
	lastIDHeader := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if lastIDHeader == "" {
		lastIDHeader = strings.TrimSpace(q.Get("last_event_id"))
	}
	var lastEmitted uint64
	if lastIDHeader != "" {
		replayed, needResync, reason, oldestID, latestID := s.sseHub.Replay(lastIDHeader)
		if needResync {
			if !writeFrame("event: resync\ndata: {\"reason\":%q,\"oldest_id\":%d,\"latest_id\":%d}\n\n", reason, oldestID, latestID) {
				return
			}
		} else {
			for _, rec := range replayed {
				if !emitRecord(rec) {
					return
				}
				lastEmitted = rec.ID
			}
		}
	}

	// Terminate the SSE stream cleanly when the user's JWT expires.
	var expCh <-chan time.Time
	var expTimer *time.Timer
	if !sessionExp.IsZero() {
		remaining := time.Until(sessionExp)
		if remaining <= 0 {
			_ = writeFrame("event: session_expired\ndata: {\"reason\":\"token_expired\"}\n\n")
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

	emitSlowConsumerResync := func() bool {
		cli.needsResync.Store(false)
		select {
		case <-cli.resyncCh:
		default:
		}
	drainLoop:
		for range cap(cli.ch) {
			select {
			case <-cli.ch:
			default:
				break drainLoop
			}
		}
		return writeFrame("event: resync\ndata: {\"reason\":\"slow_consumer\",\"latest_id\":%d}\n\n", s.sseHub.LatestID())
	}

	consecutiveVerifyFailures := 0
	for {
		if cli.needsResync.Load() && !emitSlowConsumerResync() {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-cli.done:
			return
		case <-expCh:
			_ = writeFrame("event: session_expired\ndata: {\"reason\":\"token_expired\"}\n\n")
			return
		case <-cli.resyncCh:
			if !emitSlowConsumerResync() {
				return
			}
		case <-heartbeat.C:
			if claims != nil {
				if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
					if errors.Is(err, errTokenRevoked) {
						_ = writeFrame("event: session_expired\ndata: {\"reason\":\"token_revoked\"}\n\n")
						return
					}
					consecutiveVerifyFailures++
					s.logger.Warn("SSE heartbeat token version check failed",
						"request_id", RequestIDFromContext(r.Context()),
						"consecutive_failures", consecutiveVerifyFailures,
						"err", err,
					)
					if consecutiveVerifyFailures >= maxSSEHeartbeatVerifyFailures {
						_ = writeFrame("event: session_expired\ndata: {\"reason\":\"auth_verification_unavailable\"}\n\n")
						return
					}
				} else {
					consecutiveVerifyFailures = 0
				}
			}
			if !writeFrame(": ping\n\n") {
				return
			}
		case rec := <-cli.ch:
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			wrote := false
			if rec.Perfdata || rec.ID > lastEmitted {
				if !writeRecordNoFlush(rec) {
					return
				}
				if !rec.Perfdata {
					lastEmitted = rec.ID
				}
				wrote = true
			}
			for range 31 {
				select {
				case next := <-cli.ch:
					if !next.Perfdata && next.ID <= lastEmitted {
						continue
					}
					if !writeRecordNoFlush(next) {
						return
					}
					if !next.Perfdata {
						lastEmitted = next.ID
					}
					wrote = true
				default:
					goto flushBatch
				}
			}
		flushBatch:
			if wrote {
				flusher.Flush()
			}
		}
	}
}
