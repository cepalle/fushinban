// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/extcmd"
)

var (
	errUnknownCommand = errors.New("this command does not exist")
	errMissing        = errors.New("a required field is empty")
	errBadField       = errors.New("a field holds what it cannot")
)

// input is a field of the form of a command.
type input struct {
	Label, Name, Value string
	Box, Checked       bool
	Choices            []choice
	Required, ReadOnly bool
	Size               int
	// Unit follows the field, and With is on the same line.
	Unit string
	With *input
}

func text(label, name, value string) input {
	return input{Label: label, Name: name, Value: value, Required: true}
}

func box(label, name string, checked bool) input {
	return input{Label: label, Name: name, Box: true, Checked: checked}
}

// commandForm describes how cmd.cgi asks for a command, and how it writes it.
type commandForm struct {
	name  string
	args  []string
	extra []string // options besides the arguments: "force_check", "childoptions", "ahas"
}

func formOf(o Options) (*commandForm, error) {
	name := commandNames[o.Int("cmd_typ", 0)]
	args, known := extcmd.Arguments(name)
	if !known {
		return nil, errUnknownCommand
	}
	f := &commandForm{name: name, args: args}
	switch {
	case f.forced() != "":
		f.extra = append(f.extra, "force_check")
	case name == "SCHEDULE_HOST_DOWNTIME":
		f.extra = append(f.extra, "childoptions")
	case f.withHosts() != "":
		f.extra = append(f.extra, "ahas")
	}
	return f, nil
}

// forced returns the command that checks at any time, "" when there is none.
func (f *commandForm) forced() string {
	name := strings.Replace(f.name, "SCHEDULE_", "SCHEDULE_FORCED_", 1)
	if name == f.name || !strings.HasSuffix(name, "_CHECK") && !strings.HasSuffix(name, "_CHECKS") {
		return ""
	}
	if _, known := extcmd.Arguments(name); !known {
		return ""
	}
	return name
}

// withHosts returns the command that does for hosts what this one does for their services, ""
// when it does not have one.
func (f *commandForm) withHosts() string {
	var name string
	switch {
	case strings.Contains(f.name, "GROUP_SVC_"):
		name = strings.Replace(f.name, "GROUP_SVC_", "GROUP_HOST_", 1)
	case strings.HasSuffix(f.name, "ABLE_HOST_SVC_CHECKS"):
		name = strings.Replace(f.name, "_SVC_CHECKS", "_CHECK", 1)
	case strings.HasSuffix(f.name, "ABLE_HOST_SVC_NOTIFICATIONS"):
		name = strings.Replace(f.name, "_SVC_", "_", 1)
	}
	if _, known := extcmd.Arguments(name); !known {
		return ""
	}
	return name
}

// Commands returns the external commands that a form asks to send, in the syntax of Nagios.
func (s *Site) Commands(o Options) ([]string, error) {
	f, err := formOf(o)
	if err != nil {
		return nil, err
	}
	name := f.name
	switch {
	case o.Has("force_check") && f.forced() != "":
		name = f.forced()
	case name == "SCHEDULE_HOST_DOWNTIME":
		switch o.Get("childoptions") {
		case "1":
			name = "SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME"
		case "2":
			name = "SCHEDULE_AND_PROPAGATE_HOST_DOWNTIME"
		}
	case o.Has("ptc") && strings.HasSuffix(name, "ABLE_HOST_NOTIFICATIONS"):
		name = strings.Replace(name, "_HOST_", "_HOST_AND_CHILD_", 1)
	}
	var line strings.Builder
	for i, arg := range f.args {
		value, err := s.argument(o, arg)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", arg, err)
		}
		// Only what ends a command may hold what separates the arguments.
		if i < len(f.args)-1 && strings.Contains(value, ";") {
			return nil, fmt.Errorf("%s: %w", arg, errBadField)
		}
		line.WriteString(";" + strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(value))
	}
	out := []string{name + line.String()}
	if also := f.withHosts(); also != "" && o.Has("ahas") {
		out = append(out, also+line.String())
	}
	return out, nil
}

// argument reads an argument of a command in the fields of its form.
func (s *Site) argument(o Options, arg string) (string, error) {
	flag := func(name string) string {
		if o.Yes(name, o.Has(name)) {
			return "1"
		}
		return "0"
	}
	switch arg {
	case "author":
		return strings.ReplaceAll(s.User, ";", " "), nil // the command is theirs whatever the form says
	case "comment":
		return required(o.Get("com_data"))
	case "persistent":
		return flag("persistent"), nil
	case "notify":
		return flag("send_notification"), nil
	case "sticky":
		if flag("sticky_ack") == "1" {
			return "2", nil
		}
		return "1", nil
	case "options":
		return customNotification(o.Has("broadcast_notification"), o.Has("force_notification")), nil
	case "start_time", "end_time":
		raw, err := required(o.Get(arg))
		if err != nil {
			return "", err
		}
		return s.unix(raw)
	case "check_time", "when":
		if raw := o.Get("start_time"); raw != "" {
			return s.unix(raw)
		}
		return s.in(o.Int("sched_dly", 0)), nil
	case "notification_time":
		return s.in(max(o.Int("not_dly", 0), 0)), nil
	case "fixed":
		return cmp.Or(o.Get("fixed"), "1"), nil
	case "trigger_id":
		return cmp.Or(o.Get("trigger"), "0"), nil
	case "duration":
		const hour, minute, usual = 3600, 60, 2
		hours := o.Int("hours", 0)
		if !o.Has("hours") && !o.Has("minutes") {
			hours = usual
		}
		return strconv.Itoa(max(hours, 0)*hour + max(o.Int("minutes", 0), 0)*minute), nil
	case "status_code", "return_code":
		return cmp.Or(o.Get("plugin_state"), "0"), nil
	case "plugin_output":
		output, err := required(o.Get("plugin_output"))
		if perfData := o.Get("performance_data"); perfData != "" {
			output += "|" + perfData
		}
		return output, err
	case "varvalue", "event_handler_command", "delete":
		return o.Get(fieldOf(arg)), nil
	default:
		return required(o.Get(fieldOf(arg)))
	}
}

func customNotification(broadcast, forced bool) string {
	options := 0
	if broadcast {
		options++
	}
	if forced {
		options += 2
	}
	return strconv.Itoa(options)
}

func required(value string) (string, error) {
	if value == "" {
		return "", errMissing
	}
	return value, nil
}

func (s *Site) unix(raw string) (string, error) {
	t, err := s.ParseTime(raw)
	if err != nil {
		return "", errBadField
	}
	return strconv.FormatInt(t.Unix(), 10), nil
}

func (s *Site) in(minutes int) string {
	return strconv.FormatInt(s.Now.Add(time.Duration(minutes)*time.Minute).Unix(), 10)
}

// fieldOf returns the field that an argument is asked for with.
func fieldOf(arg string) string {
	switch arg {
	case "host_name":
		return "host"
	case "service_description":
		return "service"
	case "hostgroup_name":
		return "hostgroup"
	case "servicegroup_name":
		return "servicegroup"
	case "contact_name":
		return "contact"
	case "contactgroup_name":
		return "contactgroup"
	case "comment_id":
		return "com_id"
	case "downtime_id":
		return "down_id"
	default:
		return arg
	}
}

// inputs returns the fields that ask for an argument.
func (s *Site) inputs(o Options, f *commandForm, arg string) []input {
	const wide = 40
	flexible := 2 * time.Hour
	switch arg {
	case "author":
		author := text("Author (Your Name):", "com_author", s.User)
		author.ReadOnly = true
		return []input{author}
	case "comment":
		comment := text("Comment:", "com_data", o.Get("com_data"))
		comment.Size = wide
		return []input{comment}
	case "persistent":
		if strings.HasPrefix(f.name, "ACKNOWLEDGE") {
			return []input{box("Persistent Comment:", "persistent", false)}
		}
		return []input{box("Persistent:", "persistent", true)}
	case "notify":
		return []input{box("Send Notification:", "send_notification", !s.Config.AckNotSent)}
	case "sticky":
		return []input{box("Sticky Acknowledgement:", "sticky_ack", !s.Config.AckNotSticky)}
	case "options":
		return []input{box("Forced:", "force_notification", false), box("Broadcast:", "broadcast_notification", false)}
	case "start_time":
		return []input{text("Start Time:", arg, cmp.Or(o.Get(arg), s.stamp(s.Now)))}
	case "end_time":
		return []input{text("End Time:", arg, cmp.Or(o.Get(arg), s.stamp(s.Now.Add(flexible))))}
	case "check_time":
		return []input{text("Check Time:", "start_time", cmp.Or(o.Get("start_time"), s.stamp(s.Now)))}
	case "when":
		return nil
	case "notification_time":
		return []input{text("Notification Delay (minutes from now):", "not_dly", o.Get("not_dly"))}
	case "fixed":
		return []input{{Label: "Type:", Name: "fixed", Choices: []choice{
			{"1", "Fixed", o.Get("fixed") != "0"}, {"0", "Flexible", o.Get("fixed") == "0"},
		}}}
	case "trigger_id":
		if strings.Contains(f.name, "GROUP_") {
			return nil
		}
		return []input{{Label: "Triggered By:", Name: "trigger", Choices: s.triggers()}}
	case "duration":
		const digits = 2
		return []input{{
			Label: "If Flexible, Duration:", Name: "hours", Value: "2", Size: digits, Unit: "Hours",
			With: &input{Name: "minutes", Value: "0", Size: digits, Unit: "Minutes"},
		}}
	case "status_code":
		return []input{{Label: "Check Result:", Name: "plugin_state", Choices: []choice{
			{"0", "UP", false}, {"1", "DOWN", false}, {"2", "UNREACHABLE", false},
		}}}
	case "return_code":
		return []input{{Label: "Check Result:", Name: "plugin_state", Choices: []choice{
			{"0", "OK", false}, {"1", "WARNING", false}, {"3", "UNKNOWN", false}, {"2", "CRITICAL", false},
		}}}
	case "plugin_output":
		output, perfData := text("Check Output:", arg, o.Get(arg)), text("Performance Data:", "performance_data", o.Get("performance_data"))
		output.Size, perfData.Size, perfData.Required = wide, wide, false
		return []input{output, perfData}
	default:
		name := fieldOf(arg)
		field := text(fieldLabels[name], name, o.Get(name))
		if field.Label == "" {
			field.Label = capitalized(strings.ReplaceAll(name, "_", " ")) + ":"
			field.Required = arg != "varvalue" && arg != "event_handler_command"
		}
		return []input{field}
	}
}

var fieldLabels = map[string]string{
	"host": "Host Name:", "service": "Service:", "hostgroup": "Hostgroup Name:", "servicegroup": "Servicegroup Name:",
	"contact": "Contact Name:", "contactgroup": "Contactgroup Name:", "com_id": "Comment ID:", "down_id": "Scheduled Downtime ID:",
}

func capitalized(text string) string {
	words := strings.Fields(text)
	for i, word := range words {
		words[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}

// triggers lists the downtimes that can start another one.
func (s *Site) triggers() []choice {
	out := []choice{{Value: "0", Text: "N/A"}}
	for i := range s.State.Downtimes {
		d := &s.State.Downtimes[i]
		if d.Cancelled {
			continue
		}
		about := "Host '" + d.HostName + "'"
		if d.ObjectType == domain.ObjectService {
			about = "Service '" + d.ServiceDesc + "' on host '" + d.HostName + "'"
		}
		number := strconv.FormatInt(d.Number(), 10)
		out = append(out, choice{Value: number, Text: "ID: " + number + ", " + about + " starting @ " + s.stamp(d.StartTime)})
	}
	return out
}

// sentence tells what a command does from its name.
func sentence(name string) string {
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(name, "_", " ")))
	for i, word := range words {
		switch word {
		case "svc":
			words[i] = "service"
		case "svcs":
			words[i] = "services"
		case "del":
			words[i] = "delete"
		}
	}
	return strings.Join(words, " ")
}

type commandPage struct {
	Number         int
	Name, Sentence string
	Inputs         []input
	Text, More     string
}

// CommandForm renders cmd.cgi when it asks what to send.
func (s *Site) CommandForm(o Options) (*Page, error) {
	f, err := formOf(o)
	if err != nil {
		return s.CommandFailed(o, err)
	}
	d := commandPage{Number: o.Int("cmd_typ", 0), Name: f.name, Sentence: sentence(f.name)}
	for _, arg := range f.args {
		d.Inputs = append(d.Inputs, s.inputs(o, f, arg)...)
	}
	for _, extra := range f.extra {
		switch extra {
		case "force_check":
			d.Inputs = append(d.Inputs, box("Force Check:", extra, o.Has(extra)))
		case "ahas":
			label := "For Hosts Too:"
			if strings.HasPrefix(f.name, "SCHEDULE") {
				label = "Schedule Downtime For Hosts Too:"
			}
			d.Inputs = append(d.Inputs, box(label, extra, o.Has(extra)))
		case "childoptions":
			d.Inputs = append(d.Inputs, input{Label: "Child Hosts:", Name: extra, Choices: []choice{
				{"0", "Do nothing with child hosts", false}, {"1", "Schedule triggered downtime for all child hosts", false},
				{"2", "Schedule non-triggered downtime for all child hosts", false},
			}})
		}
	}
	if strings.HasSuffix(f.name, "ABLE_HOST_NOTIFICATIONS") {
		d.Inputs = append(d.Inputs, box("For Child Hosts Too:", "ptc", o.Has("ptc")))
	}
	return s.page("cmd", o, frame{Class: "cmd", Title: "External Command Interface", Data: d})
}

// CommandSent renders cmd.cgi once the command is sent. Tools look for this sentence.
func (s *Site) CommandSent(o Options) (*Page, error) {
	if o.Get("content") == "wml" {
		return s.wml("wmlresult", wmlPage{Title: "Command Results", Text: "Your command was submitted successfully..."})
	}
	return s.page("cmdresult", o, frame{Class: "cmd", Title: "External Command Interface", Data: commandPage{
		Text: "Your command request was successfully submitted to Nagios for processing.",
		More: "It may take a while before the command is carried out.",
	}})
}

// CommandFailed renders cmd.cgi when the command was not sent.
func (s *Site) CommandFailed(o Options, err error) (*Page, error) {
	if o.Get("content") == "wml" {
		return s.wml("wmlresult", wmlPage{Title: "Command Results", Text: "An error occurred: " + err.Error()})
	}
	return s.message(o, "cmd", "External Command Interface", "An error occurred while processing your command: "+err.Error(),
		"Go back and check what you entered.")
}

// IsUsageError reports whether an error comes from what the form holds.
func IsUsageError(err error) bool {
	return slices.ContainsFunc([]error{errUnknownCommand, errMissing, errBadField}, func(known error) bool { return errors.Is(err, known) })
}
