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
	"github.com/cepalle/shinken-go/internal/macro"
)

// ruleBook holds the business rules of a configuration. The key of the rule of a host has no
// description. Guarded by Daemon.mu once in use.
type ruleBook struct {
	// topology is kept for the rules that hold macros, nil without any.
	topology   *bprule.Topology
	bpCompiled map[domain.ServiceKey]*bprule.CompiledRule
	// bpTexts are the rules that hold macros, as they were last resolved.
	bpTexts  map[domain.ServiceKey]string
	bpByDep  map[bprule.NodeID][]domain.ServiceKey
	bpOrder  []domain.ServiceKey
	bpCyclic bool
	// lastRuleMinute is when macros were last looked at.
	lastRuleMinute int64
}

// ruleKey designates the object of a rule.
func ruleKey(k domain.ServiceKey) checkKey {
	if k.Description == "" {
		return hostCheckKey(k.HostName)
	}
	return serviceCheckKey(k)
}

func nodeKey(id bprule.NodeID) checkKey {
	return ruleKey(domain.ServiceKey{HostName: id.HostName, Description: id.ServiceDesc})
}

// compileRules compiles the rules of the configuration.
func (d *Daemon) compileRules(c *precompiledSlice) ruleBook {
	b := ruleBook{
		bpCompiled:     make(map[domain.ServiceKey]*bprule.CompiledRule),
		bpTexts:        make(map[domain.ServiceKey]string),
		bpByDep:        make(map[bprule.NodeID][]domain.ServiceKey),
		lastRuleMinute: -1,
	}
	add := func(key domain.ServiceKey, raw string, host *domain.Host, service *domain.Service) {
		text := macro.ResolveBusinessRule(host, service, c.userMacros)
		if strings.ContainsRune(raw, '$') {
			b.bpTexts[key] = text
		}
		node, err := bprule.Parse(text)
		if err != nil {
			d.logger.Warn("ignoring an invalid business rule", "object", ruleKey(key).String(), "err", err)
			return
		}
		if b.topology == nil {
			b.topology = bprule.NewTopology(maps.Values(c.hostCfg), maps.Values(c.svcCfg), c.hostGroups, c.svcGroups)
		}
		rule := bprule.CompileFor(key.HostName, node, b.topology)
		b.bpCompiled[key] = rule
		for _, dep := range rule.Dependencies {
			b.bpByDep[dep] = append(b.bpByDep[dep], key)
		}
	}
	for name, h := range c.hostCfg {
		if h.BPRule != "" {
			host := h // only the objects that have a rule go to the heap
			add(domain.ServiceKey{HostName: name}, h.BPRule, &host, nil)
		}
	}
	for key, s := range c.svcCfg {
		if s.BPRule != "" {
			host, service := c.hostCfg[key.HostName], s
			add(key, s.BPRule, &host, &service)
		}
	}
	if len(b.bpTexts) == 0 {
		b.topology = nil
	}
	order, err := bprule.TopologicalOrderCompiled(b.bpCompiled)
	if err != nil {
		b.bpCyclic = true
		d.logger.Warn("bp_rule dependency cycle detected; falling back to bounded iterative evaluation", "err", err)
		return b
	}
	b.bpOrder = order
	return b
}

// refreshRuleMacrosLocked resolves the macros of the rules again, once a minute: macro modulations
// and operators change custom variables. Only counts may depend on them, not which objects a rule
// is about: dependencies were worked out from those.
func (d *Daemon) refreshRuleMacrosLocked(fx *effects) {
	minute := fx.now.Unix() / 60
	if minute == d.lastRuleMinute {
		return
	}
	d.lastRuleMinute = minute
	for key, before := range d.bpTexts {
		subject := d.commandSubjectLocked(ruleKey(key), fx.now)
		text := macro.ResolveBusinessRule(subject.host, subject.service, d.userMacros)
		if text == before {
			continue
		}
		d.bpTexts[key] = text
		node, err := bprule.Parse(text)
		if err != nil {
			fx.warn("a business rule is invalid with the present value of its macros, keeping the previous one", "object", ruleKey(key).String(), "rule", text, "err", err)
			continue
		}
		rule := bprule.CompileFor(key.HostName, node, d.topology)
		if old := d.bpCompiled[key]; old == nil || !slices.Equal(old.Dependencies, rule.Dependencies) {
			fx.warn("the macros of a business rule may not change which objects it is about, keeping the previous one", "object", ruleKey(key).String(), "rule", text)
			continue
		}
		d.bpCompiled[key] = rule
		fx.markBP(key)
	}
}

// markChangedRulesLocked has the rules that a new configuration changed evaluated again. New ones
// wait for the first results.
func (d *Daemon) markChangedRulesLocked(ld *loading, fx *effects) {
	for key, rule := range d.bpCompiled {
		before, now := ld.previousSvcs[key].BPRule, d.svcCfg[key].BPRule
		if key.Description == "" {
			before, now = ld.previousHosts[key.HostName].BPRule, d.hostCfg[key.HostName].BPRule
		}
		if before != "" && before != now && !d.hasPendingDepLocked(rule.Dependencies) {
			fx.markBP(key)
		}
	}
}

// ruleLookup tells rules the state of the objects they are about. A problem counts once it is
// certain: until then, an object keeps the last state that was.
type ruleLookup struct {
	*bprule.Topology // nil: a compiled rule only asks for states
	hosts            map[string]*domain.HostStatus
	svcs             map[domain.ServiceKey]*domain.ServiceStatus
}

func (l ruleLookup) HostState(name string) (domain.HostState, bool) {
	h := l.hosts[name]
	switch {
	case h == nil:
		return domain.HostPending, false
	case h.StateType == domain.StateSoft:
		return h.LastHardState, true
	default:
		return h.State, true
	}
}

func (l ruleLookup) ServiceState(host, desc string) (domain.ServiceState, bool) {
	s := l.svcs[domain.ServiceKey{HostName: host, Description: desc}]
	switch {
	case s == nil:
		return domain.ServicePending, false
	case s.StateType == domain.StateSoft:
		return s.LastHardState, true
	default:
		return s.State, true
	}
}

// state returns the state of an object as a service has it. It reports whether the object has one.
func (l ruleLookup) state(id bprule.NodeID) (domain.ServiceState, bool) {
	if id.IsService() {
		st, ok := l.ServiceState(id.HostName, id.ServiceDesc)
		return st, ok && st != domain.ServicePending
	}
	st, ok := l.HostState(id.HostName)
	if !ok || st == domain.HostPending {
		return domain.ServicePending, false
	}
	if st.IsProblem() {
		return domain.ServiceCritical, true
	}
	return domain.ServiceOK, true
}

func (d *Daemon) ruleLookupLocked() ruleLookup {
	return ruleLookup{hosts: d.hosts, svcs: d.svcs}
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

// evaluateBPRuleLocked gives an object the state of its business rule.
func (d *Daemon) evaluateBPRuleLocked(k domain.ServiceKey, lookup ruleLookup, fx *effects) {
	compiled, key := d.bpCompiled[k], ruleKey(k)
	cfg, _ := d.configLocked(key)
	st, ok := d.statusLocked(key)
	if compiled == nil || !ok {
		return
	}
	if st.pending && d.hasPendingDepLocked(compiled.Dependencies) {
		return
	}
	eval := compiled.Evaluate(lookup)
	output := fmt.Sprintf("BP %s - %s", eval.State.String(), eval.Explanation)
	if cfg.ruleOptions != nil && cfg.ruleOptions.OutputTemplate != "" {
		output = d.ruleOutputLocked(key, cfg.ruleOptions.OutputTemplate, eval.State, compiled, lookup, fx.now)
	}
	code := int(eval.State)
	if key.isHost() {
		code = int(domain.HostStateFromExitCode(code))
	}
	if st.code == code && !st.soft && d.outputLocked(key) == output {
		return
	}
	raw, metrics := rulePerfdata(compiled.Dependencies, lookup)
	if st.svc != nil {
		st.svc.BPExplanation = eval.Explanation
	}
	d.evaluateResultLocked(key, &cfg, &domain.CheckResult{
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		ExitCode:    int(eval.State),
		Output:      output,
		Perfdata:    metrics,
		PerfdataRaw: raw,
		CheckTime:   fx.now,
		Passive:     true,
	}, nil, fx)
}

// ruleOutputLocked makes the output of an object from its business_rule_output_template. What
// "$(" and ")$" surround is repeated for each object of the rule that is not OK. On top of the
// usual macros, $STATUS$, $SHORTSTATUS$ and $FULLNAME$ are the same for hosts and services.
func (d *Daemon) ruleOutputLocked(key checkKey, template string, state domain.ServiceState, rule *bprule.CompiledRule, lookup ruleLookup, now time.Time) string {
	before, each, after := template, "", ""
	repeats := false
	if start := strings.Index(template, "$("); start >= 0 {
		if end := strings.LastIndex(template, ")$"); end >= start+2 {
			before, each, after, repeats = template[:start], template[start+2:end], template[end+2:], true
		}
	}
	var children strings.Builder
	allOK := true
	if repeats {
		for _, id := range rule.Dependencies {
			child, known := lookup.state(id)
			if known && child == domain.ServiceOK {
				continue
			}
			allOK = false
			if !known {
				child = domain.ServiceUnknown
			}
			children.WriteString(d.ruleTextLocked(nodeKey(id), each, child, now))
		}
		if allOK {
			children.WriteString("all checks were successful.")
		}
	}
	return strings.TrimSpace(d.ruleTextLocked(key, before, state, now) + children.String() + d.ruleTextLocked(key, after, state, now))
}

// ruleTextLocked resolves the macros of a piece of template for an object.
func (d *Daemon) ruleTextLocked(key checkKey, text string, state domain.ServiceState, now time.Time) string {
	if !strings.ContainsRune(text, '$') {
		return text
	}
	status, fullName := state.String(), key.hostName+"/"+key.svcDesc
	if key.isHost() {
		status, fullName = domain.HostStateFromExitCode(int(state)).String(), key.hostName
	}
	text = strings.NewReplacer("$STATUS$", status, "$SHORTSTATUS$", status[:1], "$FULLNAME$", fullName).Replace(text)
	subject := d.commandSubjectLocked(key, now)
	return macro.Resolve(text, macro.Context{
		Host:          subject.host,
		HostStatus:    d.materializedHostCopyLocked(subject.hostStatus, true, true),
		Service:       subject.service,
		ServiceStatus: d.materializedSvcCopyLocked(subject.serviceStatus, true, true),
		OnDemand:      lockedOnDemandLookup{d: d},
		UserMacros:    d.userMacros,
		Location:      d.location,
		Now:           now,
	})
}

// evaluateDirtyBPRulesLocked evaluates the marked business rules, then those that depend on the
// ones whose state changed.
func (d *Daemon) evaluateDirtyBPRulesLocked(fx *effects) {
	if len(fx.dirtyBPs) == 0 {
		return
	}
	defer func() { fx.dirtyBPs = nil }()
	lookup := d.ruleLookupLocked()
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
	lookup := d.ruleLookupLocked()
	return slices.ContainsFunc(deps, func(id bprule.NodeID) bool {
		_, known := lookup.state(id)
		_, exists := d.statusLocked(nodeKey(id))
		return exists && !known
	})
}

// rulePerfdata counts the objects of a business rule by state.
func rulePerfdata(deps []bprule.NodeID, lookup ruleLookup) (string, []domain.PerfMetric) {
	if len(deps) == 0 {
		return "", nil
	}
	metrics := []domain.PerfMetric{{Label: "ok"}, {Label: "warn"}, {Label: "crit"}, {Label: "unk"}}
	for _, id := range deps {
		state, known := lookup.state(id)
		if !known {
			state = domain.ServiceUnknown
		}
		metrics[int(state)].Value++
	}
	raw := make([]string, len(metrics))
	for i, m := range metrics {
		raw[i] = fmt.Sprintf("%s=%d", m.Label, int(m.Value))
	}
	return strings.Join(raw, " "), metrics
}

// causesHandledLocked reports whether business_rule_smart_notifications holds back the problem of
// an object: somebody already takes care of each of its causes.
func (d *Daemon) causesHandledLocked(key checkKey) bool {
	cfg, _ := d.configLocked(key)
	if cfg.ruleOptions == nil || !cfg.ruleOptions.SmartNotifications {
		return false
	}
	st, ok := d.statusLocked(key)
	if !ok || !st.problem {
		return false
	}
	causes := st.sourceProblems()
	for _, name := range causes {
		cause, found := d.objectNamedLocked(name)
		if !found {
			return false
		}
		cst, _ := d.statusLocked(cause)
		inDowntime := *cst.inDowntime || (d.hosts[cause.hostName] != nil && d.hosts[cause.hostName].InDowntime)
		if !*cst.acknowledged && (!cfg.ruleOptions.DowntimeAsAck || !inDowntime) {
			return false
		}
	}
	return len(causes) > 0
}

// objectNamedLocked returns the object that "host" or "host/service" designates.
func (d *Daemon) objectNamedLocked(name string) (checkKey, bool) {
	if _, ok := d.hosts[name]; ok {
		return hostCheckKey(name), true
	}
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		key := domain.ServiceKey{HostName: name[:i], Description: name[i+1:]}
		if _, ok := d.svcs[key]; ok {
			return serviceCheckKey(key), true
		}
	}
	return checkKey{}, false
}
