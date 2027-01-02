// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

var exploreStart = time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)

func minute(minutes int) *time.Time {
	t := exploreStart.Add(time.Duration(minutes) * time.Minute)
	return &t
}

// exploreFixture is a switch down in Lyon with a server behind it, and a full disk in Paris.
func exploreFixture() *stateView {
	hosts := []domain.HostStatus{
		{Name: "par-db-1", Alias: "Payments database", Address: "10.0.0.1", Realm: "Paris", HostGroups: []string{"db", "payments"}, State: domain.HostUp, EffectiveBusinessImpact: 5},
		{Name: "par-web-1", Realm: "Paris", HostGroups: []string{"web"}, State: domain.HostUp, EffectiveBusinessImpact: 2},
		{Name: "lyo-sw-1", Realm: "Lyon", HostGroups: []string{"network"}, State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, EffectiveBusinessImpact: 4, ProblemStartedAt: minute(0), Impacts: []string{"lyo-web-1", "lyo-web-1/HTTP"}},
		{Name: "lyo-web-1", Realm: "Lyon", State: domain.HostUnreachable, IsImpact: true, SourceProblems: []string{"lyo-sw-1"}, EffectiveBusinessImpact: 2},
	}
	services := []domain.ServiceStatus{
		{HostName: "par-db-1", Description: "Disk", Realm: "Paris", ServiceGroups: []string{"system"}, State: domain.ServiceCritical, IsProblem: true, EffectiveBusinessImpact: 5, ProblemStartedAt: minute(5), Output: "disk full, token=hunter2"},
		{HostName: "par-db-1", Description: "Load", Realm: "Paris", ServiceGroups: []string{"system"}, State: domain.ServiceWarning, IsProblem: true, Acknowledged: true, EffectiveBusinessImpact: 5, ProblemStartedAt: minute(1)},
		{HostName: "par-web-1", Description: "Disk", Realm: "Paris", ServiceGroups: []string{"system"}, State: domain.ServiceOK, EffectiveBusinessImpact: 2},
		{HostName: "par-web-1", Description: "HTTP", Realm: "Paris", State: domain.ServiceUnknown, IsProblem: true, EffectiveBusinessImpact: 2, ProblemStartedAt: minute(9)},
		{HostName: "lyo-web-1", Description: "HTTP", Realm: "Lyon", State: domain.ServiceCritical, IsImpact: true, SourceProblems: []string{"lyo-sw-1"}, EffectiveBusinessImpact: 2},
	}
	return newStateView(hosts, services, catalog.Everything())
}

// scopeOfContact returns what a contact may see in a configuration.
func scopeOfContact(t *testing.T, contact string, objects catalog.Objects) *catalog.Scope {
	t.Helper()
	raw, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c.ScopeFor(contact)
}

func keysOf(items []ExploreNode) []string {
	keys := make([]string, len(items))
	for i := range items {
		keys[i] = items[i].Key
	}
	return keys
}

func TestExplore_LevelsAndSelections(t *testing.T) {
	v := exploreFixture()
	for _, tc := range []struct {
		name  string
		query ExploreQuery
		total int
		want  []string
	}{
		{"realms, the most degraded first", ExploreQuery{GroupBy: levelRealm}, 2, []string{"Lyon", "Paris"}},
		{"realms by name", ExploreQuery{GroupBy: levelRealm, Sort: "name"}, 2, []string{"Lyon", "Paris"}},
		{"realms by size", ExploreQuery{GroupBy: levelRealm, Sort: "size"}, 2, []string{"Paris", "Lyon"}},
		{"realms by problems to handle", ExploreQuery{GroupBy: levelRealm, Sort: "problems"}, 2, []string{"Paris", "Lyon"}},
		{"host groups of a realm", ExploreQuery{GroupBy: levelHostGroup, objectFilter: objectFilter{Realm: "paris"}}, 3, []string{"db", "payments", "web"}},
		{"what belongs to no group", ExploreQuery{GroupBy: levelHost, objectFilter: objectFilter{HostGroup: ungrouped}}, 1, []string{"lyo-web-1"}},
		{"service groups", ExploreQuery{GroupBy: levelServiceGroup}, 2, []string{"ungrouped", "system"}},
		{"business impacts", ExploreQuery{GroupBy: levelImpact, Sort: "name"}, 3, []string{"2", "4", "5"}},
		{"checks with a problem to handle", ExploreQuery{GroupBy: levelCheck, Show: showUnhandled, Sort: "name"}, 2, []string{"Disk", "HTTP"}},
		{"hosts: to repair first, then what suffers from others", ExploreQuery{GroupBy: levelHost}, 4, []string{"par-db-1", "lyo-sw-1", "par-web-1", "lyo-web-1"}},
		{"hosts with nothing to handle left out", ExploreQuery{GroupBy: levelHost, Show: showUnhandled}, 3, []string{"par-db-1", "lyo-sw-1", "par-web-1"}},
		{"hosts in a state", ExploreQuery{GroupBy: levelHost, State: "down"}, 1, []string{"lyo-sw-1"}},
		{"a host by its alias", ExploreQuery{GroupBy: levelHost, Search: "payments DATA"}, 1, []string{"par-db-1"}},
		{"a host by its address", ExploreQuery{GroupBy: levelHost, Search: "10.0.0"}, 1, []string{"par-db-1"}},
		{"services: to repair, impacts, handled, well", ExploreQuery{GroupBy: levelService}, 5, []string{"par-db-1/Disk", "par-web-1/HTTP", "lyo-web-1/HTTP", "par-db-1/Load", "par-web-1/Disk"}},
		{"services of a host group", ExploreQuery{GroupBy: levelService, objectFilter: objectFilter{HostGroup: "web"}}, 2, []string{"par-web-1/HTTP", "par-web-1/Disk"}},
		{"services in trouble of one check", ExploreQuery{GroupBy: levelService, Show: showProblems, objectFilter: objectFilter{Check: "HTTP"}}, 2, []string{"par-web-1/HTTP", "lyo-web-1/HTTP"}},
		{"services of one impact", ExploreQuery{GroupBy: levelService, objectFilter: objectFilter{Impact: "5"}, Sort: "name"}, 2, []string{"par-db-1/Disk", "par-db-1/Load"}},
		{"second page", ExploreQuery{GroupBy: levelService, Limit: 2, Offset: 2}, 5, []string{"lyo-web-1/HTTP", "par-db-1/Load"}},
		{"past the end", ExploreQuery{GroupBy: levelService, Limit: 2, Offset: 9}, 5, []string{}},
		{"found in an output", ExploreQuery{GroupBy: levelService, Search: "hunter2"}, 1, []string{"par-db-1/Disk"}},
		{"not found in what is hidden", ExploreQuery{GroupBy: levelService, Search: "hunter2", Redact: func(string) string { return "***" }}, 0, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Explore(v, tc.query)
			if got.Total != tc.total || !slices.Equal(keysOf(got.Items), tc.want) {
				t.Errorf("got %d %v, want %d %v", got.Total, keysOf(got.Items), tc.total, tc.want)
			}
		})
	}
}

func TestExplore_Counts(t *testing.T) {
	v := exploreFixture()
	all := Explore(v, ExploreQuery{GroupBy: levelRealm}).Summary
	if all.HostsTotal != 4 || all.HostsDown != 2 || all.HostsUnreachable != 1 || all.ServicesTotal != 5 ||
		all.ServicesCrit != 2 || all.Unhandled != 3 || all.Impacts != 2 || all.Weather != "storm" {
		t.Errorf("summary: %+v", all)
	}
	if !all.ProblemSince.Equal(*minute(0)) || !all.LatestProblemAt.Equal(*minute(9)) {
		t.Errorf("problems from %v to %v", all.ProblemSince, all.LatestProblemAt)
	}

	// The filter on problems chooses the groups; it does not hide what is well in them.
	paris := Explore(v, ExploreQuery{GroupBy: levelRealm, Show: showUnhandled, Search: "paris"}).Items[0]
	if paris.HostsTotal != 2 || paris.ServicesTotal != 4 || paris.ServicesOK != 1 || paris.Acknowledged != 1 || paris.Unhandled != 2 {
		t.Errorf("Paris: %+v", paris)
	}

	// A check has no host of its own.
	disk := Explore(v, ExploreQuery{GroupBy: levelHost, objectFilter: objectFilter{Check: "Disk"}})
	if disk.Summary.HostsTotal != 0 || disk.Summary.ServicesTotal != 2 || disk.Total != 2 {
		t.Errorf("hosts of a check: %+v", disk.Summary)
	}

	if got := Explore(v, ExploreQuery{GroupBy: levelHost, Search: "par-db"}).Items[0]; got.Object == nil || got.Object.State != "UP" || got.WorstState != "CRITICAL" {
		t.Errorf("the state of a host is its own, and its weather that of its services: %+v", got)
	}
}

func TestExplore_SummaryOnlyMatchesFullExplore(t *testing.T) {
	v := exploreFixture()
	for _, tc := range []ExploreQuery{
		{GroupBy: levelRealm},
		{GroupBy: levelHostGroup, objectFilter: objectFilter{Realm: "Paris"}},
		{GroupBy: levelHost, objectFilter: objectFilter{HostGroup: "db"}},
		{GroupBy: levelService, objectFilter: objectFilter{Check: "Disk"}},
	} {
		full := Explore(v, tc)
		fast := tc
		fast.SummaryOnly = true
		got := Explore(v, fast)
		if got.Summary != full.Summary {
			t.Errorf("%+v: SummaryOnly summary = %+v, want %+v", tc, got.Summary, full.Summary)
		}
		if got.Items == nil || len(got.Items) != 0 || got.Total != 0 {
			t.Errorf("%+v: SummaryOnly should return empty non-nil items and total 0, got total=%d items=%v", tc, got.Total, got.Items)
		}
	}
	// Pre-indexed root problems in stateIndex match fixture (1 root host problem: lyo-sw-1; 3 root service problems).
	if len(v.index.rootHostProblems) != 1 || len(v.index.rootServiceProblems) != 3 {
		t.Errorf("pre-indexed root problems = %d hosts / %d services, want 1 / 3",
			len(v.index.rootHostProblems), len(v.index.rootServiceProblems))
	}
}

func TestExplore_KeepsToTheScope(t *testing.T) {
	full := exploreFixture()
	scope := scopeOfContact(t, "alice", catalog.Objects{
		Contacts: []domain.Contact{{Name: "alice"}},
		Hosts:    []domain.Host{{Name: "par-web-1", Contacts: []string{"alice"}}, {Name: "par-db-1"}},
		Services: []domain.Service{
			{HostName: "par-web-1", Description: "Disk"}, {HostName: "par-web-1", Description: "HTTP"},
			{HostName: "par-db-1", Description: "Load", Contacts: []string{"alice"}},
		},
	})
	v := newStateView(full.hosts, full.services, scope)
	got := Explore(v, ExploreQuery{GroupBy: levelHost, Sort: "name"})
	if want := []string{"par-db-1", "par-web-1"}; !slices.Equal(keysOf(got.Items), want) {
		t.Fatalf("hosts: %v, want %v", keysOf(got.Items), want)
	}
	if got.Items[0].Object != nil || got.Items[0].HostsTotal != 0 || got.Items[0].ServicesTotal != 1 {
		t.Errorf("of a host out of reach, only the service allowed shows: %+v", got.Items[0])
	}
	if got.Summary.HostsTotal != 1 || got.Summary.ServicesTotal != 3 {
		t.Errorf("summary: %+v", got.Summary)
	}
}

func TestNormalizeExploreLevel(t *testing.T) {
	for raw, want := range map[string]string{"": "realm", " HostGroup ": "hostgroup", "service": "service", "symptom": "", "x": ""} {
		if got, ok := normalizeExploreLevel(raw); got != want || ok != (want != "") {
			t.Errorf("%q: %q, %v", raw, got, ok)
		}
	}
}

// largeFixture is an installation of 20,000 hosts and 250,000 services, 1 % of them in trouble.
func largeFixture() *stateView {
	const nHosts, perHost = 20_000, 25
	hosts := make([]domain.HostStatus, nHosts)
	services := make([]domain.ServiceStatus, 0, nHosts*perHost/2)
	for i := range hosts {
		hosts[i] = domain.HostStatus{
			Name: fmt.Sprintf("host-%05d", i), Realm: fmt.Sprintf("realm-%d", i%20),
			HostGroups: []string{fmt.Sprintf("app-%d", i%200), fmt.Sprintf("role-%d", i%12)}, EffectiveBusinessImpact: domain.BusinessImpact(i % 6),
		}
		for j := range perHost {
			if len(services) == 250_000 {
				break
			}
			s := domain.ServiceStatus{
				HostName: hosts[i].Name, Description: fmt.Sprintf("check %d", j), Realm: hosts[i].Realm,
				ServiceGroups: []string{fmt.Sprintf("sg-%d", j%4)}, Output: "OK - 12.5 ms",
			}
			if (i*31+j)%100 == 0 {
				s.State, s.IsProblem, s.ProblemStartedAt, s.Output = domain.ServiceCritical, true, minute(i%60), fmt.Sprintf("CRITICAL - %d ms", i)
			}
			services = append(services, s)
		}
	}
	return newStateView(hosts, services, catalog.Everything())
}

func BenchmarkExplore250k(b *testing.B) {
	v := largeFixture()
	for _, level := range []string{levelRealm, levelHostGroup, levelHost, levelService} {
		b.Run(level, func(b *testing.B) {
			for b.Loop() {
				Explore(v, ExploreQuery{GroupBy: level, Limit: 100})
			}
		})
	}
	b.Run("problem groups", func(b *testing.B) {
		for b.Loop() {
			GroupProblems(selectProblems(v, problemQuery{}), bySymptom, 100, 0)
		}
	})
}

func TestSymptomText(t *testing.T) {
	for _, tc := range []struct{ host, output, want string }{
		{"web-01", "HTTP CRITICAL - 2016.00ms on web-01", "http critical - #ms on <host>"},
		{"web-02", "HTTP CRITICAL - 3.2ms on WEB-02\nsecond line", "http critical - #ms on <host>"},
		{"db", "db 10.0.0.1:5432 refused", "db # refused"},
		{"x", "", ""},
		{"x", strings.Repeat("a", 400), strings.Repeat("a", maxSymptomLength)},
	} {
		if got := symptomText(tc.host, tc.output); got != tc.want {
			t.Errorf("symptomText(%q, %q) = %q, want %q", tc.host, tc.output, got, tc.want)
		}
	}
}

func TestGroupProblems(t *testing.T) {
	var hosts []domain.HostStatus
	var services []domain.ServiceStatus
	for i := range 20 {
		name := fmt.Sprintf("fra-%02d", i)
		group := "search"
		if i == 0 {
			group = "odd-one-out"
		}
		hosts = append(hosts, domain.HostStatus{Name: name, Realm: "Frankfurt", HostGroups: []string{group, fmt.Sprintf("rack-%d", i%3)}})
		services = append(services, domain.ServiceStatus{
			HostName: name, Description: "NTP", Realm: "Frankfurt", State: domain.ServiceWarning, IsProblem: true,
			Output: fmt.Sprintf("offset %d ms", 100+i), ProblemStartedAt: minute(i), InDowntime: i == 3, Acknowledged: i == 4,
		})
	}
	hosts = append(hosts, domain.HostStatus{Name: "gw", Realm: "Lyon", State: domain.HostDown, IsProblem: true, Impacts: []string{"a", "b"}, Output: "timeout", ProblemStartedAt: minute(30)})
	services = append(services, domain.ServiceStatus{HostName: "gw", Description: "NTP", Realm: "Lyon", State: domain.ServiceCritical, IsProblem: true, Acknowledged: true, EffectiveBusinessImpact: 5, Output: "offset 900 ms"})
	v := newStateView(hosts, services, catalog.Everything())

	got := GroupProblems(selectProblems(v, problemQuery{}), bySymptom, 0, 0)
	if got.Total != 3 || got.Problems != 22 || got.Unhandled != 19 || got.States["WARNING"] != 20 {
		t.Fatalf("groups: %+v", got)
	}
	gw, ntp, handled := got.Items[0], got.Items[1], got.Items[2]
	if gw.State != "DOWN" || gw.Impacts != 2 || gw.Total != 1 || len(gw.Common.Realms) != 0 {
		t.Errorf("a host down with impacts comes first, and one problem has nothing in common: %+v", gw)
	}
	if ntp.Total != 20 || ntp.Hosts != 20 || ntp.Unhandled != 18 || ntp.Acknowledged != 1 || ntp.InDowntime != 1 || ntp.ServiceDesc != "NTP" {
		t.Errorf("the same symptom on 20 hosts: %+v", ntp)
	}
	if !slices.Equal(ntp.Common.HostGroups, []string{"search"}) || !slices.Equal(ntp.Common.Realms, []string{"Frankfurt"}) {
		t.Errorf("what 19 out of 20 share is common, a rack of seven is not: %+v", ntp.Common)
	}
	if !ntp.FirstStartedAt.Equal(*minute(0)) || !ntp.LastStartedAt.Equal(*minute(19)) || len(ntp.Samples) != maxGroupSamples {
		t.Errorf("from %v to %v, %d samples", ntp.FirstStartedAt, ntp.LastStartedAt, len(ntp.Samples))
	}
	if handled.State != "CRITICAL" || handled.Unhandled != 0 {
		t.Errorf("what is handled comes last, whatever its impact: %+v", handled)
	}

	members := selectProblems(v, problemQuery{Symptom: ntp.Key})
	if len(members) != 20 {
		t.Errorf("the key of a group finds its %d members, got %d", ntp.Total, len(members))
	}
	if n := len(selectProblems(v, problemQuery{Symptom: ntp.Key, Unhandled: true, Search: "FRA-1"})); n != 10 {
		t.Errorf("unhandled members that match: %d", n)
	}
	if n := len(selectProblems(v, problemQuery{Handled: true})); n != 3 {
		t.Errorf("handled problems across view: got %d, want 3 (1 ack + 1 downtime on NTP + 1 ack on gw)", n)
	}
	if n := len(selectProblems(v, problemQuery{Symptom: ntp.Key, Handled: true})); n != 2 {
		t.Errorf("handled NTP problems: got %d, want 2", n)
	}
	if n := len(selectProblems(v, problemQuery{Unhandled: true, Handled: true})); n != 0 {
		t.Errorf("mutually exclusive unhandled+handled should return 0, got %d", n)
	}
	if by := GroupProblems(selectProblems(v, problemQuery{}), levelCheck, 1, 0); by.Total != 2 || len(by.Items) != 1 {
		t.Errorf("by check, one per page: %+v", by)
	}
	if by := GroupProblems(selectProblems(v, problemQuery{}), levelHostGroup, 0, 0); by.Total != 6 {
		t.Errorf("by host group: %d groups", by.Total)
	}
}
