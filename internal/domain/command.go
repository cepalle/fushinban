// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"cmp"
	"strings"
	"time"
)

// ExternalCommandKind enumerates supported control commands. A kind is a verb: what it applies
// to is told by ExternalCommand.Scope and ObjectType.
type ExternalCommandKind string

const (
	CmdForceCheck               ExternalCommandKind = "FORCE_CHECK"
	CmdAcknowledge              ExternalCommandKind = "ACKNOWLEDGE"
	CmdRemoveAck                ExternalCommandKind = "REMOVE_ACK"
	CmdScheduleDowntime         ExternalCommandKind = "SCHEDULE_DOWNTIME"
	CmdCancelDowntime           ExternalCommandKind = "CANCEL_DOWNTIME"
	CmdCancelDowntimes          ExternalCommandKind = "CANCEL_DOWNTIMES" // every downtime matching the target, StartTime and Comment
	CmdAddComment               ExternalCommandKind = "ADD_COMMENT"
	CmdDeleteComment            ExternalCommandKind = "DELETE_COMMENT"
	CmdDeleteAllComments        ExternalCommandKind = "DELETE_ALL_COMMENTS"
	CmdEnableChecks             ExternalCommandKind = "ENABLE_CHECKS"
	CmdDisableChecks            ExternalCommandKind = "DISABLE_CHECKS"
	CmdEnableNotifications      ExternalCommandKind = "ENABLE_NOTIFICATIONS"
	CmdDisableNotifications     ExternalCommandKind = "DISABLE_NOTIFICATIONS"
	CmdEnablePassiveChecks      ExternalCommandKind = "ENABLE_PASSIVE_CHECKS"
	CmdDisablePassiveChecks     ExternalCommandKind = "DISABLE_PASSIVE_CHECKS"
	CmdEnableEventHandler       ExternalCommandKind = "ENABLE_EVENT_HANDLER"
	CmdDisableEventHandler      ExternalCommandKind = "DISABLE_EVENT_HANDLER"
	CmdEnableFlapDetection      ExternalCommandKind = "ENABLE_FLAP_DETECTION"
	CmdDisableFlapDetection     ExternalCommandKind = "DISABLE_FLAP_DETECTION"
	CmdEnablePerformanceData    ExternalCommandKind = "ENABLE_PERFORMANCE_DATA"
	CmdDisablePerformanceData   ExternalCommandKind = "DISABLE_PERFORMANCE_DATA"
	CmdEnableFreshnessChecks    ExternalCommandKind = "ENABLE_FRESHNESS_CHECKS"
	CmdDisableFreshnessChecks   ExternalCommandKind = "DISABLE_FRESHNESS_CHECKS"
	CmdStartObsessing           ExternalCommandKind = "START_OBSESSING"
	CmdStopObsessing            ExternalCommandKind = "STOP_OBSESSING"
	CmdPassiveCheckResult       ExternalCommandKind = "PASSIVE_CHECK_RESULT"
	CmdScheduleContactDowntime  ExternalCommandKind = "SCHEDULE_CONTACT_DOWNTIME"
	CmdCancelContactDowntime    ExternalCommandKind = "CANCEL_CONTACT_DOWNTIME"
	CmdScheduleCheck            ExternalCommandKind = "SCHEDULE_CHECK"
	CmdSendCustomNotification   ExternalCommandKind = "SEND_CUSTOM_NOTIFICATION"
	CmdDelayNotification        ExternalCommandKind = "DELAY_NOTIFICATION"
	CmdSetNotificationNumber    ExternalCommandKind = "SET_NOTIFICATION_NUMBER"
	CmdClearFlapping            ExternalCommandKind = "CLEAR_FLAPPING"
	CmdChangeCheckInterval      ExternalCommandKind = "CHANGE_CHECK_INTERVAL"
	CmdChangeAttribute          ExternalCommandKind = "CHANGE_ATTRIBUTE" // Attribute takes Value
	CmdChangeModifiedAttributes ExternalCommandKind = "CHANGE_MODIFIED_ATTRIBUTES"
	CmdSaveStateInformation     ExternalCommandKind = "SAVE_STATE_INFORMATION"
	CmdReadStateInformation     ExternalCommandKind = "READ_STATE_INFORMATION"
	CmdRestartProgram           ExternalCommandKind = "RESTART_PROGRAM"
	CmdShutdownProgram          ExternalCommandKind = "SHUTDOWN_PROGRAM"
	CmdProcessFile              ExternalCommandKind = "PROCESS_FILE"

	// Kinds that carry their own scope. They stay on the wire for existing clients;
	// Normalize turns them into the plain verb with the matching Scope.
	CmdScheduleHostSvcChecks     ExternalCommandKind = "SCHEDULE_HOST_SVC_CHECKS"
	CmdScheduleHostSvcDowntime   ExternalCommandKind = "SCHEDULE_HOST_SVC_DOWNTIME"
	CmdScheduleHostgroupDowntime ExternalCommandKind = "SCHEDULE_HOSTGROUP_DOWNTIME"
)

// CommandScope tells which objects a command acts on. With any scope but ScopeObject,
// ObjectType picks the hosts or the services in it, and an empty ObjectType picks both.
type CommandScope string

const (
	ScopeObject       CommandScope = ""              // the host or service named by the command
	ScopeHost         CommandScope = "host"          // HostName and its services
	ScopeHostTree     CommandScope = "host_tree"     // HostName and every host behind it
	ScopeHostChildren CommandScope = "host_children" // every host behind HostName, without HostName
	ScopeHostgroup    CommandScope = "hostgroup"
	ScopeServicegroup CommandScope = "servicegroup"
	ScopeContact      CommandScope = "contact"
	ScopeContactgroup CommandScope = "contactgroup"
	ScopeProgram      CommandScope = "program" // the whole installation
)

// ExternalCommand carries an operator or receiver command to a Scheduler.
type ExternalCommand struct {
	Kind         ExternalCommandKind `json:"kind"`
	Scope        CommandScope        `json:"scope,omitempty"`
	ObjectType   ObjectType          `json:"object_type"`
	HostName     string              `json:"host_name"`
	ServiceDesc  string              `json:"service_desc,omitempty"`
	HostGroup    string              `json:"host_group,omitempty"`
	ServiceGroup string              `json:"service_group,omitempty"`
	ContactName  string              `json:"contact_name,omitempty"`
	ContactGroup string              `json:"contact_group,omitempty"`
	// Attribute and Value belong to CHANGE_ATTRIBUTE (intervals use IntervalUnits or IntervalSec).
	Attribute Attribute `json:"attribute,omitempty"`
	Value     string    `json:"value,omitempty"`
	// ModAttr is the Nagios bit mask of CHANGE_MODIFIED_ATTRIBUTES.
	ModAttr    uint64 `json:"mod_attr,omitempty"`
	FilePath   string `json:"file_path,omitempty"`
	Author     string `json:"author"`
	Comment    string `json:"comment,omitempty"`
	Sticky     bool   `json:"sticky,omitempty"`
	Persistent bool   `json:"persistent,omitempty"`
	Notify     bool   `json:"notify,omitempty"`
	Forced     bool   `json:"forced,omitempty"`
	Broadcast  bool   `json:"broadcast,omitempty"`
	// IncludeServices, on a host without Scope, moves the command to the services of that host.
	IncludeServices bool `json:"include_services,omitempty"`
	// Fixed is nil or true for a downtime covering its whole window; false for a flexible one,
	// which lasts Duration from the first problem seen in the window.
	Fixed     *bool         `json:"fixed,omitempty"`
	Duration  time.Duration `json:"duration,omitempty"`
	TriggerID string        `json:"trigger_id,omitempty"`
	// Triggered makes the downtimes of the hosts behind HostName start with the one of HostName.
	Triggered     bool       `json:"triggered,omitempty"`
	NotifNumber   int        `json:"notif_number,omitempty"`
	DelayUntil    *time.Time `json:"delay_until,omitempty"`
	IntervalSec   float64    `json:"interval_sec,omitempty"`
	IntervalUnits float64    `json:"interval_units,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	StartTime     *time.Time `json:"start_time,omitempty"`
	EndTime       *time.Time `json:"end_time,omitempty"`
	TargetID      string     `json:"target_id,omitempty"`
	ExitCode      int        `json:"exit_code,omitempty"`
	Output        string     `json:"output,omitempty"`
	LongOutput    string     `json:"long_output,omitempty"`
	PerfdataRaw   string     `json:"perfdata_raw,omitempty"`
	TimedOut      bool       `json:"timed_out,omitempty"`
	Timestamp     time.Time  `json:"timestamp"`
	// Raw is the command as it was written, without its timestamp, for those that were.
	Raw string `json:"raw,omitempty"`
}

// ExternalCommandLog tells that a command was carried out.
type ExternalCommandLog struct {
	Line       string    `json:"line"`
	Author     string    `json:"author,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// LogLine describes the command on one line, the way it was written if it was. The values of
// custom variables are left out: they may be secrets.
func (c *ExternalCommand) LogLine() string {
	name, _, _ := strings.Cut(cmp.Or(c.Raw, strings.ToUpper(string(c.Kind))), ";")
	secret, isVar := c.Attribute.CustomVar()
	if c.Raw != "" && !isVar {
		return c.Raw
	}
	fields := []string{name}
	for _, f := range []string{
		c.HostName, c.ServiceDesc, c.HostGroup, c.ServiceGroup, c.ContactName, c.ContactGroup, c.TargetID,
	} {
		if f != "" {
			fields = append(fields, f)
		}
	}
	switch {
	case isVar:
		fields = append(fields, secret, "***")
	case c.Attribute != "":
		fields = append(fields, string(c.Attribute), c.Value)
	}
	if c.Comment != "" {
		fields = append(fields, c.Author, c.Comment)
	}
	return strings.Join(fields, ";")
}

// Normalize returns the command in its canonical form: a plain verb, an explicit Scope, and an
// ObjectType matching ScopeObject targets.
func (c ExternalCommand) Normalize() ExternalCommand {
	switch c.Kind {
	case CmdScheduleHostSvcChecks:
		c.Kind, c.Scope, c.ObjectType = CmdScheduleCheck, ScopeHost, ObjectService
	case CmdScheduleHostSvcDowntime:
		c.Kind, c.Scope, c.ObjectType = CmdScheduleDowntime, ScopeHost, ""
	case CmdScheduleHostgroupDowntime:
		c.Kind, c.Scope = CmdScheduleDowntime, ScopeHostgroup
		switch {
		case c.IncludeServices && c.ObjectType != ObjectService:
			c.ObjectType = ""
		case c.ObjectType == "":
			c.ObjectType = ObjectHost
		}
	case CmdScheduleContactDowntime:
		c.Scope = ScopeContact
	case CmdChangeCheckInterval:
		c.Kind, c.Attribute = CmdChangeAttribute, AttrCheckInterval
	default:
	}
	if c.Scope == ScopeObject {
		switch {
		case c.IncludeServices && c.ServiceDesc == "" && c.HostName != "":
			c.Scope, c.ObjectType = ScopeHost, ObjectService
		case c.ServiceDesc != "":
			c.ObjectType = ObjectService
		case c.ObjectType == "" && c.Kind != CmdCancelDowntime && c.Kind != CmdDeleteComment:
			// Those two find their object from the identifier.
			c.ObjectType = ObjectHost
		}
	}
	c.IncludeServices = false
	return c
}

// Everywhere reports whether every active Scheduler must see the command: its targets are not
// tied to one host, so none of them can be assumed to own them all.
func (c ExternalCommand) Everywhere() bool {
	c = c.Normalize()
	switch c.Kind {
	case CmdCancelDowntime, CmdCancelDowntimes, CmdDeleteComment:
		return strings.TrimSpace(c.HostName) == ""
	case CmdCancelContactDowntime, CmdSaveStateInformation, CmdReadStateInformation, CmdRestartProgram, CmdShutdownProgram:
		return true
	default:
	}
	switch c.Scope {
	case ScopeHostgroup, ScopeServicegroup, ScopeContact, ScopeContactgroup, ScopeProgram:
		return true
	case ScopeObject, ScopeHost, ScopeHostTree, ScopeHostChildren:
	}
	return false
}

// AboutProgram reports whether the command is about the whole installation, not about some objects.
func (c ExternalCommand) AboutProgram() bool {
	c = c.Normalize()
	switch c.Kind {
	case CmdSaveStateInformation, CmdReadStateInformation, CmdRestartProgram, CmdShutdownProgram, CmdProcessFile:
		return true
	case CmdCancelDowntime, CmdDeleteComment, CmdScheduleContactDowntime, CmdCancelContactDowntime:
		return false
	default:
		return c.Scope == ScopeProgram
	}
}

// ForArbiter reports whether the Arbiter carries out the command, about the program itself. The
// Schedulers only record it. It takes an administrator to send one.
func (c ExternalCommand) ForArbiter() bool {
	return c.Kind == CmdRestartProgram || c.Kind == CmdShutdownProgram
}

// Flexible reports whether the downtime asked for starts with a problem rather than at StartTime.
func (c ExternalCommand) Flexible() bool { return c.Fixed != nil && !*c.Fixed && c.Duration > 0 }
