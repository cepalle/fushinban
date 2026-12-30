// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave7_SoftStateDependenciesAndServiceParents(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	softFalse := false
	softTrue := true

	masterSoft := &domain.HostStatus{Name: "master", State: domain.HostDown, LastHardState: domain.HostUp, StateType: domain.StateSoft}
	child := &domain.HostStatus{Name: "child", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard}
	deps := []domain.HostDependency{{
		HostName:                    "master",
		DependentHostName:           "child",
		ExecutionFailureCriteria:    []string{"d"},
		NotificationFailureCriteria: []string{"d"},
	}}

	ctxHardOnly := EvalContext{
		Now:                   now,
		HostDependencies:      deps,
		HostStates:            map[string]*domain.HostStatus{"master": masterSoft, "child": child},
		SoftStateDependencies: &softFalse,
	}
	if ctxHardOnly.IsExecutionSuppressed(domain.ObjectHost, "child", "", now) {
		t.Fatal("expected SOFT master NOT to suppress when SoftStateDependencies=false")
	}

	ctxSoft := ctxHardOnly
	ctxSoft.SoftStateDependencies = &softTrue
	if !ctxSoft.IsExecutionSuppressed(domain.ObjectHost, "child", "", now) {
		t.Fatal("expected SOFT master to suppress when SoftStateDependencies=true")
	}

	// Service parents: suppress when ALL parents are in problem state.
	p1 := domain.ServiceKey{HostName: "h1", Description: "DB"}
	p2 := domain.ServiceKey{HostName: "h1", Description: "Cache"}
	ch := domain.ServiceKey{HostName: "h1", Description: "API"}
	svcStates := map[domain.ServiceKey]*domain.ServiceStatus{
		p1: {HostName: "h1", Description: "DB", State: domain.ServiceCritical, LastHardState: domain.ServiceCritical, StateType: domain.StateHard},
		p2: {HostName: "h1", Description: "Cache", State: domain.ServiceOK, LastHardState: domain.ServiceOK, StateType: domain.StateHard},
		ch: {HostName: "h1", Description: "API", State: domain.ServiceOK, LastHardState: domain.ServiceOK, StateType: domain.StateHard},
	}
	ctxSvc := EvalContext{
		Now:            now,
		ServiceStates:  svcStates,
		ServiceParents: map[domain.ServiceKey][]domain.ServiceKey{ch: {p1, p2}},
	}
	if ctxSvc.IsServiceParentSuppressed("h1", "API") {
		t.Fatal("expected API NOT suppressed while one parent (Cache) is OK")
	}
	svcStates[p2].State = domain.ServiceCritical
	svcStates[p2].LastHardState = domain.ServiceCritical
	if !ctxSvc.IsExecutionSuppressed(domain.ObjectService, "h1", "API", now) {
		t.Fatal("expected API execution suppressed when all parents are CRITICAL")
	}
}

func TestWave7_StalkingOptionUpperNPreserved(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	// stalking_options = ["N"] must NOT disable stalking as "none",
	// and must NOT stalk plain output changes for "o" state.
	cfg := domain.Host{Name: "h1", MaxCheckAttempts: 1, StalkingOptions: []string{"N"}}
	st := &domain.HostStatus{Name: "h1", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard, Output: "old"}
	out := ApplyHostCheck(st, cfg, domain.CheckResult{ObjectType: domain.ObjectHost, HostName: "h1", ExitCode: 0, Output: "new", CheckTime: now}, EvalContext{Now: now})
	if out.HistoryEntry != nil {
		t.Fatalf("expected no state-change stalking entry when only 'N' is set, got %+v", out.HistoryEntry)
	}
	if !domain.StalkingOptionAllowed(cfg.StalkingOptions, "N") {
		t.Fatal("expected StalkingOptionAllowed(['N'], 'N') = true")
	}
}
