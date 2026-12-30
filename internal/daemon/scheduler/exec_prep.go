// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/trigger"
)

func (d *Daemon) updateDirtyGraphHostLocked(name string, h *domain.HostStatus) {
	if h == nil {
		delete(d.dirtyGraphHosts, name)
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
}

func (d *Daemon) updateDirtyGraphSvcLocked(key domain.ServiceKey, s *domain.ServiceStatus) {
	if s == nil {
		delete(d.dirtyGraphSvcs, key)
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
	affected, promoted := d.analyzeImpactLocked(changed, fx.now)

	keys := make([]checkKey, 0, len(fx.outcomes)+len(affected))
	for i := range fx.outcomes {
		d.notifyOutcomeLocked(fx.outcomes[i].key, fx.outcomes[i].outcome, fx)
		keys = append(keys, fx.outcomes[i].key)
	}
	for _, key := range promoted {
		if !slices.Contains(keys, key) {
			d.notifyOutcomeLocked(key, fsm.CheckOutcome{Now: fx.now, HardChange: true}, fx)
		}
	}
	d.publishStatusesLocked(append(keys, affected...), fx)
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
// announced now that nothing else explains it.
func (d *Daemon) analyzeImpactLocked(changed []checkKey, now time.Time) (affected, promoted []checkKey) {
	if len(changed) == 0 || d.depGraph == nil {
		return nil, nil
	}
	suppressed := make(map[checkKey]bool)
	note := func(key checkKey) {
		if st, ok := d.statusLocked(key); ok && st.impactOnly {
			suppressed[key] = true
		}
	}
	for name := range d.dirtyGraphHosts {
		note(hostCheckKey(name))
	}
	for k := range d.dirtyGraphSvcs {
		note(serviceCheckKey(k))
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
	res := graph.AnalyzeAffected(d.depGraph, d.hosts, d.svcs, d.periods, now, hosts, svcs, d.dirtyGraphHosts, d.dirtyGraphSvcs)
	for _, name := range res.ChangedHosts {
		affected = append(affected, hostCheckKey(name))
	}
	for _, k := range res.ChangedServices {
		affected = append(affected, serviceCheckKey(k))
	}
	for _, key := range affected {
		d.updateDirtyGraphLocked(key)
		st, ok := d.statusLocked(key)
		if !ok {
			continue
		}
		d.countStateLocked(key, &st)
		if suppressed[key] && st.rootProblem && !st.soft && *st.notificationNumber == 0 {
			promoted = append(promoted, key)
		}
	}
	return affected, promoted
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
	if outcome.EventHandlerDue {
		d.runEventHandlersLocked(key, cfg.handlerCommand, fx)
	}
	changed := st.code != before || outcome.StateChanged
	fx.outcomes = append(fx.outcomes, pendingOutcome{key: key, outcome: outcome, stateChanged: changed})
	if changed {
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
	if res.TimedOut && !key.isHost() {
		if state, ok := domain.ServiceStateFromOption(d.globalSettings.ServiceCheckTimeoutState); ok {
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

	d.evaluateResultLocked(key, &cfg, &res, pre, fx)
	*st.activeModulations = mergeUniqueStrings(checkMods, *st.activeModulations)
	*st.checkType = 0
	if res.Passive {
		*st.checkType = 1
	}
	d.obsessLocked(key, &cfg, fx)

	st, _ = d.statusLocked(key)
	if st.problem && !key.isHost() && !cfg.businessRule {
		d.scheduleOnDemandHostCheckLocked(key.hostName, fx.now)
	}
	if len(res.Perfdata) > 0 && d.program.PerformanceData && (cfg.processPerfdata == nil || *cfg.processPerfdata) {
		appendPerfdataPending(&fx.pending, key.hostName, key.svcDesc, res.Perfdata, res.CheckTime)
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

// markDirtyBPsLocked has the business rules that depend on an object evaluated again.
func (d *Daemon) markDirtyBPsLocked(key checkKey, fx *effects) {
	for _, k := range d.bpByDep[bprule.NodeID{HostName: key.hostName, ServiceDesc: key.svcDesc}] {
		fx.markBP(k)
	}
}

func (d *Daemon) markAllBPsLocked(fx *effects) {
	for k := range d.bpCompiled {
		fx.markBP(k)
	}
}

// evaluateBPRuleLocked gives a service the state of its business rule.
func (d *Daemon) evaluateBPRuleLocked(k domain.ServiceKey, lookup bprule.StateLookup, fx *effects) {
	compiled := d.bpCompiled[k]
	st := d.svcs[k]
	if compiled == nil || st == nil {
		return
	}
	if st.State == domain.ServicePending && d.hasPendingDepLocked(compiled.Dependencies) {
		return
	}
	eval := compiled.Evaluate(lookup)
	if st.State == eval.State && st.BPExplanation == eval.Explanation && st.StateType == domain.StateHard {
		return
	}
	raw, metrics := d.buildBPPerfdataLocked(compiled.Dependencies)
	key := serviceCheckKey(k)
	cfg, _ := d.configLocked(key)
	st.BPExplanation = eval.Explanation
	d.evaluateResultLocked(key, &cfg, &domain.CheckResult{
		ObjectType:  domain.ObjectService,
		HostName:    k.HostName,
		ServiceDesc: k.Description,
		ExitCode:    int(eval.State),
		Output:      fmt.Sprintf("BP %s - %s", eval.State.String(), eval.Explanation),
		Perfdata:    metrics,
		PerfdataRaw: raw,
		CheckTime:   fx.now,
		Passive:     true,
	}, nil, fx)
}

// evaluateDirtyBPRulesLocked evaluates the marked business rules, then those that depend on the
// ones whose state changed.
func (d *Daemon) evaluateDirtyBPRulesLocked(fx *effects) {
	if len(fx.dirtyBPs) == 0 {
		return
	}
	defer func() { fx.dirtyBPs = nil }()
	lookup := d.stateLookupLocked()
	if !d.bpCyclic {
		// Each rule comes after those it depends on.
		for _, k := range d.bpOrder {
			if _, ok := fx.dirtyBPs[k]; ok {
				d.evaluateBPRuleLocked(k, lookup, fx)
			}
		}
		return
	}
	for range 3 {
		round := slices.SortedFunc(maps.Keys(fx.dirtyBPs), func(a, b domain.ServiceKey) int {
			return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
		})
		fx.dirtyBPs = nil
		for _, k := range round {
			d.evaluateBPRuleLocked(k, lookup, fx)
		}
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

// buildBPPerfdataLocked counts the objects of a business rule by state.
func (d *Daemon) buildBPPerfdataLocked(deps []bprule.NodeID) (string, []domain.PerfMetric) {
	if len(deps) == 0 {
		return "", nil
	}
	metrics := []domain.PerfMetric{{Label: "ok"}, {Label: "warn"}, {Label: "crit"}, {Label: "unk"}}
	for _, dep := range deps {
		state := domain.ServiceUnknown
		if dep.IsService() {
			if s := d.svcs[domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDesc}]; s != nil && s.State != domain.ServicePending {
				state = s.State
			}
		} else if h := d.hosts[dep.HostName]; h != nil && h.State != domain.HostPending {
			state = domain.ServiceOK
			if h.State.IsProblem() {
				state = domain.ServiceCritical
			}
		}
		metrics[int(state)].Value++
	}
	raw := make([]string, len(metrics))
	for i, m := range metrics {
		raw[i] = fmt.Sprintf("%s=%d", m.Label, int(m.Value))
	}
	return strings.Join(raw, " "), metrics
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
	affected, _ := d.analyzeImpactLocked(changed, fx.now)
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

type lockedOnDemandLookup struct {
	d *Daemon
}

func (l lockedOnDemandLookup) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	st := l.d.materializedHostCopyLocked(l.d.hosts[name], true, true)
	if h, ok := l.d.hostCfg[name]; ok {
		return &h, st
	}
	return nil, st
}

func (l lockedOnDemandLookup) LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus) {
	key := domain.ServiceKey{HostName: host, Description: desc}
	st := l.d.materializedSvcCopyLocked(l.d.svcs[key], true, true)
	if s, ok := l.d.svcCfg[key]; ok {
		return &s, st
	}
	return nil, st
}

func (l lockedOnDemandLookup) LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus) {
	hg, ok := l.d.hostGroups[name]
	if !ok {
		return nil, nil
	}
	statuses := make([]*domain.HostStatus, 0, len(hg.Members))
	for _, m := range hg.Members {
		if st := l.d.hosts[m]; st != nil {
			statuses = append(statuses, st)
		}
	}
	return &hg, statuses
}

func (l lockedOnDemandLookup) LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus) {
	sg, ok := l.d.svcGroups[name]
	if !ok {
		return nil, nil
	}
	statuses := make([]*domain.ServiceStatus, 0, len(sg.Members))
	for _, m := range sg.Members {
		if st := l.d.svcs[m]; st != nil {
			statuses = append(statuses, st)
		}
	}
	return &sg, statuses
}

func (l lockedOnDemandLookup) GetSummary() *macro.SummaryStats {
	return l.d.summaryStatsLocked()
}

func commandOutputNeeds(cmdLine string) (needHostOut, needHostLong, needSvcOut, needSvcLong bool) {
	if !strings.ContainsRune(cmdLine, '$') {
		return false, false, false, false
	}
	upper := strings.ToUpper(cmdLine)
	if !strings.Contains(upper, "OUTPUT") {
		return false, false, false, false
	}
	needHostOut = strings.Contains(upper, "$HOSTOUTPUT$") || strings.Contains(upper, "$HOSTOUTPUT:")
	needHostLong = strings.Contains(upper, "$LONGHOSTOUTPUT$") || strings.Contains(upper, "$LONGHOSTOUTPUT:")
	needSvcOut = strings.Contains(upper, "$SERVICEOUTPUT$") || strings.Contains(upper, "$SERVICEOUTPUT:")
	needSvcLong = strings.Contains(upper, "$LONGSERVICEOUTPUT$") || strings.Contains(upper, "$LONGSERVICEOUTPUT:")
	if !needHostOut && !needHostLong && !needSvcOut && !needSvcLong {
		// Unknown macro containing OUTPUT: materialize conservatively.
		return true, true, true, true
	}
	return needHostOut, needHostLong, needSvcOut, needSvcLong
}

func formatCommandLineFromArgs(args []string) string {
	return strings.Join(args, " ")
}

// resolveCommandStrictLocked resolves macros and tokenizes argv strictly.
// When macro.ResolveArgs fails, it fails closed (returns resolveErr != nil) rather
// than falling back to unsafe CommandLine re-splitting.
func (d *Daemon) resolveCommandStrictLocked(
	spec string,
	host *domain.Host,
	hostSt *domain.HostStatus,
	svc *domain.Service,
	svcSt *domain.ServiceStatus,
	contactName, notifType, notifComment, notifAuthor string,
	now time.Time,
) (cmdLine string, cmdArgs []string, found bool, resolveErr error) {
	cmdName, args := macro.SplitCommandCall(spec)
	cmd, ok := d.commands[cmdName]
	if !ok {
		return "", nil, false, nil
	}
	var contact *domain.Contact
	if contactName != "" {
		if c, exists := d.contacts[contactName]; exists {
			contact = &c
		}
	}
	cc := d.compiledCmds[cmdName]
	var needHOut, needHLong, needSOut, needSLong bool
	if cc != nil {
		needs := cc.OutputNeeds()
		needHOut, needHLong, needSOut, needSLong = needs.HostOutput, needs.HostLongOutput, needs.ServiceOutput, needs.ServiceLongOutput
	} else {
		needHOut, needHLong, needSOut, needSLong = commandOutputNeeds(cmd.CommandLine)
	}
	matHost := d.materializedHostCopyLocked(hostSt, needHOut, needHLong)
	matSvc := d.materializedSvcCopyLocked(svcSt, needSOut, needSLong)
	if illegal := d.globalSettings.IllegalMacroOutputChars; illegal != "" {
		if matHost != nil {
			cp := *matHost
			cp.Output = macro.StripIllegalChars(cp.Output, illegal)
			cp.LongOutput = macro.StripIllegalChars(cp.LongOutput, illegal)
			matHost = &cp
		}
		if matSvc != nil {
			cp := *matSvc
			cp.Output = macro.StripIllegalChars(cp.Output, illegal)
			cp.LongOutput = macro.StripIllegalChars(cp.LongOutput, illegal)
			matSvc = &cp
		}
	}
	var ackAuthorName, ackAuthorAlias, notifAuthorName, notifAuthorAlias string
	if hostSt != nil && hostSt.AckAuthor != "" {
		ackAuthorName = hostSt.AckAuthor
		if ac, okA := d.contacts[hostSt.AckAuthor]; okA {
			ackAuthorAlias = ac.Alias
		}
	} else if svcSt != nil && svcSt.AckAuthor != "" {
		ackAuthorName = svcSt.AckAuthor
		if ac, okA := d.contacts[svcSt.AckAuthor]; okA {
			ackAuthorAlias = ac.Alias
		}
	}
	if notifAuthor != "" {
		notifAuthorName = notifAuthor
		if nc, okN := d.contacts[notifAuthor]; okN {
			notifAuthorAlias = nc.Alias
		}
	}
	gsCopy := d.globalSettings
	mctx := macro.Context{
		Host:                    host,
		HostStatus:              matHost,
		Service:                 svc,
		ServiceStatus:           matSvc,
		Contact:                 contact,
		OnDemand:                lockedOnDemandLookup{d: d},
		GlobalSettings:          &gsCopy,
		TimePeriods:             d.periods,
		Location:                d.location,
		DateFormat:              gsCopy.DateFormat,
		KeepUnknownMacros:       gsCopy.KeepUnknownMacros,
		ProgramStartTime:        d.startedAt,
		EventStartTime:          d.activatedAt,
		NotificationType:        notifType,
		NotificationComment:     d.sanitizeMacroOutputLocked(notifComment),
		NotificationAuthor:      notifAuthor,
		NotificationAuthorName:  notifAuthorName,
		NotificationAuthorAlias: notifAuthorAlias,
		AckAuthorName:           ackAuthorName,
		AckAuthorAlias:          ackAuthorAlias,
		Args:                    args,
		UserMacros:              d.userMacros,
		Now:                     now,
	}
	if cc != nil {
		cmdArgs = cc.ResolveArgs(&mctx)
	} else {
		var err error
		cmdArgs, err = macro.ResolveArgs(cmd.CommandLine, mctx)
		if err != nil {
			d.statErrors.Add(1)
			return "", nil, true, err
		}
	}
	cmdLine = formatCommandLineFromArgs(cmdArgs)
	return cmdLine, cmdArgs, true, nil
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
	cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(spec, host, hostSt, svc, svcSt, contactName, notifType, notifComment, notifAuthor, now)
	if !found || err != nil {
		return "", nil, false
	}
	return cmdLine, cmdArgs, true
}
