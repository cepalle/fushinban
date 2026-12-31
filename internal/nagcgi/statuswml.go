// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"bytes"
	"cmp"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// wmlPage is a deck for the phones that statuswml.cgi was made for.
type wmlPage struct {
	Site        *Site
	Title, Text string
	// Toggle leads from the title to the same objects in another style.
	Toggle              *wmlLink
	Hosts, Services     []wmlTotal
	Groups              []wmlGroup
	HostRows, Rows      []wmlRow
	Properties          [][2]string
	Links               []wmlLink
	Commands            []wmlLink
	Acknowledge         *wmlLink
	Author              string
	CommandsTitle       string
	Running, Notifs, On bool
}

type wmlTotal struct {
	Count int
	State string
}

type wmlRow struct {
	State, Name string
	Link        wmlLink
}

type wmlGroup struct {
	Alias, Hosts, Services string
	Link                   wmlLink
	Rows                   []wmlRow
}

// wmlLink posts its fields to a CGI.
type wmlLink struct {
	Text, CGI string
	Fields    []hidden
}

func wmlTo(text, cgi string, pairs ...string) wmlLink {
	l := wmlLink{Text: text, CGI: cgi}
	for i := 0; i+1 < len(pairs); i += 2 {
		l.Fields = append(l.Fields, hidden{pairs[i], pairs[i+1]})
	}
	return l
}

func wmlOrder(text, command string, about ...string) wmlLink {
	return wmlTo(text, "cmd.cgi", append(about, "cmd_typ", strconv.Itoa(commandNumbers[command]), "cmd_mod", "2", "content", "wml")...)
}

var wmlShort = map[string]string{
	"DOWN": "DWN", "UNREACHABLE": "UNR", "PENDING": "PND", "WARNING": "WRN", "UNKNOWN": "UNK", "CRITICAL": "CRI",
}

func wmlState(state string) string { return cmp.Or(wmlShort[state], state) }

func (s *Site) wml(name string, p wmlPage) (*Page, error) {
	const limit = 32 // characters of a title
	p.Site, p.Author = s, s.User
	if title := []rune(p.Title); len(title) > limit {
		p.Title = string(title[:limit])
	}
	body, err := execute(name, p)
	if err != nil {
		return nil, err
	}
	const declaration = "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n" // which a template of HTML would escape
	return &Page{ContentType: "text/vnd.wap.wml; charset=utf-8", Body: append([]byte(declaration), bytes.TrimLeft(body, "\n")...)}, nil
}

// StatusWML renders statuswml.cgi.
func (s *Site) StatusWML(o Options) (*Page, error) {
	host, group, service := o.Get("host"), o.Get("hostgroup"), o.Get("service")
	style := o.Get("style")
	if o.Has("ping") || o.Has("traceroute") {
		return s.wml("wmlresult", wmlPage{Title: "Not available", Text: "The pages do not run programs on the server."})
	}
	switch style {
	case "quickstats":
		return s.wmlStats()
	case "processinfo":
		return s.wmlProcess()
	case "aprobs", "uprobs":
		return s.wmlProblems(style == "uprobs")
	case "servicedetail":
		return s.wmlServices(host)
	case "summary", "overview":
		return s.wmlGroups(cmp.Or(group, "all"), style == "overview")
	}
	switch {
	case host != "" && service != "":
		return s.wmlService(host, service)
	case host != "":
		return s.wmlHost(host)
	case group != "":
		return s.wmlGroups(group, true)
	}
	return s.wml("wmlindex", wmlPage{Title: "Nagios WAP Interface", Links: []wmlLink{
		wmlTo("Quick Stats", "statuswml.cgi", "style", "quickstats"),
		wmlTo("Status Summary", "statuswml.cgi", "hostgroup", "all", "style", "summary"),
		wmlTo("Status Overview", "statuswml.cgi", "hostgroup", "all", "style", "overview"),
		wmlTo("All Problems", "statuswml.cgi", "style", "aprobs"),
		wmlTo("Unhandled Problems", "statuswml.cgi", "style", "uprobs"),
		wmlTo("Process Info", "statuswml.cgi", "style", "processinfo"),
	}})
}

func (s *Site) wmlHidden() (*Page, error) {
	return s.wml("wmlresult", wmlPage{Title: "Not found", Text: "It does not exist, or you do not have permission to see it."})
}

// wmlCounts counts hosts, whose list may be nil, or services by state.
func wmlCounts(states []string, state func(func(string))) []wmlTotal {
	counts := make(map[string]int)
	state(func(name string) { counts[name]++ })
	out := make([]wmlTotal, 0, len(states)+1)
	for _, name := range append(states[:len(states):len(states)], "PENDING") {
		out = append(out, wmlTotal{counts[name], name})
	}
	return out
}

func (s *Site) wmlStats() (*Page, error) {
	return s.wml("wmlstats", wmlPage{
		Title: "Quick Stats",
		Hosts: wmlCounts(reportedHostStates, func(add func(string)) {
			for i := range s.State.Hosts {
				add(s.State.Hosts[i].State.String())
			}
		}),
		Services: wmlCounts(reportedServiceStates, func(add func(string)) {
			for i := range s.State.Services {
				add(s.State.Services[i].State.String())
			}
		}),
	})
}

func (s *Site) wmlProcess() (*Page, error) {
	p := wmlPage{Title: "Process Info", CommandsTitle: "Process Commands", Notifs: s.Program.Notifications, On: s.Program.ExecuteServiceChecks}
	if !s.Rights.SystemInformation {
		return s.wmlHidden()
	}
	if s.Rights.SystemCommands && !s.Rights.ReadOnly {
		p.Commands = []wmlLink{
			wmlTurn(p.Notifs, wmlOrder("Enable Notifications", "ENABLE_NOTIFICATIONS"), wmlOrder("Disable Notifications", "DISABLE_NOTIFICATIONS")),
			wmlTurn(p.On, wmlOrder("Enable Check Execution", "START_EXECUTING_SVC_CHECKS"), wmlOrder("Disable Check Execution", "STOP_EXECUTING_SVC_CHECKS")),
		}
	}
	return s.wml("wmlprocess", p)
}

func wmlTurn(isOn bool, on, off wmlLink) wmlLink {
	if isOn {
		return off
	}
	return on
}

func wmlHostRow(h *domain.HostStatus) wmlRow {
	return wmlRow{State: wmlState(h.State.String()), Name: h.Name, Link: wmlTo(h.Name, "statuswml.cgi", "host", h.Name)}
}

func wmlServiceRow(svc *domain.ServiceStatus, name string) wmlRow {
	return wmlRow{
		State: wmlState(svc.State.String()), Name: name,
		Link: wmlTo(svc.Description, "statuswml.cgi", "host", svc.HostName, "service", svc.Description),
	}
}

func (s *Site) wmlProblems(unhandledOnly bool) (*Page, error) {
	p := wmlPage{Title: "All Problems"}
	if unhandledOnly {
		p.Title = "Unhandled Problems"
	}
	const most = 500 // what such a phone could never show
	for i := range s.State.Hosts {
		h := &s.State.Hosts[i]
		if h.State.IsProblem() && len(p.HostRows) < most && (!unhandledOnly || s.has(unhandled, h.AsService(), true)) {
			p.HostRows = append(p.HostRows, wmlHostRow(h))
		}
	}
	for i := range s.State.Services {
		svc := &s.State.Services[i]
		if serviceBit(svc)&serviceProblems == 0 || len(p.Rows) >= most {
			continue
		}
		if h := s.hosts[svc.HostName]; unhandledOnly && (!s.has(unhandled, svc, false) || h != nil && h.State.IsProblem()) {
			continue
		}
		p.Rows = append(p.Rows, wmlServiceRow(svc, svc.HostName+"/"+svc.Description))
	}
	return s.wml("wmlproblems", p)
}

func (s *Site) wmlGroups(name string, overview bool) (*Page, error) {
	p := wmlPage{Title: "Status Summary"}
	toggle := wmlTo(p.Title, "statuswml.cgi", "hostgroup", name, "style", "overview")
	if overview {
		p.Title = "Status Overview"
		toggle = wmlTo(p.Title, "statuswml.cgi", "hostgroup", name, "style", "summary")
	}
	p.Toggle = &toggle
	list := func(totals []wmlTotal) string {
		var out []string
		for i := len(totals) - 1; i >= 0; i-- {
			if totals[i].Count > 0 {
				out = append(out, strconv.Itoa(totals[i].Count)+" "+wmlState(totals[i].State))
			}
		}
		return cmp.Or(strings.Join(out, ", "), "None")
	}
	for _, g := range s.hostGroups() {
		members := s.members(&g)
		if name != "all" && name != g.Name || len(members) == 0 {
			continue
		}
		group := wmlGroup{Alias: cmp.Or(g.Alias, g.Name), Link: wmlTo(g.Name, "statuswml.cgi", "hostgroup", g.Name, "style", "overview")}
		if overview {
			for _, h := range members {
				group.Rows = append(group.Rows, wmlHostRow(h))
			}
		} else {
			group.Hosts = list(wmlCounts(reportedHostStates, func(add func(string)) {
				for _, h := range members {
					add(h.State.String())
				}
			}))
			group.Services = list(wmlCounts(reportedServiceStates, func(add func(string)) {
				for _, h := range members {
					for _, svc := range s.services[h.Name] {
						add(svc.State.String())
					}
				}
			}))
		}
		p.Groups = append(p.Groups, group)
	}
	return s.wml("wmlgroups", p)
}

func (s *Site) wmlServices(host string) (*Page, error) {
	if s.hosts[host] == nil {
		return s.wmlHidden()
	}
	toggle := wmlTo("Host '"+host+"'", "statuswml.cgi", "host", host)
	p := wmlPage{Title: "Host Services", Toggle: &toggle}
	for _, svc := range s.services[host] {
		p.Rows = append(p.Rows, wmlServiceRow(svc, svc.Description))
	}
	return s.wml("wmlservices", p)
}

func (s *Site) wmlProperties(st *domain.ServiceStatus, state string) [][2]string {
	var held []string
	for _, property := range []struct {
		is   bool
		text string
	}{
		{!st.ActiveChecksEnabled, "Checks disabled"}, {!st.NotificationsEnabled, "Notifications disabled"},
		{st.Acknowledged, "Problem acknowledged"}, {st.DowntimeDepth > 0, "In scheduled downtime"}, {st.Flapping, "Flapping"},
	} {
		if property.is {
			held = append(held, property.text)
		}
	}
	return [][2]string{
		{"Status:", state}, {"Info:", st.Output}, {"Last Check:", s.time(st.LastCheck)}, {"Duration:", s.lasting(st)},
		{"Properties:", cmp.Or(strings.Join(held, ", "), "N/A")},
	}
}

func (s *Site) wmlHost(name string) (*Page, error) {
	h := s.hosts[name]
	if h == nil {
		return s.wmlHidden()
	}
	st, about := h.AsService(), []string{"host", name}
	p := wmlPage{
		Title: "Host Status", Text: "Host '" + name + "'", Properties: s.wmlProperties(st, h.State.String()), CommandsTitle: "Host Commands",
		Links: []wmlLink{wmlTo("View Services", "statuswml.cgi", "host", name, "style", "servicedetail")},
	}
	if s.Rights.ReadOnly {
		return s.wml("wmlobject", p)
	}
	if h.State.IsProblem() && !h.Acknowledged {
		p.Acknowledge = wmlAcknowledge("ACKNOWLEDGE_HOST_PROBLEM", about)
	}
	p.Commands = []wmlLink{
		wmlTurn(st.ActiveChecksEnabled, wmlOrder("Enable Host Checks", "ENABLE_HOST_CHECK", about...), wmlOrder("Disable Host Checks", "DISABLE_HOST_CHECK", about...)),
		wmlTurn(st.NotificationsEnabled, wmlOrder("Enable Host Notifications", "ENABLE_HOST_NOTIFICATIONS", about...), wmlOrder("Disable Host Notifications", "DISABLE_HOST_NOTIFICATIONS", about...)),
		wmlOrder("Enable All Service Checks", "ENABLE_HOST_SVC_CHECKS", about...), wmlOrder("Disable All Service Checks", "DISABLE_HOST_SVC_CHECKS", about...),
		wmlOrder("Enable All Service Notifications", "ENABLE_HOST_SVC_NOTIFICATIONS", about...),
		wmlOrder("Disable All Service Notifications", "DISABLE_HOST_SVC_NOTIFICATIONS", about...),
	}
	return s.wml("wmlobject", p)
}

func (s *Site) wmlService(host, description string) (*Page, error) {
	st := s.service(host, description)
	if st == nil {
		return s.wmlHidden()
	}
	about := []string{"host", host, "service", description}
	p := wmlPage{
		Title: "Service Status", Text: "Service '" + description + "' on host '" + host + "'", CommandsTitle: "Service Commands",
		Properties: s.wmlProperties(st, st.State.String()), Links: []wmlLink{wmlTo("View Host", "statuswml.cgi", "host", host)},
	}
	if s.Rights.ReadOnly {
		return s.wml("wmlobject", p)
	}
	if serviceBit(st)&serviceProblems != 0 && !st.Acknowledged {
		p.Acknowledge = wmlAcknowledge("ACKNOWLEDGE_SVC_PROBLEM", about)
	}
	p.Commands = []wmlLink{
		wmlTurn(st.ActiveChecksEnabled, wmlOrder("Enable Checks", "ENABLE_SVC_CHECK", about...), wmlOrder("Disable Checks", "DISABLE_SVC_CHECK", about...)),
		wmlTurn(st.NotificationsEnabled, wmlOrder("Enable Notifications", "ENABLE_SVC_NOTIFICATIONS", about...), wmlOrder("Disable Notifications", "DISABLE_SVC_NOTIFICATIONS", about...)),
	}
	return s.wml("wmlobject", p)
}

func wmlAcknowledge(command string, about []string) *wmlLink {
	l := wmlOrder("Acknowledge Problem", command, append(about[:len(about):len(about)], "persistent", "", "send_notification", "")...)
	return &l
}
