// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/queryhandler"
	"github.com/cepalle/fushinban/internal/rpc"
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

// externalRunner tells which checks start a program, and so cost far more than the others.
type externalRunner interface {
	IsExternal(req domain.CheckRequest) bool
}

// Options configures a Poller daemon.
type Options struct {
	Name            string
	Realm           string
	Tags            []string
	Address         string
	Port            int
	Passive         bool
	ArbiterURLs     []string // outbound check-in URLs for passive DMZ mode (zero inbound ports)
	CheckinInterval time.Duration
	SpoolDir        string // optional local outage spool directory preserving original CheckTime timestamps
	Token           string
	TLS             rpc.TLSConfig
	AuthOptions     rpc.AuthOptions
	Version         string
	MaxPlugins      int // external plugins run at the same time, 0 for what suits the machine
	PollInterval    time.Duration
	DrainTimeout    time.Duration
	Runner          plugins.Runner
	Workers         *queryhandler.Workers // other programs that run checks, or nil
	Clock           clock.Clock
	Logger          *slog.Logger
}

// Daemon implements the Fushinban Poller role: leases due checks from active
// Schedulers concurrently with strict capacity accounting, runs each one in its
// own goroutine, and returns results via per-scheduler independent
// micro-batching flush queues (with optional durable disk spooling for DMZ outages).
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	runner    plugins.Runner
	client    *rpc.Client
	spool     *satellite.CheckResultSpool
	replay    replayProgress // only for DrainSpoolOnce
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

	executed atomic.Int64
	inFlight atomic.Int64
	errors   atomic.Int64
	totalNs  atomic.Int64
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
	if opts.MaxPlugins <= 0 {
		opts.MaxPlugins = memlimit.Plugins()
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

	var spool *satellite.CheckResultSpool
	if opts.SpoolDir != "" {
		var spErr error
		spool, spErr = satellite.OpenCheckResultSpool(opts.SpoolDir, 0)
		if spErr != nil {
			return nil, fmt.Errorf("poller spool dir: %w", spErr)
		}
	}
	if opts.CheckinInterval <= 0 {
		opts.CheckinInterval = 5 * time.Second
	}

	return &Daemon{
		opts:      opts,
		clk:       opts.Clock,
		logger:    logger,
		runner:    opts.Runner,
		client:    client,
		spool:     spool,
		startedAt: opts.Clock.Now(),
	}, nil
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
		OnSubmitExhausted: func(schedURL string, batch []domain.CheckResult, err error) bool {
			if d.spool == nil || !isSpoolableSubmitError(err) {
				return false
			}
			if spErr := d.spool.Push(schedURL, batch); spErr == nil {
				d.logger.Warn("scheduler unreachable; spooled check results locally for replay",
					"scheduler", schedURL, "count", len(batch), "spool_pending", d.spool.Pending(), "err", err)
				return true
			}
			return false
		},
	})
	return &schedulerResultHub{ResultHub: hub}
}

func isSpoolableSubmitError(err error) bool {
	if err == nil {
		return false
	}
	if satellite.IsTransientSubmitError(err) {
		return true
	}
	return rpc.IsHTTPStatus(err, http.StatusConflict)
}

func isPermanentSpooledError(err error) bool {
	switch rpc.HTTPStatusCode(err) {
	case http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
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

	checks := memlimit.Checks()
	d.logger.Info("checks run at the same time", "built_in", checks, "external_plugins", d.opts.MaxPlugins)
	flusher := newSchedulerResultHub(d, ctx, flushCtx, max(resultQueueCapacity, checks+satellite.JobsPerSlot*d.opts.MaxPlugins))
	d.flusher.Store(flusher)
	defer d.flusher.Store(nil)

	var bgWG sync.WaitGroup
	if len(d.opts.ArbiterURLs) > 0 {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			d.runPassiveCheckinLoop(ctx)
		}()
	}
	if d.spool != nil {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			d.runSpoolReplayLoop(ctx)
		}()
	}

	satellite.NewPool(satellite.PoolConfig[job]{
		Slots:        d.opts.MaxPlugins,
		Others:       checks,
		TakesSlot:    d.isExternal,
		PollPeriod:   d.opts.PollInterval,
		DrainTimeout: d.opts.DrainTimeout,
		Targets:      d.activePollTargets,
		Lease:        d.leaseFrom,
		Run:          func(j job) { d.executeJob(execCtx, j, flusher) },
		Discard:      func(job) {}, // the Scheduler reschedules a check it gets no result for
		CancelRun:    execCancel,
		CloseFlusher: flusher.closeAndWait,
		CancelFlush:  flushCancel,
	}).Run(ctx)
	bgWG.Wait()
	return nil
}

// CheckinOnce performs one outbound check-in against the configured Arbiters,
// pulling active status and Scheduler endpoints without opening any inbound port.
func (d *Daemon) CheckinOnce(ctx context.Context) error {
	return satellite.CheckinOnce(ctx, d.client, d.opts.ArbiterURLs, d.Info(), d.ApplyConfig)
}

func (d *Daemon) runPassiveCheckinLoop(ctx context.Context) {
	satellite.RunPassiveCheckinLoop(ctx, d.opts.CheckinInterval, d.CheckinOnce, d.logger, "poller")
}

// DrainSpoolOnce replays locally spooled check results (preserving original CheckTime)
// to active Schedulers in strict FIFO order. It does not run twice at the same time.
func (d *Daemon) DrainSpoolOnce(ctx context.Context) (int, error) {
	if d.spool == nil || d.spool.Pending() == 0 {
		return 0, nil
	}
	return d.spool.Drain(func(schedURL string, batch []domain.CheckResult) error {
		if len(batch) == 0 {
			return nil
		}
		targets := []string{schedURL}
		if active := d.activePollTargets(); len(active) > 0 && !slices.Contains(active, schedURL) {
			// The Scheduler was replaced. Any of the others may have its hosts: each keeps the results
			// of its own ones.
			targets = active
		}
		key := replayKey{batch[0].RequestID, batch[0].CheckTime}
		if d.replay.key != key {
			d.replay.key, d.replay.sent = key, make(map[string]bool)
		}
		var quarantined bool
		for _, target := range targets {
			if d.replay.sent[target] {
				continue // the batch is tried again because another Scheduler did not answer
			}
			if err := d.submitReplayedBatch(ctx, target, batch); err != nil {
				if errors.Is(err, satellite.ErrQuarantineBatch) {
					quarantined = true
					d.replay.sent[target] = true
					continue
				}
				return err
			}
			d.replay.sent[target] = true
		}
		if quarantined {
			return satellite.ErrQuarantineBatch
		}
		return nil
	})
}

func (d *Daemon) submitReplayedBatch(ctx context.Context, target string, batch []domain.CheckResult) error {
	le, se := d.epochsForSchedulerURL(target)
	err := d.client.SubmitResults(ctx, target, rpc.SubmitResultsRequest{
		PollerName:     d.opts.Name,
		Results:        batch,
		LeaderEpoch:    le,
		SchedulerEpoch: se,
		Replayed:       true,
	})
	if err == nil {
		return nil
	}
	if rpc.IsHTTPStatus(err, http.StatusRequestEntityTooLarge) {
		if len(batch) > 1 {
			mid := len(batch) / 2
			leftErr := d.submitReplayedBatch(ctx, target, batch[:mid])
			if leftErr != nil && !errors.Is(leftErr, satellite.ErrQuarantineBatch) {
				return leftErr
			}
			rightErr := d.submitReplayedBatch(ctx, target, batch[mid:])
			if rightErr != nil && !errors.Is(rightErr, satellite.ErrQuarantineBatch) {
				return rightErr
			}
			if leftErr != nil {
				return leftErr
			}
			return rightErr
		}
		d.errors.Add(1)
		d.logger.Warn("quarantining oversized single spooled check result (HTTP 413)",
			"scheduler", target, "request_id", batch[0].RequestID, "err", err)
		return satellite.ErrQuarantineBatch
	}
	if isPermanentSpooledError(err) {
		d.errors.Add(1)
		d.logger.Warn("quarantining permanently rejected spooled check batch",
			"scheduler", target, "count", len(batch), "status", rpc.HTTPStatusCode(err), "err", err)
		return satellite.ErrQuarantineBatch
	}
	return err
}

// replayProgress remembers which Schedulers have the oldest batch of the spool.
type replayProgress struct {
	key  replayKey
	sent map[string]bool
}

type replayKey struct {
	requestID string
	checkTime time.Time
}

func (d *Daemon) runSpoolReplayLoop(ctx context.Context) {
	interval := max(d.opts.PollInterval*2, 100*time.Millisecond)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if d.spool.Pending() == 0 {
				continue
			}
			rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			replayed, err := d.DrainSpoolOnce(rCtx)
			cancel()
			if replayed > 0 {
				d.logger.Info("replayed spooled check results after link recovery", "replayed", replayed, "remaining", d.spool.Pending())
			} else if err != nil && ctx.Err() == nil {
				d.logger.Debug("spool replay still waiting on scheduler link", "pending", d.spool.Pending(), "err", err)
			}
		}
	}
}

func (d *Daemon) isExternal(j job) bool {
	r, ok := d.runner.(externalRunner)
	return !ok || r.IsExternal(j.req)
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

// giveToWorker has a registered worker run a check, when one wants it.
func (d *Daemon) giveToWorker(ctx context.Context, req domain.CheckRequest) (domain.CheckResult, bool) {
	if d.opts.Workers.Empty() {
		return domain.CheckResult{}, false
	}
	args := req.CommandArgs
	if len(args) == 0 {
		args, _ = macro.SplitCommandLine(req.CommandLine) //nolint:errcheck // the runner reports it
	}
	if len(args) == 0 {
		return domain.CheckResult{}, false
	}
	r, ok := d.runner.(interface{ HasBuiltin(name string) bool })
	return d.opts.Workers.Run(ctx, req, args, !ok || !r.HasBuiltin(args[0]))
}

func (d *Daemon) runCheck(execCtx context.Context, req domain.CheckRequest) domain.CheckResult {
	if res, ok := d.giveToWorker(execCtx, req); ok {
		return res
	}
	if len(req.CommandArgs) > 0 && len(req.Env) == 0 {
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

func (d *Daemon) activePollTargets() []string {
	d.mu.RLock()
	active := d.active
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	return satellite.ActivePollTargets(active, scheds, d.opts.Realm)
}

func (d *Daemon) leaseFrom(ctx context.Context, schedURL string, most int) []job {
	le, se := d.epochsForSchedulerURL(schedURL)
	waitDur := satellite.LongPollWait(d.opts.PollInterval)
	leaseCtx, cancel := context.WithTimeout(ctx, 3*time.Second+waitDur)
	defer cancel()
	resp, err := d.client.LeaseChecks(leaseCtx, schedURL, rpc.LeaseChecksRequest{
		PollerName:     d.opts.Name,
		Realm:          d.opts.Realm,
		Tags:           d.opts.Tags,
		Max:            most,
		WaitMs:         int(waitDur.Milliseconds()),
		LeaderEpoch:    le,
		SchedulerEpoch: se,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Debug("lease checks failed", "scheduler", schedURL, "err", err)
		}
		return nil
	}
	jobs := make([]job, len(resp.Checks))
	for i, chk := range resp.Checks {
		jobs[i] = job{schedURL: schedURL, req: chk}
	}
	return jobs
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	execCount := d.executed.Load()
	var avgMs float64
	if execCount > 0 {
		avgMs = float64(d.totalNs.Load()) / float64(execCount) / 1e6
	}
	bytesSent, rawSent, bytesRecv := d.client.BandwidthStats()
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
			BytesSent:      bytesSent,
			BytesReceived:  bytesRecv,
			RawBytesSent:   rawSent,
			SpoolPending:   d.spool.Pending(),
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
	if err := rpc.DecodeConfig(w, r, &req); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	if !d.ApplyConfig(req) {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ApplyConfig applies a pushed or pulled PushConfigRequest with leader-epoch monotonicity.
func (d *Daemon) ApplyConfig(req rpc.PushConfigRequest) bool {
	maxSchedEpoch, activeURLs := satellite.ExtractActiveSchedulerTargets(req)

	d.mu.Lock()
	curLeader := d.leaderEpoch.Load()
	if (curLeader > 0 && req.LeaderEpoch <= 0) || req.LeaderEpoch < curLeader {
		d.mu.Unlock()
		return false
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
		satellite.PruneIfLatest(&d.pruneMu, &d.prunedGen, gen, hub.prune, activeURLs)
	}
	return true
}
