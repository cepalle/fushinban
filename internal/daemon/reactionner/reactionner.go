// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	actionBatchMaxSize   = 32
	actionBatchFlushTime = 50 * time.Millisecond
	actionQueueCapacity  = 256
	defaultDrainTimeout  = 5 * time.Second
	submitRPCTimeout     = 10 * time.Second
)

type argsNotifier interface {
	SendArgs(ctx context.Context, argv []string, req domain.NotificationRequest) domain.NotificationResult
}

// Options configures a Reactionner daemon.
type Options struct {
	Name         string
	Realm        string
	Address      string
	Port         int
	Token        string
	TLS          rpc.TLSConfig
	AuthOptions  rpc.AuthOptions
	Version      string
	Workers      int
	DrainTimeout time.Duration
	Notifier     plugins.Notifier
	Clock        clock.Clock
	Logger       *slog.Logger
}

// Daemon implements the Shinken Reactionner role: leases notification actions
// and event handlers concurrently from active Schedulers, dispatches them across
// a bounded worker pool, and returns results via per-scheduler independent flush queues.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	notifier  plugins.Notifier
	client    *rpc.Client
	startedAt time.Time

	mu          sync.RWMutex
	active      bool
	configHash  string
	schedulers  []rpc.PeerEndpoint
	leaderEpoch atomic.Int64
	flusher     atomic.Pointer[schedulerActionHub]

	pollCursor atomic.Uint64
	sent       atomic.Int64
	errors     atomic.Int64
}

func New(opts Options) (*Daemon, error) {
	if opts.Clock == nil {
		opts.Clock = clock.RealClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Realm == "" {
		opts.Realm = "All"
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	if opts.Workers <= 0 {
		opts.Workers = 16
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = defaultDrainTimeout
	}
	if opts.Notifier == nil {
		opts.Notifier = plugins.NewMultiNotifier(opts.Logger)
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "reactionner")

	// Fail closed when TLS is configured but cannot be initialized.
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:   opts.Token,
		Timeout: 10 * time.Second,
		TLS:     opts.TLS,
		Role:    string(domain.RoleReactionner),
	})
	if err != nil {
		return nil, fmt.Errorf("reactionner rpc tls client: %w", err)
	}

	return &Daemon{
		opts:      opts,
		clk:       opts.Clock,
		logger:    logger,
		notifier:  opts.Notifier,
		client:    client,
		startedAt: opts.Clock.Now(),
	}, nil
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}

	mux.Handle("GET /rpc/ping", d.wrapAuth(http.HandlerFunc(d.handlePing)))
	mux.Handle("POST /rpc/config", d.wrapAuth(http.HandlerFunc(d.handlePushConfig), arbiterOnly...))
	return rpc.RequestIDMiddleware(mux)
}

func envAllowInsecureRPC() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("SHINKEN_ALLOW_INSECURE_RPC")))
	return v == "1" || v == "true" || v == "yes"
}

func (d *Daemon) wrapAuth(next http.Handler, allowedRoles ...string) http.Handler {
	opts := d.opts.AuthOptions
	if d.opts.Token == "" && len(opts.RoleTokens) == 0 && !opts.RequireMTLS && !opts.AllowInsecure && !opts.AllowLoopback {
		opts.AllowLoopback = true
		if envAllowInsecureRPC() {
			opts.AllowInsecure = true
		}
	}

	enforceRoles := len(allowedRoles) > 0 && (len(opts.RoleTokens) > 0 || opts.RequireMTLS || len(opts.AllowedRoles) > 0)
	if enforceRoles {
		opts.AllowedRoles = allowedRoles
		return rpc.AuthMiddlewareWithOptions(d.opts.Token, opts, next)
	}

	inner := next
	if len(allowedRoles) > 0 {
		roleGuard := rpc.RoleAuthMiddleware(allowedRoles...)(next)
		inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimSpace(r.Header.Get(rpc.RoleHeader)) != "" || (r.TLS != nil && len(r.TLS.VerifiedChains) > 0) {
				roleGuard.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return rpc.AuthMiddlewareWithOptions(d.opts.Token, opts, inner)
}

type actionJob struct {
	schedURL string
	act      domain.NotificationRequest
}

// schedulerActionHub manages independent bounded queues and flush goroutines
// per scheduler URL so a slow or degraded scheduler never head-of-line blocks
// healthy peers or wedges worker goroutines.
type schedulerActionHub struct {
	daemon   *Daemon
	runCtx   context.Context
	flushCtx context.Context
	queueCap int

	mu     sync.RWMutex
	closed bool
	queues map[string]chan domain.NotificationResult
	wg     sync.WaitGroup
}

func newSchedulerActionHub(d *Daemon, runCtx, flushCtx context.Context, queueCap int) *schedulerActionHub {
	if queueCap < actionQueueCapacity {
		queueCap = actionQueueCapacity
	}
	return &schedulerActionHub{
		daemon:   d,
		runCtx:   runCtx,
		flushCtx: flushCtx,
		queueCap: queueCap,
		queues:   make(map[string]chan domain.NotificationResult),
	}
}

func (h *schedulerActionHub) enqueue(schedURL string, res domain.NotificationResult) bool {
	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return false
	}
	if ch, ok := h.queues[schedURL]; ok {
		select {
		case ch <- res:
			h.mu.RUnlock()
			return true
		default:
			h.mu.RUnlock()
			h.daemon.errors.Add(1)
			h.daemon.logger.Warn("scheduler action result queue full, dropping result",
				"scheduler", schedURL, "request_id", res.RequestID)
			return false
		}
	}
	h.mu.RUnlock()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	ch, ok := h.queues[schedURL]
	if !ok {
		ch = make(chan domain.NotificationResult, h.queueCap)
		h.queues[schedURL] = ch
		h.wg.Add(1)
		go h.runSchedulerFlusher(schedURL, ch)
	}
	select {
	case ch <- res:
		h.mu.Unlock()
		return true
	default:
		h.mu.Unlock()
		h.daemon.errors.Add(1)
		h.daemon.logger.Warn("scheduler action result queue full, dropping result",
			"scheduler", schedURL, "request_id", res.RequestID)
		return false
	}
}

func (h *schedulerActionHub) prune(activeURLs map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for url, ch := range h.queues {
		if !activeURLs[url] {
			delete(h.queues, url)
			close(ch)
		}
	}
}

func (h *schedulerActionHub) closeAndWait() {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		for url, ch := range h.queues {
			delete(h.queues, url)
			close(ch)
		}
	}
	h.mu.Unlock()
	h.wg.Wait()
}

func (h *schedulerActionHub) runSchedulerFlusher(schedURL string, ch <-chan domain.NotificationResult) {
	defer h.wg.Done()

	batch := make([]domain.NotificationResult, 0, actionBatchMaxSize)
	ticker := time.NewTicker(actionBatchFlushTime)
	defer ticker.Stop()

	flush := func() {
		if len(batch) == 0 {
			return
		}
		send := batch
		batch = make([]domain.NotificationResult, 0, actionBatchMaxSize)
		if h.flushCtx.Err() != nil {
			return
		}
		le, se := h.daemon.epochsForSchedulerURL(schedURL)
		rpcCtx, cancel := context.WithTimeout(h.flushCtx, submitRPCTimeout)
		err := h.daemon.client.SubmitActionResults(rpcCtx, schedURL, rpc.SubmitActionResultsRequest{
			ReactionnerName: h.daemon.opts.Name,
			Results:         send,
			LeaderEpoch:     le,
			SchedulerEpoch:  se,
		})
		cancel()
		if err != nil && h.runCtx.Err() == nil {
			h.daemon.errors.Add(1)
			h.daemon.logger.Warn("submit action results failed", "scheduler", schedURL, "count", len(send), "err", err)
		}
	}

	for {
		select {
		case res, ok := <-ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, res)
			if len(batch) >= actionBatchMaxSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()

	// Decouple in-flight notification dispatch and result flushing from Run's ctx
	// so SIGTERM drains already-running actions cleanly without reporting synthetic
	// failed notifications back to the Scheduler.
	execCtx, execCancel := context.WithCancel(context.Background())
	defer execCancel()
	flushCtx, flushCancel := context.WithCancel(context.Background())
	defer flushCancel()

	jobs := make(chan actionJob, d.opts.Workers*2)
	flusher := newSchedulerActionHub(d, ctx, flushCtx, max(actionQueueCapacity, d.opts.Workers*2))
	d.flusher.Store(flusher)
	defer d.flusher.Store(nil)

	var wg sync.WaitGroup
	for range d.opts.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case j, ok := <-jobs:
					if !ok {
						return
					}
					if ctx.Err() != nil {
						return
					}
					d.executeAction(execCtx, j, flusher)
				}
			}
		}()
	}

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-ticker.C:
			d.pollOnce(ctx, jobs)
		}
	}

	// Discard any unstarted queued actions before closing jobs.
drainJobs:
	for {
		select {
		case <-jobs:
		default:
			break drainJobs
		}
	}
	close(jobs)

	workersDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(workersDone)
	}()

	drainTimer := time.NewTimer(d.opts.DrainTimeout)
	select {
	case <-workersDone:
		drainTimer.Stop()
	case <-drainTimer.C:
		execCancel()
		<-workersDone
	}

	flushGrace := d.opts.DrainTimeout
	if flushGrace > 2*time.Second {
		flushGrace = 2 * time.Second
	}
	if flushGrace < 250*time.Millisecond {
		flushGrace = 250 * time.Millisecond
	}
	flushTimer := time.AfterFunc(flushGrace, flushCancel)
	flusher.closeAndWait()
	flushTimer.Stop()
	return nil
}

func (d *Daemon) executeAction(execCtx context.Context, j actionJob, flusher *schedulerActionHub) {
	res := d.sendAction(execCtx, j.act)
	if execCtx.Err() != nil {
		// Notification aborted solely by local daemon shutdown drain timeout:
		// never submit synthetic failure results back to Scheduler.
		d.logger.Debug("discarding notification aborted by local shutdown",
			"request_id", j.act.ID, "host", j.act.HostName, "service", j.act.ServiceDesc)
		return
	}
	if res.RequestID == "" {
		res.RequestID = j.act.ID
	}
	res.ReactionnerName = d.opts.Name
	if res.Success {
		d.sent.Add(1)
	} else {
		d.errors.Add(1)
	}
	flusher.enqueue(j.schedURL, res)
}

func (d *Daemon) sendAction(execCtx context.Context, act domain.NotificationRequest) domain.NotificationResult {
	if len(act.CommandArgs) > 0 {
		if an, ok := d.notifier.(argsNotifier); ok {
			return an.SendArgs(execCtx, act.CommandArgs, act)
		}
	}
	return d.notifier.Send(execCtx, act)
}

// distributeSlots splits freeSlots across n targets so sum(quotas) <= freeSlots,
// distributing the remainder starting at a rotating round-robin offset so all
// schedulers get fair turns when freeSlots < n.
func distributeSlots(freeSlots, workers, n int, offset uint64) []int {
	if freeSlots <= 0 || n <= 0 {
		return nil
	}
	base := freeSlots / n
	rem := freeSlots % n
	start := int(offset % uint64(n))
	quotas := make([]int, n)
	for i := 0; i < n; i++ {
		idx := (start + i) % n
		q := base
		if i < rem {
			q++
		}
		if workers > 0 && q > workers {
			q = workers
		}
		quotas[idx] = q
	}
	return quotas
}

func (d *Daemon) pollOnce(ctx context.Context, jobs chan actionJob) {
	if ctx.Err() != nil {
		return
	}
	d.mu.RLock()
	active := d.active
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	if !active || len(scheds) == 0 {
		return
	}

	freeSlots := cap(jobs) - len(jobs)
	if freeSlots <= 0 {
		return
	}

	targets := make([]string, 0, len(scheds))
	for _, s := range scheds {
		if !s.Active {
			continue
		}
		if d.opts.Realm != "All" && s.Realm != "" && s.Realm != "All" && s.Realm != d.opts.Realm {
			continue
		}
		targets = append(targets, s.BaseURL())
	}
	if len(targets) == 0 {
		return
	}

	quotas := distributeSlots(freeSlots, d.opts.Workers, len(targets), d.pollCursor.Add(1)-1)

	var g errgroup.Group
	g.SetLimit(16)
	for i, u := range targets {
		maxLease := quotas[i]
		if maxLease <= 0 {
			continue
		}
		schedURL := u
		g.Go(func() error {
			le, se := d.epochsForSchedulerURL(schedURL)
			leaseCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			resp, err := d.client.LeaseActions(leaseCtx, schedURL, rpc.LeaseActionsRequest{
				ReactionnerName: d.opts.Name,
				Realm:           d.opts.Realm,
				Max:             maxLease,
				LeaderEpoch:     le,
				SchedulerEpoch:  se,
			})
			if err != nil {
				if ctx.Err() == nil {
					d.errors.Add(1)
				}
				return nil
			}
			for _, act := range resp.Actions {
				if ctx.Err() != nil {
					return nil
				}
				select {
				case jobs <- actionJob{schedURL: schedURL, act: act}:
				case <-ctx.Done():
					return nil
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		d.logger.Warn("lease actions wait error", "err", err)
	}
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleReactionner,
		Realm:         d.opts.Realm,
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        d.active,
		Healthy:       true,
		ConfigHash:    d.configHash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			ActionsSent: d.sent.Load(),
			Errors:      d.errors.Load(),
		},
	}
}

func (d *Daemon) epochsForSchedulerURL(schedURL string) (leaderEpoch, schedEpoch int64) {
	leaderEpoch = d.leaderEpoch.Load()
	d.mu.RLock()
	for _, s := range d.schedulers {
		if s.BaseURL() == schedURL {
			schedEpoch = s.SchedulerEpoch
			if s.LeaderEpoch > leaderEpoch {
				leaderEpoch = s.LeaderEpoch
			}
			break
		}
	}
	d.mu.RUnlock()
	return leaderEpoch, schedEpoch
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:        info,
		ConfigHash:  info.ConfigHash,
		Stats:       info.Stats,
		LeaderEpoch: d.leaderEpoch.Load(),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	curLeader := d.leaderEpoch.Load()
	if req.LeaderEpoch > 0 && req.LeaderEpoch < curLeader {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	if req.LeaderEpoch > curLeader {
		d.leaderEpoch.Store(req.LeaderEpoch)
	}
	activeURLs := make(map[string]bool, len(req.Peers.Schedulers))
	for _, s := range req.Peers.Schedulers {
		if s.Active {
			activeURLs[s.BaseURL()] = true
		}
	}
	d.mu.Lock()
	d.active = req.Active
	d.configHash = req.ConfigHash
	d.schedulers = append([]rpc.PeerEndpoint(nil), req.Peers.Schedulers...)
	d.mu.Unlock()
	if hub := d.flusher.Load(); hub != nil {
		hub.prune(activeURLs)
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
