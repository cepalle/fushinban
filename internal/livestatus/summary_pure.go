// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
)

// hostSummaryColumns lists every hosts / hostsbygroup column whose value is
// populated by StateSummary (StatesOnly: true), catalog contacts, or group join.
// Any query touching a column outside this set must load full host rows.
var hostSummaryColumns = map[string]bool{
	"name":                      true,
	"host_name":                 true,
	"alias":                     true,
	"display_name":              true,
	"address":                   true,
	"realm":                     true,
	"groups":                    true,
	"host_groups":               true,
	"parents":                   true,
	"state":                     true,
	"state_name":                true,
	"state_type":                true,
	"last_hard_state":           true,
	"output":                    true,
	"plugin_output":             true,
	"last_check":                true,
	"last_state_change":         true,
	"last_hard_state_change":    true,
	"acknowledged":              true,
	"in_downtime":               true,
	"flapping":                  true,
	"is_flapping":               true,
	"business_impact":           true,
	"effective_business_impact": true,
	"is_problem":                true,
	"is_impact":                 true,
	"source_problems":           true,
	"impacts":                   true,
	"contacts":                  true,
	"contact_groups":            true,
	"hostgroup_name":            true,
	"hostgroup_alias":           true,
}

// serviceSummaryColumns lists every services / servicesbygroup / servicesbyhostgroup
// column whose value is populated by StateSummary (StatesOnly: true), catalog contacts,
// or group join. Any query touching a column outside this set must load full service rows.
var serviceSummaryColumns = map[string]bool{
	"host_name":                 true,
	"description":               true,
	"service_description":       true,
	"display_name":              true,
	"realm":                     true,
	"groups":                    true,
	"service_groups":            true,
	"state":                     true,
	"state_name":                true,
	"state_type":                true,
	"last_hard_state":           true,
	"output":                    true,
	"plugin_output":             true,
	"last_check":                true,
	"last_state_change":         true,
	"last_hard_state_change":    true,
	"acknowledged":              true,
	"in_downtime":               true,
	"flapping":                  true,
	"is_flapping":               true,
	"bp_rule":                   true,
	"business_impact":           true,
	"effective_business_impact": true,
	"is_problem":                true,
	"is_impact":                 true,
	"source_problems":           true,
	"impacts":                   true,
	"contacts":                  true,
	"contact_groups":            true,
	"servicegroup_name":         true,
	"servicegroup_alias":        true,
	"hostgroup_name":            true,
	"hostgroup_alias":           true,
}

// queryNeedsFullRow reports whether q references any column that requires full
// host/service rows rather than lightweight StateSummary (StatesOnly: true) rows.
// Default column lists for hosts, services, *bygroup, hostgroups, servicegroups,
// and status are all summary-safe.
func queryNeedsFullRow(q parsedQuery) bool {
	switch q.table {
	case "hostgroups", "servicegroups", "status":
		return false
	case "hosts", "hostsbygroup":
		return queryReferencesColumn(q, func(col string) bool {
			return !hostSummaryColumns[strings.ToLower(strings.TrimSpace(col))]
		})
	case "services", "servicesbygroup", "servicesbyhostgroup":
		return queryReferencesColumn(q, func(col string) bool {
			return !serviceSummaryColumns[strings.ToLower(strings.TrimSpace(col))]
		})
	default:
		return true
	}
}

// hostRowView evaluates Livestatus filter and Stats: predicates directly against
// a typed domain.HostStatus without allocating a 50-key map[string]any per row.
type hostRowView struct {
	h                 *domain.HostStatus
	includeCustomVars bool
	redactViewer      bool
	contacts          contactColumns
	contactsLoaded    bool
	contactList       []string
	contactGroupList  []string
}

func (v *hostRowView) reset(h *domain.HostStatus) {
	v.h = h
	v.contactsLoaded = false
	v.contactList = nil
	v.contactGroupList = nil
}

func (v *hostRowView) ensureContacts() {
	if v.contactsLoaded {
		return
	}
	v.contactsLoaded = true
	if v.contacts.wanted && v.h != nil {
		a := v.contacts.catalog.HostAudience(v.h.Name)
		v.contactList = v.contacts.catalog.People(a)
		v.contactGroupList = a.ContactGroups
	}
}

func (v *hostRowView) stringField(name string) (string, bool) {
	h := v.h
	if h == nil {
		return "", false
	}
	switch name {
	case "name", "host_name":
		return h.Name, true
	case "alias", "display_name":
		return h.Alias, true
	case "address":
		return h.Address, true
	case "realm":
		return h.Realm, true
	case "state_name":
		return h.State.String(), true
	case "output", "plugin_output":
		if v.redactViewer && h.Output != "" {
			return redact.SecretOutputString(h.Output), true
		}
		return h.Output, true
	case "long_plugin_output":
		if v.redactViewer && h.LongOutput != "" {
			return redact.SecretOutputString(h.LongOutput), true
		}
		return h.LongOutput, true
	case "perf_data":
		if v.redactViewer && h.PerfdataRaw != "" {
			return redact.SecretOutputString(h.PerfdataRaw), true
		}
		return h.PerfdataRaw, true
	case "check_command":
		if v.redactViewer && h.CheckCommand != "" {
			return "[REDACTED]", true
		}
		return h.CheckCommand, true
	case "event_handler":
		if v.redactViewer && h.EventHandler != "" {
			return "[REDACTED]", true
		}
		return h.EventHandler, true
	case "scheduler_name":
		return h.SchedulerName, true
	default:
		return "", false
	}
}

func (v *hostRowView) field(name string) any {
	h := v.h
	if h == nil {
		return nil
	}
	switch name {
	case "name", "host_name":
		return h.Name
	case "alias", "display_name":
		return h.Alias
	case "address":
		return h.Address
	case "realm":
		return h.Realm
	case "groups", "host_groups":
		return h.HostGroups
	case "parents":
		return h.Parents
	case "state":
		return int(h.State)
	case "state_name":
		return h.State.String()
	case "state_type":
		return int(h.StateType)
	case "attempt", "current_attempt":
		return h.Attempt
	case "max_attempts", "max_check_attempts":
		return h.MaxAttempts
	case "output", "plugin_output":
		if v.redactViewer && h.Output != "" {
			return redact.SecretOutputString(h.Output)
		}
		return h.Output
	case "long_plugin_output":
		if v.redactViewer && h.LongOutput != "" {
			return redact.SecretOutputString(h.LongOutput)
		}
		return h.LongOutput
	case "perf_data":
		if v.redactViewer && h.PerfdataRaw != "" {
			return redact.SecretOutputString(h.PerfdataRaw)
		}
		return h.PerfdataRaw
	case "pnpgraph_present":
		return boolInt(len(h.Perfdata) > 0 || strings.TrimSpace(h.PerfdataRaw) != "")
	case "latency":
		return h.LatencyMs
	case "execution_time":
		return h.ExecutionTimeMs
	case "last_check":
		return timeUnix(h.LastCheck)
	case "next_check":
		return timeUnix(h.NextCheck)
	case "last_state_change":
		return timeUnix(h.LastStateChange)
	case "last_hard_state_change":
		return timeUnix(h.LastHardStateChange)
	case "last_hard_state":
		return int(h.LastHardState)
	case "acknowledged":
		return boolInt(h.Acknowledged)
	case "in_downtime":
		return boolInt(h.InDowntime)
	case "scheduled_downtime_depth":
		return h.DowntimeDepth
	case "flapping", "is_flapping":
		return boolInt(h.Flapping)
	case "active_checks_enabled":
		return boolInt(h.ActiveChecksEnabled)
	case "passive_checks_enabled":
		return boolInt(h.PassiveChecksEnabled)
	case "notifications_enabled":
		return boolInt(h.NotificationsEnabled)
	case "check_command":
		if v.redactViewer && h.CheckCommand != "" {
			return "[REDACTED]"
		}
		return h.CheckCommand
	case "event_handler":
		if v.redactViewer && h.EventHandler != "" {
			return "[REDACTED]"
		}
		return h.EventHandler
	case "event_handler_enabled":
		return boolInt(h.EventHandlerEnabled)
	case "active_modulations":
		return h.ActiveModulations
	case "business_impact":
		return int(h.BusinessImpact)
	case "effective_business_impact":
		return int(h.EffectiveBusinessImpact)
	case "is_problem":
		return boolInt(h.IsProblem)
	case "is_impact":
		return boolInt(h.IsImpact)
	case "source_problems":
		return h.SourceProblems
	case "impacts":
		return h.Impacts
	case "scheduler_name":
		return h.SchedulerName
	case "custom_variables":
		return viewCustomVars(h.CustomVars, v.includeCustomVars, v.redactViewer)
	case "contacts":
		v.ensureContacts()
		return v.contactList
	case "contact_groups":
		v.ensureContacts()
		return v.contactGroupList
	default:
		return nil
	}
}

// serviceRowView evaluates Livestatus filter and Stats: predicates directly against
// a typed domain.ServiceStatus without allocating a 50-key map[string]any per row.
type serviceRowView struct {
	s                 *domain.ServiceStatus
	includeCustomVars bool
	redactViewer      bool
	contacts          contactColumns
	contactsLoaded    bool
	contactList       []string
	contactGroupList  []string
}

func (v *serviceRowView) reset(s *domain.ServiceStatus) {
	v.s = s
	v.contactsLoaded = false
	v.contactList = nil
	v.contactGroupList = nil
}

func (v *serviceRowView) ensureContacts() {
	if v.contactsLoaded {
		return
	}
	v.contactsLoaded = true
	if v.contacts.wanted && v.s != nil {
		a := v.contacts.catalog.ServiceAudience(v.s.HostName, v.s.Description)
		v.contactList = v.contacts.catalog.People(a)
		v.contactGroupList = a.ContactGroups
	}
}

func (v *serviceRowView) stringField(name string) (string, bool) {
	s := v.s
	if s == nil {
		return "", false
	}
	switch name {
	case "host_name":
		return s.HostName, true
	case "description", "service_description":
		return s.Description, true
	case "display_name":
		return s.DisplayName, true
	case "realm":
		return s.Realm, true
	case "state_name":
		return s.State.String(), true
	case "output", "plugin_output":
		if v.redactViewer && s.Output != "" {
			return redact.SecretOutputString(s.Output), true
		}
		return s.Output, true
	case "long_plugin_output":
		if v.redactViewer && s.LongOutput != "" {
			return redact.SecretOutputString(s.LongOutput), true
		}
		return s.LongOutput, true
	case "perf_data":
		if v.redactViewer && s.PerfdataRaw != "" {
			return redact.SecretOutputString(s.PerfdataRaw), true
		}
		return s.PerfdataRaw, true
	case "bp_rule":
		return s.BPRule, true
	case "bp_explanation":
		return s.BPExplanation, true
	case "check_command":
		if v.redactViewer && s.CheckCommand != "" {
			return "[REDACTED]", true
		}
		return s.CheckCommand, true
	case "event_handler":
		if v.redactViewer && s.EventHandler != "" {
			return "[REDACTED]", true
		}
		return s.EventHandler, true
	case "scheduler_name":
		return s.SchedulerName, true
	default:
		return "", false
	}
}

func (v *serviceRowView) field(name string) any {
	s := v.s
	if s == nil {
		return nil
	}
	switch name {
	case "host_name":
		return s.HostName
	case "description", "service_description":
		return s.Description
	case "display_name":
		return s.DisplayName
	case "realm":
		return s.Realm
	case "groups", "service_groups":
		return s.ServiceGroups
	case "state":
		return int(s.State)
	case "state_name":
		return s.State.String()
	case "state_type":
		return int(s.StateType)
	case "attempt", "current_attempt":
		return s.Attempt
	case "max_attempts", "max_check_attempts":
		return s.MaxAttempts
	case "output", "plugin_output":
		if v.redactViewer && s.Output != "" {
			return redact.SecretOutputString(s.Output)
		}
		return s.Output
	case "long_plugin_output":
		if v.redactViewer && s.LongOutput != "" {
			return redact.SecretOutputString(s.LongOutput)
		}
		return s.LongOutput
	case "perf_data":
		if v.redactViewer && s.PerfdataRaw != "" {
			return redact.SecretOutputString(s.PerfdataRaw)
		}
		return s.PerfdataRaw
	case "pnpgraph_present":
		return boolInt(len(s.Perfdata) > 0 || strings.TrimSpace(s.PerfdataRaw) != "")
	case "latency":
		return s.LatencyMs
	case "execution_time":
		return s.ExecutionTimeMs
	case "last_check":
		return timeUnix(s.LastCheck)
	case "next_check":
		return timeUnix(s.NextCheck)
	case "last_state_change":
		return timeUnix(s.LastStateChange)
	case "last_hard_state_change":
		return timeUnix(s.LastHardStateChange)
	case "last_hard_state":
		return int(s.LastHardState)
	case "acknowledged":
		return boolInt(s.Acknowledged)
	case "in_downtime":
		return boolInt(s.InDowntime)
	case "scheduled_downtime_depth":
		return s.DowntimeDepth
	case "flapping", "is_flapping":
		return boolInt(s.Flapping)
	case "active_checks_enabled":
		return boolInt(s.ActiveChecksEnabled)
	case "passive_checks_enabled":
		return boolInt(s.PassiveChecksEnabled)
	case "notifications_enabled":
		return boolInt(s.NotificationsEnabled)
	case "bp_rule":
		return s.BPRule
	case "bp_explanation":
		return s.BPExplanation
	case "check_command":
		if v.redactViewer && s.CheckCommand != "" {
			return "[REDACTED]"
		}
		return s.CheckCommand
	case "event_handler":
		if v.redactViewer && s.EventHandler != "" {
			return "[REDACTED]"
		}
		return s.EventHandler
	case "event_handler_enabled":
		return boolInt(s.EventHandlerEnabled)
	case "active_modulations":
		return s.ActiveModulations
	case "business_impact":
		return int(s.BusinessImpact)
	case "effective_business_impact":
		return int(s.EffectiveBusinessImpact)
	case "is_problem":
		return boolInt(s.IsProblem)
	case "is_impact":
		return boolInt(s.IsImpact)
	case "source_problems":
		return s.SourceProblems
	case "impacts":
		return s.Impacts
	case "scheduler_name":
		return s.SchedulerName
	case "custom_variables":
		return viewCustomVars(s.CustomVars, v.includeCustomVars, v.redactViewer)
	case "contacts":
		v.ensureContacts()
		return v.contactList
	case "contact_groups":
		v.ensureContacts()
		return v.contactGroupList
	default:
		return nil
	}
}

func viewCustomVars(src map[string]string, includeCustomVars, redactViewer bool) map[string]string {
	if !includeCustomVars || len(src) == 0 {
		return emptyCustomVars
	}
	if !redactViewer {
		return src
	}
	redacted := make(map[string]string, len(src))
	for k := range src {
		redacted[k] = "[REDACTED]"
	}
	return redacted
}
