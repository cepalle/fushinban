// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/store"
)

// validTableColumns enumerates the exact schema of every supported Livestatus table.
var validTableColumns = map[string]map[string]bool{
	"hosts": {
		"name": true, "host_name": true, "alias": true, "display_name": true,
		"address": true, "realm": true, "groups": true, "host_groups": true,
		"parents": true, "state": true, "state_name": true, "state_type": true,
		"attempt": true, "current_attempt": true, "max_attempts": true, "max_check_attempts": true,
		"output": true, "plugin_output": true, "long_plugin_output": true, "perf_data": true,
		"latency": true, "execution_time": true, "last_check": true, "next_check": true,
		"last_state_change": true, "last_hard_state_change": true, "last_hard_state": true,
		"acknowledged": true, "in_downtime": true, "scheduled_downtime_depth": true,
		"flapping": true, "is_flapping": true, "active_checks_enabled": true,
		"passive_checks_enabled": true, "notifications_enabled": true, "check_command": true,
		"event_handler": true, "event_handler_enabled": true, "active_modulations": true,
		"business_impact": true, "effective_business_impact": true, "is_problem": true,
		"is_impact": true, "source_problems": true, "impacts": true, "scheduler_name": true,
		"custom_variables": true, "contacts": true, "contact_groups": true,
		"pnpgraph_present": true,
	},
	"services": {
		"host_name": true, "description": true, "service_description": true, "display_name": true,
		"realm": true, "groups": true, "service_groups": true, "state": true, "state_name": true,
		"state_type": true, "attempt": true, "current_attempt": true, "max_attempts": true,
		"max_check_attempts": true, "output": true, "plugin_output": true, "long_plugin_output": true,
		"perf_data": true, "latency": true, "execution_time": true, "last_check": true,
		"next_check": true, "last_state_change": true, "last_hard_state_change": true,
		"last_hard_state": true, "acknowledged": true, "in_downtime": true,
		"scheduled_downtime_depth": true, "flapping": true, "is_flapping": true,
		"active_checks_enabled": true, "passive_checks_enabled": true, "notifications_enabled": true,
		"bp_rule": true, "bp_explanation": true, "check_command": true, "event_handler": true,
		"event_handler_enabled": true, "active_modulations": true, "business_impact": true,
		"effective_business_impact": true, "is_problem": true, "is_impact": true,
		"source_problems": true, "impacts": true, "scheduler_name": true,
		"custom_variables": true, "contacts": true, "contact_groups": true,
		"pnpgraph_present": true,
	},
	"hostgroups": {
		"name": true, "alias": true, "members": true, "num_hosts": true,
		"num_hosts_up": true, "num_hosts_down": true, "num_hosts_unreach": true,
		"num_hosts_pending": true, "worst_host_state": true, "num_services": true,
		"num_services_ok": true, "num_services_warn": true, "num_services_crit": true,
		"num_services_unknown": true, "num_services_pending": true,
	},
	"servicegroups": {
		"name": true, "alias": true, "members": true, "num_services": true,
		"num_services_ok": true, "num_services_warn": true, "num_services_crit": true,
		"num_services_unknown": true, "num_services_pending": true, "worst_service_state": true,
	},
	"downtimes": {
		"id": true, "object_type": true, "is_service": true, "host_name": true,
		"service_desc": true, "service_description": true, "author": true, "comment": true,
		"active": true, "cancelled": true, "start_time": true, "end_time": true,
		"entry_time": true, "created_at": true,
	},
	"comments": {
		"id": true, "object_type": true, "is_service": true, "host_name": true,
		"service_desc": true, "service_description": true, "author": true, "content": true,
		"comment": true, "persistent": true, "entry_time": true, "created_at": true,
	},
	"status": {
		"program_start": true, "total_hosts": true, "num_hosts": true, "total_services": true, "num_services": true,
		"root_problems": true, "impacted_nodes": true, "unhandled_problems": true,
		"bp_rule_services": true, "daemons_healthy": true, "daemons_total": true,
		"enable_notifications": true, "accept_passive_host_checks": true, "accept_passive_service_checks": true,
		"execute_host_checks": true, "execute_service_checks": true, "enable_event_handlers": true,
		"enable_flap_detection": true, "process_performance_data": true,
		"check_host_freshness": true, "check_service_freshness": true,
		"obsess_over_hosts": true, "obsess_over_services": true,
		"interval_length": true, "storage_backend": true,
		"livestatus_version": true, "program_version": true,
	},
	"log": {
		"id": true, "time": true, "occurred_at": true, "object_type": true, "type": true,
		"host_name": true, "service_desc": true, "service_description": true,
		"state": true, "state_type": true, "attempt": true,
		"output": true, "plugin_output": true, "message": true,
		"class": true, "contact_name": true, "command_name": true,
	},
	"daemons": {
		"name": true, "role": true, "realm": true, "address": true, "port": true,
		"spare": true, "active": true, "healthy": true, "config_hash": true,
		"version": true, "last_heartbeat": true, "started_at": true, "checks_scheduled": true,
		"checks_executed": true, "checks_in_flight": true, "host_count": true,
		"service_count": true, "errors": true,
	},
	"contacts": {
		"name": true, "alias": true, "email": true, "pager": true,
		"host_notifications_enabled": true, "service_notifications_enabled": true,
		"host_notification_period": true, "service_notification_period": true,
		"host_notification_options": true, "service_notification_options": true,
		"can_submit_commands": true,
	},
	"contactgroups": {
		"name": true, "alias": true, "members": true,
	},
	"commands": {
		"name": true, "line": true,
	},
	"timeperiods": {
		"name": true, "alias": true, "in": true, "exclude": true,
	},
	"hostsbygroup": {
		"name": true, "host_name": true, "alias": true, "display_name": true,
		"address": true, "realm": true, "groups": true, "host_groups": true,
		"parents": true, "state": true, "state_name": true, "state_type": true,
		"attempt": true, "current_attempt": true, "max_attempts": true, "max_check_attempts": true,
		"output": true, "plugin_output": true, "long_plugin_output": true, "perf_data": true,
		"latency": true, "execution_time": true, "last_check": true, "next_check": true,
		"last_state_change": true, "last_hard_state_change": true, "last_hard_state": true,
		"acknowledged": true, "in_downtime": true, "scheduled_downtime_depth": true,
		"flapping": true, "is_flapping": true, "active_checks_enabled": true,
		"passive_checks_enabled": true, "notifications_enabled": true, "check_command": true,
		"event_handler": true, "event_handler_enabled": true, "active_modulations": true,
		"business_impact": true, "effective_business_impact": true, "is_problem": true,
		"is_impact": true, "source_problems": true, "impacts": true, "scheduler_name": true,
		"custom_variables": true, "contacts": true, "contact_groups": true,
		"pnpgraph_present": true,
		"hostgroup_name":   true, "hostgroup_alias": true,
	},
	"servicesbygroup": {
		"host_name": true, "description": true, "service_description": true, "display_name": true,
		"realm": true, "groups": true, "service_groups": true, "state": true, "state_name": true,
		"state_type": true, "attempt": true, "current_attempt": true, "max_attempts": true,
		"max_check_attempts": true, "output": true, "plugin_output": true, "long_plugin_output": true,
		"perf_data": true, "latency": true, "execution_time": true, "last_check": true,
		"next_check": true, "last_state_change": true, "last_hard_state_change": true,
		"last_hard_state": true, "acknowledged": true, "in_downtime": true,
		"scheduled_downtime_depth": true, "flapping": true, "is_flapping": true,
		"active_checks_enabled": true, "passive_checks_enabled": true, "notifications_enabled": true,
		"bp_rule": true, "bp_explanation": true, "check_command": true, "event_handler": true,
		"event_handler_enabled": true, "active_modulations": true, "business_impact": true,
		"effective_business_impact": true, "is_problem": true, "is_impact": true,
		"source_problems": true, "impacts": true, "scheduler_name": true,
		"custom_variables": true, "contacts": true, "contact_groups": true,
		"pnpgraph_present":  true,
		"servicegroup_name": true, "servicegroup_alias": true,
	},
	"servicesbyhostgroup": {
		"host_name": true, "description": true, "service_description": true, "display_name": true,
		"realm": true, "groups": true, "service_groups": true, "state": true, "state_name": true,
		"state_type": true, "attempt": true, "current_attempt": true, "max_attempts": true,
		"max_check_attempts": true, "output": true, "plugin_output": true, "long_plugin_output": true,
		"perf_data": true, "latency": true, "execution_time": true, "last_check": true,
		"next_check": true, "last_state_change": true, "last_hard_state_change": true,
		"last_hard_state": true, "acknowledged": true, "in_downtime": true,
		"scheduled_downtime_depth": true, "flapping": true, "is_flapping": true,
		"active_checks_enabled": true, "passive_checks_enabled": true, "notifications_enabled": true,
		"bp_rule": true, "bp_explanation": true, "check_command": true, "event_handler": true,
		"event_handler_enabled": true, "active_modulations": true, "business_impact": true,
		"effective_business_impact": true, "is_problem": true, "is_impact": true,
		"source_problems": true, "impacts": true, "scheduler_name": true,
		"custom_variables": true, "contacts": true, "contact_groups": true,
		"pnpgraph_present": true,
		"hostgroup_name":   true, "hostgroup_alias": true,
	},
	"statehist": {
		"host_name": true, "service_description": true, "time": true,
		"state": true, "state_type": true, "duration": true,
		"duration_part": true, "log_output": true, "from": true, "until": true,
	},
	"columns": {
		"table": true, "name": true, "description": true, "type": true,
	},
}

// emptyCustomVars is a shared read-only empty map returned when a record has no
// custom variables or when the query does not reference custom_variables.
// Callers must never mutate the returned map.
var emptyCustomVars = map[string]string{}

func hostRecord(h domain.HostStatus, includeCustomVars bool) map[string]any {
	cv := emptyCustomVars
	if includeCustomVars {
		cv = cloneCustomVars(h.CustomVars)
	}
	return map[string]any{
		"name":                      h.Name,
		"host_name":                 h.Name,
		"alias":                     h.Alias,
		"display_name":              h.Alias,
		"address":                   h.Address,
		"realm":                     h.Realm,
		"groups":                    h.HostGroups,
		"host_groups":               h.HostGroups,
		"parents":                   h.Parents,
		"state":                     int(h.State),
		"state_name":                h.State.String(),
		"state_type":                int(h.StateType),
		"attempt":                   h.Attempt,
		"current_attempt":           h.Attempt,
		"max_attempts":              h.MaxAttempts,
		"max_check_attempts":        h.MaxAttempts,
		"output":                    h.Output,
		"plugin_output":             h.Output,
		"long_plugin_output":        h.LongOutput,
		"perf_data":                 h.PerfdataRaw,
		"pnpgraph_present":          boolInt(len(h.Perfdata) > 0 || strings.TrimSpace(h.PerfdataRaw) != ""),
		"latency":                   h.LatencyMs,
		"execution_time":            h.ExecutionTimeMs,
		"last_check":                timeUnix(h.LastCheck),
		"next_check":                timeUnix(h.NextCheck),
		"last_state_change":         timeUnix(h.LastStateChange),
		"last_hard_state_change":    timeUnix(h.LastHardStateChange),
		"last_hard_state":           int(h.LastHardState),
		"acknowledged":              boolInt(h.Acknowledged),
		"in_downtime":               boolInt(h.InDowntime),
		"scheduled_downtime_depth":  h.DowntimeDepth,
		"flapping":                  boolInt(h.Flapping),
		"is_flapping":               boolInt(h.Flapping),
		"active_checks_enabled":     boolInt(h.ActiveChecksEnabled),
		"passive_checks_enabled":    boolInt(h.PassiveChecksEnabled),
		"notifications_enabled":     boolInt(h.NotificationsEnabled),
		"check_command":             h.CheckCommand,
		"event_handler":             h.EventHandler,
		"event_handler_enabled":     boolInt(h.EventHandlerEnabled),
		"active_modulations":        h.ActiveModulations,
		"business_impact":           int(h.BusinessImpact),
		"effective_business_impact": int(h.EffectiveBusinessImpact),
		"is_problem":                boolInt(h.IsProblem),
		"is_impact":                 boolInt(h.IsImpact),
		"source_problems":           h.SourceProblems,
		"impacts":                   h.Impacts,
		"scheduler_name":            h.SchedulerName,
		"custom_variables":          cv,
		"contacts":                  []string(nil),
		"contact_groups":            []string(nil),
	}
}

func serviceRecord(s domain.ServiceStatus, includeCustomVars bool) map[string]any {
	cv := emptyCustomVars
	if includeCustomVars {
		cv = cloneCustomVars(s.CustomVars)
	}
	return map[string]any{
		"host_name":                 s.HostName,
		"description":               s.Description,
		"service_description":       s.Description,
		"display_name":              s.DisplayName,
		"realm":                     s.Realm,
		"groups":                    s.ServiceGroups,
		"service_groups":            s.ServiceGroups,
		"state":                     int(s.State),
		"state_name":                s.State.String(),
		"state_type":                int(s.StateType),
		"attempt":                   s.Attempt,
		"current_attempt":           s.Attempt,
		"max_attempts":              s.MaxAttempts,
		"max_check_attempts":        s.MaxAttempts,
		"output":                    s.Output,
		"plugin_output":             s.Output,
		"long_plugin_output":        s.LongOutput,
		"perf_data":                 s.PerfdataRaw,
		"pnpgraph_present":          boolInt(len(s.Perfdata) > 0 || strings.TrimSpace(s.PerfdataRaw) != ""),
		"latency":                   s.LatencyMs,
		"execution_time":            s.ExecutionTimeMs,
		"last_check":                timeUnix(s.LastCheck),
		"next_check":                timeUnix(s.NextCheck),
		"last_state_change":         timeUnix(s.LastStateChange),
		"last_hard_state_change":    timeUnix(s.LastHardStateChange),
		"last_hard_state":           int(s.LastHardState),
		"acknowledged":              boolInt(s.Acknowledged),
		"in_downtime":               boolInt(s.InDowntime),
		"scheduled_downtime_depth":  s.DowntimeDepth,
		"flapping":                  boolInt(s.Flapping),
		"is_flapping":               boolInt(s.Flapping),
		"active_checks_enabled":     boolInt(s.ActiveChecksEnabled),
		"passive_checks_enabled":    boolInt(s.PassiveChecksEnabled),
		"notifications_enabled":     boolInt(s.NotificationsEnabled),
		"bp_rule":                   s.BPRule,
		"bp_explanation":            s.BPExplanation,
		"check_command":             s.CheckCommand,
		"event_handler":             s.EventHandler,
		"event_handler_enabled":     boolInt(s.EventHandlerEnabled),
		"active_modulations":        s.ActiveModulations,
		"business_impact":           int(s.BusinessImpact),
		"effective_business_impact": int(s.EffectiveBusinessImpact),
		"is_problem":                boolInt(s.IsProblem),
		"is_impact":                 boolInt(s.IsImpact),
		"source_problems":           s.SourceProblems,
		"impacts":                   s.Impacts,
		"scheduler_name":            s.SchedulerName,
		"custom_variables":          cv,
		"contacts":                  []string(nil),
		"contact_groups":            []string(nil),
	}
}

func buildHostGroupRecords(hosts []domain.HostStatus, svcs []domain.ServiceStatus) []map[string]any {
	type hgAgg struct {
		members       map[string]bool
		up            int
		down          int
		unreach       int
		pending       int
		svcTotal      int
		svcOK         int
		svcWarn       int
		svcCrit       int
		svcUnknown    int
		svcPending    int
		worstHostRank int
		worstHost     domain.HostState
	}
	hostRank := func(st domain.HostState) int {
		switch st {
		case domain.HostDown:
			return 3
		case domain.HostUnreachable:
			return 2
		case domain.HostPending:
			return 1
		default:
			return 0
		}
	}

	groups := make(map[string]*hgAgg)
	var byHost map[string][]string
	if len(svcs) > 0 {
		byHost = make(map[string][]string, len(hosts))
	}
	for _, h := range hosts {
		for _, g := range h.HostGroups {
			if g == "" {
				continue
			}
			agg, ok := groups[g]
			if !ok {
				agg = &hgAgg{members: make(map[string]bool), worstHost: domain.HostUp}
				groups[g] = agg
			}
			if agg.members[h.Name] {
				continue
			}
			agg.members[h.Name] = true
			if byHost != nil {
				byHost[h.Name] = append(byHost[h.Name], g)
			}
			switch h.State {
			case domain.HostUp:
				agg.up++
			case domain.HostDown:
				agg.down++
			case domain.HostUnreachable:
				agg.unreach++
			default:
				agg.pending++
			}
			if r := hostRank(h.State); r > agg.worstHostRank {
				agg.worstHostRank = r
				agg.worstHost = h.State
			}
		}
	}
	for _, s := range svcs {
		for _, g := range byHost[s.HostName] {
			agg := groups[g]
			agg.svcTotal++
			switch s.State {
			case domain.ServiceOK:
				agg.svcOK++
			case domain.ServiceWarning:
				agg.svcWarn++
			case domain.ServiceCritical:
				agg.svcCrit++
			case domain.ServiceUnknown:
				agg.svcUnknown++
			default:
				agg.svcPending++
			}
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	records := make([]map[string]any, 0, len(names))
	for _, name := range names {
		agg := groups[name]
		members := make([]string, 0, len(agg.members))
		for m := range agg.members {
			members = append(members, m)
		}
		sort.Strings(members)
		records = append(records, map[string]any{
			"name":                 name,
			"alias":                name,
			"members":              members,
			"num_hosts":            len(members),
			"num_hosts_up":         agg.up,
			"num_hosts_down":       agg.down,
			"num_hosts_unreach":    agg.unreach,
			"num_hosts_pending":    agg.pending,
			"worst_host_state":     int(agg.worstHost),
			"num_services":         agg.svcTotal,
			"num_services_ok":      agg.svcOK,
			"num_services_warn":    agg.svcWarn,
			"num_services_crit":    agg.svcCrit,
			"num_services_unknown": agg.svcUnknown,
			"num_services_pending": agg.svcPending,
		})
	}
	return records
}

func buildServiceGroupRecords(svcs []domain.ServiceStatus) []map[string]any {
	type sgAgg struct {
		members       map[string]bool
		ok            int
		warn          int
		crit          int
		unknown       int
		pending       int
		worstSeverity int
		worstState    domain.ServiceState
	}
	groups := make(map[string]*sgAgg)
	for _, s := range svcs {
		memberKey := s.HostName + "/" + s.Description
		for _, g := range s.ServiceGroups {
			if g == "" {
				continue
			}
			agg, ok := groups[g]
			if !ok {
				agg = &sgAgg{members: make(map[string]bool), worstState: domain.ServiceOK}
				groups[g] = agg
			}
			if agg.members[memberKey] {
				continue
			}
			agg.members[memberKey] = true
			switch s.State {
			case domain.ServiceOK:
				agg.ok++
			case domain.ServiceWarning:
				agg.warn++
			case domain.ServiceCritical:
				agg.crit++
			case domain.ServiceUnknown:
				agg.unknown++
			default:
				agg.pending++
			}
			if sev := s.State.Severity(); sev > agg.worstSeverity {
				agg.worstSeverity = sev
				agg.worstState = s.State
			}
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	records := make([]map[string]any, 0, len(names))
	for _, name := range names {
		agg := groups[name]
		members := make([]string, 0, len(agg.members))
		for m := range agg.members {
			members = append(members, m)
		}
		sort.Strings(members)
		records = append(records, map[string]any{
			"name":                 name,
			"alias":                name,
			"members":              members,
			"num_services":         len(members),
			"num_services_ok":      agg.ok,
			"num_services_warn":    agg.warn,
			"num_services_crit":    agg.crit,
			"num_services_unknown": agg.unknown,
			"num_services_pending": agg.pending,
			"worst_service_state":  int(agg.worstState),
		})
	}
	return records
}

func cloneCustomVars(src map[string]string) map[string]string {
	if len(src) == 0 {
		return emptyCustomVars
	}
	dst := make(map[string]string, len(src))
	maps.Copy(dst, src)
	return dst
}

// redactRecordSecrets hides from viewers what the REST API hides from them: commands and custom
// variables entirely, and the secrets found in what is meant to be read.
func redactRecordSecrets(rec map[string]any) {
	for _, key := range []string{"check_command", "event_handler"} {
		if s, ok := rec[key].(string); ok && s != "" {
			rec[key] = "[REDACTED]"
		}
	}
	for _, key := range []string{
		"output", "plugin_output", "long_plugin_output", "perf_data",
		"notes_url", "action_url", "message", "comment", "content",
	} {
		if s, ok := rec[key].(string); ok && s != "" {
			rec[key] = redact.SecretOutputString(s)
		}
	}
	if m, ok := rec["custom_variables"].(map[string]string); ok && len(m) > 0 {
		redacted := make(map[string]string, len(m))
		for k := range m {
			redacted[k] = "[REDACTED]"
		}
		rec["custom_variables"] = redacted
	}
}

// pushdownHostFilter extracts exact enum state filters and safe superset hints
// (Query for name/host_name, Problem for is_problem=1, and Unhandled when combined
// with acknowledged=0 and in_downtime=0). Store HostFilter.Realm is case-sensitive
// and HostFilter has no standalone Acknowledged field, so realm and acknowledged
// remain in LQL's case-insensitive post-filter tree.
// exact is true only when every filter in filters was pushed exactly (no post-filter needed),
// allowing safe Limit pushdown into the store.
func pushdownHostFilter(filters []filterNode) (f store.HostFilter, exact bool) {
	exact = true
	var wantProblem, wantNotAck, wantNotDowntime bool
	for _, node := range filters {
		lf, ok := node.(leafFilter)
		if !ok {
			exact = false
			continue
		}
		if lf.op != "=" && lf.op != "==" {
			exact = false
			continue
		}
		switch lf.field {
		case "state":
			if f.State != "" {
				exact = false
				continue
			}
			switch strings.ToUpper(lf.value) {
			case "0", "UP":
				f.State = "UP"
			case "1", "DOWN":
				f.State = "DOWN"
			case "2", "UNREACHABLE":
				f.State = "UNREACHABLE"
			case "3", "PENDING":
				f.State = "PENDING"
			default:
				exact = false
			}
		case "name", "host_name":
			if f.Query == "" && lf.value != "" {
				f.Query = lf.value
			}
			// Query is a substring superset, not an exact match, so keep Limit post-filter.
			exact = false
		case "is_problem":
			if isTruthyFilterValue(lf.value) {
				f.Problem = true
				wantProblem = true
			}
			// Store Problem checks state IN (1, 2) without requiring is_problem=TRUE,
			// so keep LQL post-filter active.
			exact = false
		case "acknowledged":
			if isFalsyFilterValue(lf.value) {
				wantNotAck = true
			}
			exact = false
		case "in_downtime":
			if isFalsyFilterValue(lf.value) {
				wantNotDowntime = true
			}
			exact = false
		default:
			exact = false
		}
	}
	if wantProblem && wantNotAck && wantNotDowntime {
		f.Unhandled = true
	}
	return f, exact
}

// pushdownServiceFilter extracts exact enum state filters and safe superset hints
// (Query for host_name/description, Problem for is_problem=1, and Unhandled when
// combined with acknowledged=0 and in_downtime=0). Store ServiceFilter.HostName and
// Realm are case-sensitive and ServiceFilter has no standalone Acknowledged field,
// so exact LQL EqualFold filtering still runs over results.
// exact is true only when every filter in filters was pushed exactly (safe for Limit pushdown).
func pushdownServiceFilter(filters []filterNode) (f store.ServiceFilter, exact bool) {
	exact = true
	var wantProblem, wantNotAck, wantNotDowntime bool
	for _, node := range filters {
		lf, ok := node.(leafFilter)
		if !ok {
			exact = false
			continue
		}
		if lf.op != "=" && lf.op != "==" {
			exact = false
			continue
		}
		switch lf.field {
		case "state":
			if f.State != "" {
				exact = false
				continue
			}
			switch strings.ToUpper(lf.value) {
			case "0", "OK":
				f.State = "OK"
			case "1", "WARNING":
				f.State = "WARNING"
			case "2", "CRITICAL":
				f.State = "CRITICAL"
			case "3", "UNKNOWN":
				f.State = "UNKNOWN"
			case "4", "PENDING":
				f.State = "PENDING"
			default:
				exact = false
			}
		case "host_name", "description", "service_description":
			if f.Query == "" && lf.value != "" {
				f.Query = lf.value
			}
			// Query is a substring superset, not an exact match, so keep Limit post-filter.
			exact = false
		case "is_problem":
			if isTruthyFilterValue(lf.value) {
				f.Problem = true
				wantProblem = true
			}
			exact = false
		case "acknowledged":
			if isFalsyFilterValue(lf.value) {
				wantNotAck = true
			}
			exact = false
		case "in_downtime":
			if isFalsyFilterValue(lf.value) {
				wantNotDowntime = true
			}
			exact = false
		default:
			exact = false
		}
	}
	if wantProblem && wantNotAck && wantNotDowntime {
		f.Unhandled = true
	}
	return f, exact
}

func queryReferencesColumn(q parsedQuery, match func(string) bool) bool {
	if slices.ContainsFunc(q.columns, match) {
		return true
	}
	for _, sp := range q.sorts {
		if match(sp.column) {
			return true
		}
	}
	if slices.ContainsFunc(q.statsGroupBy, match) {
		return true
	}
	var checkNode func(n filterNode) bool
	checkNode = func(n filterNode) bool {
		switch v := n.(type) {
		case leafFilter:
			return match(v.field)
		case compoundFilter:
			if slices.ContainsFunc(v.nodes, checkNode) {
				return true
			}
		case notFilter:
			return checkNode(v.node)
		}
		return false
	}
	if slices.ContainsFunc(q.filters, checkNode) {
		return true
	}
	if slices.ContainsFunc(q.stats, checkNode) {
		return true
	}
	for _, sp := range q.statsSpecs {
		if sp.fn != "" && match(sp.column) {
			return true
		}
		if sp.filter != nil && checkNode(sp.filter) {
			return true
		}
	}
	return false
}

func queryNeedsLongOutput(q parsedQuery) bool {
	return queryReferencesColumn(q, func(col string) bool {
		lc := strings.ToLower(strings.TrimSpace(col))
		return lc == "long_output" || lc == "long_plugin_output"
	})
}

func queryNeedsCustomVars(q parsedQuery) bool {
	return queryReferencesColumn(q, func(col string) bool {
		return strings.EqualFold(strings.TrimSpace(col), "custom_variables")
	})
}

func queryNeedsContacts(q parsedQuery) bool {
	return queryReferencesColumn(q, func(col string) bool {
		lc := strings.ToLower(strings.TrimSpace(col))
		return lc == "contacts" || lc == "contact_groups"
	})
}

func hostgroupNeedsServices(q parsedQuery) bool {
	if len(q.columns) == 0 && len(q.filters) == 0 && len(q.stats) == 0 {
		// Default hostgroup columns don't include service counts!
		return false
	}
	for _, c := range q.columns {
		if strings.Contains(strings.ToLower(c), "service") {
			return true
		}
	}
	var checkNode func(n filterNode) bool
	checkNode = func(n filterNode) bool {
		switch v := n.(type) {
		case leafFilter:
			return strings.Contains(v.field, "service")
		case compoundFilter:
			if slices.ContainsFunc(v.nodes, checkNode) {
				return true
			}
		case notFilter:
			return checkNode(v.node)
		}
		return false
	}
	if slices.ContainsFunc(q.filters, checkNode) {
		return true
	}
	return slices.ContainsFunc(q.stats, checkNode)
}

func timeUnix(t *time.Time) int64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return t.Unix()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
