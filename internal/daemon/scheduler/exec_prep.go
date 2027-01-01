// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/perfdata"
	"github.com/cepalle/fushinban/internal/trigger"
)

func (d *Daemon) updateDirtyGraphHostLocked(name string, h *domain.HostStatus) {
	hk := hostCheckKey(name)
	if h == nil {
		delete(d.dirtyGraphHosts, name)
		delete(d.suppressedNodes, hk)
		return
	}
	if h.State.IsProblem() || h.IsProblem || h.IsImpact || len(h.SourceProblems) > 0 ||
		len(h.Impacts) > 0 || h.EffectiveBusinessImpact != h.BusinessImpact {
		if d.dirtyGraphHosts == nil {
			d.dirtyGraphHosts = make(map[string]struct{}, 8)
		}
		d.dirtyGraphHosts[name] = struct{}{}
	} else {
		delete(d.dirtyGraphHosts, name)
	}
	if h.IsImpact && !h.IsProblem {
		if d.suppressedNodes == nil {
			d.suppressedNodes = make(map[checkKey]struct{}, 8)
		}
		d.suppressedNodes[hk] = struct{}{}
	} else {
		delete(d.suppressedNodes, hk)
	}
}

func (d *Daemon) updateDirtyGraphSvcLocked(key domain.ServiceKey, s *domain.ServiceStatus) {
	sk := serviceCheckKey(key)
	if s == nil {
		delete(d.dirtyGraphSvcs, key)
		delete(d.suppressedNodes, sk)
		return
	}
	if s.State.IsProblem() || s.IsProblem || s.IsImpact || len(s.SourceProblems) > 0 ||
		len(s.Impacts) > 0 || s.EffectiveBusinessImpact != s.BusinessImpact {
		if d.dirtyGraphSvcs == nil {
			d.dirtyGraphSvcs = make(map[domain.ServiceKey]struct{}, 16)
		}
		d.dirtyGraphSvcs[key] = struct{}{}
	} else {
		delete(d.dirtyGraphSvcs, key)
	}
	if s.IsImpact && !s.IsProblem {
		if d.suppressedNodes == nil {
			d.suppressedNodes = make(map[checkKey]struct{}, 16)
		}
		d.suppressedNodes[sk] = struct{}{}
	} else {
		delete(d.suppressedNodes, sk)
	}
}

func (d *Daemon) updateDirtyGraphLocked(key checkKey) {
	if key.isHost() {
		d.updateDirtyGraphHostLocked(key.hostName, d.hosts[key.hostName])
	} else {
		d.updateDirtyGraphSvcLocked(key.service(), d.svcs[key.service()])
	}
}

// finalizeCheckPipelineLocked executes Steps 2 and 3 of the 3-step pipeline:
//   - Step 2: graph.AnalyzeAffected
//   - Step 3: fsm.EvaluateHostNotifications / fsm.EvaluateServiceNotifications
//     (including deferred notifications for graph-promoted hosts/services that transitioned
//     from suppressed IsImpact=true to root-cause IsProblem=true while HARD with NotificationNumber==0)
//
// and emits the final post-graph/post-notification BrokHostStatus / BrokServiceStatus snapshots.
func (d *Daemon) finalizeCheckPipelineLocked(fx *effects) {
	if len(fx.outcomes) == 0 {
		return
	}
	var changed []checkKey
	for i := range fx.outcomes {
		if fx.outcomes[i].stateChanged {
			changed = append(changed, fx.outcomes[i].key)
		}
	}
	affected, promoted := d.analyzeImpactLocked(changed, fx)
	for _, host := range d.releasePendingParentHeldLocked(fx.now) {
		key := hostCheckKey(host)
		if !slices.Contains(promoted, key) {
			promoted = append(promoted, key)
		}
	}

	keys := make([]checkKey, 0, len(fx.outcomes)+len(affected)+len(promoted))
	for i := range fx.outcomes {
		d.notifyOutcomeLocked(fx.outcomes[i].key, fx.outcomes[i].outcome, fx)
		keys = append(keys, fx.outcomes[i].key)
	}
	for _, key := range promoted {
		if !slices.Contains(keys, key) {
			d.notifyOutcomeLocked(key, fsm.CheckOutcome{Now: fx.now, HardChange: true}, fx)
			keys = append(keys, key)
		}
	}
	d.publishStatusesLocked(append(keys, affected...), fx)
}

func (d *Daemon) hasPendingActiveParentLocked(hostName string, now time.Time) bool {
	if !d.opts.SuppressImpactAlerts || !d.program.ExecuteHostChecks {
		return false
	}
	return hasPendingActiveParent(hostName, d.hostCfg, d.hosts, func(period string) bool {
		return d.periods == nil || d.periods.IsActive(period, now)
	})
}

// releasePendingParentHeldLocked checks hosts whose first PROBLEM notification was held
// while an active parent was still PENDING. Once parents resolve, hosts that turned out to
// be genuine root problems (not UNREACHABLE impacts) are returned for immediate notification.
func (d *Daemon) releasePendingParentHeldLocked(now time.Time) []string {
	if len(d.pendingParentHeld) == 0 {
		return nil
	}
	var ready []string
	for host := range d.pendingParentHeld {
		st, ok := d.hosts[host]
		if !ok || st == nil || !st.State.IsProblem() || st.StateType != domain.StateHard || st.IsImpact || st.NotificationNumber > 0 {
			delete(d.pendingParentHeld, host)
			continue
		}
		if d.hasPendingActiveParentLocked(host, now) {
			continue
		}
		delete(d.pendingParentHeld, host)
		if st.IsProblem {
			ready = append(ready, host)
		}
	}
	slices.Sort(ready)
	return ready
}

// publishStatusesLocked publishes the status of each object once.
func (d *Daemon) publishStatusesLocked(keys []checkKey, fx *effects) {
	if len(keys) == 1 {
		d.publishStatusLocked(keys[0], fx)
		return
	}
	done := make(map[checkKey]struct{}, len(keys))
	for _, key := range keys {
		if _, ok := done[key]; !ok {
			done[key] = struct{}{}
			d.publishStatusLocked(key, fx)
		}
	}
}

// analyzeImpactLocked works out again which problems are consequences of others, after objects
// changed. It returns the other objects affected and, among them, those whose problem has to be
// announced now that nothing else explains it. Hosts that went from DOWN to UNREACHABLE, or back,
// without a check of their own are logged here.
func (d *Daemon) analyzeImpactLocked(changed []checkKey, fx *effects) (affected, promoted []checkKey) {
	if len(changed) == 0 || d.depGraph == nil {
		return nil, nil
	}

	var hosts []string
	var svcs []domain.ServiceKey
	for _, key := range changed {
		d.updateDirtyGraphLocked(key)
		if key.isHost() {
			hosts = append(hosts, key.hostName)
		} else {
			svcs = append(svcs, key.service())
		}
	}
	res := graph.AnalyzeAffected(d.depGraph, d.hosts, d.svcs, d.periods, fx.now, hosts, svcs, d.dirtyGraphHosts, d.dirtyGraphSvcs)
	for _, name := range res.ReachabilityChanged {
		d.logReachabilityLocked(hostCheckKey(name), fx)
	}
	for _, name := range res.ChangedHosts {
		affected = append(affected, hostCheckKey(name))
	}
	for _, k := range res.ChangedServices {
		affected = append(affected, serviceCheckKey(k))
	}
	for _, key := range affected {
		_, wasSuppressed := d.suppressedNodes[key]
		d.updateDirtyGraphLocked(key)
		st, ok := d.statusLocked(key)
		if !ok {
			continue
		}
		d.countStateLocked(key, &st)
		if wasSuppressed && st.rootProblem && !st.soft && *st.notificationNumber == 0 {
			promoted = append(promoted, key)
		}
	}
	return affected, promoted
}

// logReachabilityLocked logs that the state of a host changed because of its parents.
func (d *Daemon) logReachabilityLocked(key checkKey, fx *effects) {
	h := d.hosts[key.hostName]
	if h == nil {
		return
	}
	fx.publish(domain.BrokStateHistory, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost,
		HostName:   key.hostName,
		State:      h.State.String(),
		StateType:  h.StateType,
		Attempt:    h.Attempt,
		Output:     d.outputLocked(key),
		OccurredAt: fx.now,
	})
}

// evaluateResultLocked runs the state machine of an object on a result, then draws what follows
// from the change of state itself: numbers, end of acknowledgements, history, event handlers.
// Dependencies and notifications come later, in settleLocked. cfg may differ from the
// configuration of the object for this result only.
func (d *Daemon) evaluateResultLocked(key checkKey, cfg *objectConfig, res *domain.CheckResult, pre *precomputedResult, fx *effects) {
	st, _ := d.statusLocked(key)
	before := st.code
	if len(cfg.stalkingOptions) > 0 && *st.output == "" {
		*st.output = d.outputLocked(key)
	}
	ctx := d.buildFSMEvalContextLocked(fx.now, d.resolveResultModsLocked(cfg.resultModulations), d.resolveBIModsLocked(cfg.biModulations))
	ctx.AckSticky = *st.acknowledged && d.hasStickyAckLocked(key)
	if cfg.businessRule {
		// The rule waited for its own objects to be certain.
		ctx.Certain, ctx.TranslatePassiveHostChecks = true, false
	}
	var outcome fsm.CheckOutcome
	if key.isHost() {
		h := d.hostCfg[key.hostName]
		h.MaxCheckAttempts, h.BusinessImpact = cfg.maxAttempts, cfg.businessImpact
		outcome = fsm.ApplyHostCheck(st.host, h, *res, ctx)
		d.storeHostOutputsLocked(key.hostName, st.host, pre, false)
	} else {
		s := d.svcCfg[key.service()]
		s.MaxCheckAttempts, s.BusinessImpact = cfg.maxAttempts, cfg.businessImpact
		outcome = fsm.ApplyServiceCheck(st.svc, s, *res, ctx)
		d.storeSvcOutputsLocked(key.service(), st.svc, pre, false)
	}

	st, _ = d.statusLocked(key)
	if st.code != before {
		d.numberEventLocked(&st, before, fx.now)
		d.endNotificationDelayLocked(key, fx)
		d.countStateLocked(key, &st)
	}
	switch {
	case outcome.ClearAck:
		d.endAcksLocked(key, st, fx)
	case outcome.ClearNonStickyAck:
		d.dropNonStickyAcksLocked(key, st, fx)
	}
	if outcome.HistoryEntry != nil {
		fx.publish(domain.BrokStateHistory, *outcome.HistoryEntry)
	}
	if outcome.EventHandlerDue && (!*st.inDowntime || !isOn(d.globalSettings.NoEventHandlersDuringDowntimes)) {
		if n := outcome.SoftRecovery; n > 0 {
			stateType, attempt := st.stateAttempt()
			was, wasAttempt := *stateType, *attempt
			*stateType, *attempt = domain.StateSoft, n
			d.runEventHandlersLocked(key, cfg, fx)
			*stateType, *attempt = was, wasAttempt
		} else {
			d.runEventHandlersLocked(key, cfg, fx)
		}
	}
	d.snapshotLocked(key, cfg, &st, fx)
	changed := st.code != before || outcome.StateChanged
	fx.outcomes = append(fx.outcomes, pendingOutcome{key: key, outcome: outcome, stateChanged: changed})
	if changed || outcome.HardChange {
		d.markDirtyBPsLocked(key, fx)
	}
}

// numberEventLocked numbers a change of state, and the problem it begins or ends.
func (d *Daemon) numberEventLocked(st *liveStatus, before int, now time.Time) {
	if st.host != nil {
		st.host.LastState = domain.HostState(before)
	} else {
		st.svc.LastState = domain.ServiceState(before)
	}
	if *st.eventID > 0 {
		*st.lastEventID = *st.eventID
	}
	*st.eventID = d.ids.next(now)
	switch {
	case st.problem && *st.problemID == 0:
		*st.problemID = d.ids.next(now)
	case !st.problem && *st.problemID > 0:
		*st.lastProblemID, *st.problemID = *st.problemID, 0
	}
}

// applyCheckResultLocked takes the result of a check. It reports whether the object is known.
func (d *Daemon) applyCheckResultLocked(res domain.CheckResult, pre *precomputedResult, checkMods []string, fx *effects) bool {
	key := makeCheckKey(res.ObjectType, res.HostName, res.ServiceDesc)
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS {
		return false
	}
	if res.TimedOut {
		if code := d.globalSettings.TimeoutExitStatus; code != nil {
			res.ExitCode = *code
		}
		if state, ok := domain.ServiceStateFromOption(d.globalSettings.ServiceCheckTimeoutState); ok && !key.isHost() {
			res.ExitCode = int(state)
		}
	}
	if len(res.Perfdata) == 0 && strings.TrimSpace(res.PerfdataRaw) != "" {
		if parsed, err := perfdata.Parse(res.PerfdataRaw); err == nil {
			res.Perfdata = parsed
		}
	}
	if cm, ok := d.activeCheckModulationLocked(cfg.checkModulations, fx.now); ok && cm.MaxCheckAttempts > 0 {
		cfg.maxAttempts = cm.MaxCheckAttempts
	}
	d.runTriggersLocked(key, &cfg, &res)

	// Event handlers and notifications may tell where the result comes from.
	*st.checkType = 0
	source := res.PollerName
	if res.Passive {
		*st.checkType, source = 1, ""
	}
	if *st.checkSource != source {
		*st.checkSource = strings.Clone(source)
	}
	wasProblem := st.problem
	d.evaluateResultLocked(key, &cfg, &res, pre, fx)
	*st.activeModulations = mergeUniqueStrings(checkMods, *st.activeModulations)
	d.obsessLocked(key, &cfg, fx)

	st, _ = d.statusLocked(key)
	d.checkRelatedLocked(key, &cfg, &st, wasProblem, fx.now)
	if d.program.PerformanceData && (cfg.processPerfdata == nil || *cfg.processPerfdata) {
		if len(res.Perfdata) > 0 {
			appendPerfdataPending(&fx.pending, key.hostName, key.svcDesc, res.Perfdata, res.CheckTime)
		}
		d.exportPerfdataLocked(key, &cfg, st.perfdata(), fx)
	}
	if !res.Passive && *st.activeChecks && cfg.command != "" {
		d.scheduleLocked(key, cfg.route, fx.now.Add(d.checkIntervalLocked(&cfg, &st, fx.now)), false)
	}
	return true
}

func (d *Daemon) runTriggersLocked(key checkKey, cfg *objectConfig, res *domain.CheckResult) {
	triggers := d.resolveCompiledTriggersLocked(cfg.triggers)
	if len(triggers) == 0 {
		return
	}
	out := trigger.EvaluateCompiled(triggers, trigger.EvalInput{
		ObjectType:     key.objectType,
		HostName:       key.hostName,
		ServiceDesc:    key.svcDesc,
		ExitCode:       res.ExitCode,
		Output:         res.Output,
		Perfdata:       res.Perfdata,
		PerfdataRaw:    res.PerfdataRaw,
		BusinessImpact: cfg.businessImpact,
	})
	if len(out.MatchedTriggers) == 0 {
		return
	}
	res.ExitCode, res.Output, res.Perfdata, res.PerfdataRaw = out.ExitCode, out.Output, out.Perfdata, out.PerfdataRaw
	cfg.businessImpact = out.BusinessImpact.Clamp()
}

// activeCheckModulationLocked returns the first check modulation in force.
func (d *Daemon) activeCheckModulationLocked(names []string, now time.Time) (domain.CheckModulation, bool) {
	for _, name := range names {
		if cm, ok := d.checkMods[name]; ok && d.periods.IsActive(cm.CheckPeriod, now) {
			return cm, true
		}
	}
	return domain.CheckModulation{}, false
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
			maps.Copy(merged, base)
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

func (d *Daemon) activeBIModulationLocked(baseBI domain.BusinessImpact, modNames []string, now time.Time) (domain.BusinessImpact, string) {
	if len(modNames) == 0 || d.periods == nil {
		return baseBI, ""
	}
	for _, name := range modNames {
		m, ok := d.biMods[name]
		if !ok {
			continue
		}
		if d.periods.IsActive(m.ModulationPeriod, now) {
			return m.BusinessImpact.Clamp(), m.Name
		}
	}
	return baseBI, ""
}

func (d *Daemon) updateActiveBIModNameLocked(existing []string, modNames []string, activeName string) ([]string, bool) {
	isBIMod := make(map[string]bool, len(modNames))
	for _, name := range modNames {
		isBIMod[name] = true
	}
	next := make([]string, 0, len(existing)+1)
	for _, cur := range existing {
		if !isBIMod[cur] {
			next = append(next, cur)
		}
	}
	if activeName != "" {
		next = appendUniqueString(next, activeName)
	}
	if len(next) == len(existing) {
		same := true
		for i := range next {
			if next[i] != existing[i] {
				same = false
				break
			}
		}
		if same {
			return existing, false
		}
	}
	return next, true
}

// refreshBIModulationsLocked re-evaluates active BusinessImpactModulations at timeperiod
// minute boundaries for objects that configure BIModulations, propagating EffectiveBusinessImpact
// through the dependency graph without waiting for the next check execution.
func (d *Daemon) refreshBIModulationsLocked(fx *effects) {
	minute := fx.now.Unix() / 60
	if minute == d.lastBIModMinute || (len(d.biModHosts) == 0 && len(d.biModSvcs) == 0) {
		return
	}
	d.lastBIModMinute = minute
	var changed []checkKey
	for _, name := range d.biModHosts {
		if cfg, st := d.hostCfg[name], d.hosts[name]; st != nil &&
			d.applyBIModulationLocked(cfg.BusinessImpact, cfg.BIModulations, &st.BusinessImpact, &st.ActiveModulations, fx.now) {
			if len(st.Impacts) == 0 {
				st.EffectiveBusinessImpact = st.BusinessImpact
			}
			changed = append(changed, hostCheckKey(name))
		}
	}
	for _, k := range d.biModSvcs {
		if cfg, st := d.svcCfg[k], d.svcs[k]; st != nil &&
			d.applyBIModulationLocked(cfg.BusinessImpact, cfg.BIModulations, &st.BusinessImpact, &st.ActiveModulations, fx.now) {
			if len(st.Impacts) == 0 {
				st.EffectiveBusinessImpact = st.BusinessImpact
			}
			changed = append(changed, serviceCheckKey(k))
		}
	}
	affected, _ := d.analyzeImpactLocked(changed, fx)
	d.publishStatusesLocked(append(changed, affected...), fx)
}

// applyBIModulationLocked updates the business impact of a status, and the names of the
// modulations in force. It reports whether something changed.
func (d *Daemon) applyBIModulationLocked(configured domain.BusinessImpact, names []string, impact *domain.BusinessImpact, active *[]string, now time.Time) bool {
	want, name := d.activeBIModulationLocked(configured, names, now)
	mods, modsChanged := d.updateActiveBIModNameLocked(*active, names, name)
	if want == *impact && !modsChanged {
		return false
	}
	*impact, *active = want, mods
	return true
}
