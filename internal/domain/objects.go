// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"strconv"
	"strings"
	"time"
)

// ServiceKey uniquely identifies a service attached to a host.
type ServiceKey struct {
	HostName    string `json:"host_name"`
	Description string `json:"description"`
}

func (k ServiceKey) String() string {
	return k.HostName + "/" + k.Description
}

func (k ServiceKey) Key() string {
	return k.HostName + "\x00" + k.Description
}

// TimeRange represents a minute-of-day window [StartMin, EndMin) within 0..1440.
type TimeRange struct {
	StartMin int `json:"start_min"`
	EndMin   int `json:"end_min"`
}

// DateException models specific calendar dates, ranges, month-days, day-of-month, or nth weekdays.
type DateException struct {
	Kind         DateExceptionKind `json:"kind"`
	Year         int               `json:"year,omitempty"`
	Month        time.Month        `json:"month,omitempty"`
	Day          int               `json:"day,omitempty"`
	Weekday      time.Weekday      `json:"weekday,omitempty"`
	Nth          int               `json:"nth,omitempty"` // positive (1st..5th) or negative (-1 last)
	EndYear      int               `json:"end_year,omitempty"`
	EndMonth     time.Month        `json:"end_month,omitempty"`
	EndDay       int               `json:"end_day,omitempty"`
	EndWeekday   time.Weekday      `json:"end_weekday,omitempty"`
	EndNth       int               `json:"end_nth,omitempty"`
	SkipInterval int               `json:"skip_interval,omitempty"`
	Ranges       []TimeRange       `json:"ranges"`
	Raw          string            `json:"raw"`
}

// TimePeriod defines active monitoring or notification windows.
type TimePeriod struct {
	Name       string                       `json:"name"`
	Alias      string                       `json:"alias"`
	Weekdays   map[time.Weekday][]TimeRange `json:"weekdays,omitempty"`
	Exceptions []DateException              `json:"exceptions,omitempty"`
	Exclude    []string                     `json:"exclude,omitempty"`
}

// Command defines a check or notification command line.
type Command struct {
	Name        string `json:"name"`
	CommandLine string `json:"command_line"`
}

// Contact defines an alert recipient.
type Contact struct {
	Name                        string            `json:"name"`
	Alias                       string            `json:"alias"`
	Email                       string            `json:"email"`
	Pager                       string            `json:"pager,omitempty"`
	Addresses                   []string          `json:"addresses,omitempty"`
	MinimumImportance           int               `json:"minimum_importance,omitempty"`
	CanSubmitCommands           *bool             `json:"can_submit_commands,omitempty"` // nil is yes
	RetainStatusInformation     *bool             `json:"retain_status_information,omitempty"`
	RetainNonStatusInformation  *bool             `json:"retain_nonstatus_information,omitempty"`
	HostNotificationPeriod      string            `json:"host_notification_period"`
	ServiceNotificationPeriod   string            `json:"service_notification_period"`
	HostNotificationOptions     []string          `json:"host_notification_options,omitempty"`
	ServiceNotificationOptions  []string          `json:"service_notification_options,omitempty"`
	HostNotificationCommands    []string          `json:"host_notification_commands,omitempty"`
	ServiceNotificationCommands []string          `json:"service_notification_commands,omitempty"`
	HostNotificationsEnabled    bool              `json:"host_notifications_enabled"`
	ServiceNotificationsEnabled bool              `json:"service_notifications_enabled"`
	NotificationWays            []string          `json:"notification_ways,omitempty"`
	ContactGroups               []string          `json:"contact_groups,omitempty"`
	CustomVars                  map[string]string `json:"custom_vars,omitempty"`
	// MinBusinessImpact is that of NotificationWay, for what the contact receives without any.
	MinBusinessImpact BusinessImpact `json:"min_business_impact,omitempty"`
}

// NotificationWay defines a Shinken per-channel notification routing policy for contacts.
type NotificationWay struct {
	Name                        string         `json:"name"`
	Alias                       string         `json:"alias,omitempty"`
	HostNotificationPeriod      string         `json:"host_notification_period,omitempty"`
	ServiceNotificationPeriod   string         `json:"service_notification_period,omitempty"`
	HostNotificationOptions     []string       `json:"host_notification_options,omitempty"`
	ServiceNotificationOptions  []string       `json:"service_notification_options,omitempty"`
	HostNotificationCommands    []string       `json:"host_notification_commands,omitempty"`
	ServiceNotificationCommands []string       `json:"service_notification_commands,omitempty"`
	MinBusinessImpact           BusinessImpact `json:"min_business_impact"`
}

// ContactGroup groups contacts together.
type ContactGroup struct {
	Name                string   `json:"name"`
	Alias               string   `json:"alias"`
	Members             []string `json:"members,omitempty"`
	ContactGroupMembers []string `json:"contactgroup_members,omitempty"`
}

// HostGroup groups hosts together.
type HostGroup struct {
	Name             string   `json:"name"`
	Alias            string   `json:"alias"`
	Members          []string `json:"members,omitempty"`
	HostGroupMembers []string `json:"hostgroup_members,omitempty"`
	Notes            string   `json:"notes,omitempty"`
	NotesURL         string   `json:"notes_url,omitempty"`
	ActionURL        string   `json:"action_url,omitempty"`
	// Contacts and ContactGroups are told of the problems of all the hosts of the group.
	Contacts      []string `json:"contacts,omitempty"`
	ContactGroups []string `json:"contact_groups,omitempty"`
}

// ServiceGroup groups services together.
type ServiceGroup struct {
	Name                string       `json:"name"`
	Alias               string       `json:"alias"`
	Members             []ServiceKey `json:"members,omitempty"`
	ServiceGroupMembers []string     `json:"servicegroup_members,omitempty"`
	Notes               string       `json:"notes,omitempty"`
	NotesURL            string       `json:"notes_url,omitempty"`
	ActionURL           string       `json:"action_url,omitempty"`
	// Contacts and ContactGroups are told of the problems of all the services of the group.
	Contacts      []string `json:"contacts,omitempty"`
	ContactGroups []string `json:"contact_groups,omitempty"`
}

// Host defines the immutable compiled configuration of a monitored host.
type Host struct {
	Name                       string            `json:"name"`
	DisplayName                string            `json:"display_name,omitempty"`
	Alias                      string            `json:"alias"`
	Address                    string            `json:"address"`
	Parents                    []string          `json:"parents,omitempty"`
	HostGroups                 []string          `json:"host_groups,omitempty"`
	CheckCommand               string            `json:"check_command"`
	CheckPeriod                string            `json:"check_period"`
	CheckInterval              time.Duration     `json:"check_interval"`
	RetryInterval              time.Duration     `json:"retry_interval"`
	MaxCheckAttempts           int               `json:"max_check_attempts"`
	CheckTimeout               time.Duration     `json:"check_timeout"`
	CheckFreshness             bool              `json:"check_freshness,omitempty"`
	FreshnessThreshold         time.Duration     `json:"freshness_threshold,omitempty"`
	ActiveChecksEnabled        bool              `json:"active_checks_enabled"`
	PassiveChecksEnabled       bool              `json:"passive_checks_enabled"`
	NotificationsEnabled       bool              `json:"notifications_enabled"`
	NotificationInterval       time.Duration     `json:"notification_interval"`
	NotificationPeriod         string            `json:"notification_period"`
	NotificationOptions        []string          `json:"notification_options,omitempty"`
	FirstNotifDelay            time.Duration     `json:"first_notification_delay"`
	Contacts                   []string          `json:"contacts,omitempty"`
	ContactGroups              []string          `json:"contact_groups,omitempty"`
	FlapDetectionEnabled       bool              `json:"flap_detection_enabled"`
	FlapDetectionOptions       []string          `json:"flap_detection_options,omitempty"`
	StalkingOptions            []string          `json:"stalking_options,omitempty"`
	InitialState               string            `json:"initial_state,omitempty"`
	LowFlapThreshold           float64           `json:"low_flap_threshold"`
	HighFlapThreshold          float64           `json:"high_flap_threshold"`
	BusinessImpact             BusinessImpact    `json:"business_impact"`
	Importance                 int               `json:"importance,omitempty"`
	SLATarget                  float64           `json:"sla_target,omitempty"`
	SLAWarningMargin           float64           `json:"sla_warning_margin,omitempty"`
	SLAWindow                  string            `json:"sla_window,omitempty"`
	SLAPeriod                  string            `json:"sla_period,omitempty"`
	SLABurnRateAlert           bool              `json:"sla_burn_rate_alert,omitempty"`
	Realm                      string            `json:"realm"`
	EventHandler               string            `json:"event_handler,omitempty"`
	EventHandlerEnabled        bool              `json:"event_handler_enabled"`
	CheckModulations           []string          `json:"check_modulations,omitempty"`
	ResultModulations          []string          `json:"result_modulations,omitempty"`
	BIModulations              []string          `json:"business_impact_modulations,omitempty"`
	MacroModulations           []string          `json:"macro_modulations,omitempty"`
	Triggers                   []string          `json:"triggers,omitempty"`
	Notes                      string            `json:"notes,omitempty"`
	NotesURL                   string            `json:"notes_url,omitempty"`
	ActionURL                  string            `json:"action_url,omitempty"`
	IconImage                  string            `json:"icon_image,omitempty"`
	IconImageAlt               string            `json:"icon_image_alt,omitempty"`
	StatusMapImage             string            `json:"statusmap_image,omitempty"`
	Coords2D                   string            `json:"coords_2d,omitempty"`
	Coords3D                   string            `json:"coords_3d,omitempty"`
	VRMLImage                  string            `json:"vrml_image,omitempty"`
	PollerTag                  string            `json:"poller_tag,omitempty"`
	ReactionnerTag             string            `json:"reactionner_tag,omitempty"`
	ObsessOver                 bool              `json:"obsess_over,omitempty"`
	ProcessPerformanceData     *bool             `json:"process_performance_data,omitempty"`
	RetainStatusInformation    *bool             `json:"retain_status_information,omitempty"`
	RetainNonStatusInformation *bool             `json:"retain_nonstatus_information,omitempty"`
	CustomVars                 map[string]string `json:"custom_vars,omitempty"`
	BPRule                     string            `json:"bp_rule,omitempty"`
	// Labels are what the "l:" selector of business rules looks for.
	Labels []string `json:"labels,omitempty"`
	// Templates are the templates of the host that a "t:" selector looks for.
	Templates []string `json:"templates,omitempty"`
	ObjectOptions
}

// Service defines the immutable compiled configuration of a monitored service.
type Service struct {
	HostName                   string            `json:"host_name"`
	Description                string            `json:"description"`
	DisplayName                string            `json:"display_name"`
	Parents                    []ServiceKey      `json:"parents,omitempty"`
	ServiceGroups              []string          `json:"service_groups,omitempty"`
	CheckCommand               string            `json:"check_command"`
	BPRule                     string            `json:"bp_rule,omitempty"`
	CheckPeriod                string            `json:"check_period"`
	CheckInterval              time.Duration     `json:"check_interval"`
	RetryInterval              time.Duration     `json:"retry_interval"`
	MaxCheckAttempts           int               `json:"max_check_attempts"`
	CheckTimeout               time.Duration     `json:"check_timeout"`
	CheckFreshness             bool              `json:"check_freshness,omitempty"`
	FreshnessThreshold         time.Duration     `json:"freshness_threshold,omitempty"`
	ActiveChecksEnabled        bool              `json:"active_checks_enabled"`
	PassiveChecksEnabled       bool              `json:"passive_checks_enabled"`
	IsVolatile                 bool              `json:"is_volatile"`
	NotificationsEnabled       bool              `json:"notifications_enabled"`
	NotificationInterval       time.Duration     `json:"notification_interval"`
	NotificationPeriod         string            `json:"notification_period"`
	NotificationOptions        []string          `json:"notification_options,omitempty"`
	FirstNotifDelay            time.Duration     `json:"first_notification_delay"`
	Contacts                   []string          `json:"contacts,omitempty"`
	ContactGroups              []string          `json:"contact_groups,omitempty"`
	FlapDetectionEnabled       bool              `json:"flap_detection_enabled"`
	FlapDetectionOptions       []string          `json:"flap_detection_options,omitempty"`
	StalkingOptions            []string          `json:"stalking_options,omitempty"`
	InitialState               string            `json:"initial_state,omitempty"`
	LowFlapThreshold           float64           `json:"low_flap_threshold"`
	HighFlapThreshold          float64           `json:"high_flap_threshold"`
	BusinessImpact             BusinessImpact    `json:"business_impact"`
	Importance                 int               `json:"importance,omitempty"`
	SLATarget                  float64           `json:"sla_target,omitempty"`
	SLAWarningMargin           float64           `json:"sla_warning_margin,omitempty"`
	SLAWindow                  string            `json:"sla_window,omitempty"`
	SLAPeriod                  string            `json:"sla_period,omitempty"`
	SLABurnRateAlert           bool              `json:"sla_burn_rate_alert,omitempty"`
	Realm                      string            `json:"realm"`
	EventHandler               string            `json:"event_handler,omitempty"`
	EventHandlerEnabled        bool              `json:"event_handler_enabled"`
	CheckModulations           []string          `json:"check_modulations,omitempty"`
	ResultModulations          []string          `json:"result_modulations,omitempty"`
	BIModulations              []string          `json:"business_impact_modulations,omitempty"`
	MacroModulations           []string          `json:"macro_modulations,omitempty"`
	Triggers                   []string          `json:"triggers,omitempty"`
	Notes                      string            `json:"notes,omitempty"`
	NotesURL                   string            `json:"notes_url,omitempty"`
	ActionURL                  string            `json:"action_url,omitempty"`
	IconImage                  string            `json:"icon_image,omitempty"`
	IconImageAlt               string            `json:"icon_image_alt,omitempty"`
	StatusMapImage             string            `json:"statusmap_image,omitempty"`
	Coords2D                   string            `json:"coords_2d,omitempty"`
	PollerTag                  string            `json:"poller_tag,omitempty"`
	ReactionnerTag             string            `json:"reactionner_tag,omitempty"`
	ObsessOver                 bool              `json:"obsess_over,omitempty"`
	ProcessPerformanceData     *bool             `json:"process_performance_data,omitempty"`
	RetainStatusInformation    *bool             `json:"retain_status_information,omitempty"`
	RetainNonStatusInformation *bool             `json:"retain_nonstatus_information,omitempty"`
	CustomVars                 map[string]string `json:"custom_vars,omitempty"`
	Labels                     []string          `json:"labels,omitempty"`
	// IgnoresHost is set by host_dependency_enabled 0: the state of the host changes nothing for
	// the service.
	IgnoresHost bool `json:"ignores_host,omitempty"`
	ObjectOptions
}

// ObjectOptions are settings of hosts and services that few of them use.
type ObjectOptions struct {
	// MaintenancePeriod is when the object is in downtime.
	MaintenancePeriod string `json:"maintenance_period,omitempty"`
	// EventHandlerPeriod is when the event handler of the object may run.
	EventHandlerPeriod  string               `json:"event_handler_period,omitempty"`
	MaintenanceCheck    *MaintenanceCheck    `json:"maintenance_check,omitempty"`
	BusinessRuleOptions *BusinessRuleOptions `json:"business_rule_options,omitempty"`
	Snapshot            *Snapshot            `json:"snapshot,omitempty"`
}

// MaintenanceCheck is the command that tells whether an object is in maintenance: it exits with 2 when
// it is, and with 0 when it is in production.
type MaintenanceCheck struct {
	Command  string        `json:"command"`
	Period   string        `json:"period,omitempty"`
	Interval time.Duration `json:"interval"`
	// RetryInterval replaces Interval while the object is in maintenance, unless it is 0.
	RetryInterval time.Duration `json:"retry_interval,omitempty"`
}

// BusinessRuleOptions complete the rule of an object.
type BusinessRuleOptions struct {
	// OutputTemplate is the text shown for the object, in place of the explanation of the rule.
	OutputTemplate string `json:"output_template,omitempty"`
	// SmartNotifications holds back the problems whose causes are all acknowledged.
	SmartNotifications bool `json:"smart_notifications,omitempty"`
	// DowntimeAsAck makes SmartNotifications count a cause in downtime as acknowledged.
	DowntimeAsAck bool `json:"downtime_as_ack,omitempty"`
}

// Snapshot is the command that records the environment of an object in trouble.
type Snapshot struct {
	Command  string        `json:"command"`
	Period   string        `json:"period,omitempty"`
	Criteria []string      `json:"criteria,omitempty"`
	Interval time.Duration `json:"interval"`
}

func (s Service) Key() ServiceKey {
	return ServiceKey{HostName: s.HostName, Description: s.Description}
}

// HostDependency encodes a master -> dependent host dependency.
type HostDependency struct {
	HostName                    string   `json:"host_name"`
	DependentHostName           string   `json:"dependent_host_name"`
	ExecutionFailureCriteria    []string `json:"execution_failure_criteria,omitempty"`
	NotificationFailureCriteria []string `json:"notification_failure_criteria,omitempty"`
	DependencyPeriod            string   `json:"dependency_period,omitempty"`
	InheritsParent              bool     `json:"inherits_parent"`
}

// ServiceDependency encodes a master -> dependent service dependency.
type ServiceDependency struct {
	HostName                    string   `json:"host_name"`
	ServiceDescription          string   `json:"service_description"`
	DependentHostName           string   `json:"dependent_host_name"`
	DependentServiceDescription string   `json:"dependent_service_description"`
	ExecutionFailureCriteria    []string `json:"execution_failure_criteria,omitempty"`
	NotificationFailureCriteria []string `json:"notification_failure_criteria,omitempty"`
	DependencyPeriod            string   `json:"dependency_period,omitempty"`
	InheritsParent              bool     `json:"inherits_parent"`
}

// HostEscalation escalates host notifications for matching notification numbers.
type HostEscalation struct {
	HostName             string        `json:"host_name"`
	FirstNotification    int           `json:"first_notification"`
	LastNotification     int           `json:"last_notification"`
	NotificationInterval time.Duration `json:"notification_interval"`
	EscalationPeriod     string        `json:"escalation_period,omitempty"`
	EscalationOptions    []string      `json:"escalation_options,omitempty"`
	Contacts             []string      `json:"contacts,omitempty"`
	ContactGroups        []string      `json:"contact_groups,omitempty"`
	EscalationTime
}

// EscalationTime is what escalations of hosts and services have in common that Nagios does not know:
// they may depend on how long a problem has lasted, and no more on the number of notifications.
type EscalationTime struct {
	// Name is that of the escalation object it comes from.
	Name                  string        `json:"name,omitempty"`
	FirstNotificationTime time.Duration `json:"first_notification_time,omitempty"`
	LastNotificationTime  time.Duration `json:"last_notification_time,omitempty"` // 0 for no end
	// KeepsInterval leaves the time between two notifications to the host or service.
	KeepsInterval bool `json:"keeps_interval,omitempty"`
}

// TimeBased reports whether the duration of the problem decides.
func (e *EscalationTime) TimeBased() bool {
	return e.FirstNotificationTime > 0 || e.LastNotificationTime > 0
}

// ServiceEscalation escalates service notifications for matching notification numbers.
type ServiceEscalation struct {
	HostName             string        `json:"host_name"`
	ServiceDescription   string        `json:"service_description"`
	FirstNotification    int           `json:"first_notification"`
	LastNotification     int           `json:"last_notification"`
	NotificationInterval time.Duration `json:"notification_interval"`
	EscalationPeriod     string        `json:"escalation_period,omitempty"`
	EscalationOptions    []string      `json:"escalation_options,omitempty"`
	Contacts             []string      `json:"contacts,omitempty"`
	ContactGroups        []string      `json:"contact_groups,omitempty"`
	EscalationTime
}

// Realm represents a Fushinban scheduling/isolation domain.
type Realm struct {
	Name         string   `json:"name"`
	Default      bool     `json:"default"`
	RealmMembers []string `json:"realm_members,omitempty"`
}

// SatelliteConfig describes a configured Fushinban daemon instance.
type SatelliteConfig struct {
	Name            string        `json:"name"`
	Role            DaemonRole    `json:"role"`
	Address         string        `json:"address"`
	Port            int           `json:"port"`
	Realm           string        `json:"realm"`
	Spare           bool          `json:"spare"`
	Passive         bool          `json:"passive,omitempty"`
	Modules         []string      `json:"modules,omitempty"`
	ManageSubRealms bool          `json:"manage_sub_realms,omitempty"`
	DataTimeout     time.Duration `json:"data_timeout,omitempty"`
	PollerTags      []string      `json:"poller_tags,omitempty"`
	ReactionnerTags []string      `json:"reactionner_tags,omitempty"`
}

// CheckModulation overrides a check_command (and optional scheduling parameters) during a specific timeperiod.
type CheckModulation struct {
	Name             string        `json:"name"`
	CheckCommand     string        `json:"check_command"`
	CheckPeriod      string        `json:"check_period"`
	CheckInterval    time.Duration `json:"check_interval,omitempty"`
	RetryInterval    time.Duration `json:"retry_interval,omitempty"`
	MaxCheckAttempts int           `json:"max_check_attempts,omitempty"`
}

// ResultModulation remaps check exit codes during a specific timeperiod.
type ResultModulation struct {
	Name               string      `json:"name"`
	ExitCodesMatch     []int       `json:"exit_codes_match"`
	ExitCodeModulation int         `json:"exit_code_modulation"`
	ExitCodesTranslate map[int]int `json:"exit_codes_translate,omitempty"`
	CriticalIsWarning  bool        `json:"critical_is_warning,omitempty"`
	ModulationPeriod   string      `json:"modulation_period"`
}

// BusinessImpactModulation overrides business_impact during a specific timeperiod.
type BusinessImpactModulation struct {
	Name             string         `json:"name"`
	BusinessImpact   BusinessImpact `json:"business_impact"`
	ModulationPeriod string         `json:"modulation_period"`
}

// MacroModulation overrides custom _MACRO values during a specific timeperiod.
type MacroModulation struct {
	Name             string            `json:"name"`
	ModulationPeriod string            `json:"modulation_period"`
	Macros           map[string]string `json:"macros"`
}

// DiscoveryRule maps observed open ports, banners, labels, folders, or hostnames to host templates and services.
type DiscoveryRule struct {
	Name         string `json:"name"`
	MatchesPorts []int  `json:"matches_ports,omitempty"`
	// PortsPattern is a regular expression that one of the open ports must match, instead of MatchesPorts.
	PortsPattern  string   `json:"ports_pattern,omitempty"`
	MatchesBanner string   `json:"matches_banner,omitempty"`
	MatchesLabels []string `json:"matches_labels,omitempty"`
	MatchesFolder string   `json:"matches_folder,omitempty"`
	HostPattern   string   `json:"host_pattern,omitempty"`
	HostTemplate  string   `json:"host_template,omitempty"`
	AddHostGroups []string `json:"add_host_groups,omitempty"`
	AddServices   []string `json:"add_services,omitempty"`
	Realm         string   `json:"realm,omitempty"`
	CreationType  string   `json:"creation_type,omitempty"`
	OS            string   `json:"os,omitempty"`
	NotOS         string   `json:"not_os,omitempty"`
	IsUp          *bool    `json:"isup,omitempty"`
	UseTemplates  []string `json:"use_templates,omitempty"`
}

// CollectorSource declares a scheduled inventory collector (`define fushinban_source { ... }`)
// for VMware, clouds, Kubernetes, CSV/HTTP APIs, chunked networks, or LDAP/AD inventory.
type CollectorSource struct {
	Name            string            `json:"name"`
	SourceType      string            `json:"source_type"`
	Address         string            `json:"address"`
	CredentialsEnv  string            `json:"credentials_env,omitempty"`
	CredentialsFile string            `json:"credentials_file,omitempty"`
	Interval        time.Duration     `json:"interval"`
	Rules           []string          `json:"rules,omitempty"`
	OutputFile      string            `json:"output_file,omitempty"`
	Realm           string            `json:"realm,omitempty"`
	Enabled         bool              `json:"enabled"`
	Options         map[string]string `json:"options,omitempty"`
}

// DiscoveryHostResult captures one discovered network host.
type DiscoveryHostResult struct {
	Address          string   `json:"address"`
	Hostname         string   `json:"hostname"`
	ConfigHostName   string   `json:"config_host_name,omitempty"`
	OpenPorts        []int    `json:"open_ports"`
	HTTPTitle        string   `json:"http_title,omitempty"`
	MatchedRules     []string `json:"matched_rules,omitempty"`
	HostTemplate     string   `json:"host_template,omitempty"`
	SuggestedGroups  []string `json:"suggested_groups,omitempty"`
	SuggestedService []string `json:"suggested_services,omitempty"`
}

// DiscoveryRun persists one network discovery scan execution.
type DiscoveryRun struct {
	ID           string                `json:"id"`
	Targets      string                `json:"targets"`
	Ports        []int                 `json:"ports"`
	TriggeredBy  string                `json:"triggered_by"`
	StartedAt    time.Time             `json:"started_at"`
	CompletedAt  time.Time             `json:"completed_at"`
	HostsFound   int                   `json:"hosts_found"`
	Results      []DiscoveryHostResult `json:"results"`
	GeneratedCfg string                `json:"generated_cfg"`
}

// Trigger defines a safe declarative Shinken trigger evaluated on check results.
type Trigger struct {
	Name      string        `json:"name"`
	Condition string        `json:"condition"` // e.g. `state == CRITICAL && metric("http_ms") > 300`
	Action    TriggerAction `json:"action"`    // set_exit_code | set_output | add_metric | set_business_impact
	Target    string        `json:"target,omitempty"`
	Value     string        `json:"value"`
	Enabled   bool          `json:"enabled"`
}

// SNMPTrapRule turns the SNMP traps it matches into a passive result.
type SNMPTrapRule struct {
	Name string `json:"name"`
	// OID is that of the trap. "1.3.6.1.4.1.9.*" matches every trap below it, and "*" them all.
	OID string `json:"oid"`
	// Variable and Matches keep only the traps in which a variable, designated by its position
	// from 1 or by its OID, matches a regular expression.
	Variable string `json:"variable,omitempty"`
	Matches  string `json:"matches,omitempty"`
	// HostName is the host to report on: "" for the one that has the address of the sender.
	HostName    string `json:"host_name,omitempty"`
	ServiceDesc string `json:"service_desc,omitempty"`
	ExitCode    int    `json:"exit_code"`
	Output      string `json:"output,omitempty"`
}

// SNMPTrapConfig is what a Receiver needs to turn traps into passive results.
type SNMPTrapConfig struct {
	Rules []SNMPTrapRule `json:"rules"`
	// Senders gives the hosts that have an address.
	Senders map[string][]string `json:"senders,omitempty"`
}

// PackManifest describes an installable monitoring pack.
type PackManifest struct {
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	Category    string            `json:"category"`
	Tags        []string          `json:"tags,omitempty"`
	Files       map[string]string `json:"files,omitempty"`
	Installed   bool              `json:"installed"`
}

// ConfigFileEntry represents an editable .cfg file inside the Arbiter config directory.
type ConfigFileEntry struct {
	Path      string    `json:"path"`
	Content   string    `json:"content,omitempty"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ConfigRevision records a historical edit of a .cfg file for diff & rollback.
type ConfigRevision struct {
	ID              int64     `json:"id"`
	Path            string    `json:"path"`
	Content         string    `json:"content"`
	PreviousContent string    `json:"previous_content"`
	Author          string    `json:"author"`
	Message         string    `json:"message"`
	SHA256          string    `json:"sha256"`
	CreatedAt       time.Time `json:"created_at"`
}

// Coordinates reads the place of a host in space, as 3d_coords gives it.
func Coordinates(raw string) (place [3]float64, known bool) {
	parts := strings.Split(raw, ",")
	if len(parts) != len(place) {
		return place, false
	}
	for i, part := range parts {
		n, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil {
			return [3]float64{}, false
		}
		place[i] = n
	}
	return place, true
}
