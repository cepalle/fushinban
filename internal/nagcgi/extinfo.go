// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"fmt"
	"html/template"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
)

// The values of type for extinfo.cgi.
const (
	infoProcess = iota
	infoHost
	infoService
	infoComments
	infoPerformance
	infoHostGroup
	infoDowntime
	infoQueue
	infoServiceGroup
)

// ExtInfo renders extinfo.cgi.
func (s *Site) ExtInfo(o Options) (*Page, error) {
	const class = "extinfo"
	switch o.Int("type", infoProcess) {
	case infoHost, infoService:
		return s.objectInfo(o)
	case infoComments:
		return s.page("comments", o, frame{Class: class, Title: "All Host and Service Comments", Refresh: true, Data: s.commentLists()})
	case infoPerformance:
		if !s.Rights.SystemInformation {
			return s.Refused(o, class, "Performance Information", "process information")
		}
		return s.page("performance", o, frame{Class: class, Title: "Performance Information", Refresh: true, Data: s.performance()})
	case infoHostGroup, infoServiceGroup:
		return s.groupInfo(o)
	case infoDowntime:
		return s.page("downtimes", o, frame{Class: class, Title: "All Host and Service Scheduled Downtime", Refresh: true, Data: s.downtimeLists()})
	case infoQueue:
		if !s.Rights.SystemInformation {
			return s.Refused(o, class, "Check Scheduling Queue", "process information")
		}
		return s.queue(o)
	default:
		return s.processInfo(o)
	}
}

// variable is a line of a panel: a name and a value, that a class may set out.
type variable struct {
	Name  string
	Value any
	Class string
	Links []link // instead of a value
}

// action is a command that a page proposes.
type action struct {
	Image, Text string
	URL         string
}

// order returns the link to the form of an external command.
func order(image, text, name string, pairs ...string) action {
	return action{image, text, to("cmd.cgi", append([]string{"cmd_typ", strconv.Itoa(commandNumbers[name])}, pairs...)...)}
}

// turn returns the link to switch something on when it is off, or the reverse. The names of the
// commands are given in the order on, off.
func turn(isOn bool, on, off action) action {
	if isOn {
		return off
	}
	return on
}

func yes(on bool, class string) variable {
	v := variable{Value: "NO", Class: class + "DISABLED"}
	if on {
		v = variable{Value: "YES", Class: class + "ENABLED"}
	}
	return v
}

func (v variable) named(name string) variable {
	v.Name = name
	return v
}

func (s *Site) processInfo(o Options) (*Page, error) {
	const title = "Nagios Process Information"
	if !s.Rights.SystemInformation {
		return s.Refused(o, "extinfo", title, "process information")
	}
	p := &s.Program
	pid := "N/A"
	if s.PID > 0 {
		pid = strconv.Itoa(s.PID)
	}
	d := struct {
		Variables []variable
		Actions   []action
		Commands  bool
	}{Commands: s.Rights.SystemCommands && !s.Rights.ReadOnly}
	d.Variables = []variable{
		{Name: "Program Version:", Value: s.Version},
		{Name: "Program Start Time:", Value: s.time(&s.Started)},
		{Name: "Total Running Time:", Value: shortSpan(s.Now.Sub(s.Started))},
		{Name: "Last Log File Rotation:", Value: "N/A"},
		{Name: "Nagios PID", Value: pid},
		yes(p.Notifications, "notifications").named("Notifications Enabled?"),
		yes(p.ExecuteServiceChecks, "checks").named("Service Checks Being Executed?"),
		yes(p.AcceptPassiveServiceChecks, "checks").named("Passive Service Checks Being Accepted?"),
		yes(p.ExecuteHostChecks, "checks").named("Host Checks Being Executed?"),
		yes(p.AcceptPassiveHostChecks, "checks").named("Passive Host Checks Being Accepted?"),
		yes(p.EventHandlers, "eventhandlers").named("Event Handlers Enabled?"),
		yes(p.ObsessOverServices, "checks").named("Obsessing Over Services?"),
		yes(p.ObsessOverHosts, "checks").named("Obsessing Over Hosts?"),
		yes(p.FlapDetection, "flapdetection").named("Flap Detection Enabled?"),
		yes(p.PerformanceData, "checks").named("Performance Data Being Processed?"),
	}
	const enabled, disabled = "enabled.gif", "disabled.gif"
	d.Actions = []action{
		order("stop.gif", "Shutdown the Nagios process", "SHUTDOWN_PROCESS"),
		order("restart.gif", "Restart the Nagios process", "RESTART_PROCESS"),
	}
	for _, sw := range []struct {
		isOn          bool
		onText, onCmd string
		offText, off  string
	}{
		{p.Notifications, "Enable notifications", "ENABLE_NOTIFICATIONS", "Disable notifications", "DISABLE_NOTIFICATIONS"},
		{p.ExecuteServiceChecks, "Start executing service checks", "START_EXECUTING_SVC_CHECKS", "Stop executing service checks", "STOP_EXECUTING_SVC_CHECKS"},
		{p.AcceptPassiveServiceChecks, "Start accepting passive service checks", "START_ACCEPTING_PASSIVE_SVC_CHECKS", "Stop accepting passive service checks", "STOP_ACCEPTING_PASSIVE_SVC_CHECKS"},
		{p.ExecuteHostChecks, "Start executing host checks", "START_EXECUTING_HOST_CHECKS", "Stop executing host checks", "STOP_EXECUTING_HOST_CHECKS"},
		{p.AcceptPassiveHostChecks, "Start accepting passive host checks", "START_ACCEPTING_PASSIVE_HOST_CHECKS", "Stop accepting passive host checks", "STOP_ACCEPTING_PASSIVE_HOST_CHECKS"},
		{p.EventHandlers, "Enable event handlers", "ENABLE_EVENT_HANDLERS", "Disable event handlers", "DISABLE_EVENT_HANDLERS"},
		{p.ObsessOverServices, "Start obsessing over services", "START_OBSESSING_OVER_SVC_CHECKS", "Stop obsessing over services", "STOP_OBSESSING_OVER_SVC_CHECKS"},
		{p.ObsessOverHosts, "Start obsessing over hosts", "START_OBSESSING_OVER_HOST_CHECKS", "Stop obsessing over hosts", "STOP_OBSESSING_OVER_HOST_CHECKS"},
		{p.FlapDetection, "Enable flap detection", "ENABLE_FLAP_DETECTION", "Disable flap detection", "DISABLE_FLAP_DETECTION"},
		{p.PerformanceData, "Enable performance data", "ENABLE_PERFORMANCE_DATA", "Disable performance data", "DISABLE_PERFORMANCE_DATA"},
	} {
		d.Actions = append(d.Actions, turn(sw.isOn, order(enabled, sw.onText, sw.onCmd), order(disabled, sw.offText, sw.off)))
	}
	return s.page("process", o, frame{Class: "extinfo", Title: title, Refresh: true, Data: d})
}

// objectPage is what extinfo.cgi says of a host or of a service.
type objectPage struct {
	Kind                string // "Host" or "Service"
	Title, Name, HostID string
	OnHost, Address     string
	Parents, Groups     []link
	Notes               string
	Icon                *statusIcon
	Links               []statusIcon // notes and actions
	State, Switches     []variable
	Actions             []action
	Commands            bool
	Comments            commentList
	Splunk              template.URL
}

func (s *Site) objectInfo(o Options) (*Page, error) {
	host, description := o.Get("host"), o.Get("service")
	kind, params, title := "Host", []string{"host", host}, "Host Information"
	var st *domain.ServiceStatus
	h := s.hosts[host]
	if o.Int("type", 0) == infoService {
		kind, params, title = "Service", append(params, "service", description), "Service Information"
		st = s.service(host, description)
	} else if h != nil {
		st = h.AsService()
	}
	if st == nil {
		return s.Refused(o, "extinfo", title, "information for this "+strings.ToLower(kind))
	}
	d := objectPage{Kind: kind, HostID: host, Notes: s.macros(st).text(notesMacro(kind == "Host", "NOTES")), Commands: !s.Rights.ReadOnly}
	if kind == "Service" {
		d.Title, d.OnHost = cmp.Or(st.DisplayName, description), host
		if h != nil {
			d.OnHost, d.Address = cmp.Or(h.Alias, h.Name), h.Address
		}
		for _, g := range slices.Sorted(slices.Values(st.ServiceGroups)) {
			d.Groups = append(d.Groups, link{to("status.cgi", "servicegroup", g, "style", "overview"), g})
		}
		d.Switches, d.Actions = s.switches(st, false), s.serviceActions(st)
	} else {
		d.Title, d.Name, d.Address = cmp.Or(h.Alias, host), host, h.Address
		for _, parent := range h.Parents {
			d.Parents = append(d.Parents, link{to("status.cgi", "host", parent), parent})
		}
		for _, g := range slices.Sorted(slices.Values(h.HostGroups)) {
			d.Groups = append(d.Groups, link{to("status.cgi", "hostgroup", g, "style", "overview"), g})
		}
		d.Switches, d.Actions = s.switches(st, true), s.hostActions(st)
	}
	d.State = s.stateOf(st, kind)
	for _, sign := range s.icons(st, kind == "Host") {
		switch {
		case strings.HasPrefix(sign.Image, "logos/"):
			d.Icon = &sign
		case sign.Image == "notes.gif" || sign.Image == "action.gif":
			d.Links = append(d.Links, sign)
		}
	}
	d.Comments = s.commentList(kind == "Service", s.comments[domain.ServiceKey{HostName: host, Description: st.Description}])
	d.Comments.Of = params
	if s.Config.SplunkURL != "" {
		d.Splunk = External(s.Config.SplunkURL + "/?q=search%20" + url.PathEscape(strings.TrimSpace(host+" "+description)))
	}
	links := make([]link, 0, 7)
	if kind == "Service" {
		links = append(links, link{to("extinfo.cgi", "type", "1", "host", host), "View Information For This Host"})
	}
	links = append(links, link{to("status.cgi", "host", host), "View Status Detail For This Host"})
	for _, report := range [][2]string{
		{"history.cgi", "Alert History"}, {"trends.cgi", "Trends"}, {"histogram.cgi", "Alert Histogram"},
		{"avail.cgi", "Availability Report"}, {"notifications.cgi", "Notifications"},
	} {
		more := params
		if report[0] == "avail.cgi" {
			more = append(slices.Clone(params), "show_log_entries", "")
		}
		links = append(links, link{to(report[0], more...), "View " + report[1] + " For This " + kind})
	}
	return s.page("object", o, frame{Class: "extinfo", Title: title, Refresh: true, Links: links, Data: d})
}

// stateOf describes the state of an object.
func (s *Site) stateOf(st *domain.ServiceStatus, kind string) []variable {
	status := st.State.String()
	name := "Current Status:"
	next := "Next Scheduled Check:"
	if kind == "Host" {
		status = s.hosts[st.HostName].State.String()
		name, next = "Host Status:", "Next Scheduled Active Check:"
	}
	taken := ""
	if st.Acknowledged {
		taken = "  (Has been acknowledged)"
	}
	out := []variable{{Name: name, Class: strings.ToLower(kind) + status, Value: status + "   (for " + s.lasting(st) + ")" + taken}}
	add := func(name string, value any) { out = append(out, variable{Name: name, Value: value}) }
	if st.State == domain.ServicePending || st.LastCheck == nil && st.Output == "" {
		add("Status Information:", s.saying(st))
	} else {
		output := st.Output
		if st.LongOutput != "" {
			output += "\n" + st.LongOutput
		}
		add("Status Information:", s.lines(output))
	}
	add("Performance Data:", st.PerfdataRaw)
	stateType := "HARD"
	if st.StateType != domain.StateHard {
		stateType = "SOFT"
	}
	add("Current Attempt:", fmt.Sprintf("%d/%d  (%s state)", max(st.Attempt, 1), max(st.MaxAttempts, 1), stateType))
	add("Last Check Time:", s.time(st.LastCheck))
	const milli = 1000
	checkType, latency := "ACTIVE", fmt.Sprintf("%.3f", st.LatencyMs/milli)
	if st.CheckType == 1 {
		checkType, latency = "PASSIVE", "N/A"
	}
	add("Check Type:", checkType)
	add("Check Latency / Duration:", fmt.Sprintf("%s / %.3f seconds", latency, st.ExecutionTimeMs/milli))
	scheduled := "N/A"
	if st.ActiveChecksEnabled {
		scheduled = s.time(st.NextCheck)
	}
	add(next, scheduled)
	add("Last State Change:", s.time(st.LastStateChange))
	add("Last Notification:", fmt.Sprintf("%s (notification %d)", s.time(st.LastNotification), st.NotificationNumber))
	flapping, downtime := variable{Value: "NO", Class: "notflapping"}, variable{Value: "NO", Class: "downtimeINACTIVE"}
	if st.Flapping {
		flapping = variable{Value: "YES", Class: "flapping"}
	}
	flapping.Value = fmt.Sprintf("%s   (%.2f%% state change)", flapping.Value, st.PercentStateChange)
	if st.DowntimeDepth > 0 {
		downtime = variable{Value: "YES", Class: "downtimeACTIVE"}
	}
	updated := "N/A"
	if !st.UpdatedAt.IsZero() {
		updated = s.stamp(st.UpdatedAt) + "  (" + span(s.Now.Sub(st.UpdatedAt)) + " ago)"
	}
	return append(out, flapping.named("Is This "+kind+" Flapping?"), downtime.named("In Scheduled Downtime?"),
		variable{Name: "Last Update:", Value: updated})
}

// lines keeps the lines of what a plugin said.
func (s *Site) lines(text string) any {
	if !s.Config.EscapeHTML {
		return template.HTML(strings.ReplaceAll(text, "\n", "<br>")) // #nosec G203 -- asked for by escape_html_tags=0
	}
	// #nosec G203 -- escaped here
	return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(text), "\n", "<br>"))
}

func (s *Site) switches(st *domain.ServiceStatus, isHost bool) []variable {
	description := st.Description
	if isHost {
		description = ""
	}
	d := s.details(st.HostName, description)
	enabled := func(name string, on bool, class string) variable {
		if on {
			return variable{Name: name, Value: "ENABLED", Class: class + "ENABLED"}
		}
		return variable{Name: name, Value: "DISABLED", Class: class + "DISABLED"}
	}
	return []variable{
		enabled("Active Checks:", st.ActiveChecksEnabled, "checks"),
		enabled("Passive Checks:", st.PassiveChecksEnabled, "checks"),
		enabled("Obsessing:", d.Obsess, "checks"),
		enabled("Notifications:", st.NotificationsEnabled, "notifications"),
		enabled("Event Handler:", st.EventHandlerEnabled, "eventhandlers"),
		enabled("Flap Detection:", d.FlapDetection, "flapdetection"),
	}
}

// objectActions returns the commands that hosts and services have in common. short is how the
// commands name what they act on: "HOST" or "SVC".
func (s *Site) objectActions(st *domain.ServiceStatus, kind, short string, params []string) []action {
	const enabled, disabled = "enabled.gif", "disabled.gif"
	this := "this " + kind
	do := func(image, text, name string) action {
		return order(image, text+" "+this, strings.Replace(name, "OBJ", short, 1), params...)
	}
	description := st.Description
	if kind == "host" {
		description = ""
	}
	d := s.details(st.HostName, description)
	out := []action{
		turn(st.ActiveChecksEnabled, do(enabled, "Enable active checks of", "ENABLE_OBJ_CHECK"), do(disabled, "Disable active checks of", "DISABLE_OBJ_CHECK")),
	}
	recheck := do("delay.gif", "Re-schedule the next check of", "SCHEDULE_OBJ_CHECK")
	recheck.URL += "&force_check"
	out = append(out, recheck)
	if st.PassiveChecksEnabled {
		submit := "PROCESS_SERVICE_CHECK_RESULT"
		if kind == "host" {
			submit = "PROCESS_HOST_CHECK_RESULT"
		}
		out = append(out, do("passiveonly.gif", "Submit passive check result for", submit))
	}
	out = append(out,
		turn(st.PassiveChecksEnabled, do(enabled, "Start accepting passive checks for", "ENABLE_PASSIVE_OBJ_CHECKS"),
			do(disabled, "Stop accepting passive checks for", "DISABLE_PASSIVE_OBJ_CHECKS")),
		turn(d.Obsess, do(enabled, "Start obsessing over", "START_OBSESSING_OVER_OBJ"), do(disabled, "Stop obsessing over", "STOP_OBSESSING_OVER_OBJ")))
	if st.State.IsProblem() {
		if st.Acknowledged {
			out = append(out, order(disabled, "Remove problem acknowledgement", "REMOVE_"+short+"_ACKNOWLEDGEMENT", params...))
		} else {
			out = append(out, order("ack.gif", "Acknowledge this "+kind+" problem", "ACKNOWLEDGE_"+short+"_PROBLEM", params...))
		}
	}
	out = append(out, turn(st.NotificationsEnabled, do(enabled, "Enable notifications for", "ENABLE_OBJ_NOTIFICATIONS"),
		do(disabled, "Disable notifications for", "DISABLE_OBJ_NOTIFICATIONS")))
	if st.State.IsProblem() {
		out = append(out, order("delay.gif", "Delay next "+kind+" notification", "DELAY_"+short+"_NOTIFICATION", params...))
	}
	return append(out,
		order("notify.gif", "Send custom "+kind+" notification", "SEND_CUSTOM_"+short+"_NOTIFICATION", params...),
		do("downtime.gif", "Schedule downtime for", "SCHEDULE_OBJ_DOWNTIME"),
		turn(st.EventHandlerEnabled, do(enabled, "Enable event handler for", "ENABLE_OBJ_EVENT_HANDLER"), do(disabled, "Disable event handler for", "DISABLE_OBJ_EVENT_HANDLER")),
		turn(d.FlapDetection, do(enabled, "Enable flap detection for", "ENABLE_OBJ_FLAP_DETECTION"), do(disabled, "Disable flap detection for", "DISABLE_OBJ_FLAP_DETECTION")),
		do(disabled, "Clear flapping state for", "CLEAR_OBJ_FLAPPING_STATE"))
}

func (s *Site) hostActions(st *domain.ServiceStatus) []action {
	params := []string{"host", st.HostName}
	out := []action{{"status3.gif", "Locate host on map", to("statusmap.cgi", "host", st.HostName, "root", st.HostName)}}
	out = append(out, s.objectActions(st, "host", "HOST", params)...)
	const all = " all services on this host"
	return append(out,
		order("downtime.gif", "Schedule downtime for"+all, "SCHEDULE_HOST_SVC_DOWNTIME", params...),
		order("disabled.gif", "Disable notifications for"+all, "DISABLE_HOST_SVC_NOTIFICATIONS", params...),
		order("enabled.gif", "Enable notifications for"+all, "ENABLE_HOST_SVC_NOTIFICATIONS", params...),
		order("delay.gif", "Schedule a check of"+all, "SCHEDULE_HOST_SVC_CHECKS", params...),
		order("disabled.gif", "Disable checks of"+all, "DISABLE_HOST_SVC_CHECKS", params...),
		order("enabled.gif", "Enable checks of"+all, "ENABLE_HOST_SVC_CHECKS", params...))
}

func (s *Site) serviceActions(st *domain.ServiceStatus) []action {
	return s.objectActions(st, "service", "SVC", []string{"host", st.HostName, "service", st.Description})
}

// commentList is a table of comments.
type commentList struct {
	Services  bool // there is a column for them
	Of        []string
	Rows      []commentRow
	Add, None string
	Clear     string
}

type commentRow struct {
	HostName, Service, HostURL, ServiceURL string
	Entry, Author, Text                    string
	Number                                 int64
	Persistent                             bool
	Type, Expires, DeleteURL               string
}

func (s *Site) commentList(services bool, comments []nagfmt.Comment) commentList {
	l := commentList{Services: services}
	for i := range comments {
		c := &comments[i]
		r := commentRow{
			HostName: c.HostName, Service: c.ServiceDesc, HostURL: to("extinfo.cgi", "type", "1", "host", c.HostName),
			Entry: s.stamp(c.At), Author: c.Author, Text: c.Text, Number: c.Number, Persistent: c.Persistent, Type: "User", Expires: s.time(c.ExpiresAt),
		}
		remove, about := "DEL_HOST_COMMENT", []string{"host", c.HostName}
		unacknowledge := "REMOVE_HOST_ACKNOWLEDGEMENT"
		if c.ServiceDesc != "" {
			r.ServiceURL = to("extinfo.cgi", "type", "2", "host", c.HostName, "service", c.ServiceDesc)
			remove, unacknowledge, about = "DEL_SVC_COMMENT", "REMOVE_SVC_ACKNOWLEDGEMENT", append(about, "service", c.ServiceDesc)
		}
		r.DeleteURL = to("cmd.cgi", "cmd_typ", strconv.Itoa(commandNumbers[remove]), "com_id", strconv.FormatInt(c.Number, 10))
		if c.Entry == nagfmt.CommentAcknowledgement { // the comment is the acknowledgement here
			r.Type = "Acknowledgement"
			r.DeleteURL = to("cmd.cgi", append([]string{"cmd_typ", strconv.Itoa(commandNumbers[unacknowledge])}, about...)...)
		}
		l.Rows = append(l.Rows, r)
	}
	add, all := "ADD_HOST_COMMENT", "DEL_ALL_HOST_COMMENTS"
	if services {
		add, all = "ADD_SVC_COMMENT", "DEL_ALL_SVC_COMMENTS"
	}
	l.Add, l.Clear = strconv.Itoa(commandNumbers[add]), strconv.Itoa(commandNumbers[all])
	return l
}

// CommandURL returns the link to a command about the object of the list.
func (l commentList) CommandURL(number string) string {
	return to("cmd.cgi", append([]string{"cmd_typ", number}, l.Of...)...)
}

func (s *Site) commentLists() (lists struct{ Hosts, Services commentList }) {
	var hosts, services []nagfmt.Comment
	for _, comments := range s.comments {
		for i := range comments {
			if comments[i].ServiceDesc == "" {
				hosts = append(hosts, comments[i])
			} else {
				services = append(services, comments[i])
			}
		}
	}
	byAge := func(a, b nagfmt.Comment) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Number, b.Number)) }
	slices.SortFunc(hosts, byAge)
	slices.SortFunc(services, byAge)
	lists.Hosts, lists.Services = s.commentList(false, hosts), s.commentList(true, services)
	return lists
}

type downtimeRow struct {
	HostName, Service, HostURL, ServiceURL string
	Entry, Author, Comment, Start, End     string
	Type, Duration, Trigger, DeleteURL     string
	Number                                 int64
}

func (s *Site) downtimeLists() (lists struct{ Hosts, Services []downtimeRow }) {
	numbers := make(map[string]int64)
	for i := range s.State.Downtimes {
		numbers[s.State.Downtimes[i].ID] = s.State.Downtimes[i].Number()
	}
	downtimes := slices.Clone(s.State.Downtimes)
	slices.SortFunc(downtimes, func(a, b domain.Downtime) int {
		return cmp.Or(a.StartTime.Compare(b.StartTime), cmp.Compare(a.ID, b.ID))
	})
	for i := range downtimes {
		d := &downtimes[i]
		if d.Cancelled {
			continue
		}
		r := downtimeRow{
			HostName: d.HostName, Service: d.ServiceDesc, HostURL: to("extinfo.cgi", "type", "1", "host", d.HostName),
			Entry: s.stamp(d.CreatedAt), Author: d.Author, Comment: d.Comment, Start: s.stamp(d.StartTime), End: s.stamp(d.EndTime),
			Type: "Flexible", Duration: shortSpan(d.Duration), Trigger: "N/A", Number: d.Number(),
		}
		if d.Fixed {
			r.Type, r.Duration = "Fixed", shortSpan(d.EndTime.Sub(d.StartTime))
		}
		if number := numbers[d.TriggeredBy]; number > 0 {
			r.Trigger = strconv.FormatInt(number, 10)
		}
		name := "DEL_HOST_DOWNTIME"
		if d.ObjectType == domain.ObjectService {
			name, r.ServiceURL = "DEL_SVC_DOWNTIME", to("extinfo.cgi", "type", "2", "host", d.HostName, "service", d.ServiceDesc)
		}
		r.DeleteURL = to("cmd.cgi", "cmd_typ", strconv.Itoa(commandNumbers[name]), "down_id", strconv.FormatInt(d.Number(), 10))
		if d.ObjectType == domain.ObjectService {
			lists.Services = append(lists.Services, r)
		} else {
			lists.Hosts = append(lists.Hosts, r)
		}
	}
	return lists
}

type groupPage struct {
	Kind, Name, Alias, Notes string
	Links                    []statusIcon
	Actions                  []action
	Commands                 bool
}

func (s *Site) groupInfo(o Options) (*Page, error) {
	kind, param, upper := "Hostgroup", "hostgroup", "HOSTGROUP"
	if o.Int("type", 0) == infoServiceGroup {
		kind, param, upper = "Servicegroup", "servicegroup", "SERVICEGROUP"
	}
	name := o.Get(param)
	d := groupPage{Kind: kind, Name: name, Commands: !s.Rights.ReadOnly && (s.Scope.Unrestricted() || s.Rights.HostCommands && s.Rights.ServiceCommands)}
	var notesURL, actionURL string
	macros, found := s.macros(nil), false
	if kind == "Hostgroup" {
		for _, g := range s.hostGroups() {
			if found = g.Name == name; found {
				macros.HostGroup = &g
				d.Alias, notesURL, actionURL = g.Alias, g.NotesURL, g.ActionURL
				break
			}
		}
	} else {
		for _, g := range s.serviceGroups() {
			if found = g.Name == name; found {
				macros.ServiceGroup = &g
				d.Alias, notesURL, actionURL = g.Alias, g.NotesURL, g.ActionURL
				break
			}
		}
	}
	title := kind + " Information"
	if !found {
		return s.Refused(o, "extinfo", title, "information for this "+param)
	}
	d.Notes = macros.text(upper + "NOTES")
	if actionURL != "" {
		d.Links = append(d.Links, statusIcon{"action.gif", "Perform Additional Actions On This " + kind, External(macros.text(upper + "ACTIONURL")), s.Config.ActionURLTarget})
	}
	if notesURL != "" {
		d.Links = append(d.Links, statusIcon{"notes.gif", "View Additional Notes For This " + kind, External(macros.text(upper + "NOTESURL")), s.Config.NotesURLTarget})
	}
	for _, c := range [][3]string{
		{"downtime.gif", "Schedule downtime for all hosts in this ", "SCHEDULE_%s_HOST_DOWNTIME"},
		{"downtime.gif", "Schedule downtime for all services in this ", "SCHEDULE_%s_SVC_DOWNTIME"},
		{"notify.gif", "Enable notifications for all hosts in this ", "ENABLE_%s_HOST_NOTIFICATIONS"},
		{"ndisabled.gif", "Disable notifications for all hosts in this ", "DISABLE_%s_HOST_NOTIFICATIONS"},
		{"notify.gif", "Enable notifications for all services in this ", "ENABLE_%s_SVC_NOTIFICATIONS"},
		{"ndisabled.gif", "Disable notifications for all services in this ", "DISABLE_%s_SVC_NOTIFICATIONS"},
		{"enabled.gif", "Enable active checks of all services in this ", "ENABLE_%s_SVC_CHECKS"},
		{"disabled.gif", "Disable active checks of all services in this ", "DISABLE_%s_SVC_CHECKS"},
	} {
		d.Actions = append(d.Actions, order(c[0], c[1]+param, strings.Replace(c[2], "%s", upper, 1), param, name))
	}
	links := make([]link, 0, 4)
	for _, style := range []string{"detail", "overview", "grid"} {
		links = append(links, link{to("status.cgi", param, name, "style", style), "View Status " + capitalized(style) + " For This " + kind})
	}
	links = append(links, link{to("avail.cgi", param, name), "View Availability For This " + kind})
	return s.page("group", o, frame{Class: "extinfo", Title: title, Refresh: true, Links: links, Data: d})
}

type queueRow struct {
	HostName, Service, HostURL, ServiceURL string
	LastCheck, NextCheck                   string
	Enabled                                bool
	Actions                                []action
}

func (s *Site) queue(o Options) (*Page, error) {
	var items []*domain.ServiceStatus
	for i := range s.State.Hosts {
		if st := s.State.Hosts[i].AsService(); timeOf(st.NextCheck).Unix() > 0 && st.ActiveChecksEnabled {
			items = append(items, st)
		}
	}
	for i := range s.State.Services {
		if st := &s.State.Services[i]; timeOf(st.NextCheck).Unix() > 0 && st.ActiveChecksEnabled {
			items = append(items, st)
		}
	}
	isHost := make(map[*domain.ServiceStatus]bool, len(s.State.Hosts))
	for _, st := range items {
		isHost[st] = s.service(st.HostName, st.Description) != st
	}
	if o.Has("sorttype") || o.Has("sortoption") {
		s.sort(o, items)
	} else {
		slices.SortStableFunc(items, s.compareBy(sortNextCheck))
	}
	d := struct {
		Order   string
		Columns []column
		Pages   pages
		Rows    []queueRow
	}{Order: "next check time (ascending)"}
	if option := o.Int("sortoption", sortNextCheck); option != sortNextCheck || o.Int("sorttype", 1) != 1 {
		by := map[int]string{sortHost: "host name", sortService: "service name", sortLastCheck: "last check time", sortNextCheck: "next check time"}
		direction := " (ascending)"
		if o.Int("sorttype", 1) == 2 {
			direction = " (descending)"
		}
		d.Order = by[option] + direction
	}
	items, d.Pages = paginate(s, o, "extinfo.cgi", items)
	d.Columns = columns(o, "extinfo.cgi", "Host", sortHost, "Service", sortService, "Last Check", sortLastCheck,
		"Next Check", sortNextCheck, "Type", nil, "Active Checks", nil, "Actions", nil)
	for _, st := range items {
		r := queueRow{
			HostName: st.HostName, HostURL: to("extinfo.cgi", "type", "1", "host", st.HostName),
			LastCheck: s.time(st.LastCheck), NextCheck: s.time(st.NextCheck), Enabled: st.ActiveChecksEnabled,
		}
		params, names, kind := []string{"host", st.HostName}, [2]string{"DISABLE_HOST_CHECK", "SCHEDULE_HOST_CHECK"}, "Host"
		if !isHost[st] {
			r.Service, r.ServiceURL = st.Description, to("extinfo.cgi", "type", "2", "host", st.HostName, "service", st.Description)
			params, names, kind = append(params, "service", st.Description), [2]string{"DISABLE_SVC_CHECK", "SCHEDULE_SVC_CHECK"}, "Service"
		}
		recheck := order("delay.gif", "Re-schedule This "+kind+" Check", names[1], params...)
		recheck.URL += "&force_check"
		r.Actions = []action{order("disabled.gif", "Disable Active Checks Of This "+kind, names[0], params...), recheck}
		d.Rows = append(d.Rows, r)
	}
	return s.page("queue", o, frame{Class: "extinfo", Title: "Check Scheduling Queue", Refresh: true, Data: d})
}

// checkFigures tells how many objects were checked lately in one way, and how it went.
type checkFigures struct {
	Title, Column string
	Frames        [][2]string
	Metrics       [][4]string
}

func (s *Site) performance() []checkFigures {
	var services, hosts [2][]*domain.ServiceStatus // by check type
	for i := range s.State.Services {
		st := &s.State.Services[i]
		services[st.CheckType&1] = append(services[st.CheckType&1], st)
	}
	for i := range s.State.Hosts {
		st := s.State.Hosts[i].AsService()
		hosts[st.CheckType&1] = append(hosts[st.CheckType&1], st)
	}
	return []checkFigures{
		s.figures("Services Actively Checked:", "Services Checked", services[0], true),
		s.figures("Services Passively Checked:", "Services Checked", services[1], false),
		s.figures("Hosts Actively Checked:", "Hosts Checked", hosts[0], true),
		s.figures("Hosts Passively Checked:", "Hosts Checked", hosts[1], false),
	}
}

func (s *Site) figures(title, column string, items []*domain.ServiceStatus, active bool) checkFigures {
	const percent, milli = 100, 1000
	f := checkFigures{Title: title, Column: column}
	total := float64(max(len(items), 1))
	for _, period := range []struct {
		name  string
		since time.Duration
	}{
		{"<= 1 minute:", time.Minute}, {"<= 5 minutes:", 5 * time.Minute}, {"<= 15 minutes:", 15 * time.Minute},
		{"<= 1 hour:", time.Hour}, {"Since program start:", s.Now.Sub(s.Started)},
	} {
		n := 0
		for _, st := range items {
			if st.LastCheck != nil && s.Now.Sub(*st.LastCheck) <= period.since {
				n++
			}
		}
		f.Frames = append(f.Frames, [2]string{period.name, fmt.Sprintf("%d (%.1f%%)", n, percent*float64(n)/total)})
	}
	metric := func(name, unit string, value func(*domain.ServiceStatus) float64) {
		var least, most, sum float64
		for i, st := range items {
			v := value(st)
			if i == 0 {
				least, most = v, v
			}
			least, most, sum = min(least, v), max(most, v), sum+v
		}
		average := fmt.Sprintf("%.3f", sum/total)
		if unit == "%" {
			average = fmt.Sprintf("%.2f", sum/total)
		}
		f.Metrics = append(f.Metrics, [4]string{name, fmt.Sprintf("%.2f%s", least, unit), fmt.Sprintf("%.2f%s", most, unit), average + unit})
	}
	if active {
		metric("Check Execution Time:", " sec", func(st *domain.ServiceStatus) float64 { return st.ExecutionTimeMs / milli })
		metric("Check Latency:", " sec", func(st *domain.ServiceStatus) float64 { return st.LatencyMs / milli })
	}
	metric("Percent State Change:", "%", func(st *domain.ServiceStatus) float64 { return st.PercentStateChange })
	return f
}
