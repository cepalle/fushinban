// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"strconv"

	"github.com/cepalle/shinken-go/internal/domain"
)

// statusGroup is a group in the overview, summary and grid pages.
type statusGroup struct {
	Name, Alias       string
	URL, AboutURL     string
	Hosts             []groupHost
	HostTotals        []groupTotal
	ServiceTotals     []groupTotal
	NoHosts, NoServed bool
}

type groupHost struct {
	Name, Title, State string
	Class, Row         string
	Icons              []statusIcon // icon_image, notes and action
	Services           []groupTotal
	Each               []groupService
}

type groupService struct{ Name, URL, Class string }

// groupTotal counts the objects in a state. For problems, More tells who takes care of them.
type groupTotal struct {
	Text, Class, URL string
	More             []groupTotal
}

func (s *Site) statusGroups(q *statusQuery) []statusGroup {
	var out []statusGroup
	if q.svcGrp != "" {
		for _, g := range s.serviceGroups() {
			if q.svcGrp != "all" && g.Name != q.svcGrp {
				continue
			}
			services := s.serviceMembers(&g)
			out = append(out, s.statusGroup(q, "servicegroup", "8", g.Name, g.Alias, s.hostsOf(services), services))
		}
		return out
	}
	for _, g := range s.hostGroups() {
		if q.hostGroup != "all" && g.Name != q.hostGroup {
			continue
		}
		hosts := s.members(&g)
		var services []*domain.ServiceStatus
		for _, h := range hosts {
			services = append(services, s.services[h.Name]...)
		}
		if len(hosts) == 0 && !s.Scope.Unrestricted() {
			continue
		}
		out = append(out, s.statusGroup(q, "hostgroup", "5", g.Name, g.Alias, hosts, services))
	}
	return out
}

func (s *Site) statusGroup(q *statusQuery, kind, aboutType, name, alias string, hosts []*domain.HostStatus, services []*domain.ServiceStatus) statusGroup {
	next := "detail"
	if q.style == "summary" {
		next = "overview"
	}
	g := statusGroup{
		Name: name, Alias: cmp.Or(alias, name),
		URL: to("status.cgi", kind, name, "style", next), AboutURL: to("extinfo.cgi", "type", aboutType, kind, name),
	}
	kept := make(map[string][]*domain.ServiceStatus)
	var keptServices []*domain.ServiceStatus
	for _, svc := range services {
		if s.keepsService(q, svc) && (q.serviceFilter == nil || q.serviceFilter.MatchString(svc.Description)) {
			kept[svc.HostName] = append(kept[svc.HostName], svc)
			keptServices = append(keptServices, svc)
		}
	}
	var keptHosts []*domain.HostStatus
	for i, h := range hosts {
		if !s.keepsHost(q, h) {
			continue
		}
		keptHosts = append(keptHosts, h)
		if q.style != "summary" {
			g.Hosts = append(g.Hosts, s.groupHost(h, kept[h.Name], i))
		}
	}
	g.NoHosts, g.NoServed = len(keptHosts) == 0, len(keptServices) == 0
	if q.style == "summary" {
		g.HostTotals = s.hostSummary(keptHosts, kind, name)
		g.ServiceTotals = s.serviceSummary(keptServices, kind, name)
	}
	return g
}

func (s *Site) groupHost(h *domain.HostStatus, services []*domain.ServiceStatus, i int) groupHost {
	r := s.hostRow(h, i)
	out := groupHost{Name: h.Name, Title: h.Address, State: h.State.String(), Class: r.Class, Row: rowClass("status", i)}
	if h.State.IsProblem() {
		out.Row = r.Class
	}
	for _, sign := range r.HostIcons {
		if sign.Target != "" || sign.Image == "logos/"+h.IconImage {
			out.Icons = append(out.Icons, sign)
		}
	}
	counts := make(map[int]int)
	for _, svc := range services {
		counts[serviceBit(svc)]++
		out.Each = append(out.Each, groupService{
			svc.Description, to("extinfo.cgi", "type", "2", "host", h.Name, "service", svc.Description), "status" + svc.State.String(),
		})
	}
	for _, kind := range serviceTypeNames {
		if n := counts[kind.bit]; n > 0 {
			out.Services = append(out.Services, groupTotal{
				Text: strconv.Itoa(n) + " " + kind.name, Class: "miniStatus" + kind.name,
				URL: to("status.cgi", "host", h.Name, "servicestatustypes", strconv.Itoa(kind.bit), "hoststatustypes", strconv.Itoa(allHostTypes)),
			})
		}
	}
	return out
}

// care sorts problems by who takes care of them. They are the lines of the summary and of tac.cgi.
type care struct {
	text  string
	class string // "Important" or "Unimportant"
	props int
	hosts int // hoststatustypes, 0 for any
	holds func(st *domain.ServiceStatus) bool
}

func (s *Site) cares(isHost bool) []care {
	hostIsDown := func(st *domain.ServiceStatus) bool {
		h := s.hosts[st.HostName]
		return !isHost && h != nil && h.State.IsProblem()
	}
	list := []care{
		{"Unhandled", "Important", unhandled, 0, func(st *domain.ServiceStatus) bool {
			return s.has(unhandled, st, isHost) && !hostIsDown(st)
		}},
	}
	if !isHost {
		list[0].hosts = bitUpOrOK | bitPending
		list = append(list, care{"on Problem Hosts", "Unimportant", 0, hostProblems, hostIsDown})
	}
	return append(list,
		care{"Scheduled", "Unimportant", propInDowntime, 0, func(st *domain.ServiceStatus) bool { return st.DowntimeDepth > 0 }},
		care{"Acknowledged", "Unimportant", propAcknowledged, 0, func(st *domain.ServiceStatus) bool { return st.Acknowledged }},
		care{"Disabled", "Unimportant", propChecksDisabled, 0, func(st *domain.ServiceStatus) bool { return !st.ActiveChecksEnabled }},
	)
}

func (s *Site) hostSummary(hosts []*domain.HostStatus, kind, name string) []groupTotal {
	byState := make(map[int][]*domain.ServiceStatus)
	for _, h := range hosts {
		byState[hostBit(h)] = append(byState[hostBit(h)], h.AsService())
	}
	var out []groupTotal
	for _, state := range hostTypeNames {
		out = s.summarize(out, byState[state.bit], state.name, state.bit&hostProblems != 0, true, func(c care) string {
			return to("status.cgi", kind, name, "style", "hostdetail", "hoststatustypes", strconv.Itoa(state.bit), "hostprops", strconv.Itoa(c.props))
		})
	}
	return out
}

func (s *Site) serviceSummary(services []*domain.ServiceStatus, kind, name string) []groupTotal {
	byState := make(map[int][]*domain.ServiceStatus)
	for _, svc := range services {
		byState[serviceBit(svc)] = append(byState[serviceBit(svc)], svc)
	}
	var out []groupTotal
	for _, state := range serviceTypeNames {
		out = s.summarize(out, byState[state.bit], state.name, state.bit&serviceProblems != 0, false, func(c care) string {
			return to("status.cgi", kind, name, "style", "detail", "servicestatustypes", strconv.Itoa(state.bit),
				"hoststatustypes", strconv.Itoa(cmp.Or(c.hosts, allHostTypes)), "serviceprops", strconv.Itoa(c.props))
		})
	}
	return out
}

func (s *Site) summarize(out []groupTotal, items []*domain.ServiceStatus, state string, isProblem, isHost bool, link func(care) string) []groupTotal {
	if len(items) == 0 {
		return out
	}
	t := groupTotal{Text: strconv.Itoa(len(items)) + " " + state, Class: "miniStatus" + state, URL: link(care{})}
	if isProblem {
		t.More = s.handling(items, isHost, link)
	}
	return append(out, t)
}

// handling counts problems by who takes care of them.
func (s *Site) handling(items []*domain.ServiceStatus, isHost bool, link func(care) string) []groupTotal {
	prefix := "service"
	if isHost {
		prefix = "host"
	}
	var out []groupTotal
	for _, c := range s.cares(isHost) {
		n := 0
		for _, st := range items {
			if c.holds(st) {
				n++
			}
		}
		if n > 0 {
			out = append(out, groupTotal{Text: strconv.Itoa(n) + " " + c.text, Class: prefix + c.class + "Problem", URL: link(c)})
		}
	}
	return out
}
