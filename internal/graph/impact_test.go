// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestAnalyze_RootCauseAndBusinessImpactPropagation(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "router-1", BusinessImpact: domain.ImpactMedium},
		{Name: "payment-gw", Parents: []string{"router-1"}, BusinessImpact: domain.ImpactHigh},
		{Name: "checkout-worker", Parents: []string{"payment-gw"}, BusinessImpact: domain.ImpactCritical},
		{Name: "web-01", Parents: []string{"router-1"}, BusinessImpact: domain.ImpactMedium},
	}
	servicesCfg := []domain.Service{
		{HostName: "payment-gw", Description: "Gateway Link", BusinessImpact: domain.ImpactHigh},
		{HostName: "biz", Description: "Checkout Flow", BPRule: "payment-gw,Gateway Link", BusinessImpact: domain.ImpactCritical},
	}
	bpDeps := map[domain.ServiceKey][]bprule.NodeID{
		{HostName: "biz", Description: "Checkout Flow"}: {{HostName: "payment-gw", ServiceDesc: "Gateway Link"}},
	}

	g := New(hostsCfg, servicesCfg, nil, nil, bpDeps)

	hosts := map[string]*domain.HostStatus{
		"router-1":        {Name: "router-1", State: domain.HostUp, BusinessImpact: domain.ImpactMedium},
		"payment-gw":      {Name: "payment-gw", State: domain.HostDown, BusinessImpact: domain.ImpactHigh},
		"checkout-worker": {Name: "checkout-worker", State: domain.HostDown, BusinessImpact: domain.ImpactCritical},
		"web-01":          {Name: "web-01", State: domain.HostUp, BusinessImpact: domain.ImpactMedium},
	}
	services := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "payment-gw", Description: "Gateway Link"}: {HostName: "payment-gw", Description: "Gateway Link", State: domain.ServiceCritical, BusinessImpact: domain.ImpactHigh},
		{HostName: "biz", Description: "Checkout Flow"}:       {HostName: "biz", Description: "Checkout Flow", State: domain.ServiceCritical, BusinessImpact: domain.ImpactCritical},
	}

	Analyze(g, hosts, services)

	gw := hosts["payment-gw"]
	if !gw.IsProblem || gw.IsImpact {
		t.Fatalf("expected payment-gw to be root problem, got problem=%v impact=%v", gw.IsProblem, gw.IsImpact)
	}
	if gw.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected payment-gw effective BI=5 (escalated from checkout-worker & Checkout Flow), got %d", gw.EffectiveBusinessImpact)
	}
	if len(gw.Impacts) != 3 {
		t.Fatalf("expected 3 impacted items under payment-gw, got %v", gw.Impacts)
	}

	cw := hosts["checkout-worker"]
	if cw.State != domain.HostUnreachable {
		t.Fatalf("expected checkout-worker UNREACHABLE, got %s", cw.State)
	}
	if !cw.IsImpact || cw.IsProblem || len(cw.SourceProblems) != 1 || cw.SourceProblems[0] != "payment-gw" {
		t.Fatalf("unexpected checkout-worker impact state: %+v", cw)
	}

	biz := services[domain.ServiceKey{HostName: "biz", Description: "Checkout Flow"}]
	if !biz.IsImpact || biz.IsProblem || len(biz.SourceProblems) != 1 || biz.SourceProblems[0] != "payment-gw" {
		t.Fatalf("unexpected biz service impact state: %+v", biz)
	}
}

func TestAnalyze_CycleSafety(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "a", Parents: []string{"b"}},
		{Name: "b", Parents: []string{"a"}},
	}
	g := New(hostsCfg, nil, nil, nil, nil)
	hosts := map[string]*domain.HostStatus{
		"a": {Name: "a", State: domain.HostDown, BusinessImpact: domain.ImpactMedium},
		"b": {Name: "b", State: domain.HostDown, BusinessImpact: domain.ImpactMedium},
	}
	Analyze(g, hosts, nil)
	if !hosts["a"].IsProblem || !hosts["b"].IsProblem {
		t.Fatalf("expected cycle nodes without healthy root to surface as problems: a=%+v b=%+v", hosts["a"], hosts["b"])
	}
}

func TestParentsOf_DefensiveCopy(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "router-1"},
		{Name: "web-01", Parents: []string{"router-1"}},
	}
	g := New(hostsCfg, nil, nil, nil, nil)
	p1 := g.ParentsOf("web-01")
	if len(p1) != 1 || p1[0] != "router-1" {
		t.Fatalf("unexpected parents: %v", p1)
	}
	p1[0] = "MUTATED"
	p2 := g.ParentsOf("web-01")
	if len(p2) != 1 || p2[0] != "router-1" {
		t.Fatalf("ParentsOf leaked internal slice: got %v, want [router-1]", p2)
	}
	if got := g.ParentsOf("router-1"); got != nil {
		t.Fatalf("expected nil parents for root host, got %v", got)
	}
}

func TestAnalyze_ChangedServicesSortedDeterministically(t *testing.T) {
	hostsCfg := []domain.Host{{Name: "a"}, {Name: "b"}}
	servicesCfg := []domain.Service{
		{HostName: "b", Description: "Z"},
		{HostName: "a", Description: "B"},
		{HostName: "a", Description: "A"},
	}
	g := New(hostsCfg, servicesCfg, nil, nil, nil)
	hosts := map[string]*domain.HostStatus{
		"a": {Name: "a", State: domain.HostUp},
		"b": {Name: "b", State: domain.HostUp},
	}
	services := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "b", Description: "Z"}: {HostName: "b", Description: "Z", State: domain.ServiceCritical},
		{HostName: "a", Description: "B"}: {HostName: "a", Description: "B", State: domain.ServiceCritical},
		{HostName: "a", Description: "A"}: {HostName: "a", Description: "A", State: domain.ServiceCritical},
	}
	res := Analyze(g, hosts, services)
	want := []domain.ServiceKey{
		{HostName: "a", Description: "A"},
		{HostName: "a", Description: "B"},
		{HostName: "b", Description: "Z"},
	}
	if len(res.ChangedServices) != len(want) {
		t.Fatalf("expected %d changed services, got %v", len(want), res.ChangedServices)
	}
	for i := range want {
		if res.ChangedServices[i] != want[i] {
			t.Fatalf("ChangedServices[%d] = %+v, want %+v (full=%+v)", i, res.ChangedServices[i], want[i], res.ChangedServices)
		}
	}
}
