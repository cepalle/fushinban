// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/bprule"
	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultRPCTimeout         = 15 * time.Second
	defaultFailoverDrainDelay = 150 * time.Millisecond
)

// Options configures an Arbiter daemon.
type Options struct {
	Name                  string
	ConfigDir             string
	SatellitesFile        string   // optional external satellites.cfg path loaded alongside ConfigDir
	ExcludeCanonicalFiles []string // additional filenames or relative paths excluded from canonical sync and CRUD
	Address               string
	Port                  int
	Spare                 bool
	Token                 string
	TLS                   rpc.TLSConfig
	AuthOptions           rpc.AuthOptions
	Version               string
	HeartbeatInterval     time.Duration
	MaxMissed             int
	Satellites            []domain.SatelliteConfig // optional override (e.g. all-in-one ephemeral ports)
	Clock                 clock.Clock
	Logger                *slog.Logger
	Store                 store.Store       // optional; type-asserted for LeaseStore & CanonicalConfigStore
	LeaseTTL              time.Duration     // default max(3*HeartbeatInterval, 10*time.Second)
	ReadOnlyConfig        bool              // reject SaveConfigFile / DeleteConfigFile with 403 Forbidden
	FailoverDrainDelay    time.Duration     // default 150*time.Millisecond, context-cancellable
	PeerSchemes           map[string]string // optional per-peer "http"/"https" override keyed by satellite name
	// SingleInstance promises that no other installation uses the same database. An only
	// Scheduler then keeps sending alerts while the database is unreachable.
	SingleInstance bool
	// NagiosFiles has the Broker and the Receiver use the files that nagios.cfg names: status.dat,
	// objects.cache, the log, the command file...
	NagiosFiles bool
	// Stop ends the whole program for SHUTDOWN_PROGRAM, nil when the daemons are separate programs.
	Stop func()
}

// compiledSnapshot holds an immutable, pre-sorted view of the compiled configuration
// published via atomic.Pointer so readers (ConfigObjects, Edges, DiscoveryRules,
// ConfigSnapshot, /rpc/ping) are 100% lock-free.
type compiledSnapshot struct {
	cfg              *config.CompiledConfig
	val              config.ValidationResult
	loadedAt         time.Time
	edges            []graph.Edge
	counts           map[string]int
	configSnap       domain.ConfigSnapshot
	hosts            []domain.Host
	services         []domain.Service
	commands         []domain.Command
	contacts         []domain.Contact
	contactGroups    []domain.ContactGroup
	hostGroups       []domain.HostGroup
	serviceGroups    []domain.ServiceGroup
	periods          []domain.TimePeriod
	realms           []domain.Realm
	hostDeps         []domain.HostDependency
	serviceDeps      []domain.ServiceDependency
	hostEscs         []domain.HostEscalation
	serviceEscs      []domain.ServiceEscalation
	checkMods        []domain.CheckModulation
	resultMods       []domain.ResultModulation
	biMods           []domain.BusinessImpactModulation
	macroMods        []domain.MacroModulation
	discoveryRules   []domain.DiscoveryRule
	collectorSources []domain.CollectorSource
	notificationWays []domain.NotificationWay
	triggers         []domain.Trigger
}

func buildCompiledSnapshot(compiled *config.CompiledConfig, val config.ValidationResult, loadedAt time.Time) *compiledSnapshot {
	edges := computeEdges(compiled)
	counts := compiled.Counts()
	rawSummary, err := json.Marshal(counts)
	if err != nil {
		rawSummary = json.RawMessage(`{}`)
	}

	hosts := make([]domain.Host, 0, len(compiled.Hosts))
	for _, h := range compiled.Hosts {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })

	services := make([]domain.Service, 0, len(compiled.Services))
	for _, s := range compiled.Services {
		services = append(services, s)
	}
	sort.Slice(services, func(i, j int) bool {
		if services[i].HostName != services[j].HostName {
			return services[i].HostName < services[j].HostName
		}
		return services[i].Description < services[j].Description
	})

	commands := make([]domain.Command, 0, len(compiled.Commands))
	for _, c := range compiled.Commands {
		commands = append(commands, c)
	}
	sort.Slice(commands, func(i, j int) bool { return commands[i].Name < commands[j].Name })

	contacts := make([]domain.Contact, 0, len(compiled.Contacts))
	for _, c := range compiled.Contacts {
		contacts = append(contacts, c)
	}
	sort.Slice(contacts, func(i, j int) bool { return contacts[i].Name < contacts[j].Name })

	contactGroups := make([]domain.ContactGroup, 0, len(compiled.ContactGrp))
	for _, g := range compiled.ContactGrp {
		contactGroups = append(contactGroups, g)
	}
	sort.Slice(contactGroups, func(i, j int) bool { return contactGroups[i].Name < contactGroups[j].Name })

	hostGroups := make([]domain.HostGroup, 0, len(compiled.HostGrp))
	for _, g := range compiled.HostGrp {
		hostGroups = append(hostGroups, g)
	}
	sort.Slice(hostGroups, func(i, j int) bool { return hostGroups[i].Name < hostGroups[j].Name })

	serviceGroups := make([]domain.ServiceGroup, 0, len(compiled.ServiceGrp))
	for _, g := range compiled.ServiceGrp {
		serviceGroups = append(serviceGroups, g)
	}
	sort.Slice(serviceGroups, func(i, j int) bool { return serviceGroups[i].Name < serviceGroups[j].Name })

	periods := make([]domain.TimePeriod, 0, len(compiled.TimePeriod))
	for _, p := range compiled.TimePeriod {
		periods = append(periods, p)
	}
	sort.Slice(periods, func(i, j int) bool { return periods[i].Name < periods[j].Name })

	realms := make([]domain.Realm, 0, len(compiled.Realms))
	for _, r := range compiled.Realms {
		realms = append(realms, r)
	}
	sort.Slice(realms, func(i, j int) bool { return realms[i].Name < realms[j].Name })

	hostDeps := make([]domain.HostDependency, len(compiled.HostDeps))
	copy(hostDeps, compiled.HostDeps)
	slices.SortFunc(hostDeps, func(a, b domain.HostDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		return cmp.Compare(a.DependencyPeriod, b.DependencyPeriod)
	})

	serviceDeps := make([]domain.ServiceDependency, len(compiled.ServiceDeps))
	copy(serviceDeps, compiled.ServiceDeps)
	slices.SortFunc(serviceDeps, func(a, b domain.ServiceDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.ServiceDescription, b.ServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentServiceDescription, b.DependentServiceDescription); x != 0 {
			return x
		}
		return cmp.Compare(a.DependencyPeriod, b.DependencyPeriod)
	})

	hostEscs := make([]domain.HostEscalation, len(compiled.HostEscs))
	copy(hostEscs, compiled.HostEscs)
	slices.SortFunc(hostEscs, func(a, b domain.HostEscalation) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.FirstNotification, b.FirstNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.LastNotification, b.LastNotification); x != 0 {
			return x
		}
		return cmp.Compare(a.EscalationPeriod, b.EscalationPeriod)
	})

	serviceEscs := make([]domain.ServiceEscalation, len(compiled.ServiceEscs))
	copy(serviceEscs, compiled.ServiceEscs)
	slices.SortFunc(serviceEscs, func(a, b domain.ServiceEscalation) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.ServiceDescription, b.ServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.FirstNotification, b.FirstNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.LastNotification, b.LastNotification); x != 0 {
			return x
		}
		return cmp.Compare(a.EscalationPeriod, b.EscalationPeriod)
	})

	checkMods := make([]domain.CheckModulation, 0, len(compiled.CheckMods))
	for _, m := range compiled.CheckMods {
		checkMods = append(checkMods, m)
	}
	sort.Slice(checkMods, func(i, j int) bool { return checkMods[i].Name < checkMods[j].Name })

	resultMods := make([]domain.ResultModulation, 0, len(compiled.ResultMods))
	for _, m := range compiled.ResultMods {
		resultMods = append(resultMods, m)
	}
	sort.Slice(resultMods, func(i, j int) bool { return resultMods[i].Name < resultMods[j].Name })

	biMods := make([]domain.BusinessImpactModulation, 0, len(compiled.BIMods))
	for _, m := range compiled.BIMods {
		biMods = append(biMods, m)
	}
	sort.Slice(biMods, func(i, j int) bool { return biMods[i].Name < biMods[j].Name })

	macroMods := make([]domain.MacroModulation, 0, len(compiled.MacroMods))
	for _, m := range compiled.MacroMods {
		macroMods = append(macroMods, m)
	}
	sort.Slice(macroMods, func(i, j int) bool { return macroMods[i].Name < macroMods[j].Name })

	discoveryRules := make([]domain.DiscoveryRule, len(compiled.DiscoveryRules))
	copy(discoveryRules, compiled.DiscoveryRules)
	sort.Slice(discoveryRules, func(i, j int) bool { return discoveryRules[i].Name < discoveryRules[j].Name })

	collectorSources := make([]domain.CollectorSource, len(compiled.CollectorSources))
	copy(collectorSources, compiled.CollectorSources)
	sort.Slice(collectorSources, func(i, j int) bool { return collectorSources[i].Name < collectorSources[j].Name })

	notificationWays := make([]domain.NotificationWay, 0, len(compiled.NotificationWays))
	for _, nw := range compiled.NotificationWays {
		notificationWays = append(notificationWays, nw)
	}
	sort.Slice(notificationWays, func(i, j int) bool { return notificationWays[i].Name < notificationWays[j].Name })

	triggers := make([]domain.Trigger, 0, len(compiled.Triggers))
	for _, tr := range compiled.Triggers {
		triggers = append(triggers, tr)
	}
	sort.Slice(triggers, func(i, j int) bool { return triggers[i].Name < triggers[j].Name })

	return &compiledSnapshot{
		cfg:      compiled,
		val:      val,
		loadedAt: loadedAt,
		edges:    edges,
		counts:   counts,
		configSnap: domain.ConfigSnapshot{
			Hash:         compiled.Hash,
			Source:       compiled.Source,
			LoadedAt:     loadedAt,
			HostCount:    len(compiled.Hosts),
			ServiceCount: len(compiled.Services),
			CommandCount: len(compiled.Commands),
			ContactCount: len(compiled.Contacts),
			RealmCount:   len(compiled.Realms),
			RawSummary:   rawSummary,
		},
		hosts:            hosts,
		services:         services,
		commands:         commands,
		contacts:         contacts,
		contactGroups:    contactGroups,
		hostGroups:       hostGroups,
		serviceGroups:    serviceGroups,
		periods:          periods,
		realms:           realms,
		hostDeps:         hostDeps,
		serviceDeps:      serviceDeps,
		hostEscs:         hostEscs,
		serviceEscs:      serviceEscs,
		checkMods:        checkMods,
		resultMods:       resultMods,
		biMods:           biMods,
		macroMods:        macroMods,
		discoveryRules:   discoveryRules,
		collectorSources: collectorSources,
		notificationWays: notificationWays,
		triggers:         triggers,
	}
}

// Daemon implements the Fushinban Arbiter role: compiles and validates config,
// monitors satellite heartbeats, performs automatic spare failover, dispatches
// per-realm slices, and supports atomic hot reload.
//
// Lock ordering hierarchy (always acquire in this order to prevent deadlocks):
//  1. reconcileMu
//  2. mutateMu  (serializes config/reload mutations across DB + disk without blocking file readers)
//  3. fileMu    (protects local ConfigDir disk I/O & d.files; never held across DB network I/O)
//  4. mu        (protects in-memory daemon state; never held across network/disk I/O or JSON hashing)
type Daemon struct {
	opts              Options
	clk               clock.Clock
	logger            *slog.Logger
	client            *rpc.Client
	startedAt         time.Time
	leaseStore        store.LeaseStore
	canonicalStore    store.CanonicalConfigStore
	excludedCanonical canonicalExclusions
	peerSchemes       map[string]string
	loadDirFn         func(string) (*config.CompiledConfig, config.ValidationResult, error)
	writeFileFn       func(*os.Root, string, []byte) error

	// Lock-free atomic state for high-frequency readers (/rpc/ping, ConfigObjects, etc.).
	snapshot       atomic.Pointer[compiledSnapshot]
	activeAtomic   atomic.Bool
	leaderEpoch    atomic.Int64
	schedulerEpoch atomic.Int64
	heldLease      atomic.Bool

	reconcileMu sync.Mutex
	mutateMu    sync.Mutex
	fileMu      sync.RWMutex
	mu          sync.RWMutex

	active               bool
	canonicalSyncPending bool
	cfg                  *config.CompiledConfig
	satellites           map[string]*satState
	arbiters             map[string]*satState
	hostRoutes           map[string]string
	pushedHostOwners     map[string]string
	placement            hostPlacement
	peerCache            peerDirCache
	files                *configSync
}

// New constructs an Arbiter and validates the initial configuration directory.
func New(opts Options) (*Daemon, error) {
	if opts.Clock == nil {
		opts.Clock = clock.RealClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Name == "" {
		opts.Name = "arbiter-1"
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	if opts.HeartbeatInterval < 0 {
		return nil, fmt.Errorf("arbiter heartbeat_interval (%s) must be >= 0", opts.HeartbeatInterval)
	}
	if opts.LeaseTTL < 0 {
		return nil, fmt.Errorf("arbiter lease_ttl (%s) must be >= 0", opts.LeaseTTL)
	}
	if opts.HeartbeatInterval > 0 && opts.LeaseTTL > 0 && opts.LeaseTTL < 3*opts.HeartbeatInterval {
		return nil, fmt.Errorf("arbiter lease_ttl (%s) must be at least 3x heartbeat_interval (%s)", opts.LeaseTTL, opts.HeartbeatInterval)
	}
	if opts.HeartbeatInterval <= 0 {
		if opts.LeaseTTL > 0 && opts.LeaseTTL < 3*3*time.Second {
			opts.HeartbeatInterval = max(opts.LeaseTTL/3, time.Millisecond)
		} else {
			opts.HeartbeatInterval = 3 * time.Second
		}
	}
	if opts.MaxMissed <= 0 {
		opts.MaxMissed = 3
	}
	if opts.LeaseTTL <= 0 {
		opts.LeaseTTL = max(3*opts.HeartbeatInterval, 10*time.Second)
	}
	if opts.FailoverDrainDelay <= 0 {
		opts.FailoverDrainDelay = defaultFailoverDrainDelay
	}
	opts.SatellitesFile = strings.TrimSpace(opts.SatellitesFile)
	excludedCanonical := buildCanonicalExclusions(opts.SatellitesFile, opts.ExcludeCanonicalFiles)
	loadFn := opts.load().directory

	var peerSchemes map[string]string
	if len(opts.PeerSchemes) > 0 {
		peerSchemes = make(map[string]string, len(opts.PeerSchemes))
		for k, v := range opts.PeerSchemes {
			s := strings.ToLower(strings.TrimSpace(v))
			if s == "http" || s == "https" {
				peerSchemes[k] = s
			}
		}
	}

	var leaseStore store.LeaseStore
	var canonicalStore store.CanonicalConfigStore
	if opts.Store != nil {
		leaseStore, _ = opts.Store.(store.LeaseStore)
		canonicalStore, _ = opts.Store.(store.CanonicalConfigStore)
	}
	if opts.Spare && leaseStore == nil {
		return nil, errors.New("spare arbiter HA requires --database-url (a LeaseStore-backed store); unfenced peer-ping failover is not supported")
	}

	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:        rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleArbiter), opts.Token),
		Timeout:      defaultRPCTimeout,
		TLS:          opts.TLS,
		Role:         string(domain.RoleArbiter),
		GzipRequests: true,
	})
	if err != nil {
		return nil, fmt.Errorf("init rpc tls client: %w", err)
	}

	// When a distributed LeaseStore is configured, start standby (active=false)
	// until the leader lease is explicitly acquired in Reconcile.
	initialActive := leaseStore == nil
	deferStartupPull := opts.Spare && leaseStore != nil
	logger := opts.Logger.With("daemon", opts.Name, "role", "arbiter")

	files := newConfigSync(opts.ConfigDir, opts.SatellitesFile, excludedCanonical, loadFn, opts.Clock, logger)
	var canonicalEmptyAtStartup bool
	if canonicalStore != nil && !opts.ReadOnlyConfig && !deferStartupPull {
		syncCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		recorded, listErr := canonicalStore.ListCanonicalConfigFiles(syncCtx)
		cancel()
		switch {
		case listErr != nil:
			logger.Warn("failed to list canonical config files on startup; using local config dir", "err", listErr)
		case len(recorded) == 0:
			canonicalEmptyAtStartup = true
		default:
			// What changed on this disk is recorded once this Arbiter is the leader.
			if _, _, err := files.pull(recorded); err != nil {
				return nil, fmt.Errorf("sync canonical config %s: %w", opts.ConfigDir, err)
			}
		}
	}

	compiled, val, err := loadFn(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", opts.ConfigDir, err)
	}

	now := opts.Clock.Now()
	snap := buildCompiledSnapshot(compiled, val, now)

	d := &Daemon{
		opts:              opts,
		clk:               opts.Clock,
		logger:            logger,
		client:            client,
		startedAt:         now,
		leaseStore:        leaseStore,
		canonicalStore:    canonicalStore,
		excludedCanonical: excludedCanonical,
		peerSchemes:       peerSchemes,
		loadDirFn:         loadFn,
		active:            initialActive,
		cfg:               compiled,
		satellites:        make(map[string]*satState),
		arbiters:          make(map[string]*satState),
		hostRoutes:        make(map[string]string),
		pushedHostOwners:  make(map[string]string),
		files:             files,
		// Without a lease store, the leader is known right away.
		canonicalSyncPending: initialActive && canonicalStore != nil && !canonicalEmptyAtStartup,
	}
	d.snapshot.Store(snap)
	d.activeAtomic.Store(initialActive)
	if initialActive {
		d.leaderEpoch.Store(1)
	}
	d.rebuildSatellitesLocked(compiled)

	if canonicalEmptyAtStartup && initialActive {
		seedCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if seedErr := d.seedCanonicalConfig(seedCtx); seedErr != nil {
			logger.Warn("failed to seed canonical config store on startup", "err", seedErr)
		}
		cancel()
	}

	return d, nil
}

// Run executes the initial dispatch and periodic heartbeat/failover loop.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()
	defer d.releaseLeaderLease(context.WithoutCancel(ctx))

	// Immediate reconcile so satellites get config quickly on startup.
	d.Reconcile(ctx)
	ticker := time.NewTicker(d.opts.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.Reconcile(ctx)
		}
	}
}

func (d *Daemon) loadDir(dir string) (*config.CompiledConfig, config.ValidationResult, error) {
	if d.loadDirFn != nil {
		return d.loadDirFn(dir)
	}
	return d.opts.load().directory(dir)
}

// Active reports whether this Arbiter is currently the active dispatcher.
func (d *Daemon) Active() bool {
	return d.activeAtomic.Load()
}

// LeaderEpoch returns the current monotonic leader fencing epoch of this Arbiter.
func (d *Daemon) LeaderEpoch() int64 {
	return d.leaderEpoch.Load()
}

// SchedulerEpoch returns the current monotonic scheduler generation epoch tracked by this Arbiter.
func (d *Daemon) SchedulerEpoch() int64 {
	return d.schedulerEpoch.Load()
}

func (d *Daemon) setActiveLocked(active bool) {
	d.active = active
	d.activeAtomic.Store(active)
	if !active {
		d.placement = hostPlacement{}
		d.peerCache = peerDirCache{hashComputations: d.peerCache.hashComputations}
		d.hostRoutes = make(map[string]string)
		d.pushedHostOwners = make(map[string]string)
	}
}

func (d *Daemon) clearPushedMarkersLocked() {
	for _, sat := range d.satellites {
		sat.clearPushed()
	}
}

func (d *Daemon) rebuildSatellitesLocked(compiled *config.CompiledConfig) {
	sats := optsOrConfigSatellites(d.opts.Satellites, compiled.Satellites)
	next := make(map[string]*satState, len(sats))
	nextArbs := make(map[string]*satState)
	for _, sc := range sats {
		if sc.Role == domain.RoleArbiter {
			if sc.Name == d.opts.Name {
				continue
			}
			if prev, ok := d.arbiters[sc.Name]; ok {
				prev.cfg = sc
				prev.info.Realm = sc.Realm
				prev.info.Address = sc.Address
				prev.info.Port = sc.Port
				prev.info.Spare = sc.Spare
				nextArbs[sc.Name] = prev
				continue
			}
			nextArbs[sc.Name] = &satState{
				cfg:     sc,
				active:  !sc.Spare,
				healthy: false,
				info: domain.DaemonInfo{
					Name:    sc.Name,
					Role:    sc.Role,
					Realm:   sc.Realm,
					Address: sc.Address,
					Port:    sc.Port,
					Spare:   sc.Spare,
					Active:  !sc.Spare,
					Version: d.opts.Version,
				},
			}
			continue
		}
		if prev, ok := d.satellites[sc.Name]; ok {
			if prev.cfg.Address != sc.Address || prev.cfg.Port != sc.Port || prev.cfg.Realm != sc.Realm || prev.cfg.Spare != sc.Spare || prev.cfg.Role != sc.Role {
				prev.clearPushed()
			}
			prev.cfg = sc
			prev.info.Realm = sc.Realm
			prev.info.Address = sc.Address
			prev.info.Port = sc.Port
			prev.info.Spare = sc.Spare
			next[sc.Name] = prev
			continue
		}
		next[sc.Name] = &satState{
			cfg:     sc,
			active:  !sc.Spare,
			healthy: false,
			info: domain.DaemonInfo{
				Name:    sc.Name,
				Role:    sc.Role,
				Realm:   sc.Realm,
				Address: sc.Address,
				Port:    sc.Port,
				Spare:   sc.Spare,
				Active:  !sc.Spare,
				Version: d.opts.Version,
			},
		}
	}
	d.satellites = next
	d.arbiters = nextArbs
	// Copy-on-write pruning so planPhase2Pushes can safely read a snapshotted
	// pushedHostOwners reference outside d.mu without cloning on steady-state ticks.
	needsPrune := false
	for _, owner := range d.pushedHostOwners {
		if _, ok := next[owner]; !ok {
			needsPrune = true
			break
		}
	}
	if needsPrune {
		pruned := make(map[string]string, len(d.pushedHostOwners))
		for host, owner := range d.pushedHostOwners {
			if _, ok := next[owner]; ok {
				pruned[host] = owner
			}
		}
		d.pushedHostOwners = pruned
	}
}

func optsOrConfigSatellites(override, fromCfg []domain.SatelliteConfig) []domain.SatelliteConfig {
	if len(override) > 0 {
		return override
	}
	return fromCfg
}

func computeEdges(compiled *config.CompiledConfig) []graph.Edge {
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID)
	for key, rule := range compiled.BusinessRules() {
		if rule.Rule != nil {
			bpDeps[key] = rule.Rule.Dependencies
		}
	}
	g := graph.New(slices.Collect(maps.Values(compiled.Hosts)), slices.Collect(maps.Values(compiled.Services)),
		compiled.HostDeps, compiled.ServiceDeps, bpDeps)
	return g.Edges()
}

// applyCompiledConfig builds the immutable pre-sorted snapshot outside d.mu.Lock()
// and atomically swaps live state so readers never stall during reload or promotion.
func (d *Daemon) applyCompiledConfig(compiled *config.CompiledConfig, val config.ValidationResult) rpc.ReloadResponse {
	now := d.clk.Now()
	snap := buildCompiledSnapshot(compiled, val, now)

	d.mu.Lock()
	d.cfg = compiled
	d.placement = hostPlacement{}
	d.peerCache = peerDirCache{hashComputations: d.peerCache.hashComputations}
	d.rebuildSatellitesLocked(compiled)
	d.clearPushedMarkersLocked()
	d.snapshot.Store(snap)
	d.mu.Unlock()

	return rpc.ReloadResponse{
		OK:         true,
		ConfigHash: compiled.Hash,
		Message:    fmt.Sprintf("reloaded %d hosts and %d services", len(compiled.Hosts), len(compiled.Services)),
	}
}

func (d *Daemon) reloadWithoutReconcile(ctx context.Context) (rpc.ReloadResponse, error) {
	d.mutateMu.Lock()
	defer d.mutateMu.Unlock()

	var (
		hasRenewer  bool
		renewCtx    = ctx
		renewCancel context.CancelFunc
		stopRenewer = func() {}
	)
	if d.leaseStore != nil && d.Active() {
		renewBase, cancelBase := d.detachReconcileContext(ctx)
		renewCancel = cancelBase
		renewCtx, stopRenewer = d.startLeaseRenewer(renewBase, d.leaderEpoch.Load())
		hasRenewer = true
		defer func() {
			stopRenewer()
			renewCancel()
		}()
	}

	d.fileMu.RLock()
	compiled, val, err := d.loadDir(d.opts.ConfigDir)
	needCanonicalSync := err == nil && !d.opts.ReadOnlyConfig && d.canonicalStore != nil && d.Active()
	var (
		entries []domain.ConfigFileEntry
		listErr error
	)
	if needCanonicalSync {
		entries, listErr = listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	}
	d.fileMu.RUnlock()

	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if listErr != nil {
		return rpc.ReloadResponse{OK: false, Message: listErr.Error()}, listErr
	}
	if hasRenewer && (renewCtx.Err() != nil || !d.Active()) {
		if !d.Active() {
			return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
		}
		return rpc.ReloadResponse{OK: false, Message: renewCtx.Err().Error()}, renewCtx.Err()
	}

	// Sync on-disk edits to canonical storage BEFORE swapping live d.cfg/snapshot so
	// Arbiter in-memory state never diverges from the canonical DB or Schedulers on error.
	if needCanonicalSync {
		syncCtx := renewCtx
		var syncCancel context.CancelFunc
		if !hasRenewer {
			syncCtx, syncCancel = d.detachReconcileContext(ctx)
			defer syncCancel()
		}
		syncErr := d.syncEntriesToCanonical(syncCtx, entries)
		if syncErr != nil {
			d.logger.Warn("failed to sync on-disk config edits to canonical store on reload; preserving live config", "err", syncErr)
			return rpc.ReloadResponse{
				OK:      false,
				Message: fmt.Sprintf("failed to sync canonical config before reload: %v", syncErr),
			}, syncErr
		}
	}
	if hasRenewer && (renewCtx.Err() != nil || !d.Active()) {
		if !d.Active() {
			return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
		}
		return rpc.ReloadResponse{OK: false, Message: renewCtx.Err().Error()}, renewCtx.Err()
	}

	return d.applyCompiledConfig(compiled, val), nil
}

// Reload validates and atomically swaps the live configuration. Invalid configs are
// rejected without disrupting the currently running cluster. When writable canonical
// storage is attached on the active leader, external on-disk .cfg edits are synced
// into the canonical store BEFORE swapping live state so memory never diverges from DB.
func (d *Daemon) Reload(ctx context.Context) (rpc.ReloadResponse, error) {
	resp, err := d.reloadWithoutReconcile(ctx)
	if err != nil {
		return resp, err
	}

	recCtx, cancel := d.detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return resp, nil
}

// Info describes this Arbiter. It takes no lock, so that it always answers.
func (d *Daemon) Info() domain.DaemonInfo {
	snap := d.snapshot.Load()
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleArbiter,
		Realm:         "All",
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Spare:         d.opts.Spare,
		Active:        d.activeAtomic.Load(),
		Healthy:       true,
		ConfigHash:    snap.cfg.Hash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			HostCount:    len(snap.cfg.Hosts),
			ServiceCount: len(snap.cfg.Services),
		},
	}
}

// Topology returns the full live cluster snapshot including the Arbiter itself
// and any configured peer Arbiters.
func (d *Daemon) Topology() rpc.TopologySnapshot {
	snap := d.snapshot.Load()
	leaderEpoch := d.leaderEpoch.Load()

	d.mu.RLock()
	daemons := make([]domain.DaemonInfo, 0, len(d.satellites)+len(d.arbiters)+1)
	daemons = append(daemons, d.Info())
	for _, arb := range d.arbiters {
		daemons = append(daemons, arb.info)
	}
	for _, sat := range d.satellites {
		daemons = append(daemons, sat.info)
	}
	d.mu.RUnlock()

	sort.Slice(daemons, func(i, j int) bool {
		if daemons[i].Role != daemons[j].Role {
			return daemons[i].Role < daemons[j].Role
		}
		return daemons[i].Name < daemons[j].Name
	})

	realms := make([]domain.Realm, len(snap.realms))
	copy(realms, snap.realms)

	counts := make(map[string]int, len(snap.counts))
	maps.Copy(counts, snap.counts)

	return rpc.TopologySnapshot{
		ConfigHash:  snap.cfg.Hash,
		Source:      snap.cfg.Source,
		Realms:      realms,
		Daemons:     daemons,
		Counts:      counts,
		LeaderEpoch: leaderEpoch,
	}
}

// ConfigSnapshot returns the latest metadata snapshot for persistence (lock-free).
func (d *Daemon) ConfigSnapshot() domain.ConfigSnapshot {
	snap := d.snapshot.Load()
	cp := snap.configSnap
	if len(cp.RawSummary) > 0 {
		cp.RawSummary = append([]byte(nil), cp.RawSummary...)
	}
	return cp
}

// Edges returns a copy of all compiled causal dependency edges (lock-free).
func (d *Daemon) Edges() []graph.Edge {
	snap := d.snapshot.Load()
	out := make([]graph.Edge, len(snap.edges))
	copy(out, snap.edges)
	return out
}

// ConfigObjects returns a structured JSON-friendly view of the compiled objects (lock-free).
func (d *Daemon) ConfigObjects() map[string]any {
	snap := d.snapshot.Load()
	counts := make(map[string]int, len(snap.counts))
	maps.Copy(counts, snap.counts)
	return map[string]any{
		"hash":                        snap.cfg.Hash,
		"source":                      snap.cfg.Source,
		"loaded_at":                   snap.loadedAt,
		"settings":                    snap.cfg.GlobalSettings,
		"interval_length":             snap.cfg.IntervalLength,
		"counts":                      counts,
		"hosts":                       snap.hosts,
		"services":                    snap.services,
		"commands":                    snap.commands,
		"contacts":                    snap.contacts,
		"contact_groups":              snap.contactGroups,
		"host_groups":                 snap.hostGroups,
		"service_groups":              snap.serviceGroups,
		"time_periods":                snap.periods,
		"realms":                      snap.realms,
		"host_dependencies":           snap.hostDeps,
		"service_dependencies":        snap.serviceDeps,
		"host_escalations":            snap.hostEscs,
		"service_escalations":         snap.serviceEscs,
		"check_modulations":           snap.checkMods,
		"result_modulations":          snap.resultMods,
		"business_impact_modulations": snap.biMods,
		"macro_modulations":           snap.macroMods,
		"discovery_rules":             snap.discoveryRules,
		"collector_sources":           snap.collectorSources,
		"notification_ways":           snap.notificationWays,
		"triggers":                    snap.triggers,
	}
}

// DiscoveryRules returns a sorted copy of compiled network discovery rules (lock-free).
func (d *Daemon) DiscoveryRules() []domain.DiscoveryRule {
	snap := d.snapshot.Load()
	rules := make([]domain.DiscoveryRule, len(snap.discoveryRules))
	copy(rules, snap.discoveryRules)
	return rules
}
