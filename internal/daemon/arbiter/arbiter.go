// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/textenc"
)

var (
	errInvalidConfigPath  = errors.New("invalid config file path")
	errConfigFileNotFound = errors.New("config file not found")
	errConfigValidation   = errors.New("config validation failed")
)

// Options configures an Arbiter daemon.
type Options struct {
	Name              string
	ConfigDir         string
	Address           string
	Port              int
	Spare             bool
	PeerArbiterURL    string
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

	fileMu      sync.Mutex
	mu          sync.RWMutex
	active      bool
	peerMissed  int
	peerHealthy bool
	peerInfo    *domain.DaemonInfo
	cfg         *config.CompiledConfig
	lastVal     config.ValidationResult
	loadedAt    time.Time
	satellites  map[string]*satState
	arbiters    map[string]*satState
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
	opts.PeerArbiterURL = strings.TrimRight(strings.TrimSpace(opts.PeerArbiterURL), "/")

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
		active:     !opts.Spare || opts.PeerArbiterURL == "",
		cfg:        compiled,
		lastVal:    val,
		loadedAt:   opts.Clock.Now(),
		satellites: make(map[string]*satState),
		arbiters:   make(map[string]*satState),
		hostRoutes: make(map[string]string),
	}
	d.rebuildSatellitesLocked(compiled)
	d.rebuildEdgesLocked(compiled)
	return d, nil
}

// Active reports whether this Arbiter is currently the active dispatcher.
func (d *Daemon) Active() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.active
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
	d.arbiters = nextArbs
}

func optsOrConfigSatellites(override, fromCfg []domain.SatelliteConfig) []domain.SatelliteConfig {
	if len(override) > 0 {
		return override
	}
	return fromCfg
}

func computeEdges(compiled *config.CompiledConfig) []graph.Edge {
	hosts := make([]domain.Host, 0, len(compiled.Hosts))
	hostNames := make([]string, 0, len(compiled.Hosts))
	for name, h := range compiled.Hosts {
		hosts = append(hosts, h)
		hostNames = append(hostNames, name)
	}
	svcs := make([]domain.Service, 0, len(compiled.Services))
	servicesByHost := make(map[string][]string, len(compiled.Hosts))
	for _, s := range compiled.Services {
		svcs = append(svcs, s)
		servicesByHost[s.HostName] = append(servicesByHost[s.HostName], s.Description)
	}
	staticLookup := staticBPLookup{
		hosts:          hostNames,
		servicesByHost: servicesByHost,
	}
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID)
	for k, s := range compiled.Services {
		if s.BPRule != "" {
			if ast, err := bprule.Parse(s.BPRule); err == nil {
				bpDeps[k] = bprule.ExtractDependencies(ast, staticLookup)
			}
		}
	}
	g := graph.New(hosts, svcs, compiled.HostDeps, compiled.ServiceDeps, bpDeps)
	return g.Edges()
}

func (d *Daemon) rebuildEdgesLocked(compiled *config.CompiledConfig) {
	d.edges = computeEdges(compiled)
}

type staticBPLookup struct {
	hosts          []string
	servicesByHost map[string][]string
}

func (l staticBPLookup) Hosts() []string               { return l.hosts }
func (l staticBPLookup) Services(host string) []string { return l.servicesByHost[host] }
func (l staticBPLookup) HostState(string) (domain.HostState, bool) {
	return domain.HostPending, true
}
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
	mux.HandleFunc("GET /rpc/files", d.handleGetFiles)
	mux.HandleFunc("PUT /rpc/files", d.handlePutFile)
	mux.HandleFunc("DELETE /rpc/files", d.handleDeleteFile)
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
	scheme := d.scheme()

	// Arbiter HA: spare Arbiter monitors primary via PeerArbiterURL and stays standby
	// while primary responds healthy, promoting after MaxMissed failed pings and
	// standing down cleanly once primary recovers.
	if d.opts.Spare && d.opts.PeerArbiterURL != "" {
		peerResp, peerErr := d.client.Ping(ctx, d.opts.PeerArbiterURL)
		d.mu.Lock()
		now := d.clk.Now()
		if peerErr == nil {
			d.peerMissed = 0
			d.peerHealthy = true
			info := peerResp.Info
			info.Healthy = true
			info.LastHeartbeat = now
			info.Stats = peerResp.Stats
			info.Stats.MissedHeartbeats = 0
			d.peerInfo = &info
			d.updatePeerArbiterStateLocked(scheme, d.opts.PeerArbiterURL, &peerResp, true, now)
			if d.active {
				d.logger.Info("primary arbiter recovered; standing down spare arbiter", "peer", d.opts.PeerArbiterURL)
				d.active = false
				d.lastDisHash = ""
				for _, sat := range d.satellites {
					sat.pushed = false
				}
			}
			d.mu.Unlock()
			return
		}
		d.peerMissed++
		if d.peerMissed >= d.opts.MaxMissed {
			d.peerHealthy = false
			d.updatePeerArbiterStateLocked(scheme, d.opts.PeerArbiterURL, nil, false, now)
			if !d.active {
				d.logger.Warn("primary arbiter unreachable; promoting spare arbiter to active", "peer", d.opts.PeerArbiterURL, "missed", d.peerMissed)
				d.active = true
				d.lastDisHash = ""
				for _, sat := range d.satellites {
					sat.pushed = false
				}
			}
		}
		isActive := d.active
		d.mu.Unlock()
		if !isActive {
			return
		}
	}

	// Snapshot immutable ping targets under RLock to prevent data races with concurrent Reload.
	type pingTarget struct {
		name      string
		url       string
		isArbiter bool
	}
	d.mu.RLock()
	targets := make([]pingTarget, 0, len(d.satellites)+len(d.arbiters))
	for _, s := range d.satellites {
		targets = append(targets, pingTarget{
			name: s.cfg.Name,
			url:  rpc.FormatBaseURLWithScheme(scheme, s.cfg.Address, s.cfg.Port),
		})
	}
	for _, a := range d.arbiters {
		url := rpc.FormatBaseURLWithScheme(scheme, a.cfg.Address, a.cfg.Port)
		if d.opts.Spare && d.opts.PeerArbiterURL != "" && url == d.opts.PeerArbiterURL {
			continue
		}
		targets = append(targets, pingTarget{
			name:      a.cfg.Name,
			url:       url,
			isArbiter: true,
		})
	}
	d.mu.RUnlock()

	type pingOutcome struct {
		name      string
		isArbiter bool
		resp      rpc.PingResponse
		err       error
	}
	outcomes := make([]pingOutcome, len(targets))
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(32)
	for i, tgt := range targets {
		idx, t := i, tgt
		g.Go(func() error {
			resp, err := d.client.Ping(gCtx, t.url)
			outcomes[idx] = pingOutcome{name: t.name, isArbiter: t.isArbiter, resp: resp, err: err}
			return nil
		})
	}
	_ = g.Wait()

	d.mu.Lock()
	failoverChanged := false
	now := d.clk.Now()
	for _, oc := range outcomes {
		if oc.isArbiter {
			arb, ok := d.arbiters[oc.name]
			if !ok {
				continue
			}
			if oc.err != nil {
				arb.missed++
				if arb.missed >= d.opts.MaxMissed {
					arb.healthy = false
					arb.active = false
					arb.info.Healthy = false
					arb.info.Active = false
					arb.info.Stats.MissedHeartbeats = arb.missed
				}
				continue
			}
			arb.missed = 0
			arb.healthy = true
			arb.active = oc.resp.Info.Active
			arb.configHash = oc.resp.ConfigHash
			info := oc.resp.Info
			info.Name = arb.cfg.Name
			info.Role = domain.RoleArbiter
			info.Realm = arb.cfg.Realm
			info.Address = arb.cfg.Address
			info.Port = arb.cfg.Port
			info.Spare = arb.cfg.Spare
			info.Healthy = true
			info.LastHeartbeat = now
			info.Stats = oc.resp.Stats
			info.Stats.MissedHeartbeats = 0
			arb.info = info
			continue
		}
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
	fullDispatch := d.lastDisHash != cfg.Hash
	needPush := fullDispatch
	if !needPush {
		for _, sat := range d.satellites {
			if sat.healthy && (!sat.pushed || (sat.configHash != cfg.Hash)) {
				needPush = true
				break
			}
		}
	}

	type pushJob struct {
		name string
		url  string
		req  rpc.PushConfigRequest
	}
	var pushes []pushJob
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
			// When cluster config hash and failover state are unchanged, push ONLY to dirty/restarted satellites.
			if !fullDispatch && sat.pushed && sat.configHash == cfg.Hash {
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
			pushes = append(pushes, pushJob{
				name: sat.cfg.Name,
				url:  rpc.FormatBaseURLWithScheme(scheme, sat.cfg.Address, sat.cfg.Port),
				req:  req,
			})
		}
	}
	d.mu.Unlock()

	if len(pushes) == 0 {
		return
	}

	// Push configuration concurrently across satellites (bounded errgroup) with single lock update.
	var anyFailed atomic.Bool
	succeeded := make([]bool, len(pushes))
	var pg errgroup.Group
	pg.SetLimit(16)
	for i, p := range pushes {
		idx, job := i, p
		pg.Go(func() error {
			if err := d.client.PushConfig(ctx, job.url, job.req); err != nil {
				anyFailed.Store(true)
				d.logger.Warn("push config failed", "satellite", job.name, "url", job.url, "err", err)
				return nil
			}
			succeeded[idx] = true
			return nil
		})
	}
	_ = pg.Wait()

	d.mu.Lock()
	for i, p := range pushes {
		if !succeeded[i] {
			continue
		}
		if sat, ok := d.satellites[p.name]; ok {
			sat.pushed = true
			sat.configHash = p.req.ConfigHash
			sat.info.Active = p.req.Active
			sat.info.ConfigHash = p.req.ConfigHash
		}
	}
	if !anyFailed.Load() {
		d.lastDisHash = cfg.Hash
	}
	d.mu.Unlock()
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

func (d *Daemon) updatePeerArbiterStateLocked(scheme, peerURL string, resp *rpc.PingResponse, healthy bool, now time.Time) {
	for _, arb := range d.arbiters {
		u := rpc.FormatBaseURLWithScheme(scheme, arb.cfg.Address, arb.cfg.Port)
		if u != peerURL && (arb.cfg.Spare || !d.opts.Spare) {
			continue
		}
		if !healthy {
			arb.missed = d.peerMissed
			arb.healthy = false
			arb.active = false
			arb.info.Healthy = false
			arb.info.Active = false
			arb.info.Stats.MissedHeartbeats = d.peerMissed
			continue
		}
		arb.missed = 0
		arb.healthy = true
		if resp != nil {
			arb.active = resp.Info.Active
			arb.configHash = resp.ConfigHash
			info := resp.Info
			info.Name = arb.cfg.Name
			info.Role = domain.RoleArbiter
			info.Realm = arb.cfg.Realm
			info.Address = arb.cfg.Address
			info.Port = arb.cfg.Port
			info.Spare = arb.cfg.Spare
			info.Healthy = true
			info.LastHeartbeat = now
			info.Stats = resp.Stats
			info.Stats.MissedHeartbeats = 0
			arb.info = info
		}
	}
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

	seenArb := map[string]bool{d.opts.Name: true}
	dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
		Name:    d.opts.Name,
		Role:    domain.RoleArbiter,
		Realm:   "All",
		Address: d.opts.Address,
		Port:    d.opts.Port,
		Scheme:  peerScheme,
		Spare:   d.opts.Spare,
		Active:  d.active,
	})
	for _, arb := range d.arbiters {
		seenArb[arb.cfg.Name] = true
		dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
			Name:    arb.cfg.Name,
			Role:    domain.RoleArbiter,
			Realm:   arb.cfg.Realm,
			Address: arb.cfg.Address,
			Port:    arb.cfg.Port,
			Scheme:  peerScheme,
			Spare:   arb.cfg.Spare,
			Active:  arb.active && arb.healthy,
		})
	}
	if d.peerInfo != nil && d.peerInfo.Name != "" && !seenArb[d.peerInfo.Name] {
		dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
			Name:    d.peerInfo.Name,
			Role:    domain.RoleArbiter,
			Realm:   d.peerInfo.Realm,
			Address: d.peerInfo.Address,
			Port:    d.peerInfo.Port,
			Scheme:  peerScheme,
			Spare:   d.peerInfo.Spare,
			Active:  d.peerHealthy && d.peerInfo.Active,
		})
	}
	sort.Slice(dir.Arbiters, func(i, j int) bool { return dir.Arbiters[i].Name < dir.Arbiters[j].Name })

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
	// Compute dependency edges outside d.mu.Lock() so live pings/topology never stall during reload.
	edges := computeEdges(compiled)
	d.mu.Lock()
	d.cfg = compiled
	d.lastVal = val
	d.loadedAt = d.clk.Now()
	d.lastDisHash = ""
	d.edges = edges
	d.rebuildSatellitesLocked(compiled)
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

// Topology returns the full live cluster snapshot including the Arbiter itself
// and any configured peer Arbiters.
func (d *Daemon) Topology() rpc.TopologySnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	daemons := make([]domain.DaemonInfo, 0, len(d.satellites)+len(d.arbiters)+1)
	seenArb := map[string]bool{d.opts.Name: true}
	daemons = append(daemons, domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleArbiter,
		Realm:         "All",
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Spare:         d.opts.Spare,
		Active:        d.active,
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
	for _, arb := range d.arbiters {
		seenArb[arb.cfg.Name] = true
		daemons = append(daemons, arb.info)
	}
	if d.peerInfo != nil && d.peerInfo.Name != "" && !seenArb[d.peerInfo.Name] {
		info := *d.peerInfo
		if !d.peerHealthy {
			info.Healthy = false
			info.Active = false
			info.Stats.MissedHeartbeats = d.peerMissed
		}
		daemons = append(daemons, info)
	}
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
	sort.Slice(services, func(i, j int) bool {
		if services[i].HostName != services[j].HostName {
			return services[i].HostName < services[j].HostName
		}
		return services[i].Description < services[j].Description
	})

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

	notificationWays := make([]domain.NotificationWay, 0, len(d.cfg.NotificationWays))
	for _, nw := range d.cfg.NotificationWays {
		notificationWays = append(notificationWays, nw)
	}
	sort.Slice(notificationWays, func(i, j int) bool { return notificationWays[i].Name < notificationWays[j].Name })

	triggers := make([]domain.Trigger, 0, len(d.cfg.Triggers))
	for _, tr := range d.cfg.Triggers {
		triggers = append(triggers, tr)
	}
	sort.Slice(triggers, func(i, j int) bool { return triggers[i].Name < triggers[j].Name })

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
		"notification_ways":           notificationWays,
		"triggers":                    triggers,
	}
}

// ListConfigFiles lists all .cfg files recursively under ConfigDir sorted by relative forward-slash path.
func (d *Daemon) ListConfigFiles() ([]domain.ConfigFileEntry, error) {
	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return nil, err
	}
	files := make([]domain.ConfigFileEntry, 0)
	err = filepath.WalkDir(absBase, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
			return nil
		}
		rel, err := filepath.Rel(absBase, p)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, domain.ConfigFileEntry{
			Path:      filepath.ToSlash(rel),
			SHA256:    sha256Hex(data),
			Size:      info.Size(),
			UpdatedAt: info.ModTime().UTC(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// GetConfigFile reads a single .cfg file confined inside ConfigDir.
func (d *Daemon) GetConfigFile(relPath string) (*domain.ConfigFileEntry, error) {
	cleaned, absTarget, err := confineConfigPath(d.opts.ConfigDir, relPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: %s is a directory", errInvalidConfigPath, cleaned)
	}
	data, err := os.ReadFile(absTarget)
	if err != nil {
		return nil, err
	}
	return &domain.ConfigFileEntry{
		Path:      cleaned,
		Content:   textenc.DecodeBytes(data),
		SHA256:    sha256Hex(data),
		Size:      info.Size(),
		UpdatedAt: info.ModTime().UTC(),
	}, nil
}

// SaveConfigFile validates a new/updated .cfg file in an isolated staging copy of
// ConfigDir before atomically writing to disk and triggering hot reload.
func (d *Daemon) SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	cleaned, absTarget, err := confineConfigPath(d.opts.ConfigDir, req.Path)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: err.Error()}, err
	}

	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	var previousContent string
	if prevBytes, readErr := os.ReadFile(absTarget); readErr == nil {
		previousContent = textenc.DecodeBytes(prevBytes)
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: readErr.Error()}, readErr
	}

	stagingDir, err := os.MkdirTemp("", "shinken-cfg-stage-*")
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if err := copyDirContents(absBase, stagingDir); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	stagedTarget := filepath.Join(stagingDir, filepath.FromSlash(cleaned))
	if err := os.MkdirAll(filepath.Dir(stagedTarget), 0o755); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if err := os.WriteFile(stagedTarget, []byte(req.Content), 0o600); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if err := rewriteStagingExternalIncludes(absBase, stagingDir); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	if _, val, loadErr := config.LoadDirectory(stagingDir); loadErr != nil || !val.Valid {
		msg := "configuration validation failed"
		if loadErr != nil {
			msg = loadErr.Error()
		} else if len(val.Errors) > 0 {
			msg = val.Errors[0].Message
		}
		return rpc.SaveConfigFileResponse{
			OK:      false,
			Path:    cleaned,
			Message: msg,
		}, fmt.Errorf("%w: %s", errConfigValidation, msg)
	}

	if err := writeFileAtomic(absTarget, []byte(req.Content)); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	reloadResp, reloadErr := d.Reload(ctx)
	if reloadErr != nil {
		return rpc.SaveConfigFileResponse{
			OK:              false,
			Path:            cleaned,
			SHA256:          sha256Hex([]byte(req.Content)),
			PreviousContent: previousContent,
			Message:         reloadErr.Error(),
		}, reloadErr
	}

	return rpc.SaveConfigFileResponse{
		OK:              true,
		Path:            cleaned,
		SHA256:          sha256Hex([]byte(req.Content)),
		PreviousContent: previousContent,
		ConfigHash:      reloadResp.ConfigHash,
		Message:         reloadResp.Message,
	}, nil
}

// DeleteConfigFile validates removing a .cfg file inside an isolated staging copy
// before deleting from ConfigDir and triggering hot reload.
func (d *Daemon) DeleteConfigFile(ctx context.Context, relPath string) (rpc.ReloadResponse, error) {
	cleaned, absTarget, err := confineConfigPath(d.opts.ConfigDir, relPath)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if strings.EqualFold(cleaned, "shinken.cfg") {
		err := fmt.Errorf("%w: cannot delete shinken.cfg", errInvalidConfigPath)
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if _, err := os.Stat(absTarget); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			notFound := fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
			return rpc.ReloadResponse{OK: false, Message: notFound.Error()}, notFound
		}
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	stagingDir, err := os.MkdirTemp("", "shinken-cfg-stage-*")
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if err := copyDirContents(absBase, stagingDir); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	stagedTarget := filepath.Join(stagingDir, filepath.FromSlash(cleaned))
	if err := os.Remove(stagedTarget); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if err := rewriteStagingExternalIncludes(absBase, stagingDir); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	if _, val, loadErr := config.LoadDirectory(stagingDir); loadErr != nil || !val.Valid {
		msg := "configuration validation failed"
		if loadErr != nil {
			msg = loadErr.Error()
		} else if len(val.Errors) > 0 {
			msg = val.Errors[0].Message
		}
		return rpc.ReloadResponse{OK: false, Message: msg}, fmt.Errorf("%w: %s", errConfigValidation, msg)
	}

	if err := os.Remove(absTarget); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	return d.Reload(ctx)
}

func confineConfigPath(baseDir, rel string) (string, string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: path is required", errInvalidConfigPath)
	}
	if filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" || strings.Contains(trimmed, ":") {
		return "", "", fmt.Errorf("%w: absolute paths are not allowed", errInvalidConfigPath)
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if strings.HasPrefix(norm, "/") {
		return "", "", fmt.Errorf("%w: absolute paths are not allowed", errInvalidConfigPath)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("%w: path traversal is not allowed", errInvalidConfigPath)
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", "", fmt.Errorf("%w: invalid relative path %q", errInvalidConfigPath, rel)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".cfg") {
		return "", "", fmt.Errorf("%w: only .cfg files are permitted", errInvalidConfigPath)
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", err
	}
	absTarget := filepath.Join(absBase, filepath.FromSlash(cleaned))
	relCheck, err := filepath.Rel(absBase, absTarget)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", "", fmt.Errorf("%w: path escapes config directory", errInvalidConfigPath)
	}
	return cleaned, absTarget, nil
}

func copyDirContents(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()
		dst, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(dst, src); err != nil {
			_ = dst.Close()
			return err
		}
		return dst.Close()
	})
}

// rewriteStagingExternalIncludes resolves relative "../" cfg_file/cfg_dir/resource_file
// references in the staged shinken.cfg against absBaseDir so validation works for layouts
// like configs/cluster referencing ../demo/*.cfg while still reading local files from stagingDir.
func rewriteStagingExternalIncludes(absBaseDir, stagingDir string) error {
	mainCfg := filepath.Join(stagingDir, "shinken.cfg")
	data, err := os.ReadFile(mainCfg)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	lines := strings.Split(textenc.DecodeBytes(data), "\n")
	changed := false
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(trimmed[:eq]))
		if k != "cfg_file" && k != "cfg_dir" && k != "resource_file" {
			continue
		}
		v := strings.TrimSpace(trimmed[eq+1:])
		if v == "" || filepath.IsAbs(v) {
			continue
		}
		normV := path.Clean(strings.ReplaceAll(v, "\\", "/"))
		if normV == ".." || strings.HasPrefix(normV, "../") {
			resolved := filepath.Join(absBaseDir, filepath.FromSlash(v))
			lines[i] = trimmed[:eq+1] + resolved
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return os.WriteFile(mainCfg, []byte(strings.Join(lines, "\n")), 0o600)
}

func writeFileAtomic(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".shinken-cfg-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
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
	d.mu.RLock()
	info := domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleArbiter,
		Realm:         "All",
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Spare:         d.opts.Spare,
		Active:        d.active,
		Healthy:       true,
		ConfigHash:    d.cfg.Hash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			HostCount:    len(d.cfg.Hosts),
			ServiceCount: len(d.cfg.Services),
		},
	}
	cfgHash := d.cfg.Hash
	d.mu.RUnlock()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: info, ConfigHash: cfgHash, Stats: info.Stats})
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

func (d *Daemon) handleGetFiles(w http.ResponseWriter, r *http.Request) {
	relPath := r.URL.Query().Get("path")
	if relPath == "" {
		files, err := d.ListConfigFiles()
		if err != nil {
			rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.ConfigFilesResponse{Files: files})
		return
	}
	entry, err := d.GetConfigFile(relPath)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, errInvalidConfigPath):
			status = http.StatusBadRequest
		case errors.Is(err, errConfigFileNotFound):
			status = http.StatusNotFound
		}
		rpc.WriteJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, entry)
}

func (d *Daemon) handlePutFile(w http.ResponseWriter, r *http.Request) {
	var req rpc.SaveConfigFileRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	resp, err := d.SaveConfigFile(r.Context(), req)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, errInvalidConfigPath):
			status = http.StatusBadRequest
		case errors.Is(err, errConfigValidation):
			status = http.StatusUnprocessableEntity
		}
		rpc.WriteJSON(w, status, map[string]any{
			"ok":      false,
			"path":    resp.Path,
			"error":   resp.Message,
			"message": resp.Message,
		})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	relPath := r.URL.Query().Get("path")
	resp, err := d.DeleteConfigFile(r.Context(), relPath)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, errInvalidConfigPath):
			status = http.StatusBadRequest
		case errors.Is(err, errConfigFileNotFound):
			status = http.StatusNotFound
		case errors.Is(err, errConfigValidation):
			status = http.StatusUnprocessableEntity
		}
		rpc.WriteJSON(w, status, map[string]any{
			"ok":      false,
			"error":   resp.Message,
			"message": resp.Message,
		})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}
