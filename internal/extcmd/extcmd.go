// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
)

// ParseExternalCommand parses classic Nagios/Shinken external command pipe syntax:
//
//	[1700000000] COMMAND_NAME;arg1;arg2;...
//
// The leading unix timestamp bracket prefix is optional; when omitted, Timestamp
// defaults to time.Now().UTC().
func ParseExternalCommand(line string, defaultAuthor string) (domain.ExternalCommand, error) {
	return ParseExternalCommandWithTime(line, defaultAuthor, time.Now().UTC())
}

// ParseExternalCommandWithTime parses an external command line using now (UTC)
// as the fallback timestamp when the leading [unix_ts] prefix is omitted.
func ParseExternalCommandWithTime(line string, defaultAuthor string, now time.Time) (domain.ExternalCommand, error) {
	body, ts, err := stripCommandTimestamp(line, now)
	if err != nil {
		return domain.ExternalCommand{}, err
	}
	parts := strings.Split(body, ";")
	cmdName := strings.ToUpper(strings.TrimSpace(parts[0]))
	if cmdName == "" {
		return domain.ExternalCommand{}, fmt.Errorf("missing command name")
	}
	args := parts[1:]
	base := domain.ExternalCommand{
		Author:    defaultAuthor,
		Timestamp: ts,
	}

	switch cmdName {
	case "SCHEDULE_HOST_CHECK", "SCHEDULE_SVC_CHECK", "SCHEDULE_HOST_SVC_CHECKS",
		"SCHEDULE_FORCED_HOST_SVC_CHECKS", "SCHEDULE_FORCED_HOST_CHECK", "SCHEDULE_FORCED_SVC_CHECK":
		return parseScheduleCommand(cmdName, args, base)
	case "ACKNOWLEDGE_HOST_PROBLEM", "ACKNOWLEDGE_SVC_PROBLEM",
		"ACKNOWLEDGE_HOST_PROBLEM_EXPIRE", "ACKNOWLEDGE_SVC_PROBLEM_EXPIRE",
		"REMOVE_HOST_ACKNOWLEDGEMENT", "REMOVE_SVC_ACKNOWLEDGEMENT":
		return parseAckCommand(cmdName, args, base, defaultAuthor)
	case "SCHEDULE_HOST_DOWNTIME", "SCHEDULE_HOST_SVC_DOWNTIME",
		"SCHEDULE_HOSTGROUP_HOST_DOWNTIME", "SCHEDULE_HOSTGROUP_SVC_DOWNTIME",
		"SCHEDULE_SVC_DOWNTIME", "DEL_HOST_DOWNTIME", "DEL_SVC_DOWNTIME",
		"SCHEDULE_CONTACT_DOWNTIME", "DEL_CONTACT_DOWNTIME":
		return parseDowntimeCommand(cmdName, args, base, defaultAuthor)
	case "ADD_HOST_COMMENT", "ADD_SVC_COMMENT",
		"DEL_HOST_COMMENT", "DEL_SVC_COMMENT",
		"DEL_ALL_HOST_COMMENTS", "DEL_ALL_SVC_COMMENTS":
		return parseCommentCommand(cmdName, args, base, defaultAuthor)
	case "PROCESS_HOST_CHECK_RESULT", "PROCESS_SERVICE_CHECK_RESULT":
		return parsePassiveCheckCommand(cmdName, args, base)
	case "ENABLE_HOST_CHECK", "DISABLE_HOST_CHECK", "ENABLE_SVC_CHECK", "DISABLE_SVC_CHECK",
		"ENABLE_HOST_NOTIFICATIONS", "DISABLE_HOST_NOTIFICATIONS", "ENABLE_SVC_NOTIFICATIONS", "DISABLE_SVC_NOTIFICATIONS",
		"ENABLE_HOST_SVC_CHECKS", "DISABLE_HOST_SVC_CHECKS", "ENABLE_HOST_SVC_NOTIFICATIONS", "DISABLE_HOST_SVC_NOTIFICATIONS",
		"ENABLE_PASSIVE_HOST_CHECKS", "DISABLE_PASSIVE_HOST_CHECKS",
		"ENABLE_HOST_EVENT_HANDLER", "DISABLE_HOST_EVENT_HANDLER",
		"ENABLE_HOST_FLAP_DETECTION", "DISABLE_HOST_FLAP_DETECTION",
		"ENABLE_PASSIVE_SVC_CHECKS", "DISABLE_PASSIVE_SVC_CHECKS",
		"ENABLE_SVC_EVENT_HANDLER", "DISABLE_SVC_EVENT_HANDLER",
		"ENABLE_SVC_FLAP_DETECTION", "DISABLE_SVC_FLAP_DETECTION":
		return parseToggleCommand(cmdName, args, base)
	case "SEND_CUSTOM_HOST_NOTIFICATION", "SEND_CUSTOM_SVC_NOTIFICATION":
		return parseCustomNotificationCommand(cmdName, args, base, defaultAuthor)
	case "CHANGE_NORMAL_HOST_CHECK_INTERVAL", "CHANGE_NORMAL_SVC_CHECK_INTERVAL":
		return parseCheckIntervalCommand(cmdName, args, base)
	case "ENABLE_NOTIFICATIONS", "DISABLE_NOTIFICATIONS",
		"START_EXECUTING_SVC_CHECKS", "STOP_EXECUTING_SVC_CHECKS",
		"START_EXECUTING_HOST_CHECKS", "STOP_EXECUTING_HOST_CHECKS",
		"START_ACCEPTING_PASSIVE_SVC_CHECKS", "STOP_ACCEPTING_PASSIVE_SVC_CHECKS",
		"START_ACCEPTING_PASSIVE_HOST_CHECKS", "STOP_ACCEPTING_PASSIVE_HOST_CHECKS",
		"ENABLE_EVENT_HANDLERS", "DISABLE_EVENT_HANDLERS",
		"ENABLE_FLAP_DETECTION", "DISABLE_FLAP_DETECTION",
		"ENABLE_PERFORMANCE_DATA", "DISABLE_PERFORMANCE_DATA",
		"ENABLE_HOST_FRESHNESS_CHECKS", "DISABLE_HOST_FRESHNESS_CHECKS",
		"ENABLE_SERVICE_FRESHNESS_CHECKS", "DISABLE_SERVICE_FRESHNESS_CHECKS",
		"START_OBSESSING_OVER_SVC_CHECKS", "STOP_OBSESSING_OVER_SVC_CHECKS",
		"START_OBSESSING_OVER_HOST_CHECKS", "STOP_OBSESSING_OVER_HOST_CHECKS",
		"RESTART_PROGRAM", "SHUTDOWN_PROGRAM":
		return parseGlobalCommand(cmdName, base)
	case "ENABLE_HOSTGROUP_HOST_CHECKS", "DISABLE_HOSTGROUP_HOST_CHECKS",
		"ENABLE_HOSTGROUP_SVC_CHECKS", "DISABLE_HOSTGROUP_SVC_CHECKS",
		"ENABLE_HOSTGROUP_HOST_NOTIFICATIONS", "DISABLE_HOSTGROUP_HOST_NOTIFICATIONS",
		"ENABLE_HOSTGROUP_SVC_NOTIFICATIONS", "DISABLE_HOSTGROUP_SVC_NOTIFICATIONS",
		"SCHEDULE_HOSTGROUP_HOST_CHECKS", "SCHEDULE_HOSTGROUP_SVC_CHECKS",
		"ENABLE_SERVICEGROUP_SVC_CHECKS", "DISABLE_SERVICEGROUP_SVC_CHECKS",
		"ENABLE_SERVICEGROUP_SVC_NOTIFICATIONS", "DISABLE_SERVICEGROUP_SVC_NOTIFICATIONS",
		"SCHEDULE_SERVICEGROUP_SVC_CHECKS", "SCHEDULE_SERVICEGROUP_SVC_DOWNTIME":
		return parseGroupCommand(cmdName, args, base, defaultAuthor)
	case "SCHEDULE_AND_PROPAGATE_HOST_DOWNTIME", "SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME",
		"DEL_DOWNTIME_BY_HOST_NAME", "DEL_DOWNTIME_BY_HOSTGROUP_NAME", "DEL_DOWNTIME_BY_START_TIME_COMMENT":
		return parseExtendedDowntimeCommand(cmdName, args, base, defaultAuthor)
	case "CHANGE_RETRY_HOST_CHECK_INTERVAL", "CHANGE_RETRY_SVC_CHECK_INTERVAL",
		"CHANGE_MAX_HOST_CHECK_ATTEMPTS", "CHANGE_MAX_SVC_CHECK_ATTEMPTS",
		"CHANGE_CUSTOM_HOST_VAR", "CHANGE_CUSTOM_SVC_VAR",
		"CHANGE_HOST_EVENT_HANDLER", "CHANGE_SVC_EVENT_HANDLER",
		"CHANGE_GLOBAL_HOST_EVENT_HANDLER", "CHANGE_GLOBAL_SVC_EVENT_HANDLER",
		"DELAY_HOST_NOTIFICATION", "DELAY_SVC_NOTIFICATION",
		"SET_HOST_NOTIFICATION_NUMBER", "SET_SVC_NOTIFICATION_NUMBER":
		return parseAdaptiveCommand(cmdName, args, base)
	case "ENABLE_CONTACT_HOST_NOTIFICATIONS", "DISABLE_CONTACT_HOST_NOTIFICATIONS",
		"ENABLE_CONTACT_SVC_NOTIFICATIONS", "DISABLE_CONTACT_SVC_NOTIFICATIONS",
		"ENABLE_CONTACTGROUP_HOST_NOTIFICATIONS", "DISABLE_CONTACTGROUP_HOST_NOTIFICATIONS",
		"ENABLE_CONTACTGROUP_SVC_NOTIFICATIONS", "DISABLE_CONTACTGROUP_SVC_NOTIFICATIONS",
		"ENABLE_HOST_AND_CHILD_NOTIFICATIONS", "DISABLE_HOST_AND_CHILD_NOTIFICATIONS",
		"ENABLE_ALL_NOTIFICATIONS_BEYOND_HOST", "DISABLE_ALL_NOTIFICATIONS_BEYOND_HOST",
		"ENABLE_HOSTGROUP_PASSIVE_HOST_CHECKS", "DISABLE_HOSTGROUP_PASSIVE_HOST_CHECKS",
		"ENABLE_HOSTGROUP_PASSIVE_SVC_CHECKS", "DISABLE_HOSTGROUP_PASSIVE_SVC_CHECKS",
		"ENABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS", "DISABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS",
		"ENABLE_SERVICEGROUP_HOST_CHECKS", "DISABLE_SERVICEGROUP_HOST_CHECKS",
		"ENABLE_SERVICEGROUP_HOST_NOTIFICATIONS", "DISABLE_SERVICEGROUP_HOST_NOTIFICATIONS",
		"CHANGE_HOST_CHECK_COMMAND", "CHANGE_SVC_CHECK_COMMAND",
		"CHANGE_HOST_CHECK_TIMEPERIOD", "CHANGE_SVC_CHECK_TIMEPERIOD",
		"CHANGE_HOST_NOTIFICATION_TIMEPERIOD", "CHANGE_SVC_NOTIFICATION_TIMEPERIOD",
		"CHANGE_CONTACT_HOST_NOTIFICATION_TIMEPERIOD", "CHANGE_CONTACT_SVC_NOTIFICATION_TIMEPERIOD",
		"CHANGE_CUSTOM_CONTACT_VAR",
		"CHANGE_HOST_MODATTR", "CHANGE_SVC_MODATTR",
		"CHANGE_CONTACT_MODATTR", "CHANGE_CONTACT_MODHATTR", "CHANGE_CONTACT_MODSATTR",
		"CHANGE_HOST_NOTIFICATION_OPTIONS", "CHANGE_SVC_NOTIFICATION_OPTIONS",
		"PROCESS_FILE", "SAVE_STATE_INFORMATION", "READ_STATE_INFORMATION", "LOG_ROTATION":
		return parseNagios45Command(cmdName, args, base)
	default:
		return domain.ExternalCommand{}, fmt.Errorf("unsupported external command %q", cmdName)
	}
}

func stripCommandTimestamp(line string, now time.Time) (string, time.Time, error) {
	raw := strings.TrimSpace(line)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("empty external command")
	}
	ts := now.UTC()
	if now.IsZero() {
		ts = time.Now().UTC()
	}
	if !strings.HasPrefix(raw, "[") {
		return raw, ts, nil
	}
	closeIdx := strings.IndexByte(raw, ']')
	if closeIdx < 0 {
		return "", time.Time{}, fmt.Errorf("malformed timestamp prefix: missing ']'")
	}
	tsStr := strings.TrimSpace(raw[1:closeIdx])
	ts, err := parseUnixTime(tsStr, "timestamp")
	if err != nil {
		return "", time.Time{}, err
	}
	body := strings.TrimSpace(raw[closeIdx+1:])
	if body == "" {
		return "", time.Time{}, fmt.Errorf("missing command name after timestamp")
	}
	return body, ts, nil
}

func parseScheduleCommand(cmdName string, args []string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	switch cmdName {
	case "SCHEDULE_HOST_CHECK":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdScheduleCheck
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		if t, ok, err := parseOptionalCheckTime(args, 1); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	case "SCHEDULE_SVC_CHECK":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdScheduleCheck
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		if t, ok, err := parseOptionalCheckTime(args, 2); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	case "SCHEDULE_HOST_SVC_CHECKS", "SCHEDULE_FORCED_HOST_SVC_CHECKS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdScheduleHostSvcChecks
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.Forced = cmdName == "SCHEDULE_FORCED_HOST_SVC_CHECKS"
		if t, ok, err := parseOptionalCheckTime(args, 1); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	case "SCHEDULE_FORCED_HOST_CHECK":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdForceCheck
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		if t, ok, err := parseOptionalCheckTime(args, 1); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	default: // SCHEDULE_FORCED_SVC_CHECK
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdForceCheck
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		if t, ok, err := parseOptionalCheckTime(args, 2); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	}
}

func parseAckCommand(cmdName string, args []string, base domain.ExternalCommand, defaultAuthor string) (domain.ExternalCommand, error) {
	switch cmdName {
	case "ACKNOWLEDGE_HOST_PROBLEM":
		if len(args) < 6 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<sticky>;<notify>;<persistent>;<author>;<comment>", cmdName)
		}
		sticky, err := parseAckSticky(args[1])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		notify, err := parseExtBool(args[2], "notify")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		persistent, err := parseExtBool(args[3], "persistent")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdAcknowledge
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.Sticky = sticky
		base.Notify = notify
		base.Persistent = persistent
		base.Author = defaultStr(strings.TrimSpace(args[4]), defaultAuthor)
		base.Comment = strings.TrimSpace(strings.Join(args[5:], ";"))
		return base, nil
	case "ACKNOWLEDGE_SVC_PROBLEM":
		if len(args) < 7 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<sticky>;<notify>;<persistent>;<author>;<comment>", cmdName)
		}
		sticky, err := parseAckSticky(args[2])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		notify, err := parseExtBool(args[3], "notify")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		persistent, err := parseExtBool(args[4], "persistent")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdAcknowledge
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.Sticky = sticky
		base.Notify = notify
		base.Persistent = persistent
		base.Author = defaultStr(strings.TrimSpace(args[5]), defaultAuthor)
		base.Comment = strings.TrimSpace(strings.Join(args[6:], ";"))
		return base, nil
	case "ACKNOWLEDGE_HOST_PROBLEM_EXPIRE":
		if len(args) < 7 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<sticky>;<notify>;<persistent>;<timestamp>;<author>;<comment>", cmdName)
		}
		sticky, err := parseAckSticky(args[1])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		notify, err := parseExtBool(args[2], "notify")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		persistent, err := parseExtBool(args[3], "persistent")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		exp, err := parseUnixTime(args[4], "expire_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdAcknowledge
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.Sticky = sticky
		base.Notify = notify
		base.Persistent = persistent
		base.ExpiresAt = &exp
		base.Author = defaultStr(strings.TrimSpace(args[5]), defaultAuthor)
		base.Comment = strings.TrimSpace(strings.Join(args[6:], ";"))
		return base, nil
	case "ACKNOWLEDGE_SVC_PROBLEM_EXPIRE":
		if len(args) < 8 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<sticky>;<notify>;<persistent>;<timestamp>;<author>;<comment>", cmdName)
		}
		sticky, err := parseAckSticky(args[2])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		notify, err := parseExtBool(args[3], "notify")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		persistent, err := parseExtBool(args[4], "persistent")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		exp, err := parseUnixTime(args[5], "expire_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdAcknowledge
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.Sticky = sticky
		base.Notify = notify
		base.Persistent = persistent
		base.ExpiresAt = &exp
		base.Author = defaultStr(strings.TrimSpace(args[6]), defaultAuthor)
		base.Comment = strings.TrimSpace(strings.Join(args[7:], ";"))
		return base, nil
	case "REMOVE_HOST_ACKNOWLEDGEMENT":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdRemoveAck
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil
	default: // REMOVE_SVC_ACKNOWLEDGEMENT
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdRemoveAck
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil
	}
}

func parseDowntimeCommand(cmdName string, args []string, base domain.ExternalCommand, defaultAuthor string) (domain.ExternalCommand, error) {
	switch cmdName {
	case "SCHEDULE_HOST_DOWNTIME":
		if len(args) < 8 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, end, fixed, triggerID, duration, author, comment, err := parseDowntimeTail(cmdName, args, 1, defaultAuthor)
		if err != nil {
			return domain.ExternalCommand{}, err
		}
		base.Kind = domain.CmdScheduleDowntime
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.StartTime = &start
		base.EndTime = &end
		base.Fixed = &fixed
		base.TriggerID = triggerID
		base.Duration = duration
		base.Author = author
		base.Comment = comment
		return base, nil
	case "SCHEDULE_HOST_SVC_DOWNTIME":
		if len(args) < 8 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, end, fixed, triggerID, duration, author, comment, err := parseDowntimeTail(cmdName, args, 1, defaultAuthor)
		if err != nil {
			return domain.ExternalCommand{}, err
		}
		base.Kind = domain.CmdScheduleHostSvcDowntime
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.StartTime = &start
		base.EndTime = &end
		base.Fixed = &fixed
		base.TriggerID = triggerID
		base.Duration = duration
		base.Author = author
		base.Comment = comment
		return base, nil
	case "SCHEDULE_HOSTGROUP_HOST_DOWNTIME", "SCHEDULE_HOSTGROUP_SVC_DOWNTIME":
		if len(args) < 8 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <hostgroup_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, end, fixed, triggerID, duration, author, comment, err := parseDowntimeTail(cmdName, args, 1, defaultAuthor)
		if err != nil {
			return domain.ExternalCommand{}, err
		}
		base.Kind = domain.CmdScheduleHostgroupDowntime
		if cmdName == "SCHEDULE_HOSTGROUP_SVC_DOWNTIME" {
			base.ObjectType = domain.ObjectService
			base.IncludeServices = true
		} else {
			base.ObjectType = domain.ObjectHost
			base.IncludeServices = false
		}
		base.HostGroup = strings.TrimSpace(args[0])
		base.StartTime = &start
		base.EndTime = &end
		base.Fixed = &fixed
		base.TriggerID = triggerID
		base.Duration = duration
		base.Author = author
		base.Comment = comment
		return base, nil
	case "SCHEDULE_SVC_DOWNTIME":
		if len(args) < 9 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, end, fixed, triggerID, duration, author, comment, err := parseDowntimeTail(cmdName, args, 2, defaultAuthor)
		if err != nil {
			return domain.ExternalCommand{}, err
		}
		base.Kind = domain.CmdScheduleDowntime
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.StartTime = &start
		base.EndTime = &end
		base.Fixed = &fixed
		base.TriggerID = triggerID
		base.Duration = duration
		base.Author = author
		base.Comment = comment
		return base, nil
	case "DEL_HOST_DOWNTIME", "DEL_SVC_DOWNTIME":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <downtime_id>", cmdName)
		}
		base.Kind = domain.CmdCancelDowntime
		if cmdName == "DEL_HOST_DOWNTIME" {
			base.ObjectType = domain.ObjectHost
		} else {
			base.ObjectType = domain.ObjectService
		}
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil
	case "SCHEDULE_CONTACT_DOWNTIME":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <contact_name>;<start_time>;<end_time>[;<author>;<comment>]", cmdName)
		}
		start, err := parseUnixTime(args[1], "start_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		end, err := parseUnixTime(args[2], "end_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		if !end.After(start) {
			return domain.ExternalCommand{}, fmt.Errorf("%s: end_time must be after start_time", cmdName)
		}
		base.Kind = domain.CmdScheduleContactDowntime
		base.ContactName = strings.TrimSpace(args[0])
		base.StartTime = &start
		base.EndTime = &end
		if len(args) >= 8 && isNagiosDowntimeTriplet(args[3], args[4], args[5]) {
			base.Author = defaultStr(strings.TrimSpace(args[6]), defaultAuthor)
			base.Comment = strings.TrimSpace(strings.Join(args[7:], ";"))
		} else {
			if len(args) >= 4 {
				base.Author = defaultStr(strings.TrimSpace(args[3]), defaultAuthor)
			}
			if len(args) >= 5 {
				base.Comment = strings.TrimSpace(strings.Join(args[4:], ";"))
			}
		}
		return base, nil
	default: // DEL_CONTACT_DOWNTIME
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <downtime_id>", cmdName)
		}
		base.Kind = domain.CmdCancelContactDowntime
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil
	}
}

func parseCommentCommand(cmdName string, args []string, base domain.ExternalCommand, defaultAuthor string) (domain.ExternalCommand, error) {
	switch cmdName {
	case "ADD_HOST_COMMENT":
		if len(args) < 4 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<persistent>;<author>;<comment>", cmdName)
		}
		persistent, err := parseExtBool(args[1], "persistent")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		comment := strings.TrimSpace(strings.Join(args[3:], ";"))
		if comment == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s: comment cannot be empty", cmdName)
		}
		base.Kind = domain.CmdAddComment
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.Persistent = persistent
		base.Author = defaultStr(strings.TrimSpace(args[2]), defaultAuthor)
		base.Comment = comment
		return base, nil
	case "ADD_SVC_COMMENT":
		if len(args) < 5 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<persistent>;<author>;<comment>", cmdName)
		}
		persistent, err := parseExtBool(args[2], "persistent")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		comment := strings.TrimSpace(strings.Join(args[4:], ";"))
		if comment == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s: comment cannot be empty", cmdName)
		}
		base.Kind = domain.CmdAddComment
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.Persistent = persistent
		base.Author = defaultStr(strings.TrimSpace(args[3]), defaultAuthor)
		base.Comment = comment
		return base, nil
	case "DEL_HOST_COMMENT", "DEL_SVC_COMMENT":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <comment_id>", cmdName)
		}
		base.Kind = domain.CmdDeleteComment
		if cmdName == "DEL_HOST_COMMENT" {
			base.ObjectType = domain.ObjectHost
		} else {
			base.ObjectType = domain.ObjectService
		}
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil
	case "DEL_ALL_HOST_COMMENTS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdDeleteAllComments
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil
	default: // DEL_ALL_SVC_COMMENTS
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdDeleteAllComments
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil
	}
}

func parsePassiveCheckCommand(cmdName string, args []string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	if cmdName == "PROCESS_HOST_CHECK_RESULT" {
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<status_code>;<plugin_output>", cmdName)
		}
		code, err := strconv.Atoi(strings.TrimSpace(args[1]))
		if err != nil || code < 0 || code > 2 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid status_code %q (must be 0..2)", cmdName, args[1])
		}
		output, longOutput, perfRaw, _ := perfdata.SplitOutput(strings.Join(args[2:], ";"))
		base.Kind = domain.CmdPassiveCheckResult
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.ExitCode = code
		base.Output = output
		base.LongOutput = longOutput
		base.PerfdataRaw = perfRaw
		return base, nil
	}
	if len(args) < 4 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<return_code>;<plugin_output>", cmdName)
	}
	code, err := strconv.Atoi(strings.TrimSpace(args[2]))
	if err != nil || code < 0 || code > 3 {
		return domain.ExternalCommand{}, fmt.Errorf("%s: invalid return_code %q (must be 0..3)", cmdName, args[2])
	}
	output, longOutput, perfRaw, _ := perfdata.SplitOutput(strings.Join(args[3:], ";"))
	base.Kind = domain.CmdPassiveCheckResult
	base.ObjectType = domain.ObjectService
	base.HostName = strings.TrimSpace(args[0])
	base.ServiceDesc = strings.TrimSpace(args[1])
	base.ExitCode = code
	base.Output = output
	base.LongOutput = longOutput
	base.PerfdataRaw = perfRaw
	return base, nil
}

func parseToggleCommand(cmdName string, args []string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	switch cmdName {
	case "ENABLE_HOST_CHECK", "DISABLE_HOST_CHECK", "ENABLE_HOST_NOTIFICATIONS", "DISABLE_HOST_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = hostSvcSimpleToggleKind(cmdName)
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil
	case "ENABLE_SVC_CHECK", "DISABLE_SVC_CHECK", "ENABLE_SVC_NOTIFICATIONS", "DISABLE_SVC_NOTIFICATIONS":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = hostSvcSimpleToggleKind(cmdName)
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil
	case "ENABLE_HOST_SVC_CHECKS", "DISABLE_HOST_SVC_CHECKS", "ENABLE_HOST_SVC_NOTIFICATIONS", "DISABLE_HOST_SVC_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = hostSvcSimpleToggleKind(cmdName)
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.IncludeServices = true
		return base, nil
	case "ENABLE_PASSIVE_HOST_CHECKS", "DISABLE_PASSIVE_HOST_CHECKS",
		"ENABLE_HOST_EVENT_HANDLER", "DISABLE_HOST_EVENT_HANDLER",
		"ENABLE_HOST_FLAP_DETECTION", "DISABLE_HOST_FLAP_DETECTION":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = hostSvcToggleKind(cmdName)
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil
	default:
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = hostSvcToggleKind(cmdName)
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil
	}
}

func hostSvcSimpleToggleKind(cmdName string) domain.ExternalCommandKind {
	switch cmdName {
	case "ENABLE_HOST_CHECK", "ENABLE_SVC_CHECK", "ENABLE_HOST_SVC_CHECKS":
		return domain.CmdEnableChecks
	case "DISABLE_HOST_CHECK", "DISABLE_SVC_CHECK", "DISABLE_HOST_SVC_CHECKS":
		return domain.CmdDisableChecks
	case "ENABLE_HOST_NOTIFICATIONS", "ENABLE_SVC_NOTIFICATIONS", "ENABLE_HOST_SVC_NOTIFICATIONS":
		return domain.CmdEnableNotifications
	default:
		return domain.CmdDisableNotifications
	}
}

func parseCustomNotificationCommand(cmdName string, args []string, base domain.ExternalCommand, defaultAuthor string) (domain.ExternalCommand, error) {
	if cmdName == "SEND_CUSTOM_HOST_NOTIFICATION" {
		if len(args) < 4 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<options>;<author>;<comment>", cmdName)
		}
		opts, err := strconv.Atoi(strings.TrimSpace(args[1]))
		if err != nil || opts < 0 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid options %q (must be non-negative integer bitmask)", cmdName, args[1])
		}
		comment := strings.TrimSpace(strings.Join(args[3:], ";"))
		if comment == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s: comment cannot be empty", cmdName)
		}
		base.Kind = domain.CmdSendCustomNotification
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.Broadcast = opts&1 != 0
		base.Forced = opts&2 != 0
		base.Author = defaultStr(strings.TrimSpace(args[2]), defaultAuthor)
		base.Comment = comment
		return base, nil
	}
	if len(args) < 5 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<options>;<author>;<comment>", cmdName)
	}
	opts, err := strconv.Atoi(strings.TrimSpace(args[2]))
	if err != nil || opts < 0 {
		return domain.ExternalCommand{}, fmt.Errorf("%s: invalid options %q (must be non-negative integer bitmask)", cmdName, args[2])
	}
	comment := strings.TrimSpace(strings.Join(args[4:], ";"))
	if comment == "" {
		return domain.ExternalCommand{}, fmt.Errorf("%s: comment cannot be empty", cmdName)
	}
	base.Kind = domain.CmdSendCustomNotification
	base.ObjectType = domain.ObjectService
	base.HostName = strings.TrimSpace(args[0])
	base.ServiceDesc = strings.TrimSpace(args[1])
	base.Broadcast = opts&1 != 0
	base.Forced = opts&2 != 0
	base.Author = defaultStr(strings.TrimSpace(args[3]), defaultAuthor)
	base.Comment = comment
	return base, nil
}

func parseCheckIntervalCommand(cmdName string, args []string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	if cmdName == "CHANGE_NORMAL_HOST_CHECK_INTERVAL" {
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<check_interval>", cmdName)
		}
		intervalUnits, err := parseIntervalUnits(args[1])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdChangeCheckInterval
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.IntervalUnits = intervalUnits
		return base, nil
	}
	if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<check_interval>", cmdName)
	}
	intervalUnits, err := parseIntervalUnits(args[2])
	if err != nil {
		return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
	}
	base.Kind = domain.CmdChangeCheckInterval
	base.ObjectType = domain.ObjectService
	base.HostName = strings.TrimSpace(args[0])
	base.ServiceDesc = strings.TrimSpace(args[1])
	base.IntervalUnits = intervalUnits
	return base, nil
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

const (
	minUnixTime        int64   = 0               // 1970-01-01T00:00:00Z
	maxUnixTime        int64   = 253402300799    // 9999-12-31T23:59:59Z (RFC3339 & timestamptz safe)
	maxIntervalSeconds float64 = 365 * 24 * 3600 // 1 year cap
)

func parseUnixTime(raw, field string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid %s %q: %w", field, raw, err)
	}
	if sec < minUnixTime || sec > maxUnixTime {
		return time.Time{}, fmt.Errorf("invalid %s %q: out of supported range [%d, %d]", field, raw, minUnixTime, maxUnixTime)
	}
	return time.Unix(sec, 0).UTC(), nil
}

func parseExtBool(raw, field string) (bool, error) {
	switch strings.TrimSpace(raw) {
	case "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s %q (must be 0 or 1)", field, raw)
	}
}

// parseAckSticky parses Nagios/Shinken acknowledgement sticky option:
// 0 or 1 = NORMAL (false), 2 = STICKY (true).
func parseAckSticky(raw string) (bool, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "0", "1", "false", "no", "off":
		return false, nil
	case "2", "true", "yes", "on":
		return true, nil
	default:
		return false, fmt.Errorf("invalid sticky %q (must be 0, 1 for normal, or 2 for sticky)", raw)
	}
}

func parseDowntimeTriplet(fixedRaw, triggerIDRaw, durationRaw string) (fixed bool, triggerID string, duration time.Duration, err error) {
	f := strings.TrimSpace(fixedRaw)
	switch f {
	case "0":
		fixed = false
	case "1":
		fixed = true
	default:
		return false, "", 0, fmt.Errorf("invalid fixed %q (must be 0 or 1)", fixedRaw)
	}
	trigStr := strings.TrimSpace(triggerIDRaw)
	trig, err := strconv.ParseInt(trigStr, 10, 64)
	if err != nil || trig < 0 {
		return false, "", 0, fmt.Errorf("invalid trigger_id %q (must be non-negative integer)", triggerIDRaw)
	}
	if trig > 0 {
		triggerID = strconv.FormatInt(trig, 10)
	}
	dur, err := strconv.ParseInt(strings.TrimSpace(durationRaw), 10, 64)
	if err != nil || dur < 0 {
		return false, "", 0, fmt.Errorf("invalid duration %q (must be non-negative integer)", durationRaw)
	}
	if !fixed && dur <= 0 {
		return false, "", 0, fmt.Errorf("flexible downtime (fixed=0) requires duration > 0")
	}
	if float64(dur) > maxIntervalSeconds {
		return false, "", 0, fmt.Errorf("invalid duration %q (exceeds maximum %.0f seconds)", durationRaw, maxIntervalSeconds)
	}
	return fixed, triggerID, time.Duration(dur) * time.Second, nil
}

func isNagiosDowntimeTriplet(fixed, triggerID, duration string) bool {
	_, _, _, err := parseDowntimeTriplet(fixed, triggerID, duration)
	return err == nil
}

func parseOptionalCheckTime(args []string, idx int) (time.Time, bool, error) {
	if len(args) <= idx || strings.TrimSpace(args[idx]) == "" {
		return time.Time{}, false, nil
	}
	t, err := parseUnixTime(args[idx], "check_time")
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

func parseDowntimeTail(cmdName string, args []string, startIdx int, defaultAuthor string) (start, end time.Time, fixed bool, triggerID string, duration time.Duration, author, comment string, err error) {
	start, err = parseUnixTime(args[startIdx], "start_time")
	if err != nil {
		return time.Time{}, time.Time{}, false, "", 0, "", "", fmt.Errorf("%s: %w", cmdName, err)
	}
	end, err = parseUnixTime(args[startIdx+1], "end_time")
	if err != nil {
		return time.Time{}, time.Time{}, false, "", 0, "", "", fmt.Errorf("%s: %w", cmdName, err)
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, false, "", 0, "", "", fmt.Errorf("%s: end_time must be after start_time", cmdName)
	}
	fixed, triggerID, duration, err = parseDowntimeTriplet(args[startIdx+2], args[startIdx+3], args[startIdx+4])
	if err != nil {
		return time.Time{}, time.Time{}, false, "", 0, "", "", fmt.Errorf("%s: %w", cmdName, err)
	}
	author = defaultStr(strings.TrimSpace(args[startIdx+5]), defaultAuthor)
	comment = strings.TrimSpace(strings.Join(args[startIdx+6:], ";"))
	return start, end, fixed, triggerID, duration, author, comment, nil
}

func hostSvcToggleKind(cmdName string) domain.ExternalCommandKind {
	switch cmdName {
	case "ENABLE_PASSIVE_HOST_CHECKS", "ENABLE_PASSIVE_SVC_CHECKS":
		return domain.CmdEnablePassiveChecks
	case "DISABLE_PASSIVE_HOST_CHECKS", "DISABLE_PASSIVE_SVC_CHECKS":
		return domain.CmdDisablePassiveChecks
	case "ENABLE_HOST_EVENT_HANDLER", "ENABLE_SVC_EVENT_HANDLER":
		return domain.CmdEnableEventHandler
	case "DISABLE_HOST_EVENT_HANDLER", "DISABLE_SVC_EVENT_HANDLER":
		return domain.CmdDisableEventHandler
	case "ENABLE_HOST_FLAP_DETECTION", "ENABLE_SVC_FLAP_DETECTION":
		return domain.CmdEnableFlapDetection
	default:
		return domain.CmdDisableFlapDetection
	}
}

// parseIntervalUnits parses a Nagios interval value in configured interval_length
// units without assuming interval_length=60; the Scheduler multiplies IntervalUnits
// by its compiled config's IntervalLength (default 1s, or 60s when interval_length=60).
func parseIntervalUnits(raw string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, fmt.Errorf("invalid check_interval %q (must be positive finite number)", raw)
	}
	if v > maxIntervalSeconds {
		return 0, fmt.Errorf("invalid check_interval %q (must be finite and <= %.0f units)", raw, maxIntervalSeconds)
	}
	return v, nil
}

var globalCommandKinds = map[string]domain.ExternalCommandKind{
	"ENABLE_NOTIFICATIONS":                domain.CmdEnableGlobalNotifications,
	"DISABLE_NOTIFICATIONS":               domain.CmdDisableGlobalNotifications,
	"START_EXECUTING_SVC_CHECKS":          domain.CmdStartExecutingSvcChecks,
	"STOP_EXECUTING_SVC_CHECKS":           domain.CmdStopExecutingSvcChecks,
	"START_EXECUTING_HOST_CHECKS":         domain.CmdStartExecutingHostChecks,
	"STOP_EXECUTING_HOST_CHECKS":          domain.CmdStopExecutingHostChecks,
	"START_ACCEPTING_PASSIVE_SVC_CHECKS":  domain.CmdStartAcceptingPassiveSvcChecks,
	"STOP_ACCEPTING_PASSIVE_SVC_CHECKS":   domain.CmdStopAcceptingPassiveSvcChecks,
	"START_ACCEPTING_PASSIVE_HOST_CHECKS": domain.CmdStartAcceptingPassiveHostChecks,
	"STOP_ACCEPTING_PASSIVE_HOST_CHECKS":  domain.CmdStopAcceptingPassiveHostChecks,
	"ENABLE_EVENT_HANDLERS":               domain.CmdEnableGlobalEventHandlers,
	"DISABLE_EVENT_HANDLERS":              domain.CmdDisableGlobalEventHandlers,
	"ENABLE_FLAP_DETECTION":               domain.CmdEnableGlobalFlapDetection,
	"DISABLE_FLAP_DETECTION":              domain.CmdDisableGlobalFlapDetection,
	"ENABLE_PERFORMANCE_DATA":             domain.CmdEnablePerformanceData,
	"DISABLE_PERFORMANCE_DATA":            domain.CmdDisablePerformanceData,
	"ENABLE_HOST_FRESHNESS_CHECKS":        domain.CmdEnableHostFreshnessChecks,
	"DISABLE_HOST_FRESHNESS_CHECKS":       domain.CmdDisableHostFreshnessChecks,
	"ENABLE_SERVICE_FRESHNESS_CHECKS":     domain.CmdEnableServiceFreshnessChecks,
	"DISABLE_SERVICE_FRESHNESS_CHECKS":    domain.CmdDisableServiceFreshnessChecks,
	"START_OBSESSING_OVER_SVC_CHECKS":     domain.CmdStartObsessingSvcChecks,
	"STOP_OBSESSING_OVER_SVC_CHECKS":      domain.CmdStopObsessingSvcChecks,
	"START_OBSESSING_OVER_HOST_CHECKS":    domain.CmdStartObsessingHostChecks,
	"STOP_OBSESSING_OVER_HOST_CHECKS":     domain.CmdStopObsessingHostChecks,
	"RESTART_PROGRAM":                     domain.CmdRestartProgram,
	"SHUTDOWN_PROGRAM":                    domain.CmdShutdownProgram,
}

func parseGlobalCommand(cmdName string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	kind, ok := globalCommandKinds[cmdName]
	if !ok {
		return domain.ExternalCommand{}, fmt.Errorf("unsupported global command %q", cmdName)
	}
	base.Kind = kind
	return base, nil
}

func parseGroupCommand(cmdName string, args []string, base domain.ExternalCommand, defaultAuthor string) (domain.ExternalCommand, error) {
	if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
		return domain.ExternalCommand{}, fmt.Errorf("%s requires group name", cmdName)
	}
	group := strings.TrimSpace(args[0])
	switch cmdName {
	case "SCHEDULE_SERVICEGROUP_SVC_DOWNTIME":
		if len(args) < 8 {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <servicegroup_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, end, fixed, triggerID, duration, author, comment, err := parseDowntimeTail(cmdName, args, 1, defaultAuthor)
		if err != nil {
			return domain.ExternalCommand{}, err
		}
		base.Kind = domain.CmdScheduleServicegroupDowntime
		base.ObjectType = domain.ObjectService
		base.ServiceGroup = group
		base.StartTime = &start
		base.EndTime = &end
		base.Fixed = &fixed
		base.TriggerID = triggerID
		base.Duration = duration
		base.Author = author
		base.Comment = comment
		return base, nil
	case "SCHEDULE_HOSTGROUP_HOST_CHECKS", "SCHEDULE_HOSTGROUP_SVC_CHECKS":
		base.Kind = domain.CmdScheduleHostgroupChecks
		base.HostGroup = group
		if cmdName == "SCHEDULE_HOSTGROUP_SVC_CHECKS" {
			base.ObjectType = domain.ObjectService
			base.IncludeServices = true
		} else {
			base.ObjectType = domain.ObjectHost
		}
		if t, ok, err := parseOptionalCheckTime(args, 1); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	case "SCHEDULE_SERVICEGROUP_SVC_CHECKS":
		base.Kind = domain.CmdScheduleServicegroupChecks
		base.ObjectType = domain.ObjectService
		base.ServiceGroup = group
		if t, ok, err := parseOptionalCheckTime(args, 1); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		return base, nil
	case "ENABLE_HOSTGROUP_HOST_CHECKS", "ENABLE_HOSTGROUP_SVC_CHECKS":
		base.Kind = domain.CmdEnableHostgroupChecks
		base.HostGroup = group
		if cmdName == "ENABLE_HOSTGROUP_SVC_CHECKS" {
			base.ObjectType = domain.ObjectService
			base.IncludeServices = true
		} else {
			base.ObjectType = domain.ObjectHost
		}
		return base, nil
	case "DISABLE_HOSTGROUP_HOST_CHECKS", "DISABLE_HOSTGROUP_SVC_CHECKS":
		base.Kind = domain.CmdDisableHostgroupChecks
		base.HostGroup = group
		if cmdName == "DISABLE_HOSTGROUP_SVC_CHECKS" {
			base.ObjectType = domain.ObjectService
			base.IncludeServices = true
		} else {
			base.ObjectType = domain.ObjectHost
		}
		return base, nil
	case "ENABLE_HOSTGROUP_HOST_NOTIFICATIONS", "ENABLE_HOSTGROUP_SVC_NOTIFICATIONS":
		base.Kind = domain.CmdEnableHostgroupNotifications
		base.HostGroup = group
		if cmdName == "ENABLE_HOSTGROUP_SVC_NOTIFICATIONS" {
			base.ObjectType = domain.ObjectService
			base.IncludeServices = true
		} else {
			base.ObjectType = domain.ObjectHost
		}
		return base, nil
	case "DISABLE_HOSTGROUP_HOST_NOTIFICATIONS", "DISABLE_HOSTGROUP_SVC_NOTIFICATIONS":
		base.Kind = domain.CmdDisableHostgroupNotifications
		base.HostGroup = group
		if cmdName == "DISABLE_HOSTGROUP_SVC_NOTIFICATIONS" {
			base.ObjectType = domain.ObjectService
			base.IncludeServices = true
		} else {
			base.ObjectType = domain.ObjectHost
		}
		return base, nil
	case "ENABLE_SERVICEGROUP_SVC_CHECKS":
		base.Kind = domain.CmdEnableServicegroupChecks
		base.ObjectType = domain.ObjectService
		base.ServiceGroup = group
		return base, nil
	case "DISABLE_SERVICEGROUP_SVC_CHECKS":
		base.Kind = domain.CmdDisableServicegroupChecks
		base.ObjectType = domain.ObjectService
		base.ServiceGroup = group
		return base, nil
	case "ENABLE_SERVICEGROUP_SVC_NOTIFICATIONS":
		base.Kind = domain.CmdEnableServicegroupNotifications
		base.ObjectType = domain.ObjectService
		base.ServiceGroup = group
		return base, nil
	default: // DISABLE_SERVICEGROUP_SVC_NOTIFICATIONS
		base.Kind = domain.CmdDisableServicegroupNotifications
		base.ObjectType = domain.ObjectService
		base.ServiceGroup = group
		return base, nil
	}
}

func parseExtendedDowntimeCommand(cmdName string, args []string, base domain.ExternalCommand, defaultAuthor string) (domain.ExternalCommand, error) {
	switch cmdName {
	case "SCHEDULE_AND_PROPAGATE_HOST_DOWNTIME", "SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME":
		if len(args) < 8 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, end, fixed, triggerID, duration, author, comment, err := parseDowntimeTail(cmdName, args, 1, defaultAuthor)
		if err != nil {
			return domain.ExternalCommand{}, err
		}
		base.Kind = domain.CmdScheduleAndPropagateHostDowntime
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.StartTime = &start
		base.EndTime = &end
		base.Fixed = &fixed
		base.TriggerID = triggerID
		base.Duration = duration
		base.Propagate = true
		base.Author = author
		base.Comment = comment
		if cmdName == "SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME" {
			base.IncludeServices = true
		}
		return base, nil
	case "DEL_DOWNTIME_BY_HOST_NAME":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>[;<service_description>;<start_time>;<comment>]", cmdName)
		}
		base.Kind = domain.CmdDelDowntimeByHostName
		base.HostName = strings.TrimSpace(args[0])
		base.ObjectType = domain.ObjectHost
		if len(args) >= 2 && strings.TrimSpace(args[1]) != "" {
			base.ServiceDesc = strings.TrimSpace(args[1])
			base.ObjectType = domain.ObjectService
		}
		if t, ok, err := parseOptionalCheckTime(args, 2); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		if len(args) >= 4 {
			base.Comment = strings.TrimSpace(strings.Join(args[3:], ";"))
		}
		return base, nil
	case "DEL_DOWNTIME_BY_HOSTGROUP_NAME":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <hostgroup_name>[;<host_name>;<service_description>;<start_time>;<comment>]", cmdName)
		}
		base.Kind = domain.CmdDelDowntimeByHostgroupName
		base.HostGroup = strings.TrimSpace(args[0])
		if len(args) >= 2 {
			base.HostName = strings.TrimSpace(args[1])
		}
		if len(args) >= 3 {
			base.ServiceDesc = strings.TrimSpace(args[2])
		}
		if t, ok, err := parseOptionalCheckTime(args, 3); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		if len(args) >= 5 {
			base.Comment = strings.TrimSpace(strings.Join(args[4:], ";"))
		}
		return base, nil
	default: // DEL_DOWNTIME_BY_START_TIME_COMMENT
		if len(args) < 1 {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <start_time>[;<comment>]", cmdName)
		}
		base.Kind = domain.CmdDelDowntimeByStartTimeComment
		if t, ok, err := parseOptionalCheckTime(args, 0); err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		} else if ok {
			base.StartTime = &t
		}
		if len(args) >= 2 {
			base.Comment = strings.TrimSpace(strings.Join(args[1:], ";"))
		}
		if base.StartTime == nil && base.Comment == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires start_time or comment", cmdName)
		}
		return base, nil
	}
}

func parseAdaptiveCommand(cmdName string, args []string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	switch cmdName {
	case "CHANGE_RETRY_HOST_CHECK_INTERVAL":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<check_interval>", cmdName)
		}
		u, err := parseIntervalUnits(args[1])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdChangeRetryCheckInterval
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.IntervalUnits = u
		return base, nil
	case "CHANGE_RETRY_SVC_CHECK_INTERVAL":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<check_interval>", cmdName)
		}
		u, err := parseIntervalUnits(args[2])
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdChangeRetryCheckInterval
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.IntervalUnits = u
		return base, nil
	case "CHANGE_MAX_HOST_CHECK_ATTEMPTS":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<check_attempts>", cmdName)
		}
		n, err := strconv.Atoi(strings.TrimSpace(args[1]))
		if err != nil || n < 1 || n > 1000 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid max_attempts %q", cmdName, args[1])
		}
		base.Kind = domain.CmdChangeMaxCheckAttempts
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.MaxAttempts = n
		return base, nil
	case "CHANGE_MAX_SVC_CHECK_ATTEMPTS":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<check_attempts>", cmdName)
		}
		n, err := strconv.Atoi(strings.TrimSpace(args[2]))
		if err != nil || n < 1 || n > 1000 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid max_attempts %q", cmdName, args[2])
		}
		base.Kind = domain.CmdChangeMaxCheckAttempts
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.MaxAttempts = n
		return base, nil
	case "CHANGE_CUSTOM_HOST_VAR":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<varname>;<varvalue>", cmdName)
		}
		base.Kind = domain.CmdChangeCustomVar
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.VarName = strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(args[1]), "_"))
		base.VarValue = strings.Join(args[2:], ";")
		return base, nil
	case "CHANGE_CUSTOM_SVC_VAR":
		if len(args) < 4 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" || strings.TrimSpace(args[2]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<varname>;<varvalue>", cmdName)
		}
		base.Kind = domain.CmdChangeCustomVar
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.VarName = strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(args[2]), "_"))
		base.VarValue = strings.Join(args[3:], ";")
		return base, nil
	case "CHANGE_HOST_EVENT_HANDLER":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<event_handler_command>", cmdName)
		}
		base.Kind = domain.CmdChangeEventHandler
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.CommandName = strings.TrimSpace(strings.Join(args[1:], ";"))
		return base, nil
	case "CHANGE_SVC_EVENT_HANDLER":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<event_handler_command>", cmdName)
		}
		base.Kind = domain.CmdChangeEventHandler
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.CommandName = strings.TrimSpace(strings.Join(args[2:], ";"))
		return base, nil
	case "CHANGE_GLOBAL_HOST_EVENT_HANDLER", "CHANGE_GLOBAL_SVC_EVENT_HANDLER":
		if len(args) < 1 {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <event_handler_command>", cmdName)
		}
		base.Kind = domain.CmdChangeGlobalEventHandler
		if cmdName == "CHANGE_GLOBAL_HOST_EVENT_HANDLER" {
			base.ObjectType = domain.ObjectHost
		} else {
			base.ObjectType = domain.ObjectService
		}
		base.CommandName = strings.TrimSpace(strings.Join(args, ";"))
		return base, nil
	case "DELAY_HOST_NOTIFICATION":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<notification_time>", cmdName)
		}
		t, err := parseUnixTime(args[1], "notification_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdDelayNotification
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.DelayUntil = &t
		return base, nil
	case "DELAY_SVC_NOTIFICATION":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<notification_time>", cmdName)
		}
		t, err := parseUnixTime(args[2], "notification_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdDelayNotification
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.DelayUntil = &t
		return base, nil
	case "SET_HOST_NOTIFICATION_NUMBER":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<notification_number>", cmdName)
		}
		n, err := strconv.Atoi(strings.TrimSpace(args[1]))
		if err != nil || n < 0 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid notification_number %q", cmdName, args[1])
		}
		base.Kind = domain.CmdSetNotificationNumber
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.NotifNumber = n
		return base, nil
	default: // SET_SVC_NOTIFICATION_NUMBER
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<notification_number>", cmdName)
		}
		n, err := strconv.Atoi(strings.TrimSpace(args[2]))
		if err != nil || n < 0 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid notification_number %q", cmdName, args[2])
		}
		base.Kind = domain.CmdSetNotificationNumber
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.NotifNumber = n
		return base, nil
	}
}

func parseNagios45Command(cmdName string, args []string, base domain.ExternalCommand) (domain.ExternalCommand, error) {
	switch cmdName {
	case "ENABLE_CONTACT_HOST_NOTIFICATIONS", "DISABLE_CONTACT_HOST_NOTIFICATIONS",
		"ENABLE_CONTACT_SVC_NOTIFICATIONS", "DISABLE_CONTACT_SVC_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <contact_name>", cmdName)
		}
		base.ContactName = strings.TrimSpace(args[0])
		switch cmdName {
		case "ENABLE_CONTACT_HOST_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdEnableContactHostNotifications, domain.ObjectHost
		case "DISABLE_CONTACT_HOST_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdDisableContactHostNotifications, domain.ObjectHost
		case "ENABLE_CONTACT_SVC_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdEnableContactSvcNotifications, domain.ObjectService
		default:
			base.Kind, base.ObjectType = domain.CmdDisableContactSvcNotifications, domain.ObjectService
		}
		return base, nil

	case "ENABLE_CONTACTGROUP_HOST_NOTIFICATIONS", "DISABLE_CONTACTGROUP_HOST_NOTIFICATIONS",
		"ENABLE_CONTACTGROUP_SVC_NOTIFICATIONS", "DISABLE_CONTACTGROUP_SVC_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <contactgroup_name>", cmdName)
		}
		base.ContactGroup = strings.TrimSpace(args[0])
		switch cmdName {
		case "ENABLE_CONTACTGROUP_HOST_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdEnableContactGroupHostNotifications, domain.ObjectHost
		case "DISABLE_CONTACTGROUP_HOST_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdDisableContactGroupHostNotifications, domain.ObjectHost
		case "ENABLE_CONTACTGROUP_SVC_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdEnableContactGroupSvcNotifications, domain.ObjectService
		default:
			base.Kind, base.ObjectType = domain.CmdDisableContactGroupSvcNotifications, domain.ObjectService
		}
		return base, nil

	case "ENABLE_HOST_AND_CHILD_NOTIFICATIONS", "DISABLE_HOST_AND_CHILD_NOTIFICATIONS",
		"ENABLE_ALL_NOTIFICATIONS_BEYOND_HOST", "DISABLE_ALL_NOTIFICATIONS_BEYOND_HOST":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		switch cmdName {
		case "ENABLE_HOST_AND_CHILD_NOTIFICATIONS":
			base.Kind = domain.CmdEnableHostAndChildNotifications
		case "DISABLE_HOST_AND_CHILD_NOTIFICATIONS":
			base.Kind = domain.CmdDisableHostAndChildNotifications
		case "ENABLE_ALL_NOTIFICATIONS_BEYOND_HOST":
			base.Kind = domain.CmdEnableAllNotificationsBeyondHost
		default:
			base.Kind = domain.CmdDisableAllNotificationsBeyondHost
		}
		return base, nil

	case "ENABLE_HOSTGROUP_PASSIVE_HOST_CHECKS", "DISABLE_HOSTGROUP_PASSIVE_HOST_CHECKS",
		"ENABLE_HOSTGROUP_PASSIVE_SVC_CHECKS", "DISABLE_HOSTGROUP_PASSIVE_SVC_CHECKS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <hostgroup_name>", cmdName)
		}
		base.HostGroup = strings.TrimSpace(args[0])
		switch cmdName {
		case "ENABLE_HOSTGROUP_PASSIVE_HOST_CHECKS":
			base.Kind, base.ObjectType = domain.CmdEnableHostgroupPassiveChecks, domain.ObjectHost
		case "DISABLE_HOSTGROUP_PASSIVE_HOST_CHECKS":
			base.Kind, base.ObjectType = domain.CmdDisableHostgroupPassiveChecks, domain.ObjectHost
		case "ENABLE_HOSTGROUP_PASSIVE_SVC_CHECKS":
			base.Kind, base.ObjectType, base.IncludeServices = domain.CmdEnableHostgroupPassiveChecks, domain.ObjectService, true
		default:
			base.Kind, base.ObjectType, base.IncludeServices = domain.CmdDisableHostgroupPassiveChecks, domain.ObjectService, true
		}
		return base, nil

	case "ENABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS", "DISABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS",
		"ENABLE_SERVICEGROUP_HOST_CHECKS", "DISABLE_SERVICEGROUP_HOST_CHECKS",
		"ENABLE_SERVICEGROUP_HOST_NOTIFICATIONS", "DISABLE_SERVICEGROUP_HOST_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <servicegroup_name>", cmdName)
		}
		base.ServiceGroup = strings.TrimSpace(args[0])
		switch cmdName {
		case "ENABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS":
			base.Kind, base.ObjectType = domain.CmdEnableServicegroupPassiveChecks, domain.ObjectService
		case "DISABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS":
			base.Kind, base.ObjectType = domain.CmdDisableServicegroupPassiveChecks, domain.ObjectService
		case "ENABLE_SERVICEGROUP_HOST_CHECKS":
			base.Kind, base.ObjectType = domain.CmdEnableServicegroupHostChecks, domain.ObjectHost
		case "DISABLE_SERVICEGROUP_HOST_CHECKS":
			base.Kind, base.ObjectType = domain.CmdDisableServicegroupHostChecks, domain.ObjectHost
		case "ENABLE_SERVICEGROUP_HOST_NOTIFICATIONS":
			base.Kind, base.ObjectType = domain.CmdEnableServicegroupHostNotifications, domain.ObjectHost
		default:
			base.Kind, base.ObjectType = domain.CmdDisableServicegroupHostNotifications, domain.ObjectHost
		}
		return base, nil

	case "CHANGE_HOST_CHECK_COMMAND":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<check_command>", cmdName)
		}
		base.Kind = domain.CmdChangeCheckCommand
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.CommandName = strings.TrimSpace(strings.Join(args[1:], ";"))
		return base, nil
	case "CHANGE_SVC_CHECK_COMMAND":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" || strings.TrimSpace(args[2]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<check_command>", cmdName)
		}
		base.Kind = domain.CmdChangeCheckCommand
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.CommandName = strings.TrimSpace(strings.Join(args[2:], ";"))
		return base, nil

	case "CHANGE_HOST_CHECK_TIMEPERIOD":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<check_timeperiod>", cmdName)
		}
		base.Kind, base.ObjectType = domain.CmdChangeCheckTimeperiod, domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.TimePeriodName = strings.TrimSpace(args[1])
		return base, nil
	case "CHANGE_SVC_CHECK_TIMEPERIOD":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" || strings.TrimSpace(args[2]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<check_timeperiod>", cmdName)
		}
		base.Kind, base.ObjectType = domain.CmdChangeCheckTimeperiod, domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.TimePeriodName = strings.TrimSpace(args[2])
		return base, nil

	case "CHANGE_HOST_NOTIFICATION_TIMEPERIOD":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<notification_timeperiod>", cmdName)
		}
		base.Kind, base.ObjectType = domain.CmdChangeNotificationTimeperiod, domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.TimePeriodName = strings.TrimSpace(args[1])
		return base, nil
	case "CHANGE_SVC_NOTIFICATION_TIMEPERIOD":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" || strings.TrimSpace(args[2]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<notification_timeperiod>", cmdName)
		}
		base.Kind, base.ObjectType = domain.CmdChangeNotificationTimeperiod, domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.TimePeriodName = strings.TrimSpace(args[2])
		return base, nil

	case "CHANGE_CONTACT_HOST_NOTIFICATION_TIMEPERIOD", "CHANGE_CONTACT_SVC_NOTIFICATION_TIMEPERIOD":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <contact_name>;<notification_timeperiod>", cmdName)
		}
		base.Kind = domain.CmdChangeContactNotificationTimeperiod
		if cmdName == "CHANGE_CONTACT_HOST_NOTIFICATION_TIMEPERIOD" {
			base.ObjectType = domain.ObjectHost
		} else {
			base.ObjectType = domain.ObjectService
		}
		base.ContactName = strings.TrimSpace(args[0])
		base.TimePeriodName = strings.TrimSpace(args[1])
		return base, nil

	case "CHANGE_CUSTOM_CONTACT_VAR":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <contact_name>;<varname>;<varvalue>", cmdName)
		}
		base.Kind = domain.CmdChangeCustomContactVar
		base.ContactName = strings.TrimSpace(args[0])
		base.VarName = strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(args[1]), "_"))
		base.VarValue = strings.Join(args[2:], ";")
		return base, nil

	case "CHANGE_HOST_MODATTR":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<value>", cmdName)
		}
		v, err := strconv.ParseUint(strings.TrimSpace(args[1]), 10, 64)
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid modattr %q", cmdName, args[1])
		}
		base.Kind, base.ObjectType = domain.CmdChangeModAttr, domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.ModAttr = v
		base.ModAttrTarget = "host"
		return base, nil
	case "CHANGE_SVC_MODATTR":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<value>", cmdName)
		}
		v, err := strconv.ParseUint(strings.TrimSpace(args[2]), 10, 64)
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid modattr %q", cmdName, args[2])
		}
		base.Kind, base.ObjectType = domain.CmdChangeModAttr, domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.ModAttr = v
		base.ModAttrTarget = "service"
		return base, nil

	case "CHANGE_CONTACT_MODATTR", "CHANGE_CONTACT_MODHATTR", "CHANGE_CONTACT_MODSATTR":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <contact_name>;<value>", cmdName)
		}
		v, err := strconv.ParseUint(strings.TrimSpace(args[1]), 10, 64)
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid modattr %q", cmdName, args[1])
		}
		base.Kind = domain.CmdChangeContactModAttr
		base.ContactName = strings.TrimSpace(args[0])
		base.ModAttr = v
		switch cmdName {
		case "CHANGE_CONTACT_MODHATTR":
			base.ModAttrTarget = "host"
			base.ObjectType = domain.ObjectHost
		case "CHANGE_CONTACT_MODSATTR":
			base.ModAttrTarget = "service"
			base.ObjectType = domain.ObjectService
		default:
			base.ModAttrTarget = "contact"
		}
		return base, nil

	case "CHANGE_HOST_NOTIFICATION_OPTIONS":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<options>", cmdName)
		}
		base.Kind, base.ObjectType = domain.CmdChangeNotificationOptions, domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.Options = strings.TrimSpace(args[1])
		return base, nil
	case "CHANGE_SVC_NOTIFICATION_OPTIONS":
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<options>", cmdName)
		}
		base.Kind, base.ObjectType = domain.CmdChangeNotificationOptions, domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.Options = strings.TrimSpace(args[2])
		return base, nil

	case "PROCESS_FILE":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <file_name>;<delete>", cmdName)
		}
		del, err := parseExtBool(args[1], "delete")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		base.Kind = domain.CmdProcessFile
		base.FilePath = strings.TrimSpace(args[0])
		base.Forced = del
		return base, nil
	case "SAVE_STATE_INFORMATION":
		base.Kind = domain.CmdSaveStateInformation
		return base, nil
	case "READ_STATE_INFORMATION":
		base.Kind = domain.CmdReadStateInformation
		return base, nil
	default: // LOG_ROTATION
		base.Kind = domain.CmdLogRotation
		return base, nil
	}
}
