// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"fmt"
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
	raw := strings.TrimSpace(line)
	if raw == "" {
		return domain.ExternalCommand{}, fmt.Errorf("empty external command")
	}

	ts := now.UTC()
	if now.IsZero() {
		ts = time.Now().UTC()
	}
	body := raw
	if strings.HasPrefix(raw, "[") {
		closeIdx := strings.IndexByte(raw, ']')
		if closeIdx < 0 {
			return domain.ExternalCommand{}, fmt.Errorf("malformed timestamp prefix: missing ']'")
		}
		tsStr := strings.TrimSpace(raw[1:closeIdx])
		unixSec, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("invalid unix timestamp %q: %w", tsStr, err)
		}
		ts = time.Unix(unixSec, 0).UTC()
		body = strings.TrimSpace(raw[closeIdx+1:])
		if body == "" {
			return domain.ExternalCommand{}, fmt.Errorf("missing command name after timestamp")
		}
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
	case "SCHEDULE_FORCED_HOST_CHECK":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdForceCheck
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		if len(args) >= 2 && strings.TrimSpace(args[1]) != "" {
			t, err := parseUnixTime(args[1], "check_time")
			if err != nil {
				return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
			}
			base.StartTime = &t
		}
		return base, nil

	case "SCHEDULE_FORCED_SVC_CHECK":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>[;<check_time>]", cmdName)
		}
		base.Kind = domain.CmdForceCheck
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		if len(args) >= 3 && strings.TrimSpace(args[2]) != "" {
			t, err := parseUnixTime(args[2], "check_time")
			if err != nil {
				return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
			}
			base.StartTime = &t
		}
		return base, nil

	case "ACKNOWLEDGE_HOST_PROBLEM":
		// ACKNOWLEDGE_HOST_PROBLEM;<host_name>;<sticky>;<notify>;<persistent>;<author>;<comment>
		if len(args) < 6 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<sticky>;<notify>;<persistent>;<author>;<comment>", cmdName)
		}
		sticky, err := parseExtBool(args[1], "sticky")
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
		// ACKNOWLEDGE_SVC_PROBLEM;<host_name>;<service_description>;<sticky>;<notify>;<persistent>;<author>;<comment>
		if len(args) < 7 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<sticky>;<notify>;<persistent>;<author>;<comment>", cmdName)
		}
		sticky, err := parseExtBool(args[2], "sticky")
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

	case "REMOVE_HOST_ACKNOWLEDGEMENT":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdRemoveAck
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil

	case "REMOVE_SVC_ACKNOWLEDGEMENT":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdRemoveAck
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil

	case "SCHEDULE_HOST_DOWNTIME":
		// SCHEDULE_HOST_DOWNTIME;<host_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>
		if len(args) < 8 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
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
		base.Kind = domain.CmdScheduleDowntime
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.StartTime = &start
		base.EndTime = &end
		base.Author = defaultStr(strings.TrimSpace(args[6]), defaultAuthor)
		base.Comment = strings.TrimSpace(strings.Join(args[7:], ";"))
		return base, nil

	case "SCHEDULE_SVC_DOWNTIME":
		// SCHEDULE_SVC_DOWNTIME;<host_name>;<service_description>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>
		if len(args) < 9 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>", cmdName)
		}
		start, err := parseUnixTime(args[2], "start_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		end, err := parseUnixTime(args[3], "end_time")
		if err != nil {
			return domain.ExternalCommand{}, fmt.Errorf("%s: %w", cmdName, err)
		}
		if !end.After(start) {
			return domain.ExternalCommand{}, fmt.Errorf("%s: end_time must be after start_time", cmdName)
		}
		base.Kind = domain.CmdScheduleDowntime
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.StartTime = &start
		base.EndTime = &end
		base.Author = defaultStr(strings.TrimSpace(args[7]), defaultAuthor)
		base.Comment = strings.TrimSpace(strings.Join(args[8:], ";"))
		return base, nil

	case "DEL_HOST_DOWNTIME":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <downtime_id>", cmdName)
		}
		base.Kind = domain.CmdCancelDowntime
		base.ObjectType = domain.ObjectHost
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil

	case "DEL_SVC_DOWNTIME":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <downtime_id>", cmdName)
		}
		base.Kind = domain.CmdCancelDowntime
		base.ObjectType = domain.ObjectService
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil

	case "ADD_HOST_COMMENT":
		// ADD_HOST_COMMENT;<host_name>;<persistent>;<author>;<comment>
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
		// ADD_SVC_COMMENT;<host_name>;<service_description>;<persistent>;<author>;<comment>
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

	case "DEL_HOST_COMMENT":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <comment_id>", cmdName)
		}
		base.Kind = domain.CmdDeleteComment
		base.ObjectType = domain.ObjectHost
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil

	case "DEL_SVC_COMMENT":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <comment_id>", cmdName)
		}
		base.Kind = domain.CmdDeleteComment
		base.ObjectType = domain.ObjectService
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil

	case "PROCESS_HOST_CHECK_RESULT":
		// PROCESS_HOST_CHECK_RESULT;<host_name>;<status_code>;<plugin_output>
		if len(args) < 3 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<status_code>;<plugin_output>", cmdName)
		}
		code, err := strconv.Atoi(strings.TrimSpace(args[1]))
		if err != nil || code < 0 || code > 3 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid status_code %q (must be 0..3)", cmdName, args[1])
		}
		rawOut := strings.Join(args[2:], ";")
		output, _, perfRaw, _ := perfdata.SplitOutput(rawOut)
		base.Kind = domain.CmdPassiveCheckResult
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		base.ExitCode = code
		base.Output = output
		base.PerfdataRaw = perfRaw
		return base, nil

	case "PROCESS_SERVICE_CHECK_RESULT":
		// PROCESS_SERVICE_CHECK_RESULT;<host_name>;<service_description>;<return_code>;<plugin_output>
		if len(args) < 4 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>;<return_code>;<plugin_output>", cmdName)
		}
		code, err := strconv.Atoi(strings.TrimSpace(args[2]))
		if err != nil || code < 0 || code > 3 {
			return domain.ExternalCommand{}, fmt.Errorf("%s: invalid return_code %q (must be 0..3)", cmdName, args[2])
		}
		rawOut := strings.Join(args[3:], ";")
		output, _, perfRaw, _ := perfdata.SplitOutput(rawOut)
		base.Kind = domain.CmdPassiveCheckResult
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		base.ExitCode = code
		base.Output = output
		base.PerfdataRaw = perfRaw
		return base, nil

	case "ENABLE_HOST_CHECK":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdEnableChecks
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil

	case "DISABLE_HOST_CHECK":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdDisableChecks
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil

	case "ENABLE_SVC_CHECK":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdEnableChecks
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil

	case "DISABLE_SVC_CHECK":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdDisableChecks
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil

	case "ENABLE_HOST_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdEnableNotifications
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil

	case "DISABLE_HOST_NOTIFICATIONS":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>", cmdName)
		}
		base.Kind = domain.CmdDisableNotifications
		base.ObjectType = domain.ObjectHost
		base.HostName = strings.TrimSpace(args[0])
		return base, nil

	case "ENABLE_SVC_NOTIFICATIONS":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdEnableNotifications
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil

	case "DISABLE_SVC_NOTIFICATIONS":
		if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <host_name>;<service_description>", cmdName)
		}
		base.Kind = domain.CmdDisableNotifications
		base.ObjectType = domain.ObjectService
		base.HostName = strings.TrimSpace(args[0])
		base.ServiceDesc = strings.TrimSpace(args[1])
		return base, nil

	case "SCHEDULE_CONTACT_DOWNTIME":
		// Shinken classic: SCHEDULE_CONTACT_DOWNTIME;<contact_name>;<start_time>;<end_time>;<author>;<comment>
		// Also accepts extended 8-arg form: <contact_name>;<start_time>;<end_time>;<fixed>;<trigger_id>;<duration>;<author>;<comment>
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

	case "DEL_CONTACT_DOWNTIME":
		if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
			return domain.ExternalCommand{}, fmt.Errorf("%s requires <downtime_id>", cmdName)
		}
		base.Kind = domain.CmdCancelContactDowntime
		base.TargetID = strings.TrimSpace(args[0])
		return base, nil

	default:
		return domain.ExternalCommand{}, fmt.Errorf("unsupported external command %q", cmdName)
	}
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func parseUnixTime(raw, field string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid %s %q: %w", field, raw, err)
	}
	return time.Unix(sec, 0).UTC(), nil
}

func parseExtBool(raw, field string) (bool, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "0", "false", "no", "off":
		return false, nil
	case "1", "2", "true", "yes", "on":
		return true, nil
	default:
		n, err := strconv.Atoi(s)
		if err != nil {
			return false, fmt.Errorf("invalid %s %q", field, raw)
		}
		return n != 0, nil
	}
}

func isNagiosDowntimeTriplet(fixed, triggerID, duration string) bool {
	f := strings.TrimSpace(fixed)
	if f != "0" && f != "1" {
		return false
	}
	if _, err := strconv.Atoi(strings.TrimSpace(triggerID)); err != nil {
		return false
	}
	if _, err := strconv.Atoi(strings.TrimSpace(duration)); err != nil {
		return false
	}
	return true
}
