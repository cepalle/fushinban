// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
)

func TestTopologyPure_ParseParams(t *testing.T) {
	q, errMsg := parseImpactGraphQueryParams(" web01 ", "99", "5000", " Europe ", "true")
	if errMsg != "" || q.root != "web01" || q.radius != maxImpactRadius || q.maxNodes != maxImpactMaxNodes || q.realm != "Europe" || !q.problemsOnly {
		t.Fatalf("unexpected clamped params: %+v err=%q", q, errMsg)
	}
	if q1, err1 := parseImpactGraphQueryParams("", "", "", "", "1"); err1 != "" || !q1.problemsOnly {
		t.Fatalf("problems_only=1: got %+v err=%q", q1, err1)
	}
	if q0, err0 := parseImpactGraphQueryParams("", "", "", "", "false"); err0 != "" || q0.problemsOnly {
		t.Fatalf("problems_only=false: got %+v err=%q", q0, err0)
	}
	if _, errMsg = parseImpactGraphQueryParams("", "-1", "", "", ""); errMsg == "" {
		t.Fatal("expected error for negative radius")
	}
	if _, errMsg = parseImpactGraphQueryParams("", "", "0", "", ""); errMsg == "" {
		t.Fatal("expected error for zero max_nodes")
	}
	if _, errMsg = parseImpactGraphQueryParams("", "", "", "", "maybe"); errMsg == "" {
		t.Fatal("expected error for non-boolean problems_only")
	}
}

func TestTopologyPure_FilterImpactNodes(t *testing.T) {
	nodes := []impactNodeDTO{
		{ID: "host:eu-ok", Realm: "Europe", IsProblem: false, IsImpact: false},
		{ID: "host:eu-prob", Realm: "Europe", IsProblem: true, IsImpact: false},
		{ID: "host:eu-imp", Realm: "Europe", IsProblem: false, IsImpact: true},
		{ID: "host:us-prob", Realm: "US", IsProblem: true, IsImpact: false},
	}

	cases := []struct {
		name         string
		realm        string
		problemsOnly bool
		wantIDs      []string
	}{
		{"none", "", false, []string{"host:eu-ok", "host:eu-prob", "host:eu-imp", "host:us-prob"}},
		{"realm case-insensitive", "europe", false, []string{"host:eu-ok", "host:eu-prob", "host:eu-imp"}},
		{"problems only", "", true, []string{"host:eu-prob", "host:eu-imp", "host:us-prob"}},
		{"realm and problems only", "Europe", true, []string{"host:eu-prob", "host:eu-imp"}},
		{"unknown realm", "APAC", false, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filterImpactNodes(nodes, tc.realm, tc.problemsOnly)
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("got %d nodes (%+v), want %v", len(got), got, tc.wantIDs)
			}
			for i, want := range tc.wantIDs {
				if got[i].ID != want {
					t.Errorf("got[%d].ID = %q, want %q", i, got[i].ID, want)
				}
			}
		})
	}
}

func TestTopologyPure_RootedBFSAndExpansion(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "gw"},
		{Name: "app"},
		{Name: "db"},
	}
	svcs := []domain.ServiceStatus{
		{HostName: "app", Description: "HTTP"},
	}
	edges := []graph.Edge{
		{
			From: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "gw"},
			To:   graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "app"},
			Kind: "parent",
		},
		{
			From: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "app"},
			To:   graph.GraphNodeID{ObjectType: domain.ObjectService, HostName: "app", ServiceDesc: "HTTP"},
			Kind: "hosts",
		},
		{
			From: graph.GraphNodeID{ObjectType: domain.ObjectService, HostName: "app", ServiceDesc: "HTTP"},
			To:   graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "db"},
			Kind: "dep",
		},
	}
	adj := buildImpactAdjacency(edges)
	nodes, nodeIndex := buildImpactNodeDTOs(hosts, svcs)

	// Radius 1 from unprefixed "gw" includes gw and app only.
	kept, trunc := selectRootedImpactSubgraph("gw", 1, 10, nodes, nodeIndex, adj)
	if trunc || len(kept) != 2 {
		t.Fatalf("radius 1: got len=%d trunc=%v, want 2/false", len(kept), trunc)
	}
	// Radius 3 capped at maxNodes=2 truncates cleanly.
	keptCap, truncCap := selectRootedImpactSubgraph("gw", 3, 2, nodes, nodeIndex, adj)
	if !truncCap || len(keptCap) != 2 {
		t.Fatalf("capped BFS: got len=%d trunc=%v, want 2/true", len(keptCap), truncCap)
	}
	// Expansion finds missing host "app" and service "app/HTTP" within radius 2 from "gw".
	missingHosts, missingSvcs := planImpactGraphExpansion("gw", 2, 10, adj, map[string]bool{"gw": true}, map[string]bool{})
	if len(missingHosts) != 1 || missingHosts[0] != "app" {
		t.Fatalf("missingHosts = %v, want [app]", missingHosts)
	}
	if len(missingSvcs) != 1 || missingSvcs[0] != (domain.ServiceKey{HostName: "app", Description: "HTTP"}) {
		t.Fatalf("missingSvcs = %v, want [app/HTTP]", missingSvcs)
	}
	filteredEdges := filterGraphEdgesByNodes(edges, kept)
	if len(filteredEdges) != 1 || filteredEdges[0].From != "host:gw" || filteredEdges[0].To != "host:app" {
		t.Fatalf("unexpected filtered edges: %+v", filteredEdges)
	}
}

func TestSelectImpactNodesFromView_FiltersAndPrioritizes(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "eu-ok-1", Realm: "Europe", State: domain.HostUp},
		{Name: "eu-down-1", Realm: "Europe", State: domain.HostDown, IsProblem: true},
		{Name: "us-down-1", Realm: "US", State: domain.HostDown, IsProblem: true},
	}
	svcs := []domain.ServiceStatus{
		{HostName: "eu-ok-1", Description: "HTTP", Realm: "Europe", State: domain.ServiceOK},
		{HostName: "eu-ok-1", Description: "DB", Realm: "Europe", State: domain.ServiceCritical, IsImpact: true},
	}
	view := newStateView(hosts, svcs, catalog.Everything())

	nodes, total, trunc := selectImpactNodesFromView(view, impactGraphQuery{
		realm:        "europe",
		problemsOnly: true,
		maxNodes:     10,
	})
	if trunc || total != 2 || len(nodes) != 2 {
		t.Fatalf("eu problems: got len=%d total=%d trunc=%v, want 2/2/false", len(nodes), total, trunc)
	}

	// With maxNodes=2 across all Europe nodes (4 total), problems/impacts are kept first.
	prioNodes, prioTotal, prioTrunc := selectImpactNodesFromView(view, impactGraphQuery{
		realm:    "Europe",
		maxNodes: 2,
	})
	if !prioTrunc || prioTotal != 4 || len(prioNodes) != 2 {
		t.Fatalf("eu capped: got len=%d total=%d trunc=%v, want 2/4/true", len(prioNodes), prioTotal, prioTrunc)
	}
	for _, n := range prioNodes {
		if !n.IsProblem && !n.IsImpact {
			t.Fatalf("expected priority node first, got healthy node %+v", n)
		}
	}
}

func TestSelectFilteredRootedImpactSubgraph_KeepsRootAndFiltersBeforeTruncation(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "gw", Realm: "US", State: domain.HostUp},
		{Name: "ok-1", Realm: "Europe", State: domain.HostUp},
		{Name: "ok-2", Realm: "Europe", State: domain.HostUp},
		{Name: "bad-1", Realm: "Europe", State: domain.HostDown, IsProblem: true},
	}
	edges := []graph.Edge{
		{From: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "gw"}, To: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "ok-1"}, Kind: "parent"},
		{From: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "gw"}, To: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "ok-2"}, Kind: "parent"},
		{From: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "ok-1"}, To: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "bad-1"}, Kind: "parent"},
	}
	adj := buildImpactAdjacency(edges)
	nodes, nodeIndex := buildImpactNodeDTOs(hosts, nil)

	// Root "gw" is healthy in US, yet kept; ok-1/ok-2 are filtered out so bad-1 (hop 2) fits inside maxNodes=2.
	kept, total, trunc := selectFilteredRootedImpactSubgraph("gw", 2, 2, "Europe", true, nodes, nodeIndex, adj)
	if trunc || total != 2 || len(kept) != 2 {
		t.Fatalf("rooted filtered: got len=%d total=%d trunc=%v, want 2/2/false", len(kept), total, trunc)
	}
	if kept[0].ID != "host:gw" || kept[1].ID != "host:bad-1" {
		t.Fatalf("unexpected rooted filtered nodes: %+v", kept)
	}
}
