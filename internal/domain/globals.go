// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "time"

// GlobalSettings holds parsed Nagios/Shinken main-configuration directives
// (nagios.cfg / shinken.cfg) that govern runtime engine behavior.
// Pointer booleans distinguish explicitly configured values from defaults.
type GlobalSettings struct {
	EnableNotifications        *bool         `json:"enable_notifications,omitempty"`
	EnableEventHandlers        *bool         `json:"enable_event_handlers,omitempty"`
	EnableFlapDetection        *bool         `json:"enable_flap_detection,omitempty"`
	ExecuteHostChecks          *bool         `json:"execute_host_checks,omitempty"`
	ExecuteServiceChecks       *bool         `json:"execute_service_checks,omitempty"`
	AcceptPassiveHostChecks    *bool         `json:"accept_passive_host_checks,omitempty"`
	AcceptPassiveServiceChecks *bool         `json:"accept_passive_service_checks,omitempty"`
	CheckHostFreshness         *bool         `json:"check_host_freshness,omitempty"`
	CheckServiceFreshness      *bool         `json:"check_service_freshness,omitempty"`
	ProcessPerformanceData     *bool         `json:"process_performance_data,omitempty"`
	ObsessOverHosts            *bool         `json:"obsess_over_hosts,omitempty"`
	ObsessOverServices         *bool         `json:"obsess_over_services,omitempty"`
	HostCheckTimeout           time.Duration `json:"host_check_timeout,omitempty"`
	ServiceCheckTimeout        time.Duration `json:"service_check_timeout,omitempty"`
	NotificationTimeout        time.Duration `json:"notification_timeout,omitempty"`
	EventHandlerTimeout        time.Duration `json:"event_handler_timeout,omitempty"`
	CachedHostCheckHorizon     time.Duration `json:"cached_host_check_horizon,omitempty"`
	IllegalObjectNameChars     string        `json:"illegal_object_name_chars,omitempty"`
	IllegalMacroOutputChars    string        `json:"illegal_macro_output_chars,omitempty"`
	UseRegexpMatching          *bool         `json:"use_regexp_matching,omitempty"`
	UseTrueRegexpMatching      *bool         `json:"use_true_regexp_matching,omitempty"`
	EnableEnvironmentMacros    *bool         `json:"enable_environment_macros,omitempty"`
	PassiveHostChecksAreSoft   *bool         `json:"passive_host_checks_are_soft,omitempty"`
	TranslatePassiveHostChecks *bool         `json:"translate_passive_host_checks,omitempty"`
	GlobalHostEventHandler     string        `json:"global_host_event_handler,omitempty"`
	GlobalServiceEventHandler  string        `json:"global_service_event_handler,omitempty"`
	OCSPCommand                string        `json:"ocsp_command,omitempty"`
	OCHPCommand                string        `json:"ochp_command,omitempty"`
}

// Clone returns a deep copy of GlobalSettings.
func (g GlobalSettings) Clone() GlobalSettings {
	cp := g
	cp.EnableNotifications = CloneBoolPtr(g.EnableNotifications)
	cp.EnableEventHandlers = CloneBoolPtr(g.EnableEventHandlers)
	cp.EnableFlapDetection = CloneBoolPtr(g.EnableFlapDetection)
	cp.ExecuteHostChecks = CloneBoolPtr(g.ExecuteHostChecks)
	cp.ExecuteServiceChecks = CloneBoolPtr(g.ExecuteServiceChecks)
	cp.AcceptPassiveHostChecks = CloneBoolPtr(g.AcceptPassiveHostChecks)
	cp.AcceptPassiveServiceChecks = CloneBoolPtr(g.AcceptPassiveServiceChecks)
	cp.CheckHostFreshness = CloneBoolPtr(g.CheckHostFreshness)
	cp.CheckServiceFreshness = CloneBoolPtr(g.CheckServiceFreshness)
	cp.ProcessPerformanceData = CloneBoolPtr(g.ProcessPerformanceData)
	cp.ObsessOverHosts = CloneBoolPtr(g.ObsessOverHosts)
	cp.ObsessOverServices = CloneBoolPtr(g.ObsessOverServices)
	cp.UseRegexpMatching = CloneBoolPtr(g.UseRegexpMatching)
	cp.UseTrueRegexpMatching = CloneBoolPtr(g.UseTrueRegexpMatching)
	cp.EnableEnvironmentMacros = CloneBoolPtr(g.EnableEnvironmentMacros)
	cp.PassiveHostChecksAreSoft = CloneBoolPtr(g.PassiveHostChecksAreSoft)
	cp.TranslatePassiveHostChecks = CloneBoolPtr(g.TranslatePassiveHostChecks)
	return cp
}
