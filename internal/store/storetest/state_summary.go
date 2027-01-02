// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// testStatesOnly checks that StatesOnly reads what StateSummary keeps of the whole rows, no more
// and no less, whatever the database.
func testStatesOnly(t *testing.T, st FullStore) {
	ctx := context.Background()
	at := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	hosts := []domain.HostStatus{
		{
			Name: "gw", DisplayName: "Gateway", Alias: "gateway", Address: "10.0.0.1", Realm: "Europe",
			HostGroups: []string{"network", "edge"}, State: domain.HostDown, StateType: domain.StateHard,
			LastHardState: domain.HostDown, Output: "timeout", LongOutput: "line 1\nline 2",
			Perfdata: []domain.PerfMetric{{Label: "rtt", Value: 3}}, StateHistory: []int{0, 1},
			LastCheck: &at, LastStateChange: &at, LastHardStateChange: &at, ProblemStartedAt: &at,
			Flapping: true, Acknowledged: true, AckComment: "on it", BusinessImpact: 3, EffectiveBusinessImpact: 5,
			IsProblem: true, Impacts: []string{"app", "app/HTTP"},
			Notes: "call the desk", CustomVars: map[string]string{"SITE": "par"},
		},
		{
			Name: "app", Realm: "Europe", HostGroups: []string{"network", "edge"}, Parents: []string{"gw"},
			State: domain.HostUnreachable, IsImpact: true, SourceProblems: []string{"gw"},
		},
	}
	services := []domain.ServiceStatus{
		{
			HostName: "app", Description: "HTTP", DisplayName: "Web", Realm: "Europe", ServiceGroups: []string{"web"},
			State: domain.ServiceCritical, StateType: domain.StateSoft, LastHardState: domain.ServiceOK,
			Output: "refused", LongOutput: "detail", Perfdata: []domain.PerfMetric{{Label: "time", Value: 1}},
			LastCheck: &at, LastStateChange: &at, LastHardStateChange: &at, InDowntime: true, DowntimeDepth: 1, IsImpact: true, SourceProblems: []string{"gw"},
			NotesURL: "https://wiki.example/http", CheckCommand: "check_http",
		},
		{HostName: "app", Description: "Shop", Realm: "Europe", BPRule: "app,HTTP", State: domain.ServiceOK},
	}
	if err := st.SyncSchedulerState(ctx, "scheduler-1", hosts, services); err != nil {
		t.Fatalf("SyncSchedulerState: %v", err)
	}

	wholeHosts, err := st.ListHosts(ctx, store.HostFilter{})
	if err != nil || len(wholeHosts) != len(hosts) {
		t.Fatalf("ListHosts: %d hosts, %v", len(wholeHosts), err)
	}
	gotHosts, err := st.ListHosts(ctx, store.HostFilter{StatesOnly: true})
	if err != nil || len(gotHosts) != len(hosts) {
		t.Fatalf("ListHosts(StatesOnly): %d hosts, %v", len(gotHosts), err)
	}
	for i := range wholeHosts {
		sameSummary(t, wholeHosts[i].StateSummary(), gotHosts[i])
	}

	wholeServices, err := st.ListServices(ctx, store.ServiceFilter{})
	if err != nil || len(wholeServices) != len(services) {
		t.Fatalf("ListServices: %d services, %v", len(wholeServices), err)
	}
	gotServices, err := st.ListServices(ctx, store.ServiceFilter{StatesOnly: true})
	if err != nil || len(gotServices) != len(services) {
		t.Fatalf("ListServices(StatesOnly): %d services, %v", len(gotServices), err)
	}
	for i := range wholeServices {
		sameSummary(t, wholeServices[i].StateSummary(), gotServices[i])
	}
	if h := gotHosts[1]; h.Name != "gw" || h.Output != "timeout" || len(h.Impacts) != 2 || h.LongOutput != "" || h.Perfdata != nil {
		t.Errorf("summary of a host: %+v", h)
	}

	only, err := st.ListServices(ctx, store.ServiceFilter{StatesOnly: true, Query: "http", AllowedHosts: []string{"app"}, Limit: 1})
	if err != nil || len(only) != 1 || only[0].Description != "HTTP" {
		t.Errorf("StatesOnly with other filters: %v, %v", only, err)
	}
}

// sameSummary compares two summaries field by field: an empty list and no list are the same, and
// so are two writings of the same instant.
func sameSummary[T any](t *testing.T, want, got T) {
	t.Helper()
	w, g := reflect.ValueOf(want), reflect.ValueOf(got)
	for i := range w.NumField() {
		name, a, b := w.Type().Field(i).Name, w.Field(i), g.Field(i)
		if a.Kind() == reflect.Slice && a.Len() == 0 && b.Len() == 0 {
			continue
		}
		at, isTime := a.Interface().(*time.Time)
		bt, _ := b.Interface().(*time.Time)
		if isTime && at != nil && bt != nil && at.Equal(*bt) {
			continue
		}
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			t.Errorf("%s: got %v, want %v", name, b.Interface(), a.Interface())
		}
	}
}
