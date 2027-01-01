// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
)

func TestTopologyPure_ParseParams(t *testing.T) {
	root, r, m, errMsg := parseImpactGraphQueryParams(" web01 ", "99", "5000")
	if errMsg != "" || root != "web01" || r != maxImpactRadius || m != maxImpactMaxNodes {
		t.Fatalf("unexpected clamped params: root=%q r=%d m=%d err=%q", root, r, m, errMsg)
	}
	if _, _, _, errMsg = parseImpactGraphQueryParams("", "-1", ""); errMsg == "" {
		t.Fatal("expected error for negative radius")
	}
	if _, _, _, errMsg = parseImpactGraphQueryParams("", "", "0"); errMsg == "" {
		t.Fatal("expected error for zero max_nodes")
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
