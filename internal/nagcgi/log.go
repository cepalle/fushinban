// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
	"github.com/cepalle/shinken-go/internal/sla"
)

// maxLogLines is how many events a page shows at most. Another host, or an earlier archive, shows
// the others.
const maxLogLines = 5000

// archive returns the period of a log file: the current one, or the one that many before. It is
// the day, the week, the month or the hour that log_rotation_method keeps together.
func (s *Site) archive(number int) sla.Period {
	now := s.Now
	start := func(back int) time.Time {
		switch strings.ToLower(s.LogRotation) {
		case "h":
			return time.Date(now.Year(), now.Month(), now.Day(), now.Hour()-back, 0, 0, 0, now.Location())
		case "w":
			const week = 7
			return time.Date(now.Year(), now.Month(), now.Day()-int(now.Weekday())-week*back, 0, 0, 0, 0, now.Location())
		case "m":
			return time.Date(now.Year(), now.Month()-time.Month(back), 1, 0, 0, 0, 0, now.Location())
		default:
			return time.Date(now.Year(), now.Month(), now.Day()-back, 0, 0, 0, 0, now.Location())
		}
	}
	p := sla.Period{From: start(number), To: now}
	if number > 0 {
		p.To = start(number - 1).Add(-time.Nanosecond)
	}
	return p
}

// event is a line of the log.
type event struct {
	at         time.Time
	Icon, Text string
	Break      string // a title before the first line of each hour
	Time       string
}

type logPage struct {
	Subject           string
	Period            rangeText
	Earlier, Later    string
	Hidden            []hidden
	StateTypes, Types []choice
	Boxes             []input
	Events            []event
	More              bool
	TypesLabel        string
	Frills            bool
	Notifications     []notificationRow
}

func (s *Site) logPage(o Options, cgi string, keep ...string) (logPage, sla.Period) {
	number := max(o.Int("archive", 0), 0)
	p := s.archive(number)
	d := logPage{Period: s.rangeText(p), Earlier: with(o, cgi, "archive", strconv.Itoa(number+1)), Frills: !o.Has("nofrills")}
	if number > 0 {
		d.Later = with(o, cgi, "archive", strconv.Itoa(number-1))
	}
	for _, name := range keep {
		if o.Has(name) {
			d.Hidden = append(d.Hidden, hidden{name, o.Get(name)})
		}
	}
	d.Hidden = append(d.Hidden, hidden{"archive", strconv.Itoa(number)})
	return d, p
}

// arrange sorts events, cuts those in excess and gives a title to each hour.
func (s *Site) arrange(o Options, d *logPage, events []event) {
	slices.SortStableFunc(events, func(a, b event) int { return b.at.Compare(a.at) })
	if len(events) > maxLogLines {
		events, d.More = events[:maxLogLines], true
	}
	if o.Has("oldestfirst") {
		slices.Reverse(events)
	}
	hour := ""
	for i := range events {
		e := &events[i]
		at := e.at.In(s.Now.Location())
		e.Time = s.stamp(at)
		if title := at.Format("January 2, 2006 15:00"); title != hour && !o.Has("notimebreaks") {
			e.Break, hour = title, title
		}
	}
	d.Events = events
}

// The bits of type for history.cgi.
const (
	historyServices = 1 << iota
	historyHosts
	historyWarning
	historyUnknown
	historyCritical
	historyServiceRecovery
	historyDown
	historyUnreachable
	historyHostRecovery
	historyAll = 0
)

func alertBit(e *domain.StateHistoryEntry) int {
	switch strings.ToUpper(e.State) {
	case "WARNING":
		return historyWarning | historyServices
	case "UNKNOWN":
		return historyUnknown | historyServices
	case "CRITICAL":
		return historyCritical | historyServices
	case "OK":
		return historyServiceRecovery | historyServices
	case "DOWN":
		return historyDown | historyHosts
	case "UNREACHABLE":
		return historyUnreachable | historyHosts
	default:
		return historyHostRecovery | historyHosts
	}
}

func alertIcon(state string) string {
	switch strings.ToUpper(state) {
	case "WARNING":
		return "warning.png"
	case "UNKNOWN":
		return "unknown.png"
	case "CRITICAL", "DOWN", "UNREACHABLE":
		return "critical.png"
	default:
		return "recovery.png"
	}
}

func (s *Site) downtimeEvents(ctx context.Context, target Target, p sla.Period) ([]event, error) {
	downtimes, err := s.History.Downtimes(ctx, target)
	if err != nil {
		return nil, err
	}
	var out []event
	for i := range downtimes {
		if text, at := nagfmt.DowntimeAlert(&downtimes[i]); text != "" && !at.Before(p.From) && !at.After(p.To) {
			out = append(out, event{at: at, Icon: "downtime.gif", Text: text})
		}
	}
	return out, nil
}

// target reads which object a page is about, and tells whether it is out of reach.
func (s *Site) target(o Options) (t Target, hidden bool) {
	host, service := o.Get("host"), o.Get("service")
	if host == "" || host == "all" {
		return Target{}, false
	}
	t = Target{Host: host, Service: service}
	if service != "" && service != "all" {
		return t, s.service(host, service) == nil
	}
	t.Service = ""
	return t, s.hosts[host] == nil && len(s.services[host]) == 0
}

// kind returns what a title begins with.
func (t Target) kind() string {
	switch {
	case t.Service != "":
		return "Service "
	case t.Host != "":
		return "Host "
	default:
		return ""
	}
}

func (t Target) name(everything string) string {
	switch {
	case t.Service != "":
		return "Service '" + t.Service + "' On Host '" + t.Host + "'"
	case t.Host != "":
		return "Host '" + t.Host + "'"
	default:
		return everything
	}
}

// AlertHistory renders history.cgi: the state changes, and the downtimes.
func (s *Site) AlertHistory(ctx context.Context, o Options) (*Page, error) {
	const title, class = "Alert History", "history"
	if s.History == nil {
		return nil, ErrNoHistory
	}
	target, out := s.target(o)
	if out {
		return s.Refused(o, class, title, "information for the object you requested")
	}
	d, p := s.logPage(o, "history.cgi", "host", "service", "nofrills")
	d.Subject = target.name("All Hosts and Services")
	stateType, kind := o.Int("statetype", 0), o.Int("type", historyAll)
	const soft, hard = 1, 2
	target.HardOnly = stateType == hard
	changes, more, err := s.History.LatestStateChanges(ctx, target, p, maxLogLines)
	if err != nil {
		return nil, err
	}
	d.More = more
	var events []event
	for i := range changes {
		e := &changes[i]
		if e.First || kind != historyAll && alertBit(e)&kind == 0 || stateType == soft && e.StateType == domain.StateHard {
			continue
		}
		events = append(events, event{at: e.OccurredAt, Icon: alertIcon(e.State), Text: nagfmt.StateAlert(e)})
	}
	if !o.Has("nodowntime") {
		downtimes, err := s.downtimeEvents(ctx, target, p)
		if err != nil {
			return nil, err
		}
		events = append(events, downtimes...)
	}
	s.arrange(o, &d, events)
	d.StateTypes = chosen(stateType, "All state types", soft, "Soft states", hard, "Hard states")
	d.TypesLabel = "History detail level:"
	if target.Service != "" {
		d.Types = chosen(kind, "All alerts", historyServices, "All service alerts")[1:]
	} else {
		d.Types = chosen(kind, "All alerts", historyServices, "All service alerts", historyHosts, "All host alerts")
	}
	d.Types = append(d.Types, chosen(kind, "", historyWarning, "Service warning", historyUnknown, "Service unknown",
		historyCritical, "Service critical", historyServiceRecovery, "Service recovery")[1:]...)
	if target.Service == "" {
		d.Types = append(d.Types, chosen(kind, "", historyDown, "Host down", historyUnreachable, "Host unreachable", historyHostRecovery, "Host recovery")[1:]...)
	}
	d.Boxes = []input{
		box("Hide Flapping Alerts", "noflapping", o.Has("noflapping")), box("Hide Downtime Alerts", "nodowntime", o.Has("nodowntime")),
		box("Hide Process Messages", "nosystem", o.Has("nosystem")), box("Older Entries First", "oldestfirst", o.Has("oldestfirst")),
	}
	return s.page("log", o, frame{Class: class, Title: target.kind() + title, Links: s.logLinks(target, "history.cgi"), Data: d})
}

// chosen makes a list out of numbers and their names, after what stands for 0.
func chosen(selected int, zero string, pairs ...any) []choice {
	out := []choice{{"0", zero, selected == 0}}
	for i := 0; i+1 < len(pairs); i += 2 {
		value, isNumber := pairs[i].(int)
		text, isText := pairs[i+1].(string)
		if isNumber && isText {
			out = append(out, choice{strconv.Itoa(value), text, value == selected})
		}
	}
	return out
}

func (s *Site) logLinks(target Target, except string) []link {
	what, params := "For All Hosts", []string{"host", "all"}
	if target.Host != "" {
		what, params = "For This Host", target.params()
		if target.Service != "" {
			what = "For This Service"
		}
	}
	var out []link
	if target.Service != "" { // the same page about its host
		out = append(out, link{to(except, "host", target.Host), "View " + map[string]string{"history.cgi": "History", "notifications.cgi": "Notifications"}[except] + " For This Host"})
	}
	for _, page := range [][2]string{
		{"status.cgi", "Status Detail"}, {"history.cgi", "History"}, {"notifications.cgi", "Notifications"}, {"trends.cgi", "Trends"},
	} {
		if page[0] == except || page[0] == "trends.cgi" && target.Host == "" {
			continue
		}
		out = append(out, link{to(page[0], params...), "View " + page[1] + " " + what})
	}
	return out
}

// The bits of type for notifications.cgi.
const (
	notifiedServices = 1 << iota
	notifiedHosts
	notifiedWarning
	notifiedUnknown
	notifiedCritical
	notifiedServiceRecovery
	notifiedDown
	notifiedUnreachable
	notifiedHostRecovery
	notifiedServiceAck
	notifiedHostAck
	notifiedServiceFlap
	notifiedHostFlap
	notifiedServiceCustom
	notifiedHostCustom
	notifiedServiceDowntime
	notifiedHostDowntime
)

type notificationRow struct {
	Host, HostURL, Service, ServiceURL string
	Type, Class, Time                  string
	Contact, ContactURL                string
	Command, CommandURL                string
	Information                        string
}

// notified returns the bits of a notification, and how the page names it.
func notified(n *domain.NotificationLogEntry) (bits int, class, text string) {
	isService := n.ObjectType == domain.ObjectService
	pick := func(service, host int) int {
		if isService {
			return service | notifiedServices
		}
		return host | notifiedHosts
	}
	state := strings.ToUpper(n.State)
	switch n.NotificationType {
	case domain.NotificationAcknowledgement:
		return pick(notifiedServiceAck, notifiedHostAck), "ACKNOWLEDGEMENT", "ACKNOWLEDGEMENT (" + state + ")"
	case domain.NotificationCustom:
		return pick(notifiedServiceCustom, notifiedHostCustom), "CUSTOM", "CUSTOM (" + state + ")"
	case domain.NotificationProblem, domain.NotificationRecovery, "":
	default:
		kind := strings.ReplaceAll(strings.ToUpper(n.NotificationType), "_", "")
		if strings.HasPrefix(kind, "FLAPPING") {
			return pick(notifiedServiceFlap, notifiedHostFlap), kind, kind + " (" + state + ")"
		}
		return pick(notifiedServiceDowntime, notifiedHostDowntime), "DOWNTIME", kind + " (" + state + ")"
	}
	switch state {
	case "WARNING":
		return notifiedWarning | notifiedServices, state, state
	case "UNKNOWN":
		return notifiedUnknown | notifiedServices, state, state
	case "CRITICAL":
		return notifiedCritical | notifiedServices, state, state
	case "OK":
		return notifiedServiceRecovery | notifiedServices, state, state
	case "DOWN":
		return notifiedDown | notifiedHosts, "HOSTDOWN", "HOST DOWN"
	case "UNREACHABLE":
		return notifiedUnreachable | notifiedHosts, "HOSTUNREACHABLE", "HOST UNREACHABLE"
	default:
		return notifiedHostRecovery | notifiedHosts, "HOSTUP", "HOST UP"
	}
}

// Notifications renders notifications.cgi.
func (s *Site) Notifications(ctx context.Context, o Options) (*Page, error) {
	const title, class = "Alert Notifications", "notifications"
	if s.History == nil {
		return nil, ErrNoHistory
	}
	target, out := s.target(o)
	if out {
		return s.Refused(o, class, title, "information for the object you requested")
	}
	d, p := s.logPage(o, "notifications.cgi", "host", "service", "contact")
	contact, everything := o.Get("contact"), "All Hosts and Services"
	heading := cmp.Or(target.kind(), "Alert ") + "Notifications"
	switch {
	case contact == "all":
		contact, everything, heading = "", "All Contacts", "Contact Notifications"
	case contact != "":
		everything, heading = "Contact '"+contact+"'", "Contact Notifications"
	}
	d.Subject = target.name(everything)
	kind := o.Int("type", 0)
	rows, more, err := s.History.Notifications(ctx, target, p, maxLogLines)
	if err != nil {
		return nil, err
	}
	d.More = more
	if o.Has("oldestfirst") {
		slices.Reverse(rows)
	}
	for i := range rows {
		n := &rows[i]
		bits, class, text := notified(n)
		if n.NotificationType == domain.NotificationEventHandler || contact != "" && n.ContactName != contact || kind != 0 && bits&kind == 0 {
			continue
		}
		r := notificationRow{
			Host: n.HostName, HostURL: to("extinfo.cgi", "type", "1", "host", n.HostName), Service: "N/A",
			Type: text, Class: "notifications" + class, Time: s.stamp(n.OccurredAt),
			Contact: n.ContactName, ContactURL: to("config.cgi", "type", "contacts", "expand", n.ContactName),
			Command: n.CommandName, CommandURL: to("config.cgi", "type", "commands", "expand", n.CommandName),
			Information: cmp.Or(n.PluginOutput, n.Output),
		}
		if n.ServiceDesc != "" {
			r.Service, r.ServiceURL = n.ServiceDesc, to("extinfo.cgi", "type", "2", "host", n.HostName, "service", n.ServiceDesc)
		}
		d.Notifications = append(d.Notifications, r)
	}
	d.TypesLabel = "Notification detail level:"
	d.Types = chosen(kind, "All notifications", notifiedServices, "All service notifications", notifiedHosts, "All host notifications",
		notifiedServiceCustom, "Service custom", notifiedServiceAck, "Service acknowledgements", notifiedWarning, "Service warning",
		notifiedUnknown, "Service unknown", notifiedCritical, "Service critical", notifiedServiceRecovery, "Service recovery",
		notifiedServiceFlap, "Service flapping", notifiedServiceDowntime, "Service downtime", notifiedHostCustom, "Host custom",
		notifiedHostAck, "Host acknowledgements", notifiedDown, "Host down", notifiedUnreachable, "Host unreachable",
		notifiedHostRecovery, "Host recovery", notifiedHostFlap, "Host flapping", notifiedHostDowntime, "Host downtime")
	d.Boxes = []input{box("Older Entries First", "oldestfirst", o.Has("oldestfirst"))}
	return s.page("notifications", o, frame{Class: class, Title: heading, Links: s.logLinks(target, "notifications.cgi"), Data: d})
}

// ShowLog renders showlog.cgi: all that the log of Nagios would hold.
func (s *Site) ShowLog(ctx context.Context, o Options) (*Page, error) {
	const title, class = "Current Event Log", "showlog"
	if !s.Rights.SystemInformation {
		return s.Refused(o, class, title, "the log file")
	}
	if s.History == nil {
		return nil, ErrNoHistory
	}
	d, p := s.logPage(o, "showlog.cgi", "nofrills")
	changes, more, err := s.History.LatestStateChanges(ctx, Target{}, p, maxLogLines)
	if err != nil {
		return nil, err
	}
	d.More = more
	notifications, more, err := s.History.Notifications(ctx, Target{}, p, maxLogLines)
	if err != nil {
		return nil, err
	}
	d.More = d.More || more
	commands, more, err := s.History.Commands(ctx, p, maxLogLines)
	if err != nil {
		return nil, err
	}
	d.More = d.More || more
	events, err := s.downtimeEvents(ctx, Target{}, p)
	if err != nil {
		return nil, err
	}
	for i := range changes {
		if e := &changes[i]; !e.First {
			events = append(events, event{at: e.OccurredAt, Icon: alertIcon(e.State), Text: nagfmt.StateAlert(e)})
		}
	}
	for i := range notifications {
		n := &notifications[i]
		switch {
		case n.NotificationType != domain.NotificationEventHandler:
			events = append(events, event{at: n.OccurredAt, Icon: "notify.gif", Text: nagfmt.Notification(n)})
		case n.ObjectType == domain.ObjectHost:
			events = append(events, event{at: n.OccurredAt, Icon: "hostevent.gif", Text: nagfmt.EventHandler(n)})
		default:
			events = append(events, event{at: n.OccurredAt, Icon: "serviceevent.gif", Text: nagfmt.EventHandler(n)})
		}
	}
	for i := range commands {
		events = append(events, event{at: commands[i].OccurredAt, Icon: "command.png", Text: "EXTERNAL COMMAND: " + commands[i].Line})
	}
	if !s.Started.IsZero() && !s.Started.Before(p.From) && !s.Started.After(p.To) {
		events = append(events, event{at: s.Started, Icon: "start.gif", Text: "shinken-go " + s.Version + " starting..."})
	}
	s.arrange(o, &d, events)
	d.Boxes = []input{box("Older Entries First", "oldestfirst", o.Has("oldestfirst"))}
	return s.page("log", o, frame{Class: class, Title: title, Data: d})
}
