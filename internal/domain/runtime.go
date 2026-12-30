// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"encoding/json"
	"time"
)

// PerfMetric represents a single Nagios/Shinken performance metric.
type PerfMetric struct {
	Label   string   `json:"label"`
	Value   float64  `json:"value"`
	UOM     string   `json:"uom,omitempty"`
	Warn    *float64 `json:"warn,omitempty"`
	Crit    *float64 `json:"crit,omitempty"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	WarnRaw string   `json:"warn_raw,omitempty"`
	CritRaw string   `json:"crit_raw,omitempty"`
}

// HostStatus captures live runtime state for a monitored host.
type HostStatus struct {
	Name                    string            `json:"name"`
	DisplayName             string            `json:"display_name,omitempty"`
	Alias                   string            `json:"alias"`
	Address                 string            `json:"address"`
	Realm                   string            `json:"realm"`
	HostGroups              []string          `json:"host_groups,omitempty"`
	Parents                 []string          `json:"parents,omitempty"`
	State                   HostState         `json:"state"`
	StateType               StateType         `json:"state_type"`
	Attempt                 int               `json:"attempt"`
	MaxAttempts             int               `json:"max_attempts"`
	Output                  string            `json:"output"`
	LongOutput              string            `json:"long_output,omitempty"`
	Perfdata                []PerfMetric      `json:"perfdata,omitempty"`
	PerfdataRaw             string            `json:"perfdata_raw,omitempty"`
	LatencyMs               float64           `json:"latency_ms"`
	ExecutionTimeMs         float64           `json:"execution_time_ms"`
	LastCheck               *time.Time        `json:"last_check,omitempty"`
	NextCheck               *time.Time        `json:"next_check,omitempty"`
	LastStateChange         *time.Time        `json:"last_state_change,omitempty"`
	LastHardStateChange     *time.Time        `json:"last_hard_state_change,omitempty"`
	LastHardState           HostState         `json:"last_hard_state"`
	LastState               HostState         `json:"last_state,omitempty"`
	EventID                 uint64            `json:"event_id,omitempty"`
	LastEventID             uint64            `json:"last_event_id,omitempty"`
	ProblemID               uint64            `json:"problem_id,omitempty"`
	LastProblemID           uint64            `json:"last_problem_id,omitempty"`
	CheckType               int               `json:"check_type,omitempty"`
	AckType                 int               `json:"ack_type,omitempty"`
	ModifiedAttributes      uint64            `json:"modified_attributes,omitempty"`
	LastNotification        *time.Time        `json:"last_notification,omitempty"`
	NotificationNumber      int               `json:"notification_number"`
	ProblemStartedAt        *time.Time        `json:"problem_started_at,omitempty"`
	Flapping                bool              `json:"flapping"`
	PercentStateChange      float64           `json:"percent_state_change"`
	StateHistory            []int             `json:"state_history,omitempty"`
	Acknowledged            bool              `json:"acknowledged"`
	AckAuthor               string            `json:"ack_author,omitempty"`
	AckComment              string            `json:"ack_comment,omitempty"`
	InDowntime              bool              `json:"in_downtime"`
	DowntimeDepth           int               `json:"downtime_depth"`
	ActiveChecksEnabled     bool              `json:"active_checks_enabled"`
	PassiveChecksEnabled    bool              `json:"passive_checks_enabled"`
	NotificationsEnabled    bool              `json:"notifications_enabled"`
	BusinessImpact          BusinessImpact    `json:"business_impact"`
	EffectiveBusinessImpact BusinessImpact    `json:"effective_business_impact"`
	IsProblem               bool              `json:"is_problem"`
	IsImpact                bool              `json:"is_impact"`
	SourceProblems          []string          `json:"source_problems,omitempty"`
	Impacts                 []string          `json:"impacts,omitempty"`
	CheckCommand            string            `json:"check_command,omitempty"`
	EventHandler            string            `json:"event_handler,omitempty"`
	EventHandlerEnabled     bool              `json:"event_handler_enabled"`
	ActiveModulations       []string          `json:"active_modulations,omitempty"`
	Notes                   string            `json:"notes,omitempty"`
	NotesURL                string            `json:"notes_url,omitempty"`
	ActionURL               string            `json:"action_url,omitempty"`
	IconImage               string            `json:"icon_image,omitempty"`
	IconImageAlt            string            `json:"icon_image_alt,omitempty"`
	Coords2D                string            `json:"coords_2d,omitempty"`
	SchedulerName           string            `json:"scheduler_name,omitempty"`
	CustomVars              map[string]string `json:"custom_vars,omitempty"`
	UpdatedAt               time.Time         `json:"updated_at"`
}

func (h *HostStatus) Clone() *HostStatus {
	if h == nil {
		return nil
	}
	cp := *h
	cp.HostGroups = CloneStrings(h.HostGroups)
	cp.Parents = CloneStrings(h.Parents)
	cp.Perfdata = ClonePerfMetrics(h.Perfdata)
	cp.StateHistory = CloneInts(h.StateHistory)
	cp.SourceProblems = CloneStrings(h.SourceProblems)
	cp.Impacts = CloneStrings(h.Impacts)
	cp.ActiveModulations = CloneStrings(h.ActiveModulations)
	cp.CustomVars = CloneStringMap(h.CustomVars)
	cp.LastCheck = CloneTimePtr(h.LastCheck)
	cp.NextCheck = CloneTimePtr(h.NextCheck)
	cp.LastStateChange = CloneTimePtr(h.LastStateChange)
	cp.LastHardStateChange = CloneTimePtr(h.LastHardStateChange)
	cp.LastNotification = CloneTimePtr(h.LastNotification)
	cp.ProblemStartedAt = CloneTimePtr(h.ProblemStartedAt)
	return &cp
}

// ServiceStatus captures live runtime state for a monitored service.
type ServiceStatus struct {
	HostName                string            `json:"host_name"`
	Description             string            `json:"description"`
	DisplayName             string            `json:"display_name"`
	Realm                   string            `json:"realm"`
	ServiceGroups           []string          `json:"service_groups,omitempty"`
	State                   ServiceState      `json:"state"`
	StateType               StateType         `json:"state_type"`
	Attempt                 int               `json:"attempt"`
	MaxAttempts             int               `json:"max_attempts"`
	Output                  string            `json:"output"`
	LongOutput              string            `json:"long_output,omitempty"`
	Perfdata                []PerfMetric      `json:"perfdata,omitempty"`
	PerfdataRaw             string            `json:"perfdata_raw,omitempty"`
	LatencyMs               float64           `json:"latency_ms"`
	ExecutionTimeMs         float64           `json:"execution_time_ms"`
	LastCheck               *time.Time        `json:"last_check,omitempty"`
	NextCheck               *time.Time        `json:"next_check,omitempty"`
	LastStateChange         *time.Time        `json:"last_state_change,omitempty"`
	LastHardStateChange     *time.Time        `json:"last_hard_state_change,omitempty"`
	LastHardState           ServiceState      `json:"last_hard_state"`
	LastState               ServiceState      `json:"last_state,omitempty"`
	EventID                 uint64            `json:"event_id,omitempty"`
	LastEventID             uint64            `json:"last_event_id,omitempty"`
	ProblemID               uint64            `json:"problem_id,omitempty"`
	LastProblemID           uint64            `json:"last_problem_id,omitempty"`
	CheckType               int               `json:"check_type,omitempty"`
	AckType                 int               `json:"ack_type,omitempty"`
	ModifiedAttributes      uint64            `json:"modified_attributes,omitempty"`
	LastNotification        *time.Time        `json:"last_notification,omitempty"`
	NotificationNumber      int               `json:"notification_number"`
	ProblemStartedAt        *time.Time        `json:"problem_started_at,omitempty"`
	Flapping                bool              `json:"flapping"`
	PercentStateChange      float64           `json:"percent_state_change"`
	StateHistory            []int             `json:"state_history,omitempty"`
	Acknowledged            bool              `json:"acknowledged"`
	AckAuthor               string            `json:"ack_author,omitempty"`
	AckComment              string            `json:"ack_comment,omitempty"`
	InDowntime              bool              `json:"in_downtime"`
	DowntimeDepth           int               `json:"downtime_depth"`
	ActiveChecksEnabled     bool              `json:"active_checks_enabled"`
	PassiveChecksEnabled    bool              `json:"passive_checks_enabled"`
	NotificationsEnabled    bool              `json:"notifications_enabled"`
	BusinessImpact          BusinessImpact    `json:"business_impact"`
	EffectiveBusinessImpact BusinessImpact    `json:"effective_business_impact"`
	IsProblem               bool              `json:"is_problem"`
	IsImpact                bool              `json:"is_impact"`
	SourceProblems          []string          `json:"source_problems,omitempty"`
	Impacts                 []string          `json:"impacts,omitempty"`
	BPRule                  string            `json:"bp_rule,omitempty"`
	BPExplanation           string            `json:"bp_explanation,omitempty"`
	CheckCommand            string            `json:"check_command,omitempty"`
	EventHandler            string            `json:"event_handler,omitempty"`
	EventHandlerEnabled     bool              `json:"event_handler_enabled"`
	ActiveModulations       []string          `json:"active_modulations,omitempty"`
	Notes                   string            `json:"notes,omitempty"`
	NotesURL                string            `json:"notes_url,omitempty"`
	ActionURL               string            `json:"action_url,omitempty"`
	IconImage               string            `json:"icon_image,omitempty"`
	IconImageAlt            string            `json:"icon_image_alt,omitempty"`
	Coords2D                string            `json:"coords_2d,omitempty"`
	SchedulerName           string            `json:"scheduler_name,omitempty"`
	CustomVars              map[string]string `json:"custom_vars,omitempty"`
	UpdatedAt               time.Time         `json:"updated_at"`
}

func (s *ServiceStatus) Key() ServiceKey {
	return ServiceKey{HostName: s.HostName, Description: s.Description}
}

func (s *ServiceStatus) Clone() *ServiceStatus {
	if s == nil {
		return nil
	}
	cp := *s
	cp.ServiceGroups = CloneStrings(s.ServiceGroups)
	cp.Perfdata = ClonePerfMetrics(s.Perfdata)
	cp.StateHistory = CloneInts(s.StateHistory)
	cp.SourceProblems = CloneStrings(s.SourceProblems)
	cp.Impacts = CloneStrings(s.Impacts)
	cp.ActiveModulations = CloneStrings(s.ActiveModulations)
	cp.CustomVars = CloneStringMap(s.CustomVars)
	cp.LastCheck = CloneTimePtr(s.LastCheck)
	cp.NextCheck = CloneTimePtr(s.NextCheck)
	cp.LastStateChange = CloneTimePtr(s.LastStateChange)
	cp.LastHardStateChange = CloneTimePtr(s.LastHardStateChange)
	cp.LastNotification = CloneTimePtr(s.LastNotification)
	cp.ProblemStartedAt = CloneTimePtr(s.ProblemStartedAt)
	return &cp
}

// CheckRequest is leased by a Poller from a Scheduler.
type CheckRequest struct {
	ID          string            `json:"id"`
	ObjectType  ObjectType        `json:"object_type"`
	HostName    string            `json:"host_name"`
	ServiceDesc string            `json:"service_desc,omitempty"`
	CommandLine string            `json:"command_line"`
	CommandArgs []string          `json:"command_args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Timeout     time.Duration     `json:"timeout"`
	ScheduledAt time.Time         `json:"scheduled_at"`
	Realm       string            `json:"realm"`
	Scheduler   string            `json:"scheduler"`
}

// CheckResult is returned by a Poller (or Receiver for passive checks).
type CheckResult struct {
	RequestID       string       `json:"request_id"`
	ObjectType      ObjectType   `json:"object_type"`
	HostName        string       `json:"host_name"`
	ServiceDesc     string       `json:"service_desc,omitempty"`
	ExitCode        int          `json:"exit_code"`
	Output          string       `json:"output"`
	LongOutput      string       `json:"long_output,omitempty"`
	Perfdata        []PerfMetric `json:"perfdata,omitempty"`
	PerfdataRaw     string       `json:"perfdata_raw,omitempty"`
	CheckTime       time.Time    `json:"check_time"`
	ExecutionTimeMs float64      `json:"execution_time_ms"`
	LatencyMs       float64      `json:"latency_ms"`
	Passive         bool         `json:"passive,omitempty"`
	PollerName      string       `json:"poller_name,omitempty"`
	Error           string       `json:"error,omitempty"`
}

// NotificationRequest is leased by a Reactionner from a Scheduler.
// Kind is "notification" (default/empty) or "event_handler".
type NotificationRequest struct {
	ID               string            `json:"id"`
	Kind             NotificationKind  `json:"kind,omitempty"` // "notification" | "event_handler"
	ObjectType       ObjectType        `json:"object_type"`
	HostName         string            `json:"host_name"`
	ServiceDesc      string            `json:"service_desc,omitempty"`
	NotificationType NotificationType  `json:"notification_type"` // PROBLEM, RECOVERY, ACKNOWLEDGEMENT, FLAPPING_START, FLAPPING_STOP, DOWNTIME_START, DOWNTIME_END, EVENT_HANDLER
	State            string            `json:"state"`
	Output           string            `json:"output"`
	ContactName      string            `json:"contact_name"`
	ContactEmail     string            `json:"contact_email,omitempty"`
	CommandName      string            `json:"command_name"`
	CommandLine      string            `json:"command_line"`
	CommandArgs      []string          `json:"command_args,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
	Comment          string            `json:"comment,omitempty"`
	Author           string            `json:"author,omitempty"`
	Timeout          time.Duration     `json:"timeout"`
	CreatedAt        time.Time         `json:"created_at"`
	Realm            string            `json:"realm"`
	Scheduler        string            `json:"scheduler"`
	// Attempt numbers the hand-overs of this alert, from 1. The result carries it back, so a
	// late report about one attempt is never mistaken for the outcome of the next.
	Attempt int `json:"attempt,omitempty"`
}

// NotificationResult captures delivery outcome from a Reactionner.
type NotificationResult struct {
	RequestID        string           `json:"request_id"`
	Kind             NotificationKind `json:"kind,omitempty"` // "notification" | "event_handler"
	ObjectType       ObjectType       `json:"object_type"`
	HostName         string           `json:"host_name"`
	ServiceDesc      string           `json:"service_desc,omitempty"`
	NotificationType NotificationType `json:"notification_type"`
	State            string           `json:"state"`
	ContactName      string           `json:"contact_name"`
	CommandName      string           `json:"command_name"`
	Output           string           `json:"output"`
	Success          bool             `json:"success"`
	SentAt           time.Time        `json:"sent_at"`
	ReactionnerName  string           `json:"reactionner_name,omitempty"`
	Error            string           `json:"error,omitempty"`
	// NotSent is set on a failure when it is certain that nothing left, so trying again cannot
	// repeat the alert. Any other failure is ambiguous and must not be retried.
	NotSent bool `json:"not_sent,omitempty"`
	Attempt int  `json:"attempt,omitempty"`
}

// NotificationLogEntry records a dispatched alert.
type NotificationLogEntry struct {
	ID               int64            `json:"id"`
	ObjectType       ObjectType       `json:"object_type"`
	HostName         string           `json:"host_name"`
	ServiceDesc      string           `json:"service_desc,omitempty"`
	NotificationType NotificationType `json:"notification_type"`
	State            string           `json:"state"`
	ContactName      string           `json:"contact_name"`
	CommandName      string           `json:"command_name"`
	Output           string           `json:"output"`
	Success          bool             `json:"success"`
	OccurredAt       time.Time        `json:"occurred_at"`
}

// ContactDowntime silences notifications for a specific contact during a window.
type ContactDowntime struct {
	ID          string    `json:"id"`
	ContactName string    `json:"contact_name"`
	Author      string    `json:"author"`
	Comment     string    `json:"comment"`
	StartTime   time.Time `json:"start_time"`
	EndTime     time.Time `json:"end_time"`
	Active      bool      `json:"active"`
	Cancelled   bool      `json:"cancelled"`
	CreatedAt   time.Time `json:"created_at"`
}

// RetentionStats summarizes PostgreSQL storage counts and retention maintenance runs.
type RetentionStats struct {
	PerfdataRows         int64      `json:"perfdata_rows"`
	HourlyRollupRows     int64      `json:"hourly_rollup_rows"`
	HistoryRows          int64      `json:"history_rows"`
	NotificationRows     int64      `json:"notification_rows"`
	AuditRows            int64      `json:"audit_rows"`
	OutputDictionaryRows int64      `json:"output_dictionary_rows"`
	PrunedLastRun        int64      `json:"pruned_last_run"`
	RolledUpLastRun      int64      `json:"rolled_up_last_run"`
	LastRunAt            *time.Time `json:"last_run_at,omitempty"`
}

// Downtime models scheduled maintenance silencing notifications.
type Downtime struct {
	ID          string        `json:"id"`
	ObjectType  ObjectType    `json:"object_type"`
	HostName    string        `json:"host_name"`
	ServiceDesc string        `json:"service_desc,omitempty"`
	Author      string        `json:"author"`
	Comment     string        `json:"comment"`
	StartTime   time.Time     `json:"start_time"`
	EndTime     time.Time     `json:"end_time"`
	Fixed       bool          `json:"fixed,omitempty"`
	Duration    time.Duration `json:"duration,omitempty"`
	TriggerID   int64         `json:"trigger_id,omitempty"`
	TriggeredBy string        `json:"triggered_by,omitempty"`
	StartedAt   *time.Time    `json:"started_at,omitempty"`
	Propagated  bool          `json:"propagated,omitempty"`
	Active      bool          `json:"active"`
	Cancelled   bool          `json:"cancelled"`
	CreatedAt   time.Time     `json:"created_at"`
}

// Acknowledgement records operator acknowledgement of a problem state.
type Acknowledgement struct {
	ID          string     `json:"id"`
	ObjectType  ObjectType `json:"object_type"`
	HostName    string     `json:"host_name"`
	ServiceDesc string     `json:"service_desc,omitempty"`
	Author      string     `json:"author"`
	Comment     string     `json:"comment"`
	Sticky      bool       `json:"sticky"`
	Persistent  bool       `json:"persistent"`
	Notify      bool       `json:"notify"`
	Active      bool       `json:"active"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

// Comment attaches an operator note to a host or service.
type Comment struct {
	ID          string     `json:"id"`
	ObjectType  ObjectType `json:"object_type"`
	HostName    string     `json:"host_name"`
	ServiceDesc string     `json:"service_desc,omitempty"`
	Author      string     `json:"author"`
	Content     string     `json:"content"`
	Persistent  bool       `json:"persistent"`
	CreatedAt   time.Time  `json:"created_at"`
}

// StateHistoryEntry records a state transition for history/audit timelines.
type StateHistoryEntry struct {
	ID          int64      `json:"id"`
	ObjectType  ObjectType `json:"object_type"`
	HostName    string     `json:"host_name"`
	ServiceDesc string     `json:"service_desc,omitempty"`
	State       string     `json:"state"`
	StateType   StateType  `json:"state_type"`
	Attempt     int        `json:"attempt"`
	Output      string     `json:"output"`
	OccurredAt  time.Time  `json:"occurred_at"`
}

// PerfdataPoint represents a single stored time-series sample.
type PerfdataPoint struct {
	Time        time.Time `json:"time"`
	HostName    string    `json:"host_name"`
	ServiceDesc string    `json:"service_desc,omitempty"`
	Metric      string    `json:"metric"`
	Value       float64   `json:"value"`
	UOM         string    `json:"uom,omitempty"`
	Warn        *float64  `json:"warn,omitempty"`
	Crit        *float64  `json:"crit,omitempty"`
	Min         *float64  `json:"min,omitempty"`
	Max         *float64  `json:"max,omitempty"`
}

// AuditEntry logs operator and system actions.
type AuditEntry struct {
	ID         int64           `json:"id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	Target     string          `json:"target"`
	Details    json.RawMessage `json:"details,omitempty"`
	OccurredAt time.Time       `json:"occurred_at"`
}

// ExternalCommandKind enumerates supported control commands.
type ExternalCommandKind string

const (
	CmdForceCheck                           ExternalCommandKind = "FORCE_CHECK"
	CmdAcknowledge                          ExternalCommandKind = "ACKNOWLEDGE"
	CmdRemoveAck                            ExternalCommandKind = "REMOVE_ACK"
	CmdScheduleDowntime                     ExternalCommandKind = "SCHEDULE_DOWNTIME"
	CmdCancelDowntime                       ExternalCommandKind = "CANCEL_DOWNTIME"
	CmdAddComment                           ExternalCommandKind = "ADD_COMMENT"
	CmdDeleteComment                        ExternalCommandKind = "DELETE_COMMENT"
	CmdEnableChecks                         ExternalCommandKind = "ENABLE_CHECKS"
	CmdDisableChecks                        ExternalCommandKind = "DISABLE_CHECKS"
	CmdEnableNotifications                  ExternalCommandKind = "ENABLE_NOTIFICATIONS"
	CmdDisableNotifications                 ExternalCommandKind = "DISABLE_NOTIFICATIONS"
	CmdPassiveCheckResult                   ExternalCommandKind = "PASSIVE_CHECK_RESULT"
	CmdScheduleContactDowntime              ExternalCommandKind = "SCHEDULE_CONTACT_DOWNTIME"
	CmdCancelContactDowntime                ExternalCommandKind = "CANCEL_CONTACT_DOWNTIME"
	CmdScheduleCheck                        ExternalCommandKind = "SCHEDULE_CHECK"
	CmdScheduleHostSvcChecks                ExternalCommandKind = "SCHEDULE_HOST_SVC_CHECKS"
	CmdScheduleHostSvcDowntime              ExternalCommandKind = "SCHEDULE_HOST_SVC_DOWNTIME"
	CmdScheduleHostgroupDowntime            ExternalCommandKind = "SCHEDULE_HOSTGROUP_DOWNTIME"
	CmdEnablePassiveChecks                  ExternalCommandKind = "ENABLE_PASSIVE_CHECKS"
	CmdDisablePassiveChecks                 ExternalCommandKind = "DISABLE_PASSIVE_CHECKS"
	CmdEnableEventHandler                   ExternalCommandKind = "ENABLE_EVENT_HANDLER"
	CmdDisableEventHandler                  ExternalCommandKind = "DISABLE_EVENT_HANDLER"
	CmdEnableFlapDetection                  ExternalCommandKind = "ENABLE_FLAP_DETECTION"
	CmdDisableFlapDetection                 ExternalCommandKind = "DISABLE_FLAP_DETECTION"
	CmdSendCustomNotification               ExternalCommandKind = "SEND_CUSTOM_NOTIFICATION"
	CmdDeleteAllComments                    ExternalCommandKind = "DELETE_ALL_COMMENTS"
	CmdChangeCheckInterval                  ExternalCommandKind = "CHANGE_CHECK_INTERVAL"
	CmdEnableGlobalNotifications            ExternalCommandKind = "ENABLE_GLOBAL_NOTIFICATIONS"
	CmdDisableGlobalNotifications           ExternalCommandKind = "DISABLE_GLOBAL_NOTIFICATIONS"
	CmdStartExecutingSvcChecks              ExternalCommandKind = "START_EXECUTING_SVC_CHECKS"
	CmdStopExecutingSvcChecks               ExternalCommandKind = "STOP_EXECUTING_SVC_CHECKS"
	CmdStartExecutingHostChecks             ExternalCommandKind = "START_EXECUTING_HOST_CHECKS"
	CmdStopExecutingHostChecks              ExternalCommandKind = "STOP_EXECUTING_HOST_CHECKS"
	CmdStartAcceptingPassiveSvcChecks       ExternalCommandKind = "START_ACCEPTING_PASSIVE_SVC_CHECKS"
	CmdStopAcceptingPassiveSvcChecks        ExternalCommandKind = "STOP_ACCEPTING_PASSIVE_SVC_CHECKS"
	CmdStartAcceptingPassiveHostChecks      ExternalCommandKind = "START_ACCEPTING_PASSIVE_HOST_CHECKS"
	CmdStopAcceptingPassiveHostChecks       ExternalCommandKind = "STOP_ACCEPTING_PASSIVE_HOST_CHECKS"
	CmdEnableGlobalEventHandlers            ExternalCommandKind = "ENABLE_GLOBAL_EVENT_HANDLERS"
	CmdDisableGlobalEventHandlers           ExternalCommandKind = "DISABLE_GLOBAL_EVENT_HANDLERS"
	CmdEnableGlobalFlapDetection            ExternalCommandKind = "ENABLE_GLOBAL_FLAP_DETECTION"
	CmdDisableGlobalFlapDetection           ExternalCommandKind = "DISABLE_GLOBAL_FLAP_DETECTION"
	CmdEnablePerformanceData                ExternalCommandKind = "ENABLE_PERFORMANCE_DATA"
	CmdDisablePerformanceData               ExternalCommandKind = "DISABLE_PERFORMANCE_DATA"
	CmdEnableHostFreshnessChecks            ExternalCommandKind = "ENABLE_HOST_FRESHNESS_CHECKS"
	CmdDisableHostFreshnessChecks           ExternalCommandKind = "DISABLE_HOST_FRESHNESS_CHECKS"
	CmdEnableServiceFreshnessChecks         ExternalCommandKind = "ENABLE_SERVICE_FRESHNESS_CHECKS"
	CmdDisableServiceFreshnessChecks        ExternalCommandKind = "DISABLE_SERVICE_FRESHNESS_CHECKS"
	CmdStartObsessingSvcChecks              ExternalCommandKind = "START_OBSESSING_SVC_CHECKS"
	CmdStopObsessingSvcChecks               ExternalCommandKind = "STOP_OBSESSING_SVC_CHECKS"
	CmdStartObsessingHostChecks             ExternalCommandKind = "START_OBSESSING_HOST_CHECKS"
	CmdStopObsessingHostChecks              ExternalCommandKind = "STOP_OBSESSING_HOST_CHECKS"
	CmdScheduleHostgroupChecks              ExternalCommandKind = "SCHEDULE_HOSTGROUP_CHECKS"
	CmdEnableHostgroupChecks                ExternalCommandKind = "ENABLE_HOSTGROUP_CHECKS"
	CmdDisableHostgroupChecks               ExternalCommandKind = "DISABLE_HOSTGROUP_CHECKS"
	CmdEnableHostgroupNotifications         ExternalCommandKind = "ENABLE_HOSTGROUP_NOTIFICATIONS"
	CmdDisableHostgroupNotifications        ExternalCommandKind = "DISABLE_HOSTGROUP_NOTIFICATIONS"
	CmdScheduleServicegroupChecks           ExternalCommandKind = "SCHEDULE_SERVICEGROUP_CHECKS"
	CmdScheduleServicegroupDowntime         ExternalCommandKind = "SCHEDULE_SERVICEGROUP_DOWNTIME"
	CmdEnableServicegroupChecks             ExternalCommandKind = "ENABLE_SERVICEGROUP_CHECKS"
	CmdDisableServicegroupChecks            ExternalCommandKind = "DISABLE_SERVICEGROUP_CHECKS"
	CmdEnableServicegroupNotifications      ExternalCommandKind = "ENABLE_SERVICEGROUP_NOTIFICATIONS"
	CmdDisableServicegroupNotifications     ExternalCommandKind = "DISABLE_SERVICEGROUP_NOTIFICATIONS"
	CmdScheduleAndPropagateHostDowntime     ExternalCommandKind = "SCHEDULE_AND_PROPAGATE_HOST_DOWNTIME"
	CmdChangeRetryCheckInterval             ExternalCommandKind = "CHANGE_RETRY_CHECK_INTERVAL"
	CmdChangeMaxCheckAttempts               ExternalCommandKind = "CHANGE_MAX_CHECK_ATTEMPTS"
	CmdChangeCustomVar                      ExternalCommandKind = "CHANGE_CUSTOM_VAR"
	CmdChangeEventHandler                   ExternalCommandKind = "CHANGE_EVENT_HANDLER"
	CmdChangeGlobalEventHandler             ExternalCommandKind = "CHANGE_GLOBAL_EVENT_HANDLER"
	CmdDelayNotification                    ExternalCommandKind = "DELAY_NOTIFICATION"
	CmdSetNotificationNumber                ExternalCommandKind = "SET_NOTIFICATION_NUMBER"
	CmdDelDowntimeByHostName                ExternalCommandKind = "DEL_DOWNTIME_BY_HOST_NAME"
	CmdDelDowntimeByHostgroupName           ExternalCommandKind = "DEL_DOWNTIME_BY_HOSTGROUP_NAME"
	CmdDelDowntimeByStartTimeComment        ExternalCommandKind = "DEL_DOWNTIME_BY_START_TIME_COMMENT"
	CmdRestartProgram                       ExternalCommandKind = "RESTART_PROGRAM"
	CmdShutdownProgram                      ExternalCommandKind = "SHUTDOWN_PROGRAM"
	CmdEnableContactHostNotifications       ExternalCommandKind = "ENABLE_CONTACT_HOST_NOTIFICATIONS"
	CmdDisableContactHostNotifications      ExternalCommandKind = "DISABLE_CONTACT_HOST_NOTIFICATIONS"
	CmdEnableContactSvcNotifications        ExternalCommandKind = "ENABLE_CONTACT_SVC_NOTIFICATIONS"
	CmdDisableContactSvcNotifications       ExternalCommandKind = "DISABLE_CONTACT_SVC_NOTIFICATIONS"
	CmdEnableContactGroupHostNotifications  ExternalCommandKind = "ENABLE_CONTACTGROUP_HOST_NOTIFICATIONS"
	CmdDisableContactGroupHostNotifications ExternalCommandKind = "DISABLE_CONTACTGROUP_HOST_NOTIFICATIONS"
	CmdEnableContactGroupSvcNotifications   ExternalCommandKind = "ENABLE_CONTACTGROUP_SVC_NOTIFICATIONS"
	CmdDisableContactGroupSvcNotifications  ExternalCommandKind = "DISABLE_CONTACTGROUP_SVC_NOTIFICATIONS"
	CmdEnableHostAndChildNotifications      ExternalCommandKind = "ENABLE_HOST_AND_CHILD_NOTIFICATIONS"
	CmdDisableHostAndChildNotifications     ExternalCommandKind = "DISABLE_HOST_AND_CHILD_NOTIFICATIONS"
	CmdEnableAllNotificationsBeyondHost     ExternalCommandKind = "ENABLE_ALL_NOTIFICATIONS_BEYOND_HOST"
	CmdDisableAllNotificationsBeyondHost    ExternalCommandKind = "DISABLE_ALL_NOTIFICATIONS_BEYOND_HOST"
	CmdEnableHostgroupPassiveChecks         ExternalCommandKind = "ENABLE_HOSTGROUP_PASSIVE_CHECKS"
	CmdDisableHostgroupPassiveChecks        ExternalCommandKind = "DISABLE_HOSTGROUP_PASSIVE_CHECKS"
	CmdEnableServicegroupPassiveChecks      ExternalCommandKind = "ENABLE_SERVICEGROUP_PASSIVE_CHECKS"
	CmdDisableServicegroupPassiveChecks     ExternalCommandKind = "DISABLE_SERVICEGROUP_PASSIVE_CHECKS"
	CmdEnableServicegroupHostChecks         ExternalCommandKind = "ENABLE_SERVICEGROUP_HOST_CHECKS"
	CmdDisableServicegroupHostChecks        ExternalCommandKind = "DISABLE_SERVICEGROUP_HOST_CHECKS"
	CmdEnableServicegroupHostNotifications  ExternalCommandKind = "ENABLE_SERVICEGROUP_HOST_NOTIFICATIONS"
	CmdDisableServicegroupHostNotifications ExternalCommandKind = "DISABLE_SERVICEGROUP_HOST_NOTIFICATIONS"
	CmdChangeCheckCommand                   ExternalCommandKind = "CHANGE_CHECK_COMMAND"
	CmdChangeCheckTimeperiod                ExternalCommandKind = "CHANGE_CHECK_TIMEPERIOD"
	CmdChangeNotificationTimeperiod         ExternalCommandKind = "CHANGE_NOTIFICATION_TIMEPERIOD"
	CmdChangeContactNotificationTimeperiod  ExternalCommandKind = "CHANGE_CONTACT_NOTIFICATION_TIMEPERIOD"
	CmdChangeCustomContactVar               ExternalCommandKind = "CHANGE_CUSTOM_CONTACT_VAR"
	CmdChangeModAttr                        ExternalCommandKind = "CHANGE_MODATTR"
	CmdChangeContactModAttr                 ExternalCommandKind = "CHANGE_CONTACT_MODATTR"
	CmdChangeNotificationOptions            ExternalCommandKind = "CHANGE_NOTIFICATION_OPTIONS"
	CmdProcessFile                          ExternalCommandKind = "PROCESS_FILE"
	CmdSaveStateInformation                 ExternalCommandKind = "SAVE_STATE_INFORMATION"
	CmdReadStateInformation                 ExternalCommandKind = "READ_STATE_INFORMATION"
	CmdLogRotation                          ExternalCommandKind = "LOG_ROTATION"
)

// ExternalCommand carries an operator or receiver command to a Scheduler.
type ExternalCommand struct {
	Kind             ExternalCommandKind `json:"kind"`
	ObjectType       ObjectType          `json:"object_type"`
	HostName         string              `json:"host_name"`
	ServiceDesc      string              `json:"service_desc,omitempty"`
	HostGroup        string              `json:"host_group,omitempty"`
	ServiceGroup     string              `json:"service_group,omitempty"`
	ContactName      string              `json:"contact_name,omitempty"`
	ContactGroup     string              `json:"contact_group,omitempty"`
	TimePeriodName   string              `json:"time_period_name,omitempty"`
	ModAttr          uint64              `json:"mod_attr,omitempty"`
	ModAttrTarget    string              `json:"mod_attr_target,omitempty"`
	Options          string              `json:"options,omitempty"`
	FilePath         string              `json:"file_path,omitempty"`
	VarName          string              `json:"var_name,omitempty"`
	VarValue         string              `json:"var_value,omitempty"`
	CommandName      string              `json:"command_name,omitempty"`
	Author           string              `json:"author"`
	Comment          string              `json:"comment,omitempty"`
	Sticky           bool                `json:"sticky,omitempty"`
	Persistent       bool                `json:"persistent,omitempty"`
	Notify           bool                `json:"notify,omitempty"`
	Forced           bool                `json:"forced,omitempty"`
	Broadcast        bool                `json:"broadcast,omitempty"`
	IncludeServices  bool                `json:"include_services,omitempty"`
	Fixed            *bool               `json:"fixed,omitempty"`
	Duration         time.Duration       `json:"duration,omitempty"`
	TriggerID        string              `json:"trigger_id,omitempty"`
	Propagate        bool                `json:"propagate,omitempty"`
	NotifNumber      int                 `json:"notif_number,omitempty"`
	DelayUntil       *time.Time          `json:"delay_until,omitempty"`
	MaxAttempts      int                 `json:"max_attempts,omitempty"`
	RetryIntervalSec float64             `json:"retry_interval_sec,omitempty"`
	IntervalSec      float64             `json:"interval_sec,omitempty"`
	IntervalUnits    float64             `json:"interval_units,omitempty"`
	ExpiresAt        *time.Time          `json:"expires_at,omitempty"`
	StartTime        *time.Time          `json:"start_time,omitempty"`
	EndTime          *time.Time          `json:"end_time,omitempty"`
	TargetID         string              `json:"target_id,omitempty"`
	ExitCode         int                 `json:"exit_code,omitempty"`
	Output           string              `json:"output,omitempty"`
	LongOutput       string              `json:"long_output,omitempty"`
	PerfdataRaw      string              `json:"perfdata_raw,omitempty"`
	Timestamp        time.Time           `json:"timestamp"`
}

// BrokType classifies events emitted by Schedulers/Arbiter toward Brokers.
type BrokType string

const (
	BrokInitialSync     BrokType = "initial_sync"
	BrokHostStatus      BrokType = "host_status"
	BrokServiceStatus   BrokType = "service_status"
	BrokStateHistory    BrokType = "state_history"
	BrokPerfdata        BrokType = "perfdata"
	BrokDowntime        BrokType = "downtime"
	BrokAcknowledgement BrokType = "acknowledgement"
	BrokComment         BrokType = "comment"
	BrokCommentDelete   BrokType = "comment_delete"
	BrokNotification    BrokType = "notification"
	BrokDaemonStatus    BrokType = "daemon_status"
	BrokConfigSnapshot  BrokType = "config_snapshot"
	BrokContactDowntime BrokType = "contact_downtime"
)

// Known reports whether this version knows what to do with the event.
func (t BrokType) Known() bool {
	switch t {
	case BrokInitialSync, BrokHostStatus, BrokServiceStatus, BrokStateHistory, BrokPerfdata, BrokDowntime,
		BrokAcknowledgement, BrokComment, BrokCommentDelete, BrokNotification, BrokDaemonStatus,
		BrokConfigSnapshot, BrokContactDowntime:
		return true
	}
	return false
}

// Brok long-output sidecar encoding modes.
const (
	BrokLongOutputUnchanged = "unchanged"
	BrokLongOutputZstd      = "zstd"
)

// Brok is the typed event envelope transported from Schedulers to Brokers.
type Brok struct {
	Seq              uint64          `json:"seq"`
	Type             BrokType        `json:"type"`
	Timestamp        time.Time       `json:"timestamp"`
	Source           string          `json:"source"`
	Payload          json.RawMessage `json:"payload"`
	LongOutputMode   string          `json:"long_output_mode,omitempty"`
	LongOutputDictID int32           `json:"long_output_dict_id,omitempty"`
	LongOutputSHA256 string          `json:"long_output_sha256,omitempty"`
	LongOutputBlob   []byte          `json:"long_output_blob,omitempty"`
}

// LongOutputSidecar carries compressed or unchanged metadata for a host/service LongOutput
// parallel to InitialSyncPayload/RetentionSnapshot slices so large snapshots never materialize plaintext.
type LongOutputSidecar struct {
	Mode   string `json:"mode,omitempty"`
	DictID int32  `json:"dict_id,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Blob   []byte `json:"blob,omitempty"`
}

// InitialSyncPayload carries a full state snapshot when a Broker connects or resets.
type InitialSyncPayload struct {
	SchedulerName       string              `json:"scheduler_name"`
	Hosts               []HostStatus        `json:"hosts"`
	Services            []ServiceStatus     `json:"services"`
	HostLongSidecars    []LongOutputSidecar `json:"host_long_sidecars,omitempty"`
	ServiceLongSidecars []LongOutputSidecar `json:"service_long_sidecars,omitempty"`
	Downtimes           []Downtime          `json:"downtimes"`
	Acknowledgements    []Acknowledgement   `json:"acknowledgements"`
	Comments            []Comment           `json:"comments"`
	ContactDowntimes    []ContactDowntime   `json:"contact_downtimes,omitempty"`
}

// PerfdataBatchPayload carries time-series samples from a check result.
type PerfdataBatchPayload struct {
	Points []PerfdataPoint `json:"points"`
}

// ConfigSnapshot summarizes a loaded configuration version.
type ConfigSnapshot struct {
	ID           int64           `json:"id"`
	Hash         string          `json:"hash"`
	Source       string          `json:"source"`
	LoadedAt     time.Time       `json:"loaded_at"`
	HostCount    int             `json:"host_count"`
	ServiceCount int             `json:"service_count"`
	CommandCount int             `json:"command_count"`
	ContactCount int             `json:"contact_count"`
	RealmCount   int             `json:"realm_count"`
	RawSummary   json.RawMessage `json:"raw_summary,omitempty"`
}

func cloneFloat(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
