// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
)

const availTitle = "Availability Report"

var (
	reportedHostStates    = []string{"UP", "DOWN", "UNREACHABLE"}
	reportedServiceStates = []string{"OK", "WARNING", "UNKNOWN", "CRITICAL"}
)

// availTable gives the share of the time that objects spent in each state.
type availTable struct {
	Title   string
	Service bool // there is a column for services
	Host    bool // there is a column for hosts
	Columns []string
	Rows    []availRow
}

type availRow struct {
	Host, HostURL, Service, ServiceURL string
	States                             []availShare
	Undetermined                       string
}

type availShare struct{ Class, Text string }

// availLine is a line of the breakdown of a single object.
type availLine struct {
	State, Class, Reason, Time string
	OfTotal, OfKnown           string
	Total                      bool
}

type logLine struct {
	Start, End, Duration, Class, Type, Information string
}

type availPage struct {
	Subject    string
	Range      rangeText
	Update     availUpdate
	Seconds    float64
	Breakdown  []availLine
	Kind       string
	Tables     []availTable
	Log        []logLine
	ShowLog    bool
	TrendsURL  string
	LogURL     string
	FullLogURL string
	Only       string // the time period that the report is limited to
}

type availUpdate struct {
	Hidden                      []hidden
	Hosts, Services, Period     []choice
	Options                     []input
	AskHosts, AskServices, Show bool
}

func share(part, whole float64) string {
	const percent = 100
	if whole <= 0 {
		return "0.000%"
	}
	return fmt.Sprintf("%.3f%%", min(part/whole, 1)*percent)
}

func seconds(v float64) string { return shortSpan(time.Duration(v+0.5) * time.Second) }

// inState returns the time spent in a state, in downtime and out of it.
func inState(a *sla.Availability, state string, downtimes bool) (scheduled, unscheduled float64) {
	scheduled, unscheduled = a.PlannedSeconds[state], a.StateSeconds[state]
	if !downtimes {
		return 0, scheduled + unscheduled
	}
	return scheduled, unscheduled
}

// Avail renders avail.cgi.
func (s *Site) Avail(ctx context.Context, o Options) (*Page, error) {
	if host, service, chosen := strings.Cut(o.Get("service"), ";"); chosen && o.Get("host") == "" { // from the form
		o = o.changed("host", host, "service", service)
	}
	host, service, hostGroup, serviceGroup := o.Get("host"), o.Get("service"), o.Get("hostgroup"), o.Get("servicegroup")
	if host == "" && service == "" && hostGroup == "" && serviceGroup == "" || o.Has("get_date_parts") {
		return s.availForm(o)
	}
	if s.History == nil {
		return nil, ErrNoHistory
	}
	p, err := s.period(o)
	if err != nil {
		return s.message(o, "avail", availTitle, err.Error(), "")
	}
	started := time.Now()
	target := Target{}
	if host != "" && host != "all" && hostGroup == "" && serviceGroup == "" {
		target.Host = host
		if service != "" && service != "all" {
			target.Service = service
		}
		if target.Service == "" && s.hosts[host] == nil || target.Service != "" && s.service(host, service) == nil {
			return s.Refused(o, "avail", availTitle, "information for the object you requested")
		}
	}
	d := availPage{Range: s.rangeText(p), Kind: "Host"}
	assume := assumptions(o)
	includeSoft := o.Yes("includesoftstates", false)
	measured, err := s.History.Availability(ctx, target, p, includeSoft, func(m *sla.Meter) {
		m.Assume(domain.ObjectHost, assume.host)
		m.Assume(domain.ObjectService, assume.service)
		if only := o.Get("rpttimeperiod"); only != "" && only != "None" {
			d.Only = only
			m.Within(s.parts(only, p))
		}
	})
	if err != nil {
		return nil, err
	}
	hosts, services := make(map[string]*sla.Availability), make(map[domain.ServiceKey]*sla.Availability)
	for i := range measured {
		if a := &measured[i]; a.ObjectType == domain.ObjectHost {
			hosts[a.HostName] = a
		} else {
			services[domain.ServiceKey{HostName: a.HostName, Description: a.ServiceDesc}] = a
		}
	}
	r := availReport{site: s, o: o, hosts: hosts, services: services, downtimes: o.Yes("showscheduleddowntime", true)}
	switch {
	case hostGroup != "":
		d.Subject = named("Hostgroup", hostGroup)
		for _, g := range s.hostGroups() {
			if hostGroup == "all" || g.Name == hostGroup {
				d.Tables = append(d.Tables, r.hostTable("Hostgroup '"+g.Name+"' Host State Breakdowns:", s.members(&g)))
			}
		}
	case serviceGroup != "":
		d.Subject = named("Servicegroup", serviceGroup)
		for _, g := range s.serviceGroups() {
			if serviceGroup == "all" || g.Name == serviceGroup {
				members := s.serviceMembers(&g)
				d.Tables = append(d.Tables, r.hostTable("Servicegroup '"+g.Name+"' Host State Breakdowns:", s.hostsOf(members)),
					r.serviceTable("Servicegroup '"+g.Name+"' Service State Breakdowns:", members, true))
			}
		}
	case service == "all" && (host == "" || host == "all" || host == "null"):
		d.Subject = "All Services"
		all := make([]*domain.ServiceStatus, len(s.State.Services))
		for i := range s.State.Services {
			all[i] = &s.State.Services[i]
		}
		d.Tables = append(d.Tables, r.serviceTable("Service State Breakdowns:", all, true))
	case target.Service != "":
		d.Kind, d.Subject = "Service", "Service '"+service+"' On Host '"+host+"'"
		d.Breakdown = r.breakdown(services[domain.ServiceKey{HostName: host, Description: service}], reportedServiceStates, "service")
	case host == "all":
		d.Subject = "All Hosts"
		all := make([]*domain.HostStatus, len(s.State.Hosts))
		for i := range s.State.Hosts {
			all[i] = &s.State.Hosts[i]
		}
		d.Tables = append(d.Tables, r.hostTable("Host State Breakdowns:", all))
	case target.Host != "":
		d.Subject = "Host '" + host + "'"
		d.Breakdown = r.breakdown(hosts[host], reportedHostStates, "host")
		d.Tables = append(d.Tables, r.serviceTable("State Breakdowns For Host Services:", s.services[host], false))
	default:
		return s.Refused(o, "avail", availTitle, "information for the object you requested")
	}
	if o.Has("csvoutput") {
		return r.csv(target, hostGroup, serviceGroup, service), nil
	}
	if target.Host != "" {
		d.ShowLog = o.Has("show_log_entries") || o.Has("full_log_entries")
		if d.ShowLog {
			if d.Log, err = s.availLog(ctx, target, p, includeSoft); err != nil {
				return nil, err
			}
		}
		d.LogURL = with(o, "avail.cgi", "show_log_entries", "")
		d.TrendsURL = to("trends.cgi", append(target.params(), "t1", unixText(p.From), "t2", unixText(p.To),
			"includesoftstates", o.Get("includesoftstates"), "initialassumedhoststate", o.Get("initialassumedhoststate"),
			"initialassumedservicestate", o.Get("initialassumedservicestate"))...)
	}
	d.Update = s.availUpdate(o, p, target)
	d.Seconds = time.Since(started).Seconds()
	links := s.reportLinks("avail.cgi", target, p)
	title := "Host "
	switch {
	case hostGroup != "":
		title = "Hostgroup "
	case serviceGroup != "":
		title = "Servicegroup "
	case service != "":
		title = "Service "
	}
	if target.Host != "" {
		all := []string{"host", "all"}
		if target.Service != "" {
			all = []string{"service", "all"}
		}
		all = append(all, "t1", unixText(p.From), "t2", unixText(p.To))
		links = append([]link{{to("avail.cgi", all...), "View " + availTitle + " For All " + title[:len(title)-1] + "s"}}, links...)
	}
	return s.page("avail", o, frame{Class: "avail", Title: title + availTitle, Links: links, Data: d})
}

func unixText(t time.Time) string { return fmt.Sprint(t.Unix()) }

func named(kind, name string) string {
	if name == "all" {
		return "All " + kind + "s"
	}
	return kind + " '" + name + "'"
}

func (t Target) params() []string {
	if t.Service != "" {
		return []string{"host", t.Host, "service", t.Service}
	}
	return []string{"host", t.Host}
}

// reportLinks leads from a report about an object to the others about it, and from that about a
// service to the same about its host.
func (s *Site) reportLinks(cgi string, target Target, p sla.Period) []link {
	if target.Host == "" {
		return nil
	}
	what := "Host"
	period := []string{"t1", unixText(p.From), "t2", unixText(p.To)}
	var out []link
	if target.Service != "" {
		what = "Service"
	}
	for _, report := range [][2]string{{"avail.cgi", availTitle}, {"trends.cgi", trendsTitle}, {"histogram.cgi", histogramTitle}} {
		of, own := what, target
		if report[0] == cgi {
			if target.Service == "" {
				continue
			}
			of, own = "Host", Target{Host: target.Host}
		}
		pairs := append(own.params(), period...)
		if report[0] == "avail.cgi" {
			pairs = append(pairs, "show_log_entries", "")
		}
		out = append(out, link{to(report[0], pairs...), "View " + report[1] + " For This " + of})
	}
	return append(out,
		link{to("status.cgi", "host", target.Host), "View Status Detail For This Host"},
		link{to("history.cgi", target.params()...), "View Alert History For This " + what},
		link{to("notifications.cgi", target.params()...), "View Notifications For This " + what})
}

func (s *Site) availUpdate(o Options, p sla.Period, target Target) availUpdate {
	u := availUpdate{
		Show: true, AskHosts: target.Service == "" && o.Get("service") != "all", AskServices: true,
		Hosts: assumedChoices(o, true), Services: assumedChoices(o, false),
		Period: append([]choice{{Text: "[ Current time range ]"}}, standardPeriods...),
	}
	shown := o.without()
	for _, part := range []string{"mon", "day", "year", "hour", "min", "sec"} {
		delete(shown, "s"+part)
		delete(shown, "e"+part)
	}
	shown["t1"], shown["t2"] = []string{unixText(p.From)}, []string{unixText(p.To)}
	u.Options = []input{
		yesNo("Assume initial states:", "assumeinitialstates", o.Yes("assumeinitialstates", true)),
		yesNo("Include soft states:", "includesoftstates", o.Yes("includesoftstates", false)),
	}
	u.Hidden = remember(shown, "timeperiod", "initialassumedhoststate", "initialassumedservicestate", "assumeinitialstates", "includesoftstates")
	return u
}

// availReport makes the tables of a report.
type availReport struct {
	site      *Site
	o         Options
	hosts     map[string]*sla.Availability
	services  map[domain.ServiceKey]*sla.Availability
	downtimes bool
}

// link leads to the same report for a single object.
func (r *availReport) link(pairs ...string) string {
	o := Options{}
	for name, values := range r.o {
		switch name {
		case "host", "service", "hostgroup", "servicegroup", "csvoutput":
		default:
			o[name] = values
		}
	}
	return with(o, "avail.cgi", append(pairs, "show_log_entries", "")...)
}

func (r *availReport) shares(a *sla.Availability, states []string, class string, sums map[string]float64) (cells []availShare, undetermined string) {
	known := a.TotalSeconds - a.IndeterminateSecs
	for _, state := range states {
		scheduled, unscheduled := inState(a, state, r.downtimes)
		spent := scheduled + unscheduled
		sums[state] += spent
		cells = append(cells, availShare{class + state, share(spent, a.TotalSeconds) + " (" + share(spent, known) + ")"})
	}
	sums["total"] += a.TotalSeconds
	sums["unknown"] += a.IndeterminateSecs
	return cells, share(a.IndeterminateSecs, a.TotalSeconds)
}

func (r *availReport) average(t *availTable, states []string, class string, sums map[string]float64) {
	if len(t.Rows) == 0 {
		return
	}
	row := availRow{Undetermined: share(sums["unknown"], sums["total"])}
	if t.Host {
		row.Host = "Average"
	} else {
		row.Service = "Average"
	}
	for _, state := range states {
		row.States = append(row.States, availShare{class + state, share(sums[state], sums["total"]) + " (" + share(sums[state], sums["total"]-sums["unknown"]) + ")"})
	}
	t.Rows = append(t.Rows, row)
}

func (r *availReport) hostTable(title string, hosts []*domain.HostStatus) availTable {
	t := availTable{Title: title, Host: true, Columns: []string{"Up", "Down", "Unreachable"}}
	sums := make(map[string]float64)
	for _, h := range hosts {
		a := r.hosts[h.Name]
		if a == nil {
			continue
		}
		row := availRow{Host: h.Name, HostURL: r.link("host", h.Name)}
		row.States, row.Undetermined = r.shares(a, reportedHostStates, "host", sums)
		t.Rows = append(t.Rows, row)
	}
	r.average(&t, reportedHostStates, "host", sums)
	return t
}

func (r *availReport) serviceTable(title string, services []*domain.ServiceStatus, withHosts bool) availTable {
	t := availTable{Title: title, Host: withHosts, Service: true, Columns: []string{"OK", "Warning", "Unknown", "Critical"}}
	sums := make(map[string]float64)
	previous := ""
	for _, svc := range services {
		a := r.services[svc.Key()]
		if a == nil {
			continue
		}
		row := availRow{Service: svc.Description, ServiceURL: r.link("host", svc.HostName, "service", svc.Description)}
		if withHosts && svc.HostName != previous {
			row.Host, row.HostURL, previous = svc.HostName, r.link("host", svc.HostName), svc.HostName
		}
		row.States, row.Undetermined = r.shares(a, reportedServiceStates, "service", sums)
		t.Rows = append(t.Rows, row)
	}
	r.average(&t, reportedServiceStates, "service", sums)
	return t
}

func (r *availReport) breakdown(a *sla.Availability, states []string, class string) []availLine {
	if a == nil {
		return nil
	}
	known := a.TotalSeconds - a.IndeterminateSecs
	line := func(state, reason string, spent float64, total bool) availLine {
		return availLine{State: state, Class: class + state, Reason: reason, Time: seconds(spent), OfTotal: share(spent, a.TotalSeconds), OfKnown: share(spent, known), Total: total}
	}
	var out []availLine
	for _, state := range states {
		scheduled, unscheduled := inState(a, state, r.downtimes)
		out = append(out, line(state, "Unscheduled", unscheduled, false), line("", "Scheduled", scheduled, false), line(state, "Total", scheduled+unscheduled, true))
	}
	undetermined := func(state, reason string, spent float64) availLine {
		return availLine{State: state, Reason: reason, Time: seconds(spent), OfTotal: share(spent, a.TotalSeconds)}
	}
	return append(out, undetermined("Undetermined", "Nagios Not Running", 0), undetermined("", "Insufficient Data", a.IndeterminateSecs),
		undetermined("", "Total", a.IndeterminateSecs), availLine{State: "All", Reason: "Total", Time: seconds(a.TotalSeconds), OfTotal: share(1, 1), OfKnown: share(1, 1)})
}

// availLog lists the states that an object went through, and its downtimes.
func (s *Site) availLog(ctx context.Context, target Target, p sla.Period, includeSoft bool) ([]logLine, error) {
	const longest = 5000
	segments, err := s.timeline(ctx, target, p, includeSoft, "")
	if err != nil {
		return nil, err
	}
	class, kind := "host", "HOST"
	if target.Service != "" {
		class, kind = "service", "SERVICE"
	}
	var out []logLine
	for i := range segments {
		g := &segments[i]
		if g.State == "" {
			continue
		}
		stateType := "HARD"
		if g.Soft {
			stateType = "SOFT"
		}
		out = append(out, logLine{
			Start: s.stamp(g.From), End: s.stamp(g.To), Duration: shortSpan(g.To.Sub(g.From)), Class: class + g.State,
			Type: kind + " " + g.State + " (" + stateType + ")", Information: g.Output,
		})
	}
	downtimes, err := s.History.Downtimes(ctx, target)
	if err != nil {
		return nil, err
	}
	for i := range downtimes {
		d := &downtimes[i]
		from, to, ok := sla.InEffect(d, p)
		if !ok || d.HostName != target.Host || d.ServiceDesc != target.Service {
			continue
		}
		out = append(out, logLine{
			Start: s.stamp(from), End: s.stamp(to), Duration: shortSpan(to.Sub(from)), Class: "INDETERMINATE",
			Type: kind + " DOWNTIME", Information: d.Comment,
		})
	}
	return out[max(len(out)-longest, 0):], nil
}

// csv answers with a file for spreadsheets, whose columns are those of Nagios.
func (r *availReport) csv(target Target, hostGroup, serviceGroup, service string) *Page {
	ofServices := target.Service != "" || service == "all" || serviceGroup != ""
	states, header := reportedHostStates, []string{"HOST_NAME"}
	if ofServices {
		states, header = reportedServiceStates, []string{"HOST_NAME", "SERVICE_DESCRIPTION"}
	}
	for _, state := range states {
		for _, kind := range []string{state + "_SCHEDULED", state + "_UNSCHEDULED"} {
			header = append(header, "TIME_"+kind, "PERCENT_TIME_"+kind, "PERCENT_KNOWN_TIME_"+kind)
		}
		header = append(header, "TOTAL_TIME_"+state, "PERCENT_TOTAL_TIME_"+state, "PERCENT_KNOWN_TIME_"+state)
	}
	header = append(header, "TIME_UNDETERMINED_NOT_RUNNING", "PERCENT_TIME_UNDETERMINED_NOT_RUNNING", "TIME_UNDETERMINED_NO_DATA",
		"PERCENT_TIME_UNDETERMINED_NO_DATA", "TOTAL_TIME_UNDETERMINED", "PERCENT_TOTAL_TIME_UNDETERMINED")
	var body bytes.Buffer
	body.WriteString(strings.Join(header, ", ") + "\n")
	write := func(a *sla.Availability) {
		record := []string{spreadsheet(a.HostName)}
		if ofServices {
			record = append(record, spreadsheet(a.ServiceDesc))
		}
		known := a.TotalSeconds - a.IndeterminateSecs
		for _, state := range states {
			scheduled, unscheduled := inState(a, state, r.downtimes)
			for _, spent := range []float64{scheduled, unscheduled, scheduled + unscheduled} {
				record = append(record, fmt.Sprintf("%.0f", spent), share(spent, a.TotalSeconds), share(spent, known))
			}
		}
		none := share(a.IndeterminateSecs, a.TotalSeconds)
		record = append(record, "0", share(0, 1), fmt.Sprintf("%.0f", a.IndeterminateSecs), none, fmt.Sprintf("%.0f", a.IndeterminateSecs), none)
		body.WriteString(strings.Join(record, ", ") + "\n")
	}
	var chosen []*sla.Availability
	switch {
	case hostGroup != "":
		for _, g := range r.site.hostGroups() {
			if hostGroup == "all" || g.Name == hostGroup {
				for _, h := range r.site.members(&g) {
					chosen = append(chosen, r.hosts[h.Name])
				}
			}
		}
	case serviceGroup != "":
		for _, g := range r.site.serviceGroups() {
			if serviceGroup == "all" || g.Name == serviceGroup {
				for _, svc := range r.site.serviceMembers(&g) {
					chosen = append(chosen, r.services[svc.Key()])
				}
			}
		}
	case ofServices:
		for i := range r.site.State.Services {
			chosen = append(chosen, r.services[r.site.State.Services[i].Key()])
		}
	default:
		for i := range r.site.State.Hosts {
			chosen = append(chosen, r.hosts[r.site.State.Hosts[i].Name])
		}
	}
	for _, a := range chosen {
		if a == nil || target.Service != "" && a.ServiceDesc != target.Service {
			continue
		}
		write(a)
	}
	return &Page{ContentType: "text/csv; charset=utf-8", FileName: "avail.csv", Body: body.Bytes()}
}

// spreadsheet quotes a name, and keeps it from being taken for a formula.
func spreadsheet(name string) string {
	if name != "" && strings.ContainsRune("=+-@\t\r", rune(name[0])) {
		name = "'" + name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// reportForm asks what a report is about.
type reportForm struct {
	CGI, Step       string
	Name, Label     string // of the list of objects
	Objects         []choice
	Types           []choice
	Hidden          []hidden
	Period          periodForm
	Hosts, Services []choice
	TimePeriods     []choice
	Kind            string
	CSV             bool
	Next            bool // another step follows
	Options         []input
}

func (s *Site) availForm(o Options) (*Page, error) {
	f := reportForm{CGI: "avail.cgi", Step: "Step 1: Select Report Type"}
	kind := o.Get("report_type")
	switch {
	case o.Get("hostgroup") != "":
		kind = "hostgroups"
	case o.Get("servicegroup") != "":
		kind = "servicegroups"
	case o.Get("service") != "":
		kind = "services"
	case o.Get("host") != "":
		kind = "hosts"
	}
	if kind == "" {
		f.Types = []choice{{"hostgroups", "Hostgroup(s)", false}, {"hosts", "Host(s)", false}, {"servicegroups", "Servicegroup(s)", false}, {"services", "Service(s)", false}}
		return s.page("reportform", o, frame{Class: "avail", Title: availTitle, Data: f})
	}
	f.Step, f.Kind, f.CSV = "Step 2: Select "+capitalized(kind[:len(kind)-1])+" and Report Options", kind, true
	s.chooseObject(&f, o, kind)
	f.Period = s.periodForm("last7days")
	f.Hosts, f.Services = assumedChoices(o, true), assumedChoices(o, false)
	f.TimePeriods = []choice{{Value: "None", Text: "None"}}
	for _, p := range s.State.Catalog.TimePeriods() {
		f.TimePeriods = append(f.TimePeriods, choice{Value: p.Name, Text: p.Name})
	}
	f.Options = []input{
		yesNo("Assume Initial States:", "assumeinitialstates", true), yesNo("Assume State Retention:", "assumestateretention", true),
		yesNo("Assume States During Program Downtime:", "assumestatesduringnotrunning", true), yesNo("Include Soft States:", "includesoftstates", false),
	}
	return s.page("reportform", o, frame{Class: "avail", Title: availTitle, Data: f})
}

func yesNo(label, name string, byDefault bool) input {
	return input{Label: label, Name: name, Choices: []choice{{"yes", "Yes", byDefault}, {"no", "No", !byDefault}}}
}

// chooseObject lists the objects that a report can be about.
func (s *Site) chooseObject(f *reportForm, o Options, kind string) {
	add := func(value, text string) {
		f.Objects = append(f.Objects, choice{Value: value, Text: text, Selected: value == o.Get(f.Name)})
	}
	switch kind {
	case "hostgroups":
		f.Name, f.Label = "hostgroup", "Hostgroup(s):"
		add("all", "** ALL HOSTGROUPS **")
		for _, g := range s.hostGroups() {
			add(g.Name, g.Name)
		}
	case "servicegroups":
		f.Name, f.Label = "servicegroup", "Servicegroup(s):"
		add("all", "** ALL SERVICEGROUPS **")
		for _, g := range s.serviceGroups() {
			add(g.Name, g.Name)
		}
	case "services":
		if host := o.Get("host"); host != "" && s.hosts[host] != nil {
			f.Name, f.Label = "service", "Service(s):"
			f.Hidden = append(f.Hidden, hidden{"host", host})
			for _, svc := range s.services[host] {
				add(svc.Description, svc.Description)
			}
			return
		}
		f.Name, f.Label = "service", "Service(s):"
		add("all", "** ALL SERVICES **")
		const most = 10_000 // beyond that, a list helps nobody
		for i := range s.State.Services[:min(len(s.State.Services), most)] {
			svc := &s.State.Services[i]
			add(svc.HostName+";"+svc.Description, svc.HostName+";"+svc.Description)
		}
	default:
		f.Name, f.Label = "host", "Host(s):"
		add("all", "** ALL HOSTS **")
		for i := range s.State.Hosts {
			add(s.State.Hosts[i].Name, s.State.Hosts[i].Name)
		}
	}
	slices.SortStableFunc(f.Objects[1:], func(a, b choice) int { return cmp.Compare(a.Text, b.Text) })
}
