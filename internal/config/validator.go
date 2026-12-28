// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/trigger"
)

func commandNameOf(spec string) string {
	name, _, _ := strings.Cut(spec, "!")
	return strings.TrimSpace(name)
}

// Validate checks cross-object references, circular host parents, bp_rule syntax,
// and emits structured errors and warnings.
func Validate(cfg *CompiledConfig) ([]ValidationIssue, []ValidationIssue) {
	var errs, warns []ValidationIssue

	addErr := func(obj, msg string) {
		errs = append(errs, ValidationIssue{Severity: "error", Object: obj, Message: msg})
	}
	addWarn := func(obj, msg string) {
		warns = append(warns, ValidationIssue{Severity: "warning", Object: obj, Message: msg})
	}

	// Validate hosts (parallelized across cores on large topologies).
	validateHost := func(name string, h domain.Host, pushErr, pushWarn func(obj, msg string)) {
		if h.CheckCommand != "" {
			cmdName := commandNameOf(h.CheckCommand)
			if _, ok := cfg.Commands[cmdName]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown check_command %q", cmdName))
			}
		} else if h.ActiveChecksEnabled {
			pushWarn("host:"+name, "active_checks_enabled=1 without check_command")
		}
		if h.CheckPeriod != "" {
			if _, ok := cfg.TimePeriod[h.CheckPeriod]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown check_period %q", h.CheckPeriod))
			}
		}
		if h.NotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[h.NotificationPeriod]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown notification_period %q", h.NotificationPeriod))
			}
		}
		for _, p := range h.Parents {
			if p == name {
				pushErr("host:"+name, "host cannot list itself as a parent")
			} else if _, ok := cfg.Hosts[p]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown parent host %q", p))
			}
		}
		for _, c := range h.Contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range h.ContactGroups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
		if _, ok := cfg.Realms[h.Realm]; !ok {
			pushErr("host:"+name, fmt.Sprintf("unknown realm %q", h.Realm))
		}
		if h.EventHandler != "" {
			cmdName := commandNameOf(h.EventHandler)
			if _, ok := cfg.Commands[cmdName]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown event_handler %q", cmdName))
			}
		}
		for _, cm := range h.CheckModulations {
			if _, ok := cfg.CheckMods[cm]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown check_modulation %q", cm))
			}
		}
		for _, rm := range h.ResultModulations {
			if _, ok := cfg.ResultMods[rm]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown result_modulation %q", rm))
			}
		}
		for _, bm := range h.BIModulations {
			if _, ok := cfg.BIMods[bm]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown business_impact_modulation %q", bm))
			}
		}
		for _, mm := range h.MacroModulations {
			if _, ok := cfg.MacroMods[mm]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown macro_modulation %q", mm))
			}
		}
		for _, tr := range h.Triggers {
			if _, ok := cfg.Triggers[tr]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown trigger %q", tr))
			}
		}
	}

	workers := runtime.GOMAXPROCS(0)
	if len(cfg.Hosts) < 1024 || workers <= 1 {
		for name, h := range cfg.Hosts {
			validateHost(name, h, addErr, addWarn)
		}
	} else {
		hostNames := make([]string, 0, len(cfg.Hosts))
		for name := range cfg.Hosts {
			hostNames = append(hostNames, name)
		}
		wErrs := make([][]ValidationIssue, workers)
		wWarns := make([][]ValidationIssue, workers)
		chunk := (len(hostNames) + workers - 1) / workers
		var wg sync.WaitGroup
		for w := range workers {
			lo := w * chunk
			if lo >= len(hostNames) {
				break
			}
			hi := lo + chunk
			if hi > len(hostNames) {
				hi = len(hostNames)
			}
			wg.Add(1)
			go func(id, start, end int) {
				defer wg.Done()
				pErr := func(obj, msg string) {
					wErrs[id] = append(wErrs[id], ValidationIssue{Severity: "error", Object: obj, Message: msg})
				}
				pWarn := func(obj, msg string) {
					wWarns[id] = append(wWarns[id], ValidationIssue{Severity: "warning", Object: obj, Message: msg})
				}
				for i := start; i < end; i++ {
					name := hostNames[i]
					validateHost(name, cfg.Hosts[name], pErr, pWarn)
				}
			}(w, lo, hi)
		}
		wg.Wait()
		for w := range workers {
			errs = append(errs, wErrs[w]...)
			warns = append(warns, wWarns[w]...)
		}
	}

	// Detect circular host parent chains.
	if cycle := detectParentCycle(cfg.Hosts); len(cycle) > 0 {
		addErr("hosts", fmt.Sprintf("circular host parent relationship: %s", strings.Join(cycle, " -> ")))
	}

	// Validate services (parallelized across cores; lazy object label avoids 2M+ heap allocs on valid services).
	validateService := func(key domain.ServiceKey, s domain.Service, pushErr, pushWarn func(obj, msg string)) {
		obj := ""
		getObj := func() string {
			if obj == "" {
				obj = "service:" + key.String()
			}
			return obj
		}
		if _, ok := cfg.Hosts[s.HostName]; !ok {
			pushErr(getObj(), fmt.Sprintf("unknown host %q", s.HostName))
		}
		if s.BPRule != "" {
			if _, err := bprule.Parse(s.BPRule); err != nil {
				pushErr(getObj(), fmt.Sprintf("invalid bp_rule %q: %v", s.BPRule, err))
			}
		} else if s.CheckCommand != "" {
			cmdName := commandNameOf(s.CheckCommand)
			if _, ok := cfg.Commands[cmdName]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown check_command %q", cmdName))
			}
		} else if s.ActiveChecksEnabled {
			pushWarn(getObj(), "active service has neither check_command nor bp_rule")
		}
		if s.CheckPeriod != "" {
			if _, ok := cfg.TimePeriod[s.CheckPeriod]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown check_period %q", s.CheckPeriod))
			}
		}
		if s.NotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[s.NotificationPeriod]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown notification_period %q", s.NotificationPeriod))
			}
		}
		for _, c := range s.Contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range s.ContactGroups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
		if s.MaxCheckAttempts < 1 {
			pushErr(getObj(), "max_check_attempts must be >= 1")
		}
		if s.EventHandler != "" {
			cmdName := commandNameOf(s.EventHandler)
			if _, ok := cfg.Commands[cmdName]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown event_handler %q", cmdName))
			}
		}
		for _, cm := range s.CheckModulations {
			if _, ok := cfg.CheckMods[cm]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown check_modulation %q", cm))
			}
		}
		for _, rm := range s.ResultModulations {
			if _, ok := cfg.ResultMods[rm]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown result_modulation %q", rm))
			}
		}
		for _, bm := range s.BIModulations {
			if _, ok := cfg.BIMods[bm]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown business_impact_modulation %q", bm))
			}
		}
		for _, mm := range s.MacroModulations {
			if _, ok := cfg.MacroMods[mm]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown macro_modulation %q", mm))
			}
		}
		for _, tr := range s.Triggers {
			if _, ok := cfg.Triggers[tr]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown trigger %q", tr))
			}
		}
	}

	if len(cfg.Services) < 2048 || workers <= 1 {
		for key, s := range cfg.Services {
			validateService(key, s, addErr, addWarn)
		}
	} else {
		svcKeys := make([]domain.ServiceKey, 0, len(cfg.Services))
		for k := range cfg.Services {
			svcKeys = append(svcKeys, k)
		}
		wErrs := make([][]ValidationIssue, workers)
		wWarns := make([][]ValidationIssue, workers)
		chunk := (len(svcKeys) + workers - 1) / workers
		var wg sync.WaitGroup
		for w := range workers {
			lo := w * chunk
			if lo >= len(svcKeys) {
				break
			}
			hi := lo + chunk
			if hi > len(svcKeys) {
				hi = len(svcKeys)
			}
			wg.Add(1)
			go func(id, start, end int) {
				defer wg.Done()
				pErr := func(obj, msg string) {
					wErrs[id] = append(wErrs[id], ValidationIssue{Severity: "error", Object: obj, Message: msg})
				}
				pWarn := func(obj, msg string) {
					wWarns[id] = append(wWarns[id], ValidationIssue{Severity: "warning", Object: obj, Message: msg})
				}
				for i := start; i < end; i++ {
					k := svcKeys[i]
					validateService(k, cfg.Services[k], pErr, pWarn)
				}
			}(w, lo, hi)
		}
		wg.Wait()
		for w := range workers {
			errs = append(errs, wErrs[w]...)
			warns = append(warns, wWarns[w]...)
		}
	}

	// Validate contacts notification commands.
	for cname, c := range cfg.Contacts {
		for _, cmd := range c.HostNotificationCommands {
			cmdName := commandNameOf(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr("contact:"+cname, fmt.Sprintf("unknown host_notification_command %q", cmdName))
			}
		}
		for _, cmd := range c.ServiceNotificationCommands {
			cmdName := commandNameOf(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr("contact:"+cname, fmt.Sprintf("unknown service_notification_command %q", cmdName))
			}
		}
		for _, nw := range c.NotificationWays {
			if _, ok := cfg.NotificationWays[nw]; !ok {
				addErr("contact:"+cname, fmt.Sprintf("unknown notificationway %q", nw))
			}
		}
	}

	// Validate notificationways.
	for name, nw := range cfg.NotificationWays {
		obj := "notificationway:" + name
		if nw.HostNotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[nw.HostNotificationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown host_notification_period %q", nw.HostNotificationPeriod))
			}
		}
		if nw.ServiceNotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[nw.ServiceNotificationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown service_notification_period %q", nw.ServiceNotificationPeriod))
			}
		}
		for _, cmd := range nw.HostNotificationCommands {
			cmdName := commandNameOf(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr(obj, fmt.Sprintf("unknown host_notification_command %q", cmdName))
			}
		}
		for _, cmd := range nw.ServiceNotificationCommands {
			cmdName := commandNameOf(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr(obj, fmt.Sprintf("unknown service_notification_command %q", cmdName))
			}
		}
		if nw.MinBusinessImpact < domain.ImpactMinimal || nw.MinBusinessImpact > domain.ImpactCritical {
			addErr(obj, fmt.Sprintf("min_business_impact %d out of range (0..5)", nw.MinBusinessImpact))
		}
	}

	// Validate triggers.
	for name, tr := range cfg.Triggers {
		obj := "trigger:" + name
		if err := trigger.ValidateTrigger(tr); err != nil {
			addErr(obj, err.Error())
		}
	}

	// Validate modulations.
	for name, cm := range cfg.CheckMods {
		obj := "checkmodulation:" + name
		if cm.CheckCommand == "" {
			addErr(obj, "missing check_command")
		} else {
			cmdName := commandNameOf(cm.CheckCommand)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr(obj, fmt.Sprintf("unknown check_command %q", cmdName))
			}
		}
		if cm.CheckPeriod != "" {
			if _, ok := cfg.TimePeriod[cm.CheckPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown check_period %q", cm.CheckPeriod))
			}
		}
	}
	for name, rm := range cfg.ResultMods {
		obj := "resultmodulation:" + name
		if len(rm.ExitCodesMatch) == 0 {
			addErr(obj, "missing exit_codes_match")
		}
		if rm.ModulationPeriod != "" {
			if _, ok := cfg.TimePeriod[rm.ModulationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown modulation_period %q", rm.ModulationPeriod))
			}
		}
	}
	for name, bm := range cfg.BIMods {
		obj := "businessimpactmodulation:" + name
		if bm.BusinessImpact < domain.ImpactMinimal || bm.BusinessImpact > domain.ImpactCritical {
			addErr(obj, fmt.Sprintf("business_impact %d out of range (0..5)", bm.BusinessImpact))
		}
		if bm.ModulationPeriod != "" {
			if _, ok := cfg.TimePeriod[bm.ModulationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown modulation_period %q", bm.ModulationPeriod))
			}
		}
	}
	for name, mm := range cfg.MacroMods {
		obj := "macromodulation:" + name
		if mm.ModulationPeriod != "" {
			if _, ok := cfg.TimePeriod[mm.ModulationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown modulation_period %q", mm.ModulationPeriod))
			}
		}
		if len(mm.Macros) == 0 {
			addWarn(obj, "macromodulation defines no _MACRO overrides")
		}
	}

	// Validate discovery rules.
	for _, dr := range cfg.DiscoveryRules {
		obj := "discoveryrule:" + dr.Name
		if dr.HostTemplate != "" && !cfg.HostTemplates[dr.HostTemplate] {
			addErr(obj, fmt.Sprintf("unknown host_template %q", dr.HostTemplate))
		}
		if dr.Realm != "" {
			if _, ok := cfg.Realms[dr.Realm]; !ok {
				addErr(obj, fmt.Sprintf("unknown realm %q", dr.Realm))
			}
		}
	}

	// Validate dependencies.
	for _, sd := range cfg.ServiceDeps {
		if _, ok := cfg.Services[domain.ServiceKey{HostName: sd.HostName, Description: sd.ServiceDescription}]; !ok {
			addWarn("servicedependency", fmt.Sprintf("master service %s/%s not found", sd.HostName, sd.ServiceDescription))
		}
		if _, ok := cfg.Services[domain.ServiceKey{HostName: sd.DependentHostName, Description: sd.DependentServiceDescription}]; !ok {
			addWarn("servicedependency", fmt.Sprintf("dependent service %s/%s not found", sd.DependentHostName, sd.DependentServiceDescription))
		}
	}

	if len(cfg.Hosts) == 0 {
		addWarn("config", "configuration contains no hosts")
	}
	return errs, warns
}

func detectParentCycle(hosts map[string]domain.Host) []string {
	// 0=unvisited, 1=visiting, 2=visited
	state := make(map[string]int, len(hosts))
	var stack []string

	var dfs func(name string) []string
	dfs = func(name string) []string {
		state[name] = 1
		stack = append(stack, name)
		for _, p := range hosts[name].Parents {
			if _, ok := hosts[p]; !ok {
				continue
			}
			if state[p] == 1 {
				for i, s := range stack {
					if s == p {
						return append(append([]string(nil), stack[i:]...), p)
					}
				}
			}
			if state[p] == 0 {
				if cycle := dfs(p); len(cycle) > 0 {
					return cycle
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = 2
		return nil
	}

	for name := range hosts {
		if state[name] == 0 {
			if cycle := dfs(name); len(cycle) > 0 {
				return cycle
			}
		}
	}
	return nil
}
