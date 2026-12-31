// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
)

// The values of displaytype for summary.cgi.
const (
	summaryRecent = iota + 1
	summaryTotals
	summaryTop
	summaryByHostGroup
	summaryByHost
	summaryByService
	summaryByServiceGroup
)

// The bits of alerttypes, of statetypes, of hoststates and of servicestates for summary.cgi.
const (
	summaryHosts, summaryServices = 1, 2
	summarySoft, summaryHard      = 1, 2
	summaryHostStates             = 7
	summaryServiceStates          = 120
)

var (
	summaryStateBits = map[string]int{"DOWN": 1, "UNREACHABLE": 2, "UP": 4, "WARNING": 8, "UNKNOWN": 16, "CRITICAL": 32, "OK": 64}
	displayTypes     = []choice{
		{Value: "1", Text: "Most Recent Alerts"}, {Value: "2", Text: "Alert Totals"}, {Value: "4", Text: "Alert Totals By Hostgroup"},
		{Value: "5", Text: "Alert Totals By Host"}, {Value: "7", Text: "Alert Totals By Servicegroup"},
		{Value: "6", Text: "Alert Totals By Service"}, {Value: "3", Text: "Top Alert Producers"},
	}
	standardReports = []choice{
		{Value: "1", Text: "25 Most Recent Hard Alerts"}, {Value: "2", Text: "25 Most Recent Hard Host Alerts"},
		{Value: "3", Text: "25 Most Recent Hard Service Alerts"}, {Value: "4", Text: "Top 25 Hard Host Alert Producers"},
		{Value: "5", Text: "Top 25 Hard Service Alert Producers"},
	}
)

type summaryQuery struct {
	display, alertTypes, stateTypes, hostStates, serviceStates, limit int
}

// summaryQueryOf reads the options, or sets those of a standard report.
func summaryQueryOf(o Options) summaryQuery {
	const usualLimit, most = 25, 10_000
	q := summaryQuery{
		display: o.Int("displaytype", summaryRecent), alertTypes: o.Int("alerttypes", summaryHosts|summaryServices),
		stateTypes: o.Int("statetypes", summarySoft|summaryHard), hostStates: o.Int("hoststates", summaryHostStates),
		serviceStates: o.Int("servicestates", summaryServiceStates), limit: o.Int("limit", usualLimit),
	}
	if standard := o.Int("standardreport", 0); standard >= 1 && standard <= len(standardReports) {
		const topHosts = 4
		q = summaryQuery{summaryRecent, summaryHosts | summaryServices, summaryHard, summaryHostStates, summaryServiceStates, usualLimit}
		if standard >= topHosts {
			q.display = summaryTop
		}
		switch standard {
		case 2, topHosts:
			q.alertTypes = summaryHosts
		case 3, topHosts + 1:
			q.alertTypes = summaryServices
		}
	}
	if q.limit <= 0 || q.limit > most {
		q.limit = most
	}
	return q
}

func (q *summaryQuery) keeps(e *domain.StateHistoryEntry) bool {
	stateType, kind, states := summaryHard, summaryServices, q.serviceStates
	if e.StateType != domain.StateHard {
		stateType = summarySoft
	}
	if e.ObjectType == domain.ObjectHost {
		kind, states = summaryHosts, q.hostStates
	}
	return !e.First && q.stateTypes&stateType != 0 && q.alertTypes&kind != 0 && states&summaryStateBits[strings.ToUpper(e.State)] != 0
}

type alertRow struct {
	Time, Type                         string
	Host, HostURL, Service, ServiceURL string
	State, Class, StateType            string
	Information                        string
	Total                              int
}

// alertTotals counts alerts by state, soft and hard.
type alertTotals struct {
	Title           string
	Hosts, Services map[string]*[2]int
}

func newTotals(title string) *alertTotals {
	return &alertTotals{Title: title, Hosts: make(map[string]*[2]int), Services: make(map[string]*[2]int)}
}

func (t *alertTotals) count(e *domain.StateHistoryEntry) {
	counts, i := t.Services, 0
	if e.ObjectType == domain.ObjectHost {
		counts = t.Hosts
	}
	if e.StateType == domain.StateHard {
		i = 1
	}
	state := strings.ToUpper(e.State)
	if counts[state] == nil {
		counts[state] = new([2]int)
	}
	counts[state][i]++
}

type totalLine struct {
	Class, State      string
	Soft, Hard, Total int
}

func totalLines(counts map[string]*[2]int, states []string, class string) []totalLine {
	all := totalLine{State: "All States"}
	var out []totalLine
	for _, state := range states {
		l := totalLine{State: state, Class: class + state}
		if n := counts[state]; n != nil {
			l.Soft, l.Hard, l.Total = n[0], n[1], n[0]+n[1]
		}
		all.Soft, all.Hard, all.Total = all.Soft+l.Soft, all.Hard+l.Hard, all.Total+l.Total
		out = append(out, l)
	}
	return append(out, all)
}

// HostLines and ServiceLines are the tables of a group of totals.
func (t *alertTotals) HostLines() []totalLine {
	return totalLines(t.Hosts, reportedHostStates, "host")
}

// ServiceLines is HostLines for services.
func (t *alertTotals) ServiceLines() []totalLine {
	return totalLines(t.Services, reportedServiceStates, "service")
}

type summaryPage struct {
	Subject                 string
	Range                   rangeText
	Options                 [][2]string
	Matching                int
	Alerts, Producers       []alertRow
	Totals                  []*alertTotals
	HideHosts, HideServices bool
	Heading                 string
}

// Summary renders summary.cgi.
func (s *Site) Summary(ctx context.Context, o Options) (*Page, error) {
	const title, class = "Alert Summary Report", "summary"
	if !o.Has("report") && !o.Has("standardreport") {
		return s.summaryForm(o)
	}
	if s.History == nil {
		return nil, ErrNoHistory
	}
	q := summaryQueryOf(o)
	p, err := s.period(o)
	if o.Has("standardreport") {
		p, _ = s.standardPeriod("last7days")
		err = nil
	}
	if err != nil {
		return s.message(o, class, title, err.Error(), "")
	}
	target, hidden := s.target(o)
	if hidden {
		return s.Refused(o, class, title, "information for the object you requested")
	}
	concerned := s.concerned(o)
	d := summaryPage{Range: s.rangeText(p), HideHosts: q.alertTypes&summaryHosts == 0, HideServices: q.alertTypes&summaryServices == 0}
	for _, kind := range displayTypes {
		if kind.Value == strconv.Itoa(q.display) {
			d.Subject = kind.Text
		}
	}
	d.Options = q.describe()
	each := func(fn func(*domain.StateHistoryEntry) error) error {
		return s.History.EachStateChange(ctx, target, p, func(e *domain.StateHistoryEntry) error {
			if !q.keeps(e) || concerned != nil && !concerned(e) {
				return nil
			}
			d.Matching++
			return fn(e)
		})
	}
	switch q.display {
	case summaryTop:
		err = s.topProducers(&d, q, each)
	case summaryTotals, summaryByHostGroup, summaryByHost, summaryByService, summaryByServiceGroup:
		err = s.summaryTotals(&d, q, o, each)
	default:
		err = s.recentAlerts(&d, q, each)
	}
	if err != nil {
		return nil, err
	}
	return s.page("summary", o, frame{Class: class, Title: title, Data: d})
}

func (q *summaryQuery) describe() [][2]string {
	names := func(bits int, list ...string) string {
		var out []string
		for _, state := range list {
			if bits&summaryStateBits[state] != 0 {
				out = append(out, capitalized(strings.ToLower(state)))
			}
		}
		return cmp.Or(strings.Join(out, ", "), "None")
	}
	alerts, states := "Host & Service Alerts", "Soft & Hard States"
	switch q.alertTypes {
	case summaryHosts:
		alerts = "Host Alerts"
	case summaryServices:
		alerts = "Service Alerts"
	}
	switch q.stateTypes {
	case summarySoft:
		states = "Soft States"
	case summaryHard:
		states = "Hard States"
	}
	return [][2]string{
		{"Alert Types:", alerts}, {"State Types:", states}, {"Host States:", names(q.hostStates, reportedHostStates...)},
		{"Service States:", names(q.serviceStates, reportedServiceStates...)},
	}
}

// concerned tells whether an alert is about the group that the report is limited to, nil when it is
// not to any.
func (s *Site) concerned(o Options) func(*domain.StateHistoryEntry) bool {
	if name := o.Get("hostgroup"); name != "" && name != "all" {
		members := make(map[string]bool)
		for _, g := range s.hostGroups() {
			if g.Name == name {
				for _, host := range g.Members {
					members[host] = true
				}
			}
		}
		return func(e *domain.StateHistoryEntry) bool { return members[e.HostName] }
	}
	if name := o.Get("servicegroup"); name != "" && name != "all" {
		members, hosts := make(map[domain.ServiceKey]bool), make(map[string]bool)
		for _, g := range s.serviceGroups() {
			if g.Name == name {
				for _, key := range g.Members {
					members[key], hosts[key.HostName] = true, true
				}
			}
		}
		return func(e *domain.StateHistoryEntry) bool {
			if e.ObjectType == domain.ObjectHost {
				return hosts[e.HostName]
			}
			return members[domain.ServiceKey{HostName: e.HostName, Description: e.ServiceDesc}]
		}
	}
	return nil
}

type eachAlert func(func(*domain.StateHistoryEntry) error) error

func (s *Site) alertRow(objType domain.ObjectType, host, service string) alertRow {
	r := alertRow{Type: "Host", Host: host, HostURL: to("extinfo.cgi", "type", "1", "host", host), Service: "N/A"}
	if objType == domain.ObjectService {
		r.Type, r.Service, r.ServiceURL = "Service", service, to("extinfo.cgi", "type", "2", "host", host, "service", service)
	}
	return r
}

func (s *Site) recentAlerts(d *summaryPage, q summaryQuery, each eachAlert) error {
	latest := make([]domain.StateHistoryEntry, 0, q.limit) // a ring, whose oldest is at next
	next := 0
	if err := each(func(e *domain.StateHistoryEntry) error {
		if len(latest) < q.limit {
			latest = append(latest, *e)
			return nil
		}
		latest[next] = *e
		next = (next + 1) % q.limit
		return nil
	}); err != nil {
		return err
	}
	latest = slices.Concat(latest[next:], latest[:next])
	slices.Reverse(latest)
	for i := range latest {
		e := &latest[i]
		r := s.alertRow(e.ObjectType, e.HostName, e.ServiceDesc)
		r.Time, r.State, r.StateType, r.Information = s.stamp(e.OccurredAt), strings.ToUpper(e.State), e.StateType.String(), e.Output
		r.Class = strings.ToLower(r.Type) + r.State
		r.Type += " Alert"
		d.Alerts = append(d.Alerts, r)
	}
	d.Heading = displaying(len(d.Alerts), d.Matching, "matching alerts")
	return nil
}

func displaying(shown, matching int, what string) string {
	if shown == matching {
		return "Displaying all " + strconv.Itoa(matching) + " " + what
	}
	return "Displaying " + strconv.Itoa(shown) + " of " + strconv.Itoa(matching) + " " + what
}

func (s *Site) topProducers(d *summaryPage, q summaryQuery, each eachAlert) error {
	counts := make(map[sla.Object]int)
	if err := each(func(e *domain.StateHistoryEntry) error {
		counts[sla.Object{Type: e.ObjectType, HostName: e.HostName, ServiceDesc: e.ServiceDesc}]++
		return nil
	}); err != nil {
		return err
	}
	for object, n := range counts {
		r := s.alertRow(object.Type, object.HostName, object.ServiceDesc)
		r.Total = n
		d.Producers = append(d.Producers, r)
	}
	slices.SortFunc(d.Producers, func(a, b alertRow) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), cmp.Compare(a.Host, b.Host), cmp.Compare(a.Type, b.Type), cmp.Compare(a.Service, b.Service))
	})
	all := len(d.Producers)
	d.Producers = d.Producers[:min(q.limit, all)]
	d.Heading = displaying(len(d.Producers), all, "matching alert producers")
	return nil
}

func (s *Site) summaryTotals(d *summaryPage, q summaryQuery, o Options, each eachAlert) error {
	var groups []*alertTotals
	byHost, byService := make(map[string][]*alertTotals), make(map[domain.ServiceKey][]*alertTotals)
	add := func(title string) *alertTotals {
		t := newTotals(title)
		groups = append(groups, t)
		return t
	}
	alias := func(kind, name, alias string) string {
		if alias == "" {
			return kind + " '" + name + "'"
		}
		return kind + " '" + name + "' (" + alias + ")"
	}
	wanted := func(option, name string) bool {
		return o.Get(option) == "" || o.Get(option) == "all" || o.Get(option) == name
	}
	overall := newTotals("Overall Totals")
	d.Heading = "Overall Totals"
	switch q.display {
	case summaryByHostGroup:
		d.Heading = "Totals By Hostgroup"
		for _, g := range s.hostGroups() {
			if !wanted("hostgroup", g.Name) {
				continue
			}
			t := add(alias("Hostgroup", g.Name, g.Alias))
			for _, h := range s.members(&g) {
				byHost[h.Name] = append(byHost[h.Name], t)
				for _, svc := range s.services[h.Name] {
					byService[svc.Key()] = append(byService[svc.Key()], t)
				}
			}
		}
	case summaryByServiceGroup:
		d.Heading = "Totals By Servicegroup"
		for _, g := range s.serviceGroups() {
			if !wanted("servicegroup", g.Name) {
				continue
			}
			t := add(alias("Servicegroup", g.Name, g.Alias))
			members := s.serviceMembers(&g)
			for _, svc := range members {
				byService[svc.Key()] = append(byService[svc.Key()], t)
			}
			for _, h := range s.hostsOf(members) {
				byHost[h.Name] = append(byHost[h.Name], t)
			}
		}
	case summaryByHost:
		d.Heading = "Totals By Host"
	case summaryByService:
		d.Heading, d.HideHosts = "Totals By Service", true
	default:
		groups = append(groups, overall)
	}
	if err := each(func(e *domain.StateHistoryEntry) error {
		key := domain.ServiceKey{HostName: e.HostName, Description: e.ServiceDesc}
		isHost := e.ObjectType == domain.ObjectHost
		switch {
		case q.display == summaryByHost && byHost[e.HostName] == nil:
			name := ""
			if h := s.hosts[e.HostName]; h != nil {
				name = h.Alias
			}
			byHost[e.HostName] = []*alertTotals{add(alias("Host", e.HostName, name))}
		case q.display == summaryByService && !isHost && byService[key] == nil:
			byService[key] = []*alertTotals{add("Service '" + e.ServiceDesc + "' on Host '" + e.HostName + "'")}
		}
		overall.count(e)
		counted := byService[key]
		if isHost || q.display == summaryByHost {
			counted = byHost[e.HostName]
		}
		for _, t := range counted {
			t.count(e)
		}
		return nil
	}); err != nil {
		return err
	}
	if q.display == summaryByHost || q.display == summaryByService {
		slices.SortFunc(groups, func(a, b *alertTotals) int { return cmp.Compare(a.Title, b.Title) })
	}
	d.Totals = groups
	return nil
}

type summaryFormPage struct {
	Standard, Display []choice
	Period            periodForm
	Limits            []reportForm
	Lists             []input
}

func (s *Site) summaryForm(o Options) (*Page, error) {
	d := summaryFormPage{Standard: standardReports, Display: displayTypes, Period: s.periodForm("last7days")}
	for _, kind := range []string{"hostgroups", "servicegroups", "hosts"} {
		f := reportForm{}
		s.chooseObject(&f, o, kind)
		f.Label = "Limit To " + capitalized(kind[:len(kind)-1]) + ":"
		d.Limits = append(d.Limits, f)
	}
	limit := input{Label: "Max List Items:", Name: "limit", Value: "25", Size: 3}
	d.Lists = []input{
		{Label: "Alert Types:", Name: "alerttypes", Choices: []choice{{"3", "Host and Service Alerts", true}, {"1", "Host Alerts", false}, {"2", "Service Alerts", false}}},
		{Label: "State Types:", Name: "statetypes", Choices: []choice{{"3", "Hard and Soft States", true}, {"2", "Hard States", false}, {"1", "Soft States", false}}},
		{Label: "Host States:", Name: "hoststates", Choices: []choice{
			{"7", "All Host States", true}, {"3", "Host Problem States", false}, {"4", "Host Up States", false},
			{"1", "Host Down States", false}, {"2", "Host Unreachable States", false},
		}},
		{Label: "Service States:", Name: "servicestates", Choices: []choice{
			{"120", "All Service States", true}, {"56", "Service Problem States", false}, {"64", "Service Ok States", false},
			{"8", "Service Warning States", false}, {"16", "Service Unknown States", false}, {"32", "Service Critical States", false},
		}},
		limit,
	}
	return s.page("summaryform", o, frame{Class: "summary", Title: "Alert Summary Report", Data: d})
}
