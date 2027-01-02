// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestBuildTopologyFromStatuses(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "web-02", HostGroups: []string{"web", "prod"}, State: domain.HostUp, StateType: domain.StateHard},
		{Name: "web-01", HostGroups: []string{"web"}, State: domain.HostDown, StateType: domain.StateHard},
	}
	services := []domain.ServiceStatus{
		{HostName: "web-01", Description: "HTTP", ServiceGroups: []string{"frontend"}, State: domain.ServiceCritical, StateType: domain.StateHard},
		{HostName: "web-02", Description: "HTTP", ServiceGroups: []string{"frontend"}, State: domain.ServiceOK, StateType: domain.StateHard},
	}

	topo := BuildTopologyFromStatuses(hosts, services)
	if !slices.Equal(topo.Hosts(), []string{"web-01", "web-02"}) {
		t.Fatalf("Hosts = %v", topo.Hosts())
	}
	if !slices.Equal(topo.Services("web-01"), []string{"HTTP"}) {
		t.Fatalf("Services(web-01) = %v", topo.Services("web-01"))
	}
	if members := topo.HostGroupMembers("web"); len(members) != 2 {
		t.Fatalf("HostGroupMembers(web) = %v", members)
	}
	if sg := topo.ServiceGroupMembers("frontend"); len(sg) != 2 {
		t.Fatalf("ServiceGroupMembers(frontend) = %v", sg)
	}

	// Verify compiled rule evaluation over the built topology + HardStateLookup.
	node, err := Parse("1 of: g:frontend")
	if err != nil {
		t.Fatal(err)
	}
	compiled := CompileFor("biz", node, topo)
	lookup := HardStateLookup{
		Topology: topo,
		HostsMap: map[string]*domain.HostStatus{"web-01": &hosts[1], "web-02": &hosts[0]},
		ServicesMap: map[domain.ServiceKey]*domain.ServiceStatus{
			{HostName: "web-01", Description: "HTTP"}: &services[0],
			{HostName: "web-02", Description: "HTTP"}: &services[1],
		},
	}
	eval := compiled.Evaluate(lookup)
	if eval.State != domain.ServiceOK {
		t.Fatalf("eval.State = %v, want OK (explanation=%q)", eval.State, eval.Explanation)
	}
}

func TestBuildScopedTopology(t *testing.T) {
	hosts := []domain.Host{
		{Name: "web-01", Labels: []string{"env=prod"}},
		{Name: "db-01", Labels: []string{"env=prod"}},
	}
	services := []domain.Service{
		{HostName: "web-01", Description: "HTTP"},
		{HostName: "web-01", Description: "Admin"},
		{HostName: "db-01", Description: "PG"},
	}
	hostGroups := []domain.HostGroup{
		{Name: "all-hosts", Members: []string{"web-01", "db-01"}},
		{Name: "db-only", Members: []string{"db-01"}},
	}
	serviceGroups := []domain.ServiceGroup{
		{Name: "mixed-sg", Members: []domain.ServiceKey{
			{HostName: "web-01", Description: "HTTP"},
			{HostName: "db-01", Description: "PG"},
		}},
		{Name: "hidden-sg", Members: []domain.ServiceKey{
			{HostName: "web-01", Description: "Admin"},
		}},
	}

	// Nil predicates keep everything.
	full := BuildScopedTopology(hosts, services, hostGroups, serviceGroups, nil, nil)
	if len(full.Hosts()) != 2 || len(full.HostGroupMembers("db-only")) != 1 || len(full.ServiceGroupMembers("hidden-sg")) != 1 {
		t.Fatalf("unscoped topology dropped objects: hosts=%v", full.Hosts())
	}

	// Scoped predicates keep only web-01 and web-01/HTTP without mutating input slices.
	origHGMembers := slices.Clone(hostGroups[0].Members)
	scoped := BuildScopedTopology(
		hosts, services, hostGroups, serviceGroups,
		func(h string) bool { return h == "web-01" },
		func(h, s string) bool { return h == "web-01" && s == "HTTP" },
	)
	if !slices.Equal(hostGroups[0].Members, origHGMembers) {
		t.Fatal("BuildScopedTopology mutated caller hostGroups slice")
	}
	if !slices.Equal(scoped.Hosts(), []string{"web-01"}) {
		t.Fatalf("scoped Hosts = %v, want [web-01]", scoped.Hosts())
	}
	if !slices.Equal(scoped.Services("web-01"), []string{"HTTP"}) {
		t.Fatalf("scoped Services(web-01) = %v, want [HTTP]", scoped.Services("web-01"))
	}
	if !slices.Equal(scoped.HostGroupMembers("all-hosts"), []string{"web-01"}) {
		t.Fatalf("all-hosts members = %v", scoped.HostGroupMembers("all-hosts"))
	}
	if len(scoped.HostGroupMembers("db-only")) != 0 {
		t.Fatalf("db-only should be omitted, got %v", scoped.HostGroupMembers("db-only"))
	}
	if sg := scoped.ServiceGroupMembers("mixed-sg"); len(sg) != 1 || sg[0] != (NodeID{HostName: "web-01", ServiceDesc: "HTTP"}) {
		t.Fatalf("mixed-sg members = %+v", sg)
	}
	if len(scoped.ServiceGroupMembers("hidden-sg")) != 0 {
		t.Fatalf("hidden-sg should be omitted, got %+v", scoped.ServiceGroupMembers("hidden-sg"))
	}
}

func TestRenderServiceConfig(t *testing.T) {
	tests := []struct {
		name     string
		host     string
		desc     string
		expr     string
		bi       int
		interval int
		wants    []string
	}{
		{
			name:     "defaults_when_empty_or_out_of_range",
			host:     "  ",
			desc:     "",
			expr:     "  web-01,HTTP | web-02,HTTP  ",
			bi:       -1,
			interval: 0,
			wants: []string{
				"host_name               business-services",
				"service_description     Business-Indicator",
				"check_command           bp_rule!web-01,HTTP | web-02,HTTP",
				"business_impact         5",
				"check_interval          60",
			},
		},
		{
			name:     "impact_above_5_defaults_to_5",
			host:     "biz-core",
			desc:     "Payments",
			expr:     "pay-01,Checkout",
			bi:       9,
			interval: 30,
			wants: []string{
				"host_name               biz-core",
				"service_description     Payments",
				"check_command           bp_rule!pay-01,Checkout",
				"business_impact         5",
				"check_interval          30",
			},
		},
		{
			name:     "zero_business_impact_preserved",
			host:     "biz-core",
			desc:     "LowPrio",
			expr:     "dev-01,Ping",
			bi:       0,
			interval: 120,
			wants: []string{
				"business_impact         0",
				"check_interval          120",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := RenderServiceConfig(tc.host, tc.desc, tc.expr, tc.bi, tc.interval)
			for _, w := range tc.wants {
				if !strings.Contains(cfg, w) {
					t.Errorf("cfg missing %q:\n%s", w, cfg)
				}
			}
		})
	}
}

func TestResolveReferences_AllSelectorsAndGlobs(t *testing.T) {
	hosts := []domain.Host{
		{Name: "web-1", HostGroups: []string{"web"}, Labels: []string{"tier=front"}, Templates: []string{"linux-host"}},
		{Name: "web-2", HostGroups: []string{"web"}, Labels: []string{"tier=front"}, Templates: []string{"linux-host"}},
		{Name: "web-3", HostGroups: []string{"canary"}, Labels: []string{"tier=canary"}},
		{Name: "app*1", HostGroups: []string{"special"}},
		{Name: "biz"},
	}
	services := []domain.Service{
		{HostName: "web-1", Description: "HTTP", ServiceGroups: []string{"frontend"}, Labels: []string{"role=edge"}},
		{HostName: "web-2", Description: "HTTP", ServiceGroups: []string{"frontend"}, Labels: []string{"role=edge"}},
		{HostName: "web-3", Description: "HTTP"},
		{HostName: "app*1", Description: "API"},
		{HostName: "biz", Description: "SelfCheck"},
	}
	hGroups := []domain.HostGroup{
		{Name: "web", Members: []string{"web-1", "web-2"}},
		{Name: "canary", Members: []string{"web-3"}},
	}
	sGroups := []domain.ServiceGroup{
		{Name: "frontend", Members: []domain.ServiceKey{
			{HostName: "web-1", Description: "HTTP"},
			{HostName: "web-2", Description: "HTTP"},
		}},
	}
	topo := BuildScopedTopology(hosts, services, hGroups, sGroups, nil, nil)

	// Nil node returns non-nil empty map.
	if empty := ResolveReferences("biz", nil, topo); empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty map for nil node, got %#v", empty)
	}

	expr := `g:web & g:frontend & h:canary & l:tier=front & t:linux-host & web-[1-2],HTTP & app\*1,API & web-1,HTTP & ,SelfCheck & g:missing`
	node, err := Parse(expr)
	if err != nil {
		t.Fatalf("Parse(%q): %v", expr, err)
	}
	got := ResolveReferences("biz", node, topo)

	want := map[string][]NodeID{
		"g:web":          {{HostName: "web-1"}, {HostName: "web-2"}},
		"g:frontend":     {{HostName: "web-1", ServiceDesc: "HTTP"}, {HostName: "web-2", ServiceDesc: "HTTP"}},
		"h:canary":       {{HostName: "web-3"}},
		"l:tier=front":   {{HostName: "web-1"}, {HostName: "web-2"}},
		"t:linux-host":   {{HostName: "web-1"}, {HostName: "web-2"}},
		"web-[1-2],HTTP": {{HostName: "web-1", ServiceDesc: "HTTP"}, {HostName: "web-2", ServiceDesc: "HTTP"}},
		`app\*1,API`:     {{HostName: "app*1", ServiceDesc: "API"}},
		"web-1,HTTP":     {{HostName: "web-1", ServiceDesc: "HTTP"}},
		",SelfCheck":     {{HostName: "biz", ServiceDesc: "SelfCheck"}},
		"g:missing":      {},
	}
	if len(got) != len(want) {
		t.Fatalf("ResolveReferences keys = %d, want %d: %+v", len(got), len(want), got)
	}
	for k, wantIDs := range want {
		gotIDs, ok := got[k]
		if !ok {
			t.Errorf("missing key %q in resolved refs", k)
			continue
		}
		if gotIDs == nil {
			t.Errorf("resolved_refs[%q] must be non-nil slice", k)
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Errorf("resolved_refs[%q] = %+v, want %+v", k, gotIDs, wantIDs)
		}
	}
}
