// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"slices"
	"testing"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestEdgesOfHostRulesAndLoneServices(t *testing.T) {
	g := New(
		[]domain.Host{{Name: "h"}, {Name: "app", BPRule: "h,s"}},
		[]domain.Service{{HostName: "h", Description: "s"}, {HostName: "h", Description: "alone", IgnoresHost: true}},
		nil, nil,
		map[domain.ServiceKey][]bprule.NodeID{{HostName: "app"}: {{HostName: "h", ServiceDesc: "s"}}},
	)
	edges := g.Edges()
	want := []Edge{
		{From: HostNode("h"), To: ServiceNode("h", "s"), Kind: domain.EdgeKindHostService},
		{From: ServiceNode("h", "s"), To: HostNode("app"), Kind: domain.EdgeKindBPRule},
	}
	if len(edges) != len(want) || !slices.Contains(edges, want[0]) || !slices.Contains(edges, want[1]) {
		t.Fatalf("got %+v, want %+v", edges, want)
	}
}
