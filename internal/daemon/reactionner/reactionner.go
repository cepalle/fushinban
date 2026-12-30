// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/daemon/satellite"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	actionBatchMaxSize   = 32
	actionBatchFlushTime = 50 * time.Millisecond
	actionQueueCapacity  = 256
	defaultDrainTimeout  = satellite.DefaultDrainTimeout
	pollTickPeriod       = 250 * time.Millisecond
)

type argsNotifier interface {
	SendArgs(ctx context.Context, argv []string, req domain.NotificationRequest) domain.NotificationResult
}

type argsEnvNotifier interface {
	SendArgsWithEnv(ctx context.Context, argv []string, req domain.NotificationRequest, dynamicEnv []string) domain.NotificationResult
}

func envMapToSlice(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		if k != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// Options configures a Reactionner daemon.
type Options struct {
	Name              string
	Realm             string
	Tags              []string
	Address           string
	Port              int
	Token             string
	TLS               rpc.TLSConfig
	AuthOptions       rpc.AuthOptions
	Version           string
	Workers           int
	MinWorkers        int
	MaxWorkers        int
	ProcessesByWorker int
	PollInterval      time.Duration
	DrainTimeout      time.Duration
	Notifier          plugins.Notifier
	Clock             clock.Clock
	Logger            *slog.Logger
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

	mu             sync.RWMutex
	active         bool
	configured     bool
	configHash     string
	configGen      uint64
	schedulers     []rpc.PeerEndpoint
	leaderEpoch    atomic.Int64
	schedulerEpoch atomic.Int64
	flusher        atomic.Pointer[schedulerActionHub]
	pruneMu        sync.Mutex
	prunedGen      uint64

	pollCursor    atomic.Uint64
	sent          atomic.Int64
	inFlight      atomic.Int64
	errors        atomic.Int64
	minWorkers    int
	maxWorkers    int
	scaleStep     int
	targetWorkers atomic.Int32

	instanceID    string
	ledger        *ledger
	retryBackoffs []time.Duration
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
	if opts.PollInterval <= 0 {
		opts.PollInterval = pollTickPeriod
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = defaultDrainTimeout
	}
	if opts.Notifier == nil {
		opts.Notifier = plugins.NewMultiNotifier(opts.Logger)
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "reactionner")

	// Fail closed when TLS is configured but cannot be initialized.
	clientToken := rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleReactionner), opts.Token)
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:        clientToken,
		Timeout:      10 * time.Second,
		TLS:          opts.TLS,
		Role:         string(domain.RoleReactionner),
		GzipRequests: true,
	})
	if err != nil {
		return nil, fmt.Errorf("reactionner rpc tls client: %w", err)
	}

	minW, maxW, step := opts.Workers, opts.Workers, 1
	if opts.MinWorkers > 0 || opts.MaxWorkers > 0 {
		minW = opts.MinWorkers
		if minW <= 0 {
			minW = 1
		}
		maxW = opts.MaxWorkers
		if maxW < minW {
			maxW = max(minW, opts.Workers)
		}
		opts.Workers = maxW
		if opts.ProcessesByWorker > 0 {
			step = opts.ProcessesByWorker
		}
	}
	d := &Daemon{
		opts:       opts,
		clk:        opts.Clock,
		logger:     logger,
		notifier:   opts.Notifier,
		client:     client,
		startedAt:  opts.Clock.Now(),
		minWorkers: minW,
		maxWorkers: maxW,
		scaleStep:  step,

		instanceID: uuid.NewString(),
		ledger:     newLedger(opts.Clock),
	}
	d.targetWorkers.Store(int32(minW))
	return d, nil
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}

	rpc.RegisterHealthEndpoints(mux, nil)
	mux.Handle("GET /rpc/ping", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions)(http.HandlerFunc(d.handlePing)))
	mux.Handle("GET /metrics", rpc.MetricsHandler(d.opts.Token, d.opts.AuthOptions, d.Info))
	mux.Handle("POST /rpc/config", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, arbiterOnly...)(http.HandlerFunc(d.handlePushConfig)))
	return rpc.RequestIDMiddleware(mux)
}

type actionJob struct {
	schedURL string
	act      domain.NotificationRequest
}

type schedulerActionHub struct {
	*satellite.ResultHub[domain.NotificationResult]
}

func newSchedulerActionHub(d *Daemon, runCtx, flushCtx context.Context, queueCap int) *schedulerActionHub {
	d.mu.RLock()
	configured := d.configured
	activeURLs := make(map[string]bool, len(d.schedulers))
	if d.active {
		for _, s := range d.schedulers {
			if s.Active {
				activeURLs[s.BaseURL()] = true
			}
		}
	}
	d.mu.RUnlock()

	backoffs := d.retryBackoffs
	if len(backoffs) == 0 {
		backoffs = satellite.ActionTransientSubmitBackoffs
	}

	hub := satellite.NewResultHub(satellite.ResultHubConfig[domain.NotificationResult]{
		RunCtx:         runCtx,
		FlushCtx:       flushCtx,
		QueueCap:       queueCap,
		MinQueueCap:    actionQueueCapacity,
		BatchMaxSize:   actionBatchMaxSize,
		BatchFlushTime: actionBatchFlushTime,
		RetryBackoffs:  backoffs,
		OneShotRetries: len(backoffs),
		Logger:         d.logger,
		Errors:         &d.errors,
		Configured:     configured,
		ActiveURLs:     activeURLs,
		QueueFullMsg:   "scheduler action result queue full, dropping result",
		OneShotFullMsg: "one-shot action submit saturated for pruned scheduler, dropping result",
		OneShotErrMsg:  "one-shot action result submit to pruned scheduler failed",
		BatchErrMsg:    "submit action results failed",
		RequestID:      func(res domain.NotificationResult) string { return res.RequestID },
		Submit: func(ctx context.Context, schedURL string, batch []domain.NotificationResult) error {
			le, se := d.epochsForSchedulerURL(schedURL)
			return d.client.SubmitActionResults(ctx, schedURL, rpc.SubmitActionResultsRequest{
				ReactionnerName: d.opts.Name,
				Results:         batch,
				LeaderEpoch:     le,
				SchedulerEpoch:  se,
			})
		},
	})
	return &schedulerActionHub{ResultHub: hub}
}

func (h *schedulerActionHub) enqueue(schedURL string, res domain.NotificationResult) bool {
	return h.Enqueue(schedURL, res)
}

func (h *schedulerActionHub) prune(activeURLs map[string]bool) {
	h.Prune(activeURLs)
}

func (h *schedulerActionHub) closeAndWait() {
	h.CloseAndWait()
}

func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()

	// Decouple in-flight notification dispatch and result flushing from Run's ctx
	// so SIGTERM drains already-running actions cleanly without reporting synthetic
	// failed notifications back to the Scheduler.
	execCtx, execCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer execCancel()
	flushCtx, flushCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer flushCancel()

	jobs := make(chan actionJob, d.opts.Workers*2)
	flusher := newSchedulerActionHub(d, ctx, flushCtx, max(actionQueueCapacity, d.opts.Workers*2))
	d.flusher.Store(flusher)
	defer d.flusher.Store(nil)

	satellite.RunWorkerPool(
		ctx,
		jobs,
		d.opts.Workers,
		d.opts.PollInterval,
		d.opts.DrainTimeout,
		d.dispatchPollTick,
		func(_ context.Context, j actionJob) {
			d.executeAction(execCtx, j, flusher)
		},
		func(j actionJob) { d.returnUnsent(j, flusher) },
		flusher.closeAndWait,
		flushCancel,
		execCancel,
	)
	return nil
}

// returnUnsent gives an alert back to its Scheduler, which hands it to another Reactionner.
func (d *Daemon) returnUnsent(j actionJob, flusher *schedulerActionHub) {
	res := domain.NotificationResult{
		RequestID:        j.act.ID,
		Kind:             j.act.Kind,
		ObjectType:       j.act.ObjectType,
		HostName:         j.act.HostName,
		ServiceDesc:      j.act.ServiceDesc,
		NotificationType: j.act.NotificationType,
		State:            j.act.State,
		ContactName:      j.act.ContactName,
		CommandName:      j.act.CommandName,
		SentAt:           d.clk.Now(),
		ReactionnerName:  d.opts.Name,
		Attempt:          j.act.Attempt,
		NotSent:          true,
		Error:            "reactionner stopped before sending the alert",
	}
	res.Output = res.Error
	d.ledger.finish(j.act.ID, res)
	flusher.enqueue(j.schedURL, res)
}

func (d *Daemon) executeAction(execCtx context.Context, j actionJob, flusher *schedulerActionHub) {
	d.inFlight.Add(1)
	defer d.inFlight.Add(-1)
	res := d.sendAction(execCtx, j.act)
	if execCtx.Err() != nil && !res.NotSent {
		// Cut short by the shutdown drain timeout: it may or may not have left. The Scheduler
		// gets no answer and reports the alert as unconfirmed.
		d.logger.Debug("discarding notification aborted by local shutdown",
			"request_id", j.act.ID, "host", j.act.HostName, "service", j.act.ServiceDesc)
		return
	}
	if res.RequestID == "" {
		res.RequestID = j.act.ID
	}
	res.ReactionnerName = d.opts.Name
	res.Attempt = j.act.Attempt
	d.ledger.finish(j.act.ID, res)
	if res.Success {
		d.sent.Add(1)
	} else {
		d.errors.Add(1)
	}
	flusher.enqueue(j.schedURL, res)
}

func (d *Daemon) sendAction(execCtx context.Context, act domain.NotificationRequest) domain.NotificationResult {
	if len(act.CommandArgs) > 0 {
		if len(act.Env) > 0 {
			if aen, ok := d.notifier.(argsEnvNotifier); ok {
				return aen.SendArgsWithEnv(execCtx, act.CommandArgs, act, envMapToSlice(act.Env))
			}
		}
		if an, ok := d.notifier.(argsNotifier); ok {
			return an.SendArgs(execCtx, act.CommandArgs, act)
		}
	}
	return d.notifier.Send(execCtx, act)
}

func (d *Daemon) activePollTargets() []string {
	d.mu.RLock()
	active := d.active
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	return satellite.ActivePollTargets(active, scheds, d.opts.Realm)
}

// CurrentWorkers returns the current adaptive target concurrency bounded in [MinWorkers, MaxWorkers].
func (d *Daemon) CurrentWorkers() int {
	return int(d.targetWorkers.Load())
}

func (d *Daemon) adjustWorkers(leased, requested int) {
	if d.maxWorkers <= d.minWorkers {
		return
	}
	for {
		cur := int(d.targetWorkers.Load())
		next := cur
		if requested > 0 && leased >= requested {
			next = min(cur+d.scaleStep, d.maxWorkers)
		} else if leased == 0 {
			next = max(cur-1, d.minWorkers)
		}
		if next == cur || d.targetWorkers.CompareAndSwap(int32(cur), int32(next)) {
			return
		}
	}
}

// dispatchPollTick launches bounded non-blocking lease RPCs per idle active
// scheduler so a single blackholed Scheduler cannot stall healthy peers.
func (d *Daemon) dispatchPollTick(ctx context.Context, jobs chan actionJob, ps *satellite.PollState) {
	d.ledger.maybeSweep()
	targets := d.activePollTargets()
	budget := int(d.targetWorkers.Load())
	if budget <= 0 {
		budget = d.opts.Workers
	}
	free := min(cap(jobs)-len(jobs), max(budget-int(d.inFlight.Load()), 0))
	ps.Dispatch(ctx, free, budget, targets, &d.pollCursor, func(pCtx context.Context, schedURL string, maxLease int) {
		d.pollScheduler(pCtx, jobs, schedURL, maxLease)
	})
}

func (d *Daemon) pollScheduler(ctx context.Context, jobs chan actionJob, schedURL string, maxLease int) {
	le, se := d.epochsForSchedulerURL(schedURL)
	waitDur := satellite.LongPollWait(d.opts.PollInterval)
	// Alerts are ours as soon as the Scheduler answers: a shutdown must not cut the answer
	// short, or nobody would know whether they were sent.
	leaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second+waitDur)
	defer cancel()
	resp, err := d.client.LeaseActions(leaseCtx, schedURL, rpc.LeaseActionsRequest{
		ReactionnerName: d.opts.Name,
		InstanceID:      d.instanceID,
		Realm:           d.opts.Realm,
		Tags:            d.opts.Tags,
		Max:             maxLease,
		WaitMs:          int(waitDur.Milliseconds()),
		LeaderEpoch:     le,
		SchedulerEpoch:  se,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
		}
		return
	}
	d.adjustWorkers(len(resp.Actions), maxLease)
	flusher := d.flusher.Load()
	for _, act := range resp.Actions {
		isNew, previous := d.ledger.receive(act.ID)
		if !isNew {
			if previous != nil && flusher != nil {
				flusher.enqueue(schedURL, *previous)
			}
			continue
		}
		job := actionJob{schedURL: schedURL, act: act}
		if ctx.Err() == nil {
			select {
			case jobs <- job:
				continue
			case <-ctx.Done():
			}
		}
		if flusher != nil {
			d.returnUnsent(job, flusher)
		}
	}
}

func (d *Daemon) pollOnce(ctx context.Context, jobs chan actionJob) {
	targets := d.activePollTargets()
	satellite.PollOnce(ctx, cap(jobs)-len(jobs), d.opts.Workers, targets, &d.pollCursor, d.logger, "lease actions wait error", func(pCtx context.Context, schedURL string, maxLease int) {
		d.pollScheduler(pCtx, jobs, schedURL, maxLease)
	})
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
	leaderEpoch, schedEpoch = satellite.EpochsForSchedulerURL(leaderEpoch, d.schedulers, schedURL)
	d.mu.RUnlock()
	return leaderEpoch, schedEpoch
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	maxSchedEpoch := req.SchedulerEpoch
	activeURLs := make(map[string]bool, len(req.Peers.Schedulers))
	for _, s := range req.Peers.Schedulers {
		if s.SchedulerEpoch > maxSchedEpoch {
			maxSchedEpoch = s.SchedulerEpoch
		}
		if req.Active && s.Active {
			activeURLs[s.BaseURL()] = true
		}
	}

	d.mu.Lock()
	curLeader := d.leaderEpoch.Load()
	if (curLeader > 0 && req.LeaderEpoch <= 0) || req.LeaderEpoch < curLeader {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	satellite.UpdateMaxEpoch(&d.leaderEpoch, req.LeaderEpoch)
	satellite.UpdateMaxEpoch(&d.schedulerEpoch, maxSchedEpoch)
	d.active = req.Active
	d.configured = true
	d.configHash = req.ConfigHash
	d.schedulers = append([]rpc.PeerEndpoint(nil), req.Peers.Schedulers...)
	d.configGen++
	gen := d.configGen
	hub := d.flusher.Load()
	d.mu.Unlock()
	if hub != nil {
		d.pruneMu.Lock()
		if gen >= d.prunedGen {
			d.prunedGen = gen
			hub.prune(activeURLs)
		}
		d.pruneMu.Unlock()
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
