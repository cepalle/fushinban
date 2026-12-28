// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/perfdata"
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
)

var (
	// ErrStaleEpoch is returned when an RPC carries a fencing epoch older than the Scheduler's current epoch.
	ErrStaleEpoch = errors.New("stale fencing epoch")
	// ErrInactive is returned when a live mutation/read endpoint is called on a demoted/inactive Scheduler.
	ErrInactive = errors.New("scheduler is inactive")
	// ErrHostNotOwned is returned when a passive check targets a host not assigned to this Scheduler.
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
}

// Options configures a Scheduler daemon.
type Options struct {
	Name                    string
	Realm                   string
	Address                 string
	Port                    int
	Token                   string
	TLS                     rpc.TLSConfig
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
	active           bool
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
	hostEscs         map[string][]domain.HostEscalation
	svcEscs          map[domain.ServiceKey][]domain.ServiceEscalation
	checkMods        map[string]domain.CheckModulation
	resultMods       map[string]domain.ResultModulation
	biMods           map[string]domain.BusinessImpactModulation
	macroMods        map[string]domain.MacroModulation
	checkActiveMods  map[string][]string

	hostCfg      map[string]domain.Host
	svcCfg       map[domain.ServiceKey]domain.Service
	hosts        map[string]*domain.HostStatus
	svcs         map[domain.ServiceKey]*domain.ServiceStatus
	sortedHosts  []string
	hostServices map[string][]string
	bpASTs       map[domain.ServiceKey]bprule.Node
	bpCompiled   map[domain.ServiceKey]*bprule.CompiledRule
	bpByDep      map[bprule.NodeID][]domain.ServiceKey
	depGraph     *graph.DependencyGraph

	downtimes           map[string]domain.Downtime
	contactDowntimes    map[string]domain.ContactDowntime
	acks                map[string]domain.Acknowledgement
	comments            map[string]domain.Comment
	activeHostDowntimes map[string]int
	activeSvcDowntimes  map[domain.ServiceKey]int
	hasActiveDowntime   bool

	heap            checkHeap
	queuedKeys      map[string]*scheduledItem
	inflight        map[string]*inflightLease
	inflightHeap    leaseHeap
	actionBuf       []queuedAction
	actionHead      int
	actionCount     int
	inflightAct     map[string]*inflightAction
	inflightActHeap actionLeaseHeap

	// lastBrokDone orders off-lock brok marshaling commits strictly in mu-release order.
	lastBrokDone chan struct{}

	// brokMu protects ONLY the circular brok ring buffer (separate from mu; never acquires mu).
	brokMu      sync.Mutex
	brokSeq     uint64
	brokRing    []domain.Brok
	brokHead    int
	brokCount   int
	brokBaseSeq uint64

	// Lock-free health/fencing/telemetry state read by Info() and /rpc/ping without locking.
	activeAtomic           atomic.Bool
	watchdogArmed          atomic.Bool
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

	var (
		client *rpc.Client
		err    error
	)
	if opts.TLS.Enabled() {
		client, err = rpc.NewClientWithTLS(opts.Token, opts.HydrationTimeout, opts.TLS)
		if err != nil {
			return nil, fmt.Errorf("init scheduler rpc tls client: %w", err)
		}
	} else {
		client = rpc.NewClient(opts.Token, opts.HydrationTimeout)
	}
	client.SetRole(string(domain.RoleScheduler))

	d := &Daemon{
		opts:                opts,
		clk:                 opts.Clock,
		logger:              logger,
		client:              client,
		startedAt:           opts.Clock.Now(),
		commands:            make(map[string]domain.Command),
		contacts:            make(map[string]domain.Contact),
		contactGrps:         make(map[string]domain.ContactGroup),
		contactGrpPtrs:      make(map[string]*domain.ContactGroup),
		notificationWays:    make(map[string]domain.NotificationWay),
		triggers:            make(map[string]domain.Trigger),
		compiledTriggers:    make(map[string]*trigger.CompiledTrigger),
		hostEscs:            make(map[string][]domain.HostEscalation),
		svcEscs:             make(map[domain.ServiceKey][]domain.ServiceEscalation),
		checkMods:           make(map[string]domain.CheckModulation),
		resultMods:          make(map[string]domain.ResultModulation),
		biMods:              make(map[string]domain.BusinessImpactModulation),
		macroMods:           make(map[string]domain.MacroModulation),
		checkActiveMods:     make(map[string][]string),
		hostCfg:             make(map[string]domain.Host),
		svcCfg:              make(map[domain.ServiceKey]domain.Service),
		hosts:               make(map[string]*domain.HostStatus),
		svcs:                make(map[domain.ServiceKey]*domain.ServiceStatus),
		hostServices:        make(map[string][]string),
		bpASTs:              make(map[domain.ServiceKey]bprule.Node),
		bpCompiled:          make(map[domain.ServiceKey]*bprule.CompiledRule),
		bpByDep:             make(map[bprule.NodeID][]domain.ServiceKey),
		downtimes:           make(map[string]domain.Downtime),
		contactDowntimes:    make(map[string]domain.ContactDowntime),
		acks:                make(map[string]domain.Acknowledgement),
		comments:            make(map[string]domain.Comment),
		activeHostDowntimes: make(map[string]int),
		activeSvcDowntimes:  make(map[domain.ServiceKey]int),
		queuedKeys:          make(map[string]*scheduledItem),
		inflight:            make(map[string]*inflightLease),
		inflightAct:         make(map[string]*inflightAction),
		brokRing:            make([]domain.Brok, opts.MaxBroks),
	}
	d.configHashVal.Store("")
	if opts.HeartbeatLeaseTTL > 0 {
		d.watchdogArmed.Store(true)
	}
	return d, nil
}

// Active reports whether this Scheduler is currently active.
func (d *Daemon) Active() bool { return d.activeAtomic.Load() }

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
	d.syncQueueStatsLocked()
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.runOutboxOps(outboxOps)
}

func (d *Daemon) demoteLocked() {
	d.active = false
	d.activeAtomic.Store(false)

	d.heap = nil
	d.queuedKeys = make(map[string]*scheduledItem)
	d.inflight = make(map[string]*inflightLease)
	d.inflightHeap = nil

	d.actionBuf = nil
	d.actionHead = 0
	d.actionCount = 0
	d.inflightAct = make(map[string]*inflightAction)
	d.inflightActHeap = nil

	d.syncQueueStatsLocked()
}

func (d *Daemon) syncQueueStatsLocked() {
	d.statChecksScheduled.Store(int64(d.heap.Len()))
	d.statChecksInFlight.Store(int64(len(d.inflight)))
	d.statActionsQueued.Store(int64(d.actionCount))
}

func collectBrokerURLs(peers rpc.PeerDirectory) []string {
	seen := make(map[string]struct{}, len(peers.Brokers)+1)
	out := make([]string, 0, len(peers.Brokers)+1)
	add := func(raw string) {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}

	add(peers.BrokerURL)

	activeBrokers := make([]rpc.PeerEndpoint, 0, len(peers.Brokers))
	inactiveBrokers := make([]rpc.PeerEndpoint, 0, len(peers.Brokers))
	for _, b := range peers.Brokers {
		if b.Address == "" && b.Port == 0 {
			continue
		}
		if b.Active {
			activeBrokers = append(activeBrokers, b)
		} else {
			inactiveBrokers = append(inactiveBrokers, b)
		}
	}
	sort.Slice(activeBrokers, func(i, j int) bool { return activeBrokers[i].Name < activeBrokers[j].Name })
	sort.Slice(inactiveBrokers, func(i, j int) bool { return inactiveBrokers[i].Name < inactiveBrokers[j].Name })
	for _, b := range activeBrokers {
		add(b.BaseURL())
	}
	for _, b := range inactiveBrokers {
		add(b.BaseURL())
	}
	return out
}

// ApplyConfig loads a RealmConfigSlice while preserving existing runtime state across reloads.
// Serialized via configMu with monotonic LeaderEpoch/SchedulerEpoch fencing and fail-closed
// multi-Broker retention hydration for cold starts, failovers, failbacks, and rebalances.
func (d *Daemon) ApplyConfig(req rpc.PushConfigRequest) error {
	d.configMu.Lock()
	defer d.configMu.Unlock()

	curLeader := d.leaderEpoch.Load()
	curSched := d.schedulerEpoch.Load()
	if req.LeaderEpoch < curLeader || req.SchedulerEpoch < curSched {
		return fmt.Errorf("%w: received leader=%d scheduler=%d, current leader=%d scheduler=%d",
			ErrStaleEpoch, req.LeaderEpoch, req.SchedulerEpoch, curLeader, curSched)
	}

	if req.LeaderEpoch > 0 {
		d.watchdogArmed.Store(true)
	}
	d.touchArbiterContact()

	// Demotion path: clear active scheduling/action queues cleanly and record epoch.
	if !req.Active {
		d.mu.Lock()
		if req.LeaderEpoch > curLeader {
			d.leaderEpoch.Store(req.LeaderEpoch)
		}
		if req.SchedulerEpoch > curSched {
			d.schedulerEpoch.Store(req.SchedulerEpoch)
		}
		if req.ConfigHash != "" {
			d.configHash = req.ConfigHash
			d.configHashVal.Store(req.ConfigHash)
		}
		d.demoteLocked()
		d.mu.Unlock()
		return nil
	}

	// Inspect current ownership under d.mu to determine which hosts need retention hydration.
	d.mu.Lock()
	wasActive := d.active
	existingHostCount := len(d.hosts)
	fullHydrate := !wasActive || existingHostCount == 0 || (req.SchedulerEpoch > 0 && req.SchedulerEpoch > curSched)

	var hostsToHydrate []string
	newlyAcquiredHosts := make(map[string]bool)
	if req.Slice != nil {
		if fullHydrate {
			hostsToHydrate = make([]string, len(req.Slice.Hosts))
			for i, h := range req.Slice.Hosts {
				hostsToHydrate[i] = h.Name
				newlyAcquiredHosts[h.Name] = true
			}
		} else {
			for _, h := range req.Slice.Hosts {
				if _, existed := d.hosts[h.Name]; !existed {
					hostsToHydrate = append(hostsToHydrate, h.Name)
					newlyAcquiredHosts[h.Name] = true
				}
			}
		}
	}
	d.mu.Unlock()

	// Fetch retention OUTSIDE d.mu across ALL configured Brokers; FAIL CLOSED if all fail.
	var hydrated *domain.RetentionSnapshot
	brokerURLs := collectBrokerURLs(req.Peers)
	if req.Slice != nil && len(hostsToHydrate) > 0 && len(brokerURLs) > 0 {
		var lastErr error
		for _, bURL := range brokerURLs {
			fetchCtx, cancel := context.WithTimeout(context.Background(), d.opts.HydrationTimeout)
			snap, err := d.client.FetchRetention(fetchCtx, bURL, rpc.RetentionRequest{
				SchedulerName:  d.opts.Name,
				HostNames:      hostsToHydrate,
				LeaderEpoch:    req.LeaderEpoch,
				SchedulerEpoch: req.SchedulerEpoch,
			})
			cancel()
			if err != nil {
				lastErr = err
				d.logger.Warn("retention hydration failed for broker", "broker_url", bURL, "hosts", len(hostsToHydrate), "err", err)
				continue
			}
			hydrated = &snap
			d.logger.Info("hydrated runtime state from broker retention",
				"broker_url", bURL,
				"full", fullHydrate,
				"requested_hosts", len(hostsToHydrate),
				"hosts", len(snap.Hosts),
				"services", len(snap.Services),
				"downtimes", len(snap.Downtimes),
				"contact_downtimes", len(snap.ContactDowntimes),
				"acks", len(snap.Acknowledgements),
				"comments", len(snap.Comments),
			)
			break
		}
		if hydrated == nil {
			d.statErrors.Add(1)
			return fmt.Errorf("%w: %w", ErrHydrationFailed, lastErr)
		}
	}

	// Optionally load pending durable notifications from Outbox on cold start/promotion.
	var pendingOutbox []OutboxEntry
	if fullHydrate && req.Slice != nil && d.opts.Outbox != nil {
		obCtx, cancel := context.WithTimeout(context.Background(), defaultOutboxOpTimeout)
		entries, err := d.opts.Outbox.LoadPendingOutbox(obCtx, d.opts.Name, 1000)
		cancel()
		if err != nil {
			d.logger.Warn("load pending notification outbox failed", "err", err)
		} else {
			pendingOutbox = entries
		}
	}

	// Precompile triggers outside d.mu.
	var compiledTrigs map[string]*trigger.CompiledTrigger
	if req.Slice != nil {
		compiledTrigs = make(map[string]*trigger.CompiledTrigger, len(req.Slice.Triggers))
		for _, tr := range req.Slice.Triggers {
			ct, err := trigger.Compile(tr)
			if err != nil {
				d.logger.Warn("ignoring invalid trigger", "trigger", tr.Name, "err", err)
				continue
			}
			compiledTrigs[tr.Name] = ct
		}
	}

	var commit brokCommit
	d.mu.Lock()

	if req.LeaderEpoch > curLeader {
		d.leaderEpoch.Store(req.LeaderEpoch)
	}
	if req.SchedulerEpoch > curSched {
		d.schedulerEpoch.Store(req.SchedulerEpoch)
	}
	d.active = true
	d.activeAtomic.Store(true)
	d.touchArbiterContact()

	if req.Slice == nil {
		if req.ConfigHash != "" {
			d.configHash = req.ConfigHash
			d.configHashVal.Store(req.ConfigHash)
		}
		d.mu.Unlock()
		return nil
	}

	slice := req.Slice
	now := d.clk.Now()

	var retainedHosts map[string]*domain.HostStatus
	var retainedSvcs map[domain.ServiceKey]*domain.ServiceStatus
	if hydrated != nil {
		retainedHosts = make(map[string]*domain.HostStatus, len(hydrated.Hosts))
		for i := range hydrated.Hosts {
			h := hydrated.Hosts[i].Clone()
			retainedHosts[h.Name] = h
		}
		retainedSvcs = make(map[domain.ServiceKey]*domain.ServiceStatus, len(hydrated.Services))
		for i := range hydrated.Services {
			s := hydrated.Services[i].Clone()
			retainedSvcs[s.Key()] = s
		}
	}

	d.configHash = req.ConfigHash
	d.configHashVal.Store(req.ConfigHash)
	d.userMacros = cloneStringMap(slice.UserMacros)
	d.commands = make(map[string]domain.Command, len(slice.Commands))
	for _, c := range slice.Commands {
		d.commands[c.Name] = c
	}
	d.contacts = make(map[string]domain.Contact, len(slice.Contacts))
	for _, c := range slice.Contacts {
		d.contacts[c.Name] = c.Clone()
	}
	d.contactGrps = make(map[string]domain.ContactGroup, len(slice.ContactGroups))
	d.contactGrpPtrs = make(map[string]*domain.ContactGroup, len(slice.ContactGroups))
	for _, cg := range slice.ContactGroups {
		cloned := cg.Clone()
		d.contactGrps[cloned.Name] = cloned
		cgCopy := cloned
		d.contactGrpPtrs[cloned.Name] = &cgCopy
	}
	d.notificationWays = make(map[string]domain.NotificationWay, len(slice.NotificationWays))
	for _, nw := range slice.NotificationWays {
		d.notificationWays[nw.Name] = nw.Clone()
	}
	d.triggers = make(map[string]domain.Trigger, len(slice.Triggers))
	for _, tr := range slice.Triggers {
		d.triggers[tr.Name] = tr
	}
	d.compiledTriggers = compiledTrigs
	d.periods = timeperiod.NewEvaluator(slice.TimePeriods)

	d.hostDeps = make([]domain.HostDependency, len(slice.HostDependencies))
	for i, dep := range slice.HostDependencies {
		d.hostDeps[i] = dep.Clone()
	}
	d.svcDeps = make([]domain.ServiceDependency, len(slice.ServiceDependencies))
	for i, dep := range slice.ServiceDependencies {
		d.svcDeps[i] = dep.Clone()
	}

	d.hostEscs = make(map[string][]domain.HostEscalation)
	for _, he := range slice.HostEscalations {
		d.hostEscs[he.HostName] = append(d.hostEscs[he.HostName], he.Clone())
	}
	d.svcEscs = make(map[domain.ServiceKey][]domain.ServiceEscalation)
	for _, se := range slice.ServiceEscalations {
		k := domain.ServiceKey{HostName: se.HostName, Description: se.ServiceDescription}
		d.svcEscs[k] = append(d.svcEscs[k], se.Clone())
	}

	d.checkMods = make(map[string]domain.CheckModulation, len(slice.CheckModulations))
	for _, m := range slice.CheckModulations {
		d.checkMods[m.Name] = m
	}
	d.resultMods = make(map[string]domain.ResultModulation, len(slice.ResultModulations))
	for _, m := range slice.ResultModulations {
		d.resultMods[m.Name] = m.Clone()
	}
	d.biMods = make(map[string]domain.BusinessImpactModulation, len(slice.BIModulations))
	for _, m := range slice.BIModulations {
		d.biMods[m.Name] = m
	}
	d.macroMods = make(map[string]domain.MacroModulation, len(slice.MacroModulations))
	for _, m := range slice.MacroModulations {
		d.macroMods[m.Name] = m.Clone()
	}

	newHostCfg := make(map[string]domain.Host, len(slice.Hosts))
	newHosts := make(map[string]*domain.HostStatus, len(slice.Hosts))
	for _, rawH := range slice.Hosts {
		h := rawH.Clone()
		newHostCfg[h.Name] = h
		if existing, ok := d.hosts[h.Name]; ok {
			existing.Alias = h.Alias
			existing.Address = h.Address
			existing.Realm = h.Realm
			existing.HostGroups = cloneStrings(h.HostGroups)
			existing.Parents = cloneStrings(h.Parents)
			existing.MaxAttempts = h.MaxCheckAttempts
			existing.BusinessImpact = h.BusinessImpact
			existing.CheckCommand = h.CheckCommand
			existing.EventHandler = h.EventHandler
			existing.EventHandlerEnabled = h.EventHandlerEnabled
			existing.Notes = h.Notes
			existing.NotesURL = h.NotesURL
			existing.ActionURL = h.ActionURL
			existing.IconImage = h.IconImage
			existing.IconImageAlt = h.IconImageAlt
			existing.Coords2D = h.Coords2D
			existing.CustomVars = cloneStringMap(h.CustomVars)
			existing.SchedulerName = d.opts.Name
			existing.UpdatedAt = now
			if fullHydrate {
				if rh, okR := retainedHosts[h.Name]; okR {
					applyRetainedHostFields(existing, rh)
				}
			}
			newHosts[h.Name] = existing
		} else {
			st := &domain.HostStatus{
				Name:                    h.Name,
				Alias:                   h.Alias,
				Address:                 h.Address,
				Realm:                   h.Realm,
				HostGroups:              cloneStrings(h.HostGroups),
				Parents:                 cloneStrings(h.Parents),
				State:                   domain.HostPending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.HostPending,
				MaxAttempts:             h.MaxCheckAttempts,
				Output:                  "PENDING - waiting for initial check",
				ActiveChecksEnabled:     h.ActiveChecksEnabled,
				PassiveChecksEnabled:    h.PassiveChecksEnabled,
				NotificationsEnabled:    h.NotificationsEnabled,
				BusinessImpact:          h.BusinessImpact,
				EffectiveBusinessImpact: h.BusinessImpact,
				CheckCommand:            h.CheckCommand,
				EventHandler:            h.EventHandler,
				EventHandlerEnabled:     h.EventHandlerEnabled,
				Notes:                   h.Notes,
				NotesURL:                h.NotesURL,
				ActionURL:               h.ActionURL,
				IconImage:               h.IconImage,
				IconImageAlt:            h.IconImageAlt,
				Coords2D:                h.Coords2D,
				SchedulerName:           d.opts.Name,
				CustomVars:              cloneStringMap(h.CustomVars),
				UpdatedAt:               now,
			}
			if rh, okR := retainedHosts[h.Name]; okR {
				applyRetainedHostFields(st, rh)
			}
			newHosts[h.Name] = st
		}
	}

	newSvcCfg := make(map[domain.ServiceKey]domain.Service, len(slice.Services))
	newSvcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(slice.Services))
	newBPs := make(map[domain.ServiceKey]bprule.Node)
	for _, rawS := range slice.Services {
		s := rawS.Clone()
		k := s.Key()
		newSvcCfg[k] = s
		if s.BPRule != "" {
			if ast, err := bprule.Parse(s.BPRule); err == nil {
				newBPs[k] = ast
			}
		}
		if existing, ok := d.svcs[k]; ok {
			existing.DisplayName = s.DisplayName
			existing.Realm = s.Realm
			existing.ServiceGroups = cloneStrings(s.ServiceGroups)
			existing.MaxAttempts = s.MaxCheckAttempts
			existing.BusinessImpact = s.BusinessImpact
			existing.BPRule = s.BPRule
			existing.CheckCommand = s.CheckCommand
			existing.EventHandler = s.EventHandler
			existing.EventHandlerEnabled = s.EventHandlerEnabled
			existing.Notes = s.Notes
			existing.NotesURL = s.NotesURL
			existing.ActionURL = s.ActionURL
			existing.IconImage = s.IconImage
			existing.IconImageAlt = s.IconImageAlt
			existing.Coords2D = s.Coords2D
			existing.CustomVars = cloneStringMap(s.CustomVars)
			existing.SchedulerName = d.opts.Name
			existing.UpdatedAt = now
			if fullHydrate {
				if rs, okR := retainedSvcs[k]; okR {
					applyRetainedServiceFields(existing, rs)
				}
			}
			newSvcs[k] = existing
		} else {
			st := &domain.ServiceStatus{
				HostName:                s.HostName,
				Description:             s.Description,
				DisplayName:             s.DisplayName,
				Realm:                   s.Realm,
				ServiceGroups:           cloneStrings(s.ServiceGroups),
				State:                   domain.ServicePending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.ServicePending,
				MaxAttempts:             s.MaxCheckAttempts,
				Output:                  "PENDING - waiting for initial check",
				ActiveChecksEnabled:     s.ActiveChecksEnabled,
				PassiveChecksEnabled:    s.PassiveChecksEnabled,
				NotificationsEnabled:    s.NotificationsEnabled,
				BusinessImpact:          s.BusinessImpact,
				EffectiveBusinessImpact: s.BusinessImpact,
				BPRule:                  s.BPRule,
				CheckCommand:            s.CheckCommand,
				EventHandler:            s.EventHandler,
				EventHandlerEnabled:     s.EventHandlerEnabled,
				Notes:                   s.Notes,
				NotesURL:                s.NotesURL,
				ActionURL:               s.ActionURL,
				IconImage:               s.IconImage,
				IconImageAlt:            s.IconImageAlt,
				Coords2D:                s.Coords2D,
				SchedulerName:           d.opts.Name,
				CustomVars:              cloneStringMap(s.CustomVars),
				UpdatedAt:               now,
			}
			if rs, okR := retainedSvcs[k]; okR {
				applyRetainedServiceFields(st, rs)
			}
			newSvcs[k] = st
		}
	}

	if hydrated != nil {
		if fullHydrate {
			d.downtimes = make(map[string]domain.Downtime, len(hydrated.Downtimes))
			d.acks = make(map[string]domain.Acknowledgement, len(hydrated.Acknowledgements))
			d.comments = make(map[string]domain.Comment, len(hydrated.Comments))
			d.contactDowntimes = make(map[string]domain.ContactDowntime, len(hydrated.ContactDowntimes))
		} else {
			// Prune operational records for hosts that left this Scheduler on rebalance.
			for id, dt := range d.downtimes {
				if _, ok := newHostCfg[dt.HostName]; !ok {
					delete(d.downtimes, id)
				}
			}
			for id, ack := range d.acks {
				if _, ok := newHostCfg[ack.HostName]; !ok {
					delete(d.acks, id)
				}
			}
			for id, c := range d.comments {
				if _, ok := newHostCfg[c.HostName]; !ok {
					delete(d.comments, id)
				}
			}
		}

		hostDTDepth := make(map[string]int)
		svcDTDepth := make(map[domain.ServiceKey]int)
		for _, dt := range hydrated.Downtimes {
			if dt.Cancelled {
				continue
			}
			if _, ok := newHostCfg[dt.HostName]; !ok {
				continue
			}
			if !fullHydrate && !newlyAcquiredHosts[dt.HostName] {
				continue
			}
			d.downtimes[dt.ID] = dt
			if dt.Active || (!now.Before(dt.StartTime) && now.Before(dt.EndTime)) {
				if dt.ObjectType == domain.ObjectHost {
					hostDTDepth[dt.HostName]++
				} else {
					svcDTDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
				}
			}
		}
		for name, depth := range hostDTDepth {
			if st, ok := newHosts[name]; ok && depth > st.DowntimeDepth {
				st.DowntimeDepth = depth
				st.InDowntime = true
			}
		}
		for k, depth := range svcDTDepth {
			if st, ok := newSvcs[k]; ok && depth > st.DowntimeDepth {
				st.DowntimeDepth = depth
				st.InDowntime = true
			}
		}
		for _, ack := range hydrated.Acknowledgements {
			if !ack.Active {
				continue
			}
			if _, ok := newHostCfg[ack.HostName]; !ok {
				continue
			}
			if !fullHydrate && !newlyAcquiredHosts[ack.HostName] {
				continue
			}
			d.acks[ack.ID] = ack
			if ack.ObjectType == domain.ObjectHost {
				if st, ok := newHosts[ack.HostName]; ok {
					st.Acknowledged = true
				}
			} else {
				if st, ok := newSvcs[domain.ServiceKey{HostName: ack.HostName, Description: ack.ServiceDesc}]; ok {
					st.Acknowledged = true
				}
			}
		}
		for _, c := range hydrated.Comments {
			if _, ok := newHostCfg[c.HostName]; !ok {
				continue
			}
			if !fullHydrate && !newlyAcquiredHosts[c.HostName] {
				continue
			}
			d.comments[c.ID] = c
		}
		for _, cd := range hydrated.ContactDowntimes {
			if cd.Cancelled {
				continue
			}
			cd.Active = !now.Before(cd.StartTime) && now.Before(cd.EndTime)
			d.contactDowntimes[cd.ID] = cd
		}
	}

	d.hostCfg = newHostCfg
	d.hosts = newHosts
	d.svcCfg = newSvcCfg
	d.svcs = newSvcs
	d.bpASTs = newBPs

	// Rebuild active downtime indices from both status flags and active downtime objects so
	// hydrated downtimes expire cleanly on the very first tick() without full-map scans.
	d.rebuildActiveDowntimeIndexLocked()

	// Rebuild dependency graph including bp_rule edges.
	d.rebuildGraphLocked()
	if hydrated != nil {
		graph.Analyze(d.depGraph, d.hosts, d.svcs)
	}

	// Rebuild scheduling heap with fast initial pacing.
	d.heap = nil
	d.queuedKeys = make(map[string]*scheduledItem)
	heap.Init(&d.heap)

	idx := 0
	total := len(slice.Hosts) + len(slice.Services)
	spread := func(i int) time.Duration {
		if total <= 1 {
			return 0
		}
		return time.Duration(i) * defaultStartupSpread / time.Duration(total)
	}
	for _, h := range slice.Hosts {
		st := d.hosts[h.Name]
		if st.ActiveChecksEnabled && h.CheckCommand != "" {
			due := now.Add(spread(idx))
			idx++
			d.scheduleItemLocked(domain.ObjectHost, h.Name, "", h.Realm, due, false)
			st.NextCheck = &due
		}
	}
	for _, s := range slice.Services {
		if s.BPRule != "" {
			continue
		}
		st := d.svcs[s.Key()]
		if st.ActiveChecksEnabled && s.CheckCommand != "" {
			due := now.Add(spread(idx))
			idx++
			d.scheduleItemLocked(domain.ObjectService, s.HostName, s.Description, s.Realm, due, false)
			st.NextCheck = &due
		}
	}

	// Re-enqueue pending durable outbox alerts on cold start/failover without duplicates.
	if len(pendingOutbox) > 0 {
		existingKeys := make(map[string]bool, d.actionCount+len(d.inflightAct))
		for i := range d.actionCount {
			qa := d.actionBuf[(d.actionHead+i)%len(d.actionBuf)]
			if qa.idempotencyKey != "" {
				existingKeys[qa.idempotencyKey] = true
			}
		}
		for _, ia := range d.inflightAct {
			if ia.item.idempotencyKey != "" {
				existingKeys[ia.item.idempotencyKey] = true
			}
		}
		for _, entry := range pendingOutbox {
			if entry.IdempotencyKey != "" && existingKeys[entry.IdempotencyKey] {
				continue
			}
			maxTries := entry.MaxAttempts
			if maxTries <= 0 {
				maxTries = d.opts.MaxNotificationAttempts
			}
			d.pushActionLocked(queuedAction{
				req:            entry.Request,
				idempotencyKey: entry.IdempotencyKey,
				attempts:       entry.Attempts,
				maxAttempts:    maxTries,
			})
			if entry.IdempotencyKey != "" {
				existingKeys[entry.IdempotencyKey] = true
			}
		}
	}

	d.statHostCount.Store(int64(len(d.hosts)))
	d.statServiceCount.Store(int64(len(d.svcs)))
	d.syncQueueStatsLocked()

	// Emit full initial sync brok (marshaled outside d.mu).
	pending := []pendingBrok{{
		typ:     domain.BrokInitialSync,
		ts:      now,
		payload: d.buildInitialSyncPayloadLocked(),
	}}
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	return nil
}

func (d *Daemon) rebuildActiveDowntimeIndexLocked() {
	d.activeHostDowntimes = make(map[string]int)
	d.activeSvcDowntimes = make(map[domain.ServiceKey]int)
	for name, h := range d.hosts {
		if h.InDowntime || h.DowntimeDepth > 0 {
			d.activeHostDowntimes[name] = h.DowntimeDepth
		}
	}
	for k, s := range d.svcs {
		if s.InDowntime || s.DowntimeDepth > 0 {
			d.activeSvcDowntimes[k] = s.DowntimeDepth
		}
	}
	for _, dt := range d.downtimes {
		if dt.Cancelled {
			continue
		}
		if dt.ObjectType == domain.ObjectHost {
			if _, ok := d.activeHostDowntimes[dt.HostName]; !ok && dt.Active {
				d.activeHostDowntimes[dt.HostName] = 1
			}
		} else {
			k := domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}
			if _, ok := d.activeSvcDowntimes[k]; !ok && dt.Active {
				d.activeSvcDowntimes[k] = 1
			}
		}
	}
	d.hasActiveDowntime = len(d.activeHostDowntimes) > 0 || len(d.activeSvcDowntimes) > 0 || len(d.downtimes) > 0
}

func applyRetainedHostFields(dst, src *domain.HostStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = cloneTimePtr(src.LastCheck)
	dst.LastStateChange = cloneTimePtr(src.LastStateChange)
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = cloneTimePtr(src.LastHardStateChange)
	dst.LastNotification = cloneTimePtr(src.LastNotification)
	dst.NotificationNumber = src.NotificationNumber
	dst.ProblemStartedAt = cloneTimePtr(src.ProblemStartedAt)
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = cloneInts(src.StateHistory)
	dst.Acknowledged = src.Acknowledged
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.ActiveChecksEnabled = src.ActiveChecksEnabled
	dst.PassiveChecksEnabled = src.PassiveChecksEnabled
	dst.NotificationsEnabled = src.NotificationsEnabled
	dst.EventHandlerEnabled = src.EventHandlerEnabled
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = clonePerfMetrics(src.Perfdata)
	dst.PerfdataRaw = src.PerfdataRaw
}

func applyRetainedServiceFields(dst, src *domain.ServiceStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = cloneTimePtr(src.LastCheck)
	dst.LastStateChange = cloneTimePtr(src.LastStateChange)
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = cloneTimePtr(src.LastHardStateChange)
	dst.LastNotification = cloneTimePtr(src.LastNotification)
	dst.NotificationNumber = src.NotificationNumber
	dst.ProblemStartedAt = cloneTimePtr(src.ProblemStartedAt)
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = cloneInts(src.StateHistory)
	dst.Acknowledged = src.Acknowledged
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.ActiveChecksEnabled = src.ActiveChecksEnabled
	dst.PassiveChecksEnabled = src.PassiveChecksEnabled
	dst.NotificationsEnabled = src.NotificationsEnabled
	dst.EventHandlerEnabled = src.EventHandlerEnabled
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = clonePerfMetrics(src.Perfdata)
	dst.PerfdataRaw = src.PerfdataRaw
}

func (d *Daemon) rebuildGraphLocked() {
	hosts := make([]domain.Host, 0, len(d.hostCfg))
	sortedHosts := make([]string, 0, len(d.hostCfg))
	for name, h := range d.hostCfg {
		hosts = append(hosts, h)
		sortedHosts = append(sortedHosts, name)
	}
	sort.Strings(sortedHosts)
	d.sortedHosts = sortedHosts

	svcs := make([]domain.Service, 0, len(d.svcCfg))
	hostServices := make(map[string][]string, len(d.hostCfg))
	for _, s := range d.svcCfg {
		svcs = append(svcs, s)
		hostServices[s.HostName] = append(hostServices[s.HostName], s.Description)
	}
	for h := range hostServices {
		sort.Strings(hostServices[h])
	}
	d.hostServices = hostServices

	lookup := d.stateLookupLocked()
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID, len(d.bpASTs))
	bpCompiled := make(map[domain.ServiceKey]*bprule.CompiledRule, len(d.bpASTs))
	bpByDep := make(map[bprule.NodeID][]domain.ServiceKey, len(d.bpASTs)*2)

	for k, ast := range d.bpASTs {
		compiled := bprule.Compile(ast, lookup)
		bpCompiled[k] = compiled
		bpDeps[k] = compiled.Dependencies
		for _, dep := range compiled.Dependencies {
			bpByDep[dep] = append(bpByDep[dep], k)
		}
	}
	d.bpCompiled = bpCompiled
	d.bpByDep = bpByDep
	d.depGraph = graph.New(hosts, svcs, d.hostDeps, d.svcDeps, bpDeps)
}

type schedLookup struct {
	hosts        map[string]*domain.HostStatus
	svcs         map[domain.ServiceKey]*domain.ServiceStatus
	sortedHosts  []string
	hostServices map[string][]string
}

func (l schedLookup) Hosts() []string                   { return l.sortedHosts }
func (l schedLookup) Services(hostName string) []string { return l.hostServices[hostName] }

func (l schedLookup) HostState(hostName string) (domain.HostState, bool) {
	h, ok := l.hosts[hostName]
	if !ok {
		return domain.HostPending, false
	}
	return h.State, true
}

func (l schedLookup) ServiceState(hostName, serviceDesc string) (domain.ServiceState, bool) {
	s, ok := l.svcs[domain.ServiceKey{HostName: hostName, Description: serviceDesc}]
	if !ok {
		return domain.ServicePending, false
	}
	return s.State, true
}

func (d *Daemon) stateLookupLocked() bprule.StateLookup {
	return schedLookup{
		hosts:        d.hosts,
		svcs:         d.svcs,
		sortedHosts:  d.sortedHosts,
		hostServices: d.hostServices,
	}
}

func (d *Daemon) buildFSMEvalContextLocked(now time.Time, resultMods []domain.ResultModulation, biMods []domain.BusinessImpactModulation) fsm.EvalContext {
	return fsm.EvalContext{
		Now:                  now,
		Periods:              d.periods,
		SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
		ResultModulations:    resultMods,
		BIModulations:        biMods,
		ContactGroups:        d.contactGrpPtrs,
		HostDependencies:     d.hostDeps,
		ServiceDependencies:  d.svcDeps,
		HostStates:           d.hosts,
		ServiceStates:        d.svcs,
	}
}

func (d *Daemon) applyCheckResultLocked(res domain.CheckResult, checkMods []string, now time.Time, pending *[]pendingBrok, outboxOps *[]outboxOp) bool {
	if len(res.Perfdata) == 0 && strings.TrimSpace(res.PerfdataRaw) != "" {
		if parsed, err := perfdata.Parse(res.PerfdataRaw); err == nil {
			res.Perfdata = parsed
		}
	}

	if res.ObjectType == domain.ObjectHost {
		cfg, okC := d.hostCfg[res.HostName]
		st, okS := d.hosts[res.HostName]
		if !okC || !okS {
			return false
		}
		prevState := st.State
		evalCfg := cfg
		if trigs := d.resolveCompiledTriggersLocked(cfg.Triggers); len(trigs) > 0 {
			tout := trigger.EvaluateCompiled(trigs, trigger.EvalInput{
				ObjectType:     domain.ObjectHost,
				HostName:       cfg.Name,
				ExitCode:       res.ExitCode,
				Output:         res.Output,
				Perfdata:       res.Perfdata,
				BusinessImpact: cfg.BusinessImpact,
			})
			if len(tout.MatchedTriggers) > 0 {
				res.ExitCode = tout.ExitCode
				res.Output = tout.Output
				res.Perfdata = tout.Perfdata
				evalCfg.BusinessImpact = tout.BusinessImpact.Clamp()
			}
		}
		ctx := d.buildFSMEvalContextLocked(
			now,
			d.resolveResultModsLocked(evalCfg.ResultModulations),
			d.resolveBIModsLocked(evalCfg.BIModulations),
		)
		tr := fsm.EvaluateHostCheck(st, evalCfg, res, d.hostEscs[cfg.Name], ctx)
		st.EventHandler = cfg.EventHandler
		st.EventHandlerEnabled = cfg.EventHandlerEnabled
		st.ActiveModulations = mergeUniqueStrings(checkMods, st.ActiveModulations)
		if tr.ClearAck {
			d.clearNonPersistentAcksLocked(domain.ObjectHost, cfg.Name, "", now, pending)
		}
		if tr.HistoryEntry != nil {
			*pending = append(*pending, pendingBrok{typ: domain.BrokStateHistory, ts: now, payload: *tr.HistoryEntry})
		}
		if tr.EventHandler != nil {
			d.enqueueHostEventHandlerLocked(cfg, st, tr.EventHandler, now, outboxOps)
		}
		for _, n := range tr.Notifications {
			d.enqueueHostNotificationsLocked(cfg, st, n, "", "", now, outboxOps)
		}
		if len(res.Perfdata) > 0 {
			appendPerfdataPending(pending, cfg.Name, "", res.Perfdata, res.CheckTime)
		}
		if !res.Passive && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
			interval := cfg.CheckInterval
			if st.State.IsProblem() && st.StateType == domain.StateSoft && cfg.RetryInterval > 0 {
				interval = cfg.RetryInterval
			}
			due := now.Add(interval)
			st.NextCheck = &due
			d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, due, false)
		}
		*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
		return prevState != st.State || tr.StateChanged
	}

	key := domain.ServiceKey{HostName: res.HostName, Description: res.ServiceDesc}
	cfg, okC := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !okC || !okS {
		return false
	}
	prevState := st.State
	evalCfg := cfg
	if trigs := d.resolveCompiledTriggersLocked(cfg.Triggers); len(trigs) > 0 {
		tout := trigger.EvaluateCompiled(trigs, trigger.EvalInput{
			ObjectType:     domain.ObjectService,
			HostName:       cfg.HostName,
			ServiceDesc:    cfg.Description,
			ExitCode:       res.ExitCode,
			Output:         res.Output,
			Perfdata:       res.Perfdata,
			BusinessImpact: cfg.BusinessImpact,
		})
		if len(tout.MatchedTriggers) > 0 {
			res.ExitCode = tout.ExitCode
			res.Output = tout.Output
			res.Perfdata = tout.Perfdata
			evalCfg.BusinessImpact = tout.BusinessImpact.Clamp()
		}
	}
	ctx := d.buildFSMEvalContextLocked(
		now,
		d.resolveResultModsLocked(evalCfg.ResultModulations),
		d.resolveBIModsLocked(evalCfg.BIModulations),
	)
	tr := fsm.EvaluateServiceCheck(st, evalCfg, res, d.svcEscs[key], ctx)
	st.EventHandler = cfg.EventHandler
	st.EventHandlerEnabled = cfg.EventHandlerEnabled
	st.ActiveModulations = mergeUniqueStrings(checkMods, st.ActiveModulations)
	if tr.ClearAck {
		d.clearNonPersistentAcksLocked(domain.ObjectService, cfg.HostName, cfg.Description, now, pending)
	}
	if tr.HistoryEntry != nil {
		*pending = append(*pending, pendingBrok{typ: domain.BrokStateHistory, ts: now, payload: *tr.HistoryEntry})
	}
	if tr.EventHandler != nil {
		d.enqueueServiceEventHandlerLocked(cfg, st, tr.EventHandler, now, outboxOps)
	}
	for _, n := range tr.Notifications {
		d.enqueueServiceNotificationsLocked(cfg, st, n, "", "", now, outboxOps)
	}
	if len(res.Perfdata) > 0 {
		appendPerfdataPending(pending, cfg.HostName, cfg.Description, res.Perfdata, res.CheckTime)
	}
	if !res.Passive && st.ActiveChecksEnabled && cfg.CheckCommand != "" && cfg.BPRule == "" {
		interval := cfg.CheckInterval
		if st.State.IsProblem() && st.StateType == domain.StateSoft && cfg.RetryInterval > 0 {
			interval = cfg.RetryInterval
		}
		due := now.Add(interval)
		st.NextCheck = &due
		d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, due, false)
	}
	*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
	return prevState != st.State || tr.StateChanged
}

func (d *Daemon) markDirtyBPsLocked(dirtyBPs *map[domain.ServiceKey]struct{}, objType domain.ObjectType, hostName, svcDesc string) {
	if len(d.bpByDep) == 0 {
		return
	}
	var depID bprule.NodeID
	if objType == domain.ObjectHost {
		depID = bprule.NodeID{HostName: hostName}
	} else {
		depID = bprule.NodeID{HostName: hostName, ServiceDesc: svcDesc}
	}
	if affected := d.bpByDep[depID]; len(affected) > 0 {
		if *dirtyBPs == nil {
			*dirtyBPs = make(map[domain.ServiceKey]struct{}, len(affected))
		}
		for _, k := range affected {
			(*dirtyBPs)[k] = struct{}{}
		}
	}
}

func (d *Daemon) evaluateBPRulesLocked(now time.Time, pending *[]pendingBrok, outboxOps *[]outboxOp) {
	if len(d.bpCompiled) == 0 {
		return
	}
	all := make(map[domain.ServiceKey]struct{}, len(d.bpCompiled))
	for k := range d.bpCompiled {
		all[k] = struct{}{}
	}
	d.evaluateDirtyBPRulesLocked(all, now, pending, outboxOps)
}

func (d *Daemon) evaluateDirtyBPRulesLocked(dirty map[domain.ServiceKey]struct{}, now time.Time, pending *[]pendingBrok, outboxOps *[]outboxOp) {
	if len(dirty) == 0 || len(d.bpCompiled) == 0 {
		return
	}
	lookup := d.stateLookupLocked()
	curDirty := dirty
	for range 3 {
		var nextDirty map[domain.ServiceKey]struct{}
		for key := range curDirty {
			compiled := d.bpCompiled[key]
			cfg := d.svcCfg[key]
			st := d.svcs[key]
			if compiled == nil || st == nil {
				continue
			}
			if st.State == domain.ServicePending && d.hasPendingDepLocked(compiled.Dependencies) {
				continue
			}
			eval := compiled.Evaluate(lookup)
			prevState := st.State
			prevExpl := st.BPExplanation
			if prevState == eval.State && prevExpl == eval.Explanation && st.StateType == domain.StateHard {
				continue
			}
			res := domain.CheckResult{
				ObjectType:  domain.ObjectService,
				HostName:    key.HostName,
				ServiceDesc: key.Description,
				ExitCode:    int(eval.State),
				Output:      fmt.Sprintf("BP %s - %s", eval.State.String(), eval.Explanation),
				CheckTime:   now,
				Passive:     true,
			}
			tr := fsm.EvaluateServiceCheck(st, cfg, res, d.svcEscs[key], d.buildFSMEvalContextLocked(
				now,
				d.resolveResultModsLocked(cfg.ResultModulations),
				d.resolveBIModsLocked(cfg.BIModulations),
			))
			st.EventHandler = cfg.EventHandler
			st.EventHandlerEnabled = cfg.EventHandlerEnabled
			st.BPExplanation = eval.Explanation
			if tr.StateChanged || prevState != st.State || prevExpl != eval.Explanation {
				if tr.HistoryEntry != nil {
					*pending = append(*pending, pendingBrok{typ: domain.BrokStateHistory, ts: now, payload: *tr.HistoryEntry})
				}
				if tr.EventHandler != nil {
					d.enqueueServiceEventHandlerLocked(cfg, st, tr.EventHandler, now, outboxOps)
				}
				for _, n := range tr.Notifications {
					d.enqueueServiceNotificationsLocked(cfg, st, n, "", "", now, outboxOps)
				}
				*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
				if parents := d.bpByDep[bprule.NodeID{HostName: key.HostName, ServiceDesc: key.Description}]; len(parents) > 0 {
					if nextDirty == nil {
						nextDirty = make(map[domain.ServiceKey]struct{}, len(parents))
					}
					for _, pk := range parents {
						nextDirty[pk] = struct{}{}
					}
				}
			}
		}
		if len(nextDirty) == 0 {
			break
		}
		curDirty = nextDirty
	}
}

func (d *Daemon) hasPendingDepLocked(deps []bprule.NodeID) bool {
	for _, dep := range deps {
		if dep.IsService() {
			if s, ok := d.svcs[domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDesc}]; ok && s.State == domain.ServicePending {
				return true
			}
		} else {
			if h, ok := d.hosts[dep.HostName]; ok && h.State == domain.HostPending {
				return true
			}
		}
	}
	return false
}

func (d *Daemon) recomputeImpactGraphLocked(now time.Time, pending *[]pendingBrok) {
	if d.depGraph == nil {
		return
	}
	res := graph.Analyze(d.depGraph, d.hosts, d.svcs)
	for _, hName := range res.ChangedHosts {
		if h, ok := d.hosts[hName]; ok {
			h.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: h.Clone()})
		}
	}
	for _, key := range res.ChangedServices {
		if s, ok := d.svcs[key]; ok {
			s.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: s.Clone()})
		}
	}
}

// ExecuteCommand executes an operator external command atomically.
func (d *Daemon) ExecuteCommand(cmd domain.ExternalCommand) error {
	var (
		pending   []pendingBrok
		outboxOps []outboxOp
		commit    brokCommit
	)

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return ErrInactive
	}
	now := d.clk.Now()
	if !cmd.Timestamp.IsZero() {
		now = cmd.Timestamp
	}

	var execErr error
	switch cmd.Kind {
	case domain.CmdForceCheck:
		if cmd.ObjectType == domain.ObjectHost {
			cfg, ok := d.hostCfg[cmd.HostName]
			if !ok {
				execErr = fmt.Errorf("unknown host %q", cmd.HostName)
				break
			}
			d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", cfg.Realm, now, true)
			d.hosts[cmd.HostName].NextCheck = &now
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: d.hosts[cmd.HostName].Clone()})
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			cfg, ok := d.svcCfg[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			if cfg.BPRule != "" {
				d.evaluateBPRulesLocked(now, &pending, &outboxOps)
				d.recomputeImpactGraphLocked(now, &pending)
			} else {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, cfg.Realm, now, true)
				d.svcs[key].NextCheck = &now
				pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: d.svcs[key].Clone()})
			}
		}

	case domain.CmdAcknowledge:
		ack := domain.Acknowledgement{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			Sticky:      cmd.Sticky,
			Persistent:  cmd.Persistent,
			Notify:      cmd.Notify,
			Active:      true,
			CreatedAt:   now,
		}
		if cmd.ObjectType == domain.ObjectHost {
			st, ok := d.hosts[cmd.HostName]
			if !ok {
				execErr = fmt.Errorf("unknown host %q", cmd.HostName)
				break
			}
			st.Acknowledged = true
			st.UpdatedAt = now
			d.acks[ack.ID] = ack
			pending = append(pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: ack})
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
			if cmd.Notify {
				d.enqueueHostNotificationsLocked(d.hostCfg[cmd.HostName], st, fsm.NotificationEvent{
					Type: domain.NotificationAcknowledgement, State: st.State.String(), Output: st.Output,
				}, cmd.Author, cmd.Comment, now, &outboxOps)
			}
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			st.Acknowledged = true
			st.UpdatedAt = now
			d.acks[ack.ID] = ack
			pending = append(pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: ack})
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
			if cmd.Notify {
				d.enqueueServiceNotificationsLocked(d.svcCfg[key], st, fsm.NotificationEvent{
					Type: domain.NotificationAcknowledgement, State: st.State.String(), Output: st.Output,
				}, cmd.Author, cmd.Comment, now, &outboxOps)
			}
		}

	case domain.CmdRemoveAck:
		for id, a := range d.acks {
			if a.Active && a.ObjectType == cmd.ObjectType && a.HostName == cmd.HostName && a.ServiceDesc == cmd.ServiceDesc {
				a.Active = false
				d.acks[id] = a
				pending = append(pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
			}
		}
		if cmd.ObjectType == domain.ObjectHost {
			if st, ok := d.hosts[cmd.HostName]; ok {
				st.Acknowledged = false
				st.UpdatedAt = now
				pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
			}
		} else if st, ok := d.svcs[domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}]; ok {
			st.Acknowledged = false
			st.UpdatedAt = now
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
		}

	case domain.CmdScheduleDowntime:
		start := now
		if cmd.StartTime != nil {
			start = cmd.StartTime.UTC()
		}
		end := start.Add(2 * time.Hour)
		if cmd.EndTime != nil {
			end = cmd.EndTime.UTC()
		}
		if !end.After(start) {
			execErr = fmt.Errorf("downtime end_time must be after start_time")
			break
		}
		dt := domain.Downtime{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			StartTime:   start,
			EndTime:     end,
			Active:      !now.Before(start) && now.Before(end),
			CreatedAt:   now,
		}
		d.downtimes[dt.ID] = dt
		d.hasActiveDowntime = true
		pending = append(pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		d.refreshDowntimesLocked(now, &pending)

	case domain.CmdCancelDowntime:
		dt, ok := d.downtimes[cmd.TargetID]
		if !ok {
			execErr = fmt.Errorf("unknown downtime %q", cmd.TargetID)
			break
		}
		dt.Cancelled = true
		dt.Active = false
		d.downtimes[dt.ID] = dt
		pending = append(pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		d.refreshDowntimesLocked(now, &pending)

	case domain.CmdScheduleContactDowntime:
		contactName := strings.TrimSpace(cmd.ContactName)
		if contactName == "" {
			execErr = fmt.Errorf("contact_name is required")
			break
		}
		start := now
		if cmd.StartTime != nil {
			start = cmd.StartTime.UTC()
		}
		end := start.Add(2 * time.Hour)
		if cmd.EndTime != nil {
			end = cmd.EndTime.UTC()
		}
		if !end.After(start) {
			execErr = fmt.Errorf("contact downtime end_time must be after start_time")
			break
		}
		id := strings.TrimSpace(cmd.TargetID)
		if id == "" {
			id = uuid.NewString()
		}
		cd := domain.ContactDowntime{
			ID:          id,
			ContactName: contactName,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			StartTime:   start,
			EndTime:     end,
			Active:      !now.Before(start) && now.Before(end),
			CreatedAt:   now,
		}
		d.contactDowntimes[cd.ID] = cd
		pending = append(pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})

	case domain.CmdCancelContactDowntime:
		cd, ok := d.contactDowntimes[cmd.TargetID]
		if !ok {
			execErr = fmt.Errorf("unknown contact downtime %q", cmd.TargetID)
			break
		}
		cd.Cancelled = true
		cd.Active = false
		d.contactDowntimes[cd.ID] = cd
		pending = append(pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})

	case domain.CmdAddComment:
		c := domain.Comment{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Content:     cmd.Comment,
			Persistent:  cmd.Persistent,
			CreatedAt:   now,
		}
		d.comments[c.ID] = c
		pending = append(pending, pendingBrok{typ: domain.BrokComment, ts: now, payload: c})

	case domain.CmdDeleteComment:
		delete(d.comments, cmd.TargetID)
		pending = append(pending, pendingBrok{typ: domain.BrokCommentDelete, ts: now, payload: map[string]string{"id": cmd.TargetID}})

	case domain.CmdEnableChecks, domain.CmdDisableChecks:
		enabled := cmd.Kind == domain.CmdEnableChecks
		if cmd.ObjectType == domain.ObjectHost {
			st, ok := d.hosts[cmd.HostName]
			if !ok {
				execErr = fmt.Errorf("unknown host %q", cmd.HostName)
				break
			}
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled {
				d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", d.hostCfg[cmd.HostName].Realm, now, false)
			}
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled && d.svcCfg[key].BPRule == "" {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, d.svcCfg[key].Realm, now, false)
			}
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
		}

	case domain.CmdEnableNotifications, domain.CmdDisableNotifications:
		enabled := cmd.Kind == domain.CmdEnableNotifications
		if cmd.ObjectType == domain.ObjectHost {
			st, ok := d.hosts[cmd.HostName]
			if !ok {
				execErr = fmt.Errorf("unknown host %q", cmd.HostName)
				break
			}
			st.NotificationsEnabled = enabled
			st.UpdatedAt = now
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			st.NotificationsEnabled = enabled
			st.UpdatedAt = now
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
		}

	case domain.CmdPassiveCheckResult:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		objType := domain.ObjectHost
		if cmd.ServiceDesc != "" {
			objType = domain.ObjectService
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			if _, ok := d.svcCfg[key]; !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
		}
		res := domain.CheckResult{
			ObjectType:  objType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			ExitCode:    cmd.ExitCode,
			Output:      cmd.Output,
			PerfdataRaw: cmd.PerfdataRaw,
			CheckTime:   now,
			Passive:     true,
		}
		var dirtyBPs map[domain.ServiceKey]struct{}
		stateChanged := d.applyCheckResultLocked(res, nil, now, &pending, &outboxOps)
		if stateChanged {
			d.markDirtyBPsLocked(&dirtyBPs, objType, cmd.HostName, cmd.ServiceDesc)
			if len(dirtyBPs) > 0 {
				d.evaluateDirtyBPRulesLocked(dirtyBPs, now, &pending, &outboxOps)
			}
			d.recomputeImpactGraphLocked(now, &pending)
		}

	default:
		execErr = fmt.Errorf("unsupported command %q", cmd.Kind)
	}

	d.syncQueueStatsLocked()
	if execErr == nil {
		commit = d.beginBrokCommitLocked(pending)
	}
	d.mu.Unlock()

	if execErr != nil {
		return execErr
	}
	d.finishBrokCommit(commit)
	d.runOutboxOps(outboxOps)
	return nil
}

func (d *Daemon) applyCheckModulationsLocked(modNames []string, now time.Time) (string, string) {
	for _, name := range modNames {
		cm, ok := d.checkMods[name]
		if !ok || cm.CheckCommand == "" {
			continue
		}
		if d.periods.IsActive(cm.CheckPeriod, now) {
			return cm.CheckCommand, cm.Name
		}
	}
	return "", ""
}

func (d *Daemon) applyMacroModulationsLocked(base map[string]string, modNames []string, now time.Time) (map[string]string, []string) {
	var active []string
	var merged map[string]string
	for _, name := range modNames {
		mm, ok := d.macroMods[name]
		if !ok || len(mm.Macros) == 0 {
			continue
		}
		if !d.periods.IsActive(mm.ModulationPeriod, now) {
			continue
		}
		if merged == nil {
			merged = make(map[string]string, len(base)+len(mm.Macros))
			for k, v := range base {
				merged[k] = v
			}
		}
		for k, v := range mm.Macros {
			target := strings.TrimPrefix(k, "_")
			for existingKey := range merged {
				if strings.EqualFold(strings.TrimPrefix(existingKey, "_"), target) {
					delete(merged, existingKey)
				}
			}
			merged[k] = v
		}
		if mm.Name != "" {
			active = appendUniqueString(active, mm.Name)
		}
	}
	if merged == nil {
		return base, nil
	}
	return merged, active
}

func (d *Daemon) resolveResultModsLocked(names []string) []domain.ResultModulation {
	if len(names) == 0 {
		return nil
	}
	out := make([]domain.ResultModulation, 0, len(names))
	for _, name := range names {
		if m, ok := d.resultMods[name]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (d *Daemon) resolveBIModsLocked(names []string) []domain.BusinessImpactModulation {
	if len(names) == 0 {
		return nil
	}
	out := make([]domain.BusinessImpactModulation, 0, len(names))
	for _, name := range names {
		if m, ok := d.biMods[name]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (d *Daemon) resolveCompiledTriggersLocked(names []string) []*trigger.CompiledTrigger {
	if len(names) == 0 {
		return nil
	}
	out := make([]*trigger.CompiledTrigger, 0, len(names))
	for _, name := range names {
		if ct, ok := d.compiledTriggers[name]; ok && ct != nil {
			out = append(out, ct)
		}
	}
	return out
}

func (d *Daemon) isContactInDowntimeLocked(contactName string, now time.Time) bool {
	for _, cd := range d.contactDowntimes {
		if cd.ContactName != contactName || cd.Cancelled {
			continue
		}
		if !now.Before(cd.StartTime) && now.Before(cd.EndTime) {
			return true
		}
	}
	return false
}

func hostNotificationOptionCode(ev fsm.NotificationEvent, st *domain.HostStatus) string {
	switch strings.ToUpper(strings.TrimSpace(ev.Type)) {
	case domain.NotificationRecovery:
		return "r"
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop:
		return "f"
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd:
		return "s"
	case domain.NotificationProblem:
		if strings.EqualFold(ev.State, "UNREACHABLE") || (st != nil && st.State == domain.HostUnreachable) {
			return "u"
		}
		return "d"
	default:
		return ""
	}
}

func serviceNotificationOptionCode(ev fsm.NotificationEvent, st *domain.ServiceStatus) string {
	switch strings.ToUpper(strings.TrimSpace(ev.Type)) {
	case domain.NotificationRecovery:
		return "r"
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop:
		return "f"
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd:
		return "s"
	case domain.NotificationProblem:
		switch strings.ToUpper(strings.TrimSpace(ev.State)) {
		case "CRITICAL":
			return "c"
		case "UNKNOWN":
			return "u"
		case "WARNING":
			return "w"
		}
		if st != nil {
			switch st.State {
			case domain.ServiceCritical:
				return "c"
			case domain.ServiceUnknown:
				return "u"
			default:
				return "w"
			}
		}
		return "w"
	default:
		return ""
	}
}

func contactOptionAllowed(opts []string, code string) bool {
	if code != "" {
		return fsm.OptionAllowed(opts, code)
	}
	if len(opts) == 0 {
		return true
	}
	// Non-coded notifications (e.g. ACKNOWLEDGEMENT) are allowed unless contact sets n/none.
	return fsm.OptionAllowed(opts, "d") ||
		fsm.OptionAllowed(opts, "u") ||
		fsm.OptionAllowed(opts, "r") ||
		fsm.OptionAllowed(opts, "w") ||
		fsm.OptionAllowed(opts, "c") ||
		fsm.OptionAllowed(opts, "f") ||
		fsm.OptionAllowed(opts, "s")
}

func (d *Daemon) resolveCommandLocked(
	spec string,
	host *domain.Host,
	hostSt *domain.HostStatus,
	svc *domain.Service,
	svcSt *domain.ServiceStatus,
	contactName, notifType, notifComment, notifAuthor string,
	now time.Time,
) (string, []string, bool) {
	cmdName, args := macro.SplitCommandCall(spec)
	cmd, ok := d.commands[cmdName]
	if !ok {
		return "", nil, false
	}
	var contact *domain.Contact
	if contactName != "" {
		if c, exists := d.contacts[contactName]; exists {
			contact = &c
		}
	}
	mctx := macro.Context{
		Host:                host,
		HostStatus:          hostSt,
		Service:             svc,
		ServiceStatus:       svcSt,
		Contact:             contact,
		NotificationType:    notifType,
		NotificationComment: notifComment,
		NotificationAuthor:  notifAuthor,
		Args:                args,
		UserMacros:          d.userMacros,
		Now:                 now,
	}
	cmdLine := macro.Resolve(cmd.CommandLine, mctx)
	cmdArgs, err := macro.ResolveArgs(cmd.CommandLine, mctx)
	if err != nil {
		d.logger.Warn("failed to tokenize command args; falling back to command line", "command", cmdName, "err", err)
		cmdArgs = nil
	}
	return cmdLine, cmdArgs, true
}

func (d *Daemon) enqueueHostNotificationsLocked(cfg domain.Host, st *domain.HostStatus, ev fsm.NotificationEvent, author, comment string, now time.Time, outboxOps *[]outboxOp) {
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc && len(ev.Targets) > 0 {
		contacts = ev.Targets
	}
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	optCode := hostNotificationOptionCode(ev, st)

	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.HostNotificationsEnabled {
			continue
		}
		if d.isContactInDowntimeLocked(cname, now) {
			continue
		}

		cmdSpecs := d.selectHostNotificationCommandsLocked(c, effectiveBI, optCode, now)
		for _, cmdSpec := range cmdSpecs {
			cmdLine, cmdArgs, _ := d.resolveCommandLocked(cmdSpec, &cfg, st, nil, nil, cname, ev.Type, comment, author, now)
			if cmdLine == "" {
				cmdLine = "builtin://notify_log"
				cmdArgs = []string{"builtin://notify_log"}
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			reqID := d.nextReqID("act-")
			req := domain.NotificationRequest{
				ID:               reqID,
				Kind:             domain.NotificationKindNotification,
				ObjectType:       domain.ObjectHost,
				HostName:         cfg.Name,
				NotificationType: ev.Type,
				State:            ev.State,
				Output:           ev.Output,
				ContactName:      cname,
				ContactEmail:     c.Email,
				CommandName:      cmdName,
				CommandLine:      cmdLine,
				CommandArgs:      cmdArgs,
				Author:           author,
				Comment:          comment,
				Timeout:          10 * time.Second,
				CreatedAt:        now,
				Realm:            cfg.Realm,
				Scheduler:        d.opts.Name,
			}
			idemKey := fmt.Sprintf("%s:host:%s:%s:%s:%d:%s:%d",
				d.opts.Name, cfg.Name, ev.Type, cname, ev.Number, cmdName, now.UnixNano())
			d.enqueueActionWithOutboxLocked(req, idemKey, now, outboxOps)
		}
	}
	d.statActionsQueued.Store(int64(d.actionCount))
}

func (d *Daemon) enqueueServiceNotificationsLocked(cfg domain.Service, st *domain.ServiceStatus, ev fsm.NotificationEvent, author, comment string, now time.Time, outboxOps *[]outboxOp) {
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc && len(ev.Targets) > 0 {
		contacts = ev.Targets
	}
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	optCode := serviceNotificationOptionCode(ev, st)

	hCfg := d.hostCfg[cfg.HostName]
	hSt := d.hosts[cfg.HostName]
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.ServiceNotificationsEnabled {
			continue
		}
		if d.isContactInDowntimeLocked(cname, now) {
			continue
		}

		cmdSpecs := d.selectServiceNotificationCommandsLocked(c, effectiveBI, optCode, now)
		for _, cmdSpec := range cmdSpecs {
			cmdLine, cmdArgs, _ := d.resolveCommandLocked(cmdSpec, &hCfg, hSt, &cfg, st, cname, ev.Type, comment, author, now)
			if cmdLine == "" {
				cmdLine = "builtin://notify_log"
				cmdArgs = []string{"builtin://notify_log"}
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			reqID := d.nextReqID("act-")
			req := domain.NotificationRequest{
				ID:               reqID,
				Kind:             domain.NotificationKindNotification,
				ObjectType:       domain.ObjectService,
				HostName:         cfg.HostName,
				ServiceDesc:      cfg.Description,
				NotificationType: ev.Type,
				State:            ev.State,
				Output:           ev.Output,
				ContactName:      cname,
				ContactEmail:     c.Email,
				CommandName:      cmdName,
				CommandLine:      cmdLine,
				CommandArgs:      cmdArgs,
				Author:           author,
				Comment:          comment,
				Timeout:          10 * time.Second,
				CreatedAt:        now,
				Realm:            cfg.Realm,
				Scheduler:        d.opts.Name,
			}
			idemKey := fmt.Sprintf("%s:svc:%s:%s:%s:%s:%d:%s:%d",
				d.opts.Name, cfg.HostName, cfg.Description, ev.Type, cname, ev.Number, cmdName, now.UnixNano())
			d.enqueueActionWithOutboxLocked(req, idemKey, now, outboxOps)
		}
	}
	d.statActionsQueued.Store(int64(d.actionCount))
}

func (d *Daemon) selectHostNotificationCommandsLocked(c domain.Contact, effectiveBI domain.BusinessImpact, optCode string, now time.Time) []string {
	if len(c.NotificationWays) == 0 {
		if c.HostNotificationPeriod != "" && d.periods != nil && !d.periods.IsActive(c.HostNotificationPeriod, now) {
			return nil
		}
		if !contactOptionAllowed(c.HostNotificationOptions, optCode) {
			return nil
		}
		if len(c.HostNotificationCommands) > 0 {
			return c.HostNotificationCommands
		}
		return []string{"notify-log"}
	}

	var cmds []string
	for _, wayName := range c.NotificationWays {
		way, ok := d.notificationWays[wayName]
		if !ok {
			continue
		}
		if effectiveBI < way.MinBusinessImpact {
			continue
		}
		period := way.HostNotificationPeriod
		if period == "" {
			period = c.HostNotificationPeriod
		}
		if period != "" && d.periods != nil && !d.periods.IsActive(period, now) {
			continue
		}
		opts := way.HostNotificationOptions
		if len(opts) == 0 {
			opts = c.HostNotificationOptions
		}
		if !contactOptionAllowed(opts, optCode) {
			continue
		}
		wayCmds := way.HostNotificationCommands
		if len(wayCmds) == 0 {
			wayCmds = c.HostNotificationCommands
		}
		if len(wayCmds) == 0 {
			wayCmds = []string{"notify-log"}
		}
		cmds = append(cmds, wayCmds...)
	}
	return cmds
}

func (d *Daemon) selectServiceNotificationCommandsLocked(c domain.Contact, effectiveBI domain.BusinessImpact, optCode string, now time.Time) []string {
	if len(c.NotificationWays) == 0 {
		if c.ServiceNotificationPeriod != "" && d.periods != nil && !d.periods.IsActive(c.ServiceNotificationPeriod, now) {
			return nil
		}
		if !contactOptionAllowed(c.ServiceNotificationOptions, optCode) {
			return nil
		}
		if len(c.ServiceNotificationCommands) > 0 {
			return c.ServiceNotificationCommands
		}
		return []string{"notify-log"}
	}

	var cmds []string
	for _, wayName := range c.NotificationWays {
		way, ok := d.notificationWays[wayName]
		if !ok {
			continue
		}
		if effectiveBI < way.MinBusinessImpact {
			continue
		}
		period := way.ServiceNotificationPeriod
		if period == "" {
			period = c.ServiceNotificationPeriod
		}
		if period != "" && d.periods != nil && !d.periods.IsActive(period, now) {
			continue
		}
		opts := way.ServiceNotificationOptions
		if len(opts) == 0 {
			opts = c.ServiceNotificationOptions
		}
		if !contactOptionAllowed(opts, optCode) {
			continue
		}
		wayCmds := way.ServiceNotificationCommands
		if len(wayCmds) == 0 {
			wayCmds = c.ServiceNotificationCommands
		}
		if len(wayCmds) == 0 {
			wayCmds = []string{"notify-log"}
		}
		cmds = append(cmds, wayCmds...)
	}
	return cmds
}

func (d *Daemon) enqueueHostEventHandlerLocked(cfg domain.Host, st *domain.HostStatus, ev *fsm.EventHandlerEvent, now time.Time, outboxOps *[]outboxOp) {
	hostCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		hostCopy.CustomVars = mergedVars
	}
	cmdName, _ := macro.SplitCommandCall(ev.CommandSpec)
	cmdLine, cmdArgs, ok := d.resolveCommandLocked(ev.CommandSpec, &hostCopy, st, nil, nil, "", domain.NotificationEventHandler, "", "", now)
	if !ok {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			mctx := macro.Context{
				Host:             &hostCopy,
				HostStatus:       st,
				NotificationType: domain.NotificationEventHandler,
				UserMacros:       d.userMacros,
				Now:              now,
			}
			cmdLine = macro.Resolve(ev.CommandSpec, mctx)
			var resolveErr error
			cmdArgs, resolveErr = macro.ResolveArgs(ev.CommandSpec, mctx)
			if resolveErr != nil {
				d.logger.Warn("resolve event_handler args failed for host", "host", cfg.Name, "command", cmdName, "err", resolveErr)
			}
		} else {
			d.logger.Warn("unknown event_handler command for host", "host", cfg.Name, "command", cmdName)
			return
		}
	}
	timeout := cfg.CheckTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	reqID := d.nextReqID("act-")
	req := domain.NotificationRequest{
		ID:               reqID,
		Kind:             domain.NotificationKindEventHandler,
		ObjectType:       domain.ObjectHost,
		HostName:         ev.HostName,
		NotificationType: domain.NotificationEventHandler,
		State:            ev.State,
		Output:           ev.Output,
		CommandName:      cmdName,
		CommandLine:      cmdLine,
		CommandArgs:      cmdArgs,
		Timeout:          timeout,
		CreatedAt:        now,
		Realm:            cfg.Realm,
		Scheduler:        d.opts.Name,
	}
	idemKey := fmt.Sprintf("%s:eh:host:%s:%s:%d:%d", d.opts.Name, cfg.Name, cmdName, ev.Attempt, now.UnixNano())
	d.enqueueActionWithOutboxLocked(req, idemKey, now, outboxOps)
	d.statActionsQueued.Store(int64(d.actionCount))
}

func (d *Daemon) enqueueServiceEventHandlerLocked(cfg domain.Service, st *domain.ServiceStatus, ev *fsm.EventHandlerEvent, now time.Time, outboxOps *[]outboxOp) {
	hCfgCopy := d.hostCfg[cfg.HostName]
	if mergedHostVars, modNames := d.applyMacroModulationsLocked(hCfgCopy.CustomVars, hCfgCopy.MacroModulations, now); len(modNames) > 0 {
		hCfgCopy.CustomVars = mergedHostVars
	}
	svcCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		svcCopy.CustomVars = mergedVars
	}
	hSt := d.hosts[cfg.HostName]
	cmdName, _ := macro.SplitCommandCall(ev.CommandSpec)
	cmdLine, cmdArgs, ok := d.resolveCommandLocked(ev.CommandSpec, &hCfgCopy, hSt, &svcCopy, st, "", domain.NotificationEventHandler, "", "", now)
	if !ok {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			mctx := macro.Context{
				Host:             &hCfgCopy,
				HostStatus:       hSt,
				Service:          &svcCopy,
				ServiceStatus:    st,
				NotificationType: domain.NotificationEventHandler,
				UserMacros:       d.userMacros,
				Now:              now,
			}
			cmdLine = macro.Resolve(ev.CommandSpec, mctx)
			var resolveErr error
			cmdArgs, resolveErr = macro.ResolveArgs(ev.CommandSpec, mctx)
			if resolveErr != nil {
				d.logger.Warn("resolve event_handler args failed for service", "host", cfg.HostName, "service", cfg.Description, "command", cmdName, "err", resolveErr)
			}
		} else {
			d.logger.Warn("unknown event_handler command for service", "host", cfg.HostName, "service", cfg.Description, "command", cmdName)
			return
		}
	}
	timeout := cfg.CheckTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	reqID := d.nextReqID("act-")
	req := domain.NotificationRequest{
		ID:               reqID,
		Kind:             domain.NotificationKindEventHandler,
		ObjectType:       domain.ObjectService,
		HostName:         ev.HostName,
		ServiceDesc:      ev.ServiceDesc,
		NotificationType: domain.NotificationEventHandler,
		State:            ev.State,
		Output:           ev.Output,
		CommandName:      cmdName,
		CommandLine:      cmdLine,
		CommandArgs:      cmdArgs,
		Timeout:          timeout,
		CreatedAt:        now,
		Realm:            cfg.Realm,
		Scheduler:        d.opts.Name,
	}
	idemKey := fmt.Sprintf("%s:eh:svc:%s:%s:%s:%d:%d", d.opts.Name, cfg.HostName, cfg.Description, cmdName, ev.Attempt, now.UnixNano())
	d.enqueueActionWithOutboxLocked(req, idemKey, now, outboxOps)
	d.statActionsQueued.Store(int64(d.actionCount))
}

func (d *Daemon) expandContactsLocked(direct, groups []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, c := range direct {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, gname := range groups {
		if cg, ok := d.contactGrps[gname]; ok {
			for _, m := range cg.Members {
				if !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func (d *Daemon) clearNonPersistentAcksLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time, pending *[]pendingBrok) {
	for id, a := range d.acks {
		if a.Active && !a.Persistent && a.ObjectType == obj && a.HostName == hostName && a.ServiceDesc == svcDesc {
			a.Active = false
			*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
			delete(d.acks, id)
		}
	}
}

// refreshDowntimesLocked reconciles downtime windows in O(active_downtimes) using indexed maps
// instead of scanning all hosts and services every second.
func (d *Daemon) refreshDowntimesLocked(now time.Time, pending *[]pendingBrok) {
	if len(d.downtimes) == 0 && len(d.contactDowntimes) == 0 && !d.hasActiveDowntime &&
		len(d.activeHostDowntimes) == 0 && len(d.activeSvcDowntimes) == 0 {
		return
	}

	nextHostDepth := make(map[string]int)
	nextSvcDepth := make(map[domain.ServiceKey]int)
	pruneCutoff := now.Add(-1 * time.Hour)

	for id, dt := range d.downtimes {
		active := !dt.Cancelled && !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		if active != dt.Active {
			dt.Active = active
			d.downtimes[id] = dt
			*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		}
		if active {
			if dt.ObjectType == domain.ObjectHost {
				nextHostDepth[dt.HostName]++
			} else {
				nextSvcDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
			}
		} else if dt.Cancelled || dt.EndTime.Before(pruneCutoff) {
			delete(d.downtimes, id)
		}
	}

	// Update ONLY hosts that currently have or previously had active downtime: O(active_downtimes).
	for name, depth := range nextHostDepth {
		if h, ok := d.hosts[name]; ok && (depth != h.DowntimeDepth || !h.InDowntime) {
			h.DowntimeDepth = depth
			h.InDowntime = depth > 0
			h.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: h.Clone()})
		}
	}
	for name := range d.activeHostDowntimes {
		if _, stillActive := nextHostDepth[name]; stillActive {
			continue
		}
		if h, ok := d.hosts[name]; ok && (h.DowntimeDepth != 0 || h.InDowntime) {
			h.DowntimeDepth = 0
			h.InDowntime = false
			h.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: h.Clone()})
		}
	}

	// Update ONLY services that currently have or previously had active downtime: O(active_downtimes).
	for key, depth := range nextSvcDepth {
		if s, ok := d.svcs[key]; ok && (depth != s.DowntimeDepth || !s.InDowntime) {
			s.DowntimeDepth = depth
			s.InDowntime = depth > 0
			s.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: s.Clone()})
		}
	}
	for key := range d.activeSvcDowntimes {
		if _, stillActive := nextSvcDepth[key]; stillActive {
			continue
		}
		if s, ok := d.svcs[key]; ok && (s.DowntimeDepth != 0 || s.InDowntime) {
			s.DowntimeDepth = 0
			s.InDowntime = false
			s.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: s.Clone()})
		}
	}

	d.activeHostDowntimes = nextHostDepth
	d.activeSvcDowntimes = nextSvcDepth
	d.hasActiveDowntime = len(nextHostDepth) > 0 || len(nextSvcDepth) > 0

	for id, cd := range d.contactDowntimes {
		active := !cd.Cancelled && !now.Before(cd.StartTime) && now.Before(cd.EndTime)
		if active != cd.Active {
			cd.Active = active
			d.contactDowntimes[id] = cd
			*pending = append(*pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})
		}
		if !active && (cd.Cancelled || cd.EndTime.Before(pruneCutoff)) {
			delete(d.contactDowntimes, id)
		}
	}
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

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := make([]int, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func clonePerfMetrics(in []domain.PerfMetric) []domain.PerfMetric {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.PerfMetric, len(in))
	for i, m := range in {
		cp := m
		cp.Warn = cloneFloatPtr(m.Warn)
		cp.Crit = cloneFloatPtr(m.Crit)
		cp.Min = cloneFloatPtr(m.Min)
		cp.Max = cloneFloatPtr(m.Max)
		out[i] = cp
	}
	return out
}
