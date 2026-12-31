// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"strings"
	"time"
)

// Attribute names a setting an operator can change at runtime. Names are those of the Nagios
// directives; "_NAME" designates the custom variable NAME.
type Attribute string

const (
	// Host and service attributes.
	AttrCheckInterval        Attribute = "check_interval" // seconds
	AttrRetryInterval        Attribute = "retry_interval" // seconds
	AttrMaxCheckAttempts     Attribute = "max_check_attempts"
	AttrCheckCommand         Attribute = "check_command"
	AttrCheckPeriod          Attribute = "check_period"
	AttrEventHandler         Attribute = "event_handler"
	AttrEventHandlerPeriod   Attribute = "event_handler_period"
	AttrNotificationPeriod   Attribute = "notification_period"
	AttrNotificationOptions  Attribute = "notification_options"
	AttrNotificationsDelayed Attribute = "notifications_delayed_until" // RFC 3339
	AttrObsess               Attribute = "obsess"
	// Host, service and program attribute.
	AttrFlapDetection Attribute = "enable_flap_detection"

	// Contact attributes.
	AttrHostNotifications         Attribute = "host_notifications_enabled"
	AttrServiceNotifications      Attribute = "service_notifications_enabled"
	AttrHostNotificationPeriod    Attribute = "host_notification_period"
	AttrServiceNotificationPeriod Attribute = "service_notification_period"

	// Program attributes.
	AttrNotifications             Attribute = "enable_notifications"
	AttrExecuteHostChecks         Attribute = "execute_host_checks"
	AttrExecuteServiceChecks      Attribute = "execute_service_checks"
	AttrAcceptPassiveHost         Attribute = "accept_passive_host_checks"
	AttrAcceptPassiveService      Attribute = "accept_passive_service_checks"
	AttrEventHandlers             Attribute = "enable_event_handlers"
	AttrPerformanceData           Attribute = "process_performance_data"
	AttrCheckHostFreshness        Attribute = "check_host_freshness"
	AttrCheckServiceFreshness     Attribute = "check_service_freshness"
	AttrObsessOverHosts           Attribute = "obsess_over_hosts"
	AttrObsessOverServices        Attribute = "obsess_over_services"
	AttrGlobalHostEventHandler    Attribute = "global_host_event_handler"
	AttrGlobalServiceEventHandler Attribute = "global_service_event_handler"
)

// CustomVarAttribute returns the attribute of a custom variable, written with or without its
// leading underscore.
func CustomVarAttribute(name string) Attribute {
	return Attribute("_" + strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(name), "_")))
}

// CustomVar returns the variable name behind an attribute made by CustomVarAttribute.
func (a Attribute) CustomVar() (string, bool) {
	name, ok := strings.CutPrefix(string(a), "_")
	return name, ok && name != ""
}

// RuntimeOverride is a setting changed by an operator command. It wins over the configuration,
// survives a reload and a restart, and follows the object from one Scheduler to the next.
type RuntimeOverride struct {
	Scope       CommandScope `json:"scope"` // ScopeProgram, ScopeContact, or ScopeObject for a host or service
	HostName    string       `json:"host_name,omitempty"`
	ServiceDesc string       `json:"service_desc,omitempty"`
	ContactName string       `json:"contact_name,omitempty"`
	Attribute   Attribute    `json:"attribute"`
	Value       string       `json:"value"`
	Author      string       `json:"author,omitempty"`
	UpdatedAt   time.Time    `json:"updated_at"`
	// Removed marks an override taken back; it is kept so that a late copy cannot revive it.
	Removed bool `json:"removed,omitempty"`
}

// OverrideKey identifies an override.
type OverrideKey struct {
	Scope       CommandScope
	HostName    string
	ServiceDesc string
	ContactName string
	Attribute   Attribute
}

// Key returns the identity of the override.
func (o *RuntimeOverride) Key() OverrideKey {
	return OverrideKey{
		Scope: o.Scope, HostName: o.HostName, ServiceDesc: o.ServiceDesc,
		ContactName: o.ContactName, Attribute: o.Attribute,
	}
}

// Supersedes reports whether o must replace the copy already held.
func (o *RuntimeOverride) Supersedes(held *RuntimeOverride) bool {
	return held == nil || !o.UpdatedAt.Before(held.UpdatedAt)
}

// BoolValue formats an on/off override value.
func BoolValue(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// ParseBoolValue reads an on/off override value.
func ParseBoolValue(v string) bool { return v == "1" }
