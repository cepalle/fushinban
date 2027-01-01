// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/trigger"
)

var (
	validHostNotifOpts    = map[string]bool{"d": true, "u": true, "r": true, "f": true, "s": true, "n": true, "none": true, "a": true, "all": true}
	validServiceNotifOpts = map[string]bool{"w": true, "u": true, "c": true, "r": true, "f": true, "s": true, "n": true, "none": true, "a": true, "all": true}
	validHostStateOpts    = map[string]bool{"o": true, "d": true, "u": true, "n": true, "none": true, "a": true, "all": true}
	validServiceStateOpts = map[string]bool{"o": true, "w": true, "u": true, "c": true, "n": true, "none": true, "a": true, "all": true}
	validHostInitialState = map[string]bool{"o": true, "d": true, "u": true, "up": true, "down": true, "unreachable": true}
	validSvcInitialState  = map[string]bool{"o": true, "w": true, "u": true, "c": true, "ok": true, "warning": true, "unknown": true, "critical": true}
	validHostEscOpts      = map[string]bool{"d": true, "u": true, "r": true, "n": true, "none": true, "a": true, "all": true}
	validServiceEscOpts   = map[string]bool{"w": true, "u": true, "c": true, "r": true, "n": true, "none": true, "a": true, "all": true}
	validHostDepCrit      = map[string]bool{"o": true, "d": true, "u": true, "p": true, "n": true, "none": true, "a": true, "all": true}
	validServiceDepCrit   = map[string]bool{"o": true, "w": true, "u": true, "c": true, "p": true, "n": true, "none": true, "a": true, "all": true}
)

func validateStalkingOptionLetters(opts []string, allowed map[string]bool, field string, getObj func() string, pushErr func(obj, msg string)) {
	for _, raw := range opts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if tok == "N" {
			// Nagios 4.4 uppercase 'N' means stalk on notifications (distinct from lowercase 'n' = none).
			continue
		}
		if !allowed[strings.ToLower(tok)] {
			pushErr(getObj(), fmt.Sprintf("invalid %s option %q", field, raw))
		}
	}
}

func validateOptionLetters(opts []string, allowed map[string]bool, field string, getObj func() string, pushErr func(obj, msg string)) {
	for _, raw := range opts {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if tok == "" {
			continue
		}
		if !allowed[tok] {
			pushErr(getObj(), fmt.Sprintf("invalid %s option %q", field, raw))
		}
	}
}

func commandNameOf(spec string) string {
	name, _, _ := strings.Cut(spec, "!")
	return strings.TrimSpace(name)
}

func issueWithLoc(cfg *CompiledConfig, severity, obj, msg string) ValidationIssue {
	issue := ValidationIssue{Severity: severity, Object: obj, Message: msg}
	if cfg != nil && cfg.locations != nil {
		if loc, ok := cfg.locations[obj]; ok {
			issue.File = loc.File
			issue.Line = loc.Line
		}
	}
	return issue
}

// Validate checks cross-object references, circular host parents, bp_rule syntax,
// and emits structured errors and warnings.
func Validate(cfg *CompiledConfig) ([]ValidationIssue, []ValidationIssue) {
	var errs, warns []ValidationIssue

	addErr := func(obj, msg string) {
		errs = append(errs, issueWithLoc(cfg, "error", obj, msg))
	}
	addWarn := func(obj, msg string) {
		warns = append(warns, issueWithLoc(cfg, "warning", obj, msg))
	}

	workers := runtime.GOMAXPROCS(0)
	validateHosts(cfg, workers, &errs, &warns, addErr, addWarn)
	validateServices(cfg, workers, &errs, &warns, addErr, addWarn)
	validateContactsAndWays(cfg, addErr)
	validateTimePeriods(cfg, addErr)
	validateCommandsAndRules(cfg, addErr, addWarn)
	validateDependencies(cfg, addErr, addWarn)
	validateBusinessRules(cfg, addErr, addWarn)
	validateGroupsAndRealms(cfg, addErr)
	validateEscalations(cfg, addErr)
	validateIllegalObjectNames(cfg, addErr)

	if len(cfg.Hosts) == 0 {
		addWarn("config", "configuration contains no hosts")
	}
	return errs, warns
}

func validateIllegalObjectNames(cfg *CompiledConfig, addErr func(obj, msg string)) {
	illegal := cfg.GlobalSettings.IllegalObjectNameChars
	if illegal == "" {
		return
	}
	check := func(obj, name string) {
		if idx := strings.IndexAny(name, illegal); idx >= 0 {
			addErr(obj, fmt.Sprintf("object name %q contains illegal character %q (illegal_object_name_chars)", name, name[idx]))
		}
	}
	for name := range cfg.Hosts {
		check("host:"+name, name)
	}
	for k := range cfg.Services {
		check("service:"+k.String(), k.Description)
	}
	for name := range cfg.Contacts {
		check("contact:"+name, name)
	}
	for name := range cfg.ContactGrp {
		check("contactgroup:"+name, name)
	}
	for name := range cfg.HostGrp {
		check("hostgroup:"+name, name)
	}
	for name := range cfg.ServiceGrp {
		check("servicegroup:"+name, name)
	}
	for name := range cfg.Commands {
		check("command:"+name, name)
	}
	for name := range cfg.TimePeriod {
		check("timeperiod:"+name, name)
	}
	for name := range cfg.Realms {
		check("realm:"+name, name)
	}
}

func validateHosts(cfg *CompiledConfig, workers int, errs, warns *[]ValidationIssue, addErr, addWarn func(obj, msg string)) {
	validateHost := func(name string, h domain.Host, pushErr, pushWarn func(obj, msg string)) {
		if h.BPRule != "" {
			// see validateBusinessRules
		} else if h.CheckCommand != "" {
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
		validateObjectOptions(cfg, &h.ObjectOptions, validHostStateOpts, func() string { return "host:" + name }, pushErr)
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
		if h.MaxCheckAttempts < 1 {
			pushErr("host:"+name, "max_check_attempts must be >= 1")
		}
		if h.ActiveChecksEnabled && h.CheckInterval <= 0 {
			pushErr("host:"+name, "check_interval must be > 0 when active_checks_enabled=1")
		}
		if h.RetryInterval < 0 {
			pushErr("host:"+name, "retry_interval must be >= 0")
		}
		if h.CheckTimeout < 0 {
			pushErr("host:"+name, "fushinban_check_timeout must be >= 0")
		}
		if h.NotificationInterval < 0 {
			pushErr("host:"+name, "notification_interval must be >= 0")
		}
		if h.FirstNotifDelay < 0 {
			pushErr("host:"+name, "first_notification_delay must be >= 0")
		}
		if h.FreshnessThreshold < 0 {
			pushErr("host:"+name, "freshness_threshold must be >= 0")
		}
		if h.LowFlapThreshold < 0 || h.HighFlapThreshold < 0 || h.LowFlapThreshold > h.HighFlapThreshold {
			pushErr("host:"+name, fmt.Sprintf("invalid flap thresholds (low=%g, high=%g): require 0 <= low <= high", h.LowFlapThreshold, h.HighFlapThreshold))
		}
		if h.SLATarget < 0 || h.SLATarget > 100 {
			pushErr("host:"+name, fmt.Sprintf("invalid fushinban_sla_target %g: must be between 0 and 100", h.SLATarget))
		}
		if h.SLAWarningMargin < 0 || h.SLAWarningMargin > 100 {
			pushErr("host:"+name, fmt.Sprintf("invalid fushinban_sla_warning_margin %g: must be between 0 and 100", h.SLAWarningMargin))
		}
		if err := sla.ValidateWindow(h.SLAWindow); err != nil {
			pushErr("host:"+name, err.Error())
		}
		if h.SLAPeriod != "" {
			if _, ok := cfg.TimePeriod[h.SLAPeriod]; !ok {
				pushErr("host:"+name, fmt.Sprintf("unknown fushinban_sla_period %q", h.SLAPeriod))
			}
		}
		validateOptionLetters(h.NotificationOptions, validHostNotifOpts, "notification_options", func() string { return "host:" + name }, pushErr)
		validateOptionLetters(h.FlapDetectionOptions, validHostStateOpts, "flap_detection_options", func() string { return "host:" + name }, pushErr)
		validateStalkingOptionLetters(h.StalkingOptions, validHostStateOpts, "stalking_options", func() string { return "host:" + name }, pushErr)
		if h.InitialState != "" && !validHostInitialState[strings.ToLower(strings.TrimSpace(h.InitialState))] {
			pushErr("host:"+name, fmt.Sprintf("invalid initial_state %q", h.InitialState))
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
			hi := min(lo+chunk, len(hostNames))
			wg.Add(1)
			go func(id, start, end int) {
				defer wg.Done()
				pErr := func(obj, msg string) {
					wErrs[id] = append(wErrs[id], issueWithLoc(cfg, "error", obj, msg))
				}
				pWarn := func(obj, msg string) {
					wWarns[id] = append(wWarns[id], issueWithLoc(cfg, "warning", obj, msg))
				}
				for i := start; i < end; i++ {
					name := hostNames[i]
					validateHost(name, cfg.Hosts[name], pErr, pWarn)
				}
			}(w, lo, hi)
		}
		wg.Wait()
		for w := range workers {
			*errs = append(*errs, wErrs[w]...)
			*warns = append(*warns, wWarns[w]...)
		}
	}

	// Detect circular host parent chains.
	if cycle := detectParentCycle(cfg.Hosts); len(cycle) > 0 {
		addErr("hosts", fmt.Sprintf("circular host parent relationship: %s", strings.Join(cycle, " -> ")))
	}
}

func validateObjectOptions(cfg *CompiledConfig, o *domain.ObjectOptions, states map[string]bool, getObj func() string, pushErr func(obj, msg string)) {
	checkPeriod := func(directive, name string) {
		if _, ok := cfg.TimePeriod[name]; name != "" && !ok {
			pushErr(getObj(), fmt.Sprintf("unknown %s %q", directive, name))
		}
	}
	checkPeriod("maintenance_period", o.MaintenancePeriod)
	checkPeriod("event_handler_period", o.EventHandlerPeriod)
	if m := o.MaintenanceCheck; m != nil {
		checkPeriod("maintenance_check_period", m.Period)
		if name := commandNameOf(m.Command); cfg.Commands[name].Name == "" {
			pushErr(getObj(), fmt.Sprintf("unknown maintenance_check_command %q", name))
		}
	}
	if s := o.Snapshot; s != nil {
		checkPeriod("snapshot_period", s.Period)
		if name := commandNameOf(s.Command); cfg.Commands[name].Name == "" {
			pushErr(getObj(), fmt.Sprintf("unknown snapshot_command %q", name))
		}
		validateOptionLetters(s.Criteria, states, "snapshot_criteria", getObj, pushErr)
	}
}

func validateServices(cfg *CompiledConfig, workers int, errs, warns *[]ValidationIssue, addErr, addWarn func(obj, msg string)) {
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
			// see validateBusinessRules
		} else if s.CheckCommand != "" {
			cmdName := commandNameOf(s.CheckCommand)
			if _, ok := cfg.Commands[cmdName]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown check_command %q", cmdName))
			}
		} else if s.ActiveChecksEnabled {
			pushWarn(getObj(), "active service has no check_command")
		}
		if s.SLATarget < 0 || s.SLATarget > 100 {
			pushErr(getObj(), fmt.Sprintf("invalid fushinban_sla_target %g: must be between 0 and 100", s.SLATarget))
		}
		if s.SLAWarningMargin < 0 || s.SLAWarningMargin > 100 {
			pushErr(getObj(), fmt.Sprintf("invalid fushinban_sla_warning_margin %g: must be between 0 and 100", s.SLAWarningMargin))
		}
		if err := sla.ValidateWindow(s.SLAWindow); err != nil {
			pushErr(getObj(), err.Error())
		}
		if s.SLAPeriod != "" {
			if _, ok := cfg.TimePeriod[s.SLAPeriod]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown fushinban_sla_period %q", s.SLAPeriod))
			}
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
		validateObjectOptions(cfg, &s.ObjectOptions, validServiceStateOpts, getObj, pushErr)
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
		if s.ActiveChecksEnabled && s.CheckInterval <= 0 {
			pushErr(getObj(), "check_interval must be > 0 when active_checks_enabled=1")
		}
		if s.RetryInterval < 0 {
			pushErr(getObj(), "retry_interval must be >= 0")
		}
		if s.CheckTimeout < 0 {
			pushErr(getObj(), "fushinban_check_timeout must be >= 0")
		}
		if s.NotificationInterval < 0 {
			pushErr(getObj(), "notification_interval must be >= 0")
		}
		if s.FirstNotifDelay < 0 {
			pushErr(getObj(), "first_notification_delay must be >= 0")
		}
		if s.FreshnessThreshold < 0 {
			pushErr(getObj(), "freshness_threshold must be >= 0")
		}
		if s.LowFlapThreshold < 0 || s.HighFlapThreshold < 0 || s.LowFlapThreshold > s.HighFlapThreshold {
			pushErr(getObj(), fmt.Sprintf("invalid flap thresholds (low=%g, high=%g): require 0 <= low <= high", s.LowFlapThreshold, s.HighFlapThreshold))
		}
		if s.Realm != "" {
			if _, ok := cfg.Realms[s.Realm]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown realm %q", s.Realm))
			}
		}
		validateOptionLetters(s.NotificationOptions, validServiceNotifOpts, "notification_options", getObj, pushErr)
		validateOptionLetters(s.FlapDetectionOptions, validServiceStateOpts, "flap_detection_options", getObj, pushErr)
		validateStalkingOptionLetters(s.StalkingOptions, validServiceStateOpts, "stalking_options", getObj, pushErr)
		for _, p := range s.Parents {
			if p == key {
				pushErr(getObj(), "service cannot list itself as a parent")
			} else if _, ok := cfg.Services[p]; !ok {
				pushErr(getObj(), fmt.Sprintf("unknown parent service %q", p.String()))
			}
		}
		if s.InitialState != "" && !validSvcInitialState[strings.ToLower(strings.TrimSpace(s.InitialState))] {
			pushErr(getObj(), fmt.Sprintf("invalid initial_state %q", s.InitialState))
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
			hi := min(lo+chunk, len(svcKeys))
			wg.Add(1)
			go func(id, start, end int) {
				defer wg.Done()
				pErr := func(obj, msg string) {
					wErrs[id] = append(wErrs[id], issueWithLoc(cfg, "error", obj, msg))
				}
				pWarn := func(obj, msg string) {
					wWarns[id] = append(wWarns[id], issueWithLoc(cfg, "warning", obj, msg))
				}
				for i := start; i < end; i++ {
					k := svcKeys[i]
					validateService(k, cfg.Services[k], pErr, pWarn)
				}
			}(w, lo, hi)
		}
		wg.Wait()
		for w := range workers {
			*errs = append(*errs, wErrs[w]...)
			*warns = append(*warns, wWarns[w]...)
		}
	}
}

func validateContactsAndWays(cfg *CompiledConfig, addErr func(obj, msg string)) {
	for cname, c := range cfg.Contacts {
		obj := "contact:" + cname
		if c.HostNotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[c.HostNotificationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown host_notification_period %q", c.HostNotificationPeriod))
			}
		}
		if c.ServiceNotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[c.ServiceNotificationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown service_notification_period %q", c.ServiceNotificationPeriod))
			}
		}
		validateOptionLetters(c.HostNotificationOptions, validHostNotifOpts, "host_notification_options", func() string { return obj }, addErr)
		validateOptionLetters(c.ServiceNotificationOptions, validServiceNotifOpts, "service_notification_options", func() string { return obj }, addErr)
		for _, cmd := range c.HostNotificationCommands {
			cmdName := commandNameOf(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr(obj, fmt.Sprintf("unknown host_notification_command %q", cmdName))
			}
		}
		for _, cmd := range c.ServiceNotificationCommands {
			cmdName := commandNameOf(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr(obj, fmt.Sprintf("unknown service_notification_command %q", cmdName))
			}
		}
		for _, nw := range c.NotificationWays {
			if _, ok := cfg.NotificationWays[nw]; !ok {
				addErr(obj, fmt.Sprintf("unknown notificationway %q", nw))
			}
		}
	}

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
		validateOptionLetters(nw.HostNotificationOptions, validHostNotifOpts, "host_notification_options", func() string { return obj }, addErr)
		validateOptionLetters(nw.ServiceNotificationOptions, validServiceNotifOpts, "service_notification_options", func() string { return obj }, addErr)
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
}

func validateTimePeriods(cfg *CompiledConfig, addErr func(obj, msg string)) {
	for name, tp := range cfg.TimePeriod {
		obj := "timeperiod:" + name
		for _, ex := range tp.Exclude {
			if ex == name {
				addErr(obj, "timeperiod cannot exclude itself")
			} else if _, ok := cfg.TimePeriod[ex]; !ok {
				addErr(obj, fmt.Sprintf("unknown excluded timeperiod %q", ex))
			}
		}
	}
	if cycle := detectReferenceCycle(cfg.TimePeriod, func(o domain.TimePeriod) []string { return o.Exclude }); len(cycle) > 0 {
		addErr("timeperiods", fmt.Sprintf("circular timeperiod exclusion: %s", strings.Join(cycle, " -> ")))
	}
}

func validateCommandsAndRules(cfg *CompiledConfig, addErr, addWarn func(obj, msg string)) {
	gs := &cfg.GlobalSettings
	for _, c := range [][2]string{
		{"global_host_event_handler", gs.GlobalHostEventHandler},
		{"global_service_event_handler", gs.GlobalServiceEventHandler},
		{"ocsp_command", gs.OCSPCommand},
		{"ochp_command", gs.OCHPCommand},
		{"host_perfdata_command", gs.HostPerfdata.Command},
		{"host_perfdata_file_processing_command", gs.HostPerfdata.ProcessingCommand},
		{"service_perfdata_command", gs.ServicePerfdata.Command},
		{"service_perfdata_file_processing_command", gs.ServicePerfdata.ProcessingCommand},
	} {
		if name := commandNameOf(c[1]); name != "" {
			if _, ok := cfg.Commands[name]; !ok {
				addWarn("global", fmt.Sprintf("%s names an unknown command: %q", c[0], name))
			}
		}
	}
	for name, cmd := range cfg.Commands {
		if _, err := macro.SplitCommandLine(cmd.CommandLine); err != nil {
			addErr("command:"+name, fmt.Sprintf("invalid command_line syntax: %v", err))
		}
	}

	for name, tr := range cfg.Triggers {
		obj := "trigger:" + name
		if err := trigger.ValidateTrigger(tr); err != nil {
			addErr(obj, err.Error())
		}
	}

	validateSNMPTraps(cfg, addErr, addWarn)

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
		if len(rm.ExitCodesMatch) == 0 && len(rm.ExitCodesTranslate) == 0 && !rm.CriticalIsWarning {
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

	var svcDescsLower map[string]struct{}
	for _, dr := range cfg.DiscoveryRules {
		obj := "discoveryrule:" + dr.Name
		if dr.HostTemplate != "" && !cfg.HostTemplates[dr.HostTemplate] {
			addErr(obj, fmt.Sprintf("unknown fushinban_host_template %q", dr.HostTemplate))
		}
		if dr.Realm != "" {
			if _, ok := cfg.Realms[dr.Realm]; !ok {
				addErr(obj, fmt.Sprintf("unknown realm %q", dr.Realm))
			}
		}
		for _, hg := range dr.AddHostGroups {
			if _, ok := cfg.HostGrp[hg]; !ok {
				addErr(obj, fmt.Sprintf("unknown hostgroup %q in add_hostgroups", hg))
			}
		}
		for _, svcName := range dr.AddServices {
			if strings.TrimSpace(svcName) == "" {
				addErr(obj, "empty service name in add_services")
				continue
			}
			if len(cfg.Services) > 0 {
				if svcDescsLower == nil {
					svcDescsLower = make(map[string]struct{}, 64)
					for k := range cfg.Services {
						svcDescsLower[strings.ToLower(k.Description)] = struct{}{}
					}
				}
				if _, found := svcDescsLower[strings.ToLower(svcName)]; !found {
					addWarn(obj, fmt.Sprintf("fushinban_add_services entry %q does not match any existing service description", svcName))
				}
			}
		}
	}

	for _, sat := range cfg.Satellites {
		if sat.Realm != "" {
			if _, ok := cfg.Realms[sat.Realm]; !ok {
				addErr(string(sat.Role)+":"+sat.Name, fmt.Sprintf("unknown realm %q", sat.Realm))
			}
		}
	}
}

func validateGroupsAndRealms(cfg *CompiledConfig, addErr func(obj, msg string)) {
	checkContacts := func(obj string, contacts, groups []string) {
		for _, c := range contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range groups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
	}
	for hgName, hg := range cfg.HostGrp {
		checkContacts("hostgroup:"+hgName, hg.Contacts, hg.ContactGroups)
		for _, m := range hg.Members {
			if _, ok := cfg.Hosts[m]; !ok {
				addErr("hostgroup:"+hgName, fmt.Sprintf("unknown member host %q", m))
			}
		}
		for _, sub := range hg.HostGroupMembers {
			if sub == hgName {
				addErr("hostgroup:"+hgName, "hostgroup cannot list itself in hostgroup_members")
			} else if _, ok := cfg.HostGrp[sub]; !ok {
				addErr("hostgroup:"+hgName, fmt.Sprintf("unknown hostgroup_members entry %q", sub))
			}
		}
	}
	if cycle := detectReferenceCycle(cfg.HostGrp, func(o domain.HostGroup) []string { return o.HostGroupMembers }); len(cycle) > 0 {
		addErr("hostgroups", fmt.Sprintf("circular hostgroup_members hierarchy: %s", strings.Join(cycle, " -> ")))
	}
	for sgName, sg := range cfg.ServiceGrp {
		checkContacts("servicegroup:"+sgName, sg.Contacts, sg.ContactGroups)
		for _, m := range sg.Members {
			if _, ok := cfg.Services[m]; !ok {
				addErr("servicegroup:"+sgName, fmt.Sprintf("unknown member service %s", m.String()))
			}
		}
		for _, sub := range sg.ServiceGroupMembers {
			if sub == sgName {
				addErr("servicegroup:"+sgName, "servicegroup cannot list itself in servicegroup_members")
			} else if _, ok := cfg.ServiceGrp[sub]; !ok {
				addErr("servicegroup:"+sgName, fmt.Sprintf("unknown servicegroup_members entry %q", sub))
			}
		}
	}
	if cycle := detectReferenceCycle(cfg.ServiceGrp, func(o domain.ServiceGroup) []string { return o.ServiceGroupMembers }); len(cycle) > 0 {
		addErr("servicegroups", fmt.Sprintf("circular servicegroup_members hierarchy: %s", strings.Join(cycle, " -> ")))
	}
	for cgName, cg := range cfg.ContactGrp {
		for _, m := range cg.Members {
			if _, ok := cfg.Contacts[m]; !ok {
				addErr("contactgroup:"+cgName, fmt.Sprintf("unknown member contact %q", m))
			}
		}
		for _, sub := range cg.ContactGroupMembers {
			if sub == cgName {
				addErr("contactgroup:"+cgName, "contactgroup cannot list itself in contactgroup_members")
			} else if _, ok := cfg.ContactGrp[sub]; !ok {
				addErr("contactgroup:"+cgName, fmt.Sprintf("unknown contactgroup_members entry %q", sub))
			}
		}
	}
	if cycle := detectReferenceCycle(cfg.ContactGrp, func(o domain.ContactGroup) []string { return o.ContactGroupMembers }); len(cycle) > 0 {
		addErr("contactgroups", fmt.Sprintf("circular contactgroup_members hierarchy: %s", strings.Join(cycle, " -> ")))
	}
	for rName, r := range cfg.Realms {
		for _, m := range r.RealmMembers {
			if m == rName {
				addErr("realm:"+rName, "realm cannot list itself in realm_members")
			} else if _, ok := cfg.Realms[m]; !ok {
				addErr("realm:"+rName, fmt.Sprintf("unknown realm_members entry %q", m))
			}
		}
	}
	if cycle := detectReferenceCycle(cfg.Realms, func(o domain.Realm) []string { return o.RealmMembers }); len(cycle) > 0 {
		addErr("realms", fmt.Sprintf("circular realm_members hierarchy: %s", strings.Join(cycle, " -> ")))
	}
}

func validateDependencies(cfg *CompiledConfig, addErr, addWarn func(obj, msg string)) {
	for _, hd := range cfg.HostDeps {
		obj := fmt.Sprintf("hostdependency:%s->%s", hd.HostName, hd.DependentHostName)
		if _, ok := cfg.Hosts[hd.HostName]; !ok {
			addErr(obj, fmt.Sprintf("unknown master host %q", hd.HostName))
		}
		if _, ok := cfg.Hosts[hd.DependentHostName]; !ok {
			addErr(obj, fmt.Sprintf("unknown dependent host %q", hd.DependentHostName))
		}
		if hd.DependencyPeriod != "" {
			if _, ok := cfg.TimePeriod[hd.DependencyPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown dependency_period %q", hd.DependencyPeriod))
			}
		}
		validateOptionLetters(hd.ExecutionFailureCriteria, validHostDepCrit, "execution_failure_criteria", func() string { return obj }, addErr)
		validateOptionLetters(hd.NotificationFailureCriteria, validHostDepCrit, "notification_failure_criteria", func() string { return obj }, addErr)
	}
	if cycle := detectHostDepCycle(cfg.HostDeps); len(cycle) > 0 {
		addErr("hostdependencies", fmt.Sprintf("circular hostdependency: %s", strings.Join(cycle, " -> ")))
	}

	for _, sd := range cfg.ServiceDeps {
		obj := fmt.Sprintf("servicedependency:%s/%s->%s/%s", sd.HostName, sd.ServiceDescription, sd.DependentHostName, sd.DependentServiceDescription)
		if _, ok := cfg.Services[domain.ServiceKey{HostName: sd.HostName, Description: sd.ServiceDescription}]; !ok {
			addWarn("servicedependency", fmt.Sprintf("master service %s/%s not found", sd.HostName, sd.ServiceDescription))
		}
		if _, ok := cfg.Services[domain.ServiceKey{HostName: sd.DependentHostName, Description: sd.DependentServiceDescription}]; !ok {
			addWarn("servicedependency", fmt.Sprintf("dependent service %s/%s not found", sd.DependentHostName, sd.DependentServiceDescription))
		}
		if sd.DependencyPeriod != "" {
			if _, ok := cfg.TimePeriod[sd.DependencyPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown dependency_period %q", sd.DependencyPeriod))
			}
		}
		validateOptionLetters(sd.ExecutionFailureCriteria, validServiceDepCrit, "execution_failure_criteria", func() string { return obj }, addErr)
		validateOptionLetters(sd.NotificationFailureCriteria, validServiceDepCrit, "notification_failure_criteria", func() string { return obj }, addErr)
	}
	if cycle := detectServiceDepCycle(cfg.ServiceDeps); len(cycle) > 0 {
		addErr("servicedependencies", fmt.Sprintf("circular servicedependency: %s", strings.Join(cycle, " -> ")))
	}
	if cycle := detectServiceParentCycle(cfg.Services); len(cycle) > 0 {
		addErr("services", fmt.Sprintf("circular service parent relationship: %s", strings.Join(cycle, " -> ")))
	}
}

func detectServiceParentCycle(services map[domain.ServiceKey]domain.Service) []string {
	if len(services) == 0 {
		return nil
	}
	adj := make(map[string][]string)
	for k, s := range services {
		if len(s.Parents) == 0 {
			continue
		}
		from := k.String()
		for _, p := range s.Parents {
			if _, ok := services[p]; ok {
				adj[from] = append(adj[from], p.String())
			}
		}
		sort.Strings(adj[from])
	}
	if len(adj) == 0 {
		return nil
	}
	return detectStringGraphCycle(adj)
}

func validateEscalations(cfg *CompiledConfig, addErr func(obj, msg string)) {
	for _, he := range cfg.HostEscs {
		obj := "hostescalation:" + he.HostName
		if _, ok := cfg.Hosts[he.HostName]; !ok {
			addErr(obj, fmt.Sprintf("unknown host %q", he.HostName))
		}
		if he.FirstNotification < 1 {
			addErr(obj, "first_notification must be >= 1")
		}
		if he.LastNotification < 0 || (he.LastNotification > 0 && he.LastNotification < he.FirstNotification) {
			addErr(obj, fmt.Sprintf("last_notification (%d) must be 0 or >= first_notification (%d)", he.LastNotification, he.FirstNotification))
		}
		if he.EscalationPeriod != "" {
			if _, ok := cfg.TimePeriod[he.EscalationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown escalation_period %q", he.EscalationPeriod))
			}
		}
		for _, c := range he.Contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range he.ContactGroups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
		validateOptionLetters(he.EscalationOptions, validHostEscOpts, "escalation_options", func() string { return obj }, addErr)
	}

	for _, se := range cfg.ServiceEscs {
		obj := fmt.Sprintf("serviceescalation:%s/%s", se.HostName, se.ServiceDescription)
		if _, ok := cfg.Hosts[se.HostName]; !ok {
			addErr(obj, fmt.Sprintf("unknown host %q", se.HostName))
		} else if _, ok := cfg.Services[domain.ServiceKey{HostName: se.HostName, Description: se.ServiceDescription}]; !ok {
			addErr(obj, fmt.Sprintf("unknown service %s/%s", se.HostName, se.ServiceDescription))
		}
		if se.FirstNotification < 1 {
			addErr(obj, "first_notification must be >= 1")
		}
		if se.LastNotification < 0 || (se.LastNotification > 0 && se.LastNotification < se.FirstNotification) {
			addErr(obj, fmt.Sprintf("last_notification (%d) must be 0 or >= first_notification (%d)", se.LastNotification, se.FirstNotification))
		}
		if se.EscalationPeriod != "" {
			if _, ok := cfg.TimePeriod[se.EscalationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown escalation_period %q", se.EscalationPeriod))
			}
		}
		for _, c := range se.Contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range se.ContactGroups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
		validateOptionLetters(se.EscalationOptions, validServiceEscOpts, "escalation_options", func() string { return obj }, addErr)
	}
}

func detectParentCycle(hosts map[string]domain.Host) []string {
	if len(hosts) == 0 {
		return nil
	}
	adj := make(map[string][]string, len(hosts))
	for name, h := range hosts {
		for _, p := range h.Parents {
			if _, ok := hosts[p]; ok {
				adj[name] = append(adj[name], p)
			}
		}
		sort.Strings(adj[name])
	}
	return detectStringGraphCycle(adj)
}

// detectReferenceCycle looks for a cycle between objects that refer to others by name. An object
// that refers to itself is not one: this is reported apart.
func detectReferenceCycle[T any](objects map[string]T, refs func(T) []string) []string {
	adj := make(map[string][]string, len(objects))
	for name, o := range objects {
		for _, ref := range refs(o) {
			if _, ok := objects[ref]; ok && ref != name {
				adj[name] = append(adj[name], ref)
			}
		}
		sort.Strings(adj[name])
	}
	return detectStringGraphCycle(adj)
}

func detectStringGraphCycle(adj map[string][]string) []string {
	type dfsFrame struct {
		node    string
		edgeIdx int
	}

	state := make(map[string]uint8, len(adj))
	posInPath := make(map[string]int, len(adj))
	var path []string
	var frames []dfsFrame

	nodes := make([]string, 0, len(adj))
	for name := range adj {
		nodes = append(nodes, name)
	}
	sort.Strings(nodes)

	for _, start := range nodes {
		if state[start] != 0 {
			continue
		}
		state[start] = 1
		posInPath[start] = len(path)
		path = append(path, start)
		frames = append(frames[:0], dfsFrame{node: start})

		for len(frames) > 0 {
			top := &frames[len(frames)-1]
			edges := adj[top.node]
			if top.edgeIdx < len(edges) {
				next := edges[top.edgeIdx]
				top.edgeIdx++
				switch state[next] {
				case 1:
					idx := posInPath[next]
					return append(append([]string(nil), path[idx:]...), next)
				case 0:
					state[next] = 1
					posInPath[next] = len(path)
					path = append(path, next)
					frames = append(frames, dfsFrame{node: next})
				}
				continue
			}
			state[top.node] = 2
			delete(posInPath, top.node)
			path = path[:len(path)-1]
			frames = frames[:len(frames)-1]
		}
	}
	return nil
}

func detectHostDepCycle(deps []domain.HostDependency) []string {
	if len(deps) == 0 {
		return nil
	}
	adj := make(map[string][]string)
	for _, hd := range deps {
		adj[hd.DependentHostName] = append(adj[hd.DependentHostName], hd.HostName)
	}
	for k := range adj {
		sort.Strings(adj[k])
	}
	return detectStringGraphCycle(adj)
}

func detectServiceDepCycle(deps []domain.ServiceDependency) []string {
	if len(deps) == 0 {
		return nil
	}
	adj := make(map[string][]string)
	for _, sd := range deps {
		from := domain.ServiceKey{HostName: sd.DependentHostName, Description: sd.DependentServiceDescription}.String()
		to := domain.ServiceKey{HostName: sd.HostName, Description: sd.ServiceDescription}.String()
		adj[from] = append(adj[from], to)
	}
	for k := range adj {
		sort.Strings(adj[k])
	}
	return detectStringGraphCycle(adj)
}
