// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/trigger"
)

type pendingOutcome struct {
	objectType   domain.ObjectType
	hostName     string
	serviceDesc  string
	outcome      fsm.CheckOutcome
	stateChanged bool
}

func (d *Daemon) hasStickyAckLocked(obj domain.ObjectType, hostName, svcDesc string) bool {
	for id := range d.acksByObj[makeCheckKey(obj, hostName, svcDesc)] {
		if a, ok := d.acks[id]; ok && a.Active && a.Sticky {
			return true
		}
	}
	return false
}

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

// finalizeCheckPipelineLocked executes Steps 2 and 3 of the 3-step pipeline:
//   - Step 2: graph.AnalyzeAffected (falling back to graph.AnalyzeAt if needed)
//   - Step 3: fsm.EvaluateHostNotifications / fsm.EvaluateServiceNotifications
//     (including deferred notifications for graph-promoted hosts/services that transitioned
//     from suppressed IsImpact=true to root-cause IsProblem=true while HARD with NotificationNumber==0)
//
// and emits the final post-graph/post-notification BrokHostStatus / BrokServiceStatus snapshots.
func (d *Daemon) finalizeCheckPipelineLocked(
	anyStateChanged bool,
	outcomes []pendingOutcome,
	now time.Time,
	pending *[]pendingBrok,
	raised *[]*queuedAlert,
) {
	var (
		graphRes       graph.AnalysisResult
		wasImpactHosts map[string]bool
		wasImpactSvcs  map[domain.ServiceKey]bool
	)
	if anyStateChanged && d.depGraph != nil {
		// Snapshot objects currently suppressed as impacts before graph.AnalyzeAffected
		// so we detect IsImpact -> IsProblem promotion when an upstream parent recovers.
		for hName := range d.dirtyGraphHosts {
			if h := d.hosts[hName]; h != nil && h.IsImpact && !h.IsProblem {
				if wasImpactHosts == nil {
					wasImpactHosts = make(map[string]bool, len(d.dirtyGraphHosts))
				}
				wasImpactHosts[hName] = true
			}
		}
		for sk := range d.dirtyGraphSvcs {
			if s := d.svcs[sk]; s != nil && s.IsImpact && !s.IsProblem {
				if wasImpactSvcs == nil {
					wasImpactSvcs = make(map[domain.ServiceKey]bool, len(d.dirtyGraphSvcs))
				}
				wasImpactSvcs[sk] = true
			}
		}

		var changedHosts []string
		var changedSvcs []domain.ServiceKey
		for _, po := range outcomes {
			if !po.stateChanged {
				continue
			}
			if po.objectType == domain.ObjectHost {
				changedHosts = append(changedHosts, po.hostName)
				d.updateDirtyGraphHostLocked(po.hostName, d.hosts[po.hostName])
			} else {
				k := domain.ServiceKey{HostName: po.hostName, Description: po.serviceDesc}
				changedSvcs = append(changedSvcs, k)
				d.updateDirtyGraphSvcLocked(k, d.svcs[k])
			}
		}
		if len(changedHosts) > 0 || len(changedSvcs) > 0 {
			graphRes = graph.AnalyzeAffected(d.depGraph, d.hosts, d.svcs, d.periods, now, changedHosts, changedSvcs, d.dirtyGraphHosts, d.dirtyGraphSvcs)
		} else {
			graphRes = graph.AnalyzeAt(d.depGraph, d.hosts, d.svcs, d.periods, now)
		}
		for _, hName := range graphRes.ChangedHosts {
			if h, ok := d.hosts[hName]; ok {
				h.UpdatedAt = now
				d.updateDirtyGraphHostLocked(hName, h)
			}
		}
		for _, key := range graphRes.ChangedServices {
			if s, ok := d.svcs[key]; ok {
				s.UpdatedAt = now
				d.updateDirtyGraphSvcLocked(key, s)
			}
		}
	}

	var evaluatedHosts map[string]struct{}
	var evaluatedSvcs map[domain.ServiceKey]struct{}
	if len(graphRes.ChangedHosts) > 0 {
		evaluatedHosts = make(map[string]struct{}, len(outcomes))
	}
	if len(graphRes.ChangedServices) > 0 {
		evaluatedSvcs = make(map[domain.ServiceKey]struct{}, len(outcomes))
	}

	for _, po := range outcomes {
		if po.objectType == domain.ObjectHost {
			if evaluatedHosts != nil {
				evaluatedHosts[po.hostName] = struct{}{}
			}
			cfg, okC := d.hostCfg[po.hostName]
			st, okS := d.hosts[po.hostName]
			if !okC || !okS {
				continue
			}
			clearOut := false
			if st.Output == "" {
				if c, ok := d.hostOutputs[po.hostName]; ok && !c.IsEmpty() {
					st.Output = c.String()
					clearOut = true
				}
			}
			ctx := d.buildFSMEvalContextLocked(
				now,
				d.resolveResultModsLocked(cfg.ResultModulations),
				d.resolveBIModsLocked(cfg.BIModulations),
			)
			events := fsm.EvaluateHostNotifications(st, cfg, po.outcome, d.hostEscs[cfg.Name], ctx)
			if clearOut {
				st.Output = ""
			}
			for _, ev := range events {
				d.enqueueHostNotificationsLocked(cfg, st, ev, "", "", now, raised)
			}
			continue
		}
		key := domain.ServiceKey{HostName: po.hostName, Description: po.serviceDesc}
		if evaluatedSvcs != nil {
			evaluatedSvcs[key] = struct{}{}
		}
		cfg, okC := d.svcCfg[key]
		st, okS := d.svcs[key]
		if !okC || !okS {
			continue
		}
		clearOut := false
		if st.Output == "" {
			if c, ok := d.svcOutputs[key]; ok && !c.IsEmpty() {
				st.Output = c.String()
				clearOut = true
			}
		}
		ctx := d.buildFSMEvalContextLocked(
			now,
			d.resolveResultModsLocked(cfg.ResultModulations),
			d.resolveBIModsLocked(cfg.BIModulations),
		)
		events := fsm.EvaluateServiceNotifications(st, cfg, po.outcome, d.svcEscs[key], ctx)
		if clearOut {
			st.Output = ""
		}
		for _, ev := range events {
			d.enqueueServiceNotificationsLocked(cfg, st, ev, "", "", now, raised)
		}
	}

	// Deferred root-cause promotion alerts (H2): when an upstream parent/dependency recovers,
	// evaluate notifications for child hosts/services that transitioned from IsImpact=true to
	// IsProblem=true while already in HARD problem with NotificationNumber == 0.
	if len(wasImpactHosts) > 0 {
		for _, hName := range graphRes.ChangedHosts {
			if !wasImpactHosts[hName] {
				continue
			}
			if _, done := evaluatedHosts[hName]; done {
				continue
			}
			cfg, okC := d.hostCfg[hName]
			st, okS := d.hosts[hName]
			if !okC || !okS || !st.IsProblem || st.IsImpact || !st.State.IsProblem() || st.StateType != domain.StateHard || st.NotificationNumber != 0 {
				continue
			}
			clearOut := false
			if st.Output == "" {
				if c, ok := d.hostOutputs[hName]; ok && !c.IsEmpty() {
					st.Output = c.String()
					clearOut = true
				}
			}
			ctx := d.buildFSMEvalContextLocked(
				now,
				d.resolveResultModsLocked(cfg.ResultModulations),
				d.resolveBIModsLocked(cfg.BIModulations),
			)
			events := fsm.EvaluateHostNotifications(st, cfg, fsm.CheckOutcome{Now: now, HardChange: true}, d.hostEscs[cfg.Name], ctx)
			if clearOut {
				st.Output = ""
			}
			for _, ev := range events {
				d.enqueueHostNotificationsLocked(cfg, st, ev, "", "", now, raised)
			}
		}
	}
	if len(wasImpactSvcs) > 0 {
		for _, key := range graphRes.ChangedServices {
			if !wasImpactSvcs[key] {
				continue
			}
			if _, done := evaluatedSvcs[key]; done {
				continue
			}
			cfg, okC := d.svcCfg[key]
			st, okS := d.svcs[key]
			if !okC || !okS || !st.IsProblem || st.IsImpact || !st.State.IsProblem() || st.StateType != domain.StateHard || st.NotificationNumber != 0 {
				continue
			}
			clearOut := false
			if st.Output == "" {
				if c, ok := d.svcOutputs[key]; ok && !c.IsEmpty() {
					st.Output = c.String()
					clearOut = true
				}
			}
			ctx := d.buildFSMEvalContextLocked(
				now,
				d.resolveResultModsLocked(cfg.ResultModulations),
				d.resolveBIModsLocked(cfg.BIModulations),
			)
			events := fsm.EvaluateServiceNotifications(st, cfg, fsm.CheckOutcome{Now: now, HardChange: true}, d.svcEscs[key], ctx)
			if clearOut {
				st.Output = ""
			}
			for _, ev := range events {
				d.enqueueServiceNotificationsLocked(cfg, st, ev, "", "", now, raised)
			}
		}
	}

	if len(outcomes) == 0 && len(graphRes.ChangedHosts) == 0 && len(graphRes.ChangedServices) == 0 {
		if len(d.pendingNotifStalk) > 0 {
			*pending = append(*pending, d.pendingNotifStalk...)
			d.pendingNotifStalk = nil
		}
		return
	}
	if len(d.pendingNotifStalk) > 0 {
		*pending = append(*pending, d.pendingNotifStalk...)
		d.pendingNotifStalk = nil
	}
	if len(outcomes) == 1 && len(graphRes.ChangedHosts) == 0 && len(graphRes.ChangedServices) == 0 {
		po := outcomes[0]
		if po.objectType == domain.ObjectHost {
			if st, ok := d.hosts[po.hostName]; ok {
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		} else if st, ok := d.svcs[domain.ServiceKey{HostName: po.hostName, Description: po.serviceDesc}]; ok {
			*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		}
		return
	}

	emittedHosts := make(map[string]struct{}, len(graphRes.ChangedHosts)+len(outcomes))
	emittedSvcs := make(map[domain.ServiceKey]struct{}, len(graphRes.ChangedServices)+len(outcomes))
	// Walk backwards so duplicate entries for the same object in a single batch emit once.
	for i := len(outcomes) - 1; i >= 0; i-- {
		po := outcomes[i]
		if po.objectType == domain.ObjectHost {
			if _, done := emittedHosts[po.hostName]; done {
				continue
			}
			emittedHosts[po.hostName] = struct{}{}
			if st, ok := d.hosts[po.hostName]; ok {
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
			continue
		}
		key := domain.ServiceKey{HostName: po.hostName, Description: po.serviceDesc}
		if _, done := emittedSvcs[key]; done {
			continue
		}
		emittedSvcs[key] = struct{}{}
		if st, ok := d.svcs[key]; ok {
			*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		}
	}
	for _, hName := range graphRes.ChangedHosts {
		if _, done := emittedHosts[hName]; done {
			continue
		}
		emittedHosts[hName] = struct{}{}
		if h, ok := d.hosts[hName]; ok {
			*pending = append(*pending, d.prepareHostBrokLocked(h, now))
		}
	}
	for _, key := range graphRes.ChangedServices {
		if _, done := emittedSvcs[key]; done {
			continue
		}
		emittedSvcs[key] = struct{}{}
		if s, ok := d.svcs[key]; ok {
			*pending = append(*pending, d.prepareServiceBrokLocked(s, now))
		}
	}
}

func (d *Daemon) applyCheckResultLocked(
	res domain.CheckResult,
	pre *precomputedResult,
	checkMods []string,
	now time.Time,
	pending *[]pendingBrok,
	raised *[]*queuedAlert,
	outcomes *[]pendingOutcome,
) (applied, stateChanged bool) {
	d.applyServiceCheckTimeoutStateLocked(&res)
	if len(res.Perfdata) == 0 && strings.TrimSpace(res.PerfdataRaw) != "" {
		if parsed, err := perfdata.Parse(res.PerfdataRaw); err == nil {
			res.Perfdata = parsed
		}
	}

	if res.ObjectType == domain.ObjectHost {
		cfg, okC := d.hostCfg[res.HostName]
		st, okS := d.hosts[res.HostName]
		if !okC || !okS {
			return false, false
		}
		prevState := st.State
		evalCfg := cfg
		if cm, okM := d.activeCheckModulationLocked(cfg.CheckModulations, now); okM && cm.MaxCheckAttempts > 0 {
			evalCfg.MaxCheckAttempts = cm.MaxCheckAttempts
		}
		origOutput := res.Output
		if trigs := d.resolveCompiledTriggersLocked(cfg.Triggers); len(trigs) > 0 {
			tout := trigger.EvaluateCompiled(trigs, trigger.EvalInput{
				ObjectType:     domain.ObjectHost,
				HostName:       cfg.Name,
				ExitCode:       res.ExitCode,
				Output:         res.Output,
				Perfdata:       res.Perfdata,
				PerfdataRaw:    res.PerfdataRaw,
				BusinessImpact: cfg.BusinessImpact,
			})
			if len(tout.MatchedTriggers) > 0 {
				res.ExitCode = tout.ExitCode
				res.Output = tout.Output
				res.Perfdata = tout.Perfdata
				res.PerfdataRaw = tout.PerfdataRaw
				evalCfg.BusinessImpact = tout.BusinessImpact.Clamp()
			}
		}
		ctx := d.buildFSMEvalContextLocked(
			now,
			d.resolveResultModsLocked(evalCfg.ResultModulations),
			d.resolveBIModsLocked(evalCfg.BIModulations),
		)
		if st.Acknowledged {
			ctx.AckSticky = d.hasStickyAckLocked(domain.ObjectHost, cfg.Name, "")
		}
		if len(evalCfg.StalkingOptions) > 0 && st.Output == "" {
			if c, ok := d.hostOutputs[cfg.Name]; ok && !c.IsEmpty() {
				st.Output = c.String()
			}
		}
		outcome := fsm.ApplyHostCheck(st, evalCfg, res, ctx)
		d.updateHostEventAndProblemIDsLocked(st, prevState, res.Passive, now)
		d.storeHostOutputsLocked(cfg.Name, st, pre, res.Output != origOutput)
		st.EventHandler = cfg.EventHandler
		st.ActiveModulations = mergeUniqueStrings(checkMods, st.ActiveModulations)
		if outcome.ClearNonStickyAck {
			d.clearNonStickyAcksLocked(domain.ObjectHost, cfg.Name, "", now, pending)
		}
		if outcome.ClearAck {
			d.clearAcksOnRecoveryLocked(domain.ObjectHost, cfg.Name, "", now, pending)
		}
		if outcome.HistoryEntry != nil {
			*pending = append(*pending, pendingBrok{typ: domain.BrokStateHistory, ts: now, payload: *outcome.HistoryEntry})
		}
		if outcome.EventHandler != nil {
			d.enqueueHostEventHandlerLocked(cfg, st, outcome.EventHandler, now, raised)
		}
		d.enqueueGlobalHostEventHandlerForOutcomeLocked(cfg, st, outcome, now, raised)
		d.enqueueHostObsessLocked(cfg, st, now, raised)
		sc := prevState != st.State || outcome.StateChanged
		*outcomes = append(*outcomes, pendingOutcome{
			objectType:   domain.ObjectHost,
			hostName:     cfg.Name,
			outcome:      outcome,
			stateChanged: sc,
		})
		if len(res.Perfdata) > 0 && d.shouldProcessPerfdataLocked(cfg.ProcessPerformanceData) {
			appendPerfdataPending(pending, cfg.Name, "", res.Perfdata, res.CheckTime)
		}
		if !res.Passive && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
			interval := cfg.CheckInterval
			retryInterval := cfg.RetryInterval
			if cm, okM := d.activeCheckModulationLocked(cfg.CheckModulations, now); okM {
				if cm.CheckInterval > 0 {
					interval = cm.CheckInterval
				}
				if cm.RetryInterval > 0 {
					retryInterval = cm.RetryInterval
				}
			}
			if st.State.IsProblem() && st.StateType == domain.StateSoft && retryInterval > 0 {
				interval = retryInterval
			}
			due := now.Add(interval)
			st.NextCheck = &due
			d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, due, false)
		}
		return true, sc
	}

	key := domain.ServiceKey{HostName: res.HostName, Description: res.ServiceDesc}
	cfg, okC := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !okC || !okS {
		return false, false
	}
	prevState := st.State
	evalCfg := cfg
	if cm, okM := d.activeCheckModulationLocked(cfg.CheckModulations, now); okM && cm.MaxCheckAttempts > 0 {
		evalCfg.MaxCheckAttempts = cm.MaxCheckAttempts
	}
	origOutput := res.Output
	if trigs := d.resolveCompiledTriggersLocked(cfg.Triggers); len(trigs) > 0 {
		tout := trigger.EvaluateCompiled(trigs, trigger.EvalInput{
			ObjectType:     domain.ObjectService,
			HostName:       cfg.HostName,
			ServiceDesc:    cfg.Description,
			ExitCode:       res.ExitCode,
			Output:         res.Output,
			Perfdata:       res.Perfdata,
			PerfdataRaw:    res.PerfdataRaw,
			BusinessImpact: cfg.BusinessImpact,
		})
		if len(tout.MatchedTriggers) > 0 {
			res.ExitCode = tout.ExitCode
			res.Output = tout.Output
			res.Perfdata = tout.Perfdata
			res.PerfdataRaw = tout.PerfdataRaw
			evalCfg.BusinessImpact = tout.BusinessImpact.Clamp()
		}
	}
	ctx := d.buildFSMEvalContextLocked(
		now,
		d.resolveResultModsLocked(evalCfg.ResultModulations),
		d.resolveBIModsLocked(evalCfg.BIModulations),
	)
	if st.Acknowledged {
		ctx.AckSticky = d.hasStickyAckLocked(domain.ObjectService, cfg.HostName, cfg.Description)
	}
	if len(evalCfg.StalkingOptions) > 0 && st.Output == "" {
		if c, ok := d.svcOutputs[key]; ok && !c.IsEmpty() {
			st.Output = c.String()
		}
	}
	outcome := fsm.ApplyServiceCheck(st, evalCfg, res, ctx)
	d.updateSvcEventAndProblemIDsLocked(st, prevState, res.Passive, now)
	d.storeSvcOutputsLocked(key, st, pre, res.Output != origOutput)
	st.EventHandler = cfg.EventHandler
	st.ActiveModulations = mergeUniqueStrings(checkMods, st.ActiveModulations)
	if outcome.ClearNonStickyAck {
		d.clearNonStickyAcksLocked(domain.ObjectService, cfg.HostName, cfg.Description, now, pending)
	}
	if outcome.ClearAck {
		d.clearAcksOnRecoveryLocked(domain.ObjectService, cfg.HostName, cfg.Description, now, pending)
	}
	if outcome.HistoryEntry != nil {
		*pending = append(*pending, pendingBrok{typ: domain.BrokStateHistory, ts: now, payload: *outcome.HistoryEntry})
	}
	if outcome.EventHandler != nil {
		d.enqueueServiceEventHandlerLocked(cfg, st, outcome.EventHandler, now, raised)
	}
	d.enqueueGlobalServiceEventHandlerForOutcomeLocked(cfg, st, outcome, now, raised)
	d.enqueueServiceObsessLocked(cfg, st, now, raised)
	if st.State.IsProblem() && cfg.BPRule == "" {
		d.maybeScheduleOnDemandHostCheckLocked(cfg.HostName, now)
	}
	sc := prevState != st.State || outcome.StateChanged
	*outcomes = append(*outcomes, pendingOutcome{
		objectType:   domain.ObjectService,
		hostName:     cfg.HostName,
		serviceDesc:  cfg.Description,
		outcome:      outcome,
		stateChanged: sc,
	})
	if len(res.Perfdata) > 0 && d.shouldProcessPerfdataLocked(cfg.ProcessPerformanceData) {
		appendPerfdataPending(pending, cfg.HostName, cfg.Description, res.Perfdata, res.CheckTime)
	}
	if !res.Passive && st.ActiveChecksEnabled && cfg.CheckCommand != "" && cfg.BPRule == "" {
		interval := cfg.CheckInterval
		retryInterval := cfg.RetryInterval
		if cm, okM := d.activeCheckModulationLocked(cfg.CheckModulations, now); okM {
			if cm.CheckInterval > 0 {
				interval = cm.CheckInterval
			}
			if cm.RetryInterval > 0 {
				retryInterval = cm.RetryInterval
			}
		}
		if st.State.IsProblem() && st.StateType == domain.StateSoft && retryInterval > 0 {
			interval = retryInterval
		}
		due := now.Add(interval)
		st.NextCheck = &due
		d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, due, false)
	}
	return true, sc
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

func (d *Daemon) evaluateBPRulesLocked(now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) bool {
	if len(d.bpCompiled) == 0 {
		return false
	}
	all := make(map[domain.ServiceKey]struct{}, len(d.bpCompiled))
	for k := range d.bpCompiled {
		all[k] = struct{}{}
	}
	return d.evaluateDirtyBPRulesLocked(all, now, pending, raised, outcomes)
}

func (d *Daemon) evalSingleBPRuleLocked(
	key domain.ServiceKey,
	lookup bprule.StateLookup,
	now time.Time,
	pending *[]pendingBrok,
	raised *[]*queuedAlert,
	outcomes *[]pendingOutcome,
) (stateChanged bool, updated bool, parents []domain.ServiceKey) {
	compiled := d.bpCompiled[key]
	cfg := d.svcCfg[key]
	st := d.svcs[key]
	if compiled == nil || st == nil {
		return false, false, nil
	}
	if st.State == domain.ServicePending && d.hasPendingDepLocked(compiled.Dependencies) {
		return false, false, nil
	}
	eval := compiled.Evaluate(lookup)
	prevState := st.State
	prevExpl := st.BPExplanation
	if prevState == eval.State && prevExpl == eval.Explanation && st.StateType == domain.StateHard {
		return false, false, nil
	}
	bpPerfRaw, bpMetrics := d.buildBPPerfdataLocked(compiled.Dependencies)
	res := domain.CheckResult{
		ObjectType:  domain.ObjectService,
		HostName:    key.HostName,
		ServiceDesc: key.Description,
		ExitCode:    int(eval.State),
		Output:      fmt.Sprintf("BP %s - %s", eval.State.String(), eval.Explanation),
		Perfdata:    bpMetrics,
		PerfdataRaw: bpPerfRaw,
		CheckTime:   now,
		Passive:     true,
	}
	ctx := d.buildFSMEvalContextLocked(
		now,
		d.resolveResultModsLocked(cfg.ResultModulations),
		d.resolveBIModsLocked(cfg.BIModulations),
	)
	if st.Acknowledged {
		ctx.AckSticky = d.hasStickyAckLocked(domain.ObjectService, cfg.HostName, cfg.Description)
	}
	if len(cfg.StalkingOptions) > 0 && st.Output == "" {
		if c, ok := d.svcOutputs[key]; ok && !c.IsEmpty() {
			st.Output = c.String()
		}
	}
	outcome := fsm.ApplyServiceCheck(st, cfg, res, ctx)
	d.clearSvcOutputsLocked(key)
	st.EventHandler = cfg.EventHandler
	st.BPExplanation = eval.Explanation
	if outcome.ClearNonStickyAck {
		d.clearNonStickyAcksLocked(domain.ObjectService, cfg.HostName, cfg.Description, now, pending)
	}
	if outcome.ClearAck {
		d.clearAcksOnRecoveryLocked(domain.ObjectService, cfg.HostName, cfg.Description, now, pending)
	}
	stateChanged = prevState != st.State || outcome.StateChanged
	updated = stateChanged || prevExpl != eval.Explanation
	if !updated {
		return false, false, nil
	}
	if outcome.HistoryEntry != nil {
		*pending = append(*pending, pendingBrok{typ: domain.BrokStateHistory, ts: now, payload: *outcome.HistoryEntry})
	}
	if outcome.EventHandler != nil {
		d.enqueueServiceEventHandlerLocked(cfg, st, outcome.EventHandler, now, raised)
	}
	*outcomes = append(*outcomes, pendingOutcome{
		objectType:   domain.ObjectService,
		hostName:     cfg.HostName,
		serviceDesc:  cfg.Description,
		outcome:      outcome,
		stateChanged: stateChanged,
	})
	return stateChanged, true, d.bpByDep[bprule.NodeID{HostName: key.HostName, ServiceDesc: key.Description}]
}

func (d *Daemon) evaluateDirtyBPRulesLocked(dirty map[domain.ServiceKey]struct{}, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) bool {
	if len(dirty) == 0 || len(d.bpCompiled) == 0 {
		return false
	}
	lookup := d.stateLookupLocked()
	anyStateChanged := false

	// DAG path: single topological pass over cached bpOrder (leaves before dependents).
	if !d.bpCyclic && len(d.bpOrder) > 0 {
		for _, key := range d.bpOrder {
			if _, ok := dirty[key]; !ok {
				continue
			}
			sc, upd, parents := d.evalSingleBPRuleLocked(key, lookup, now, pending, raised, outcomes)
			if sc {
				anyStateChanged = true
			}
			if upd {
				for _, pk := range parents {
					dirty[pk] = struct{}{}
				}
			}
		}
		return anyStateChanged
	}

	// Cyclic fallback: bounded iterative propagation.
	curDirty := dirty
	for range 3 {
		var nextDirty map[domain.ServiceKey]struct{}
		for key := range curDirty {
			sc, upd, parents := d.evalSingleBPRuleLocked(key, lookup, now, pending, raised, outcomes)
			if sc {
				anyStateChanged = true
			}
			if upd && len(parents) > 0 {
				if nextDirty == nil {
					nextDirty = make(map[domain.ServiceKey]struct{}, len(parents))
				}
				for _, pk := range parents {
					nextDirty[pk] = struct{}{}
				}
			}
		}
		if len(nextDirty) == 0 {
			break
		}
		curDirty = nextDirty
	}
	return anyStateChanged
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

func (d *Daemon) applyCheckModulationsLocked(modNames []string, now time.Time) (string, string) {
	if cm, ok := d.activeCheckModulationLocked(modNames, now); ok && cm.CheckCommand != "" {
		return cm.CheckCommand, cm.Name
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
func (d *Daemon) refreshBIModulationsLocked(now time.Time, pending *[]pendingBrok) {
	if d.periods == nil || (len(d.biModHosts) == 0 && len(d.biModSvcs) == 0) {
		return
	}
	var (
		changedHosts []string
		changedSvcs  []domain.ServiceKey
	)
	for _, hName := range d.biModHosts {
		cfg, okC := d.hostCfg[hName]
		st, okS := d.hosts[hName]
		if !okC || !okS || len(cfg.BIModulations) == 0 {
			continue
		}
		newBI, activeMod := d.activeBIModulationLocked(cfg.BusinessImpact, cfg.BIModulations, now)
		nextMods, modsChanged := d.updateActiveBIModNameLocked(st.ActiveModulations, cfg.BIModulations, activeMod)
		if newBI == st.BusinessImpact && !modsChanged {
			continue
		}
		st.BusinessImpact = newBI
		st.ActiveModulations = nextMods
		if len(st.Impacts) == 0 {
			st.EffectiveBusinessImpact = newBI
		}
		st.UpdatedAt = now
		d.updateDirtyGraphHostLocked(hName, st)
		changedHosts = append(changedHosts, hName)
	}
	for _, sk := range d.biModSvcs {
		cfg, okC := d.svcCfg[sk]
		st, okS := d.svcs[sk]
		if !okC || !okS || len(cfg.BIModulations) == 0 {
			continue
		}
		newBI, activeMod := d.activeBIModulationLocked(cfg.BusinessImpact, cfg.BIModulations, now)
		nextMods, modsChanged := d.updateActiveBIModNameLocked(st.ActiveModulations, cfg.BIModulations, activeMod)
		if newBI == st.BusinessImpact && !modsChanged {
			continue
		}
		st.BusinessImpact = newBI
		st.ActiveModulations = nextMods
		if len(st.Impacts) == 0 {
			st.EffectiveBusinessImpact = newBI
		}
		st.UpdatedAt = now
		d.updateDirtyGraphSvcLocked(sk, st)
		changedSvcs = append(changedSvcs, sk)
	}
	if len(changedHosts) == 0 && len(changedSvcs) == 0 {
		return
	}

	var graphRes graph.AnalysisResult
	if d.depGraph != nil {
		graphRes = graph.AnalyzeAffected(d.depGraph, d.hosts, d.svcs, d.periods, now, changedHosts, changedSvcs, d.dirtyGraphHosts, d.dirtyGraphSvcs)
		for _, hName := range graphRes.ChangedHosts {
			if h, ok := d.hosts[hName]; ok {
				h.UpdatedAt = now
				d.updateDirtyGraphHostLocked(hName, h)
			}
		}
		for _, sk := range graphRes.ChangedServices {
			if s, ok := d.svcs[sk]; ok {
				s.UpdatedAt = now
				d.updateDirtyGraphSvcLocked(sk, s)
			}
		}
	}

	emittedHosts := make(map[string]struct{}, len(changedHosts)+len(graphRes.ChangedHosts))
	for _, hName := range changedHosts {
		emittedHosts[hName] = struct{}{}
		if h, ok := d.hosts[hName]; ok {
			*pending = append(*pending, d.prepareHostBrokLocked(h, now))
		}
	}
	for _, hName := range graphRes.ChangedHosts {
		if _, done := emittedHosts[hName]; done {
			continue
		}
		emittedHosts[hName] = struct{}{}
		if h, ok := d.hosts[hName]; ok {
			*pending = append(*pending, d.prepareHostBrokLocked(h, now))
		}
	}

	emittedSvcs := make(map[domain.ServiceKey]struct{}, len(changedSvcs)+len(graphRes.ChangedServices))
	for _, sk := range changedSvcs {
		emittedSvcs[sk] = struct{}{}
		if s, ok := d.svcs[sk]; ok {
			*pending = append(*pending, d.prepareServiceBrokLocked(s, now))
		}
	}
	for _, sk := range graphRes.ChangedServices {
		if _, done := emittedSvcs[sk]; done {
			continue
		}
		emittedSvcs[sk] = struct{}{}
		if s, ok := d.svcs[sk]; ok {
			*pending = append(*pending, d.prepareServiceBrokLocked(s, now))
		}
	}
}

func (d *Daemon) isContactInDowntimeLocked(contactName string, now time.Time) bool {
	ids := d.contactDowntimesByContact[contactName]
	if len(ids) == 0 {
		return false
	}
	for id := range ids {
		cd, ok := d.contactDowntimes[id]
		if !ok || cd.Cancelled {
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
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop, domain.NotificationFlappingDisabled:
		return "f"
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd, domain.NotificationDowntimeCancelled:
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
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop, domain.NotificationFlappingDisabled:
		return "f"
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd, domain.NotificationDowntimeCancelled:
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
		return domain.OptionAllowed(opts, code)
	}
	if len(opts) == 0 {
		return true
	}
	return domain.OptionAllowed(opts, "d") ||
		domain.OptionAllowed(opts, "u") ||
		domain.OptionAllowed(opts, "r") ||
		domain.OptionAllowed(opts, "w") ||
		domain.OptionAllowed(opts, "c") ||
		domain.OptionAllowed(opts, "f") ||
		domain.OptionAllowed(opts, "s")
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
	if illegal := d.programStatusLocked().IllegalMacroOutputChars; illegal != "" {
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
		Location:                d.resolveTimezoneLocationLocked(),
		DateFormat:              gsCopy.DateFormat,
		KeepUnknownMacros:       gsCopy.KeepUnknownMacros,
		ProgramStartTime:        d.startedAt,
		EventStartTime:          d.eventStartTime,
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
			d.logger.Error("failed to tokenize command args; failing closed and skipping execution", "command", cmdName, "err", err)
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

func (d *Daemon) enqueueHostNotificationsLocked(cfg domain.Host, st *domain.HostStatus, ev fsm.NotificationEvent, author, comment string, now time.Time, raised *[]*queuedAlert) {
	if !d.programStatusLocked().EnableNotifications {
		return
	}
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc {
		contacts = ev.Targets
	}
	if len(contacts) == 0 {
		return
	}
	hostCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		hostCopy.CustomVars = mergedVars
	}
	timeout := d.effectiveNotifTimeoutLocked()
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	optCode := hostNotificationOptionCode(ev, st)
	if len(contacts) == 0 {
		return
	}
	// Select commands once per contact and pre-materialize output once outside the loop.
	type resolvedContact struct {
		name    string
		contact domain.Contact
		cmds    []string
	}
	selected := make([]resolvedContact, 0, len(contacts))
	needOut, needLong := false, false
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.HostNotificationsEnabled || d.isContactInDowntimeLocked(cname, now) {
			continue
		}
		if c.MinimumImportance > 0 && cfg.Importance < c.MinimumImportance {
			continue
		}
		cmds := d.selectHostNotificationCommandsLocked(c, effectiveBI, optCode, now)
		if len(cmds) == 0 {
			continue
		}
		selected = append(selected, resolvedContact{name: cname, contact: c, cmds: cmds})
		for _, spec := range cmds {
			cmdName, _ := macro.SplitCommandCall(spec)
			if cmd, exists := d.commands[cmdName]; exists {
				ho, hl, _, _ := commandOutputNeeds(cmd.CommandLine)
				needOut = needOut || ho
				needLong = needLong || hl
			}
		}
	}
	matHostSt := d.materializedHostCopyLocked(st, needOut, needLong)

	for _, rc := range selected {
		cname, c, cmdSpecs := rc.name, rc.contact, rc.cmds
		for _, cmdSpec := range cmdSpecs {
			cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(cmdSpec, &hostCopy, matHostSt, nil, nil, cname, ev.Type, comment, author, now)
			if err != nil {
				continue
			}
			if !found || cmdLine == "" {
				d.logger.Warn("missing host notification command; falling back to builtin://notify_log",
					"host", cfg.Name, "contact", cname, "command", cmdSpec)
				cmdLine = "builtin://notify_log"
				cmdArgs = []string{"builtin://notify_log"}
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			reqID := uuid.NewString()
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
				Env:              d.buildSafeEnvMacrosLocked(&hostCopy, matHostSt, nil, nil, &c, ev.Type, comment, author, now),
				Author:           author,
				Comment:          comment,
				Timeout:          timeout,
				CreatedAt:        now,
				Realm:            cfg.Realm,
				Scheduler:        d.opts.Name,
			}
			d.raiseAlertLocked(req, ev.Number, st.LastHardStateChange, now, raised)
		}
	}
	if len(selected) > 0 {
		d.emitStalkingNotificationHistoryLocked(domain.ObjectHost, cfg.Name, "", cfg.StalkingOptions, ev.State, st.StateType, st.Attempt, ev.Output, now)
	}
	d.statActionsQueued.Store(int64(d.alerts.waitingCount()))
}

func (d *Daemon) enqueueServiceNotificationsLocked(cfg domain.Service, st *domain.ServiceStatus, ev fsm.NotificationEvent, author, comment string, now time.Time, raised *[]*queuedAlert) {
	if !d.programStatusLocked().EnableNotifications {
		return
	}
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if ev.UseEsc {
		contacts = ev.Targets
	}
	if len(contacts) == 0 {
		return
	}
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	optCode := serviceNotificationOptionCode(ev, st)

	hCfg := d.hostCfg[cfg.HostName]
	if mergedHostVars, modNames := d.applyMacroModulationsLocked(hCfg.CustomVars, hCfg.MacroModulations, now); len(modNames) > 0 {
		hCfg.CustomVars = mergedHostVars
	}
	svcCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		svcCopy.CustomVars = mergedVars
	}
	timeout := d.effectiveNotifTimeoutLocked()
	hSt := d.hosts[cfg.HostName]
	type resolvedContact struct {
		name    string
		contact domain.Contact
		cmds    []string
	}
	selected := make([]resolvedContact, 0, len(contacts))
	needHOut, needHLong, needSOut, needSLong := false, false, false, false
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok || !c.ServiceNotificationsEnabled || d.isContactInDowntimeLocked(cname, now) {
			continue
		}
		if c.MinimumImportance > 0 && cfg.Importance < c.MinimumImportance {
			continue
		}
		cmds := d.selectServiceNotificationCommandsLocked(c, effectiveBI, optCode, now)
		if len(cmds) == 0 {
			continue
		}
		selected = append(selected, resolvedContact{name: cname, contact: c, cmds: cmds})
		for _, spec := range cmds {
			cmdName, _ := macro.SplitCommandCall(spec)
			if cmd, exists := d.commands[cmdName]; exists {
				ho, hl, so, sl := commandOutputNeeds(cmd.CommandLine)
				needHOut = needHOut || ho
				needHLong = needHLong || hl
				needSOut = needSOut || so
				needSLong = needSLong || sl
			}
		}
	}
	matHostSt := d.materializedHostCopyLocked(hSt, needHOut, needHLong)
	matSvcSt := d.materializedSvcCopyLocked(st, needSOut, needSLong)
	for _, rc := range selected {
		cname, c, cmdSpecs := rc.name, rc.contact, rc.cmds
		for _, cmdSpec := range cmdSpecs {
			cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(cmdSpec, &hCfg, matHostSt, &svcCopy, matSvcSt, cname, ev.Type, comment, author, now)
			if err != nil {
				continue
			}
			if !found || cmdLine == "" {
				d.logger.Warn("missing service notification command; falling back to builtin://notify_log",
					"host", cfg.HostName, "service", cfg.Description, "contact", cname, "command", cmdSpec)
				cmdLine = "builtin://notify_log"
				cmdArgs = []string{"builtin://notify_log"}
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			reqID := uuid.NewString()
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
				Env:              d.buildSafeEnvMacrosLocked(&hCfg, matHostSt, &svcCopy, matSvcSt, &c, ev.Type, comment, author, now),
				Author:           author,
				Comment:          comment,
				Timeout:          timeout,
				CreatedAt:        now,
				Realm:            cfg.Realm,
				Scheduler:        d.opts.Name,
			}
			d.raiseAlertLocked(req, ev.Number, st.LastHardStateChange, now, raised)
		}
	}
	if len(selected) > 0 {
		d.emitStalkingNotificationHistoryLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.StalkingOptions, ev.State, st.StateType, st.Attempt, ev.Output, now)
	}
	d.statActionsQueued.Store(int64(d.alerts.waitingCount()))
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
			return mergeUniqueStrings(nil, c.HostNotificationCommands)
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
		cmds = mergeUniqueStrings(cmds, wayCmds)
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
			return mergeUniqueStrings(nil, c.ServiceNotificationCommands)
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
		cmds = mergeUniqueStrings(cmds, wayCmds)
	}
	return cmds
}

func (d *Daemon) enqueueHostEventHandlerLocked(cfg domain.Host, st *domain.HostStatus, ev *fsm.EventHandlerEvent, now time.Time, raised *[]*queuedAlert) {
	hostCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		hostCopy.CustomVars = mergedVars
	}
	cmdName, _ := macro.SplitCommandCall(ev.CommandSpec)
	cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(ev.CommandSpec, &hostCopy, st, nil, nil, "", domain.NotificationEventHandler, "", "", now)
	if err != nil {
		return
	}
	if !found {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			mctx := macro.Context{
				Host:             &hostCopy,
				HostStatus:       d.materializedHostCopyLocked(st, true, true),
				OnDemand:         lockedOnDemandLookup{d: d},
				NotificationType: domain.NotificationEventHandler,
				UserMacros:       d.userMacros,
				Now:              now,
			}
			var resolveErr error
			cmdArgs, resolveErr = macro.ResolveArgs(ev.CommandSpec, mctx)
			if resolveErr != nil {
				d.statErrors.Add(1)
				d.logger.Error("resolve event_handler args failed for host; skipping execution", "host", cfg.Name, "command", cmdName, "err", resolveErr)
				return
			}
			cmdLine = macro.Resolve(ev.CommandSpec, mctx)
		} else {
			d.logger.Warn("unknown event_handler command for host", "host", cfg.Name, "command", cmdName)
			return
		}
	}
	timeout := d.effectiveEventHandlerTimeoutLocked(cfg.CheckTimeout)
	reqID := uuid.NewString()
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
		Env:              d.buildSafeEnvMacrosLocked(&hostCopy, st, nil, nil, nil, domain.NotificationEventHandler, "", "", now),
		Timeout:          timeout,
		CreatedAt:        now,
		Realm:            cfg.Realm,
		Scheduler:        d.opts.Name,
	}
	d.raiseAlertLocked(req, ev.Attempt, nil, now, raised)
	d.statActionsQueued.Store(int64(d.alerts.waitingCount()))
}

func (d *Daemon) enqueueServiceEventHandlerLocked(cfg domain.Service, st *domain.ServiceStatus, ev *fsm.EventHandlerEvent, now time.Time, raised *[]*queuedAlert) {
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
	cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(ev.CommandSpec, &hCfgCopy, hSt, &svcCopy, st, "", domain.NotificationEventHandler, "", "", now)
	if err != nil {
		return
	}
	if !found {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			mctx := macro.Context{
				Host:             &hCfgCopy,
				HostStatus:       d.materializedHostCopyLocked(hSt, true, true),
				Service:          &svcCopy,
				ServiceStatus:    d.materializedSvcCopyLocked(st, true, true),
				OnDemand:         lockedOnDemandLookup{d: d},
				NotificationType: domain.NotificationEventHandler,
				UserMacros:       d.userMacros,
				Now:              now,
			}
			var resolveErr error
			cmdArgs, resolveErr = macro.ResolveArgs(ev.CommandSpec, mctx)
			if resolveErr != nil {
				d.statErrors.Add(1)
				d.logger.Error("resolve event_handler args failed for service; skipping execution", "host", cfg.HostName, "service", cfg.Description, "command", cmdName, "err", resolveErr)
				return
			}
			cmdLine = macro.Resolve(ev.CommandSpec, mctx)
		} else {
			d.logger.Warn("unknown event_handler command for service", "host", cfg.HostName, "service", cfg.Description, "command", cmdName)
			return
		}
	}
	timeout := d.effectiveEventHandlerTimeoutLocked(cfg.CheckTimeout)
	reqID := uuid.NewString()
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
		Env:              d.buildSafeEnvMacrosLocked(&hCfgCopy, hSt, &svcCopy, st, nil, domain.NotificationEventHandler, "", "", now),
		Timeout:          timeout,
		CreatedAt:        now,
		Realm:            cfg.Realm,
		Scheduler:        d.opts.Name,
	}
	d.raiseAlertLocked(req, ev.Attempt, nil, now, raised)
	d.statActionsQueued.Store(int64(d.alerts.waitingCount()))
}

func (d *Daemon) enqueueHostCustomNotificationLocked(cfg domain.Host, st *domain.HostStatus, author, comment string, forced, broadcast bool, now time.Time, raised *[]*queuedAlert) {
	if !forced {
		if !st.NotificationsEnabled || st.InDowntime {
			return
		}
		if cfg.NotificationPeriod != "" && d.periods != nil && !d.periods.IsActive(cfg.NotificationPeriod, now) {
			return
		}
	}
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if broadcast {
		for _, esc := range d.hostEscs[cfg.Name] {
			contacts = mergeUniqueStrings(contacts, d.expandContactsLocked(esc.Contacts, esc.ContactGroups))
		}
		sort.Strings(contacts)
	}
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok {
			continue
		}
		var cmdSpecs []string
		if forced {
			cmdSpecs = d.selectForcedHostNotificationCommandsLocked(c, effectiveBI)
		} else {
			if !c.HostNotificationsEnabled || d.isContactInDowntimeLocked(cname, now) {
				continue
			}
			cmdSpecs = d.selectHostNotificationCommandsLocked(c, effectiveBI, "", now)
		}
		for _, cmdSpec := range cmdSpecs {
			cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(cmdSpec, &cfg, st, nil, nil, cname, "CUSTOM", comment, author, now)
			if err != nil {
				continue
			}
			if !found || cmdLine == "" {
				d.logger.Warn("missing host notification command; falling back to builtin://notify_log",
					"host", cfg.Name, "contact", cname, "command", cmdSpec)
				cmdLine = "builtin://notify_log"
				cmdArgs = []string{"builtin://notify_log"}
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			reqID := uuid.NewString()
			req := domain.NotificationRequest{
				ID:               reqID,
				Kind:             domain.NotificationKindNotification,
				ObjectType:       domain.ObjectHost,
				HostName:         cfg.Name,
				NotificationType: "CUSTOM",
				State:            st.State.String(),
				Output:           d.hostOutputLocked(cfg.Name, st),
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
			d.raiseAlertLocked(req, 0, nil, now, raised)
		}
	}
	d.statActionsQueued.Store(int64(d.alerts.waitingCount()))
}

func (d *Daemon) enqueueServiceCustomNotificationLocked(cfg domain.Service, st *domain.ServiceStatus, author, comment string, forced, broadcast bool, now time.Time, raised *[]*queuedAlert) {
	if !forced {
		if !st.NotificationsEnabled || st.InDowntime {
			return
		}
		if cfg.NotificationPeriod != "" && d.periods != nil && !d.periods.IsActive(cfg.NotificationPeriod, now) {
			return
		}
	}
	contacts := d.expandContactsLocked(cfg.Contacts, cfg.ContactGroups)
	if broadcast {
		for _, esc := range d.svcEscs[cfg.Key()] {
			contacts = mergeUniqueStrings(contacts, d.expandContactsLocked(esc.Contacts, esc.ContactGroups))
		}
		sort.Strings(contacts)
	}
	effectiveBI := st.EffectiveBusinessImpact
	if len(st.Impacts) == 0 || st.BusinessImpact > effectiveBI {
		effectiveBI = st.BusinessImpact
	}
	hCfg := d.hostCfg[cfg.HostName]
	hSt := d.hosts[cfg.HostName]
	for _, cname := range contacts {
		c, ok := d.contacts[cname]
		if !ok {
			continue
		}
		var cmdSpecs []string
		if forced {
			cmdSpecs = d.selectForcedServiceNotificationCommandsLocked(c, effectiveBI)
		} else {
			if !c.ServiceNotificationsEnabled || d.isContactInDowntimeLocked(cname, now) {
				continue
			}
			cmdSpecs = d.selectServiceNotificationCommandsLocked(c, effectiveBI, "", now)
		}
		for _, cmdSpec := range cmdSpecs {
			cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(cmdSpec, &hCfg, hSt, &cfg, st, cname, "CUSTOM", comment, author, now)
			if err != nil {
				continue
			}
			if !found || cmdLine == "" {
				d.logger.Warn("missing service notification command; falling back to builtin://notify_log",
					"host", cfg.HostName, "service", cfg.Description, "contact", cname, "command", cmdSpec)
				cmdLine = "builtin://notify_log"
				cmdArgs = []string{"builtin://notify_log"}
			}
			cmdName, _ := macro.SplitCommandCall(cmdSpec)
			reqID := uuid.NewString()
			req := domain.NotificationRequest{
				ID:               reqID,
				Kind:             domain.NotificationKindNotification,
				ObjectType:       domain.ObjectService,
				HostName:         cfg.HostName,
				ServiceDesc:      cfg.Description,
				NotificationType: "CUSTOM",
				State:            st.State.String(),
				Output:           d.svcOutputLocked(cfg.Key(), st),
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
			d.raiseAlertLocked(req, 0, nil, now, raised)
		}
	}
	d.statActionsQueued.Store(int64(d.alerts.waitingCount()))
}

func (d *Daemon) selectForcedHostNotificationCommandsLocked(c domain.Contact, effectiveBI domain.BusinessImpact) []string {
	if len(c.NotificationWays) == 0 {
		if len(c.HostNotificationCommands) > 0 {
			return mergeUniqueStrings(nil, c.HostNotificationCommands)
		}
		return []string{"notify-log"}
	}
	var cmds []string
	for _, wayName := range c.NotificationWays {
		way, ok := d.notificationWays[wayName]
		if !ok || effectiveBI < way.MinBusinessImpact {
			continue
		}
		wayCmds := way.HostNotificationCommands
		if len(wayCmds) == 0 {
			wayCmds = c.HostNotificationCommands
		}
		if len(wayCmds) == 0 {
			wayCmds = []string{"notify-log"}
		}
		cmds = mergeUniqueStrings(cmds, wayCmds)
	}
	if len(cmds) == 0 {
		if len(c.HostNotificationCommands) > 0 {
			return mergeUniqueStrings(nil, c.HostNotificationCommands)
		}
		return []string{"notify-log"}
	}
	return cmds
}

func (d *Daemon) selectForcedServiceNotificationCommandsLocked(c domain.Contact, effectiveBI domain.BusinessImpact) []string {
	if len(c.NotificationWays) == 0 {
		if len(c.ServiceNotificationCommands) > 0 {
			return mergeUniqueStrings(nil, c.ServiceNotificationCommands)
		}
		return []string{"notify-log"}
	}
	var cmds []string
	for _, wayName := range c.NotificationWays {
		way, ok := d.notificationWays[wayName]
		if !ok || effectiveBI < way.MinBusinessImpact {
			continue
		}
		wayCmds := way.ServiceNotificationCommands
		if len(wayCmds) == 0 {
			wayCmds = c.ServiceNotificationCommands
		}
		if len(wayCmds) == 0 {
			wayCmds = []string{"notify-log"}
		}
		cmds = mergeUniqueStrings(cmds, wayCmds)
	}
	if len(cmds) == 0 {
		if len(c.ServiceNotificationCommands) > 0 {
			return mergeUniqueStrings(nil, c.ServiceNotificationCommands)
		}
		return []string{"notify-log"}
	}
	return cmds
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
