// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func testSavedViewsAndDelegation(t *testing.T, st FullStore) {
	ctx := context.Background()

	// 1. User delegation flag roundtrip & persistence.
	u, err := st.CreateUser(ctx, store.User{
		Username:        "delegated-lead",
		PasswordHash:    "$2a$04$dummyhashdummyhashdummyhashdummyhashdummyhashdummyha",
		Role:            "operator",
		DisplayName:     "Delegated Lead",
		ContactName:     "team-web",
		CanManageConfig: true,
	})
	if err != nil {
		t.Fatalf("CreateUser delegated: %v", err)
	}
	if !u.CanManageConfig {
		t.Fatal("expected CanManageConfig=true on created user")
	}
	updated, err := st.SetUserCanManageConfig(ctx, u.ID, false)
	if err != nil || updated.CanManageConfig {
		t.Fatalf("SetUserCanManageConfig(false): user=%+v err=%v", updated, err)
	}
	updated, err = st.SetUserCanManageConfig(ctx, u.ID, true)
	if err != nil || !updated.CanManageConfig {
		t.Fatalf("SetUserCanManageConfig(true): user=%+v err=%v", updated, err)
	}
	fetched, err := st.GetUserByID(ctx, u.ID)
	if err != nil || !fetched.CanManageConfig {
		t.Fatalf("GetUserByID delegation mismatch: user=%+v err=%v", fetched, err)
	}

	// 2. SavedViews CRUD, sharing scopes, and validation.
	if _, err := st.SaveSavedView(ctx, store.SavedView{ID: "bad", Name: "Bad", Kind: "invalid", Owner: "alice"}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid kind, got %v", err)
	}
	v1, err := st.SaveSavedView(ctx, store.SavedView{
		ID:             "view-priv",
		Name:           "Alice Private",
		Kind:           "portal",
		Owner:          "alice",
		ShareScope:     "private",
		Filters:        json.RawMessage(`{"realm":"eu-west"}`),
		Layout:         json.RawMessage(`{"widgets":[{"type":"weather"}]}`),
		DefaultForTeam: false,
	})
	if err != nil {
		t.Fatalf("SaveSavedView private: %v", err)
	}
	v2, err := st.SaveSavedView(ctx, store.SavedView{
		ID:             "view-team",
		Name:           "Team Portal",
		Kind:           "portal",
		Owner:          "alice",
		Team:           "web",
		ShareScope:     "groups",
		ShareGroups:    []string{"team-web", "sre"},
		ShareAccess:    "edit",
		DefaultForTeam: true,
	})
	if err != nil {
		t.Fatalf("SaveSavedView team: %v", err)
	}
	if v2.ShareScope != "groups" || len(v2.ShareGroups) != 2 || v2.ShareAccess != "edit" || !v2.DefaultForTeam {
		t.Fatalf("unexpected saved view fields: %+v", v2)
	}

	got, err := st.GetSavedView(ctx, v1.ID)
	if err != nil || got.Name != "Alice Private" {
		t.Fatalf("GetSavedView: got=%+v err=%v", got, err)
	}

	// Bob sees shared/group views, not Alice's private view.
	bobViews, err := st.ListSavedViews(ctx, "bob", true)
	if err != nil {
		t.Fatalf("ListSavedViews(bob): %v", err)
	}
	if len(bobViews) != 1 || bobViews[0].ID != v2.ID {
		t.Fatalf("expected bob to see only shared view %q, got %+v", v2.ID, bobViews)
	}

	// Owner list with includeShared=false sees both of Alice's own views.
	aliceOwn, err := st.ListSavedViews(ctx, "alice", false)
	if err != nil || len(aliceOwn) != 2 {
		t.Fatalf("ListSavedViews(alice, false): len=%d err=%v", len(aliceOwn), err)
	}

	// Update preserves original owner and created_at.
	v1.Name = "Alice Updated"
	v1.Owner = "mallory"
	v1Upd, err := st.SaveSavedView(ctx, *v1)
	if err != nil || v1Upd.Name != "Alice Updated" || v1Upd.Owner != "alice" {
		t.Fatalf("SaveSavedView update: got=%+v err=%v", v1Upd, err)
	}

	if err := st.DeleteSavedView(ctx, v1.ID); err != nil {
		t.Fatalf("DeleteSavedView: %v", err)
	}
	if _, err := st.GetSavedView(ctx, v1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := st.DeleteSavedView(ctx, "nonexistent"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing view, got %v", err)
	}

	// 3. SLA daily rollups upsert, update, and date-range filtering.
	d1 := time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)
	d2 := time.Date(2027, 4, 2, 0, 0, 0, 0, time.UTC)
	if err := st.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{
		{
			Day: d1, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
			TimePeriod: "workhours", TotalSeconds: 28800, AvailableSeconds: 28000, UnplannedDowntimeSeconds: 800, Transitions: 2,
		},
		{
			Day: d2, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
			TimePeriod: "workhours", TotalSeconds: 28800, AvailableSeconds: 28800, Transitions: 0,
		},
	}); err != nil {
		t.Fatalf("UpsertSLADailyRollups: %v", err)
	}
	// Idempotent upsert updates counters for the same key.
	if err := st.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{
		{
			Day: d1, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
			TimePeriod: "workhours", TotalSeconds: 28800, AvailableSeconds: 28500, UnplannedDowntimeSeconds: 300, Transitions: 1,
		},
	}); err != nil {
		t.Fatalf("UpsertSLADailyRollups update: %v", err)
	}
	rollups, err := st.ListSLADailyRollups(ctx, "web-01", "HTTP", d1, d2)
	if err != nil || len(rollups) != 2 {
		t.Fatalf("ListSLADailyRollups: len=%d err=%v", len(rollups), err)
	}
	if rollups[0].AvailableSeconds != 28500 {
		t.Fatalf("expected updated AvailableSeconds=28500, got %+v", rollups[0])
	}

	// 4. ConfigDrafts CRUD & validation.
	if _, err := st.SaveConfigDraft(ctx, store.ConfigDraft{ID: "bad", Title: "Bad", Author: "alice", Status: "bogus"}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid draft status, got %v", err)
	}
	draft, err := st.SaveConfigDraft(ctx, store.ConfigDraft{
		ID: "draft-1", Title: "Add app-02", Author: "alice", Status: "draft",
		Changes: []store.ConfigDraftChange{{Path: "hosts.cfg", Action: "upsert", Content: "define host {\n host_name app-02\n}\n"}},
	})
	if err != nil || draft.Status != "draft" || len(draft.Changes) != 1 {
		t.Fatalf("SaveConfigDraft: got=%+v err=%v", draft, err)
	}
	draft.Status = "pending_review"
	draftUpd, err := st.SaveConfigDraft(ctx, *draft)
	if err != nil || draftUpd.Status != "pending_review" {
		t.Fatalf("SaveConfigDraft update: got=%+v err=%v", draftUpd, err)
	}
	listedDrafts, err := st.ListConfigDrafts(ctx, "alice", "pending_review")
	if err != nil || len(listedDrafts) != 1 || listedDrafts[0].ID != "draft-1" {
		t.Fatalf("ListConfigDrafts: got=%+v err=%v", listedDrafts, err)
	}
	if err := st.DeleteConfigDraft(ctx, "draft-1"); err != nil {
		t.Fatalf("DeleteConfigDraft: %v", err)
	}
	if _, err := st.GetConfigDraft(ctx, "draft-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after draft delete, got %v", err)
	}

	// Verify ListConfigDrafts respects store.MaxConfigDraftListRows (200) across all backends.
	const totalCapDrafts = store.MaxConfigDraftListRows + 5
	for i := range totalCapDrafts {
		id := fmt.Sprintf("cap-draft-%03d", i)
		if _, err := st.SaveConfigDraft(ctx, store.ConfigDraft{
			ID:     id,
			Title:  "Cap Test " + id,
			Author: "cap-author",
			Status: "draft",
		}); err != nil {
			t.Fatalf("SaveConfigDraft(%s): %v", id, err)
		}
	}
	cappedDrafts, err := st.ListConfigDrafts(ctx, "cap-author", "draft")
	if err != nil {
		t.Fatalf("ListConfigDrafts cap check: %v", err)
	}
	if len(cappedDrafts) != store.MaxConfigDraftListRows {
		t.Fatalf("ListConfigDrafts cap = %d, want %d", len(cappedDrafts), store.MaxConfigDraftListRows)
	}
	for i := range totalCapDrafts {
		_ = st.DeleteConfigDraft(ctx, fmt.Sprintf("cap-draft-%03d", i))
	}

	// 5. CollectorRuns persistence, filtering, and deterministic id DESC tie-breaking.
	t0 := time.Date(2027, 4, 3, 10, 0, 0, 0, time.UTC)
	if err := st.SaveCollectorRun(ctx, store.CollectorRun{
		ID: "crun-1", SourceName: "vcenter-prod", SourceType: "vmware", Status: "ok",
		AssetsSeen: 42, AddedCount: 2, ChangedCount: 1, MissingCount: 0,
		DraftID: "draft-sync-1", StartedAt: t0, CompletedAt: t0.Add(3 * time.Second),
	}); err != nil {
		t.Fatalf("SaveCollectorRun: %v", err)
	}
	runs, err := st.ListCollectorRuns(ctx, "vcenter-prod", 10)
	if err != nil || len(runs) != 1 || runs[0].AssetsSeen != 42 {
		t.Fatalf("ListCollectorRuns: got=%+v err=%v", runs, err)
	}

	tTie := time.Date(2027, 4, 3, 12, 0, 0, 0, time.UTC)
	for _, id := range []string{"crun-tie-a", "crun-tie-c", "crun-tie-b"} {
		if err := st.SaveCollectorRun(ctx, store.CollectorRun{
			ID:          id,
			SourceName:  "tie-source",
			SourceType:  "nmap",
			Status:      "ok",
			StartedAt:   tTie,
			CompletedAt: tTie.Add(time.Second),
		}); err != nil {
			t.Fatalf("SaveCollectorRun(%s): %v", id, err)
		}
	}
	tieRuns, err := st.ListCollectorRuns(ctx, "tie-source", 10)
	if err != nil {
		t.Fatalf("ListCollectorRuns tie-break: %v", err)
	}
	if len(tieRuns) != 3 || tieRuns[0].ID != "crun-tie-c" || tieRuns[1].ID != "crun-tie-b" || tieRuns[2].ID != "crun-tie-a" {
		t.Fatalf("ListCollectorRuns tie-break order = %+v, want [crun-tie-c, crun-tie-b, crun-tie-a]", tieRuns)
	}

	// 6. RecurringDowntimes CRUD, validation, update preservation, and deterministic ordering.
	if err := st.UpsertRecurringDowntime(ctx, domain.RecurringDowntime{
		ID: "", Name: "Missing ID", TargetType: domain.RecurringTargetHost, HostName: "web-01",
		ScheduleKind: domain.ScheduleKindDaily, StartHour: 2, StartMinute: 0, DurationMinutes: 60, Timezone: "UTC",
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for missing recurring downtime ID, got %v", err)
	}
	if err := st.UpsertRecurringDowntime(ctx, domain.RecurringDowntime{
		ID: "rd-bad-tz", Name: "Bad TZ", TargetType: domain.RecurringTargetHost, HostName: "web-01",
		ScheduleKind: domain.ScheduleKindDaily, StartHour: 2, StartMinute: 0, DurationMinutes: 60, Timezone: "Mars/Olympus",
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid timezone, got %v", err)
	}

	rd1 := domain.RecurringDowntime{
		ID:              "rd-b",
		Name:            "Weekly DB Maintenance",
		TargetType:      domain.RecurringTargetHostgroup,
		TargetName:      "databases",
		IncludeServices: true,
		ScheduleKind:    domain.ScheduleKindWeekly,
		Weekdays:        []int{6, 0, 6},
		StartHour:       3,
		StartMinute:     30,
		DurationMinutes: 120,
		Timezone:        "Europe/Paris",
		Fixed:           true,
		Comment:         "Weekend patching",
		Author:          "alice",
		Enabled:         true,
	}
	rd2 := domain.RecurringDowntime{
		ID:              "rd-a",
		Name:            "Monthly Patch Window",
		TargetType:      domain.RecurringTargetHost,
		HostName:        "web-01",
		ScheduleKind:    domain.ScheduleKindMonthly,
		DayOfMonth:      31,
		StartHour:       1,
		StartMinute:     0,
		DurationMinutes: 60,
		Timezone:        "UTC",
		Fixed:           false,
		Comment:         "Monthly reboot",
		Author:          "bob",
		Enabled:         true,
	}
	if err := st.UpsertRecurringDowntime(ctx, rd1); err != nil {
		t.Fatalf("UpsertRecurringDowntime(rd1): %v", err)
	}
	if err := st.UpsertRecurringDowntime(ctx, rd2); err != nil {
		t.Fatalf("UpsertRecurringDowntime(rd2): %v", err)
	}
	gotRD1, err := st.GetRecurringDowntime(ctx, rd1.ID)
	if err != nil {
		t.Fatalf("GetRecurringDowntime(rd1): %v", err)
	}
	if gotRD1.Name != rd1.Name || !gotRD1.IncludeServices || len(gotRD1.Weekdays) != 2 || gotRD1.Weekdays[0] != 0 || gotRD1.Weekdays[1] != 6 || gotRD1.Author != "alice" || gotRD1.Timezone != "Europe/Paris" {
		t.Fatalf("unexpected rd1 roundtrip: %+v", gotRD1)
	}

	listedRD, err := st.ListRecurringDowntimes(ctx)
	if err != nil {
		t.Fatalf("ListRecurringDowntimes: %v", err)
	}
	if len(listedRD) != 2 || listedRD[0].ID != "rd-a" || listedRD[1].ID != "rd-b" {
		t.Fatalf("ListRecurringDowntimes order = %+v, want [rd-a, rd-b]", listedRD)
	}

	// Update preserves original CreatedAt and Author.
	origCreated := gotRD1.CreatedAt
	rd1Upd := *gotRD1
	rd1Upd.Comment = "Updated patching window"
	rd1Upd.Enabled = false
	rd1Upd.Author = "mallory"
	if err := st.UpsertRecurringDowntime(ctx, rd1Upd); err != nil {
		t.Fatalf("UpsertRecurringDowntime update: %v", err)
	}
	gotRD1After, err := st.GetRecurringDowntime(ctx, rd1.ID)
	if err != nil {
		t.Fatalf("GetRecurringDowntime after update: %v", err)
	}
	if gotRD1After.Comment != "Updated patching window" || gotRD1After.Enabled || gotRD1After.Author != "alice" || !gotRD1After.CreatedAt.Equal(origCreated) {
		t.Fatalf("unexpected rd1 after update: %+v (origCreated=%v)", gotRD1After, origCreated)
	}

	if err := st.DeleteRecurringDowntime(ctx, rd1.ID); err != nil {
		t.Fatalf("DeleteRecurringDowntime(rd1): %v", err)
	}
	if _, err := st.GetRecurringDowntime(ctx, rd1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := st.DeleteRecurringDowntime(ctx, "rd-does-not-exist"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing recurring downtime, got %v", err)
	}
	_ = st.DeleteRecurringDowntime(ctx, rd2.ID)
}
