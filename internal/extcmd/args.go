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

const (
	minUnixTime        int64   = 0               // 1970-01-01T00:00:00Z
	maxUnixTime        int64   = 253402300799    // 9999-12-31T23:59:59Z (RFC3339 & timestamptz safe)
	maxIntervalSeconds float64 = 365 * 24 * 3600 // 1 year cap
	maxCheckAttempts           = 1000
)

// text returns an argument stored as is in the field picked by field.
func text(name string, field func(cmd *domain.ExternalCommand) *string) arg {
	return arg{name: name, set: func(cmd *domain.ExternalCommand, v string) error {
		*field(cmd) = v
		return nil
	}}
}

// target is a text argument the command makes no sense without.
func target(name string, field func(cmd *domain.ExternalCommand) *string) arg {
	a := text(name, field)
	a.filled = true
	return a
}

func optional(a arg) arg { a.optional = true; a.filled = false; return a }

func hostField(c *domain.ExternalCommand) *string    { return &c.HostName }
func serviceField(c *domain.ExternalCommand) *string { return &c.ServiceDesc }
func valueField(c *domain.ExternalCommand) *string   { return &c.Value }

var (
	hostArg         = target("host_name", hostField)
	serviceArg      = target("service_description", serviceField)
	hostgroupArg    = target("hostgroup_name", func(c *domain.ExternalCommand) *string { return &c.HostGroup })
	servicegroupArg = target("servicegroup_name", func(c *domain.ExternalCommand) *string { return &c.ServiceGroup })
	contactArg      = target("contact_name", func(c *domain.ExternalCommand) *string { return &c.ContactName })
	contactgroupArg = target("contactgroup_name", func(c *domain.ExternalCommand) *string { return &c.ContactGroup })
	fileArg         = target("file_name", func(c *domain.ExternalCommand) *string { return &c.FilePath })

	// authorArg keeps the default author when left empty.
	authorArg = arg{name: "author", set: func(c *domain.ExternalCommand, v string) error {
		if v != "" {
			c.Author = v
		}
		return nil
	}}
	commentArg = arg{name: "comment", rest: true, set: func(c *domain.ExternalCommand, v string) error {
		c.Comment = v
		return nil
	}}
	// saidCommentArg is a comment that must say something.
	saidCommentArg = arg{name: "comment", rest: true, set: func(c *domain.ExternalCommand, v string) error {
		if v == "" {
			return fmt.Errorf("comment cannot be empty")
		}
		c.Comment = v
		return nil
	}}

	startArg      = unixTime("start_time", func(c *domain.ExternalCommand) **time.Time { return &c.StartTime })
	endArg        = unixTime("end_time", func(c *domain.ExternalCommand) **time.Time { return &c.EndTime })
	expiresArg    = unixTime("timestamp", func(c *domain.ExternalCommand) **time.Time { return &c.ExpiresAt })
	delayArg      = unixTime("notification_time", func(c *domain.ExternalCommand) **time.Time { return &c.DelayUntil })
	checkTimeArg  = optional(unixTime("check_time", func(c *domain.ExternalCommand) **time.Time { return &c.StartTime }))
	signalTimeArg = optional(unixTime("when", func(c *domain.ExternalCommand) **time.Time { return &c.StartTime }))
	notifyArg     = flag("notify", func(c *domain.ExternalCommand) *bool { return &c.Notify })
	persistentArg = flag("persistent", func(c *domain.ExternalCommand) *bool { return &c.Persistent })
	deleteArg     = flag("delete", func(c *domain.ExternalCommand) *bool { return &c.Forced })

	stickyArg = arg{name: "sticky", set: func(c *domain.ExternalCommand, v string) (err error) {
		c.Sticky, err = parseAckSticky(v)
		return err
	}}
	fixedArg = arg{name: "fixed", set: func(c *domain.ExternalCommand, v string) error {
		fixed, err := parseExtBool(v, "fixed")
		c.Fixed = &fixed
		return err
	}}
	triggerArg = arg{name: "trigger_id", set: func(c *domain.ExternalCommand, v string) error {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id < 0 {
			return fmt.Errorf("invalid trigger_id %q (must be non-negative integer)", v)
		}
		if id > 0 {
			c.TriggerID = strconv.FormatInt(id, 10)
		}
		return nil
	}}
	durationArg = arg{name: "duration", set: func(c *domain.ExternalCommand, v string) error {
		sec, err := strconv.ParseInt(v, 10, 64)
		if err != nil || sec < 0 {
			return fmt.Errorf("invalid duration %q (must be non-negative integer)", v)
		}
		if float64(sec) > maxIntervalSeconds {
			return fmt.Errorf("invalid duration %q (exceeds maximum %.0f seconds)", v, maxIntervalSeconds)
		}
		c.Duration = time.Duration(sec) * time.Second
		return nil
	}}
	notificationOptionsArg = arg{name: "options", set: func(c *domain.ExternalCommand, v string) error {
		opts, err := strconv.Atoi(v)
		if err != nil || opts < 0 {
			return fmt.Errorf("invalid options %q (must be non-negative integer bitmask)", v)
		}
		c.Broadcast, c.Forced = opts&1 != 0, opts&2 != 0
		return nil
	}}
	// intervalArg keeps the value in interval_length units: only the Scheduler knows their length.
	intervalArg = arg{name: "check_interval", set: func(c *domain.ExternalCommand, v string) (err error) {
		c.IntervalUnits, err = parseIntervalUnits(v)
		return err
	}}
	attemptsArg = arg{name: "check_attempts", set: func(c *domain.ExternalCommand, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxCheckAttempts {
			return fmt.Errorf("invalid max_attempts %q", v)
		}
		c.Value = strconv.Itoa(n)
		return nil
	}}
	notifNumberArg = arg{name: "notification_number", set: func(c *domain.ExternalCommand, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid notification_number %q", v)
		}
		c.NotifNumber = n
		return nil
	}}
	modAttrArg = arg{name: "value", set: func(c *domain.ExternalCommand, v string) error {
		mask, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid modattr %q", v)
		}
		c.ModAttr = mask
		return nil
	}}
	varNameArg = arg{name: "varname", filled: true, set: func(c *domain.ExternalCommand, v string) error {
		c.Attribute = domain.CustomVarAttribute(v)
		if _, ok := c.Attribute.CustomVar(); !ok {
			return fmt.Errorf("invalid varname %q", v)
		}
		return nil
	}}
	varValueArg       = arg{name: "varvalue", rest: true, raw: true, set: text("", valueField).set}
	optionListArg     = text("options", valueField)
	eventHandlerArg   = arg{name: "event_handler_command", rest: true, set: text("", valueField).set}
	checkCommandArg   = arg{name: "check_command", rest: true, filled: true, set: text("", valueField).set}
	checkPeriodArg    = target("check_timeperiod", valueField)
	handlerPeriodArg  = target("event_handler_timeperiod", valueField)
	notifPeriodArg    = target("notification_timeperiod", valueField)
	hostStatusArg     = exitCode("status_code", 2)
	serviceStatusArg  = exitCode("return_code", 3)
	pluginOutputArg   = arg{name: "plugin_output", rest: true, raw: true, set: setPluginOutput}
	startOrNothingArg = optional(startArg)
)

func setPluginOutput(c *domain.ExternalCommand, v string) error {
	c.Output, c.LongOutput, c.PerfdataRaw, _ = perfdata.SplitOutput(v)
	return nil
}

func unixTime(name string, field func(cmd *domain.ExternalCommand) **time.Time) arg {
	return arg{name: name, set: func(cmd *domain.ExternalCommand, v string) error {
		t, err := parseUnixTime(v, name)
		if err != nil {
			return err
		}
		*field(cmd) = &t
		return nil
	}}
}

func flag(name string, field func(cmd *domain.ExternalCommand) *bool) arg {
	return arg{name: name, set: func(cmd *domain.ExternalCommand, v string) (err error) {
		*field(cmd), err = parseExtBool(v, name)
		return err
	}}
}

func exitCode(name string, highest int) arg {
	return arg{name: name, set: func(cmd *domain.ExternalCommand, v string) error {
		code, err := strconv.Atoi(v)
		if err != nil || code < 0 || code > highest {
			return fmt.Errorf("invalid %s %q (must be 0..%d)", name, v, highest)
		}
		cmd.ExitCode = code
		return nil
	}}
}

func checkDowntime(c *domain.ExternalCommand) error {
	if !c.EndTime.After(*c.StartTime) {
		return fmt.Errorf("end_time must be after start_time")
	}
	if c.Fixed != nil && !*c.Fixed && c.Duration <= 0 {
		return fmt.Errorf("flexible downtime (fixed=0) requires duration > 0")
	}
	return nil
}

func checkDowntimeFilter(c *domain.ExternalCommand) error {
	if c.StartTime == nil && c.Comment == "" {
		return fmt.Errorf("requires start_time or comment")
	}
	return nil
}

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
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "1", "false", "no", "off":
		return false, nil
	case "2", "true", "yes", "on":
		return true, nil
	default:
		return false, fmt.Errorf("invalid sticky %q (must be 0, 1 for normal, or 2 for sticky)", raw)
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
