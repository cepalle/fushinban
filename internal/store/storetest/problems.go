// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// testRootProblemsPage checks that the whole state is searched and counted, in the order of
// store.CompareProblems, even with more problems than a page may hold.
func testRootProblemsPage(t *testing.T, st FullStore) {
	ctx := context.Background()
	const noise = store.MaxProblemPage + 50
	hosts := []domain.HostStatus{
		{Name: "gw-down", State: domain.HostDown, IsProblem: true, EffectiveBusinessImpact: 5, Realm: "Europe", Output: "timeout"},
		{Name: "gw-cut", State: domain.HostUnreachable, IsProblem: true, EffectiveBusinessImpact: 5, Realm: "US", InDowntime: true},
		{Name: "gw-impact", State: domain.HostDown, IsProblem: false, EffectiveBusinessImpact: 5, Realm: "US"},
		{Name: "gw-up", State: domain.HostUp, EffectiveBusinessImpact: 5, Realm: "US"},
		{Name: "app", State: domain.HostUp, Realm: "Europe"},
	}
	services := []domain.ServiceStatus{
		{HostName: "app", Description: "Warn", State: domain.ServiceWarning, IsProblem: true, EffectiveBusinessImpact: 5, Realm: "Europe"},
		{HostName: "app", Description: "Unknown", State: domain.ServiceUnknown, IsProblem: true, EffectiveBusinessImpact: 5, Realm: "Europe", Acknowledged: true},
		{HostName: "app", Description: "Login", State: domain.ServiceCritical, IsProblem: true, EffectiveBusinessImpact: 5, Realm: "Europe", Output: "password hunter2 refused 100%"},
		{HostName: "app", Description: "last_one", State: domain.ServiceCritical, IsProblem: true, EffectiveBusinessImpact: 0, Realm: "Asia", Impacts: []string{"web"}},
	}
	for i := range noise {
		services = append(services, domain.ServiceStatus{
			HostName: "app", Description: fmt.Sprintf("noise %04d", i), State: domain.ServiceWarning,
			IsProblem: true, EffectiveBusinessImpact: 1, Realm: "Europe",
		})
	}
	if err := st.SyncSchedulerState(ctx, "scheduler-1", hosts, services); err != nil {
		t.Fatalf("SyncSchedulerState: %v", err)
	}

	hide := func(s string) string { return strings.ReplaceAll(s, "hunter2", "***") }
	worst := []string{"gw-down/", "app/Login", "gw-cut/", "app/Unknown", "app/Warn"}
	for _, tc := range []struct {
		name   string
		filter store.ProblemFilter
		total  int
		want   []string
	}{
		{"worst first", store.ProblemFilter{Limit: 5}, noise + 6, worst},
		{"second page", store.ProblemFilter{Limit: 2, Offset: 2}, noise + 6, worst[2:4]},
		{"beyond a full page", store.ProblemFilter{Limit: 2, Offset: noise + 5}, noise + 6, []string{"app/last_one"}},
		{"past the end", store.ProblemFilter{Limit: 2, Offset: noise + 6}, noise + 6, nil},
		{"the least important is found", store.ProblemFilter{Query: " LAST_one "}, 1, []string{"app/last_one"}},
		{"wildcards are plain text", store.ProblemFilter{Query: "100%"}, 1, []string{"app/Login"}},
		{"realm", store.ProblemFilter{Realm: "us"}, 1, []string{"gw-cut/"}},
		{"query matches realm", store.ProblemFilter{Query: "asia"}, 1, []string{"app/last_one"}},
		{"query matches state", store.ProblemFilter{Query: "unreachable"}, 1, []string{"gw-cut/"}},
		{"realm and query", store.ProblemFilter{Realm: "ASIA", Query: "app"}, 1, []string{"app/last_one"}},
		{"state of a host", store.ProblemFilter{State: "unreachable"}, 1, []string{"gw-cut/"}},
		{"state of a service", store.ProblemFilter{State: " CRITICAL "}, 2, []string{"app/Login", "app/last_one"}},
		{"state of no problem", store.ProblemFilter{State: "UP"}, 0, nil},
		{"unhandled", store.ProblemFilter{UnhandledOnly: true, Limit: 3}, noise + 4, []string{"gw-down/", "app/Login", "app/Warn"}},
		{"secret seen", store.ProblemFilter{Query: "hunter2"}, 1, []string{"app/Login"}},
		{"secret hidden", store.ProblemFilter{Query: "hunter2", Redact: hide}, 0, nil},
		{"text beside a secret", store.ProblemFilter{Query: "refused", Redact: hide}, 1, []string{"app/Login"}},
		{"page of a redacted search", store.ProblemFilter{Query: "app", Redact: hide, Limit: 2, Offset: 1}, noise + 4, []string{"app/Unknown", "app/Warn"}},
		{"nothing in scope", store.ProblemFilter{AllowedHosts: []string{}}, 0, nil},
		{"scope", store.ProblemFilter{
			AllowedHosts:    []string{"gw-cut"},
			AllowedServices: []domain.ServiceKey{{HostName: "app", Description: "Warn"}},
		}, 2, []string{"gw-cut/", "app/Warn"}},
	} {
		page, total, err := st.ListRootProblemsPage(ctx, tc.filter)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, p := range page {
			got = append(got, p.HostName+"/"+p.ServiceDesc)
		}
		if total != tc.total || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %d in all, %v; want %d, %v", tc.name, total, got, tc.total, tc.want)
		}
	}
	page, _, err := st.ListRootProblemsPage(ctx, store.ProblemFilter{Query: "last_one"})
	if err != nil || len(page) != 1 || !slices.Equal(page[0].Impacts, []string{"web"}) || page[0].Realm != "Asia" {
		t.Errorf("fields of a problem: %+v, %v", page, err)
	}
	ov, err := st.GetOverview(ctx)
	if err != nil || ov.RootProblems != noise+6 || len(ov.TopImpacts) != store.MaxTopImpacts || ov.TopImpacts[0].HostName != "gw-down" {
		t.Errorf("overview: %d root problems, %d shown, %v", ov.RootProblems, len(ov.TopImpacts), err)
	}
}
