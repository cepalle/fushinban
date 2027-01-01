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
	"uuid"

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

	// DefaultMaxAlerts does not follow the machine: it protects the mail server.
	DefaultMaxAlerts = 16
)

type argsNotifier interface {
	SendArgs(ctx context.Context, argv []string, req domain.NotificationRequest) domain.NotificationResult
}

// Options configures a Reactionner daemon.
type Options struct {
	Name            string
	Realm           string
	Tags            []string
	Address         string
	Port            int
	Passive         bool
	ArbiterURLs     []string // outbound check-in URLs for passive DMZ mode (zero inbound ports)
	CheckinInterval time.Duration
	Token           string
	TLS             rpc.TLSConfig
	AuthOptions     rpc.AuthOptions
	Version         string
	MaxAlerts       int // alerts sent at the same time, 0 for DefaultMaxAlerts
	PollInterval    time.Duration
	DrainTimeout    time.Duration
	Notifier        plugins.Notifier
	Clock           clock.Clock
	Logger          *slog.Logger
}

// Daemon implements the Shinken Reactionner role: leases notification actions
// and event handlers concurrently from active Schedulers, sends a bounded number
// of them at the same time, and returns results via per-scheduler independent flush queues.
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

	sent   atomic.Int64
	errors atomic.Int64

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
	if opts.MaxAlerts <= 0 {
		opts.MaxAlerts = DefaultMaxAlerts
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = pollTickPeriod
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = defaultDrainTimeout
	}
	if opts.CheckinInterval <= 0 {
		opts.CheckinInterval = 5 * time.Second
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

	return &Daemon{
		opts:      opts,
		clk:       opts.Clock,
		logger:    logger,
		notifier:  opts.Notifier,
		client:    client,
		startedAt: opts.Clock.Now(),

		instanceID: uuid.New().String(),
		ledger:     newLedger(opts.Clock),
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

	flusher := newSchedulerActionHub(d, ctx, flushCtx, max(actionQueueCapacity, d.opts.MaxAlerts*satellite.JobsPerSlot))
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

	satellite.NewPool(satellite.PoolConfig[actionJob]{
		Slots:        d.opts.MaxAlerts,
		TakesSlot:    func(actionJob) bool { return true },
		PollPeriod:   d.opts.PollInterval,
		DrainTimeout: d.opts.DrainTimeout,
		Targets: func() []string {
			d.ledger.maybeSweep()
			return d.activePollTargets()
		},
		Lease:        d.leaseFrom,
		Run:          func(j actionJob) { d.executeAction(execCtx, j, flusher) },
		Discard:      func(j actionJob) { d.returnUnsent(j, flusher) },
		CancelRun:    execCancel,
		CloseFlusher: flusher.closeAndWait,
		CancelFlush:  flushCancel,
	}).Run(ctx)
	bgWG.Wait()
	return nil
}

// CheckinOnce performs one outbound check-in against configured Arbiters so a passive
// DMZ Reactionner pulls Scheduler endpoints without exposing any inbound listener.
func (d *Daemon) CheckinOnce(ctx context.Context) error {
	if len(d.opts.ArbiterURLs) == 0 {
		return nil
	}
	info := d.Info()
	req := rpc.SatelliteCheckinRequest{Info: info, ConfigHash: info.ConfigHash}
	var lastErr error
	for _, arbURL := range d.opts.ArbiterURLs {
		resp, err := d.client.CheckinSatellite(ctx, arbURL, req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.Config != nil {
			_ = d.ApplyConfig(*resp.Config)
		}
		return nil
	}
	return lastErr
}

func (d *Daemon) runPassiveCheckinLoop(ctx context.Context) {
	if err := d.CheckinOnce(ctx); err != nil && ctx.Err() == nil {
		d.logger.Debug("initial passive reactionner checkin failed", "err", err)
	}
	ticker := time.NewTicker(d.opts.CheckinInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := d.CheckinOnce(cCtx); err != nil && ctx.Err() == nil {
				d.logger.Debug("passive reactionner checkin failed", "err", err)
			}
			cancel()
		}
	}
}

// returnUnsent gives an alert back to its Scheduler, which hands it to another Reactionner.
func (d *Daemon) returnUnsent(j actionJob, flusher *schedulerActionHub) {
	if j.act.Kind == domain.NotificationKindFollowUp {
		return
	}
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
	res := d.sendAction(execCtx, j.act)
	if j.act.Kind == domain.NotificationKindFollowUp {
		if res.Success {
			d.sent.Add(1)
		} else if execCtx.Err() == nil {
			d.errors.Add(1)
			d.logger.Warn("a command that follows checks failed", "command", j.act.CommandName,
				"host", j.act.HostName, "service", j.act.ServiceDesc, "err", res.Error, "output", res.Output)
		}
		return
	}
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

func (d *Daemon) leaseFrom(ctx context.Context, schedURL string, most int) []actionJob {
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
		Max:             most,
		WaitMs:          int(waitDur.Milliseconds()),
		LeaderEpoch:     le,
		SchedulerEpoch:  se,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
		}
		return nil
	}
	flusher := d.flusher.Load()
	jobs := make([]actionJob, 0, len(resp.Actions))
	for _, act := range resp.Actions {
		if act.Kind == domain.NotificationKindFollowUp { // handed over once, nothing to remember
			jobs = append(jobs, actionJob{schedURL: schedURL, act: act})
			continue
		}
		isNew, previous := d.ledger.receive(act.ID)
		if !isNew {
			if previous != nil && flusher != nil {
				flusher.enqueue(schedURL, *previous)
			}
			continue
		}
		jobs = append(jobs, actionJob{schedURL: schedURL, act: act})
	}
	return jobs
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	bytesSent, rawSent, bytesRecv := d.client.BandwidthStats()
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
			ActionsSent:   d.sent.Load(),
			Errors:        d.errors.Load(),
			BytesSent:     bytesSent,
			BytesReceived: bytesRecv,
			RawBytesSent:  rawSent,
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
		d.pruneMu.Lock()
		if gen >= d.prunedGen {
			d.prunedGen = gen
			hub.prune(activeURLs)
		}
		d.pruneMu.Unlock()
	}
	return true
}
