// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// Options configures an Arbiter daemon.
type Options struct {
	Name              string
	ConfigDir         string
	Address           string
	Port              int
	Token             string
	TLS               rpc.TLSConfig
	Version           string
	HeartbeatInterval time.Duration
	MaxMissed         int
	Satellites        []domain.SatelliteConfig // optional override (e.g. all-in-one ephemeral ports)
	Clock             clock.Clock
	Logger            *slog.Logger
}

type satState struct {
	cfg        domain.SatelliteConfig
	info       domain.DaemonInfo
	active     bool
	healthy    bool
	missed     int
	configHash string
	pushed     bool
}

// Daemon implements the Shinken Arbiter role: compiles and validates config,
// monitors satellite heartbeats, performs automatic spare failover, dispatches
// per-realm slices, and supports atomic hot reload.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	client    *rpc.Client
	startedAt time.Time

	mu          sync.RWMutex
	cfg         *config.CompiledConfig
	lastVal     config.ValidationResult
	loadedAt    time.Time
	satellites  map[string]*satState
	hostRoutes  map[string]string
	lastDisHash string
	edges       []graph.Edge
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
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = 3 * time.Second
	}
	if opts.MaxMissed <= 0 {
		opts.MaxMissed = 3
	}

	compiled, val, err := config.LoadDirectory(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", opts.ConfigDir, err)
	}

	var client *rpc.Client
	if opts.TLS.Enabled() {
		client, err = rpc.NewClientWithTLS(opts.Token, 5*time.Second, opts.TLS)
		if err != nil {
			return nil, fmt.Errorf("init rpc tls client: %w", err)
		}
	} else {
		client = rpc.NewClient(opts.Token, 5*time.Second)
	}

	d := &Daemon{
		opts:       opts,
		clk:        opts.Clock,
		logger:     opts.Logger.With("daemon", opts.Name, "role", "arbiter"),
		client:     client,
		startedAt:  opts.Clock.Now(),
		cfg:        compiled,
		lastVal:    val,
		loadedAt:   opts.Clock.Now(),
		satellites: make(map[string]*satState),
		hostRoutes: make(map[string]string),
	}
	d.rebuildSatellitesLocked(compiled)
	d.rebuildEdgesLocked(compiled)
	return d, nil
}

func (d *Daemon) rebuildSatellitesLocked(compiled *config.CompiledConfig) {
	sats := optsOrConfigSatellites(d.opts.Satellites, compiled.Satellites)
	next := make(map[string]*satState, len(sats))
	for _, sc := range sats {
		if sc.Role == domain.RoleArbiter {
			continue
		}
		if prev, ok := d.satellites[sc.Name]; ok {
			prev.cfg = sc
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
}

func optsOrConfigSatellites(override, fromCfg []domain.SatelliteConfig) []domain.SatelliteConfig {
	if len(override) > 0 {
		return override
	}
	return fromCfg
}

func (d *Daemon) rebuildEdgesLocked(compiled *config.CompiledConfig) {
	hosts := make([]domain.Host, 0, len(compiled.Hosts))
	for _, h := range compiled.Hosts {
		hosts = append(hosts, h)
	}
	svcs := make([]domain.Service, 0, len(compiled.Services))
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID)
	staticLookup := staticBPLookup{cfg: compiled}
	for k, s := range compiled.Services {
		svcs = append(svcs, s)
		if s.BPRule != "" {
			if ast, err := bprule.Parse(s.BPRule); err == nil {
				bpDeps[k] = bprule.ExtractDependencies(ast, staticLookup)
			}
		}
	}
	g := graph.New(hosts, svcs, compiled.HostDeps, compiled.ServiceDeps, bpDeps)
	d.edges = g.Edges()
}

type staticBPLookup struct{ cfg *config.CompiledConfig }

func (l staticBPLookup) Hosts() []string {
	out := make([]string, 0, len(l.cfg.Hosts))
	for h := range l.cfg.Hosts {
		out = append(out, h)
	}
	return out
}
func (l staticBPLookup) Services(host string) []string {
	var out []string
	for k := range l.cfg.Services {
		if k.HostName == host {
			out = append(out, k.Description)
		}
	}
	return out
}
func (l staticBPLookup) HostState(string) (domain.HostState, bool) { return domain.HostPending, true }
func (l staticBPLookup) ServiceState(string, string) (domain.ServiceState, bool) {
	return domain.ServicePending, true
}

func (d *Daemon) scheme() string {
	if d.opts.TLS.Enabled() {
		return "https"
	}
	return "http"
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("GET /rpc/topology", d.handleTopology)
	mux.HandleFunc("POST /rpc/reload", d.handleReload)
	mux.HandleFunc("GET /rpc/impact-graph", d.handleImpactGraph)
	mux.HandleFunc("GET /rpc/config-objects", d.handleConfigObjects)
	mux.HandleFunc("GET /rpc/discovery-rules", d.handleDiscoveryRules)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

// Run executes the initial dispatch and periodic heartbeat/failover loop.
func (d *Daemon) Run(ctx context.Context) error {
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

// Reconcile pings every configured satellite, applies spare failover on failures,
// and pushes config slices/peer directories whenever anything changed.
func (d *Daemon) Reconcile(ctx context.Context) {
	d.mu.RLock()
	list := make([]*satState, 0, len(d.satellites))
	for _, s := range d.satellites {
		list = append(list, s)
	}
	d.mu.RUnlock()

	type pingOutcome struct {
		name string
		resp rpc.PingResponse
		err  error
	}
	scheme := d.scheme()
	outcomes := make([]pingOutcome, len(list))
	g, gCtx := errgroup.WithContext(ctx)
	for i, sat := range list {
		i, sat := i, sat
		g.Go(func() error {
			url := rpc.FormatBaseURLWithScheme(scheme, sat.cfg.Address, sat.cfg.Port)
			resp, err := d.client.Ping(gCtx, url)
			outcomes[i] = pingOutcome{name: sat.cfg.Name, resp: resp, err: err}
			return nil
		})
	}
	_ = g.Wait()

	d.mu.Lock()
	failoverChanged := false
	now := d.clk.Now()
	for _, oc := range outcomes {
		sat, ok := d.satellites[oc.name]
		if !ok {
			continue
		}
		if oc.err != nil {
			sat.missed++
			if sat.missed >= d.opts.MaxMissed {
				if sat.healthy {
					d.logger.Warn("satellite unreachable", "satellite", sat.cfg.Name, "role", sat.cfg.Role, "missed", sat.missed)
				}
				sat.healthy = false
				sat.info.Healthy = false
				sat.info.Stats.MissedHeartbeats = sat.missed
				if sat.active && sat.cfg.Role == domain.RoleScheduler {
					failoverChanged = true
				}
			}
			continue
		}
		wasUnhealthy := !sat.healthy
		sat.missed = 0
		sat.healthy = true
		sat.configHash = oc.resp.ConfigHash
		info := oc.resp.Info
		info.Name = sat.cfg.Name
		info.Role = sat.cfg.Role
		info.Realm = sat.cfg.Realm
		info.Address = sat.cfg.Address
		info.Port = sat.cfg.Port
		info.Spare = sat.cfg.Spare
		info.Healthy = true
		info.LastHeartbeat = now
		info.Stats = oc.resp.Stats
		info.Stats.MissedHeartbeats = 0
		sat.info = info
		if wasUnhealthy {
			sat.pushed = false
		}
	}

	if d.applyFailoverLocked() || failoverChanged {
		d.lastDisHash = ""
	}

	cfg := d.cfg
	needPush := d.lastDisHash != cfg.Hash
	if !needPush {
		for _, sat := range d.satellites {
			if sat.healthy && (!sat.pushed || (sat.configHash != cfg.Hash)) {
				needPush = true
				break
			}
		}
	}

	var pushes []struct {
		name string
		url  string
		req  rpc.PushConfigRequest
	}
	if needPush {
		activeScheds := d.activeSatellitesByRoleLocked(domain.RoleScheduler)
		plan := cfg.BuildDispatchPlan(activeScheds)
		hostRoutes := make(map[string]string, len(cfg.Hosts))
		schedURLs := make(map[string]string, len(activeScheds))
		for _, sc := range activeScheds {
			schedURLs[sc.Name] = rpc.FormatBaseURLWithScheme(scheme, sc.Address, sc.Port)
		}
		for owner, slice := range plan {
			u := schedURLs[owner]
			for _, h := range slice.Hosts {
				hostRoutes[h.Name] = u
			}
		}
		d.hostRoutes = hostRoutes
		peers := d.buildPeerDirectoryLocked(hostRoutes)

		for _, sat := range d.satellites {
			if !sat.healthy {
				continue
			}
			req := rpc.PushConfigRequest{
				ConfigHash: cfg.Hash,
				Active:     sat.active,
				Peers:      peers,
			}
			if sat.cfg.Role == domain.RoleScheduler && sat.active {
				if slice, ok := plan[sat.cfg.Name]; ok {
					sl := slice
					req.Slice = &sl
				}
			}
			pushes = append(pushes, struct {
				name string
				url  string
				req  rpc.PushConfigRequest
			}{name: sat.cfg.Name, url: rpc.FormatBaseURLWithScheme(scheme, sat.cfg.Address, sat.cfg.Port), req: req})
		}
	}
	d.mu.Unlock()

	if len(pushes) == 0 {
		return
	}
	allOK := true
	for _, p := range pushes {
		if err := d.client.PushConfig(ctx, p.url, p.req); err != nil {
			allOK = false
			d.logger.Warn("push config failed", "satellite", p.name, "url", p.url, "err", err)
			continue
		}
		d.mu.Lock()
		if sat, ok := d.satellites[p.name]; ok {
			sat.pushed = true
			sat.configHash = p.req.ConfigHash
			sat.info.Active = p.req.Active
			sat.info.ConfigHash = p.req.ConfigHash
		}
		d.mu.Unlock()
	}
	if allOK {
		d.mu.Lock()
		d.lastDisHash = cfg.Hash
		d.mu.Unlock()
	}
}

// applyFailoverLocked promotes healthy spare satellites when primary instances of
// the same (role, realm) are unhealthy, and restores primaries when healthy.
func (d *Daemon) applyFailoverLocked() bool {
	changed := false
	type groupKey struct {
		role  domain.DaemonRole
		realm string
	}
	groups := make(map[groupKey][]*satState)
	for _, sat := range d.satellites {
		k := groupKey{role: sat.cfg.Role, realm: sat.cfg.Realm}
		groups[k] = append(groups[k], sat)
	}
	for _, members := range groups {
		sort.Slice(members, func(i, j int) bool { return members[i].cfg.Name < members[j].cfg.Name })
		hasHealthyPrimary := false
		for _, m := range members {
			if !m.cfg.Spare && m.healthy {
				hasHealthyPrimary = true
				break
			}
		}
		for _, m := range members {
			wantActive := !m.cfg.Spare && m.healthy
			if m.cfg.Spare && !hasHealthyPrimary && m.healthy {
				wantActive = true
				hasHealthyPrimary = true // promote one spare per realm
			}
			if m.active != wantActive {
				d.logger.Info("satellite role state changed", "satellite", m.cfg.Name, "role", m.cfg.Role, "realm", m.cfg.Realm, "spare", m.cfg.Spare, "active", wantActive)
				m.active = wantActive
				m.info.Active = wantActive
				m.pushed = false
				changed = true
			}
		}
	}
	return changed
}

func (d *Daemon) activeSatellitesByRoleLocked(role domain.DaemonRole) []domain.SatelliteConfig {
	var out []domain.SatelliteConfig
	for _, sat := range d.satellites {
		if sat.cfg.Role == role && sat.active && sat.healthy {
			out = append(out, sat.cfg)
		}
	}
	// Fallback on initial boot before first failed ping so config dispatch still knows primaries.
	if len(out) == 0 {
		for _, sat := range d.satellites {
			if sat.cfg.Role == role && !sat.cfg.Spare {
				out = append(out, sat.cfg)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (d *Daemon) buildPeerDirectoryLocked(hostRoutes map[string]string) rpc.PeerDirectory {
	scheme := d.scheme()
	peerScheme := ""
	if d.opts.TLS.Enabled() {
		peerScheme = "https"
	}
	dir := rpc.PeerDirectory{
		ArbiterURL: rpc.FormatBaseURLWithScheme(scheme, d.opts.Address, d.opts.Port),
		HostRoutes: hostRoutes,
	}
	var activeBrokers []*satState
	for _, sat := range d.satellites {
		ep := rpc.PeerEndpoint{
			Name:    sat.cfg.Name,
			Role:    sat.cfg.Role,
			Realm:   sat.cfg.Realm,
			Address: sat.cfg.Address,
			Port:    sat.cfg.Port,
			Scheme:  peerScheme,
			Spare:   sat.cfg.Spare,
			Active:  sat.active && sat.healthy,
		}
		switch sat.cfg.Role {
		case domain.RoleScheduler:
			dir.Schedulers = append(dir.Schedulers, ep)
		case domain.RolePoller:
			dir.Pollers = append(dir.Pollers, ep)
		case domain.RoleReactionner:
			dir.Reactionners = append(dir.Reactionners, ep)
		case domain.RoleBroker:
			dir.Brokers = append(dir.Brokers, ep)
			if sat.active && sat.healthy {
				activeBrokers = append(activeBrokers, sat)
			}
		case domain.RoleReceiver:
			dir.Receivers = append(dir.Receivers, ep)
		}
	}
	if len(activeBrokers) > 0 {
		sort.Slice(activeBrokers, func(i, j int) bool { return activeBrokers[i].cfg.Name < activeBrokers[j].cfg.Name })
		dir.BrokerURL = rpc.FormatBaseURLWithScheme(scheme, activeBrokers[0].cfg.Address, activeBrokers[0].cfg.Port)
	}
	return dir
}

// Reload validates and atomically swaps the live configuration. Invalid configs are
// rejected without disrupting the currently running cluster.
func (d *Daemon) Reload(ctx context.Context) (rpc.ReloadResponse, error) {
	compiled, val, err := config.LoadDirectory(d.opts.ConfigDir)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	d.mu.Lock()
	d.cfg = compiled
	d.lastVal = val
	d.loadedAt = d.clk.Now()
	d.lastDisHash = ""
	d.rebuildSatellitesLocked(compiled)
	d.rebuildEdgesLocked(compiled)
	for _, sat := range d.satellites {
		sat.pushed = false
	}
	d.mu.Unlock()

	d.Reconcile(ctx)
	return rpc.ReloadResponse{
		OK:         true,
		ConfigHash: compiled.Hash,
		Message:    fmt.Sprintf("reloaded %d hosts and %d services", len(compiled.Hosts), len(compiled.Services)),
	}, nil
}

// Topology returns the full live cluster snapshot including the Arbiter itself.
func (d *Daemon) Topology() rpc.TopologySnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	daemons := make([]domain.DaemonInfo, 0, len(d.satellites)+1)
	daemons = append(daemons, domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleArbiter,
		Realm:         "All",
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        true,
		Healthy:       true,
		ConfigHash:    d.cfg.Hash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			HostCount:    len(d.cfg.Hosts),
			ServiceCount: len(d.cfg.Services),
		},
	})
	for _, sat := range d.satellites {
		daemons = append(daemons, sat.info)
	}
	sort.Slice(daemons, func(i, j int) bool {
		if daemons[i].Role != daemons[j].Role {
			return daemons[i].Role < daemons[j].Role
		}
		return daemons[i].Name < daemons[j].Name
	})

	realms := make([]domain.Realm, 0, len(d.cfg.Realms))
	for _, r := range d.cfg.Realms {
		realms = append(realms, r)
	}
	sort.Slice(realms, func(i, j int) bool { return realms[i].Name < realms[j].Name })

	return rpc.TopologySnapshot{
		ConfigHash: d.cfg.Hash,
		Source:     d.cfg.Source,
		Realms:     realms,
		Daemons:    daemons,
		Counts:     d.cfg.Counts(),
	}
}

// ConfigSnapshot returns the latest metadata snapshot for persistence.
func (d *Daemon) ConfigSnapshot() domain.ConfigSnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	raw, _ := json.Marshal(d.cfg.Counts())
	return domain.ConfigSnapshot{
		Hash:         d.cfg.Hash,
		Source:       d.cfg.Source,
		LoadedAt:     d.loadedAt,
		HostCount:    len(d.cfg.Hosts),
		ServiceCount: len(d.cfg.Services),
		CommandCount: len(d.cfg.Commands),
		ContactCount: len(d.cfg.Contacts),
		RealmCount:   len(d.cfg.Realms),
		RawSummary:   raw,
	}
}

// Edges returns a copy of all compiled causal dependency edges.
func (d *Daemon) Edges() []graph.Edge {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]graph.Edge, len(d.edges))
	copy(out, d.edges)
	return out
}

// ConfigObjects returns a structured JSON-friendly view of the compiled objects.
func (d *Daemon) ConfigObjects() map[string]any {
	d.mu.RLock()
	defer d.mu.RUnlock()
	hosts := make([]domain.Host, 0, len(d.cfg.Hosts))
	for _, h := range d.cfg.Hosts {
		hosts = append(hosts, h)
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })

	services := make([]domain.Service, 0, len(d.cfg.Services))
	for _, s := range d.cfg.Services {
		services = append(services, s)
	}
	sort.Slice(services, func(i, j int) bool { return services[i].Key().Key() < services[j].Key().Key() })

	commands := make([]domain.Command, 0, len(d.cfg.Commands))
	for _, c := range d.cfg.Commands {
		commands = append(commands, c)
	}
	sort.Slice(commands, func(i, j int) bool { return commands[i].Name < commands[j].Name })

	contacts := make([]domain.Contact, 0, len(d.cfg.Contacts))
	for _, c := range d.cfg.Contacts {
		contacts = append(contacts, c)
	}
	sort.Slice(contacts, func(i, j int) bool { return contacts[i].Name < contacts[j].Name })

	periods := make([]domain.TimePeriod, 0, len(d.cfg.TimePeriod))
	for _, p := range d.cfg.TimePeriod {
		periods = append(periods, p)
	}
	sort.Slice(periods, func(i, j int) bool { return periods[i].Name < periods[j].Name })

	realms := make([]domain.Realm, 0, len(d.cfg.Realms))
	for _, r := range d.cfg.Realms {
		realms = append(realms, r)
	}
	sort.Slice(realms, func(i, j int) bool { return realms[i].Name < realms[j].Name })

	checkMods := make([]domain.CheckModulation, 0, len(d.cfg.CheckMods))
	for _, m := range d.cfg.CheckMods {
		checkMods = append(checkMods, m)
	}
	sort.Slice(checkMods, func(i, j int) bool { return checkMods[i].Name < checkMods[j].Name })

	resultMods := make([]domain.ResultModulation, 0, len(d.cfg.ResultMods))
	for _, m := range d.cfg.ResultMods {
		resultMods = append(resultMods, m)
	}
	sort.Slice(resultMods, func(i, j int) bool { return resultMods[i].Name < resultMods[j].Name })

	biMods := make([]domain.BusinessImpactModulation, 0, len(d.cfg.BIMods))
	for _, m := range d.cfg.BIMods {
		biMods = append(biMods, m)
	}
	sort.Slice(biMods, func(i, j int) bool { return biMods[i].Name < biMods[j].Name })

	macroMods := make([]domain.MacroModulation, 0, len(d.cfg.MacroMods))
	for _, m := range d.cfg.MacroMods {
		macroMods = append(macroMods, m)
	}
	sort.Slice(macroMods, func(i, j int) bool { return macroMods[i].Name < macroMods[j].Name })

	discoveryRules := make([]domain.DiscoveryRule, len(d.cfg.DiscoveryRules))
	copy(discoveryRules, d.cfg.DiscoveryRules)
	sort.Slice(discoveryRules, func(i, j int) bool { return discoveryRules[i].Name < discoveryRules[j].Name })

	return map[string]any{
		"hash":                        d.cfg.Hash,
		"source":                      d.cfg.Source,
		"loaded_at":                   d.loadedAt,
		"counts":                      d.cfg.Counts(),
		"hosts":                       hosts,
		"services":                    services,
		"commands":                    commands,
		"contacts":                    contacts,
		"time_periods":                periods,
		"realms":                      realms,
		"host_dependencies":           d.cfg.HostDeps,
		"service_dependencies":        d.cfg.ServiceDeps,
		"service_escalations":         d.cfg.ServiceEscs,
		"check_modulations":           checkMods,
		"result_modulations":          resultMods,
		"business_impact_modulations": biMods,
		"macro_modulations":           macroMods,
		"discovery_rules":             discoveryRules,
	}
}

// DiscoveryRules returns a sorted copy of compiled network discovery rules.
func (d *Daemon) DiscoveryRules() []domain.DiscoveryRule {
	d.mu.RLock()
	defer d.mu.RUnlock()
	rules := make([]domain.DiscoveryRule, len(d.cfg.DiscoveryRules))
	copy(rules, d.cfg.DiscoveryRules)
	sort.Slice(rules, func(i, j int) bool { return rules[i].Name < rules[j].Name })
	return rules
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	topo := d.Topology()
	info := topo.Daemons[0]
	for _, dm := range topo.Daemons {
		if dm.Role == domain.RoleArbiter {
			info = dm
			break
		}
	}
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: info, ConfigHash: topo.ConfigHash, Stats: info.Stats})
}

func (d *Daemon) handleTopology(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, d.Topology())
}

func (d *Daemon) handleReload(w http.ResponseWriter, r *http.Request) {
	resp, err := d.Reload(r.Context())
	if err != nil {
		rpc.WriteJSON(w, http.StatusUnprocessableEntity, resp)
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleImpactGraph(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"edges": d.Edges()})
}

func (d *Daemon) handleConfigObjects(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, d.ConfigObjects())
}

func (d *Daemon) handleDiscoveryRules(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"rules": d.DiscoveryRules()})
}
