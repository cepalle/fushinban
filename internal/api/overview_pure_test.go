// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

func TestComputeScopedOverview(t *testing.T) {
	hosts := []domain.HostStatus{
		{
			Name: "host-a", State: domain.HostDown, StateType: domain.StateHard,
			IsProblem: true, EffectiveBusinessImpact: 4, Output: "down token=secret1",
		},
		{
			Name: "host-a-ack", State: domain.HostDown, StateType: domain.StateHard,
			IsProblem: true, Acknowledged: true, EffectiveBusinessImpact: 2, Output: "acked",
		},
		{
			Name: "host-a-imp", State: domain.HostUnreachable, StateType: domain.StateHard,
			IsImpact: true, EffectiveBusinessImpact: 2,
		},
		{
			Name: "host-b", State: domain.HostDown, StateType: domain.StateHard,
			IsProblem: true, EffectiveBusinessImpact: 5, Output: "other-team",
		},
	}
	services := []domain.ServiceStatus{
		{
			HostName: "host-a", Description: "HTTP", State: domain.ServiceCritical, StateType: domain.StateHard,
			IsProblem: true, EffectiveBusinessImpact: 5, BPRule: "a & b", Output: "crit password=hunter2",
		},
		{
			HostName: "host-a", Description: "CPU", State: domain.ServiceOK, StateType: domain.StateHard,
		},
		{
			HostName: "host-b", Description: "DB", State: domain.ServiceCritical, StateType: domain.StateHard,
			IsProblem: true, EffectiveBusinessImpact: 5, Output: "other-db",
		},
		{
			HostName: "host-b", Description: "SHARED", State: domain.ServiceWarning, StateType: domain.StateHard,
			IsProblem: true, InDowntime: true, EffectiveBusinessImpact: 3, Output: "shared warn",
		},
	}

	scope := scopeOfContact(t, "alice", catalog.Objects{
		Contacts: []domain.Contact{{Name: "alice"}},
		Hosts: []domain.Host{
			{Name: "host-a", Contacts: []string{"alice"}},
			{Name: "host-a-ack", Contacts: []string{"alice"}},
			{Name: "host-a-imp", Contacts: []string{"alice"}},
			{Name: "host-b"},
		},
		Services: []domain.Service{
			{HostName: "host-a", Description: "HTTP"},
			{HostName: "host-a", Description: "CPU"},
			{HostName: "host-b", Description: "DB"},
			{HostName: "host-b", Description: "SHARED", Contacts: []string{"alice"}},
		},
	})
	view := newStateView(hosts, services, scope)

	viewerOv := computeScopedOverview(view, "viewer")
	if viewerOv.TotalHosts != 3 || viewerOv.TotalServices != 3 {
		t.Fatalf("totals = %d hosts / %d services, want 3 / 3", viewerOv.TotalHosts, viewerOv.TotalServices)
	}
	if viewerOv.HostsByState["DOWN"] != 2 || viewerOv.HostsByState["UNREACHABLE"] != 1 {
		t.Errorf("HostsByState = %+v", viewerOv.HostsByState)
	}
	if viewerOv.ServicesByState["CRITICAL"] != 1 || viewerOv.ServicesByState["OK"] != 1 || viewerOv.ServicesByState["WARNING"] != 1 {
		t.Errorf("ServicesByState = %+v", viewerOv.ServicesByState)
	}
	if viewerOv.RootProblems != 4 || viewerOv.UnhandledProblems != 2 || viewerOv.ImpactedNodes != 1 || viewerOv.BPRuleServices != 1 {
		t.Errorf("counts = %+v", viewerOv)
	}
	if len(viewerOv.TopImpacts) != 4 {
		t.Fatalf("TopImpacts len = %d, want 4", len(viewerOv.TopImpacts))
	}
	if viewerOv.TopImpacts[0].HostName != "host-a" || viewerOv.TopImpacts[0].ServiceDesc != "HTTP" {
		t.Errorf("highest-impact problem should come first: %+v", viewerOv.TopImpacts[0])
	}
	for _, p := range viewerOv.TopImpacts {
		if p.HostName == "host-b" && p.ServiceDesc != "SHARED" {
			t.Fatalf("out-of-scope problem leaked: %+v", p)
		}
		if strings.Contains(p.Output, "hunter2") || strings.Contains(p.Output, "secret1") {
			t.Errorf("viewer overview leaked secret in TopImpacts: %+v", p)
		}
	}

	opOv := computeScopedOverview(view, "operator")
	if !strings.Contains(opOv.TopImpacts[0].Output, "hunter2") {
		t.Errorf("operator overview should preserve full output, got %q", opOv.TopImpacts[0].Output)
	}

	emptyView := newStateView(nil, nil, scope)
	emptyOv := computeScopedOverview(emptyView, "viewer")
	if emptyOv.TopImpacts == nil || len(emptyOv.TopImpacts) != 0 || emptyOv.HostsByState == nil || emptyOv.ServicesByState == nil {
		t.Errorf("empty overview should use non-nil maps/slices: %+v", emptyOv)
	}
}
