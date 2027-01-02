// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/timeperiod"
	"github.com/cepalle/fushinban/internal/trigger"
)

const (
	defaultLeaseTimeout         = 30 * time.Second
	defaultStartupSpread        = 3 * time.Second
	startupChecksPerSecond      = 2000
	defaultHydrationTimeout     = 30 * time.Second
	defaultHeartbeatLeaseTTL    = 15 * time.Second
	defaultMaxActionQueue       = 65536
	defaultMaxNotificationTries = 5
	brokerHydrationHedgeDelay   = 250 * time.Millisecond
)

var (
	// ErrStaleEpoch is returned when an RPC carries a fencing epoch older than the Scheduler's current epoch.
	ErrStaleEpoch = errors.New("stale fencing epoch")
	// ErrInactive is returned when a live mutation/read endpoint is called on a demoted/inactive Scheduler.
	ErrInactive = errors.New("scheduler is inactive")
	// ErrHostNotOwned is returned when a host-scoped command or passive check targets a host not assigned to this Scheduler.
	ErrHostNotOwned = errors.New("host not owned by this scheduler")
	// ErrNotFound is returned when a command references a missing service, downtime, or contact downtime.
	ErrNotFound = errors.New("not found")
	// ErrHydrationFailed is returned when retention hydration fails across all configured Brokers.
	ErrHydrationFailed = errors.New("retention hydration failed across all configured brokers")
)

// Options configures a Scheduler daemon.
type Options struct {
	Name                    string
	Realm                   string
	Address                 string
	Port                    int
	Token                   string
	TLS                     rpc.TLSConfig
	AuthOptions             rpc.AuthOptions
	Version                 string
	Clock                   clock.Clock
	Logger                  *slog.Logger
	SuppressImpactAlerts    bool
	MaxBroks                int
	MaxBrokBytes            int64
	MaxActionQueue          int
	MaxNotificationAttempts int
	HydrationTimeout        time.Duration
	HeartbeatLeaseTTL       time.Duration
	// Outbox is the register shared with the other Schedulers. Without it, alerts sent by a
	// Scheduler that is being replaced cannot be told from those of its replacement.
	Outbox store.NotificationOutboxStore
	// StateDir is where a Scheduler known to be alone records the alerts it sends while the
	// Outbox is unreachable. When empty, alerts wait for the Outbox.
	StateDir string
	// OutputCodec optionally injects a shared outputcodec.Codec (e.g. in AllInOne clusters).
	// When nil, the Scheduler creates and owns its own codec instance.
	OutputCodec *outputcodec.Codec
	// DisableOutputMutualization acts as a runtime kill-switch disabling Zstd/template output compaction and sidecars.
	DisableOutputMutualization bool
}

// configCatalog holds immutable compiled configuration objects, indexes, BP rules, and dependency
// graph metadata for the active RealmConfigSlice. Guarded by Daemon.mu.
type configCatalog struct {
	configHash       string
	intervalLength   int
	globalSettings   domain.GlobalSettings
	userMacros       map[string]string
	commands         map[string]domain.Command
	contacts         map[string]domain.Contact
	contactGrps      map[string]domain.ContactGroup
	contactGrpPtrs   map[string]*domain.ContactGroup
	contactSums      contactSummaries
	hostGroups       map[string]domain.HostGroup
	svcGroups        map[string]domain.ServiceGroup
	notificationWays map[string]domain.NotificationWay
	triggers         map[string]domain.Trigger
	compiledTriggers map[string]*trigger.CompiledTrigger
	compiledCmds     map[string]*macro.CompiledCommand
	periods          *timeperiod.Evaluator
	hostDeps         []domain.HostDependency
	svcDeps          []domain.ServiceDependency
	hostDepsByDep    map[string][]domain.HostDependency
	svcDepsByDep     map[domain.ServiceKey][]domain.ServiceDependency
	hostEscs         map[string][]domain.HostEscalation
	svcEscs          map[domain.ServiceKey][]domain.ServiceEscalation
	serviceParents   map[domain.ServiceKey][]domain.ServiceKey
	hostChildren     map[string][]string
	hostDepth        map[string]int
	location         *time.Location // that use_timezone designates
	checkMods        map[string]domain.CheckModulation
	resultMods       map[string]domain.ResultModulation
	biMods           map[string]domain.BusinessImpactModulation
	macroMods        map[string]domain.MacroModulation
	biModHosts       []string
	biModSvcs        []domain.ServiceKey
	lastBIModMinute  int64

	hostCfg         map[string]domain.Host
	svcCfg          map[domain.ServiceKey]domain.Service
	sortedHosts     []string
	hostServices    map[string][]string
	depGraph        *graph.DependencyGraph
	dirtyGraphHosts map[string]struct{}
	dirtyGraphSvcs  map[domain.ServiceKey]struct{}
	suppressedNodes map[checkKey]struct{}
	// maintenanceObjects are the objects that each maintenance_period is for.
	maintenanceObjects map[string][]checkKey
	// maintenanceProbed are the objects that have a maintenance check.
	maintenanceProbed []checkKey
	ruleBook
}

// checkEngine owns live monitoring state, scheduling queues, freshness tracking, and operational
// annotations (downtimes, acknowledgements, comments). Guarded by Daemon.mu.
type checkEngine struct {
	checkQueue
	// maintenanceChecks are the checks that tell whether an object is in maintenance.
	maintenanceChecks checkQueue
	downtimeBook
	lastSnapshots map[checkKey]time.Time
	ackBook
	operatorSettings

	hosts                map[string]*domain.HostStatus
	svcs                 map[domain.ServiceKey]*domain.ServiceStatus
	comments             map[string]domain.Comment
	counts               stateCounts
	ids                  idSequence
	freshHosts           []string
	freshSvcs            []domain.ServiceKey
	lastFreshnessTrigger map[checkKey]time.Time
	lastHostFreshnessRun time.Time
	lastSvcFreshnessRun  time.Time
	lastNotifTimerCheck  time.Time
	unservedWarnedAt     map[workRoute]time.Time
	pendingParentHeld    map[string]struct{}
	// blind are the objects checked without knowing their past, because neither the Brokers nor
	// the register answered.
	blind       map[checkKey]bool
	checkWakeCh chan struct{}
	// lastTick is when the clock was last looked at, and lastSmoothing when checks were spread.
	lastTick      time.Time
	lastSmoothing time.Time
}

// alertCoord owns notification queuing, distributed alert fencing ownership, degraded hydration
// state, and the background outbox register. Alert queue and ownership fields are guarded by
// Daemon.mu; register has its own leaf locks and never acquires Daemon.mu.
type alertCoord struct {
	alerts alertQueue
	follow followUps

	// alone is set by the Arbiter when no other Scheduler can exist for these hosts.
	alone bool
	// owned is what the register last answered about the hosts of this process, and disowned
	// is set when it later refused an alert because another process owns the host.
	owned           ownership
	disowned        bool
	needsHydration  bool
	lastOutboxSweep time.Time
	arbiterSilent   bool
	// recovered lists the alerts of a previous process whose outcome is unknown, until they
	// are reported.
	recovered    []domain.OutboxEntry
	actionWakeCh chan struct{}

	// register is nil without an Outbox. It has its own leaf locks and never takes Daemon.mu.
	register *alertRegister
}

// outputStore manages compacted short/long plugin outputs, Zstd dictionary synchronization,
// and per-object sidecar deduplication metadata.
// Lock order: Daemon.mu -> {outputMetaMu, brokMetaMu}.
type outputStore struct {
	hostLongOutputs  map[string]storedLongOutput
	hostOutputs      map[string]outputcodec.CompactText
	svcLongOutputs   map[domain.ServiceKey]storedLongOutput
	svcOutputs       map[domain.ServiceKey]outputcodec.CompactText
	outputMetaMu     sync.RWMutex
	hostOutMeta      map[string]outputMeta
	svcOutMeta       map[domain.ServiceKey]outputMeta
	brokMetaMu       sync.Mutex
	hostLastBrokLong map[string]lastBrokLongMeta
	svcLastBrokLong  map[domain.ServiceKey]lastBrokLongMeta
	lastDictETag     string
	dictSyncWarnAt   map[string]time.Time
	brokerURLs       []string
	brokerURLsVal    atomic.Pointer[[]string]
	outputCodec      *outputcodec.Codec
	ownsCodec        bool
	dictSyncCh       chan struct{}
}

// Daemon implements the Fushinban Scheduler role by composing cohesive sub-components:
// configCatalog, checkEngine, alertCoord, outputStore, and brokLog.
//
// Lock acquisition order (strictly top-down across the package):
//
//	configMu -> mu -> {outputMetaMu, brokMetaMu, brokMu, register.mu}
//
// Leaf locks (outputMetaMu, brokMetaMu, brokMu, register.mu) never acquire each other or mu.
// Never perform JSON marshaling or network I/O while holding mu.
type Daemon struct {
	opts      Options
	bootID    string
	clk       clock.Clock
	logger    *slog.Logger
	client    *rpc.Client
	startedAt time.Time

	// configMu serializes ApplyConfig end-to-end (including external Broker retention fetches)
	// so concurrent PushConfig RPCs can never finish out of order.
	configMu sync.Mutex

	// mu protects scheduler runtime state across configCatalog, checkEngine, alertCoord,
	// outputStore maps, and brokLog.lastBrokDone.
	mu          sync.Mutex
	baseCtx     context.Context
	active      bool
	activatedAt time.Time

	configCatalog
	checkEngine
	alertCoord
	outputStore
	brokLog

	// Lock-free health/fencing/telemetry state read by Info() and /rpc/ping without locking.
	activeAtomic           atomic.Bool
	activeGen              atomic.Uint64
	draining               atomic.Bool
	needsHydrationAtomic   atomic.Bool
	watchdogArmed          atomic.Bool
	heartbeatLeaseTTLNano  atomic.Int64
	configHashVal          atomic.Value // string
	leaderEpoch            atomic.Int64
	schedulerEpoch         atomic.Int64
	recordedLeaderEpoch    atomic.Int64
	recordedSchedulerEpoch atomic.Int64
	needsConfig            atomic.Bool
	lastArbiterContactNano atomic.Int64
	reqSeq                 atomic.Uint64

	statChecksScheduled    atomic.Int64
	statChecksExecuted     atomic.Int64
	statChecksInFlight     atomic.Int64
	statActionsQueued      atomic.Int64
	statActionsSent        atomic.Int64
	statBroksEmitted       atomic.Int64
	statHostCount          atomic.Int64
	statServiceCount       atomic.Int64
	statErrors             atomic.Int64
	statStaleResults       atomic.Int64
	statDroppedActions     atomic.Int64
	statDeadLetterActions  atomic.Int64
	statUnconfirmedActions atomic.Int64
	statAlertsHeld         atomic.Int64
	statOverdueChecks      atomic.Int64
	latencyWin             domain.DualLatencyWindow
}

func generateBootID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("boot-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// New creates a Scheduler daemon instance, failing closed if TLS client initialization fails.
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
	if opts.MaxActionQueue <= 0 {
		opts.MaxActionQueue = memlimit.Scale(defaultMaxActionQueue)
	}
	if opts.MaxNotificationAttempts <= 0 {
		opts.MaxNotificationAttempts = defaultMaxNotificationTries
	}
	if opts.HydrationTimeout <= 0 {
		opts.HydrationTimeout = defaultHydrationTimeout
	}

	logger := opts.Logger.With("daemon", opts.Name, "role", "scheduler")

	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:                rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleScheduler), opts.Token),
		Timeout:              opts.HydrationTimeout,
		TLS:                  opts.TLS,
		Role:                 string(domain.RoleScheduler),
		GzipRequests:         true,
		DisableOutputSidecar: opts.DisableOutputMutualization,
	})
	if err != nil {
		return nil, fmt.Errorf("init scheduler rpc tls client: %w", err)
	}

	codec := opts.OutputCodec
	ownsCodec := false
	if codec == nil && !opts.DisableOutputMutualization {
		var codecErr error
		codec, codecErr = outputcodec.NewCodec(outputcodec.CodecOptions{})
		if codecErr != nil {
			return nil, fmt.Errorf("init scheduler output codec: %w", codecErr)
		}
		ownsCodec = true
	}

	d := &Daemon{
		opts:      opts,
		bootID:    generateBootID(),
		clk:       opts.Clock,
		logger:    logger,
		client:    client,
		startedAt: opts.Clock.Now(),
		configCatalog: configCatalog{
			intervalLength:   1,
			lastBIModMinute:  -1,
			location:         time.UTC,
			commands:         make(map[string]domain.Command),
			contacts:         make(map[string]domain.Contact),
			contactGrps:      make(map[string]domain.ContactGroup),
			contactGrpPtrs:   make(map[string]*domain.ContactGroup),
			notificationWays: make(map[string]domain.NotificationWay),
			triggers:         make(map[string]domain.Trigger),
			compiledTriggers: make(map[string]*trigger.CompiledTrigger),
			compiledCmds:     make(map[string]*macro.CompiledCommand),
			hostDepsByDep:    make(map[string][]domain.HostDependency),
			svcDepsByDep:     make(map[domain.ServiceKey][]domain.ServiceDependency),
			hostEscs:         make(map[string][]domain.HostEscalation),
			svcEscs:          make(map[domain.ServiceKey][]domain.ServiceEscalation),
			checkMods:        make(map[string]domain.CheckModulation),
			resultMods:       make(map[string]domain.ResultModulation),
			biMods:           make(map[string]domain.BusinessImpactModulation),
			macroMods:        make(map[string]domain.MacroModulation),
			hostCfg:          make(map[string]domain.Host),
			svcCfg:           make(map[domain.ServiceKey]domain.Service),
			hostServices:     make(map[string][]string),
			dirtyGraphHosts:  make(map[string]struct{}),
			dirtyGraphSvcs:   make(map[domain.ServiceKey]struct{}),
			suppressedNodes:  make(map[checkKey]struct{}),
		},
		checkEngine: checkEngine{
			checkQueue:           newCheckQueue(),
			maintenanceChecks:    newCheckQueue(),
			downtimeBook:         newDowntimeBook(),
			ackBook:              newAckBook(),
			operatorSettings:     newOperatorSettings(),
			hosts:                make(map[string]*domain.HostStatus),
			svcs:                 make(map[domain.ServiceKey]*domain.ServiceStatus),
			comments:             make(map[string]domain.Comment),
			counts:               newStateCounts(),
			ids:                  newIDSequence(opts.Name),
			lastFreshnessTrigger: make(map[checkKey]time.Time),
			unservedWarnedAt:     make(map[workRoute]time.Time),
			pendingParentHeld:    make(map[string]struct{}),
			blind:                make(map[checkKey]bool),
			checkWakeCh:          make(chan struct{}),
		},
		alertCoord: alertCoord{
			alerts:       newAlertQueue(opts.MaxActionQueue),
			follow:       followUps{queue: newAlertQueue(opts.MaxActionQueue)},
			actionWakeCh: make(chan struct{}),
		},
		outputStore: outputStore{
			hostLongOutputs:  make(map[string]storedLongOutput),
			hostOutputs:      make(map[string]outputcodec.CompactText),
			svcLongOutputs:   make(map[domain.ServiceKey]storedLongOutput),
			svcOutputs:       make(map[domain.ServiceKey]outputcodec.CompactText),
			hostOutMeta:      make(map[string]outputMeta),
			svcOutMeta:       make(map[domain.ServiceKey]outputMeta),
			hostLastBrokLong: make(map[string]lastBrokLongMeta),
			svcLastBrokLong:  make(map[domain.ServiceKey]lastBrokLongMeta),
			dictSyncWarnAt:   make(map[string]time.Time),
			outputCodec:      codec,
			ownsCodec:        ownsCodec,
			dictSyncCh:       make(chan struct{}, 1),
		},
		brokLog: newBrokLog(opts.MaxBroks, opts.MaxBrokBytes, opts.Clock.Now()),
	}
	if opts.Outbox != nil {
		d.register = newAlertRegister(opts.Outbox, d.alertOwner(0, 0).ID, opts.Clock, logger)
		if opts.StateDir != "" {
			journal, left, err := openAlertJournal(opts.StateDir, opts.Name)
			if err != nil {
				logger.Warn("no local alert journal: alerts will wait whenever the database is unreachable", "err", err)
			} else {
				d.register.journal = journal
				d.recovered = d.register.recover(left)
			}
		}
	}
	d.configHashVal.Store("")
	if opts.HeartbeatLeaseTTL > 0 {
		d.heartbeatLeaseTTLNano.Store(int64(opts.HeartbeatLeaseTTL))
		d.watchdogArmed.Store(true)
	}
	if d.ownsCodec && d.outputCodec != nil {
		d.outputCodec.SetLoader(d.fetchOutputDictLazy)
	}
	return d, nil
}

func (d *Daemon) setBrokerURLs(urls []string) {
	cp := append([]string(nil), urls...)
	d.brokerURLsVal.Store(&cp)
}

func (d *Daemon) getBrokerURLs() []string {
	if p := d.brokerURLsVal.Load(); p != nil {
		return *p
	}
	return nil
}

func (d *Daemon) notifyCheckWaitersLocked() {
	if d.checkWakeCh != nil {
		close(d.checkWakeCh)
	}
	d.checkWakeCh = make(chan struct{})
}

func (d *Daemon) notifyActionWaitersLocked() {
	if d.actionWakeCh != nil {
		close(d.actionWakeCh)
	}
	d.actionWakeCh = make(chan struct{})
}

// BootID returns the unique random process boot identifier of this Scheduler instance.
func (d *Daemon) BootID() string { return d.bootID }

// Active reports whether this Scheduler is currently active.
func (d *Daemon) Active() bool { return d.activeAtomic.Load() }

// Draining reports whether this Scheduler is currently in Phase 1 ordered drain.
func (d *Daemon) Draining() bool { return d.draining.Load() }

// Degraded reports whether this Scheduler is active in degraded check-only / alerts-held mode
// awaiting Broker retention hydration.
func (d *Daemon) Degraded() bool { return d.needsHydrationAtomic.Load() }

// LeaderEpoch returns the latest accepted Arbiter leader fencing epoch.
func (d *Daemon) LeaderEpoch() int64 { return d.leaderEpoch.Load() }

// SchedulerEpoch returns the latest accepted Scheduler ownership epoch.
func (d *Daemon) SchedulerEpoch() int64 { return d.schedulerEpoch.Load() }

// StaleResults returns the count of rejected stale/unleased active check results.
func (d *Daemon) StaleResults() int64 { return d.statStaleResults.Load() }

// DroppedActions returns the count of shed notifications when the action queue was at capacity.
func (d *Daemon) DroppedActions() int64 { return d.statDroppedActions.Load() }

// UnconfirmedActions returns how many alerts may or may not have been sent.
func (d *Daemon) UnconfirmedActions() int64 { return d.statUnconfirmedActions.Load() }

// DeadLetterActions returns the count of notifications dead-lettered after exhausting retries.
func (d *Daemon) DeadLetterActions() int64 { return d.statDeadLetterActions.Load() }

func (d *Daemon) touchArbiterContact() {
	d.lastArbiterContactNano.Store(d.clk.Now().UnixNano())
}

func (d *Daemon) effectiveHeartbeatLeaseTTL() time.Duration {
	if ttl := time.Duration(d.heartbeatLeaseTTLNano.Load()); ttl > 0 {
		return ttl
	}
	if d.opts.HeartbeatLeaseTTL > 0 {
		return d.opts.HeartbeatLeaseTTL
	}
	if d.watchdogArmed.Load() {
		return defaultHeartbeatLeaseTTL
	}
	return 0
}

// DrainForShutdown enters Drain=true before HTTP shutdown so new check/alert leases stop while
// /rpc/broks and /rpc/actions/results remain open until buffered broks are polled by a Broker
// and in-flight Reactionner action reports finish (or timeout / ctx expires).
func (d *Daemon) DrainForShutdown(ctx context.Context, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	drainCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	d.mu.Lock()
	wasActive := d.active
	d.draining.Store(true)
	d.active = false
	d.activeAtomic.Store(false)
	d.checkQueue, d.maintenanceChecks = newCheckQueue(), newCheckQueue()
	d.alerts.clearWaiting()
	d.follow.queue.clearWaiting()
	prevCommit := d.lastBrokDone
	d.notifyCheckWaitersLocked()
	d.notifyActionWaitersLocked()
	d.syncQueueStatsLocked()
	d.mu.Unlock()

	d.notifyBrokWaiters()

	if prevCommit != nil {
		select {
		case <-prevCommit.done:
		case <-drainCtx.Done():
		}
	}

	targetSeq := d.lastBrokSeq()
	hasPendingBroks := func() bool {
		if !wasActive || d.bufferEmpty() {
			return false
		}
		return d.lastFetchedSeq.Load() < targetSeq
	}
	hasInflightActions := func() bool {
		d.mu.Lock()
		n := len(d.alerts.handed)
		d.mu.Unlock()
		return n > 0
	}

	if hasPendingBroks() || hasInflightActions() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for hasPendingBroks() || hasInflightActions() {
			select {
			case <-drainCtx.Done():
				goto flushReg
			case <-ticker.C:
			}
		}
	}

flushReg:
	if d.register != nil {
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), min(timeout, registerStopTimeout))
		d.register.flush(fctx)
		fcancel()
	}
}

// Close releases resources acquired during New (alert journal lock/handle, owned output codec,
// idle HTTP connections). Safe to call even if Run was never started or already returned.
func (d *Daemon) Close() {
	if d == nil {
		return
	}
	if d.client != nil {
		d.client.CloseIdleConnections()
	}
	if d.ownsCodec && d.outputCodec != nil {
		d.outputCodec.Close()
	}
	if d.register != nil && d.register.journal != nil {
		d.register.journal.close()
	}
}

// Run ticks maintenance (expired leases, downtimes, freshness, BI modulations) and writes the
// alert register until ctx is cancelled.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()
	defer func() {
		if d.ownsCodec && d.outputCodec != nil {
			d.outputCodec.Close()
		}
	}()
	var dictWG sync.WaitGroup
	dictWG.Go(func() {
		d.runDictSyncLoop(ctx)
	})
	defer dictWG.Wait()
	d.mu.Lock()
	d.baseCtx = ctx
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.baseCtx = nil
		d.mu.Unlock()
	}()
	if d.register != nil {
		var writer sync.WaitGroup
		writer.Add(1)
		d.register.running.Store(true)
		go func() {
			defer writer.Done()
			d.runRegisterWriter(ctx)
		}()
		defer func() {
			writer.Wait()
			d.register.running.Store(false)
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), registerStopTimeout)
			defer cancel()
			d.register.flush(fctx)
			if d.register.journal != nil {
				d.register.journal.close()
			}
		}()
	}
	ticker := d.clk.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C():
			d.tick()
		}
	}
}

func (d *Daemon) tick() {
	d.mu.Lock()
	fx := &effects{now: d.clk.Now()}
	var (
		arbiterLog arbiterSilenceLog
		unserved   []unservedTag
	)
	ops, unconfirmedLogs := d.expireHandedAlertsLocked(fx.now, &fx.pending)
	if d.register != nil {
		d.register.record(ops)
	}
	d.noteClockLocked(fx)
	if d.active {
		arbiterLog = d.noteArbiterSilenceLocked(fx.now)
		prevQueued := d.checkHeapCountLocked() + d.maintenanceChecks.checkHeapCountLocked()
		d.requeueExpiredCheckLeasesLocked(fx.now)
		d.maintenanceChecks.requeueExpiredCheckLeasesLocked(fx.now)
		if d.checkHeapCountLocked()+d.maintenanceChecks.checkHeapCountLocked() > prevQueued {
			d.notifyCheckWaitersLocked()
		}
		d.scheduleMaintenanceLocked(fx)
		d.refreshDowntimesLocked(fx, true)
		d.expireAcksLocked(fx)
		d.checkFreshnessLocked(fx)
		d.checkNotificationTimersLocked(fx)
		d.refreshBIModulationsLocked(fx)
		d.refreshRuleMacrosLocked(fx)
		unserved = d.findUnservedTagsLocked(fx.now)
		overdueCutoff := fx.now.Add(-overdueCheckGracePeriod)
		d.statOverdueChecks.Store(d.countOverdueLocked(overdueCutoff) + d.maintenanceChecks.countOverdueLocked(overdueCutoff))
	}
	active := d.active
	d.shrinkHighChurnLocked()
	d.concludeAndUnlock(fx)

	if active {
		d.smoothSchedule(fx.now)
	}

	d.logArbiterSilence(arbiterLog)
	d.logUnconfirmedAlerts(unconfirmedLogs)
	d.logUnservedTags(unserved)
	if d.register != nil && !d.register.running.Load() {
		d.maybeSweepOutbox(d.register.bgCtx)
	}
}

type arbiterSilenceLog struct {
	changed    bool
	silent     bool
	since      time.Time
	alertsHeld bool
}

// noteArbiterSilenceLocked updates silence tracking when the Arbiter stops or resumes
// contacting this Scheduler, returning an event to log outside d.mu.
// Checks go on in the meantime: whether alerts may leave is decided by mayAlertLocked.
func (d *Daemon) noteArbiterSilenceLocked(now time.Time) arbiterSilenceLog {
	silent := d.arbiterLeaseExpiredLocked(now)
	if silent == d.arbiterSilent {
		return arbiterSilenceLog{}
	}
	d.arbiterSilent = silent
	if !silent {
		return arbiterSilenceLog{changed: true, silent: false}
	}
	return arbiterSilenceLog{
		changed:    true,
		silent:     true,
		since:      time.Unix(0, d.lastArbiterContactNano.Load()).UTC(),
		alertsHeld: !d.mayAlertLocked(now),
	}
}

func (d *Daemon) logArbiterSilence(ev arbiterSilenceLog) {
	if !ev.changed {
		return
	}
	if !ev.silent {
		d.logger.Info("arbiter is back")
		return
	}
	d.logger.Warn("no news from the arbiter: checks go on with the last configuration",
		"since", ev.since, "alerts_held", ev.alertsHeld)
}

// checkFreshnessLocked has the objects checked whose last result is too old.
func (d *Daemon) checkFreshnessLocked(fx *effects) {
	gs := &d.globalSettings
	due := func(enabled bool, last time.Time, interval time.Duration) bool {
		return enabled && (interval <= 0 || last.IsZero() || fx.now.Sub(last) >= interval)
	}
	var freshHosts []string
	if len(d.freshHosts) > 0 && due(d.program.CheckHostFreshness, d.lastHostFreshnessRun, gs.HostFreshnessCheckInterval) {
		freshHosts, d.lastHostFreshnessRun = d.freshHosts, fx.now
	}
	var freshSvcs []domain.ServiceKey
	if len(d.freshSvcs) > 0 && due(d.program.CheckServiceFreshness, d.lastSvcFreshnessRun, gs.ServiceFreshnessCheckInterval) {
		freshSvcs, d.lastSvcFreshnessRun = d.freshSvcs, fx.now
	}
	if freshHosts == nil && freshSvcs == nil {
		return
	}
	candidates := evaluateFreshnessCandidates(&freshnessEvalInput{
		now:                  fx.now.Add(-max(gs.AdditionalFreshnessLatency, 0)),
		activatedAt:          d.activatedAt,
		startedAt:            d.startedAt,
		freshHosts:           freshHosts,
		freshSvcs:            freshSvcs,
		hostCfg:              d.hostCfg,
		hosts:                d.hosts,
		svcCfg:               d.svcCfg,
		svcs:                 d.svcs,
		lastFreshnessTrigger: d.lastFreshnessTrigger,
		queuedKeys:           d.queuedKeys,
		leased:               d.leased,
	})
	if len(candidates) == 0 {
		return
	}
	for _, c := range candidates {
		d.lastFreshnessTrigger[c.key] = fx.now
		if cfg, ok := d.configLocked(c.key); ok {
			d.scheduleLocked(c.key, cfg.route, fx.now, true)
			d.publishStatusLocked(c.key, fx)
		}
	}
	d.notifyCheckWaitersLocked()
}

func (d *Daemon) baseContext() context.Context {
	d.mu.Lock()
	ctx := d.baseCtx
	d.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// demoteLocked stops all work. Alerts not handed over yet are left to the register, where the
// next owner of the hosts finds them. Those already handed over are kept until their
// Reactionner reports.
func (d *Daemon) demoteLocked() {
	d.active = false
	d.activeAtomic.Store(false)
	d.activeGen.Add(1)
	d.statOverdueChecks.Store(0)
	d.activatedAt = time.Time{}
	d.arbiterSilent = false
	d.needsHydration = false
	d.needsHydrationAtomic.Store(false)
	d.freshHosts = nil
	d.freshSvcs = nil
	d.lastFreshnessTrigger = make(map[checkKey]time.Time)
	d.pendingParentHeld = make(map[string]struct{})

	d.checkQueue, d.maintenanceChecks = newCheckQueue(), newCheckQueue()
	d.alerts.clearWaiting()
	d.follow.queue.clearWaiting()
	d.lastOutboxSweep = time.Time{}
	d.owned = ownership{}
	d.disowned = false
	d.clearLastBrokLongLocked()
	d.notifyCheckWaitersLocked()
	d.notifyActionWaitersLocked()
	if !d.draining.Load() {
		d.configCatalog = configCatalog{
			configHash:      d.configHash,
			intervalLength:  1,
			lastBIModMinute: -1,
			location:        time.UTC,
			hostCfg:         make(map[string]domain.Host),
			svcCfg:          make(map[domain.ServiceKey]domain.Service),
		}
		d.downtimeBook = newDowntimeBook()
		d.ackBook = newAckBook()
		d.operatorSettings = newOperatorSettings()
		d.hosts = make(map[string]*domain.HostStatus)
		d.svcs = make(map[domain.ServiceKey]*domain.ServiceStatus)
		d.comments = make(map[string]domain.Comment)
		d.counts = newStateCounts()
		d.blind = make(map[checkKey]bool)
		d.dictSyncWarnAt = make(map[string]time.Time)
		d.statHostCount.Store(0)
		d.statServiceCount.Store(0)
		d.clearCompactedOutputsLocked()
		d.clearBrokRing()
	} else {
		d.notifyBrokWaiters()
	}

	d.syncQueueStatsLocked()
}

func (d *Daemon) shrinkHighChurnLocked() {
	d.shrinkLocked()
	d.maintenanceChecks.shrinkLocked()
	d.alerts.shrink()
	d.follow.queue.shrink()
	if len(d.downtimes) == 0 && d.downtimesPeak > shrinkThreshold {
		d.downtimes = make(map[string]domain.Downtime)
		d.downtimesPeak = 0
	}
}

func (d *Daemon) syncQueueStatsLocked() {
	d.needsConfig.Store(d.needsConfigLocked())
	scheduled := int64(d.checkHeapCountLocked() + d.maintenanceChecks.checkHeapCountLocked())
	d.statChecksScheduled.Store(scheduled)
	if scheduled == 0 {
		d.statOverdueChecks.Store(0)
	}
	d.statChecksInFlight.Store(int64(len(d.inflight) + len(d.maintenanceChecks.inflight)))
	waiting := int64(d.alerts.waitingCount())
	d.statActionsQueued.Store(waiting)
	if d.mayAlertLocked(d.clk.Now()) {
		waiting = 0
	}
	d.statAlertsHeld.Store(waiting)
}

// Info returns lock-free daemon metadata and live counters so /rpc/ping never blocks behind state locks.
func (d *Daemon) Info() domain.DaemonInfo {
	cfgHash, _ := d.configHashVal.Load().(string)
	now := d.clk.Now()
	var cs outputcodec.CodecStats
	if d.outputCodec != nil {
		cs = d.outputCodec.Stats()
	}
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleScheduler,
		Realm:         d.opts.Realm,
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        d.activeAtomic.Load(),
		Healthy:       true,
		ConfigHash:    cfgHash,
		Version:       d.opts.Version,
		LastHeartbeat: now,
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			ChecksScheduled:             d.statChecksScheduled.Load(),
			ChecksExecuted:              d.statChecksExecuted.Load(),
			ChecksInFlight:              d.statChecksInFlight.Load(),
			ActionsQueued:               d.statActionsQueued.Load(),
			ActionsSent:                 d.statActionsSent.Load(),
			AlertsHeld:                  d.statAlertsHeld.Load(),
			AlertsUnconfirmed:           d.statUnconfirmedActions.Load(),
			BroksEmitted:                d.statBroksEmitted.Load(),
			HostCount:                   int(d.statHostCount.Load()),
			ServiceCount:                int(d.statServiceCount.Load()),
			LatencyP95Ms:                domain.RoundMillis(d.latencyWin.P951m(now)),
			LatencyP955mMs:              domain.RoundMillis(d.latencyWin.P955m(now)),
			OverdueChecks:               d.statOverdueChecks.Load(),
			OutputDictCount:             cs.DictCount,
			OutputEncodeDictTotal:       cs.EncodeDictHits,
			OutputEncodeStandaloneTotal: cs.EncodeStandalone,
			OutputBytesInTotal:          cs.BytesIn,
			OutputBytesOutTotal:         cs.BytesOut,
			OutputDictTrainTotal:        cs.TrainSuccess,
			OutputDictTrainFailures:     cs.TrainFailures,
			Errors:                      d.statErrors.Load(),
		},
	}
}

func appendUniqueString(list []string, s string) []string {
	if s == "" {
		return list
	}
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		out = appendUniqueString(out, s)
	}
	for _, s := range b {
		out = appendUniqueString(out, s)
	}
	return out
}
