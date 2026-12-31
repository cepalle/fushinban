// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
	"github.com/cepalle/shinken-go/internal/trigger"
)

// precompiledSlice holds all CPU-intensive compiled artifacts derived strictly from an
// immutable RealmConfigSlice so they are constructed completely outside Daemon.mu.
type precompiledSlice struct {
	intervalLength   int
	globalSettings   domain.GlobalSettings
	userMacros       map[string]string
	commands         map[string]domain.Command
	compiledCmds     map[string]*macro.CompiledCommand
	contacts         map[string]domain.Contact
	contactGrps      map[string]domain.ContactGroup
	contactGrpPtrs   map[string]*domain.ContactGroup
	hostGroups       map[string]domain.HostGroup
	svcGroups        map[string]domain.ServiceGroup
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
	serviceParents   map[domain.ServiceKey][]domain.ServiceKey
	hostChildren     map[string][]string
	location         *time.Location
	checkMods        map[string]domain.CheckModulation
	resultMods       map[string]domain.ResultModulation
	biMods           map[string]domain.BusinessImpactModulation
	macroMods        map[string]domain.MacroModulation
	hostCfg          map[string]domain.Host
	svcCfg           map[domain.ServiceKey]domain.Service
	sortedHosts      []string
	hostServices     map[string][]string
	biModHosts       []string
	biModSvcs        []domain.ServiceKey
	bpASTs           map[domain.ServiceKey]bprule.Node
	bpCompiled       map[domain.ServiceKey]*bprule.CompiledRule
	bpByDep          map[bprule.NodeID][]domain.ServiceKey
	bpOrder          []domain.ServiceKey
	bpCyclic         bool
	depGraph         *graph.DependencyGraph
}

type sliceTopologyLookup struct {
	sortedHosts  []string
	hostServices map[string][]string
}

func (l sliceTopologyLookup) Hosts() []string                   { return l.sortedHosts }
func (l sliceTopologyLookup) Services(hostName string) []string { return l.hostServices[hostName] }
func (l sliceTopologyLookup) HostState(string) (domain.HostState, bool) {
	return domain.HostPending, false
}
func (l sliceTopologyLookup) ServiceState(string, string) (domain.ServiceState, bool) {
	return domain.ServicePending, false
}

// precompileSlice clones config objects and compiles commands, triggers, timeperiods, BP rules,
// and the dependency graph completely outside Daemon.mu.
func (d *Daemon) precompileSlice(slice *domain.RealmConfigSlice) *precompiledSlice {
	if slice == nil {
		return nil
	}
	il := slice.IntervalLength
	if il <= 0 {
		il = 1
	}
	location, err := timeperiod.ResolveTimezone(slice.GlobalSettings.UseTimezone)
	if err != nil {
		d.logger.Warn("unknown use_timezone, using UTC", "use_timezone", slice.GlobalSettings.UseTimezone, "err", err)
		location = time.UTC
	}
	out := &precompiledSlice{
		location:         location,
		intervalLength:   il,
		globalSettings:   slice.GlobalSettings.Clone(),
		userMacros:       domain.CloneStringMap(slice.UserMacros),
		commands:         make(map[string]domain.Command, len(slice.Commands)),
		compiledCmds:     make(map[string]*macro.CompiledCommand, len(slice.Commands)),
		contacts:         make(map[string]domain.Contact, len(slice.Contacts)),
		contactGrps:      make(map[string]domain.ContactGroup, len(slice.ContactGroups)),
		contactGrpPtrs:   make(map[string]*domain.ContactGroup, len(slice.ContactGroups)),
		hostGroups:       make(map[string]domain.HostGroup, len(slice.HostGroups)),
		svcGroups:        make(map[string]domain.ServiceGroup, len(slice.ServiceGroups)),
		notificationWays: make(map[string]domain.NotificationWay, len(slice.NotificationWays)),
		triggers:         make(map[string]domain.Trigger, len(slice.Triggers)),
		compiledTriggers: make(map[string]*trigger.CompiledTrigger, len(slice.Triggers)),
		periods:          timeperiod.NewEvaluatorIn(slice.TimePeriods, location),
		hostDeps:         make([]domain.HostDependency, len(slice.HostDependencies)),
		hostDepsByDep:    make(map[string][]domain.HostDependency, len(slice.HostDependencies)),
		svcDeps:          make([]domain.ServiceDependency, len(slice.ServiceDependencies)),
		svcDepsByDep:     make(map[domain.ServiceKey][]domain.ServiceDependency, len(slice.ServiceDependencies)),
		hostEscs:         make(map[string][]domain.HostEscalation),
		svcEscs:          make(map[domain.ServiceKey][]domain.ServiceEscalation),
		checkMods:        make(map[string]domain.CheckModulation, len(slice.CheckModulations)),
		resultMods:       make(map[string]domain.ResultModulation, len(slice.ResultModulations)),
		biMods:           make(map[string]domain.BusinessImpactModulation, len(slice.BIModulations)),
		macroMods:        make(map[string]domain.MacroModulation, len(slice.MacroModulations)),
		hostCfg:          make(map[string]domain.Host, len(slice.Hosts)),
		svcCfg:           make(map[domain.ServiceKey]domain.Service, len(slice.Services)),
		sortedHosts:      make([]string, 0, len(slice.Hosts)),
		hostServices:     make(map[string][]string, len(slice.Hosts)),
		bpASTs:           make(map[domain.ServiceKey]bprule.Node),
	}

	for _, c := range slice.Commands {
		out.commands[c.Name] = c
		if cc, err := macro.CompileCommand(c.CommandLine); err == nil {
			out.compiledCmds[c.Name] = cc
		}
	}
	for _, c := range slice.Contacts {
		out.contacts[c.Name] = c.Clone()
	}
	for _, cg := range slice.ContactGroups {
		cloned := cg.Clone()
		out.contactGrps[cloned.Name] = cloned
		cgCopy := cloned
		out.contactGrpPtrs[cloned.Name] = &cgCopy
	}
	for _, hg := range slice.HostGroups {
		out.hostGroups[hg.Name] = hg.Clone()
	}
	for _, sg := range slice.ServiceGroups {
		out.svcGroups[sg.Name] = sg.Clone()
	}
	for _, nw := range slice.NotificationWays {
		out.notificationWays[nw.Name] = nw.Clone()
	}
	for _, tr := range slice.Triggers {
		out.triggers[tr.Name] = tr
		ct, err := trigger.Compile(tr)
		if err != nil {
			d.logger.Warn("ignoring invalid trigger", "trigger", tr.Name, "err", err)
			continue
		}
		out.compiledTriggers[tr.Name] = ct
	}
	for i, dep := range slice.HostDependencies {
		cp := dep.Clone()
		out.hostDeps[i] = cp
		out.hostDepsByDep[cp.DependentHostName] = append(out.hostDepsByDep[cp.DependentHostName], cp)
	}
	for i, dep := range slice.ServiceDependencies {
		cp := dep.Clone()
		out.svcDeps[i] = cp
		k := domain.ServiceKey{HostName: cp.DependentHostName, Description: cp.DependentServiceDescription}
		out.svcDepsByDep[k] = append(out.svcDepsByDep[k], cp)
	}
	for _, he := range slice.HostEscalations {
		out.hostEscs[he.HostName] = append(out.hostEscs[he.HostName], he.Clone())
	}
	for _, se := range slice.ServiceEscalations {
		k := domain.ServiceKey{HostName: se.HostName, Description: se.ServiceDescription}
		out.svcEscs[k] = append(out.svcEscs[k], se.Clone())
	}
	for _, m := range slice.CheckModulations {
		out.checkMods[m.Name] = m
	}
	for _, m := range slice.ResultModulations {
		out.resultMods[m.Name] = m.Clone()
	}
	for _, m := range slice.BIModulations {
		out.biMods[m.Name] = m
	}
	for _, m := range slice.MacroModulations {
		out.macroMods[m.Name] = m.Clone()
	}

	hostsList := make([]domain.Host, 0, len(slice.Hosts))
	for _, rawH := range slice.Hosts {
		h := rawH.Clone()
		if _, dup := out.hostCfg[h.Name]; !dup {
			out.sortedHosts = append(out.sortedHosts, h.Name)
		}
		out.hostCfg[h.Name] = h
	}
	sort.Strings(out.sortedHosts)
	for _, name := range out.sortedHosts {
		h := out.hostCfg[name]
		hostsList = append(hostsList, h)
		if len(h.BIModulations) > 0 {
			out.biModHosts = append(out.biModHosts, name)
		}
	}

	svcsList := make([]domain.Service, 0, len(slice.Services))
	for _, rawS := range slice.Services {
		s := rawS.Clone()
		k := s.Key()
		if _, dup := out.svcCfg[k]; !dup {
			out.hostServices[s.HostName] = append(out.hostServices[s.HostName], s.Description)
		}
		out.svcCfg[k] = s
		if s.BPRule != "" {
			if ast, err := bprule.Parse(s.BPRule); err == nil {
				out.bpASTs[k] = ast
			}
		}
	}
	for h := range out.hostServices {
		sort.Strings(out.hostServices[h])
	}
	for _, hName := range out.sortedHosts {
		for _, desc := range out.hostServices[hName] {
			k := domain.ServiceKey{HostName: hName, Description: desc}
			s := out.svcCfg[k]
			svcsList = append(svcsList, s)
			if len(s.BIModulations) > 0 {
				out.biModSvcs = append(out.biModSvcs, k)
			}
		}
	}
	// Include any services whose HostName wasn't in sortedHosts (defensive).
	for k, s := range out.svcCfg {
		if _, inHosts := out.hostCfg[k.HostName]; !inHosts {
			svcsList = append(svcsList, s)
			if len(s.BIModulations) > 0 {
				out.biModSvcs = append(out.biModSvcs, k)
			}
		}
	}

	lookup := sliceTopologyLookup{sortedHosts: out.sortedHosts, hostServices: out.hostServices}
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID, len(out.bpASTs))
	out.bpCompiled = make(map[domain.ServiceKey]*bprule.CompiledRule, len(out.bpASTs))
	out.bpByDep = make(map[bprule.NodeID][]domain.ServiceKey, len(out.bpASTs)*2)
	for k, ast := range out.bpASTs {
		compiled := bprule.Compile(ast, lookup)
		out.bpCompiled[k] = compiled
		bpDeps[k] = compiled.Dependencies
		for _, dep := range compiled.Dependencies {
			out.bpByDep[dep] = append(out.bpByDep[dep], k)
		}
	}
	order, err := bprule.TopologicalOrderCompiled(out.bpCompiled)
	if err != nil {
		out.bpOrder = nil
		out.bpCyclic = true
		d.logger.Warn("bp_rule dependency cycle detected; falling back to bounded iterative evaluation", "err", err)
	} else {
		out.bpOrder = order
		out.bpCyclic = false
	}
	out.serviceParents = buildServiceParentsIndex(out.svcCfg)
	out.hostChildren = buildHostChildren(out.sortedHosts, out.hostCfg)
	out.depGraph = graph.New(hostsList, svcsList, out.hostDeps, out.svcDeps, bpDeps)
	out.depGraph.SetSoftStateDependencies(out.globalSettings.SoftStateDependencies)
	return out
}

func buildServiceParentsIndex(svcs map[domain.ServiceKey]domain.Service) map[domain.ServiceKey][]domain.ServiceKey {
	index := make(map[domain.ServiceKey][]domain.ServiceKey)
	for k, s := range svcs {
		for _, parent := range s.Parents {
			if parent != k {
				index[k] = append(index[k], parent)
			}
		}
	}
	return index
}

// ApplyConfig loads a RealmConfigSlice while preserving existing runtime state across reloads.
// Serialized via configMu with monotonic LeaderEpoch/SchedulerEpoch fencing, 2-phase ordered drain,
// off-lock compilation, parallel/hedged multi-Broker retention hydration, and degraded check-only
// activation (holding alerts safely) when Brokers or PostgreSQL are temporarily unreachable.
func (d *Daemon) ApplyConfig(req rpc.PushConfigRequest) error {
	return d.applyConfig(d.baseContext(), req)
}

func (d *Daemon) applyConfig(ctx context.Context, req rpc.PushConfigRequest) error {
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

	// Demotion path (Phase 1 drain keeps GET /rpc/broks serving remaining buffered broks;
	// Phase 2 clears draining and completes demotion).
	if !req.Active {
		d.mu.Lock()
		d.applyDemotionLocked(req, curLeader, curSched)
		d.mu.Unlock()
		if d.register != nil {
			// The successor reads the register next: have it find the alerts still to be sent.
			fctx, cancel := context.WithTimeout(ctx, registerStopTimeout)
			d.register.flush(fctx)
			cancel()
		}
		return nil
	}

	// Inspect current ownership under d.mu to determine which hosts need retention hydration.
	// Surviving active schedulers NEVER overwrite live state on already-owned hosts during peer failover.
	d.mu.Lock()
	wasActive := d.active
	wasDegraded := d.needsHydration
	fullHydrate, allSliceHosts, hostsToHydrate, newlyAcquiredHosts := d.planHydrationHostsLocked(req)
	d.mu.Unlock()

	// Fetch retention OUTSIDE d.mu across ALL configured Brokers (hedged parallel probing).
	// If all configured Brokers are unreachable, activate in degraded check-only / alerts-held mode
	// so active checks keep running while alerts stay held and destructive InitialSync is withheld.
	degradedHydration := false
	hydrated, err := d.fetchRetentionFromBrokers(ctx, req, fullHydrate, hostsToHydrate)
	if err != nil {
		degradedHydration = true
		d.logger.Warn("broker retention hydration unreachable; activating in degraded check-only mode with alerts held",
			"hosts", len(hostsToHydrate), "err", err)
	}

	taken, err := d.takeOverAlerts(ctx, req, allSliceHosts, hostsToHydrate)
	if err != nil {
		return err // ErrStaleEpoch still fails closed strictly!
	}
	if len(taken.regained) > 0 {
		d.logger.Info("another scheduler handled some hosts in the meantime, reloading their state", "hosts", len(taken.regained))
		hostsToHydrate = append(hostsToHydrate, taken.regained...)
		for _, h := range taken.regained {
			newlyAcquiredHosts[h] = true
		}
		regainedSnap, regErr := d.fetchRetentionFromBrokers(ctx, req, fullHydrate, hostsToHydrate)
		if regErr != nil {
			degradedHydration = true
			d.logger.Warn("broker retention reload for regained hosts unreachable; remaining in degraded check-only mode with alerts held",
				"hosts", len(hostsToHydrate), "err", regErr)
		} else {
			hydrated = regainedSnap
		}
	}

	// Pre-compile all commands, triggers, timeperiods, BP rules, and dependency graph OUTSIDE d.mu.
	compiled := d.precompileSlice(req.Slice)
	brokerURLs := collectBrokerURLs(req.Peers)
	d.setBrokerURLs(brokerURLs)
	d.prefetchRetentionDicts(ctx, brokerURLs, hydrated)
	ld := d.newLoading(hydrated, &taken)
	ld.full, ld.catchingUp, ld.degraded, ld.newHosts = fullHydrate, wasDegraded, degradedHydration, newlyAcquiredHosts

	d.mu.Lock()
	d.brokerURLs = brokerURLs
	if len(d.dictSyncWarnAt) > 0 {
		if len(brokerURLs) == 0 {
			clear(d.dictSyncWarnAt)
		} else {
			activeBrokers := make(map[string]struct{}, len(brokerURLs))
			for _, u := range brokerURLs {
				activeBrokers[u] = struct{}{}
			}
			for u := range d.dictSyncWarnAt {
				if _, ok := activeBrokers[u]; !ok {
					delete(d.dictSyncWarnAt, u)
				}
			}
		}
	}

	if req.HeartbeatLeaseTTL > 0 {
		d.heartbeatLeaseTTLNano.Store(int64(req.HeartbeatLeaseTTL))
		d.watchdogArmed.Store(true)
	}
	if req.LeaderEpoch > curLeader {
		d.leaderEpoch.Store(req.LeaderEpoch)
	}
	if req.SchedulerEpoch > curSched {
		d.schedulerEpoch.Store(req.SchedulerEpoch)
	}
	d.draining.Store(false)
	d.alone = req.SoleScheduler
	if !wasActive {
		d.activeGen.Add(1)
	}
	d.active = true
	d.activeAtomic.Store(true)
	d.needsHydration = degradedHydration
	d.needsHydrationAtomic.Store(degradedHydration)
	d.touchArbiterContact()

	if req.Slice == nil || compiled == nil {
		if req.ConfigHash != "" {
			d.configHash = req.ConfigHash
			d.configHashVal.Store(req.ConfigHash)
		}
		d.syncQueueStatsLocked()
		d.mu.Unlock()
		if len(brokerURLs) > 0 {
			d.triggerDictSync()
		}
		return nil
	}

	fx := &effects{now: d.clk.Now()}
	if !wasActive || d.activatedAt.IsZero() {
		d.activatedAt = fx.now
	}
	d.lastBIModMinute = fx.now.Unix() / 60

	d.owned = taken.ownership
	d.disowned = false
	d.forgetHostsLocked(taken.regained)

	d.configHash = req.ConfigHash
	d.configHashVal.Store(req.ConfigHash)
	ld.previousHosts, ld.previousSvcs = d.hostCfg, d.svcCfg
	d.swapCompiledCatalogLocked(compiled)
	if hydrated != nil {
		d.adoptOverridesLocked(hydrated.Overrides, func(host string) bool { return fullHydrate || newlyAcquiredHosts[host] }, fx)
	}
	ignoredOverrides := d.reapplyOverridesLocked(fx.now)

	d.loadStatusesLocked(req.Slice, ld, fx.now)
	d.pruneCompactedOutputsLocked(compiled.hostCfg, compiled.svcCfg)
	d.pruneAnnotationsLocked(func(key checkKey) bool { _, ok := d.statusLocked(key); return ok })
	if hydrated != nil {
		d.adoptAnnotationsLocked(hydrated, ld, fx)
	}
	d.syncOutputMetaLocked(compiled.hostCfg, compiled.svcCfg)
	d.rebuildFreshnessIndexLocked(compiled.hostCfg, compiled.svcCfg)
	d.settleStatusesLocked(ld, fx)
	d.syncDirtyGraphSetsLocked()
	if hydrated != nil {
		graph.AnalyzeAt(d.depGraph, d.hosts, d.svcs, d.periods, fx.now)
		d.syncDirtyGraphSetsLocked()
	}
	d.recountStatesLocked()
	d.replayLocked(ld.replays, fx)

	d.reconcileCheckScheduleLocked(req.Slice, fullHydrate && !wasDegraded, fx.now)

	d.alerts.retainHosts(func(host string) bool { _, ok := compiled.hostCfg[host]; return ok })
	d.alerts.reroute(d.alertRouteLocked)
	shedLog := d.queueRecordedAlertsLocked(taken.pending, nil)

	d.statHostCount.Store(int64(len(d.hosts)))
	d.statServiceCount.Store(int64(len(d.svcs)))
	d.notifyCheckWaitersLocked()
	d.notifyActionWaitersLocked()

	var unconfirmedLogs []unconfirmedAlertLog
	for i := range d.recovered {
		unconfirmedLogs = append(unconfirmedLogs, d.recordUnconfirmedLocked(&d.recovered[i], store.OutboxOwnerLostReason, fx.now, &fx.pending))
	}
	d.recovered = nil
	// Keep BrokInitialSync OUT of lastBrokDone and the buffer: when not degraded, advance the
	// lightweight syncResetSeq watermark so Brokers build a fresh point-in-time snapshot directly.
	fx.fullSync = !degradedHydration
	d.concludeAndUnlock(fx)

	d.logUnconfirmedAlerts(unconfirmedLogs)
	d.logIgnoredOverrides(ignoredOverrides)
	if shedLog != nil {
		d.logShedAlerts([]alertShedLog{*shedLog})
	}
	if len(brokerURLs) > 0 {
		d.triggerDictSync()
	}
	return nil
}

func (d *Daemon) swapCompiledCatalogLocked(c *precompiledSlice) {
	d.intervalLength = c.intervalLength
	d.globalSettings = c.globalSettings
	d.userMacros = c.userMacros
	d.commands = c.commands
	d.compiledCmds = c.compiledCmds
	d.contacts = c.contacts
	d.contactGrps = c.contactGrps
	d.contactGrpPtrs = c.contactGrpPtrs
	d.hostGroups = c.hostGroups
	d.svcGroups = c.svcGroups
	d.notificationWays = c.notificationWays
	d.triggers = c.triggers
	d.compiledTriggers = c.compiledTriggers
	d.periods = c.periods
	d.hostDeps = c.hostDeps
	d.svcDeps = c.svcDeps
	d.hostDepsByDep = c.hostDepsByDep
	d.svcDepsByDep = c.svcDepsByDep
	d.hostEscs = c.hostEscs
	d.svcEscs = c.svcEscs
	d.serviceParents = c.serviceParents
	d.hostChildren = c.hostChildren
	d.location = c.location
	d.checkMods = c.checkMods
	d.resultMods = c.resultMods
	d.biMods = c.biMods
	d.macroMods = c.macroMods
	d.hostCfg = c.hostCfg
	d.svcCfg = c.svcCfg
	d.sortedHosts = c.sortedHosts
	d.hostServices = c.hostServices
	d.biModHosts = c.biModHosts
	d.biModSvcs = c.biModSvcs
	d.bpASTs = c.bpASTs
	d.bpCompiled = c.bpCompiled
	d.bpByDep = c.bpByDep
	d.bpOrder = c.bpOrder
	d.bpCyclic = c.bpCyclic
	d.depGraph = c.depGraph
}

func (d *Daemon) syncDirtyGraphSetsLocked() {
	d.dirtyGraphHosts = make(map[string]struct{})
	d.dirtyGraphSvcs = make(map[domain.ServiceKey]struct{})
	for name, h := range d.hosts {
		d.updateDirtyGraphHostLocked(name, h)
	}
	for k, s := range d.svcs {
		d.updateDirtyGraphSvcLocked(k, s)
	}
}

func (d *Daemon) applyDemotionLocked(req rpc.PushConfigRequest, curLeader, curSched int64) {
	if req.HeartbeatLeaseTTL > 0 {
		d.heartbeatLeaseTTLNano.Store(int64(req.HeartbeatLeaseTTL))
		d.watchdogArmed.Store(true)
	}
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
	d.draining.Store(req.Drain)
	d.demoteLocked()
}

func (d *Daemon) planHydrationHostsLocked(req rpc.PushConfigRequest) (fullHydrate bool, allSliceHosts, hostsToHydrate []string, newlyAcquiredHosts map[string]bool) {
	fullHydrate = !d.active || len(d.hosts) == 0 || d.needsHydration
	newlyAcquiredHosts = make(map[string]bool)
	if req.Slice == nil {
		return fullHydrate, nil, nil, newlyAcquiredHosts
	}
	allSliceHosts = make([]string, len(req.Slice.Hosts))
	for i, h := range req.Slice.Hosts {
		allSliceHosts[i] = h.Name
	}
	if fullHydrate {
		hostsToHydrate = make([]string, len(req.Slice.Hosts))
		for i, h := range req.Slice.Hosts {
			hostsToHydrate[i] = h.Name
			newlyAcquiredHosts[h.Name] = true
		}
		return fullHydrate, allSliceHosts, hostsToHydrate, newlyAcquiredHosts
	}
	for _, h := range req.Slice.Hosts {
		if _, existed := d.hosts[h.Name]; !existed {
			hostsToHydrate = append(hostsToHydrate, h.Name)
			newlyAcquiredHosts[h.Name] = true
		}
	}
	return fullHydrate, allSliceHosts, hostsToHydrate, newlyAcquiredHosts
}

func (d *Daemon) rebuildFreshnessIndexLocked(newHostCfg map[string]domain.Host, newSvcCfg map[domain.ServiceKey]domain.Service) {
	var freshHosts []string
	var freshSvcs []domain.ServiceKey
	activeFreshKeys := make(map[checkKey]struct{})
	for name, h := range newHostCfg {
		if h.CheckFreshness && h.FreshnessThreshold > 0 && h.CheckCommand != "" {
			freshHosts = append(freshHosts, name)
			activeFreshKeys[makeCheckKey(domain.ObjectHost, name, "")] = struct{}{}
		}
	}
	sort.Strings(freshHosts)
	for k, s := range newSvcCfg {
		if s.CheckFreshness && s.FreshnessThreshold > 0 && s.CheckCommand != "" && s.BPRule == "" {
			freshSvcs = append(freshSvcs, k)
			activeFreshKeys[makeCheckKey(domain.ObjectService, k.HostName, k.Description)] = struct{}{}
		}
	}
	sort.Slice(freshSvcs, func(i, j int) bool {
		if freshSvcs[i].HostName != freshSvcs[j].HostName {
			return freshSvcs[i].HostName < freshSvcs[j].HostName
		}
		return freshSvcs[i].Description < freshSvcs[j].Description
	})
	d.freshHosts = freshHosts
	d.freshSvcs = freshSvcs
	for key := range d.lastFreshnessTrigger {
		if _, ok := activeFreshKeys[key]; !ok {
			delete(d.lastFreshnessTrigger, key)
		}
	}
}

type schedLookup struct {
	hosts        map[string]*domain.HostStatus
	svcs         map[domain.ServiceKey]*domain.ServiceStatus
	hostGroups   map[string]domain.HostGroup
	svcGroups    map[string]domain.ServiceGroup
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

func (l schedLookup) HostGroupMembers(groupName string) []string {
	if hg, ok := l.hostGroups[groupName]; ok {
		return hg.Members
	}
	return nil
}

func (l schedLookup) ServiceGroupMembers(groupName string) []bprule.NodeID {
	if sg, ok := l.svcGroups[groupName]; ok {
		out := make([]bprule.NodeID, 0, len(sg.Members))
		for _, m := range sg.Members {
			out = append(out, bprule.NodeID{HostName: m.HostName, ServiceDesc: m.Description})
		}
		return out
	}
	return nil
}

func (d *Daemon) stateLookupLocked() bprule.StateLookup {
	return schedLookup{
		hosts:        d.hosts,
		svcs:         d.svcs,
		hostGroups:   d.hostGroups,
		svcGroups:    d.svcGroups,
		sortedHosts:  d.sortedHosts,
		hostServices: d.hostServices,
	}
}

func (d *Daemon) buildFSMEvalContextLocked(now time.Time, resultMods []domain.ResultModulation, biMods []domain.BusinessImpactModulation) fsm.EvalContext {
	enabled := func(p *bool) bool { return p != nil && *p }
	return fsm.EvalContext{
		Now:                        now,
		Periods:                    d.periods,
		SuppressImpactAlerts:       d.opts.SuppressImpactAlerts,
		ResultModulations:          resultMods,
		BIModulations:              biMods,
		ContactGroups:              d.contactGrpPtrs,
		HostDependencies:           d.hostDeps,
		ServiceDependencies:        d.svcDeps,
		HostDepsByDependent:        d.hostDepsByDep,
		SvcDepsByDependent:         d.svcDepsByDep,
		HostStates:                 d.hosts,
		ServiceStates:              d.svcs,
		EnableFlapDetection:        &d.program.FlapDetection,
		EnableEventHandlers:        &d.program.EventHandlers,
		EnableNotifications:        &d.program.Notifications,
		PassiveHostChecksAreSoft:   enabled(d.globalSettings.PassiveHostChecksAreSoft),
		TranslatePassiveHostChecks: enabled(d.globalSettings.TranslatePassiveHostChecks),
		SoftStateDependencies:      d.globalSettings.SoftStateDependencies,
		ServiceParents:             d.serviceParents,
	}
}
