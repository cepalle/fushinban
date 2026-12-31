// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "time"

// GlobalSettings holds parsed Nagios/Shinken main-configuration directives
// (nagios.cfg / shinken.cfg) that govern runtime engine behavior.
// Pointer booleans/ints distinguish explicitly configured values from defaults.
type GlobalSettings struct {
	EnableNotifications              *bool          `json:"enable_notifications,omitempty"`
	EnableEventHandlers              *bool          `json:"enable_event_handlers,omitempty"`
	EnableFlapDetection              *bool          `json:"enable_flap_detection,omitempty"`
	ExecuteHostChecks                *bool          `json:"execute_host_checks,omitempty"`
	ExecuteServiceChecks             *bool          `json:"execute_service_checks,omitempty"`
	AcceptPassiveHostChecks          *bool          `json:"accept_passive_host_checks,omitempty"`
	AcceptPassiveServiceChecks       *bool          `json:"accept_passive_service_checks,omitempty"`
	CheckHostFreshness               *bool          `json:"check_host_freshness,omitempty"`
	CheckServiceFreshness            *bool          `json:"check_service_freshness,omitempty"`
	HostFreshnessCheckInterval       time.Duration  `json:"host_freshness_check_interval,omitempty"`
	ServiceFreshnessCheckInterval    time.Duration  `json:"service_freshness_check_interval,omitempty"`
	AdditionalFreshnessLatency       time.Duration  `json:"additional_freshness_latency,omitempty"`
	ProcessPerformanceData           *bool          `json:"process_performance_data,omitempty"`
	ObsessOverHosts                  *bool          `json:"obsess_over_hosts,omitempty"`
	ObsessOverServices               *bool          `json:"obsess_over_services,omitempty"`
	HostCheckTimeout                 time.Duration  `json:"host_check_timeout,omitempty"`
	ServiceCheckTimeout              time.Duration  `json:"service_check_timeout,omitempty"`
	ServiceCheckTimeoutState         string         `json:"service_check_timeout_state,omitempty"`
	NotificationTimeout              time.Duration  `json:"notification_timeout,omitempty"`
	EventHandlerTimeout              time.Duration  `json:"event_handler_timeout,omitempty"`
	CachedServiceCheckHorizon        time.Duration  `json:"cached_service_check_horizon,omitempty"`
	CachedHostCheckHorizon           time.Duration  `json:"cached_host_check_horizon,omitempty"`
	HostDownDisableServiceChecks     *bool          `json:"host_down_disable_service_checks,omitempty"`
	ServiceSkipCheckDependencyStatus *int           `json:"service_skip_check_dependency_status,omitempty"`
	ServiceSkipCheckParentStatus     *int           `json:"service_skip_check_parent_status,omitempty"`
	ServiceSkipCheckHostDownStatus   *int           `json:"service_skip_check_host_down_status,omitempty"`
	HostSkipCheckDependencyStatus    *int           `json:"host_skip_check_dependency_status,omitempty"`
	AllowEmptyHostgroupAssignment    *bool          `json:"allow_empty_hostgroup_assignment,omitempty"`
	SoftStateDependencies            *bool          `json:"soft_state_dependencies,omitempty"`
	MaxCheckResultFileAge            *time.Duration `json:"max_check_result_file_age,omitempty"`
	UseRetainedProgramState          *bool          `json:"use_retained_program_state,omitempty"`
	UseRetainedSchedulingInfo        *bool          `json:"use_retained_scheduling_info,omitempty"`
	RetainedHostAttributeMask        int            `json:"retained_host_attribute_mask,omitempty"`
	// The same for what is changed for the whole installation, and for the notifications of a
	// contact, about hosts and about services.
	RetainedProcessMasks         AttributeMasks `json:"retained_process_masks,omitzero"`
	RetainedContactMasks         AttributeMasks `json:"retained_contact_masks,omitzero"`
	RetainedServiceAttributeMask int            `json:"retained_service_attribute_mask,omitempty"`
	IllegalObjectNameChars       string         `json:"illegal_object_name_chars,omitempty"`
	IllegalMacroOutputChars      string         `json:"illegal_macro_output_chars,omitempty"`
	UseRegexpMatching            *bool          `json:"use_regexp_matching,omitempty"`
	UseTrueRegexpMatching        *bool          `json:"use_true_regexp_matching,omitempty"`
	EnableEnvironmentMacros      *bool          `json:"enable_environment_macros,omitempty"`
	KeepUnknownMacros            *bool          `json:"keep_unknown_macros,omitempty"`
	UseTimezone                  string         `json:"use_timezone,omitempty"`
	DateFormat                   string         `json:"date_format,omitempty"`
	AdminEmail                   string         `json:"admin_email,omitempty"`
	AdminPager                   string         `json:"admin_pager,omitempty"`
	PassiveHostChecksAreSoft     *bool          `json:"passive_host_checks_are_soft,omitempty"`
	TranslatePassiveHostChecks   *bool          `json:"translate_passive_host_checks,omitempty"`
	GlobalHostEventHandler       string         `json:"global_host_event_handler,omitempty"`
	GlobalServiceEventHandler    string         `json:"global_service_event_handler,omitempty"`
	OCSPCommand                  string         `json:"ocsp_command,omitempty"`
	OCHPCommand                  string         `json:"ochp_command,omitempty"`
	OCSPTimeout                  time.Duration  `json:"ocsp_timeout,omitempty"`
	OCHPTimeout                  time.Duration  `json:"ochp_timeout,omitempty"`
	PerfdataTimeout              time.Duration  `json:"perfdata_timeout,omitempty"`
	HostPerfdata                 PerfdataExport `json:"host_perfdata,omitzero"`
	ServicePerfdata              PerfdataExport `json:"service_perfdata,omitzero"`
	LogRotationMethod            string         `json:"log_rotation_method,omitempty"`
	LogNotifications             *bool          `json:"log_notifications,omitempty"`
	LogServiceRetries            *bool          `json:"log_service_retries,omitempty"`
	LogHostRetries               *bool          `json:"log_host_retries,omitempty"`
	LogEventHandlers             *bool          `json:"log_event_handlers,omitempty"`
	LogInitialStates             *bool          `json:"log_initial_states,omitempty"`
	LogCurrentStates             *bool          `json:"log_current_states,omitempty"`
	TimeChangeThreshold          time.Duration  `json:"time_change_threshold,omitempty"`
	RetentionSchedulingHorizon   time.Duration  `json:"retention_scheduling_horizon,omitempty"`
	// PredictiveHostDependencyChecks and PredictiveServiceDependencyChecks have the objects that
	// one depends on checked before its contacts are notified. Not set means yes.
	PredictiveHostDependencyChecks    *bool `json:"predictive_host_dependency_checks,omitempty"`
	PredictiveServiceDependencyChecks *bool `json:"predictive_service_dependency_checks,omitempty"`
	// AutoRescheduleInterval is how often the checks due within AutoRescheduleWindow are spread
	// evenly over it, 0 for never.
	AutoRescheduleInterval         time.Duration `json:"auto_reschedule_interval,omitempty"`
	AutoRescheduleWindow           time.Duration `json:"auto_reschedule_window,omitempty"`
	LogExternalCommands            *bool         `json:"log_external_commands,omitempty"`
	LogPassiveChecks               *bool         `json:"log_passive_checks,omitempty"`
	NoEventHandlersDuringDowntimes *bool         `json:"no_event_handlers_during_downtimes,omitempty"`
	TimeoutExitStatus              *int          `json:"timeout_exit_status,omitempty"`
	UseLargeInstallationTweaks     *bool         `json:"use_large_installation_tweaks,omitempty"`
	WebsiteURL                     string        `json:"website_url,omitempty"`
	Files                          MainFiles     `json:"files,omitzero"`
}

// AttributeMasks are the bits of the attributes not kept across restarts.
type AttributeMasks struct {
	Host    int `json:"host,omitempty"`
	Service int `json:"service,omitempty"`
}

// Forgets reports whether a change of attr is lost at the next start.
func (m AttributeMasks) Forgets(attr Attribute) bool {
	mask := m.Service
	if attr.ConcernsObject(ObjectHost) {
		mask = m.Host
	}
	return uint64(max(mask, 0))&attr.ModifiedBit() != 0
}

// PerfdataExport tells what to do with the performance data of hosts, or of services, besides
// storing it.
type PerfdataExport struct {
	// Command runs after each check.
	Command string `json:"command,omitempty"`
	// File gets a line made from Template after each check.
	File     string `json:"file,omitempty"`
	Template string `json:"template,omitempty"`
	// Mode is "a" to append to the file, "w" to begin with an empty one, "p" for a named pipe.
	Mode string `json:"mode,omitempty"`
	// ProcessingCommand runs every ProcessingInterval, while the file is closed.
	ProcessingCommand  string        `json:"processing_command,omitempty"`
	ProcessingInterval time.Duration `json:"processing_interval,omitempty"`
	// SkipEmpty leaves out the checks without performance data.
	SkipEmpty bool `json:"skip_empty,omitempty"`
}

// MainFiles are the files that nagios.cfg names, "" for those it does not.
type MainFiles struct {
	// InUse is set when these files are to be read and written, as Nagios does. Otherwise only
	// macros tell about them.
	InUse          bool   `json:"in_use,omitempty"`
	MainConfig     string `json:"main_config,omitempty"`
	Resource       string `json:"resource,omitempty"`
	ObjectCache    string `json:"object_cache,omitempty"`
	Precached      string `json:"precached,omitempty"`
	Status         string `json:"status,omitempty"`
	Retention      string `json:"retention,omitempty"`
	Log            string `json:"log,omitempty"`
	LogArchiveDir  string `json:"log_archive_dir,omitempty"`
	Command        string `json:"command,omitempty"`
	CheckResultDir string `json:"check_result_dir,omitempty"`
	Temp           string `json:"temp,omitempty"`
	TempDir        string `json:"temp_dir,omitempty"`
	QuerySocket    string `json:"query_socket,omitempty"`
	Lock           string `json:"lock,omitempty"`
	// StatusInterval is how often the status file is written, 0 when the configuration does not tell.
	StatusInterval time.Duration `json:"status_interval,omitempty"`
	// RetentionInterval is the same for the retention file: 0 writes it only at the end.
	RetentionInterval time.Duration `json:"retention_interval,omitempty"`
	// Syslog is set when the log also goes to the syslog of the computer.
	Syslog bool `json:"syslog,omitempty"`
	// NoRetention is set when the retention file is not wanted.
	NoRetention bool `json:"no_retention,omitempty"`
}

// FilesInUse are the files of the main file that the Broker and the Receiver read and write.
type FilesInUse struct {
	MainFiles
	HostPerfdata    PerfdataFile `json:"host_perfdata,omitzero"`
	ServicePerfdata PerfdataFile `json:"service_perfdata,omitzero"`
	// UserMacros are the $USERn$ macros that the processing commands need.
	UserMacros map[string]string `json:"user_macros,omitempty"`
}

// PerfdataFile is a file of performance data, and the command that takes care of it.
type PerfdataFile struct {
	Path string `json:"path,omitempty"`
	Mode string `json:"mode,omitempty"` // see PerfdataExport
	// CommandLine runs every Interval, "" for none.
	CommandLine string        `json:"command_line,omitempty"`
	Args        []string      `json:"args,omitempty"` // $ARGn$
	Interval    time.Duration `json:"interval,omitempty"`
	Timeout     time.Duration `json:"timeout,omitempty"`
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
	if g.MaxCheckResultFileAge != nil {
		age := *g.MaxCheckResultFileAge
		cp.MaxCheckResultFileAge = &age
	}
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
	cp.LogCurrentStates = CloneBoolPtr(g.LogCurrentStates)
	cp.LogExternalCommands = CloneBoolPtr(g.LogExternalCommands)
	cp.LogPassiveChecks = CloneBoolPtr(g.LogPassiveChecks)
	cp.PredictiveHostDependencyChecks = CloneBoolPtr(g.PredictiveHostDependencyChecks)
	cp.PredictiveServiceDependencyChecks = CloneBoolPtr(g.PredictiveServiceDependencyChecks)
	cp.NoEventHandlersDuringDowntimes = CloneBoolPtr(g.NoEventHandlersDuringDowntimes)
	cp.TimeoutExitStatus = CloneIntPtr(g.TimeoutExitStatus)
	cp.UseLargeInstallationTweaks = CloneBoolPtr(g.UseLargeInstallationTweaks)
	return cp
}
