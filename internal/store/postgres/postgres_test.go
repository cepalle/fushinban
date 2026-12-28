// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestPostgresStore_SQLSchemaConsistency(t *testing.T) {
	placeholderRe := regexp.MustCompile(`\$\d+`)

	checkUpsert := func(name, sql, selectCols string, expected int) {
		t.Helper()
		cols := strings.Split(selectCols, ",")
		if len(cols) != expected {
			t.Fatalf("%s selectCols has %d columns, want %d", name, len(cols), expected)
		}
		placeholders := placeholderRe.FindAllString(sql, -1)
		if len(placeholders) != expected {
			t.Fatalf("%s upsert has %d placeholders, want %d", name, len(placeholders), expected)
		}
		for _, wantCol := range []string{"event_handler", "event_handler_enabled", "active_modulations"} {
			if !strings.Contains(sql, wantCol) {
				t.Fatalf("%s upsert missing %s", name, wantCol)
			}
			if !strings.Contains(selectCols, wantCol) {
				t.Fatalf("%s selectCols missing %s", name, wantCol)
			}
		}
	}

	checkUpsert("host", hostUpsertSQL, hostSelectCols, 46)
	checkUpsert("service", serviceUpsertSQL, serviceSelectCols, 47)
}

func TestMemoryStore_V2Methods(t *testing.T) {
	st := memory.New()
	defer st.Close()
	runV2StoreContractSuite(t, st, "mem-test-")
}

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

	// Re-run migrate to prove idempotency (including 0002_v2_features.sql).
	if err := Migrate(ctx, st.pool); err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}

	prefix := "pg-test-"
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM service_states WHERE host_name LIKE $1 OR scheduler_name = 'pg-test-sched'", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM host_states WHERE name LIKE $1 OR scheduler_name = 'pg-test-sched'", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM perfdata_points WHERE host_name LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM audit_log WHERE actor = 'tester'")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM downtimes WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM acknowledgements WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM comments WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM discovery_runs WHERE id LIKE $1", prefix+"%")
		_, _ = st.pool.Exec(cleanCtx, "DELETE FROM users WHERE username LIKE $1", prefix+"%")
	})

	now := time.Now().UTC().Truncate(time.Microsecond)
	err = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:                    prefix + "gw",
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
		Impacts:                 []string{prefix + "child"},
		EventHandler:            "restart_gw",
		EventHandlerEnabled:     true,
		ActiveModulations:       []string{"night_bi", "maintenance_check"},
		LastCheck:               &now,
		ProblemStartedAt:        &now,
		UpdatedAt:               now,
	})
	if err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}

	got, err := st.GetHost(ctx, prefix+"gw")
	if err != nil || got.EffectiveBusinessImpact != domain.ImpactCritical || !got.IsProblem {
		t.Fatalf("GetHost mismatch: %+v err=%v", got, err)
	}
	if got.EventHandler != "restart_gw" || !got.EventHandlerEnabled || !reflect.DeepEqual(got.ActiveModulations, []string{"night_bi", "maintenance_check"}) {
		t.Fatalf("host v2 fields mismatch: handler=%q enabled=%v mods=%v", got.EventHandler, got.EventHandlerEnabled, got.ActiveModulations)
	}

	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: now, HostName: prefix + "gw", ServiceDesc: "", Metric: "rtt", Value: 12.5, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata: %v", err)
	}
	pts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: prefix + "gw", Metric: "rtt", From: now.Add(-time.Minute), To: now.Add(time.Minute),
	})
	if err != nil || len(pts) == 0 {
		t.Fatalf("QueryPerfdata failed: pts=%d err=%v", len(pts), err)
	}

	if err := st.AppendAudit(ctx, "tester", "TEST_ACTION", prefix+"gw", json.RawMessage(`{"ok":true}`)); err != nil {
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
		[]domain.HostStatus{{
			Name: prefix + "gw", Alias: "Test GW", Address: "10.10.0.1", Realm: "All", State: domain.HostUp,
			EventHandler: "restart_gw", EventHandlerEnabled: true, ActiveModulations: []string{"peak_bi"}, UpdatedAt: now,
		}},
		[]domain.ServiceStatus{{
			HostName: prefix + "gw", Description: "HTTP", DisplayName: "HTTP", Realm: "All", State: domain.ServiceOK,
			EventHandler: "restart_http", EventHandlerEnabled: true, ActiveModulations: []string{"soft_remap"}, UpdatedAt: now,
		}},
	); err != nil {
		t.Fatalf("SyncSchedulerState: %v", err)
	}

	gotSvc, err := st.GetService(ctx, prefix+"gw", "HTTP")
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if gotSvc.EventHandler != "restart_http" || !gotSvc.EventHandlerEnabled || !reflect.DeepEqual(gotSvc.ActiveModulations, []string{"soft_remap"}) {
		t.Fatalf("service v2 fields mismatch: handler=%q enabled=%v mods=%v", gotSvc.EventHandler, gotSvc.EventHandlerEnabled, gotSvc.ActiveModulations)
	}

	runV2StoreContractSuite(t, st, prefix)
}

func runV2StoreContractSuite(t *testing.T, st store.Store, prefix string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// 1. User CRUD: CreateUser, GetUserByID, UpdateUser (empty + non-empty password), DeleteUser.
	created, err := st.CreateUser(ctx, store.User{
		Username:     prefix + "alice",
		PasswordHash: "hash-v1",
		Role:         "viewer",
		DisplayName:  "Alice V1",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	byID, err := st.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if byID.Username != created.Username || byID.PasswordHash != "hash-v1" || byID.Role != "viewer" {
		t.Fatalf("GetUserByID mismatch: %+v", byID)
	}

	// Update without password change (empty passwordHash keeps hash-v1).
	updated1, err := st.UpdateUser(ctx, created.ID, "operator", "Alice V2", "")
	if err != nil {
		t.Fatalf("UpdateUser (no pw): %v", err)
	}
	if updated1.Role != "operator" || updated1.DisplayName != "Alice V2" || updated1.PasswordHash != "hash-v1" {
		t.Fatalf("UpdateUser (no pw) mismatch: %+v", updated1)
	}

	// Update with password change.
	updated2, err := st.UpdateUser(ctx, created.ID, "admin", "Alice Admin", "hash-v2")
	if err != nil {
		t.Fatalf("UpdateUser (with pw): %v", err)
	}
	if updated2.Role != "admin" || updated2.DisplayName != "Alice Admin" || updated2.PasswordHash != "hash-v2" {
		t.Fatalf("UpdateUser (with pw) mismatch: %+v", updated2)
	}

	if err := st.DeleteUser(ctx, created.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if err := st.DeleteUser(ctx, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteUser second time expected ErrNotFound, got %v", err)
	}
	if _, err := st.GetUserByID(ctx, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetUserByID after delete expected ErrNotFound, got %v", err)
	}
	if _, err := st.UpdateUser(ctx, created.ID, "viewer", "Ghost", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateUser after delete expected ErrNotFound, got %v", err)
	}

	// 2. Discovery runs persistence.
	run1 := domain.DiscoveryRun{
		ID:          prefix + "run-1",
		Targets:     "127.0.0.1",
		Ports:       []int{22, 80},
		TriggeredBy: "admin",
		StartedAt:   now.Add(-2 * time.Minute),
		CompletedAt: now.Add(-1 * time.Minute),
		HostsFound:  1,
		Results: []domain.DiscoveryHostResult{
			{
				Address:          "127.0.0.1",
				Hostname:         "localhost",
				OpenPorts:        []int{80},
				HTTPTitle:        "Welcome",
				MatchedRules:     []string{"web-http"},
				HostTemplate:     "linux-server",
				SuggestedGroups:  []string{"web-servers"},
				SuggestedService: []string{"HTTP"},
			},
		},
		GeneratedCfg: "define host {\n    host_name localhost\n}\n",
	}
	run2 := domain.DiscoveryRun{
		ID:           prefix + "run-2",
		Targets:      "10.0.0.0/30",
		Ports:        []int{5432},
		TriggeredBy:  "operator",
		StartedAt:    now.Add(-30 * time.Second),
		CompletedAt:  now.Add(-25 * time.Second),
		HostsFound:   0,
		Results:      []domain.DiscoveryHostResult{},
		GeneratedCfg: "# no hosts\n",
	}
	if err := st.SaveDiscoveryRun(ctx, run1); err != nil {
		t.Fatalf("SaveDiscoveryRun run1: %v", err)
	}
	if err := st.SaveDiscoveryRun(ctx, run2); err != nil {
		t.Fatalf("SaveDiscoveryRun run2: %v", err)
	}
	runs, err := st.ListDiscoveryRuns(ctx, 10)
	if err != nil {
		t.Fatalf("ListDiscoveryRuns: %v", err)
	}
	var found1, found2 *domain.DiscoveryRun
	idx1, idx2 := -1, -1
	for i := range runs {
		switch runs[i].ID {
		case run1.ID:
			found1 = &runs[i]
			idx1 = i
		case run2.ID:
			found2 = &runs[i]
			idx2 = i
		}
	}
	if found1 == nil || found2 == nil {
		t.Fatalf("ListDiscoveryRuns missing saved runs: %+v", runs)
	}
	if idx2 > idx1 {
		t.Fatalf("expected newer run2 (idx %d) before older run1 (idx %d)", idx2, idx1)
	}
	if !reflect.DeepEqual(found1.Ports, []int{22, 80}) || len(found1.Results) != 1 || found1.Results[0].HTTPTitle != "Welcome" || found1.GeneratedCfg != run1.GeneratedCfg {
		t.Fatalf("DiscoveryRun run1 round-trip mismatch: %+v", found1)
	}
	limited, err := st.ListDiscoveryRuns(ctx, 1)
	if err != nil || len(limited) != 1 {
		t.Fatalf("ListDiscoveryRuns limit=1 failed: len=%d err=%v", len(limited), err)
	}

	// 3. Event handlers, active modulations & LoadRetention.
	hostA := prefix + "ret-a"
	hostB := prefix + "ret-b"
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: hostA, Alias: "Ret A", Address: "10.0.1.1", Realm: "All",
		State: domain.HostDown, StateType: domain.StateHard,
		EventHandler: "eh-host-a", EventHandlerEnabled: true,
		ActiveModulations: []string{"mod-a1", "mod-a2"}, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus hostA: %v", err)
	}
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: hostB, Alias: "Ret B", Address: "10.0.1.2", Realm: "All",
		State: domain.HostUp, StateType: domain.StateHard, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus hostB: %v", err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: hostA, Description: "API", DisplayName: "API", Realm: "All",
		State: domain.ServiceCritical, StateType: domain.StateHard,
		EventHandler: "eh-svc-a", EventHandlerEnabled: true,
		ActiveModulations: []string{"mod-svc-1"}, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertServiceStatus hostA/API: %v", err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: hostB, Description: "SSH", DisplayName: "SSH", Realm: "All",
		State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertServiceStatus hostB/SSH: %v", err)
	}

	// Downtimes: active/unexpired, expired, cancelled, and hostB active.
	for _, d := range []domain.Downtime{
		{ID: prefix + "dt-active", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "maint", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now},
		{ID: prefix + "dt-expired", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "old", StartTime: now.Add(-2 * time.Hour), EndTime: now.Add(-time.Hour), Active: false, CreatedAt: now},
		{ID: prefix + "dt-cancelled", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "cancel", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: false, Cancelled: true, CreatedAt: now},
		{ID: prefix + "dt-other", ObjectType: domain.ObjectHost, HostName: hostB, Author: "ops", Comment: "other", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now},
	} {
		if err := st.UpsertDowntime(ctx, d); err != nil {
			t.Fatalf("UpsertDowntime %s: %v", d.ID, err)
		}
	}

	// Acknowledgements: active, inactive, expired, and hostB active.
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	for _, a := range []domain.Acknowledgement{
		{ID: prefix + "ack-active", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "investigating", Active: true, ExpiresAt: &future, CreatedAt: now},
		{ID: prefix + "ack-inactive", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "cleared", Active: false, CreatedAt: now},
		{ID: prefix + "ack-expired", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Comment: "expired", Active: true, ExpiresAt: &past, CreatedAt: now},
		{ID: prefix + "ack-other", ObjectType: domain.ObjectHost, HostName: hostB, Author: "ops", Comment: "other", Active: true, CreatedAt: now},
	} {
		if err := st.UpsertAcknowledgement(ctx, a); err != nil {
			t.Fatalf("UpsertAcknowledgement %s: %v", a.ID, err)
		}
	}

	// Comments.
	for _, c := range []domain.Comment{
		{ID: prefix + "cmt-a", ObjectType: domain.ObjectHost, HostName: hostA, Author: "ops", Content: "note-a", Persistent: true, CreatedAt: now},
		{ID: prefix + "cmt-b", ObjectType: domain.ObjectHost, HostName: hostB, Author: "ops", Content: "note-b", Persistent: true, CreatedAt: now},
	} {
		if err := st.UpsertComment(ctx, c); err != nil {
			t.Fatalf("UpsertComment %s: %v", c.ID, err)
		}
	}

	// Filtered LoadRetention for hostA only.
	snapA, err := st.LoadRetention(ctx, []string{hostA})
	if err != nil {
		t.Fatalf("LoadRetention(hostA): %v", err)
	}
	if len(snapA.Hosts) != 1 || snapA.Hosts[0].Name != hostA {
		t.Fatalf("LoadRetention(hostA) hosts mismatch: %+v", snapA.Hosts)
	}
	if snapA.Hosts[0].EventHandler != "eh-host-a" || !snapA.Hosts[0].EventHandlerEnabled || !reflect.DeepEqual(snapA.Hosts[0].ActiveModulations, []string{"mod-a1", "mod-a2"}) {
		t.Fatalf("LoadRetention(hostA) host v2 fields mismatch: %+v", snapA.Hosts[0])
	}
	if len(snapA.Services) != 1 || snapA.Services[0].Description != "API" || snapA.Services[0].EventHandler != "eh-svc-a" || !snapA.Services[0].EventHandlerEnabled || !reflect.DeepEqual(snapA.Services[0].ActiveModulations, []string{"mod-svc-1"}) {
		t.Fatalf("LoadRetention(hostA) services mismatch: %+v", snapA.Services)
	}
	if len(snapA.Downtimes) != 1 || snapA.Downtimes[0].ID != prefix+"dt-active" {
		t.Fatalf("LoadRetention(hostA) downtimes mismatch: %+v", snapA.Downtimes)
	}
	if len(snapA.Acknowledgements) != 1 || snapA.Acknowledgements[0].ID != prefix+"ack-active" {
		t.Fatalf("LoadRetention(hostA) acks mismatch: %+v", snapA.Acknowledgements)
	}
	if len(snapA.Comments) != 1 || snapA.Comments[0].ID != prefix+"cmt-a" {
		t.Fatalf("LoadRetention(hostA) comments mismatch: %+v", snapA.Comments)
	}

	// Unfiltered LoadRetention returns both hosts.
	snapAll, err := st.LoadRetention(ctx, nil)
	if err != nil {
		t.Fatalf("LoadRetention(all): %v", err)
	}
	seenHosts := map[string]bool{}
	for _, h := range snapAll.Hosts {
		seenHosts[h.Name] = true
	}
	if !seenHosts[hostA] || !seenHosts[hostB] {
		t.Fatalf("LoadRetention(all) missing expected hosts: %+v", seenHosts)
	}
	seenDT := map[string]bool{}
	for _, d := range snapAll.Downtimes {
		seenDT[d.ID] = true
	}
	if !seenDT[prefix+"dt-active"] || !seenDT[prefix+"dt-other"] || seenDT[prefix+"dt-expired"] || seenDT[prefix+"dt-cancelled"] {
		t.Fatalf("LoadRetention(all) downtimes filter mismatch: %+v", seenDT)
	}
}
