// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestPostgresStore_Integration(t *testing.T) {
	dsn := os.Getenv("SHINKEN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SHINKEN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Re-run migrate to prove idempotency.
	if err := Migrate(ctx, st.pool); err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	err = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:                    "pg-test-gw",
		Alias:                   "Test Gateway",
		Address:                 "10.10.0.1",
		Realm:                   "All",
		HostGroups:              []string{"core"},
		State:                   domain.HostDown,
		StateType:               domain.StateHard,
		Attempt:                 3,
		MaxAttempts:             3,
		Output:                  "CRITICAL - link down",
		BusinessImpact:          domain.ImpactHigh,
		EffectiveBusinessImpact: domain.ImpactCritical,
		IsProblem:               true,
		Impacts:                 []string{"pg-test-child"},
		LastCheck:               &now,
		ProblemStartedAt:        &now,
		UpdatedAt:               now,
	})
	if err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}

	got, err := st.GetHost(ctx, "pg-test-gw")
	if err != nil || got.EffectiveBusinessImpact != domain.ImpactCritical || !got.IsProblem {
		t.Fatalf("GetHost mismatch: %+v err=%v", got, err)
	}

	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: now, HostName: "pg-test-gw", ServiceDesc: "", Metric: "rtt", Value: 12.5, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata: %v", err)
	}
	pts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "pg-test-gw", Metric: "rtt", From: now.Add(-time.Minute), To: now.Add(time.Minute),
	})
	if err != nil || len(pts) == 0 {
		t.Fatalf("QueryPerfdata failed: pts=%d err=%v", len(pts), err)
	}

	if err := st.AppendAudit(ctx, "tester", "TEST_ACTION", "pg-test-gw", json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	audit, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 5})
	if err != nil || len(audit) == 0 {
		t.Fatalf("ListAudit failed: %+v err=%v", audit, err)
	}

	ov, err := st.GetOverview(ctx)
	if err != nil || ov.TotalHosts < 1 {
		t.Fatalf("GetOverview failed: %+v err=%v", ov, err)
	}

	if err := st.SyncSchedulerState(ctx, "pg-test-sched",
		[]domain.HostStatus{{Name: "pg-test-gw", Alias: "Test GW", Address: "10.10.0.1", Realm: "All", State: domain.HostUp, UpdatedAt: now}},
		[]domain.ServiceStatus{{HostName: "pg-test-gw", Description: "HTTP", DisplayName: "HTTP", Realm: "All", State: domain.ServiceOK, UpdatedAt: now}},
	); err != nil {
		t.Fatalf("SyncSchedulerState: %v", err)
	}
	// Clean up test rows.
	_, _ = st.pool.Exec(ctx, "DELETE FROM service_states WHERE scheduler_name = 'pg-test-sched'")
	_, _ = st.pool.Exec(ctx, "DELETE FROM host_states WHERE name = 'pg-test-gw'")
	_, _ = st.pool.Exec(ctx, "DELETE FROM perfdata_points WHERE host_name = 'pg-test-gw'")
	_, _ = st.pool.Exec(ctx, "DELETE FROM audit_log WHERE actor = 'tester'")
}
