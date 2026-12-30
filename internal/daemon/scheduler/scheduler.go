// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
	"github.com/cepalle/shinken-go/internal/trigger"
)

const (
	defaultMaxBroks             = 65536
	defaultLeaseTimeout         = 30 * time.Second
	defaultStartupSpread        = 3 * time.Second
	defaultHydrationTimeout     = 15 * time.Second
	defaultHeartbeatLeaseTTL    = 15 * time.Second
	defaultMaxActionQueue       = 65536
	defaultMaxNotificationTries = 5
	perBrokerHydrationTimeout   = 4 * time.Second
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
	MaxCheckAge             time.Duration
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
	// OnRestart / OnShutdown are optional lifecycle hooks invoked outside Daemon.mu
	// when RESTART_PROGRAM or SHUTDOWN_PROGRAM external commands are executed.
	OnRestart  func()
	OnShutdown func()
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
	bpASTs          map[domain.ServiceKey]bprule.Node
	bpCompiled      map[domain.ServiceKey]*bprule.CompiledRule
	bpByDep         map[bprule.NodeID][]domain.ServiceKey
	bpOrder         []domain.ServiceKey
	bpCyclic        bool
	depGraph        *graph.DependencyGraph
	dirtyGraphHosts map[string]struct{}
	dirtyGraphSvcs  map[domain.ServiceKey]struct{}
}

// checkEngine owns live monitoring state, scheduling queues, freshness tracking, and operational
// annotations (downtimes, acknowledgements, comments). Guarded by Daemon.mu.
type checkEngine struct {
	checkQueue

	hosts                     map[string]*domain.HostStatus
	svcs                      map[domain.ServiceKey]*domain.ServiceStatus
	freshHosts                []string
	freshSvcs                 []domain.ServiceKey
	lastFreshnessTrigger      map[checkKey]time.Time
	downtimes                 map[string]domain.Downtime
	downtimesPeak             int
	contactDowntimes          map[string]domain.ContactDowntime
	contactDowntimesByContact map[string]map[string]struct{}
	acks                      map[string]domain.Acknowledgement
	acksByObj                 map[checkKey]map[string]struct{}
	comments                  map[string]domain.Comment
	activeHostDowntimes       map[string]int
	activeSvcDowntimes        map[domain.ServiceKey]int
	hasActiveDowntime         bool
	downtimeTriggerSeq        atomic.Int64
	downtimeByTriggerID       map[int64]string
	programStatus             ProgramStatus
	programStatusInit         bool
	hostNotifDelayUntil       map[string]time.Time
	svcNotifDelayUntil        map[domain.ServiceKey]time.Time
	lastNotifTimerCheck       time.Time
	nextEventID               atomic.Uint64
	nextProblemID             atomic.Uint64
	eventStartTime            time.Time
	lastHostFreshnessRun      time.Time
	lastSvcFreshnessRun       time.Time
	pendingNotifStalk         []pendingBrok
	checkWakeCh               chan struct{}
}

// alertCoord owns notification queuing, distributed alert fencing ownership, degraded hydration
// state, and the background outbox register. Alert queue and ownership fields are guarded by
// Daemon.mu; register has its own leaf locks and never acquires Daemon.mu.
type alertCoord struct {
	alerts alertQueue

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

// Daemon implements the Shinken Scheduler role by composing cohesive sub-components:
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
	if opts.MaxBroks <= 0 {
		opts.MaxBroks = defaultMaxBroks
	}
	if opts.MaxBrokBytes <= 0 {
		opts.MaxBrokBytes = defaultMaxBrokBytes
	}
	if opts.MaxActionQueue <= 0 {
		opts.MaxActionQueue = defaultMaxActionQueue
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
			bpASTs:           make(map[domain.ServiceKey]bprule.Node),
			bpCompiled:       make(map[domain.ServiceKey]*bprule.CompiledRule),
			bpByDep:          make(map[bprule.NodeID][]domain.ServiceKey),
			dirtyGraphHosts:  make(map[string]struct{}),
			dirtyGraphSvcs:   make(map[domain.ServiceKey]struct{}),
		},
		checkEngine: checkEngine{
			checkQueue:                newCheckQueue(),
			hosts:                     make(map[string]*domain.HostStatus),
			svcs:                      make(map[domain.ServiceKey]*domain.ServiceStatus),
			lastFreshnessTrigger:      make(map[checkKey]time.Time),
			downtimes:                 make(map[string]domain.Downtime),
			contactDowntimes:          make(map[string]domain.ContactDowntime),
			contactDowntimesByContact: make(map[string]map[string]struct{}),
			acks:                      make(map[string]domain.Acknowledgement),
			acksByObj:                 make(map[checkKey]map[string]struct{}),
			comments:                  make(map[string]domain.Comment),
			activeHostDowntimes:       make(map[string]int),
			activeSvcDowntimes:        make(map[domain.ServiceKey]int),
			checkWakeCh:               make(chan struct{}),
		},
		alertCoord: alertCoord{
			alerts:       newAlertQueue(opts.MaxActionQueue),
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
	d.checkQueue = newCheckQueue()
	d.alerts.clearWaiting()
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
	dictWG.Add(1)
	go func() {
		defer dictWG.Done()
		d.runDictSyncLoop(ctx)
	}()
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
	now := d.clk.Now()
	var (
		pending    []pendingBrok
		raised     []*queuedAlert
		arbiterLog arbiterSilenceLog
	)
	ops, unconfirmedLogs := d.expireHandedAlertsLocked(now, &pending)
	if d.active {
		arbiterLog = d.noteArbiterSilenceLocked(now)
		prevQueued := d.checkHeapCountLocked()
		d.requeueExpiredCheckLeasesLocked(now)
		if d.checkHeapCountLocked() > prevQueued {
			d.notifyCheckWaitersLocked()
		}
		d.refreshDowntimesWithAlertsLocked(now, &pending, &raised)
		d.refreshExpiredAcksLocked(now, &pending)
		d.checkFreshnessLocked(now, &pending)
		d.checkNotificationTimersLocked(now, &pending, &raised)
		if len(d.pendingNotifStalk) > 0 {
			pending = append(pending, d.pendingNotifStalk...)
			d.pendingNotifStalk = nil
		}
		if len(d.biModHosts) > 0 || len(d.biModSvcs) > 0 {
			curMin := now.Unix() / 60
			if curMin != d.lastBIModMinute {
				d.lastBIModMinute = curMin
				d.refreshBIModulationsLocked(now, &pending)
			}
		}
	}
	d.shrinkHighChurnLocked()
	shedLogs := d.collectShedAlertLogsLocked(raised)
	d.recordRaisedLocked(raised)
	d.syncQueueStatsLocked()
	commit := d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.logArbiterSilence(arbiterLog)
	d.logUnconfirmedAlerts(unconfirmedLogs)
	d.logShedAlerts(shedLogs)
	d.finishBrokCommit(commit)
	if d.register == nil {
		return
	}
	d.register.record(ops)
	d.writeRegister()
	if !d.register.running.Load() {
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

func (d *Daemon) checkFreshnessLocked(now time.Time, pending *[]pendingBrok) {
	ps := d.programStatusLocked()
	gs := d.globalSettings
	runHosts := ps.CheckHostFreshness && len(d.freshHosts) > 0
	if runHosts && gs.HostFreshnessCheckInterval > 0 && !d.lastHostFreshnessRun.IsZero() && now.Sub(d.lastHostFreshnessRun) < gs.HostFreshnessCheckInterval {
		runHosts = false
	}
	runSvcs := ps.CheckServiceFreshness && len(d.freshSvcs) > 0
	if runSvcs && gs.ServiceFreshnessCheckInterval > 0 && !d.lastSvcFreshnessRun.IsZero() && now.Sub(d.lastSvcFreshnessRun) < gs.ServiceFreshnessCheckInterval {
		runSvcs = false
	}
	if !runHosts && !runSvcs {
		return
	}
	var freshHosts []string
	if runHosts {
		freshHosts = d.freshHosts
		d.lastHostFreshnessRun = now
	}
	var freshSvcs []domain.ServiceKey
	if runSvcs {
		freshSvcs = d.freshSvcs
		d.lastSvcFreshnessRun = now
	}
	evalNow := now
	if gs.AdditionalFreshnessLatency > 0 {
		evalNow = now.Add(-gs.AdditionalFreshnessLatency)
	}
	candidates := evaluateFreshnessCandidates(&freshnessEvalInput{
		now:                  evalNow,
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
		inflight:             d.inflight,
	})
	if len(candidates) == 0 {
		return
	}
	if d.lastFreshnessTrigger == nil {
		d.lastFreshnessTrigger = make(map[checkKey]time.Time)
	}
	for _, c := range candidates {
		d.lastFreshnessTrigger[c.key] = now
		d.scheduleItemLocked(c.key.objectType, c.key.hostName, c.key.svcDesc, c.realm, now, true)
		due := now
		if c.key.objectType == domain.ObjectHost {
			if st := d.hosts[c.key.hostName]; st != nil {
				st.NextCheck = &due
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		} else {
			if st := d.svcs[domain.ServiceKey{HostName: c.key.hostName, Description: c.key.svcDesc}]; st != nil {
				st.NextCheck = &due
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
			}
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
	d.activatedAt = time.Time{}
	d.arbiterSilent = false
	d.needsHydration = false
	d.needsHydrationAtomic.Store(false)
	d.freshHosts = nil
	d.freshSvcs = nil
	d.lastFreshnessTrigger = make(map[checkKey]time.Time)

	d.checkQueue = newCheckQueue()
	d.alerts.clearWaiting()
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
			hostCfg:         make(map[string]domain.Host),
			svcCfg:          make(map[domain.ServiceKey]domain.Service),
		}
		d.hosts = make(map[string]*domain.HostStatus)
		d.svcs = make(map[domain.ServiceKey]*domain.ServiceStatus)
		d.downtimes = make(map[string]domain.Downtime)
		d.downtimesPeak = 0
		d.contactDowntimes = make(map[string]domain.ContactDowntime)
		d.contactDowntimesByContact = make(map[string]map[string]struct{})
		d.acks = make(map[string]domain.Acknowledgement)
		d.acksByObj = make(map[checkKey]map[string]struct{})
		d.comments = make(map[string]domain.Comment)
		d.activeHostDowntimes = make(map[string]int)
		d.activeSvcDowntimes = make(map[domain.ServiceKey]int)
		d.hasActiveDowntime = false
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

func (d *Daemon) noteDowntimesPeakLocked() {
	if n := len(d.downtimes); n > d.downtimesPeak {
		d.downtimesPeak = n
	}
}

func (d *Daemon) shrinkHighChurnLocked() {
	d.shrinkLocked()
	d.alerts.shrink()
	d.noteDowntimesPeakLocked()
	if len(d.downtimes) == 0 && d.downtimesPeak > shrinkThreshold {
		d.downtimes = make(map[string]domain.Downtime)
		d.downtimesPeak = 0
	}
}

func (d *Daemon) syncQueueStatsLocked() {
	d.needsConfig.Store(d.needsConfigLocked())
	d.statChecksScheduled.Store(int64(d.checkHeapCountLocked()))
	d.statChecksInFlight.Store(int64(len(d.inflight)))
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
		LastHeartbeat: d.clk.Now(),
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
	for _, item := range list {
		if item == s {
			return list
		}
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
