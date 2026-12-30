// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestServiceParentsAndSoftStateDeps(t *testing.T) {
	hosts := []domain.Host{{Name: "h1"}}
	svcs := []domain.Service{
		{HostName: "h1", Description: "DB", BusinessImpact: domain.ImpactLow},
		{HostName: "h1", Description: "API", Parents: []domain.ServiceKey{{HostName: "h1", Description: "DB"}}, BusinessImpact: domain.ImpactCritical},
		{HostName: "h1", Description: "Worker", BusinessImpact: domain.ImpactMedium},
	}
	svcDeps := []domain.ServiceDependency{{
		HostName:                    "h1",
		ServiceDescription:          "DB",
		DependentHostName:           "h1",
		DependentServiceDescription: "Worker",
		NotificationFailureCriteria: []string{"c"},
	}}
	g := New(hosts, svcs, nil, svcDeps, nil)

	// Verify service.parents edge exists as EdgeKindParent.
	foundParentEdge := false
	for _, e := range g.Edges() {
		if e.Kind == domain.EdgeKindParent && e.From == ServiceNode("h1", "DB") && e.To == ServiceNode("h1", "API") {
			foundParentEdge = true
		}
	}
	if !foundParentEdge {
		t.Fatal("expected EdgeKindParent from h1/DB to h1/API")
	}

	hostSt := map[string]*domain.HostStatus{
		"h1": {Name: "h1", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard},
	}
	svcSt := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "h1", Description: "DB"}:     {HostName: "h1", Description: "DB", State: domain.ServiceCritical, LastHardState: domain.ServiceOK, StateType: domain.StateSoft, BusinessImpact: domain.ImpactLow},
		{HostName: "h1", Description: "API"}:    {HostName: "h1", Description: "API", State: domain.ServiceCritical, LastHardState: domain.ServiceCritical, StateType: domain.StateHard, BusinessImpact: domain.ImpactCritical},
		{HostName: "h1", Description: "Worker"}: {HostName: "h1", Description: "Worker", State: domain.ServiceCritical, LastHardState: domain.ServiceCritical, StateType: domain.StateHard, BusinessImpact: domain.ImpactMedium},
	}

	// SoftStateDependencies=false: conditional dep DB->Worker uses DB.LastHardState (OK) so Worker is NOT impacted.
	softFalse := false
	g.SetSoftStateDependencies(&softFalse)
	Analyze(g, hostSt, svcSt)
	if svcSt[domain.ServiceKey{HostName: "h1", Description: "Worker"}].IsImpact {
		t.Fatal("expected Worker NOT impacted via conditional dep while DB is only SOFT critical and SoftStateDependencies=false")
	}
	// Unconditional service parent edge DB->API still marks API impacted and propagates BI to DB.
	if !svcSt[domain.ServiceKey{HostName: "h1", Description: "API"}].IsImpact {
		t.Fatal("expected API impacted via service.parents edge")
	}
	if svcSt[domain.ServiceKey{HostName: "h1", Description: "DB"}].EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected DB EffectiveBusinessImpact=Critical propagated from API, got %d", svcSt[domain.ServiceKey{HostName: "h1", Description: "DB"}].EffectiveBusinessImpact)
	}
}
