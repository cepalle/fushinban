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
	out := &precompiledSlice{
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
		periods:          timeperiod.NewEvaluator(slice.TimePeriods),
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
	out.depGraph = graph.New(hostsList, svcsList, out.hostDeps, out.svcDeps, bpDeps)
	out.depGraph.SetSoftStateDependencies(out.globalSettings.SoftStateDependencies)
	return out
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
	retHostPre, retSvcPre, takenHostPre, takenSvcPre := d.precomputeRetentionOutputs(hydrated, &taken)
	retainedHosts, retainedSvcs := indexRetainedStatuses(hydrated)

	var commit brokCommit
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

	slice := req.Slice
	now := d.clk.Now()
	if !wasActive || d.activatedAt.IsZero() {
		d.activatedAt = now
	}
	d.lastBIModMinute = now.Unix() / 60

	d.owned = taken.ownership
	d.disowned = false
	d.forgetHostsLocked(taken.regained)

	d.configHash = req.ConfigHash
	d.configHashVal.Store(req.ConfigHash)
	d.swapCompiledCatalogLocked(compiled)

	newHosts, newSvcs := d.applySliceHostsAndServicesLocked(slice, compiled, fullHydrate, wasDegraded, retainedHosts, retainedSvcs, &taken, retHostPre, retSvcPre, takenHostPre, takenSvcPre, now)

	// Always prune dropped hosts' downtimes/acks/comments and compacted outputs on reload.
	d.pruneCompactedOutputsLocked(compiled.hostCfg, compiled.svcCfg)
	if !fullHydrate {
		d.pruneDroppedObjectsLocked(compiled.hostCfg)
	}
	if hydrated != nil {
		d.applyHydratedRetentionLocked(hydrated, fullHydrate, newlyAcquiredHosts, compiled.hostCfg, compiled.svcCfg, newHosts, newSvcs, now)
	}

	d.hosts = newHosts
	d.svcs = newSvcs
	d.syncOutputMetaLocked(compiled.hostCfg, compiled.svcCfg)

	d.rebuildFreshnessIndexLocked(compiled.hostCfg, compiled.svcCfg)
	d.rebuildActiveDowntimeIndexLocked()
	d.syncDirtyGraphSetsLocked()
	if hydrated != nil {
		graph.AnalyzeAt(d.depGraph, d.hosts, d.svcs, d.periods, now)
		d.syncDirtyGraphSetsLocked()
	}

	d.reconcileCheckScheduleLocked(slice, fullHydrate && !wasDegraded, now)

	d.alerts.retainHosts(func(host string) bool { _, ok := compiled.hostCfg[host]; return ok })
	shedLog := d.queueRecordedAlertsLocked(taken.pending, nil)

	d.statHostCount.Store(int64(len(d.hosts)))
	d.statServiceCount.Store(int64(len(d.svcs)))
	d.syncQueueStatsLocked()
	d.notifyCheckWaitersLocked()
	d.notifyActionWaitersLocked()

	var (
		pending         []pendingBrok
		unconfirmedLogs []unconfirmedAlertLog
	)
	for i := range d.recovered {
		unconfirmedLogs = append(unconfirmedLogs, d.recordUnconfirmedLocked(&d.recovered[i], store.OutboxOwnerLostReason, now, &pending))
	}
	d.recovered = nil
	// Keep BrokInitialSync OUT of lastBrokDone and brokRing: when not degraded, advance the
	// lightweight syncResetSeq watermark so Brokers build a fresh point-in-time snapshot directly.
	commit = d.beginBrokCommitWithResetLocked(pending, !degradedHydration)
	d.mu.Unlock()

	d.logUnconfirmedAlerts(unconfirmedLogs)
	if shedLog != nil {
		d.logShedAlerts([]alertShedLog{*shedLog})
	}
	d.finishBrokCommit(commit)
	if len(brokerURLs) > 0 {
		d.triggerDictSync()
	}
	return nil
}

func (d *Daemon) swapCompiledCatalogLocked(c *precompiledSlice) {
	d.intervalLength = c.intervalLength
	d.globalSettings = c.globalSettings
	if !d.programStatusInit {
		d.programStatus = newProgramStatus(c.globalSettings, c.intervalLength)
		d.programStatusInit = true
	} else {
		d.programStatus.IntervalLength = c.intervalLength
	}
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

func indexRetainedStatuses(hydrated *domain.RetentionSnapshot) (map[string]*domain.HostStatus, map[domain.ServiceKey]*domain.ServiceStatus) {
	if hydrated == nil {
		return nil, nil
	}
	retainedHosts := make(map[string]*domain.HostStatus, len(hydrated.Hosts))
	for i := range hydrated.Hosts {
		h := &hydrated.Hosts[i]
		retainedHosts[h.Name] = h
	}
	retainedSvcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(hydrated.Services))
	for i := range hydrated.Services {
		s := &hydrated.Services[i]
		retainedSvcs[s.Key()] = s
	}
	return retainedHosts, retainedSvcs
}

func shouldApplyRetainedOverExisting(existingLastCheck *time.Time, existingPending bool, retainedUpdatedAt time.Time, wasDegraded bool) bool {
	if !wasDegraded {
		return true
	}
	if existingPending || existingLastCheck == nil || existingLastCheck.IsZero() {
		return true
	}
	return retainedUpdatedAt.After(*existingLastCheck)
}

func (d *Daemon) applySliceHostsAndServicesLocked(
	slice *domain.RealmConfigSlice,
	compiled *precompiledSlice,
	fullHydrate bool,
	wasDegraded bool,
	retainedHosts map[string]*domain.HostStatus,
	retainedSvcs map[domain.ServiceKey]*domain.ServiceStatus,
	recorded *takeover,
	retHostPre map[string]precomputedResult,
	retSvcPre map[domain.ServiceKey]precomputedResult,
	takenHostPre map[string]precomputedResult,
	takenSvcPre map[domain.ServiceKey]precomputedResult,
	now time.Time,
) (
	map[string]*domain.HostStatus,
	map[domain.ServiceKey]*domain.ServiceStatus,
) {
	newHosts := make(map[string]*domain.HostStatus, len(compiled.hostCfg))
	for _, rawH := range slice.Hosts {
		h := compiled.hostCfg[rawH.Name]
		if existing, ok := d.hosts[h.Name]; ok {
			existing.DisplayName = h.DisplayName
			existing.Alias = h.Alias
			existing.Address = h.Address
			existing.Realm = h.Realm
			existing.HostGroups = h.HostGroups
			existing.Parents = h.Parents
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
			existing.CustomVars = h.CustomVars
			existing.SchedulerName = d.opts.Name
			restored := existing.UpdatedAt
			existing.UpdatedAt = now
			if fullHydrate && (h.RetainStatusInformation == nil || *h.RetainStatusInformation) {
				if rh, okR := retainedHosts[h.Name]; okR {
					if shouldApplyRetainedOverExisting(existing.LastCheck, existing.State == domain.HostPending, rh.UpdatedAt, wasDegraded) {
						applyRetainedHostFieldsWithMask(existing, rh, d.globalSettings.RetainedHostAttributeMask)
						if pre, okP := retHostPre[h.Name]; okP {
							d.storeHostOutputsLocked(h.Name, existing, &pre, false)
						} else {
							d.clearHostOutputsLocked(h.Name)
						}
						restored = rh.UpdatedAt
					} else if existing.State.IsProblem() && rh.State.IsProblem() && existing.NotificationNumber == 0 && rh.NotificationNumber > 0 {
						// Live check during outage was fresher, but preserve prior notification count so we don't re-alert.
						existing.NotificationNumber = rh.NotificationNumber
						existing.LastNotification = domain.CloneTimePtr(rh.LastNotification)
						if rh.ProblemStartedAt != nil {
							existing.ProblemStartedAt = domain.CloneTimePtr(rh.ProblemStartedAt)
						}
					}
				}
			}
			if snap := recorded.hosts[h.Name]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedHostFieldsWithMask(existing, snap, d.globalSettings.RetainedHostAttributeMask)
				if pre, okP := takenHostPre[h.Name]; okP {
					d.storeHostOutputsLocked(h.Name, existing, &pre, false)
				} else {
					d.clearHostOutputsLocked(h.Name)
				}
			}
			newHosts[h.Name] = existing
		} else {
			st := &domain.HostStatus{
				Name:                    h.Name,
				DisplayName:             h.DisplayName,
				Alias:                   h.Alias,
				Address:                 h.Address,
				Realm:                   h.Realm,
				HostGroups:              h.HostGroups,
				Parents:                 h.Parents,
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
				CustomVars:              h.CustomVars,
				UpdatedAt:               now,
			}
			fsm.ApplyInitialHostState(st, h)
			d.clearHostOutputsLocked(h.Name)
			var restored time.Time
			if rh, okR := retainedHosts[h.Name]; okR && (h.RetainStatusInformation == nil || *h.RetainStatusInformation) {
				applyRetainedHostFieldsWithMask(st, rh, d.globalSettings.RetainedHostAttributeMask)
				if pre, okP := retHostPre[h.Name]; okP {
					d.storeHostOutputsLocked(h.Name, st, &pre, false)
				}
				restored = rh.UpdatedAt
			}
			if snap := recorded.hosts[h.Name]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedHostFields(st, snap)
				if pre, okP := takenHostPre[h.Name]; okP {
					d.storeHostOutputsLocked(h.Name, st, &pre, false)
				} else {
					d.clearHostOutputsLocked(h.Name)
				}
			}
			newHosts[h.Name] = st
		}
	}

	newSvcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(compiled.svcCfg))
	for _, rawS := range slice.Services {
		k := rawS.Key()
		s := compiled.svcCfg[k]
		if existing, ok := d.svcs[k]; ok {
			existing.DisplayName = s.DisplayName
			existing.Realm = s.Realm
			existing.ServiceGroups = s.ServiceGroups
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
			existing.CustomVars = s.CustomVars
			existing.SchedulerName = d.opts.Name
			restored := existing.UpdatedAt
			existing.UpdatedAt = now
			if fullHydrate && (s.RetainStatusInformation == nil || *s.RetainStatusInformation) {
				if rs, okR := retainedSvcs[k]; okR {
					if shouldApplyRetainedOverExisting(existing.LastCheck, existing.State == domain.ServicePending, rs.UpdatedAt, wasDegraded) {
						applyRetainedServiceFieldsWithMask(existing, rs, d.globalSettings.RetainedServiceAttributeMask)
						if pre, okP := retSvcPre[k]; okP {
							d.storeSvcOutputsLocked(k, existing, &pre, false)
						} else {
							d.clearSvcOutputsLocked(k)
						}
						restored = rs.UpdatedAt
					} else if existing.State.IsProblem() && rs.State.IsProblem() && existing.NotificationNumber == 0 && rs.NotificationNumber > 0 {
						existing.NotificationNumber = rs.NotificationNumber
						existing.LastNotification = domain.CloneTimePtr(rs.LastNotification)
						if rs.ProblemStartedAt != nil {
							existing.ProblemStartedAt = domain.CloneTimePtr(rs.ProblemStartedAt)
						}
					}
				}
			}
			if snap := recorded.services[k]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedServiceFields(existing, snap)
				if pre, okP := takenSvcPre[k]; okP {
					d.storeSvcOutputsLocked(k, existing, &pre, false)
				} else {
					d.clearSvcOutputsLocked(k)
				}
			}
			newSvcs[k] = existing
		} else {
			st := &domain.ServiceStatus{
				HostName:                s.HostName,
				Description:             s.Description,
				DisplayName:             s.DisplayName,
				Realm:                   s.Realm,
				ServiceGroups:           s.ServiceGroups,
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
				CustomVars:              s.CustomVars,
				UpdatedAt:               now,
			}
			fsm.ApplyInitialServiceState(st, s)
			d.clearSvcOutputsLocked(k)
			var restored time.Time
			if rs, okR := retainedSvcs[k]; okR && (s.RetainStatusInformation == nil || *s.RetainStatusInformation) {
				applyRetainedServiceFieldsWithMask(st, rs, d.globalSettings.RetainedServiceAttributeMask)
				if pre, okP := retSvcPre[k]; okP {
					d.storeSvcOutputsLocked(k, st, &pre, false)
				}
				restored = rs.UpdatedAt
			}
			if snap := recorded.services[k]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedServiceFields(st, snap)
				if pre, okP := takenSvcPre[k]; okP {
					d.storeSvcOutputsLocked(k, st, &pre, false)
				} else {
					d.clearSvcOutputsLocked(k)
				}
			}
			newSvcs[k] = st
		}
	}
	return newHosts, newSvcs
}

// forgetHostsLocked drops what is known about hosts, as if they had never been assigned.
func (d *Daemon) forgetHostsLocked(hosts []string) {
	if len(hosts) == 0 {
		return
	}
	forget := stringSet(hosts)
	kept := make(map[string]domain.Host, len(d.hosts))
	for name := range d.hosts {
		if forget[name] {
			delete(d.hosts, name)
			continue
		}
		kept[name] = domain.Host{}
	}
	for k := range d.svcs {
		if forget[k.HostName] {
			delete(d.svcs, k)
		}
	}
	d.forgetHostOutputsLocked(forget)
	d.pruneDroppedObjectsLocked(kept)
	d.alerts.retainHosts(func(host string) bool { return !forget[host] })
}

func (d *Daemon) pruneDroppedObjectsLocked(newHostCfg map[string]domain.Host) {
	for id, dt := range d.downtimes {
		if _, ok := newHostCfg[dt.HostName]; !ok {
			delete(d.downtimes, id)
		}
	}
	for id, ack := range d.acks {
		if _, ok := newHostCfg[ack.HostName]; !ok {
			d.deleteAckLocked(id)
		}
	}
	for id, c := range d.comments {
		if _, ok := newHostCfg[c.HostName]; !ok {
			delete(d.comments, id)
		}
	}
}

func (d *Daemon) applyHydratedRetentionLocked(
	hydrated *domain.RetentionSnapshot,
	fullHydrate bool,
	newlyAcquiredHosts map[string]bool,
	newHostCfg map[string]domain.Host,
	newSvcCfg map[domain.ServiceKey]domain.Service,
	newHosts map[string]*domain.HostStatus,
	newSvcs map[domain.ServiceKey]*domain.ServiceStatus,
	now time.Time,
) {
	if fullHydrate {
		d.downtimes = make(map[string]domain.Downtime, len(hydrated.Downtimes))
		d.acks = make(map[string]domain.Acknowledgement, len(hydrated.Acknowledgements))
		d.acksByObj = make(map[checkKey]map[string]struct{}, len(hydrated.Acknowledgements))
		d.comments = make(map[string]domain.Comment, len(hydrated.Comments))
		d.contactDowntimes = make(map[string]domain.ContactDowntime, len(hydrated.ContactDowntimes))
		d.contactDowntimesByContact = make(map[string]map[string]struct{}, len(hydrated.ContactDowntimes))
	}

	hostDTDepth := make(map[string]int)
	svcDTDepth := make(map[domain.ServiceKey]int)
	nonStatusAllowed := func(objType domain.ObjectType, hostName, svcDesc string) bool {
		if objType == domain.ObjectService {
			if s, ok := newSvcCfg[domain.ServiceKey{HostName: hostName, Description: svcDesc}]; ok && s.RetainNonStatusInformation != nil && !*s.RetainNonStatusInformation {
				return false
			}
			return true
		}
		if h, ok := newHostCfg[hostName]; ok && h.RetainNonStatusInformation != nil && !*h.RetainNonStatusInformation {
			return false
		}
		return true
	}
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
		if !nonStatusAllowed(dt.ObjectType, dt.HostName, dt.ServiceDesc) {
			continue
		}
		// Compute active window strictly from now instead of trusting stale dt.Active.
		dt.Active = !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		d.downtimes[dt.ID] = dt
		d.noteDowntimesPeakLocked()
		if dt.Active {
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
		if !nonStatusAllowed(ack.ObjectType, ack.HostName, ack.ServiceDesc) {
			continue
		}
		d.putAckLocked(ack)
		if ack.ObjectType == domain.ObjectHost {
			if st, ok := newHosts[ack.HostName]; ok {
				st.Acknowledged = true
				st.AckAuthor = ack.Author
				st.AckComment = ack.Comment
			}
		} else {
			if st, ok := newSvcs[domain.ServiceKey{HostName: ack.HostName, Description: ack.ServiceDesc}]; ok {
				st.Acknowledged = true
				st.AckAuthor = ack.Author
				st.AckComment = ack.Comment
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
		if !nonStatusAllowed(c.ObjectType, c.HostName, c.ServiceDesc) {
			continue
		}
		d.comments[c.ID] = c
	}
	for _, cd := range hydrated.ContactDowntimes {
		if cd.Cancelled {
			continue
		}
		cd.Active = !now.Before(cd.StartTime) && now.Before(cd.EndTime)
		d.putContactDowntimeLocked(cd)
	}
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

func (d *Daemon) reconcileCheckScheduleLocked(slice *domain.RealmConfigSlice, fullHydrate bool, now time.Time) {
	if fullHydrate {
		if d.globalSettings.UseRetainedSchedulingInfo != nil && !*d.globalSettings.UseRetainedSchedulingInfo {
			d.checkQueue = newCheckQueue()
		}
		d.checkQueue = newCheckQueue()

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
		return
	}

	// Reload/rebalance while active: preserve existing NextCheck and keep in-flight checks intact.
	inflightKeys := make(map[checkKey]struct{}, len(d.inflight))
	for _, lease := range d.inflight {
		inflightKeys[makeCheckKey(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc)] = struct{}{}
	}

	for key, item := range d.queuedKeys {
		keep := false
		if item.objectType == domain.ObjectHost {
			if cfg, ok := d.hostCfg[item.hostName]; ok {
				if st, okS := d.hosts[item.hostName]; okS && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
					keep = true
				}
			}
		} else {
			sk := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
			if cfg, ok := d.svcCfg[sk]; ok && cfg.BPRule == "" {
				if st, okS := d.svcs[sk]; okS && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
					keep = true
				}
			}
		}
		if !keep {
			d.removeScheduledItemLocked(key)
		}
	}

	var needSchedule []scheduledItem
	for _, h := range slice.Hosts {
		st := d.hosts[h.Name]
		if !st.ActiveChecksEnabled || h.CheckCommand == "" {
			continue
		}
		key := makeCheckKey(domain.ObjectHost, h.Name, "")
		if existing, ok := d.queuedKeys[key]; ok {
			d.updateItemRealmLocked(existing, h.Realm)
			continue
		}
		if _, flying := inflightKeys[key]; flying {
			continue
		}
		if st.NextCheck != nil && !st.NextCheck.IsZero() {
			due := *st.NextCheck
			d.scheduleItemLocked(domain.ObjectHost, h.Name, "", h.Realm, due, false)
			continue
		}
		needSchedule = append(needSchedule, scheduledItem{objectType: domain.ObjectHost, hostName: h.Name, realm: h.Realm})
	}
	for _, s := range slice.Services {
		if s.BPRule != "" {
			continue
		}
		st := d.svcs[s.Key()]
		if !st.ActiveChecksEnabled || s.CheckCommand == "" {
			continue
		}
		key := makeCheckKey(domain.ObjectService, s.HostName, s.Description)
		if existing, ok := d.queuedKeys[key]; ok {
			d.updateItemRealmLocked(existing, s.Realm)
			continue
		}
		if _, flying := inflightKeys[key]; flying {
			continue
		}
		if st.NextCheck != nil && !st.NextCheck.IsZero() {
			due := *st.NextCheck
			d.scheduleItemLocked(domain.ObjectService, s.HostName, s.Description, s.Realm, due, false)
			continue
		}
		needSchedule = append(needSchedule, scheduledItem{objectType: domain.ObjectService, hostName: s.HostName, svcDesc: s.Description, realm: s.Realm})
	}

	totalNew := len(needSchedule)
	for i, it := range needSchedule {
		var offset time.Duration
		if totalNew > 1 {
			offset = time.Duration(i) * defaultStartupSpread / time.Duration(totalNew)
		}
		due := now.Add(offset)
		d.scheduleItemLocked(it.objectType, it.hostName, it.svcDesc, it.realm, due, false)
		if it.objectType == domain.ObjectHost {
			if st, ok := d.hosts[it.hostName]; ok {
				st.NextCheck = &due
			}
		} else {
			if st, ok := d.svcs[domain.ServiceKey{HostName: it.hostName, Description: it.svcDesc}]; ok {
				st.NextCheck = &due
			}
		}
	}
	d.shrinkLocked()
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
	ps := d.programStatusLocked()
	flapEn := ps.EnableFlapDetection
	ehEn := ps.EnableEventHandlers
	notifEn := ps.EnableNotifications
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
		EnableFlapDetection:        &flapEn,
		EnableEventHandlers:        &ehEn,
		EnableNotifications:        &notifEn,
		PassiveHostChecksAreSoft:   ps.PassiveHostChecksAreSoft,
		TranslatePassiveHostChecks: ps.TranslatePassiveHostChecks,
		SoftStateDependencies:      d.globalSettings.SoftStateDependencies,
		ServiceParents:             d.serviceParents,
	}
}

func applyRetainedHostFieldsWithMask(dst, src *domain.HostStatus, mask int) {
	prevNotif, prevActive, prevPassive, prevEH := dst.NotificationsEnabled, dst.ActiveChecksEnabled, dst.PassiveChecksEnabled, dst.EventHandlerEnabled
	applyRetainedHostFields(dst, src)
	if mask == 0 {
		return
	}
	if mask&retainMaskNotificationsEnabled != 0 {
		dst.NotificationsEnabled = prevNotif
	}
	if mask&retainMaskActiveChecksEnabled != 0 {
		dst.ActiveChecksEnabled = prevActive
	}
	if mask&retainMaskPassiveChecksEnabled != 0 {
		dst.PassiveChecksEnabled = prevPassive
	}
	if mask&retainMaskEventHandlerEnabled != 0 {
		dst.EventHandlerEnabled = prevEH
	}
}

func applyRetainedServiceFieldsWithMask(dst, src *domain.ServiceStatus, mask int) {
	prevNotif, prevActive, prevPassive, prevEH := dst.NotificationsEnabled, dst.ActiveChecksEnabled, dst.PassiveChecksEnabled, dst.EventHandlerEnabled
	applyRetainedServiceFields(dst, src)
	if mask == 0 {
		return
	}
	if mask&retainMaskNotificationsEnabled != 0 {
		dst.NotificationsEnabled = prevNotif
	}
	if mask&retainMaskActiveChecksEnabled != 0 {
		dst.ActiveChecksEnabled = prevActive
	}
	if mask&retainMaskPassiveChecksEnabled != 0 {
		dst.PassiveChecksEnabled = prevPassive
	}
	if mask&retainMaskEventHandlerEnabled != 0 {
		dst.EventHandlerEnabled = prevEH
	}
}
