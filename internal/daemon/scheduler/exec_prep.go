// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"sort"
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

type deferredNotification struct {
	objectType  domain.ObjectType
	hostName    string
	serviceDesc string
	event       fsm.NotificationEvent
	author      string
	comment     string
}

func (d *Daemon) flushDeferredNotificationsLocked(deferred []deferredNotification, now time.Time, outboxOps *[]outboxOp) {
	for _, dn := range deferred {
		if dn.objectType == domain.ObjectHost {
			cfg, okC := d.hostCfg[dn.hostName]
			st, okS := d.hosts[dn.hostName]
			if !okC || !okS {
				continue
			}
			// SuppressImpactAlerts uses the freshly recomputed impact graph so even
			// the very first PROBLEM alert of a newly impacted node is suppressed.
			if d.opts.SuppressImpactAlerts && dn.event.Type == domain.NotificationProblem && st.IsImpact && !st.IsProblem {
				continue
			}
			d.enqueueHostNotificationsLocked(cfg, st, dn.event, dn.author, dn.comment, now, outboxOps)
			continue
		}
		key := domain.ServiceKey{HostName: dn.hostName, Description: dn.serviceDesc}
		cfg, okC := d.svcCfg[key]
		st, okS := d.svcs[key]
		if !okC || !okS {
			continue
		}
		if d.opts.SuppressImpactAlerts && dn.event.Type == domain.NotificationProblem && st.IsImpact && !st.IsProblem {
			continue
		}
		d.enqueueServiceNotificationsLocked(cfg, st, dn.event, dn.author, dn.comment, now, outboxOps)
	}
}

func (d *Daemon) applyCheckResultLocked(
	res domain.CheckResult,
	checkMods []string,
	now time.Time,
	pending *[]pendingBrok,
	outboxOps *[]outboxOp,
	deferred *[]deferredNotification,
) bool {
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
			*deferred = append(*deferred, deferredNotification{
				objectType: domain.ObjectHost,
				hostName:   cfg.Name,
				event:      n,
			})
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
		*deferred = append(*deferred, deferredNotification{
			objectType:  domain.ObjectService,
			hostName:    cfg.HostName,
			serviceDesc: cfg.Description,
			event:       n,
		})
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

func (d *Daemon) evaluateBPRulesLocked(now time.Time, pending *[]pendingBrok, outboxOps *[]outboxOp, deferred *[]deferredNotification) {
	if len(d.bpCompiled) == 0 {
		return
	}
	all := make(map[domain.ServiceKey]struct{}, len(d.bpCompiled))
	for k := range d.bpCompiled {
		all[k] = struct{}{}
	}
	d.evaluateDirtyBPRulesLocked(all, now, pending, outboxOps, deferred)
}

func (d *Daemon) evaluateDirtyBPRulesLocked(dirty map[domain.ServiceKey]struct{}, now time.Time, pending *[]pendingBrok, outboxOps *[]outboxOp, deferred *[]deferredNotification) {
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
					*deferred = append(*deferred, deferredNotification{
						objectType:  domain.ObjectService,
						hostName:    cfg.HostName,
						serviceDesc: cfg.Description,
						event:       n,
					})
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
	return fsm.OptionAllowed(opts, "d") ||
		fsm.OptionAllowed(opts, "u") ||
		fsm.OptionAllowed(opts, "r") ||
		fsm.OptionAllowed(opts, "w") ||
		fsm.OptionAllowed(opts, "c") ||
		fsm.OptionAllowed(opts, "f") ||
		fsm.OptionAllowed(opts, "s")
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
	cmdArgs, err := macro.ResolveArgs(cmd.CommandLine, mctx)
	if err != nil {
		d.statErrors.Add(1)
		d.logger.Error("failed to tokenize command args; failing closed and skipping execution", "command", cmdName, "err", err)
		return "", nil, true, err
	}
	cmdLine = macro.Resolve(cmd.CommandLine, mctx)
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
			cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(cmdSpec, &cfg, st, nil, nil, cname, ev.Type, comment, author, now)
			if err != nil {
				continue
			}
			if !found || cmdLine == "" {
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
			cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(cmdSpec, &hCfg, hSt, &cfg, st, cname, ev.Type, comment, author, now)
			if err != nil {
				continue
			}
			if !found || cmdLine == "" {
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
	cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(ev.CommandSpec, &hostCopy, st, nil, nil, "", domain.NotificationEventHandler, "", "", now)
	if err != nil {
		return
	}
	if !found {
		if strings.HasPrefix(ev.CommandSpec, "builtin://") {
			mctx := macro.Context{
				Host:             &hostCopy,
				HostStatus:       st,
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
	cmdLine, cmdArgs, found, err := d.resolveCommandStrictLocked(ev.CommandSpec, &hCfgCopy, hSt, &svcCopy, st, "", domain.NotificationEventHandler, "", "", now)
	if err != nil {
		return
	}
	if !found {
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
