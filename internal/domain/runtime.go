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

// StateTimes tells, for each state, when an object was last seen in it (Unix seconds, 0 for
// never): OK or UP, WARNING or DOWN, CRITICAL or UNREACHABLE, UNKNOWN.
type StateTimes [4]int64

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
	StateTimes              StateTimes        `json:"state_times,omitzero"`
	EventID                 uint64            `json:"event_id,omitempty"`
	LastEventID             uint64            `json:"last_event_id,omitempty"`
	ProblemID               uint64            `json:"problem_id,omitempty"`
	LastProblemID           uint64            `json:"last_problem_id,omitempty"`
	CheckType               int               `json:"check_type,omitempty"`
	CheckSource             string            `json:"check_source,omitempty"`
	AckType                 int               `json:"ack_type,omitempty"`
	ModifiedAttributes      uint64            `json:"modified_attributes,omitempty"`
	LastNotification        *time.Time        `json:"last_notification,omitempty"`
	NotificationNumber      int               `json:"notification_number"`
	NotificationID          uint64            `json:"notification_id,omitempty"`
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
	StateTimes              StateTimes        `json:"state_times,omitzero"`
	EventID                 uint64            `json:"event_id,omitempty"`
	LastEventID             uint64            `json:"last_event_id,omitempty"`
	ProblemID               uint64            `json:"problem_id,omitempty"`
	LastProblemID           uint64            `json:"last_problem_id,omitempty"`
	CheckType               int               `json:"check_type,omitempty"`
	CheckSource             string            `json:"check_source,omitempty"`
	AckType                 int               `json:"ack_type,omitempty"`
	ModifiedAttributes      uint64            `json:"modified_attributes,omitempty"`
	LastNotification        *time.Time        `json:"last_notification,omitempty"`
	NotificationNumber      int               `json:"notification_number"`
	NotificationID          uint64            `json:"notification_id,omitempty"`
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
	// TimedOut tells that the plugin was cut short: ExitCode is a default, not an answer.
	TimedOut   bool   `json:"timed_out,omitempty"`
	PollerName string `json:"poller_name,omitempty"`
	Error      string `json:"error,omitempty"`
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
	// Command is the command as configured, and StateType and CheckAttempt describe the state of
	// the object, for the log. Global marks an event handler of every object.
	Command      string    `json:"command,omitempty"`
	StateType    StateType `json:"state_type,omitempty"`
	CheckAttempt int       `json:"check_attempt,omitempty"`
	Global       bool      `json:"global,omitempty"`
	// Attempt numbers the hand-overs of this alert, from 1. The result carries it back, so a
	// late report about one attempt is never mistaken for the outcome of the next.
	Attempt int `json:"attempt,omitempty"`
}

// Details returns what the log says of the alert.
func (r *NotificationRequest) Details() AlertDetails {
	return AlertDetails{
		Command:      r.Command,
		PluginOutput: r.Output,
		Author:       r.Author,
		Comment:      r.Comment,
		StateType:    r.StateType,
		Attempt:      r.CheckAttempt,
		Global:       r.Global,
	}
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

// AlertDetails is what the log says of an alert besides its delivery.
type AlertDetails struct {
	// Command is the command as configured, with its arguments: "notify!urgent".
	Command      string    `json:"command,omitempty"`
	PluginOutput string    `json:"plugin_output,omitempty"`
	Author       string    `json:"author,omitempty"`
	Comment      string    `json:"comment,omitempty"`
	StateType    StateType `json:"state_type,omitempty"`
	Attempt      int       `json:"attempt,omitempty"` // of the check
	// Global tells an event handler of every object from the one of the object itself.
	Global bool `json:"global,omitempty"`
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
	Output           string           `json:"output"` // what the command said
	Success          bool             `json:"success"`
	OccurredAt       time.Time        `json:"occurred_at"`
	AlertDetails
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

// EffectiveRetentionPolicy reports the active retention windows (in days) enforced by the server.
type EffectiveRetentionPolicy struct {
	PerfdataDays     int `json:"perfdata_days"`
	HourlyRollupDays int `json:"hourly_rollup_days"`
	HistoryDays      int `json:"history_days"`
	NotificationDays int `json:"notification_days"`
	AuditDays        int `json:"audit_days"`
	CommentsDays     int `json:"comments_days"`
	OutputDictDays   int `json:"output_dict_days"`
}

// RetentionStats summarizes storage counts and retention maintenance runs.
type RetentionStats struct {
	PerfdataRows         int64                     `json:"perfdata_rows"`
	HourlyRollupRows     int64                     `json:"hourly_rollup_rows"`
	HistoryRows          int64                     `json:"history_rows"`
	NotificationRows     int64                     `json:"notification_rows"`
	AuditRows            int64                     `json:"audit_rows"`
	OutputDictionaryRows int64                     `json:"output_dictionary_rows"`
	PrunedLastRun        int64                     `json:"pruned_last_run"`
	RolledUpLastRun      int64                     `json:"rolled_up_last_run"`
	LastRunAt            *time.Time                `json:"last_run_at,omitempty"`
	EffectivePolicy      *EffectiveRetentionPolicy `json:"effective_policy,omitempty"`
}

// Downtime models scheduled maintenance silencing notifications.
type Downtime struct {
	ID          string     `json:"id"`
	ObjectType  ObjectType `json:"object_type"`
	HostName    string     `json:"host_name"`
	ServiceDesc string     `json:"service_desc,omitempty"`
	Author      string     `json:"author"`
	Comment     string     `json:"comment"`
	StartTime   time.Time  `json:"start_time"`
	EndTime     time.Time  `json:"end_time"`
	// Fixed is false for a flexible downtime: it lasts Duration from the first problem seen
	// between StartTime and EndTime.
	Fixed    bool          `json:"fixed"`
	Duration time.Duration `json:"duration,omitempty"`
	// TriggerID is the number other downtimes use to be started with this one, and TriggeredBy
	// the ID of the downtime this one starts with.
	TriggerID   int64      `json:"trigger_id,omitempty"`
	TriggeredBy string     `json:"triggered_by,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	Propagated  bool       `json:"propagated,omitempty"`
	Active      bool       `json:"active"`
	Cancelled   bool       `json:"cancelled"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Flexible reports whether the downtime waits for a problem to start.
func (d *Downtime) Flexible() bool { return !d.Fixed && d.Duration > 0 }

// ExpiresAt returns when the downtime ends for good, whether it started or not.
func (d *Downtime) ExpiresAt() time.Time {
	if d.Flexible() && d.StartedAt != nil {
		return d.StartedAt.Add(d.Duration)
	}
	return d.EndTime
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
	// First is for the first check of an object, when all is well: it raised no alert.
	First bool `json:"first,omitempty"`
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
	BrokRuntimeOverride BrokType = "runtime_override"
	BrokExternalCommand BrokType = "external_command"
	BrokPerfdataLine    BrokType = "perfdata_line"
)

// Known reports whether this version knows what to do with the event.
func (t BrokType) Known() bool {
	switch t {
	case BrokInitialSync, BrokHostStatus, BrokServiceStatus, BrokStateHistory, BrokPerfdata, BrokDowntime,
		BrokAcknowledgement, BrokComment, BrokCommentDelete, BrokNotification, BrokDaemonStatus,
		BrokConfigSnapshot, BrokContactDowntime, BrokRuntimeOverride, BrokExternalCommand, BrokPerfdataLine:
		return true
	}
	return false
}

// PerfdataLine is a line for the file of host_perfdata_file or service_perfdata_file.
type PerfdataLine struct {
	ObjectType ObjectType `json:"object_type"`
	HostName   string     `json:"host_name"`
	Line       string     `json:"line"`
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
	Overrides           []RuntimeOverride   `json:"overrides,omitempty"`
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
