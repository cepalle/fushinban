// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
	"github.com/cepalle/fushinban/internal/store"
)

func TestGroupDowntimeAPI_ScopeRBACPropagationAndAudit(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Date(2027, 9, 1, 12, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return now }

	// Enrich live hosts/services with groups, realms, and parent->child relationship:
	// host-a (group-a, mixed-grp, realm Europe) -> parent of host-a-grp (realm Europe)
	// host-b (group-b, mixed-grp, realm US)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a", Realm: "Europe", HostGroups: []string{"group-a", "mixed-grp"},
		State: domain.HostUp, StateType: domain.StateHard, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a-grp", Realm: "Europe", HostGroups: []string{"children-a"}, Parents: []string{"host-a"},
		State: domain.HostUp, StateType: domain.StateHard, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-b", Realm: "US", HostGroups: []string{"group-b", "mixed-grp"},
		State: domain.HostUp, StateType: domain.StateHard, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-a", Description: "HTTP", Realm: "Europe", ServiceGroups: []string{"web-sg"},
		State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-a-grp", Description: "PING", Realm: "Europe",
		State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-b", Description: "DB", Realm: "US", ServiceGroups: []string{"web-sg"},
		State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-b", Description: "SHARED", Realm: "US",
		State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now,
	})
	srv.stateCache.forget(now)

	// 1. Viewer role gets 403.
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_viewer"], map[string]any{
		"target_type": "hostgroup",
		"target_name": "group-a",
		"comment":     "viewer attempt",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Non-existent hostgroup returns 404 for unrestricted admin,
	//    and 403 (identical to out-of-scope group!) for restricted alice_op — zero existence oracle!
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["admin"], map[string]any{
		"target_type": "hostgroup",
		"target_name": "ghost-group",
		"comment":     "missing group",
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown group as admin, got %d: %s", rec.Code, rec.Body.String())
	}

	recGhost := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_op"], map[string]any{
		"target_type": "hostgroup",
		"target_name": "ghost-group",
		"comment":     "probe nonexistent",
	})
	if recGhost.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unknown group as restricted caller (no oracle), got %d: %s", recGhost.Code, recGhost.Body.String())
	}

	// 3. Existing group with 0 in-scope objects for alice_op returns the EXACT same 403 error code & detail.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_op"], map[string]any{
		"target_type": "hostgroup",
		"target_name": "group-b",
		"comment":     "out of scope",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for 0 in-scope objects, got %d: %s", rec.Code, rec.Body.String())
	}
	var probGhost, probHidden ProblemDetails
	_ = json.Unmarshal(recGhost.Body.Bytes(), &probGhost)
	_ = json.Unmarshal(rec.Body.Bytes(), &probHidden)
	if probGhost.Code != probHidden.Code || probGhost.Detail != probHidden.Detail {
		t.Fatalf("oracle leak: nonexistent=%+v vs out-of-scope=%+v", probGhost, probHidden)
	}

	// 4. Empty comment rejected with 400.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_op"], map[string]any{
		"target_type": "hostgroup",
		"target_name": "group-a",
		"comment":     "   ",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty comment, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. alice_op schedules hostgroup group-a with propagate=true and include_services=true:
	// resolves host-a -> child host-a-grp + services host-a/HTTP and host-a-grp/PING = 4 scheduled, 0 denied.
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_op"], map[string]any{
		"target_type":      "hostgroup",
		"target_name":      "group-a",
		"include_services": true,
		"propagate":        true,
		"comment":          "  european release  ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for group-a downtime, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp GroupDowntimeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.TargetType != "hostgroup" || resp.TargetName != "group-a" || resp.Scheduled != 4 || resp.Failed != 0 || resp.Denied != 0 {
		t.Fatalf("unexpected group-a response: %+v", resp)
	}
	if len(br.cmds) != 4 {
		t.Fatalf("expected 4 dispatched commands, got %d", len(br.cmds))
	}
	for _, cmd := range br.cmds {
		if cmd.Comment != "european release" {
			t.Fatalf("expected trimmed comment, got %q", cmd.Comment)
		}
	}

	// Verify audit log recorded SCHEDULE_GROUP_DOWNTIME.
	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	foundAudit := false
	for _, a := range audits {
		if a.Action == "SCHEDULE_GROUP_DOWNTIME" && a.Target == "hostgroup:group-a" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected SCHEDULE_GROUP_DOWNTIME audit entry, got %+v", audits)
	}

	// 6. Mixed group for alice_op: schedules ONLY host-a (in-scope), NEVER leaks hidden host-b into denied!
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_op"], map[string]any{
		"target_type": "hostgroup",
		"target_name": "mixed-grp",
		"comment":     "mixed maintenance",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for mixed-grp, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Scheduled != 1 || resp.Denied != 0 || resp.Failed != 0 {
		t.Fatalf("expected scheduled=1 denied=0 (no hidden member count leak) failed=0, got %+v", resp)
	}
	if len(br.cmds) != 1 || br.cmds[0].HostName != "host-a" {
		t.Fatalf("expected ONLY host-a dispatched, got %+v", br.cmds)
	}

	// 7. Servicegroup and Realm support (hidden out-of-scope servicegroup members never leak into denied).
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["alice_op"], map[string]any{
		"target_type": "servicegroup",
		"target_name": "web-sg",
		"comment":     "sg maint",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for servicegroup, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Scheduled != 1 || resp.Denied != 0 {
		t.Fatalf("expected servicegroup scheduled=1 denied=0 (no hidden member leak), got %+v", resp)
	}

	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/downtimes/group", tokens["admin"], map[string]any{
		"target_type":      "realm",
		"target_name":      "Europe",
		"include_services": true,
		"comment":          "eu maint",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for realm, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Scheduled != 4 || resp.Denied != 0 {
		t.Fatalf("expected realm Europe scheduled=4 denied=0, got %+v", resp)
	}
}

func TestRecurringDowntimesAPI_CRUDScopePreviewAndMaterialization(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Date(2027, 9, 1, 0, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return now }

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a", Realm: "Europe", HostGroups: []string{"group-a", "mixed-grp"},
		State: domain.HostUp, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-b", Realm: "US", HostGroups: []string{"group-b", "mixed-grp"},
		State: domain.HostUp, UpdatedAt: now,
	})
	srv.stateCache.forget(now)

	// 1. Preview endpoint works for viewer+ and returns 5 occurrences with start_time/end_time.
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes/preview", tokens["alice_viewer"], map[string]any{
		"schedule_kind":    "monthly",
		"day_of_month":     31,
		"start_hour":       2,
		"start_minute":     30,
		"duration_minutes": 90,
		"timezone":         "Europe/Paris",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from preview for viewer, got %d: %s", rec.Code, rec.Body.String())
	}
	var prev RecurringDowntimePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if len(prev.Occurrences) != 5 || prev.Timezone != "Europe/Paris" {
		t.Fatalf("unexpected preview response: %+v", prev)
	}
	for i, occ := range prev.Occurrences {
		if occ.EndTime.Sub(occ.StartTime) != 90*time.Minute {
			t.Fatalf("occ[%d] duration = %v, want 90m", i, occ.EndTime.Sub(occ.StartTime))
		}
	}

	// 2. Viewer cannot create recurring downtime (403).
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["alice_viewer"], map[string]any{
		"name": "Viewer Attempt", "target_type": "host", "host_name": "host-a",
		"schedule_kind": "daily", "start_hour": 2, "start_minute": 0, "duration_minutes": 60, "timezone": "UTC",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer create, got %d", rec.Code)
	}

	// 3. Scoped operator cannot create schedule on out-of-scope host OR mixed group containing out-of-scope host (403).
	for _, body := range []map[string]any{
		{
			"name": "Bob Host", "target_type": "host", "host_name": "host-b",
			"schedule_kind": "daily", "start_hour": 2, "start_minute": 0, "duration_minutes": 60, "timezone": "UTC",
		},
		{
			"name": "Mixed Group", "target_type": "hostgroup", "target_name": "mixed-grp",
			"schedule_kind": "daily", "start_hour": 2, "start_minute": 0, "duration_minutes": 60, "timezone": "UTC",
		},
	} {
		rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["alice_op"], body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for out-of-scope create %v, got %d: %s", body["name"], rec.Code, rec.Body.String())
		}
	}

	// 4. Scoped operator creates in-scope schedule -> 201 Created, immediate materialization fires for 48h horizon (2 windows!), audited!
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["alice_op"], map[string]any{
		"name":             "Host A Nightly",
		"target_type":      "host",
		"host_name":        "host-a",
		"schedule_kind":    "daily",
		"start_hour":       2,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
		"comment":          "password=supersecret patching",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on create, got %d: %s", rec.Code, rec.Body.String())
	}
	var created domain.RecurringDowntime
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.ID == "" || len(created.NextOccurrences) != 5 || !created.Enabled || !created.Fixed {
		t.Fatalf("unexpected created recurring downtime: %+v", created)
	}
	// Immediate materialization should have dispatched 2 upcoming windows within 48h with deterministic IDs.
	if len(br.cmds) != 2 {
		t.Fatalf("expected 2 immediately materialized commands, got %d: %+v", len(br.cmds), br.cmds)
	}
	wantDetID := downtime.OccurrenceID(created.ID, time.Date(2027, 9, 1, 2, 0, 0, 0, time.UTC))
	if br.cmds[0].TargetID != wantDetID {
		t.Fatalf("expected deterministic TargetID %q, got %q", wantDetID, br.cmds[0].TargetID)
	}

	// Admin creates a schedule on host-b so we can verify list isolation and PUT/DELETE scope checks.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["admin"], map[string]any{
		"name": "Host B Weekly", "target_type": "host", "host_name": "host-b",
		"schedule_kind": "weekly", "weekdays": []int{0}, "start_hour": 3, "start_minute": 0,
		"duration_minutes": 120, "timezone": "UTC", "comment": "bob weekly",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create failed: %d %s", rec.Code, rec.Body.String())
	}
	var bobSched domain.RecurringDowntime
	if err := json.Unmarshal(rec.Body.Bytes(), &bobSched); err != nil {
		t.Fatal(err)
	}

	// 5. GET /api/v1/recurring-downtimes is contact-scoped AND redacts viewer comments.
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/recurring-downtimes", tokens["alice_viewer"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer list failed: %d %s", rec.Code, rec.Body.String())
	}
	var listed []domain.RecurringDowntime
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != created.ID || len(listed[0].NextOccurrences) != 5 {
		t.Fatalf("expected alice_viewer to see ONLY her own schedule with 5 next_occurrences, got %+v", listed)
	}
	if listed[0].Comment == "password=supersecret patching" {
		t.Fatalf("expected viewer comment redaction, got raw secret %q", listed[0].Comment)
	}

	// Admin sees both schedules.
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/recurring-downtimes", tokens["admin"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin list failed: %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 {
		t.Fatalf("expected admin to see 2 schedules, got %d", len(listed))
	}

	// 6. PUT validates BOTH old and new target:
	// (a) alice_op cannot update Bob's schedule (old target out of scope -> 403).
	rec = doAuthedJSON(t, srv, http.MethodPut, "/api/v1/recurring-downtimes/"+bobSched.ID, tokens["alice_op"], map[string]any{
		"name": "Hijack", "target_type": "host", "host_name": "host-a",
		"schedule_kind": "daily", "start_hour": 2, "start_minute": 0, "duration_minutes": 60, "timezone": "UTC",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 updating out-of-scope old target, got %d", rec.Code)
	}
	// (b) alice_op cannot move her own schedule onto Bob's host-b (new target out of scope -> 403).
	rec = doAuthedJSON(t, srv, http.MethodPut, "/api/v1/recurring-downtimes/"+created.ID, tokens["alice_op"], map[string]any{
		"name": "Move To Bob", "target_type": "host", "host_name": "host-b",
		"schedule_kind": "daily", "start_hour": 2, "start_minute": 0, "duration_minutes": 60, "timezone": "UTC",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 updating to out-of-scope new target, got %d", rec.Code)
	}
	// (c) alice_op CAN update her own schedule to group-a (in-scope) -> 200 OK.
	rec = doAuthedJSON(t, srv, http.MethodPut, "/api/v1/recurring-downtimes/"+created.ID, tokens["alice_op"], map[string]any{
		"name": "Group A Nightly", "target_type": "hostgroup", "target_name": "group-a",
		"schedule_kind": "daily", "start_hour": 4, "start_minute": 0, "duration_minutes": 45, "timezone": "UTC",
		"comment": "updated group maint",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid update, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. DELETE validates scope: alice_op cannot delete Bob's schedule (403), CAN delete her own (204).
	rec = doAuthedJSON(t, srv, http.MethodDelete, "/api/v1/recurring-downtimes/"+bobSched.ID, tokens["alice_op"], nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting out-of-scope schedule, got %d", rec.Code)
	}
	rec = doAuthedJSON(t, srv, http.MethodDelete, "/api/v1/recurring-downtimes/"+created.ID, tokens["alice_op"], nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting own schedule, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doAuthedJSON(t, srv, http.MethodDelete, "/api/v1/recurring-downtimes/"+created.ID, tokens["alice_op"], nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting already deleted schedule, got %d", rec.Code)
	}

	// Verify CREATE/UPDATE/DELETE audit entries were all written.
	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	seenActions := map[string]bool{}
	for _, a := range audits {
		seenActions[a.Action] = true
	}
	for _, want := range []string{"CREATE_RECURRING_DOWNTIME", "UPDATE_RECURRING_DOWNTIME", "DELETE_RECURRING_DOWNTIME"} {
		if !seenActions[want] {
			t.Errorf("missing expected audit action %q (seen=%v)", want, seenActions)
		}
	}
}

// H3 regression: editing, pausing (enabled:false), and deleting a recurring schedule
// cancels obsolete active/future materialized windows in store AND dispatches DEL_HOST_DOWNTIME / DEL_SVC_DOWNTIME.
func TestRecurringDowntimesAPI_UpdatePauseDeleteCancelsMaterializedWindows(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Date(2027, 9, 1, 0, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return now }

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a", Realm: "Europe", HostGroups: []string{"group-a"}, State: domain.HostUp, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-a", Description: "HTTP", Realm: "Europe", State: domain.ServiceOK, UpdatedAt: now,
	})
	srv.stateCache.forget(now)

	// Create hostgroup schedule with include_services=true -> materializes host-a + host-a/HTTP x 2 days = 4 windows.
	br.cmds = nil
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["admin"], map[string]any{
		"name":             "Group A Full",
		"target_type":      "hostgroup",
		"target_name":      "group-a",
		"include_services": true,
		"schedule_kind":    "daily",
		"start_hour":       2,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", rec.Code, rec.Body.String())
	}
	var sched domain.RecurringDowntime
	if err := json.Unmarshal(rec.Body.Bytes(), &sched); err != nil {
		t.Fatal(err)
	}
	if len(br.cmds) != 4 {
		t.Fatalf("expected 4 initial materialized commands (2 host + 2 svc), got %d", len(br.cmds))
	}

	// 1. Update start_hour 02:00 -> 05:00: all 4 old 02:00 windows must be cancelled (2 DEL_HOST + 2 DEL_SVC)
	//    and 4 new 05:00 windows materialized.
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPut, "/api/v1/recurring-downtimes/"+sched.ID, tokens["admin"], map[string]any{
		"name":             "Group A Shifted",
		"target_type":      "hostgroup",
		"target_name":      "group-a",
		"include_services": true,
		"schedule_kind":    "daily",
		"start_hour":       5,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update shift failed: %d %s", rec.Code, rec.Body.String())
	}
	var delHost, delSvc, schedNew int
	for _, cmd := range br.cmds {
		switch cmd.Kind {
		case domain.CmdCancelDowntime:
			if cmd.ObjectType == domain.ObjectService {
				delSvc++
			} else {
				delHost++
			}
		case domain.CmdScheduleDowntime:
			schedNew++
		}
	}
	if delHost != 2 || delSvc != 2 || schedNew != 4 {
		t.Fatalf("update shift commands mismatch: delHost=%d delSvc=%d schedNew=%d (want 2, 2, 4)", delHost, delSvc, schedNew)
	}
	prefixDts, err := st.ListDowntimesByIDPrefix(ctx, downtime.ScheduleIDPrefix(sched.ID))
	if err != nil {
		t.Fatalf("ListDowntimesByIDPrefix: %v", err)
	}
	var activeCount, cancelledCount int
	for _, dt := range prefixDts {
		if dt.Cancelled {
			cancelledCount++
		} else {
			activeCount++
		}
	}
	if activeCount != 4 || cancelledCount != 4 {
		t.Fatalf("expected 4 active (05:00) + 4 cancelled (02:00), got active=%d cancelled=%d", activeCount, cancelledCount)
	}

	// 2. Pause schedule (enabled: false) -> cancels all 4 active 05:00 windows (2 DEL_HOST + 2 DEL_SVC) and schedules 0 new.
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPut, "/api/v1/recurring-downtimes/"+sched.ID, tokens["admin"], map[string]any{
		"name":             "Group A Shifted",
		"target_type":      "hostgroup",
		"target_name":      "group-a",
		"include_services": true,
		"schedule_kind":    "daily",
		"start_hour":       5,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
		"enabled":          false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pause failed: %d %s", rec.Code, rec.Body.String())
	}
	delHost, delSvc, schedNew = 0, 0, 0
	for _, cmd := range br.cmds {
		switch cmd.Kind {
		case domain.CmdCancelDowntime:
			if cmd.ObjectType == domain.ObjectService {
				delSvc++
			} else {
				delHost++
			}
		case domain.CmdScheduleDowntime:
			schedNew++
		}
	}
	if delHost != 2 || delSvc != 2 || schedNew != 0 {
		t.Fatalf("pause commands mismatch: delHost=%d delSvc=%d schedNew=%d (want 2, 2, 0)", delHost, delSvc, schedNew)
	}

	// 3. Create a fresh schedule and DELETE it -> cancels all its future windows in store AND dispatches DEL_HOST_DOWNTIME.
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["admin"], map[string]any{
		"name":             "Delete Me",
		"target_type":      "host",
		"host_name":        "host-a",
		"schedule_kind":    "daily",
		"start_hour":       6,
		"start_minute":     0,
		"duration_minutes": 30,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create delete-me failed: %d %s", rec.Code, rec.Body.String())
	}
	var toDel domain.RecurringDowntime
	_ = json.Unmarshal(rec.Body.Bytes(), &toDel)

	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodDelete, "/api/v1/recurring-downtimes/"+toDel.ID, tokens["admin"], nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(br.cmds) != 2 || br.cmds[0].Kind != domain.CmdCancelDowntime || br.cmds[1].Kind != domain.CmdCancelDowntime {
		t.Fatalf("expected 2 DEL_HOST_DOWNTIME commands on delete, got %+v", br.cmds)
	}
	afterDel, _ := st.ListDowntimesByIDPrefix(ctx, downtime.ScheduleIDPrefix(toDel.ID))
	if len(afterDel) != 2 || !afterDel[0].Cancelled || !afterDel[1].Cancelled {
		t.Fatalf("expected both materialized windows cancelled in store on delete, got %+v", afterDel)
	}
}

// H4 + M1 + B1 + M2 regressions at API layer:
//   - H4: POST and PUT reject schedules resolving to >5,000 targets with HTTP 400 too_many_targets.
//   - M1: Wired RecurringDowntimeMaterializer wakes asynchronously without blocking HTTP POST/PUT.
//   - B1: API fallback materializer checks GetDowntimesByIDs directly even with >5,000 stored downtimes.
//   - M2: GET /api/v1/downtimes surfaces nearest active/upcoming windows ahead of >5,000 far-future downtimes.
func TestRecurringDowntimesAPI_TargetLimitAsyncWakeAndOver5000Downtimes(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Date(2027, 9, 1, 0, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return now }

	// Seed 5,001 hosts in group "massive-grp" (> maxGroupDowntimeTargets = 5,000).
	for i := range maxGroupDowntimeTargets + 1 {
		_ = st.UpsertHostStatus(ctx, domain.HostStatus{
			Name:       fmt.Sprintf("mass-host-%05d", i),
			HostGroups: []string{"massive-grp"},
			Realm:      "Europe",
			State:      domain.HostUp,
			UpdatedAt:  now,
		})
	}
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a", HostGroups: []string{"small-grp"}, Realm: "Europe", State: domain.HostUp, UpdatedAt: now,
	})
	srv.stateCache.forget(now)

	// H4 POST: >5,000 targets rejected with 400 too_many_targets.
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["admin"], map[string]any{
		"name":             "Too Large",
		"target_type":      "hostgroup",
		"target_name":      "massive-grp",
		"schedule_kind":    "daily",
		"start_hour":       2,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 too_many_targets on POST, got %d: %s", rec.Code, rec.Body.String())
	}
	var prob ProblemDetails
	_ = json.Unmarshal(rec.Body.Bytes(), &prob)
	if prob.Code != "too_many_targets" {
		t.Fatalf("expected code too_many_targets, got %+v", prob)
	}

	// Create valid small schedule, then verify H4 on PUT expanding into massive-grp -> 400 too_many_targets.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["admin"], map[string]any{
		"name":             "Small Valid",
		"target_type":      "hostgroup",
		"target_name":      "small-grp",
		"schedule_kind":    "daily",
		"start_hour":       2,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("small create failed: %d %s", rec.Code, rec.Body.String())
	}
	var small domain.RecurringDowntime
	_ = json.Unmarshal(rec.Body.Bytes(), &small)

	rec = doAuthedJSON(t, srv, http.MethodPut, "/api/v1/recurring-downtimes/"+small.ID, tokens["admin"], map[string]any{
		"name":             "Expand Too Large",
		"target_type":      "hostgroup",
		"target_name":      "massive-grp",
		"schedule_kind":    "daily",
		"start_hour":       2,
		"start_minute":     0,
		"duration_minutes": 60,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 too_many_targets on PUT, got %d: %s", rec.Code, rec.Body.String())
	}
	prob = ProblemDetails{}
	_ = json.Unmarshal(rec.Body.Bytes(), &prob)
	if prob.Code != "too_many_targets" {
		t.Fatalf("expected code too_many_targets on PUT, got %+v", prob)
	}

	// B1 + M2: Seed 5,200 far-future downtimes plus a cancelled recurring downtime and a nearest active window.
	// Use real wall-clock offsets for M2 because memory.ListDowntimesFiltered compares against time.Now().UTC().
	realNow := time.Now().UTC()
	for i := range 5200 {
		start := realNow.Add(time.Duration(100+i) * time.Hour)
		_ = st.UpsertDowntime(ctx, domain.Downtime{
			ID: fmt.Sprintf("far-future-%05d", i), ObjectType: domain.ObjectHost,
			HostName: "host-a", Author: "ops", Comment: "future",
			StartTime: start, EndTime: start.Add(time.Hour), Fixed: true, CreatedAt: realNow,
		})
	}
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "nearest-active-today", ObjectType: domain.ObjectHost, HostName: "host-a",
		Author: "ops", Comment: "today", StartTime: realNow.Add(-5 * time.Minute),
		EndTime: realNow.Add(55 * time.Minute), Fixed: true, Active: true, CreatedAt: realNow,
	})

	// M2: GET /api/v1/downtimes returns nearest-active-today FIRST despite 5,200 far-future downtimes!
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/downtimes", tokens["admin"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/downtimes failed: %d", rec.Code)
	}
	var listedDts []domain.Downtime
	if err := json.Unmarshal(rec.Body.Bytes(), &listedDts); err != nil {
		t.Fatal(err)
	}
	if len(listedDts) == 0 || listedDts[0].ID != "nearest-active-today" {
		t.Fatalf("expected nearest-active-today first under >5000 downtimes, got len=%d first=%+v", len(listedDts), listedDts[:min(len(listedDts), 2)])
	}

	// B1 API fallback: cancel one of small's materialized windows, then trigger fallback again -> must NOT resurrect it!
	occ1ID := downtime.ObjectOccurrenceID(downtime.OccurrenceID(small.ID, time.Date(2027, 9, 1, 2, 0, 0, 0, time.UTC)), domain.ObjectHost, "host-a", "")
	byID, _ := st.GetDowntimesByIDs(ctx, []string{occ1ID})
	cancelledOcc := byID[occ1ID]
	cancelledOcc.Cancelled = true
	cancelledOcc.Active = false
	_ = st.UpsertDowntime(ctx, cancelledOcc)

	br.cmds = nil
	srv.triggerImmediateMaterialize(ctx, small)
	if len(br.cmds) != 0 {
		t.Fatalf("API fallback resurrected or re-sent recurring downtime with >5000 stored rows: %+v", br.cmds)
	}
	byIDAfter, _ := st.GetDowntimesByIDs(ctx, []string{occ1ID})
	if !byIDAfter[occ1ID].Cancelled {
		t.Fatalf("cancelled recurring downtime %s was overwritten by API fallback!", occ1ID)
	}

	// M1: When RecurringDowntimeMaterializer is wired, POST wakes it asynchronously with zero synchronous SendCommand calls.
	var asyncTriggers atomic.Int64
	srv.recurringMaterializer = &stubAsyncMaterializer{triggers: &asyncTriggers}
	br.cmds = nil
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/recurring-downtimes", tokens["admin"], map[string]any{
		"name":             "Async Woken",
		"target_type":      "host",
		"host_name":        "host-a",
		"schedule_kind":    "daily",
		"start_hour":       3,
		"start_minute":     0,
		"duration_minutes": 30,
		"timezone":         "UTC",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("async create failed: %d %s", rec.Code, rec.Body.String())
	}
	if asyncTriggers.Load() != 1 || len(br.cmds) != 0 {
		t.Fatalf("expected 1 async trigger and 0 synchronous SendCommand calls, got triggers=%d cmds=%d", asyncTriggers.Load(), len(br.cmds))
	}
}

type stubAsyncMaterializer struct {
	triggers *atomic.Int64
}

func (s *stubAsyncMaterializer) TriggerRecurringDowntimeAsync() {
	s.triggers.Add(1)
}
