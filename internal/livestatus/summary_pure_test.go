// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestQueryNeedsFullRow(t *testing.T) {
	cases := []struct {
		name     string
		query    string
		wantFull bool
	}{
		// Summary-only queries (StatesOnly: true).
		{"hosts_default", "GET hosts\n", false},
		{"hosts_summary_cols", "GET hosts\nColumns: name state state_type alias address realm output acknowledged in_downtime flapping is_problem is_impact last_check last_state_change last_hard_state_change contacts contact_groups\n", false},
		{"hosts_summary_stats", "GET hosts\nFilter: realm = Europe\nStats: state = 0\nStats: state = 1\nStatsGroupBy: realm\n", false},
		{"services_default", "GET services\n", false},
		{"services_summary_cols", "GET services\nColumns: host_name description display_name realm groups state state_name state_type last_hard_state last_hard_state_change output bp_rule business_impact effective_business_impact is_problem is_impact source_problems impacts\n", false},
		{"services_summary_stats", "GET services\nStats: state = 0\nStats: state = 2\nStatsGroupBy: state\n", false},
		{"hostgroups_all", "GET hostgroups\nColumns: name num_hosts num_services_crit\n", false},
		{"servicegroups_all", "GET servicegroups\nColumns: name num_services worst_service_state\n", false},
		{"status_all", "GET status\nColumns: total_hosts total_services root_problems\n", false},
		{"hostsbygroup_summary", "GET hostsbygroup\nColumns: name state hostgroup_name\n", false},
		{"servicesbygroup_summary", "GET servicesbygroup\nColumns: host_name description state servicegroup_name\n", false},
		{"servicesbyhostgroup_summary", "GET servicesbyhostgroup\nColumns: host_name description state hostgroup_name\n", false},

		// Full-row queries (StatesOnly: false).
		{"hosts_check_command_col", "GET hosts\nColumns: name check_command\n", true},
		{"hosts_custom_vars_col", "GET hosts\nColumns: name custom_variables\n", true},
		{"hosts_long_output_filter", "GET hosts\nColumns: name\nFilter: long_plugin_output ~ err\n", true},
		{"hosts_latency_sort", "GET hosts\nColumns: name\nSort: latency desc\n", true},
		{"hosts_latency_stats_agg", "GET hosts\nStats: avg latency\n", true},
		{"hosts_scheduler_groupby", "GET hosts\nStats: state = 0\nStatsGroupBy: scheduler_name\n", true},
		{"services_perf_data", "GET services\nColumns: host_name description perf_data\n", true},
		{"services_bp_explanation", "GET services\nColumns: host_name description bp_explanation\n", true},
		{"services_attempt_filter", "GET services\nFilter: attempt >= 2\nStats: state = 2\n", true},
		{"hostsbygroup_check_command", "GET hostsbygroup\nColumns: name hostgroup_name check_command\n", true},
		{"servicesbygroup_perf_data", "GET servicesbygroup\nColumns: host_name description servicegroup_name perf_data\n", true},
		{"servicesbyhostgroup_notifications", "GET servicesbyhostgroup\nColumns: host_name description notifications_enabled\n", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q, err := parseQuery(tc.query)
			if err != nil {
				t.Fatalf("parseQuery(%q): %v", tc.query, err)
			}
			if got := queryNeedsFullRow(q); got != tc.wantFull {
				t.Errorf("queryNeedsFullRow(%q) = %v, want %v", tc.query, got, tc.wantFull)
			}
		})
	}
}

func TestRowView_ExactParityWithMapRecord(t *testing.T) {
	now := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	earlier := now.Add(-10 * time.Minute)
	next := now.Add(5 * time.Minute)

	catJSON, err := json.Marshal(map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}},
		"hosts":    []domain.Host{{Name: "web-01", Contacts: []string{"alice"}, ContactGroups: []string{"ops"}}},
		"services": []domain.Service{{HostName: "web-01", Description: "HTTP", Contacts: []string{"alice"}, ContactGroups: []string{"ops"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Read(strings.NewReader(string(catJSON)))
	if err != nil {
		t.Fatal(err)
	}
	cc := contactColumns{catalog: cat, wanted: true}

	h := domain.HostStatus{
		Name: "web-01", Alias: "Web 01", Address: "10.0.0.1", Realm: "Europe",
		HostGroups: []string{"web"}, Parents: []string{"gw-01"},
		State: domain.HostDown, StateType: domain.StateHard, Attempt: 3, MaxAttempts: 3,
		Output: "CRITICAL password=secret123", LongOutput: "detail token=xyz999",
		Perfdata: []domain.PerfMetric{{Label: "rta", Value: 12.5}}, PerfdataRaw: "rta=12.5ms",
		LatencyMs: 4.5, ExecutionTimeMs: 18.2,
		LastCheck: &now, NextCheck: &next, LastStateChange: &earlier, LastHardStateChange: &earlier,
		LastHardState: domain.HostDown, Acknowledged: true, InDowntime: true, DowntimeDepth: 2,
		Flapping: true, ActiveChecksEnabled: true, PassiveChecksEnabled: false, NotificationsEnabled: true,
		CheckCommand: "check_icmp!secret", EventHandler: "restart_web!secret", EventHandlerEnabled: true,
		ActiveModulations: []string{"night"}, BusinessImpact: 4, EffectiveBusinessImpact: 5,
		IsProblem: true, IsImpact: false, SourceProblems: []string{"gw-01"}, Impacts: []string{"web-01/HTTP"},
		SchedulerName: "sched-1", CustomVars: map[string]string{"ENV": "prod", "PASS": "topsecret"},
	}

	svc := domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", DisplayName: "HTTP Front", Realm: "Europe",
		ServiceGroups: []string{"http"}, State: domain.ServiceCritical, StateType: domain.StateHard,
		Attempt: 2, MaxAttempts: 3, Output: "CRITICAL token=secret456", LongOutput: "body password=abc",
		Perfdata: []domain.PerfMetric{{Label: "time", Value: 0.3}}, PerfdataRaw: "time=0.3s",
		LatencyMs: 2.1, ExecutionTimeMs: 9.8,
		LastCheck: &now, NextCheck: &next, LastStateChange: &earlier, LastHardStateChange: &earlier,
		LastHardState: domain.ServiceCritical, Acknowledged: false, InDowntime: true, DowntimeDepth: 1,
		Flapping: false, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: false,
		BPRule: "web-01,HTTP", BPExplanation: "HTTP critical", CheckCommand: "check_http!secret",
		EventHandler: "ev!secret", EventHandlerEnabled: true, ActiveModulations: []string{"work"},
		BusinessImpact: 3, EffectiveBusinessImpact: 4, IsProblem: true, IsImpact: true,
		SourceProblems: []string{"web-01"}, Impacts: []string{"app/Shop"},
		SchedulerName: "sched-1", CustomVars: map[string]string{"PORT": "443"},
	}

	for _, redactViewer := range []bool{false, true} {
		for _, incCV := range []bool{false, true} {
			hRec := hostRecord(h, incCV)
			cc.addHost(hRec, h.Name)
			if redactViewer {
				redactRecordSecrets(hRec)
			}
			hv := hostRowView{includeCustomVars: incCV, redactViewer: redactViewer, contacts: cc}
			hv.reset(&h)
			for col := range validTableColumns["hosts"] {
				got := hv.field(col)
				want := hRec[col]
				if !reflect.DeepEqual(got, want) {
					t.Errorf("host col %q (redact=%v cv=%v): view=%#v != record=%#v", col, redactViewer, incCV, got, want)
				}
				if s, ok := hv.stringField(col); ok {
					if ws, isStr := want.(string); !isStr || s != ws {
						t.Errorf("host stringField %q (redact=%v): got %q, want %#v", col, redactViewer, s, want)
					}
				}
			}

			sRec := serviceRecord(svc, incCV)
			cc.addService(sRec, svc.HostName, svc.Description)
			if redactViewer {
				redactRecordSecrets(sRec)
			}
			sv := serviceRowView{includeCustomVars: incCV, redactViewer: redactViewer, contacts: cc}
			sv.reset(&svc)
			for col := range validTableColumns["services"] {
				got := sv.field(col)
				want := sRec[col]
				if !reflect.DeepEqual(got, want) {
					t.Errorf("service col %q (redact=%v cv=%v): view=%#v != record=%#v", col, redactViewer, incCV, got, want)
				}
				if s, ok := sv.stringField(col); ok {
					if ws, isStr := want.(string); !isStr || s != ws {
						t.Errorf("service stringField %q (redact=%v): got %q, want %#v", col, redactViewer, s, want)
					}
				}
			}
		}
	}
}

type stubSnapshotReader struct {
	hosts    []domain.HostStatus
	services []domain.ServiceStatus
	calls    int
}

func (r *stubSnapshotReader) StateSnapshot(_ context.Context) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	r.calls++
	return r.hosts, r.services, nil
}

type catalogSpyStore struct {
	*spyLimitStore
	cat *catalog.Catalog
}

func (c *catalogSpyStore) Catalog(_ context.Context) (*catalog.Catalog, error) {
	return c.cat, nil
}

func TestExecute_StatesOnlyPushdownAndSnapshotReaderReuse(t *testing.T) {
	ctx := context.Background()
	base := seedTestStore(t)
	spy := &spyLimitStore{QueryStore: base}

	// 1. Summary queries push StatesOnly=true without SnapshotReader.
	for _, tc := range []struct {
		name     string
		query    string
		wantHost bool
		wantSvc  bool
	}{
		{"hosts_summary", "GET hosts\nColumns: name state\n", true, false},
		{"services_summary", "GET services\nColumns: host_name description state\n", false, true},
		{"hostgroups", "GET hostgroups\nColumns: name num_hosts num_services\n", true, true},
		{"servicegroups", "GET servicegroups\nColumns: name num_services\n", false, true},
		{"hostsbygroup", "GET hostsbygroup\nColumns: name state hostgroup_name\n", true, false},
		{"servicesbygroup", "GET servicesbygroup\nColumns: host_name description servicegroup_name\n", false, true},
		{"servicesbyhostgroup", "GET servicesbyhostgroup\nColumns: host_name description hostgroup_name\n", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy.lastHostFilter = store.HostFilter{}
			spy.lastSvcFilter = store.ServiceFilter{}
			if _, err := Execute(ctx, spy, tc.query); err != nil {
				t.Fatalf("Execute(%s): %v", tc.name, err)
			}
			if tc.wantHost && !spy.lastHostFilter.StatesOnly {
				t.Errorf("%s: expected ListHosts StatesOnly=true, got %+v", tc.name, spy.lastHostFilter)
			}
			if tc.wantSvc && !spy.lastSvcFilter.StatesOnly {
				t.Errorf("%s: expected ListServices StatesOnly=true, got %+v", tc.name, spy.lastSvcFilter)
			}
		})
	}

	// 2. Full-row query disables StatesOnly.
	spy.lastHostFilter = store.HostFilter{}
	if _, err := Execute(ctx, spy, "GET hosts\nColumns: name check_command\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastHostFilter.StatesOnly {
		t.Fatalf("expected StatesOnly=false for check_command query, got true")
	}

	// 3. SnapshotReader serves summary queries with zero DB ListHosts/ListServices calls,
	// while preserving AuthUser contact scope.
	snapHosts, _ := base.ListHosts(ctx, store.HostFilter{StatesOnly: true})
	snapSvcs, _ := base.ListServices(ctx, store.ServiceFilter{StatesOnly: true})
	snap := &stubSnapshotReader{hosts: snapHosts, services: snapSvcs}

	catJSON, _ := json.Marshal(map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}},
		"hosts":    []domain.Host{{Name: "web-01", Contacts: []string{"alice"}}},
		"services": []domain.Service{{HostName: "web-01", Description: "HTTP", Contacts: []string{"alice"}}},
	})
	cat, err := catalog.Read(strings.NewReader(string(catJSON)))
	if err != nil {
		t.Fatal(err)
	}
	catStore := &catalogSpyStore{spyLimitStore: spy, cat: cat}

	spy.lastHostFilter = store.HostFilter{}
	spy.lastSvcFilter = store.ServiceFilter{}
	res, err := ExecuteWithOptions(ctx, catStore, "GET hosts\nColumns: name\n", ExecuteOptions{
		Role:           "viewer",
		AuthUser:       "alice",
		SnapshotReader: snap,
	})
	if err != nil {
		t.Fatalf("ExecuteWithOptions snapshot: %v", err)
	}
	if snap.calls != 1 {
		t.Fatalf("expected 1 SnapshotReader call, got %d", snap.calls)
	}
	if !reflect.DeepEqual(spy.lastHostFilter, store.HostFilter{}) {
		t.Fatalf("expected 0 DB ListHosts calls when SnapshotReader serves summary query, got %+v", spy.lastHostFilter)
	}
	if res.Count != 1 || res.Rows[0][0] != "web-01" {
		t.Fatalf("expected contact-scoped snapshot result [web-01], got %+v", res.Rows)
	}

	// Full-row query bypasses SnapshotReader and hits DB.
	resFull, err := ExecuteWithOptions(ctx, catStore, "GET hosts\nColumns: name check_command\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil || resFull.Count == 0 {
		t.Fatalf("full-row query failed: count=%d err=%v", resFull.Count, err)
	}
	if snap.calls != 1 {
		t.Fatalf("full-row query must not call SnapshotReader, got calls=%d", snap.calls)
	}
}

func TestExecute_SummaryStatsScalesPastMaxScanRowsWithoutPerRowMap(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	// Use a small maxRows cap via limitMemory(1 GiB -> 100k) or direct collector check, plus
	// SnapshotReader with >100k services to prove Stats: aggregate queries succeed past 100k rows!
	limitMemory(t, 1<<30)
	total := maxScanRows() + 50
	svcs := make([]domain.ServiceStatus, total)
	for i := range svcs {
		stVal := domain.ServiceOK
		realm := "Europe"
		if i%100 == 0 {
			stVal = domain.ServiceCritical
		}
		if i%2 == 1 {
			realm = "US"
		}
		svcs[i] = domain.ServiceStatus{
			HostName:    "h-scale",
			Description: fmt.Sprintf("svc-%d", i),
			Realm:       realm,
			State:       stVal,
		}
	}
	snap := &stubSnapshotReader{services: svcs}

	// 1. Summary Stats: across >100k services succeeds cleanly!
	res, err := ExecuteWithOptions(ctx, st, "GET services\nStats: state = 0\nStats: state = 2\nStatsGroupBy: realm\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil {
		t.Fatalf("summary Stats over %d rows failed: %v", total, err)
	}
	if res.Count != 2 {
		t.Fatalf("expected 2 realm groups, got %d: %+v", res.Count, res.Rows)
	}
	gotTotal := res.Rows[0][1].(int) + res.Rows[0][2].(int) + res.Rows[1][1].(int) + res.Rows[1][2].(int)
	if gotTotal != total {
		t.Fatalf("expected total counted services=%d, got %d (%+v)", total, gotTotal, res.Rows)
	}

	// 2. Unbounded StatsGroupBy cardinality (>maxScanRows unique groups) STILL fails closed with 413!
	_, err = ExecuteWithOptions(ctx, st, "GET services\nStats: state = 0\nStatsGroupBy: description\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err == nil || StatusCode(err) != 413 {
		t.Fatalf("expected 413 when StatsGroupBy creates >maxScanRows unique groups, got %v", err)
	}

	// 3. Non-Stats row listing STILL enforces 413 past maxScanRows!
	_, err = ExecuteWithOptions(ctx, st, "GET services\nColumns: host_name description\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err == nil || StatusCode(err) != 413 {
		t.Fatalf("expected 413 on >maxScanRows non-Stats listing, got %v", err)
	}

	// 4. Zero-map Stats: evaluation allocates 0 bytes per row when aggregating counts.
	q, err := parseQuery("GET services\nFilter: realm = Europe\nStats: state = 0\nStats: state = 2\n")
	if err != nil {
		t.Fatal(err)
	}
	col := &recordCollector{
		ctx:        ctx,
		rootFilter: compoundFilter{op: "and", nodes: q.filters},
		statsSpecs: q.statsSpecs,
		scope:      catalog.Everything(),
		maxRows:    100,
	}
	view := serviceRowView{}
	// Warm up statsDefault allocation once before measuring per-row allocations.
	view.reset(&svcs[0])
	if err := col.observeStatsReader(&view, true); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		view.reset(&svcs[0])
		if err := col.observeStatsReader(&view, true); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 0 {
		t.Fatalf("expected 0 allocations per row in observeStatsReader for count Stats:, got %.1f", allocs)
	}
}

// H8 regression test: selective Filter or Limit queries against a >maxScanRows fleet
// snapshot must count matching rows only so queries targeting late rows never fail with
// 413 "exceeded max scan limit" before filtering.
func TestExecute_SnapshotSelectiveFilterAndLimitScalePastMaxScanRows(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	limitMemory(t, 1<<30)
	total := maxScanRows() + 50
	hosts := make([]domain.HostStatus, total)
	svcs := make([]domain.ServiceStatus, total)
	for i := range total {
		hName := fmt.Sprintf("h-%06d", i)
		sState := domain.ServiceOK
		if i == total-1 {
			hName = "h-tail"
		}
		if i >= total-3 {
			sState = domain.ServiceCritical
		}
		hosts[i] = domain.HostStatus{
			Name:  hName,
			Realm: "Europe",
			State: domain.HostUp,
		}
		svcs[i] = domain.ServiceStatus{
			HostName:    hName,
			Description: fmt.Sprintf("svc-%06d", i),
			Realm:       "Europe",
			State:       sState,
		}
	}
	snap := &stubSnapshotReader{hosts: hosts, services: svcs}

	// 1. Selective service filter targeting the very last row (>100k) succeeds without 413.
	resSvc, err := ExecuteWithOptions(ctx, st, "GET services\nColumns: host_name description state\nFilter: host_name = h-tail\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil {
		t.Fatalf("selective service query past maxScanRows failed: %v", err)
	}
	if resSvc.Count != 1 || resSvc.Rows[0][0] != "h-tail" || resSvc.Rows[0][2] != int(domain.ServiceCritical) {
		t.Fatalf("unexpected selective service result: %+v", resSvc.Rows)
	}

	// 2. Selective host filter targeting the very last row (>100k) succeeds without 413.
	resHost, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name state\nFilter: name = h-tail\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil {
		t.Fatalf("selective host query past maxScanRows failed: %v", err)
	}
	if resHost.Count != 1 || resHost.Rows[0][0] != "h-tail" {
		t.Fatalf("unexpected selective host result: %+v", resHost.Rows)
	}

	// 3. Selective state filter + Limit finding CRITICAL rows placed past index 100k succeeds.
	resCrit, err := ExecuteWithOptions(ctx, st, "GET services\nColumns: host_name state\nFilter: state = 2\nLimit: 2\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil {
		t.Fatalf("selective state+Limit query failed: %v", err)
	}
	if resCrit.Count != 2 {
		t.Fatalf("expected 2 critical services, got %d (%+v)", resCrit.Count, resCrit.Rows)
	}

	// 4. Unfiltered query with Limit: 10 succeeds without 413.
	resLim, err := ExecuteWithOptions(ctx, st, "GET services\nColumns: host_name description\nLimit: 10\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil || resLim.Count != 10 {
		t.Fatalf("unfiltered Limit: 10 failed: count=%d err=%v", resLim.Count, err)
	}

	// 5. Selective filter with Sort + Limit succeeds past 100k rows.
	resSort, err := ExecuteWithOptions(ctx, st, "GET services\nColumns: host_name description\nFilter: state = 2\nSort: host_name desc\nLimit: 2\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	})
	if err != nil || resSort.Count != 2 || resSort.Rows[0][0] != "h-tail" {
		t.Fatalf("selective Sort+Limit failed: count=%d rows=%+v err=%v", resSort.Count, resSort.Rows, err)
	}

	// 6. Unfiltered >maxScanRows host listing without Limit still enforces 413.
	if _, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name\n", ExecuteOptions{
		Role:           "admin",
		SnapshotReader: snap,
	}); err == nil || StatusCode(err) != 413 {
		t.Fatalf("expected 413 on unfiltered >maxScanRows host listing, got %v", err)
	}
}
