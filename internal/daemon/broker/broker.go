// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/queryhandler"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultIngestLeaseTTL       = 10 * time.Second
	defaultBrokPollPeriod       = 200 * time.Millisecond
	defaultArbiterVerify        = 5 * time.Second
	arbiterProbeTimeout         = 2 * time.Second
	finalDrainTimeout           = 500 * time.Millisecond
	defaultShutdownDrainTimeout = 5 * time.Second
	maxBrokRetries              = 3
	leaseReleaseTimeout         = 2 * time.Second
)

// Options configures a Broker daemon.
type Options struct {
	Name               string
	Realm              string
	RealmFilterEnabled bool // when true and Realm != "All", ingest only schedulers matching Realm/HostedRealms
	Address            string
	Port               int
	Token              string
	TLS                rpc.TLSConfig
	AuthOptions        rpc.AuthOptions
	Version            string
	ArbiterURL         string
	ArbiterURLs        []string
	PollInterval       time.Duration
	IngestLeaseTTL     time.Duration
	RetentionPolicy    store.RetentionPolicy
	RetentionInterval  time.Duration
	Modules            []BrokerModule
	EnabledModules     []string
	ModuleConfigs      map[string]map[string]any
	// AllowExternalPlugins and AllowedPluginDir apply to host_perfdata_file_processing_command and
	// to its counterpart for services.
	AllowExternalPlugins bool
	AllowedPluginDir     string
	// DiscoveryPolicy tells which addresses the scheduled sources may reach, as for a source run from
	// the API. Empty, it refuses private addresses.
	DiscoveryPolicy netguard.Policy
	// Workers may run the checks of the Poller of the same program, nil when there is none.
	Workers *queryhandler.Workers
	// QuerySocketServed tells that a query handler already has its own socket.
	QuerySocketServed bool
	Store             store.Store
	Clock             clock.Clock
	Logger            *slog.Logger
}

type schedPollerHandle struct {
	endpoint  rpc.PeerEndpoint
	stopCh    chan struct{}
	stopMu    sync.Mutex
	stopped   bool
	stopTimer *time.Timer
	cancel    context.CancelFunc
	done      chan struct{}
}

func (h *schedPollerHandle) stopWithFinalDrain() {
	h.stopMu.Lock()
	defer h.stopMu.Unlock()
	if h.stopped {
		return
	}
	h.stopped = true
	close(h.stopCh)
	h.stopTimer = time.AfterFunc(finalDrainTimeout, h.cancel)
}

func (h *schedPollerHandle) cleanup() {
	h.stopMu.Lock()
	t := h.stopTimer
	h.stopTimer = nil
	h.stopMu.Unlock()
	if t != nil {
		t.Stop()
	}
	h.cancel()
}

// Daemon implements the Fushinban Broker role: consumes Broks concurrently from all
// active Schedulers on independent loops, elects a single ingestor per Scheduler via
// LeaseStore, persists broks & durable cursors in single fenced transactions, tracks topology
// from the active Arbiter, fans out live events over SSE (including coalesced multi-Broker
// EventBus sync), dispatches broks to isolated BrokerModules, and routes operator commands.
type Daemon struct {
	opts            Options
	instanceID      string
	retentionPolicy store.RetentionPolicy
	clk             clock.Clock
	logger          *slog.Logger
	store           store.Store
	client          *rpc.Client
	startedAt       time.Time
	slaNext         sla.ConfiguredTarget // where EvaluateSLAOnce goes on; it does not run twice at the same time
	slaCfg          slaConfigCache       // parsed SLA targets cached by config_hash
	slaChunkSize    int                  // optional override for tests (0 = defaultSLAEvalChunkSize)

	mu                sync.RWMutex
	active            bool
	configPushed      bool
	configHash        string
	leaderEpoch       atomic.Int64
	arbiterURL        string
	arbiterURLs       []string
	arbiterVerifiedAt time.Time
	arbiterVerifyTTL  time.Duration
	schedulers        []rpc.PeerEndpoint
	receivers         []rpc.PeerEndpoint
	hostRoutes        map[string]string
	// schedState stores cohesive per-scheduler ingestion state (cursor, epoch,
	// held lease key, cold-start flag, and poison-pill retry count), protected by
	// d.mu. Ingestion cycles for a given scheduler are serialized by schedLocks[name]
	// (lock order: schedLocks[name] -> d.mu) and sync back into schedState only at
	// lease/cursor/batch transaction boundaries.
	schedState     map[string]schedIngestState
	schedLocks     map[string]*sync.Mutex
	savedConfig    string
	edgesCacheHash string
	edgesCache     []graph.Edge
	cfgCacheHash   string
	cfgCache       []byte
	catalog        catalogCache
	sfGroup        singleflight.Group

	schedCh          chan struct{}
	recurringMu      sync.Mutex
	recurringCh      chan struct{}
	recurringSettled map[recurringWindowKey]recurringScheduleSig

	subMu           sync.RWMutex
	subscribers     map[chan StreamEvent]struct{}
	subCount        atomic.Int32
	subsClosed      bool
	localSSEDropped atomic.Int64

	busQueue        chan StreamEvent
	busDropped      atomic.Int64
	busResyncNeeded atomic.Bool

	modMu           sync.RWMutex
	modCtx          context.Context
	nagiosFiles     nagiosFiles
	nerd            nerd
	modCancel       context.CancelFunc
	modClosed       bool
	moduleFactories map[string]func() BrokerModule
	modules         map[string]*moduleRunner
	dispatchDropped atomic.Int64

	topoSynced   atomic.Bool
	running      atomic.Bool
	draining     atomic.Bool
	processed    atomic.Int64
	errors       atomic.Int64
	deadLettered atomic.Int64
	unknownBroks atomic.Int64
	ingest       ingestWatch
}

// New constructs a Broker daemon, failing closed if RPC TLS configuration is invalid.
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
	if opts.RetentionInterval == 0 {
		opts.RetentionInterval = time.Hour
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultBrokPollPeriod
	}
	if opts.IngestLeaseTTL <= 0 {
		opts.IngestLeaseTTL = defaultIngestLeaseTTL
	}
	retPolicy := opts.RetentionPolicy
	if retPolicy == (store.RetentionPolicy{}) {
		retPolicy = store.DefaultRetentionPolicy()
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "broker")

	// Fail closed on TLS configuration errors; never fall back to plaintext HTTP.
	clientToken := rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleBroker), opts.Token)
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:        clientToken,
		Timeout:      10 * time.Second,
		TLS:          opts.TLS,
		Role:         string(domain.RoleBroker),
		GzipRequests: true,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize broker RPC TLS client: %w", err)
	}

	arbURLs := mergeArbiterURLs(nil, opts.ArbiterURL, opts.ArbiterURLs...)
	primaryArb := strings.TrimRight(strings.TrimSpace(opts.ArbiterURL), "/")
	if primaryArb == "" && len(arbURLs) > 0 {
		primaryArb = arbURLs[0]
	}

	modCtx, modCancel := context.WithCancel(context.Background())

	d := &Daemon{
		opts:             opts,
		instanceID:       uuid.New().String(),
		retentionPolicy:  retPolicy,
		clk:              opts.Clock,
		logger:           logger,
		store:            opts.Store,
		client:           client,
		startedAt:        opts.Clock.Now(),
		arbiterURL:       primaryArb,
		arbiterURLs:      arbURLs,
		arbiterVerifyTTL: defaultArbiterVerify,
		hostRoutes:       make(map[string]string),
		schedState:       make(map[string]schedIngestState),
		schedLocks:       make(map[string]*sync.Mutex),
		schedCh:          make(chan struct{}, 1),
		recurringCh:      make(chan struct{}, 1),
		recurringSettled: make(map[recurringWindowKey]recurringScheduleSig),
		subscribers:      make(map[chan StreamEvent]struct{}),
		busQueue:         make(chan StreamEvent, memlimit.Scale(eventBusQueueCap)),
		modCtx:           modCtx,
		modCancel:        modCancel,
		moduleFactories:  make(map[string]func() BrokerModule),
		modules:          make(map[string]*moduleRunner),
	}

	for _, mod := range opts.Modules {
		if regErr := d.RegisterModule(mod); regErr != nil {
			logger.Warn("skipping failed initial broker module", "err", regErr)
		}
	}
	if len(opts.EnabledModules) > 0 {
		if enErr := d.EnableModules(opts.EnabledModules); enErr != nil {
			logger.Warn("some enabled broker modules failed to initialize", "err", enErr)
		}
	}

	return d, nil
}

func (d *Daemon) isStandby() bool {
	d.mu.RLock()
	standby := d.configPushed && !d.active
	d.mu.RUnlock()
	return standby
}

func (d *Daemon) isSchedulerActiveLocked(name string) bool {
	if d.configPushed && !d.active {
		return false
	}
	for _, s := range d.schedulers {
		if s.Name == name && s.Active && s.BaseURL() != "" {
			return true
		}
	}
	return false
}

func (d *Daemon) pruneSchedulerLock(name string, lock *sync.Mutex) {
	if lock == nil {
		return
	}
	d.mu.Lock()
	if cur, ok := d.schedLocks[name]; ok && cur == lock && !d.isSchedulerActiveLocked(name) {
		delete(d.schedLocks, name)
	}
	d.mu.Unlock()
}

func (d *Daemon) maxSchedulerEpochLocked() int64 {
	var maxEpoch int64
	for _, st := range d.schedState {
		if st.schedulerEpoch > maxEpoch {
			maxEpoch = st.schedulerEpoch
		}
	}
	return maxEpoch
}

func (d *Daemon) Store() store.Store { return d.store }

// DeadLettered returns the number of poison-pill broks skipped after exhausting retries.
func (d *Daemon) DeadLettered() int64 { return d.deadLettered.Load() }

// DroppedPublish returns the number of EventBus events dropped due to queue saturation.
func (d *Daemon) DroppedPublish() int64 { return d.busDropped.Load() }

// DroppedDispatch returns the number of brok batches dropped when a BrokerModule queue was full.
func (d *Daemon) DroppedDispatch() int64 { return d.dispatchDropped.Load() }

// DroppedLocalSSE returns the number of SSE events dropped for slow local subscribers.
func (d *Daemon) DroppedLocalSSE() int64 { return d.localSSEDropped.Load() }

// Ready checks whether the Broker is ready to serve traffic (satisfies api.BrokerReadiness).
func (d *Daemon) Ready(ctx context.Context) error {
	if d.isStopped() || d.draining.Load() {
		return errors.New("broker has shut down")
	}
	if d.store == nil {
		return errors.New("broker store not configured")
	}
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := d.store.Ping(pingCtx); err != nil {
		return fmt.Errorf("broker store ping failed: %w", err)
	}

	d.mu.RLock()
	hasClusterTargets := len(d.arbiterURLs) > 0 || d.arbiterURL != "" || len(d.schedulers) > 0
	active := d.active
	configPushed := d.configPushed
	d.mu.RUnlock()

	if hasClusterTargets && !active && !configPushed && !d.topoSynced.Load() {
		return errors.New("broker awaiting initial config push or topology sync")
	}
	return nil
}

// rpcReady reports liveness/readiness for the Broker's RPC /readyz probe.
// It stays ready (200 OK) whenever initialized and not draining/stopped (and
// when a Store is configured, checks store Ping).
func (d *Daemon) rpcReady() bool {
	if d.isStopped() || d.draining.Load() {
		return false
	}
	if d.store != nil {
		pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := d.store.Ping(pingCtx)
		cancel()
		return err == nil
	}
	return true
}

// DrainForShutdown marks the Broker as draining and performs a bounded final
// poll/flush across all active Schedulers (waiting behind any in-flight ingest
// cycles via per-scheduler locks) up to timeout before HTTP/RPC shutdown.
func (d *Daemon) DrainForShutdown(ctx context.Context, timeout time.Duration) error {
	d.draining.Store(true)
	if timeout <= 0 {
		timeout = defaultShutdownDrainTimeout
	}
	drainCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		d.pollBroks(drainCtx)
	}()

	select {
	case <-done:
	case <-drainCtx.Done():
		return drainCtx.Err()
	}

	if d.running.Load() && d.store != nil && len(d.busQueue) > 0 {
		busDeadline := time.Now().Add(100 * time.Millisecond)
		if dl, ok := drainCtx.Deadline(); ok && dl.Before(busDeadline) {
			busDeadline = dl
		}
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for len(d.busQueue) > 0 && time.Now().Before(busDeadline) {
			select {
			case <-drainCtx.Done():
				return drainCtx.Err()
			case <-ticker.C:
			}
		}
	}
	return drainCtx.Err()
}

// Run polls broks from each active Scheduler on its own independent goroutine,
// runs the coalesced multi-Broker EventBus publisher & subscriber, polls topology
// from the active Arbiter, and runs periodic retention maintenance.
func (d *Daemon) Run(ctx context.Context) error {
	d.running.Store(true)
	defer d.running.Store(false)
	defer d.client.CloseIdleConnections()
	defer d.closeAllSubscribers()
	defer d.CloseModules()
	defer d.closeNagiosFiles()
	defer d.releaseAllHeldLeases(context.WithoutCancel(ctx))

	var wg sync.WaitGroup
	if d.store != nil {
		wg.Add(2)
		go func() {
			defer wg.Done()
			d.runEventBusSubscriber(ctx)
		}()
		go func() {
			defer wg.Done()
			d.runEventBusPublisher(ctx)
		}()
	}

	wg.Go(func() {
		topoTicker := time.NewTicker(2 * time.Second)
		defer topoTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-topoTicker.C:
				d.pollTopology(ctx)
				d.retryNagiosFiles() //nolint:contextcheck // modules live as long as the Broker
			}
		}
	})

	if d.store != nil {
		wg.Go(func() {
			d.runSLAEvaluator(ctx)
		})
		wg.Go(func() {
			d.runCollectorScheduler(ctx)
		})
		wg.Go(func() {
			d.runRecurringDowntimeReconciler(ctx)
		})
	}

	if d.store != nil && d.opts.RetentionInterval > 0 {
		wg.Go(func() {
			retTicker := time.NewTicker(d.opts.RetentionInterval)
			defer retTicker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-retTicker.C:
					if stats, err := d.store.RunRetentionMaintenance(ctx, d.retentionPolicy); err != nil {
						if ctx.Err() == nil {
							d.logger.Warn("retention maintenance failed", "err", err)
						}
					} else {
						d.logger.Info("retention maintenance completed",
							"rolled_up", stats.RolledUpLastRun,
							"pruned", stats.PrunedLastRun,
							"perfdata_rows", stats.PerfdataRows,
						)
					}
				}
			}
		})
	}

	workers := make(map[string]*schedPollerHandle)
	drainingDone := make(map[string]chan struct{})
	reconcile := func() {
		for name, ch := range drainingDone {
			select {
			case <-ch:
				delete(drainingDone, name)
			default:
			}
		}

		d.mu.RLock()
		standby := d.configPushed && !d.active
		scheds := filterSchedulersByRealm(d.opts.Realm, d.opts.RealmFilterEnabled, d.schedulers)
		d.mu.RUnlock()

		current := make(map[string]rpc.PeerEndpoint, len(workers))
		for name, h := range workers {
			current[name] = h.endpoint
		}
		diff := diffSchedulerWorkers(current, standby, scheds)

		for _, name := range diff.Stop {
			handle := workers[name]
			handle.stopWithFinalDrain()
			drainingDone[name] = handle.done
			delete(workers, name)
		}

		var replacedDone map[string]chan struct{}
		for _, ep := range diff.Restart {
			handle := workers[ep.Name]
			handle.cancel()
			if replacedDone == nil {
				replacedDone = make(map[string]chan struct{})
			}
			replacedDone[ep.Name] = handle.done
			delete(workers, ep.Name)
		}

		startPoller := func(ep rpc.PeerEndpoint) {
			wCtx, wCancel := context.WithCancel(ctx)
			done := make(chan struct{})
			stopCh := make(chan struct{})
			prevDone := replacedDone[ep.Name]
			if prevDone == nil {
				prevDone = drainingDone[ep.Name]
				delete(drainingDone, ep.Name)
			}
			h := &schedPollerHandle{
				endpoint: ep,
				stopCh:   stopCh,
				cancel:   wCancel,
				done:     done,
			}
			workers[ep.Name] = h
			wg.Add(1)
			go func(target rpc.PeerEndpoint, handle *schedPollerHandle, wCtx context.Context, done, waitPrev chan struct{}) {
				defer close(done)
				defer wg.Done()
				defer handle.cleanup()
				if waitPrev != nil {
					select {
					case <-waitPrev:
					case <-wCtx.Done():
						return
					case <-handle.stopCh:
						select {
						case <-waitPrev:
						case <-wCtx.Done():
						}
						return
					}
				}
				d.runSchedulerPoller(wCtx, target, handle.stopCh)
			}(ep, h, wCtx, done, prevDone)
		}

		for _, ep := range diff.Restart {
			startPoller(ep)
		}
		for _, ep := range diff.Start {
			startPoller(ep)
		}
	}

	reconcile()

	for {
		select {
		case <-ctx.Done():
			for _, handle := range workers {
				handle.cancel()
			}
			wg.Wait()
			return nil
		case <-d.schedCh:
			reconcile()
		}
	}
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	var cs outputcodec.CodecStats
	if cp, ok := d.store.(store.OutputCodecProvider); ok && cp.OutputCodec() != nil {
		cs = cp.OutputCodec().Stats()
	}
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleBroker,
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
			BroksProcessed:              d.processed.Load(),
			IngestLagSeconds:            d.IngestLag().Seconds(),
			Errors:                      d.errors.Load(),
			OutputDictCount:             cs.DictCount,
			OutputEncodeDictTotal:       cs.EncodeDictHits,
			OutputEncodeStandaloneTotal: cs.EncodeStandalone,
			OutputBytesInTotal:          cs.BytesIn,
			OutputBytesOutTotal:         cs.BytesOut,
			OutputDictTrainTotal:        cs.TrainSuccess,
			OutputDictTrainFailures:     cs.TrainFailures,
		},
	}
}
