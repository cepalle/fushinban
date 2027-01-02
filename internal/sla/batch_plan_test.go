// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestPlanComplianceBatches(t *testing.T) {
	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	defaultPeriod := Period{From: now.Add(-24 * time.Hour), To: now}

	t.Run("empty", func(t *testing.T) {
		plan := PlanComplianceBatches(nil, defaultPeriod, false, now)
		if len(plan.Batches) != 0 || plan.HasRollupQuery || len(plan.HostNames) != 0 || len(plan.ServiceKeys) != 0 {
			t.Fatalf("expected empty plan, got %+v", plan)
		}
	})

	targets := []ConfiguredTarget{
		{ObjectType: domain.ObjectService, HostName: "web-02", ServiceDesc: "HTTP", TargetPct: 99.9, Window: "7d", Period: "24x7"},
		{ObjectType: domain.ObjectHost, HostName: "web-01", TargetPct: 99.9, Window: "7d", Period: "24x7"},
		{ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "API", TargetPct: 99.5, Window: "7d", Period: "workhours"},
		{ObjectType: domain.ObjectService, HostName: "db-01", ServiceDesc: "PG", TargetPct: 99.95, Window: "30d", Period: "24x7"},
	}

	t.Run("groups_by_window_and_timeperiod_with_union_rollup_range", func(t *testing.T) {
		plan := PlanComplianceBatches(targets, defaultPeriod, false, now)
		if len(plan.Batches) != 3 {
			t.Fatalf("expected 3 batches (30d/24x7, 7d/24x7, 7d/workhours), got %d: %+v", len(plan.Batches), plan.Batches)
		}
		if !plan.HasRollupQuery {
			t.Fatal("expected HasRollupQuery = true")
		}
		// 30d rolling from Apr 10 12:00 -> firstFullDay = Mar 12 00:00, to = Apr 9 00:00.
		wantFrom := utcDay(2027, 3, 12)
		wantTo := utcDay(2027, 4, 9)
		if !plan.RollupFrom.Equal(wantFrom) || !plan.RollupTo.Equal(wantTo) {
			t.Fatalf("rollup range = [%v, %v], want [%v, %v]", plan.RollupFrom, plan.RollupTo, wantFrom, wantTo)
		}
		if !slices.Equal(plan.HostNames, []string{"web-01"}) {
			t.Fatalf("HostNames = %v, want [web-01]", plan.HostNames)
		}
		if len(plan.ServiceKeys) != 3 || plan.ServiceKeys[0].HostName != "db-01" {
			t.Fatalf("unexpected sorted ServiceKeys: %+v", plan.ServiceKeys)
		}
		// Batch 0 is 30d/24x7 (earliest From), Batch 1 is 7d/24x7, Batch 2 is 7d/workhours.
		if len(plan.Batches[0].Targets) != 1 || plan.Batches[0].Targets[0].HostName != "db-01" {
			t.Errorf("batch 0 unexpected: %+v", plan.Batches[0])
		}
		if len(plan.Batches[1].Targets) != 2 || plan.Batches[1].TimePeriod != "24x7" {
			t.Errorf("batch 1 unexpected: %+v", plan.Batches[1])
		}
		if len(plan.Batches[2].Targets) != 1 || plan.Batches[2].TimePeriod != "workhours" {
			t.Errorf("batch 2 unexpected: %+v", plan.Batches[2])
		}
	})

	t.Run("explicit_range_merges_windows_while_keeping_timeperiods_distinct", func(t *testing.T) {
		plan := PlanComplianceBatches(targets, defaultPeriod, true, now)
		if len(plan.Batches) != 2 {
			t.Fatalf("expected 2 batches (24x7 and workhours) for explicit 24h range, got %d", len(plan.Batches))
		}
		if plan.HasRollupQuery {
			t.Fatal("expected HasRollupQuery = false for rolling 24h window with no full UTC days")
		}
		if len(plan.Batches[0].Targets) != 3 || len(plan.Batches[1].Targets) != 1 {
			t.Fatalf("unexpected batch sizes: %d, %d", len(plan.Batches[0].Targets), len(plan.Batches[1].Targets))
		}
	})
}

func TestPlanBatchSegmentsAndAssemble(t *testing.T) {
	now := time.Date(2027, 3, 17, 12, 0, 0, 0, time.UTC)
	win := Period{From: time.Date(2027, 3, 12, 12, 0, 0, 0, time.UTC), To: now}

	t1 := ConfiguredTarget{ObjectType: domain.ObjectService, HostName: "app-01", ServiceDesc: "HTTP", TargetPct: 99.0}
	t2 := ConfiguredTarget{ObjectType: domain.ObjectService, HostName: "app-02", ServiceDesc: "HTTP", TargetPct: 99.0}
	t3 := ConfiguredTarget{ObjectType: domain.ObjectHost, HostName: "app-03", TargetPct: 99.0} // absent from measured -> skipped

	batch := ComplianceBatch{
		Window:  win,
		Targets: []ConfiguredTarget{t1, t2, t3},
	}

	// Both app-01/HTTP and app-02/HTTP have stored rollups on Mar 13, 15, 16 (shared interior gap on Mar 14!).
	stored := []DailyRollup{
		rollupFor(t1.Object(), "", utcDay(2027, 3, 13)),
		rollupFor(t1.Object(), "", utcDay(2027, 3, 15)),
		rollupFor(t1.Object(), "", utcDay(2027, 3, 16)),
		rollupFor(t2.Object(), "", utcDay(2027, 3, 13)),
		rollupFor(t2.Object(), "", utcDay(2027, 3, 15)),
		rollupFor(t2.Object(), "", utcDay(2027, 3, 16)),
		rollupFor(t1.Object(), "workhours", utcDay(2027, 3, 14)), // mismatched period ignored
	}

	exec := PlanBatchSegments(batch, now, stored)
	if len(exec.TargetPlans) != 3 {
		t.Fatalf("expected 3 target plans, got %d", len(exec.TargetPlans))
	}
	// Shared segments:
	// 1. Lead [Mar 12 12:00, Mar 13 00:00) -> app-01/HTTP, app-02/HTTP
	// 2. Full window [Mar 12 12:00, Mar 17 12:00) -> app-03 (host, no rollups)
	// 3. Gap [Mar 14 00:00, Mar 15 00:00) -> app-01/HTTP, app-02/HTTP
	// 4. Live [Mar 17 00:00, Mar 17 12:00) -> app-01/HTTP, app-02/HTTP
	if len(exec.Tasks) != 4 {
		t.Fatalf("expected 4 deduplicated segment tasks, got %d: %+v", len(exec.Tasks), exec.Tasks)
	}
	if len(exec.Tasks[0].Objects) != 2 || exec.Tasks[0].HasHosts || !exec.Tasks[0].HasServices {
		t.Errorf("lead task should coalesce both services: %+v", exec.Tasks[0])
	}
	if len(exec.Tasks[1].Objects) != 1 || !exec.Tasks[1].HasHosts || exec.Tasks[1].HasServices {
		t.Errorf("host full-window task unexpected: %+v", exec.Tasks[1])
	}

	makeOK := func(obj Object, secs, downSecs float64) Availability {
		return Availability{
			ObjectType:      obj.Type,
			HostName:        obj.HostName,
			ServiceDesc:     obj.ServiceDesc,
			TotalSeconds:    secs,
			StateSeconds:    map[string]float64{"OK": secs - downSecs, "CRITICAL": downSecs},
			AvailabilityPct: percent(secs-downSecs, secs),
		}
	}

	lead := Period{From: win.From, To: utcDay(2027, 3, 13)}
	gap := Period{From: utcDay(2027, 3, 14), To: utcDay(2027, 3, 15)}
	live := Period{From: utcDay(2027, 3, 17), To: now}

	measured := map[Period]map[Object]Availability{
		lead: {
			t1.Object(): makeOK(t1.Object(), 43200, 0),
			t2.Object(): makeOK(t2.Object(), 43200, 0),
		},
		gap: {
			t1.Object(): makeOK(t1.Object(), 86400, 43200), // 12h outage -> 90%
			t2.Object(): makeOK(t2.Object(), 86400, 0),     // 100%
		},
		live: {
			t1.Object(): makeOK(t1.Object(), 43200, 0),
			t2.Object(): makeOK(t2.Object(), 43200, 0),
		},
	}

	res := AssembleBatchCompliance(batch, exec, measured, DefaultWarningMarginPct)
	if res.Summary != (ComplianceSummary{Total: 2, Met: 1, Warning: 0, Breached: 1}) {
		t.Fatalf("unexpected summary: %+v", res.Summary)
	}
	if res.Items[0].HostName != "app-01" || res.Items[0].ActualPct != 90 || res.Items[0].Status != ComplianceBreached {
		t.Errorf("breached item mismatch: %+v", res.Items[0])
	}
	if res.Items[1].HostName != "app-02" || res.Items[1].ActualPct != 100 || res.Items[1].Status != ComplianceMet {
		t.Errorf("met item mismatch: %+v", res.Items[1])
	}
}
