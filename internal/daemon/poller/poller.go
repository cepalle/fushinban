// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/daemon/satellite"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	resultBatchMaxSize   = 128
	resultBatchFlushTime = 35 * time.Millisecond
	resultQueueCapacity  = 1024
	defaultDrainTimeout  = satellite.DefaultDrainTimeout
	pollTickPeriod       = 200 * time.Millisecond
)

type argsRunner interface {
	ExecuteArgs(ctx context.Context, argv []string, timeout time.Duration) domain.CheckResult
}

type argsEnvRunner interface {
	ExecuteArgsWithEnv(ctx context.Context, argv []string, timeout time.Duration, dynamicEnv []string) domain.CheckResult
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

// Options configures a Poller daemon.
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
	MaxCheckAge       time.Duration
	PollInterval      time.Duration
	DrainTimeout      time.Duration
	Runner            plugins.Runner
	Clock             clock.Clock
	Logger            *slog.Logger
}

// Daemon implements the Shinken Poller role: leases due checks from active
// Schedulers concurrently with strict capacity accounting, executes them across
// a bounded goroutine pool, and returns results via per-scheduler independent
// micro-batching flush queues.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	runner    plugins.Runner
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
	flusher        atomic.Pointer[schedulerResultHub]
	pruneMu        sync.Mutex
	prunedGen      uint64

	pollCursor    atomic.Uint64
	executed      atomic.Int64
	inFlight      atomic.Int64
	errors        atomic.Int64
	totalNs       atomic.Int64
	minWorkers    int
	maxWorkers    int
	scaleStep     int
	targetWorkers atomic.Int32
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
		opts.Workers = 32
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = pollTickPeriod
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = defaultDrainTimeout
	}
	if opts.Runner == nil {
		opts.Runner = plugins.NewHybridRunner()
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "poller")

	// Fail closed when TLS is configured but cannot be initialized.
	clientToken := rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RolePoller), opts.Token)
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:        clientToken,
		Timeout:      10 * time.Second,
		TLS:          opts.TLS,
		Role:         string(domain.RolePoller),
		GzipRequests: true,
	})
	if err != nil {
		return nil, fmt.Errorf("poller rpc tls client: %w", err)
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
		runner:     opts.Runner,
		client:     client,
		startedAt:  opts.Clock.Now(),
		minWorkers: minW,
		maxWorkers: maxW,
		scaleStep:  step,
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

type job struct {
	schedURL string
	req      domain.CheckRequest
}

type schedulerResultHub struct {
	*satellite.ResultHub[domain.CheckResult]
}

func newSchedulerResultHub(d *Daemon, runCtx, flushCtx context.Context, queueCap int) *schedulerResultHub {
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

	hub := satellite.NewResultHub(satellite.ResultHubConfig[domain.CheckResult]{
		RunCtx:         runCtx,
		FlushCtx:       flushCtx,
		QueueCap:       queueCap,
		MinQueueCap:    resultQueueCapacity,
		BatchMaxSize:   resultBatchMaxSize,
		BatchMaxBytes:  4 << 20, // 4 MiB budget stays safely under the 16 MiB scheduler limit
		BatchFlushTime: resultBatchFlushTime,
		FlushWorkers:   2,
		Logger:         d.logger,
		Errors:         &d.errors,
		Configured:     configured,
		ActiveURLs:     activeURLs,
		QueueFullMsg:   "scheduler result queue full, dropping check result",
		OneShotFullMsg: "one-shot result submit saturated for pruned scheduler, dropping result",
		OneShotErrMsg:  "one-shot check result submit to pruned scheduler failed",
		BatchErrMsg:    "submit check result batch failed",
		RequestID:      func(res domain.CheckResult) string { return res.RequestID },
		ItemSize: func(res domain.CheckResult) int {
			return 512 + 2*(len(res.Output)+len(res.LongOutput)+len(res.PerfdataRaw)+len(res.Error)) + len(res.HostName) + len(res.ServiceDesc) + len(res.Perfdata)*128
		},
		Submit: func(ctx context.Context, schedURL string, batch []domain.CheckResult) error {
			le, se := d.epochsForSchedulerURL(schedURL)
			return d.client.SubmitResults(ctx, schedURL, rpc.SubmitResultsRequest{
				PollerName:     d.opts.Name,
				Results:        batch,
				LeaderEpoch:    le,
				SchedulerEpoch: se,
			})
		},
	})
	return &schedulerResultHub{ResultHub: hub}
}

func (h *schedulerResultHub) enqueue(schedURL string, res domain.CheckResult) bool {
	return h.Enqueue(schedURL, res)
}

func (h *schedulerResultHub) prune(activeURLs map[string]bool) {
	h.Prune(activeURLs)
}

func (h *schedulerResultHub) closeAndWait() {
	h.CloseAndWait()
}

func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()

	// Decouple in-flight check execution and result flushing from Run's ctx so
	// SIGTERM lets already-running checks finish cleanly within DrainTimeout
	// without generating synthetic CRITICAL/UNKNOWN storms.
	execCtx, execCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer execCancel()
	flushCtx, flushCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer flushCancel()

	jobs := make(chan job, d.opts.Workers*2)
	flusher := newSchedulerResultHub(d, ctx, flushCtx, max(resultQueueCapacity, d.opts.Workers*4))
	d.flusher.Store(flusher)
	defer d.flusher.Store(nil)

	satellite.RunWorkerPool(
		ctx,
		jobs,
		d.opts.Workers,
		d.opts.PollInterval,
		d.opts.DrainTimeout,
		d.dispatchPollTick,
		func(_ context.Context, j job) {
			d.executeJob(execCtx, j, flusher)
		},
		func(job) {}, // the Scheduler reschedules a check it gets no result for
		flusher.closeAndWait,
		flushCancel,
		execCancel,
	)
	return nil
}

func (d *Daemon) executeJob(execCtx context.Context, j job, flusher *schedulerResultHub) {
	d.inFlight.Add(1)
	defer d.inFlight.Add(-1)

	start := d.clk.Now()
	res := d.runCheck(execCtx, j.req)
	if execCtx.Err() != nil {
		// Probe was aborted solely by local daemon shutdown drain expiration.
		// Never submit synthetic CRITICAL/UNKNOWN results; Scheduler lease expiry
		// will safely re-dispatch to a live Poller.
		d.logger.Debug("discarding check aborted by local shutdown",
			"request_id", j.req.ID, "host", j.req.HostName, "service", j.req.ServiceDesc)
		return
	}
	res.PollerName = d.opts.Name
	d.totalNs.Add(d.clk.Now().Sub(start).Nanoseconds())
	d.executed.Add(1)
	flusher.enqueue(j.schedURL, res)
}

func (d *Daemon) runCheck(execCtx context.Context, req domain.CheckRequest) domain.CheckResult {
	if len(req.CommandArgs) > 0 {
		if len(req.Env) > 0 {
			if aer, ok := d.runner.(argsEnvRunner); ok {
				start := d.clk.Now()
				res := aer.ExecuteArgsWithEnv(execCtx, req.CommandArgs, req.Timeout, envMapToSlice(req.Env))
				res.RequestID = req.ID
				res.ObjectType = req.ObjectType
				res.HostName = req.HostName
				res.ServiceDesc = req.ServiceDesc
				if res.CheckTime.IsZero() {
					res.CheckTime = start
				}
				if res.LatencyMs == 0 && !req.ScheduledAt.IsZero() && res.CheckTime.After(req.ScheduledAt) {
					res.LatencyMs = float64(res.CheckTime.Sub(req.ScheduledAt).Microseconds()) / 1000.0
				}
				return res
			}
		}
		if ar, ok := d.runner.(argsRunner); ok {
			start := d.clk.Now()
			res := ar.ExecuteArgs(execCtx, req.CommandArgs, req.Timeout)
			res.RequestID = req.ID
			res.ObjectType = req.ObjectType
			res.HostName = req.HostName
			res.ServiceDesc = req.ServiceDesc
			if res.CheckTime.IsZero() {
				res.CheckTime = start
			}
			if res.LatencyMs == 0 && !req.ScheduledAt.IsZero() && res.CheckTime.After(req.ScheduledAt) {
				res.LatencyMs = float64(res.CheckTime.Sub(req.ScheduledAt).Microseconds()) / 1000.0
			}
			return res
		}
	}
	return d.runner.Execute(execCtx, req)
}

func distributeSlots(freeSlots, workers, n int, offset uint64) []int {
	return satellite.DistributeSlots(freeSlots, workers, n, offset)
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
func (d *Daemon) dispatchPollTick(ctx context.Context, jobs chan job, ps *satellite.PollState) {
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

func (d *Daemon) pollScheduler(ctx context.Context, jobs chan job, schedURL string, maxLease int) {
	le, se := d.epochsForSchedulerURL(schedURL)
	waitDur := satellite.LongPollWait(d.opts.PollInterval)
	leaseCtx, cancel := context.WithTimeout(ctx, 3*time.Second+waitDur)
	defer cancel()
	resp, err := d.client.LeaseChecks(leaseCtx, schedURL, rpc.LeaseChecksRequest{
		PollerName:     d.opts.Name,
		Realm:          d.opts.Realm,
		Tags:           d.opts.Tags,
		Max:            maxLease,
		WaitMs:         int(waitDur.Milliseconds()),
		LeaderEpoch:    le,
		SchedulerEpoch: se,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Debug("lease checks failed", "scheduler", schedURL, "err", err)
		}
		return
	}
	d.adjustWorkers(len(resp.Checks), maxLease)
	for _, chk := range resp.Checks {
		if ctx.Err() != nil {
			return
		}
		select {
		case jobs <- job{schedURL: schedURL, req: chk}:
		case <-ctx.Done():
			return
		}
	}
}

func (d *Daemon) pollOnce(ctx context.Context, jobs chan job) {
	targets := d.activePollTargets()
	satellite.PollOnce(ctx, cap(jobs)-len(jobs), d.opts.Workers, targets, &d.pollCursor, d.logger, "lease checks wait error", func(pCtx context.Context, schedURL string, maxLease int) {
		d.pollScheduler(pCtx, jobs, schedURL, maxLease)
	})
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	execCount := d.executed.Load()
	var avgMs float64
	if execCount > 0 {
		avgMs = float64(d.totalNs.Load()) / float64(execCount) / 1e6
	}
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RolePoller,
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
			ChecksExecuted: execCount,
			ChecksInFlight: d.inFlight.Load(),
			AvgExecMs:      avgMs,
			Errors:         d.errors.Load(),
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
