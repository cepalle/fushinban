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
	"github.com/cepalle/shinken-go/internal/rpc"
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
	defaultOutboxOpTimeout      = 3 * time.Second
	defaultOutboxSweepInterval  = 5 * time.Second
	perBrokerHydrationTimeout   = 4 * time.Second
)

var (
	// ErrStaleEpoch is returned when an RPC carries a fencing epoch older than the Scheduler's current epoch.
	ErrStaleEpoch = errors.New("stale fencing epoch")
	// ErrInactive is returned when a live mutation/read endpoint is called on a demoted/inactive Scheduler.
	ErrInactive = errors.New("scheduler is inactive")
	// ErrHostNotOwned is returned when a host-scoped command or passive check targets a host not assigned to this Scheduler.
	ErrHostNotOwned = errors.New("host not owned by this scheduler")
	// ErrHydrationFailed is returned when retention hydration fails across all configured Brokers.
	ErrHydrationFailed = errors.New("retention hydration failed across all configured brokers")
)

// OutboxEntry mirrors durable alert outbox records without coupling Scheduler to internal/store.
type OutboxEntry struct {
	ID             string
	IdempotencyKey string
	SchedulerName  string
	Request        domain.NotificationRequest
	Attempts       int
	MaxAttempts    int
	NextAttemptAt  time.Time
	Status         string // "pending" | "delivered" | "dead_letter"
	LastError      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// NotificationOutbox is an optional consumer-owned durable alert outbox interface.
type NotificationOutbox interface {
	EnqueueOutbox(ctx context.Context, entry OutboxEntry) error
	MarkOutboxDelivered(ctx context.Context, id string) error
	MarkOutboxRetry(ctx context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error
	LoadPendingOutbox(ctx context.Context, schedulerName string, limit int) ([]OutboxEntry, error)
	LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]OutboxEntry, error)
}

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
	MaxActionQueue          int
	MaxNotificationAttempts int
	HydrationTimeout        time.Duration
	HeartbeatLeaseTTL       time.Duration
	Outbox                  NotificationOutbox
}

// Daemon implements the Shinken Scheduler role: owns scheduling queues, FSM,
// bp_rule evaluation, root-cause/impact graph, external commands, and brok stream.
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

	// mu protects scheduler runtime state, config maps, scheduling heap, leases, and action queue.
	// Never perform JSON marshaling or network I/O while holding mu.
	mu               sync.Mutex
	baseCtx          context.Context
	active           bool
	activatedAt      time.Time
	configHash       string
	userMacros       map[string]string
	commands         map[string]domain.Command
	contacts         map[string]domain.Contact
	contactGrps      map[string]domain.ContactGroup
	contactGrpPtrs   map[string]*domain.ContactGroup
	notificationWays map[string]domain.NotificationWay
	triggers         map[string]domain.Trigger
	compiledTriggers map[string]*trigger.CompiledTrigger
	periods          *timeperiod.Evaluator
	hostDeps         []domain.HostDependency
	svcDeps          []domain.ServiceDependency
	hostDepsByDep    map[string][]domain.HostDependency
	svcDepsByDep     map[domain.ServiceKey][]domain.ServiceDependency
	hostEscs         map[string][]domain.HostEscalation
	svcEscs          map[domain.ServiceKey][]domain.ServiceEscalation
	checkMods        map[string]domain.CheckModulation
	resultMods       map[string]domain.ResultModulation
	biMods           map[string]domain.BusinessImpactModulation
	macroMods        map[string]domain.MacroModulation
	checkActiveMods  map[string][]string

	hostCfg              map[string]domain.Host
	svcCfg               map[domain.ServiceKey]domain.Service
	hosts                map[string]*domain.HostStatus
	svcs                 map[domain.ServiceKey]*domain.ServiceStatus
	sortedHosts          []string
	hostServices         map[string][]string
	freshHosts           []string
	freshSvcs            []domain.ServiceKey
	lastFreshnessTrigger map[string]time.Time
	bpASTs               map[domain.ServiceKey]bprule.Node
	bpCompiled           map[domain.ServiceKey]*bprule.CompiledRule
	bpByDep              map[bprule.NodeID][]domain.ServiceKey
	bpOrder              []domain.ServiceKey
	bpCyclic             bool
	depGraph             *graph.DependencyGraph

	downtimes           map[string]domain.Downtime
	contactDowntimes    map[string]domain.ContactDowntime
	acks                map[string]domain.Acknowledgement
	comments            map[string]domain.Comment
	activeHostDowntimes map[string]int
	activeSvcDowntimes  map[domain.ServiceKey]int
	hasActiveDowntime   bool

	heaps           map[string]*checkHeap
	queuedKeys      map[string]*scheduledItem
	inflight        map[string]*inflightLease
	inflightHeap    leaseHeap
	actionQueues    map[string]*realmActionQueue
	actionCount     int
	actionRRIdx     int
	inflightAct     map[string]*inflightAction
	inflightActHeap actionLeaseHeap
	lastOutboxSweep time.Time

	// lastBrokDone orders off-lock brok marshaling commits strictly in mu-release order.
	lastBrokDone *brokSlot

	// outboxMu protects outboxQueue (leaf lock; may be acquired under mu or outboxDrainMu).
	// outboxDrainMu serializes durable outbox RPC/SQL execution in strict FIFO order without holding mu.
	outboxMu      sync.Mutex
	outboxQueue   []outboxOp
	outboxDrainMu sync.Mutex

	// brokMu protects ONLY the circular brok ring buffer (separate from mu; never acquires mu).
	brokMu      sync.Mutex
	brokSeq     uint64
	brokRing    []domain.Brok
	brokHead    int
	brokCount   int
	brokBaseSeq uint64

	// Lock-free health/fencing/telemetry state read by Info() and /rpc/ping without locking.
	activeAtomic           atomic.Bool
	draining               atomic.Bool
	watchdogArmed          atomic.Bool
	heartbeatLeaseTTLNano  atomic.Int64
	configHashVal          atomic.Value // string
	leaderEpoch            atomic.Int64
	schedulerEpoch         atomic.Int64
	lastArbiterContactNano atomic.Int64
	reqSeq                 atomic.Uint64

	statChecksScheduled   atomic.Int64
	statChecksExecuted    atomic.Int64
	statChecksInFlight    atomic.Int64
	statActionsQueued     atomic.Int64
	statActionsSent       atomic.Int64
	statBroksEmitted      atomic.Int64
	statHostCount         atomic.Int64
	statServiceCount      atomic.Int64
	statErrors            atomic.Int64
	statStaleResults      atomic.Int64
	statDroppedActions    atomic.Int64
	statDeadLetterActions atomic.Int64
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
		Token:   opts.Token,
		Timeout: opts.HydrationTimeout,
		TLS:     opts.TLS,
		Role:    string(domain.RoleScheduler),
	})
	if err != nil {
		return nil, fmt.Errorf("init scheduler rpc tls client: %w", err)
	}

	d := &Daemon{
		opts:                 opts,
		bootID:               generateBootID(),
		clk:                  opts.Clock,
		logger:               logger,
		client:               client,
		startedAt:            opts.Clock.Now(),
		commands:             make(map[string]domain.Command),
		contacts:             make(map[string]domain.Contact),
		contactGrps:          make(map[string]domain.ContactGroup),
		contactGrpPtrs:       make(map[string]*domain.ContactGroup),
		notificationWays:     make(map[string]domain.NotificationWay),
		triggers:             make(map[string]domain.Trigger),
		compiledTriggers:     make(map[string]*trigger.CompiledTrigger),
		hostDepsByDep:        make(map[string][]domain.HostDependency),
		svcDepsByDep:         make(map[domain.ServiceKey][]domain.ServiceDependency),
		hostEscs:             make(map[string][]domain.HostEscalation),
		svcEscs:              make(map[domain.ServiceKey][]domain.ServiceEscalation),
		checkMods:            make(map[string]domain.CheckModulation),
		resultMods:           make(map[string]domain.ResultModulation),
		biMods:               make(map[string]domain.BusinessImpactModulation),
		macroMods:            make(map[string]domain.MacroModulation),
		checkActiveMods:      make(map[string][]string),
		hostCfg:              make(map[string]domain.Host),
		svcCfg:               make(map[domain.ServiceKey]domain.Service),
		hosts:                make(map[string]*domain.HostStatus),
		svcs:                 make(map[domain.ServiceKey]*domain.ServiceStatus),
		hostServices:         make(map[string][]string),
		lastFreshnessTrigger: make(map[string]time.Time),
		bpASTs:               make(map[domain.ServiceKey]bprule.Node),
		bpCompiled:           make(map[domain.ServiceKey]*bprule.CompiledRule),
		bpByDep:              make(map[bprule.NodeID][]domain.ServiceKey),
		downtimes:            make(map[string]domain.Downtime),
		contactDowntimes:     make(map[string]domain.ContactDowntime),
		acks:                 make(map[string]domain.Acknowledgement),
		comments:             make(map[string]domain.Comment),
		activeHostDowntimes:  make(map[string]int),
		activeSvcDowntimes:   make(map[domain.ServiceKey]int),
		heaps:                make(map[string]*checkHeap),
		queuedKeys:           make(map[string]*scheduledItem),
		inflight:             make(map[string]*inflightLease),
		actionQueues:         make(map[string]*realmActionQueue),
		inflightAct:          make(map[string]*inflightAction),
		brokRing:             make([]domain.Brok, opts.MaxBroks),
	}
	d.configHashVal.Store("")
	if opts.HeartbeatLeaseTTL > 0 {
		d.heartbeatLeaseTTLNano.Store(int64(opts.HeartbeatLeaseTTL))
		d.watchdogArmed.Store(true)
	}
	return d, nil
}

// BootID returns the unique random process boot identifier of this Scheduler instance.
func (d *Daemon) BootID() string { return d.bootID }

// Active reports whether this Scheduler is currently active.
func (d *Daemon) Active() bool { return d.activeAtomic.Load() }

// Draining reports whether this Scheduler is currently in Phase 1 ordered drain.
func (d *Daemon) Draining() bool { return d.draining.Load() }

// LeaderEpoch returns the latest accepted Arbiter leader fencing epoch.
func (d *Daemon) LeaderEpoch() int64 { return d.leaderEpoch.Load() }

// SchedulerEpoch returns the latest accepted Scheduler ownership epoch.
func (d *Daemon) SchedulerEpoch() int64 { return d.schedulerEpoch.Load() }

// StaleResults returns the count of rejected stale/unleased active check results.
func (d *Daemon) StaleResults() int64 { return d.statStaleResults.Load() }

// DroppedActions returns the count of shed notifications when the action queue was at capacity.
func (d *Daemon) DroppedActions() int64 { return d.statDroppedActions.Load() }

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

// Run ticks maintenance (self-fencing watchdog, expired leases, downtimes) until ctx is cancelled.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()
	d.mu.Lock()
	d.baseCtx = ctx
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.baseCtx = nil
		d.mu.Unlock()
	}()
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
	var (
		commit    brokCommit
		outboxOps []outboxOp
	)
	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	now := d.clk.Now()

	// Self-fencing heartbeat watchdog: if no valid Arbiter heartbeat/config push arrived
	// within the lease TTL, auto-demote and clear active queues to prevent split-brain.
	if ttl := d.effectiveHeartbeatLeaseTTL(); ttl > 0 {
		if lastNano := d.lastArbiterContactNano.Load(); lastNano > 0 {
			lastContact := time.Unix(0, lastNano).UTC()
			if now.Sub(lastContact) >= ttl {
				d.logger.Warn("arbiter heartbeat lease expired; self-fencing scheduler",
					"elapsed", now.Sub(lastContact),
					"lease_ttl", ttl,
					"leader_epoch", d.leaderEpoch.Load(),
					"scheduler_epoch", d.schedulerEpoch.Load(),
				)
				d.demoteLocked()
				d.mu.Unlock()
				return
			}
		}
	}

	var pending []pendingBrok
	d.requeueExpiredCheckLeasesLocked(now)
	outboxOps = d.requeueExpiredActionLeasesLocked(now, &pending)
	d.refreshDowntimesLocked(now, &pending)
	d.refreshExpiredAcksLocked(now, &pending)
	d.checkFreshnessLocked(now, &pending)
	d.syncQueueStatsLocked()
	d.enqueueOutboxOpsLocked(outboxOps)
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.drainOutboxQueue()
	d.maybeSweepOutbox()
}

func (d *Daemon) checkFreshnessLocked(now time.Time, pending *[]pendingBrok) {
	if len(d.freshHosts) == 0 && len(d.freshSvcs) == 0 {
		return
	}
	baseRef := d.activatedAt
	if baseRef.IsZero() {
		baseRef = d.startedAt
	}
	var inflightBuilt bool
	var inflightKeys map[string]struct{}
	isInFlight := func(key string) bool {
		if len(d.inflight) == 0 {
			return false
		}
		if !inflightBuilt {
			inflightBuilt = true
			inflightKeys = make(map[string]struct{}, len(d.inflight))
			for _, lease := range d.inflight {
				inflightKeys[checkItemKey(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc)] = struct{}{}
			}
		}
		_, ok := inflightKeys[key]
		return ok
	}

	if d.lastFreshnessTrigger == nil {
		d.lastFreshnessTrigger = make(map[string]time.Time)
	}

	for _, name := range d.freshHosts {
		cfg, okC := d.hostCfg[name]
		st, okS := d.hosts[name]
		if !okC || !okS || !cfg.CheckFreshness || cfg.FreshnessThreshold <= 0 || cfg.CheckCommand == "" {
			continue
		}
		ref := baseRef
		if st.LastCheck != nil && !st.LastCheck.IsZero() {
			ref = *st.LastCheck
		}
		if now.Sub(ref) <= cfg.FreshnessThreshold {
			continue
		}
		key := checkItemKey(domain.ObjectHost, name, "")
		if last, ok := d.lastFreshnessTrigger[key]; ok && now.Sub(last) < cfg.FreshnessThreshold {
			continue
		}
		if q, ok := d.queuedKeys[key]; ok && !q.dueAt.After(now) {
			continue
		}
		if isInFlight(key) {
			continue
		}
		d.lastFreshnessTrigger[key] = now
		d.scheduleItemLocked(domain.ObjectHost, name, "", cfg.Realm, now, true)
		due := now
		st.NextCheck = &due
		st.UpdatedAt = now
		*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
	}

	for _, sk := range d.freshSvcs {
		cfg, okC := d.svcCfg[sk]
		st, okS := d.svcs[sk]
		if !okC || !okS || cfg.BPRule != "" || !cfg.CheckFreshness || cfg.FreshnessThreshold <= 0 || cfg.CheckCommand == "" {
			continue
		}
		ref := baseRef
		if st.LastCheck != nil && !st.LastCheck.IsZero() {
			ref = *st.LastCheck
		}
		if now.Sub(ref) <= cfg.FreshnessThreshold {
			continue
		}
		key := checkItemKey(domain.ObjectService, sk.HostName, sk.Description)
		if last, ok := d.lastFreshnessTrigger[key]; ok && now.Sub(last) < cfg.FreshnessThreshold {
			continue
		}
		if q, ok := d.queuedKeys[key]; ok && !q.dueAt.After(now) {
			continue
		}
		if isInFlight(key) {
			continue
		}
		d.lastFreshnessTrigger[key] = now
		d.scheduleItemLocked(domain.ObjectService, sk.HostName, sk.Description, cfg.Realm, now, true)
		due := now
		st.NextCheck = &due
		st.UpdatedAt = now
		*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
	}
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

func (d *Daemon) maybeSweepOutbox() {
	if d.opts.Outbox == nil || !d.activeAtomic.Load() || d.draining.Load() {
		return
	}
	d.mu.Lock()
	if !d.active || d.draining.Load() {
		d.mu.Unlock()
		return
	}
	now := d.clk.Now()
	if !d.lastOutboxSweep.IsZero() && now.Sub(d.lastOutboxSweep) < defaultOutboxSweepInterval {
		d.mu.Unlock()
		return
	}
	ownedHosts := domain.CloneStrings(d.sortedHosts)
	if len(ownedHosts) == 0 {
		d.lastOutboxSweep = now
		d.mu.Unlock()
		return
	}
	leaderEpoch := d.leaderEpoch.Load()
	schedEpoch := d.schedulerEpoch.Load()
	d.mu.Unlock()

	obCtx, cancel := context.WithTimeout(context.Background(), defaultOutboxOpTimeout)
	entries, err := d.opts.Outbox.LoadPendingOutboxForHosts(obCtx, ownedHosts, 1000)
	cancel()
	if err != nil {
		d.statErrors.Add(1)
		d.logger.Error("periodic outbox sweep failed; will retry on next tick", "hosts", len(ownedHosts), "err", err)
		return
	}

	d.mu.Lock()
	if !d.active || d.draining.Load() || d.leaderEpoch.Load() != leaderEpoch || d.schedulerEpoch.Load() != schedEpoch {
		d.mu.Unlock()
		return
	}
	d.lastOutboxSweep = now
	if len(entries) > 0 {
		d.enqueueLoadedOutboxEntriesLocked(entries)
		d.syncQueueStatsLocked()
	}
	d.mu.Unlock()
}

func (d *Daemon) demoteLocked() {
	d.active = false
	d.activeAtomic.Store(false)
	d.activatedAt = time.Time{}
	d.freshHosts = nil
	d.freshSvcs = nil
	d.lastFreshnessTrigger = make(map[string]time.Time)

	d.heaps = make(map[string]*checkHeap)
	d.queuedKeys = make(map[string]*scheduledItem)
	d.inflight = make(map[string]*inflightLease)
	d.inflightHeap = nil

	d.actionQueues = make(map[string]*realmActionQueue)
	d.actionCount = 0
	d.actionRRIdx = 0
	d.inflightAct = make(map[string]*inflightAction)
	d.inflightActHeap = nil
	d.lastOutboxSweep = time.Time{}

	d.clearOutboxQueue()
	if !d.draining.Load() {
		d.clearBrokRingLocked()
	}

	d.syncQueueStatsLocked()
}

func (d *Daemon) syncQueueStatsLocked() {
	d.statChecksScheduled.Store(int64(d.checkHeapCountLocked()))
	d.statChecksInFlight.Store(int64(len(d.inflight)))
	d.statActionsQueued.Store(int64(d.actionCount))
}

// Info returns lock-free daemon metadata and live counters so /rpc/ping never blocks behind state locks.
func (d *Daemon) Info() domain.DaemonInfo {
	cfgHash, _ := d.configHashVal.Load().(string)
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
			ChecksScheduled: d.statChecksScheduled.Load(),
			ChecksExecuted:  d.statChecksExecuted.Load(),
			ChecksInFlight:  d.statChecksInFlight.Load(),
			ActionsQueued:   d.statActionsQueued.Load(),
			ActionsSent:     d.statActionsSent.Load(),
			BroksEmitted:    d.statBroksEmitted.Load(),
			HostCount:       int(d.statHostCount.Load()),
			ServiceCount:    int(d.statServiceCount.Load()),
			Errors:          d.statErrors.Load(),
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
