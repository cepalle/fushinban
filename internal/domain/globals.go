// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "time"

// GlobalSettings holds parsed Nagios/Shinken main-configuration directives
// (nagios.cfg / shinken.cfg) that govern runtime engine behavior.
// Pointer booleans/ints distinguish explicitly configured values from defaults.
type GlobalSettings struct {
	EnableNotifications                     *bool         `json:"enable_notifications,omitempty"`
	EnableEventHandlers                     *bool         `json:"enable_event_handlers,omitempty"`
	EnableFlapDetection                     *bool         `json:"enable_flap_detection,omitempty"`
	ExecuteHostChecks                       *bool         `json:"execute_host_checks,omitempty"`
	ExecuteServiceChecks                    *bool         `json:"execute_service_checks,omitempty"`
	AcceptPassiveHostChecks                 *bool         `json:"accept_passive_host_checks,omitempty"`
	AcceptPassiveServiceChecks              *bool         `json:"accept_passive_service_checks,omitempty"`
	CheckHostFreshness                      *bool         `json:"check_host_freshness,omitempty"`
	CheckServiceFreshness                   *bool         `json:"check_service_freshness,omitempty"`
	HostFreshnessCheckInterval              time.Duration `json:"host_freshness_check_interval,omitempty"`
	ServiceFreshnessCheckInterval           time.Duration `json:"service_freshness_check_interval,omitempty"`
	AdditionalFreshnessLatency              time.Duration `json:"additional_freshness_latency,omitempty"`
	ProcessPerformanceData                  *bool         `json:"process_performance_data,omitempty"`
	ObsessOverHosts                         *bool         `json:"obsess_over_hosts,omitempty"`
	ObsessOverServices                      *bool         `json:"obsess_over_services,omitempty"`
	HostCheckTimeout                        time.Duration `json:"host_check_timeout,omitempty"`
	ServiceCheckTimeout                     time.Duration `json:"service_check_timeout,omitempty"`
	ServiceCheckTimeoutState                string        `json:"service_check_timeout_state,omitempty"`
	NotificationTimeout                     time.Duration `json:"notification_timeout,omitempty"`
	EventHandlerTimeout                     time.Duration `json:"event_handler_timeout,omitempty"`
	CachedHostCheckHorizon                  time.Duration `json:"cached_host_check_horizon,omitempty"`
	HostDownDisableServiceChecks            *bool         `json:"host_down_disable_service_checks,omitempty"`
	ServiceSkipCheckDependencyStatus        *int          `json:"service_skip_check_dependency_status,omitempty"`
	ServiceSkipCheckParentStatus            *int          `json:"service_skip_check_parent_status,omitempty"`
	ServiceSkipCheckHostDownStatus          *int          `json:"service_skip_check_host_down_status,omitempty"`
	HostSkipCheckDependencyStatus           *int          `json:"host_skip_check_dependency_status,omitempty"`
	AllowEmptyHostgroupAssignment           *bool         `json:"allow_empty_hostgroup_assignment,omitempty"`
	SoftStateDependencies                   *bool         `json:"soft_state_dependencies,omitempty"`
	AutoRescheduleChecks                    *bool         `json:"auto_reschedule_checks,omitempty"`
	AutoReschedulingInterval                time.Duration `json:"auto_rescheduling_interval,omitempty"`
	AutoReschedulingWindow                  time.Duration `json:"auto_rescheduling_window,omitempty"`
	EnablePredictiveHostDependencyChecks    *bool         `json:"enable_predictive_host_dependency_checks,omitempty"`
	EnablePredictiveServiceDependencyChecks *bool         `json:"enable_predictive_service_dependency_checks,omitempty"`
	MaxConcurrentChecks                     int           `json:"max_concurrent_checks,omitempty"`
	MaxCheckResultFileAge                   time.Duration `json:"max_check_result_file_age,omitempty"`
	UseRetainedProgramState                 *bool         `json:"use_retained_program_state,omitempty"`
	UseRetainedSchedulingInfo               *bool         `json:"use_retained_scheduling_info,omitempty"`
	RetainedHostAttributeMask               int           `json:"retained_host_attribute_mask,omitempty"`
	RetainedServiceAttributeMask            int           `json:"retained_service_attribute_mask,omitempty"`
	IllegalObjectNameChars                  string        `json:"illegal_object_name_chars,omitempty"`
	IllegalMacroOutputChars                 string        `json:"illegal_macro_output_chars,omitempty"`
	UseRegexpMatching                       *bool         `json:"use_regexp_matching,omitempty"`
	UseTrueRegexpMatching                   *bool         `json:"use_true_regexp_matching,omitempty"`
	EnableEnvironmentMacros                 *bool         `json:"enable_environment_macros,omitempty"`
	KeepUnknownMacros                       *bool         `json:"keep_unknown_macros,omitempty"`
	UseTimezone                             string        `json:"use_timezone,omitempty"`
	DateFormat                              string        `json:"date_format,omitempty"`
	AdminEmail                              string        `json:"admin_email,omitempty"`
	AdminPager                              string        `json:"admin_pager,omitempty"`
	PassiveHostChecksAreSoft                *bool         `json:"passive_host_checks_are_soft,omitempty"`
	TranslatePassiveHostChecks              *bool         `json:"translate_passive_host_checks,omitempty"`
	GlobalHostEventHandler                  string        `json:"global_host_event_handler,omitempty"`
	GlobalServiceEventHandler               string        `json:"global_service_event_handler,omitempty"`
	OCSPCommand                             string        `json:"ocsp_command,omitempty"`
	OCHPCommand                             string        `json:"ochp_command,omitempty"`
	LogRotationMethod                       string        `json:"log_rotation_method,omitempty"`
	LogNotifications                        *bool         `json:"log_notifications,omitempty"`
	LogServiceRetries                       *bool         `json:"log_service_retries,omitempty"`
	LogHostRetries                          *bool         `json:"log_host_retries,omitempty"`
	LogEventHandlers                        *bool         `json:"log_event_handlers,omitempty"`
	LogInitialStates                        *bool         `json:"log_initial_states,omitempty"`
	LogExternalCommands                     *bool         `json:"log_external_commands,omitempty"`
	LogPassiveChecks                        *bool         `json:"log_passive_checks,omitempty"`
	LogLongPluginOutput                     *bool         `json:"log_long_plugin_output,omitempty"`
	EscapeHTMLTags                          *bool         `json:"escape_html_tags,omitempty"`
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
	cp.HostDownDisableServiceChecks = CloneBoolPtr(g.HostDownDisableServiceChecks)
	cp.ServiceSkipCheckDependencyStatus = CloneIntPtr(g.ServiceSkipCheckDependencyStatus)
	cp.ServiceSkipCheckParentStatus = CloneIntPtr(g.ServiceSkipCheckParentStatus)
	cp.ServiceSkipCheckHostDownStatus = CloneIntPtr(g.ServiceSkipCheckHostDownStatus)
	cp.HostSkipCheckDependencyStatus = CloneIntPtr(g.HostSkipCheckDependencyStatus)
	cp.AllowEmptyHostgroupAssignment = CloneBoolPtr(g.AllowEmptyHostgroupAssignment)
	cp.SoftStateDependencies = CloneBoolPtr(g.SoftStateDependencies)
	cp.AutoRescheduleChecks = CloneBoolPtr(g.AutoRescheduleChecks)
	cp.EnablePredictiveHostDependencyChecks = CloneBoolPtr(g.EnablePredictiveHostDependencyChecks)
	cp.EnablePredictiveServiceDependencyChecks = CloneBoolPtr(g.EnablePredictiveServiceDependencyChecks)
	cp.UseRetainedProgramState = CloneBoolPtr(g.UseRetainedProgramState)
	cp.UseRetainedSchedulingInfo = CloneBoolPtr(g.UseRetainedSchedulingInfo)
	cp.UseRegexpMatching = CloneBoolPtr(g.UseRegexpMatching)
	cp.UseTrueRegexpMatching = CloneBoolPtr(g.UseTrueRegexpMatching)
	cp.EnableEnvironmentMacros = CloneBoolPtr(g.EnableEnvironmentMacros)
	cp.KeepUnknownMacros = CloneBoolPtr(g.KeepUnknownMacros)
	cp.PassiveHostChecksAreSoft = CloneBoolPtr(g.PassiveHostChecksAreSoft)
	cp.TranslatePassiveHostChecks = CloneBoolPtr(g.TranslatePassiveHostChecks)
	cp.LogNotifications = CloneBoolPtr(g.LogNotifications)
	cp.LogServiceRetries = CloneBoolPtr(g.LogServiceRetries)
	cp.LogHostRetries = CloneBoolPtr(g.LogHostRetries)
	cp.LogEventHandlers = CloneBoolPtr(g.LogEventHandlers)
	cp.LogInitialStates = CloneBoolPtr(g.LogInitialStates)
	cp.LogExternalCommands = CloneBoolPtr(g.LogExternalCommands)
	cp.LogPassiveChecks = CloneBoolPtr(g.LogPassiveChecks)
	cp.LogLongPluginOutput = CloneBoolPtr(g.LogLongPluginOutput)
	cp.EscapeHTMLTags = CloneBoolPtr(g.EscapeHTMLTags)
	return cp
}
