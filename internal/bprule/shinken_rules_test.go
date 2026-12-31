// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"maps"
	"slices"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

// farm knows groups, templates, labels and states. Hosts and services are OK unless said otherwise.
type farm struct {
	*Topology
	states map[string]domain.ServiceState
}

func (f farm) HostState(name string) (domain.HostState, bool) {
	if !slices.Contains(f.Hosts(), name) {
		return domain.HostPending, false
	}
	return domain.HostStateFromExitCode(int(f.states[name])), true
}

func (f farm) ServiceState(host, desc string) (domain.ServiceState, bool) {
	return f.states[host+","+desc], slices.Contains(f.Services(host), desc)
}

func newFarm(states map[string]domain.ServiceState) farm {
	hosts := map[string]domain.Host{
		"web1": {Name: "web1", Templates: []string{"web"}, Labels: []string{"blue"}},
		"web2": {Name: "web2", Templates: []string{"web"}},
		"db1":  {Name: "db1", Labels: []string{"blue"}},
	}
	var services []domain.Service
	for _, name := range slices.Sorted(maps.Keys(hosts)) {
		for _, desc := range []string{"CPU", "HTTP"} {
			if name != "db1" || desc == "CPU" {
				services = append(services, domain.Service{HostName: name, Description: desc, Labels: []string{"of-" + name}})
			}
		}
	}
	topology := NewTopology(maps.Values(hosts), slices.Values(services),
		map[string]domain.HostGroup{"fronts": {Members: []string{"web1", "web2"}}},
		map[string]domain.ServiceGroup{"cpus": {Members: []domain.ServiceKey{{HostName: "db1", Description: "CPU"}, {HostName: "web1", Description: "CPU"}}}})
	return farm{topology, states}
}

func TestSelectorsOfShinken(t *testing.T) {
	f := newFarm(nil)
	for rule, want := range map[string][]string{
		"g:fronts":          {"web1", "web2"},
		"g:fronts,HTTP":     {"web1,HTTP", "web2,HTTP"},
		"g:cpus":            {"db1,CPU", "web1,CPU"},
		"t:web,CPU":         {"web1,CPU", "web2,CPU"},
		"l:blue":            {"db1", "web1"},
		"l:blue,l:of-db1":   {"db1,CPU"},
		"r:^web,r:^H":       {"web1,HTTP", "web2,HTTP"},
		"*,g:cpus":          {"db1,CPU", "web1,CPU"},
		",CPU & web*":       {"db1,CPU", "web1", "web2"},
		"1 of: g:fronts":    {"web1", "web2"},
		"!(web1 | web2)":    {"web1", "web2"},
		"web*,HTTP & db1":   {"db1", "web1,HTTP", "web2,HTTP"},
		"t:nothing-of-that": nil,
	} {
		node, err := Parse(rule)
		if err != nil {
			t.Errorf("%s: %v", rule, err)
			continue
		}
		var got []string
		for _, id := range CompileFor("db1", node, f).Dependencies {
			got = append(got, id.String())
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", rule, got, want)
		}
	}
}

func TestThresholdsOfShinken(t *testing.T) {
	const ok, warning, critical = domain.ServiceOK, domain.ServiceWarning, domain.ServiceCritical
	for _, tc := range []struct {
		rule           string
		web1, web2, db domain.ServiceState
		want           domain.ServiceState
	}{
		{"2 of: web1,CPU & web2,CPU & db1,CPU", ok, ok, critical, ok},
		{"2 of: web1,CPU & web2,CPU & db1,CPU", ok, critical, critical, critical},
		{"2 of: web1,CPU | web2,CPU | db1,CPU", ok, warning, warning, warning},
		{"-1 of: web1,CPU & web2,CPU & db1,CPU", ok, ok, critical, ok},
		{"60% of: *,CPU", ok, ok, critical, ok},
		{"70% of: *,CPU", ok, ok, critical, critical},
		{"3,1,2 of: *,CPU", ok, ok, ok, ok},
		{"3,1,2 of: *,CPU", ok, ok, critical, warning},
		{"3,1,2 of: *,CPU", ok, critical, critical, critical},
		{"!web1,CPU", critical, ok, ok, ok},
		{"!web1,CPU", ok, ok, ok, critical},
		{"!web1,CPU", warning, ok, ok, warning},
		{"web1,CPU | web2,CPU & db1,CPU", critical, ok, warning, warning},
	} {
		f := newFarm(map[string]domain.ServiceState{"web1,CPU": tc.web1, "web2,CPU": tc.web2, "db1,CPU": tc.db})
		node, err := Parse(tc.rule)
		if err != nil {
			t.Errorf("%s: %v", tc.rule, err)
			continue
		}
		if got := CompileFor("db1", node, f).Evaluate(f).State; got != tc.want {
			t.Errorf("%s with %v %v %v: got %v, want %v", tc.rule, tc.web1, tc.web2, tc.db, got, tc.want)
		}
	}
	for _, rule := range []string{"3 of: a & b", "r:(", "a &", "(a"} {
		if _, err := Parse(rule); err == nil {
			t.Errorf("%q is accepted", rule)
		}
	}
}
