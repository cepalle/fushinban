// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestWave7_ComputeObjectAvailability_ExactPercentages(t *testing.T) {
	from := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(4 * time.Hour) // 14400s total

	entries := []domain.StateHistoryEntry{
		{ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", State: "OK", StateType: domain.StateHard, OccurredAt: from.Add(-5 * time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateHard, OccurredAt: from.Add(2 * time.Hour)},
		{ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", State: "WARNING", StateType: domain.StateSoft, OccurredAt: from.Add(2*time.Hour + 30*time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", State: "OK", StateType: domain.StateHard, OccurredAt: from.Add(3 * time.Hour)},
	}
	// Scheduled downtime covers the first 30m of the CRITICAL outage (2:00..2:30).
	dts := []domain.Downtime{
		{
			ID: "dt-1", ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
			StartTime: from.Add(2 * time.Hour), EndTime: from.Add(2*time.Hour + 30*time.Minute),
		},
	}

	got := computeObjectAvailability(domain.ObjectService, "web-01", "HTTP", from, to, entries, dts, false, "")
	if math.Abs(got.StatePercent["OK"]-75) > 0.01 {
		t.Fatalf("expected OK=75%%, got %+v", got)
	}
	if math.Abs(got.ScheduledDowntimePct-12.5) > 0.01 {
		t.Fatalf("expected DT=12.5%%, got %+v", got)
	}
	if math.Abs(got.StatePercent["CRITICAL"]-12.5) > 0.01 {
		t.Fatalf("expected CRITICAL=12.5%%, got %+v", got)
	}
	if math.Abs(got.AvailabilityPct-87.5) > 0.01 {
		t.Fatalf("expected Availability=87.5%% (OK+DT), got %+v", got)
	}
}

func TestWave7_JSONCGIsReportsGlobalAnnotationsAndCmdParity(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	broker := newContactScopeBroker()
	broker.objs["host_groups"] = []domain.HostGroup{
		{Name: "web", Alias: "Web Tier", Members: []string{"host-a", "host-b"}},
	}
	broker.objs["service_groups"] = []domain.ServiceGroup{
		{Name: "http", Alias: "HTTP Tier", Members: []domain.ServiceKey{{HostName: "host-a", Description: "HTTP"}}},
	}

	now := time.Now().UTC().Truncate(time.Minute)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "host-a", State: domain.HostUp, Output: "UP", PerfdataRaw: "rta=1ms"})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "host-b", State: domain.HostDown, Output: "DOWN"})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "host-a", Description: "HTTP", State: domain.ServiceCritical, Output: "CRIT"})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "host-b", Description: "DB", State: domain.ServiceOK, Output: "OK"})

	_ = st.UpsertDowntime(ctx, domain.Downtime{ID: "dt-a", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "admin", Comment: "maint-a", StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Active: true})
	_ = st.UpsertDowntime(ctx, domain.Downtime{ID: "dt-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "admin", Comment: "maint-b", StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Active: true})
	_ = st.UpsertComment(ctx, domain.Comment{ID: "c-a", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "admin", Content: "note-a", CreatedAt: now})
	_ = st.UpsertComment(ctx, domain.Comment{ID: "c-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "admin", Content: "note-b", CreatedAt: now})
	_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{ID: "a-a", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "admin", Comment: "ack-a", Active: true, CreatedAt: now})
	_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{ID: "a-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "admin", Comment: "ack-b", Active: true, CreatedAt: now})

	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "host-a", State: "UP", StateType: domain.StateHard, Output: "ok", OccurredAt: now.Add(-2 * time.Hour)})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: "host-a", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateHard, Output: "err", OccurredAt: now.Add(-30 * time.Minute)})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "host-b", State: "DOWN", StateType: domain.StateHard, Output: "down", OccurredAt: now.Add(-20 * time.Minute)})
	_ = st.AppendNotification(ctx, store.NotificationLogEntry{ObjectType: domain.ObjectHost, HostName: "host-a", NotificationType: domain.NotificationProblem, State: "DOWN", ContactName: "alice", CommandName: "notify_email", Output: "sent", Success: true, OccurredAt: now.Add(-15 * time.Minute)})

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "wave7-test-jwt-secret-at-least-32-bytes",
	})
	defer srv.Close()
	h := srv.Handler()

	adminUser, err := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin", DisplayName: "Admin"})
	if err != nil {
		t.Fatal(err)
	}
	aliceUser, err := st.CreateUser(ctx, store.User{Username: "alice", Role: "operator", DisplayName: "Alice", ContactName: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	adminTok, _, _ := srv.Auth().IssueToken(adminUser)
	aliceTok, _, _ := srv.Auth().IssueToken(aliceUser)

	doGet := func(path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. statusjson.cgi (including /nagios/cgi-bin alias) and contact-scoping.
	for _, prefix := range []string{"/cgi-bin", "/nagios/cgi-bin"} {
		rec := doGet(prefix+"/statusjson.cgi?query=hostlist", aliceTok)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s statusjson hostlist failed: %d %s", prefix, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"format_version":1`) || !strings.Contains(rec.Body.String(), "host-a") || strings.Contains(rec.Body.String(), "host-b") {
			t.Fatalf("unexpected scoped statusjson hostlist: %s", rec.Body.String())
		}
	}
	for _, q := range []string{"hostcount", "servicecount", "servicelist", "commentcount", "commentlist", "downtimecount", "downtimelist", "programstatus", "performancedata&hostname=host-a"} {
		if rec := doGet("/cgi-bin/statusjson.cgi?query="+q, adminTok); rec.Code != http.StatusOK {
			t.Fatalf("statusjson query=%s failed: %d %s", q, rec.Code, rec.Body.String())
		}
	}
	if rec := doGet("/cgi-bin/statusjson.cgi?query=host&hostname=host-b", aliceTok); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope host in statusjson, got %d", rec.Code)
	}

	// 2. objectjson.cgi redacts command_line for non-admin and scopes hostgroup members.
	rec := doGet("/cgi-bin/objectjson.cgi?query=command&commandname=check_dummy", aliceTok)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[REDACTED]") {
		t.Fatalf("expected redacted command_line for non-admin, got %d %s", rec.Code, rec.Body.String())
	}
	for _, q := range []string{"hostgrouplist", "hostgroup&hostgroup=web", "servicegrouplist", "servicegroup&servicegroup=http", "contactlist", "contact&contactname=alice", "contactgrouplist", "contactgroup&contactgroup=team-a", "commandlist", "timeperiodlist", "timeperiod&timeperiodname=24x7"} {
		if r := doGet("/cgi-bin/objectjson.cgi?query="+q, aliceTok); r.Code != http.StatusOK {
			t.Fatalf("objectjson query=%s failed: %d %s", q, r.Code, r.Body.String())
		}
	}

	// 3. archivejson.cgi.
	stUnix := now.Add(-3 * time.Hour).Unix()
	enUnix := now.Unix()
	for _, q := range []string{"alertlist", "notificationlist", "statechangelist", "statehistory", "availability", "logentries"} {
		url := "/cgi-bin/archivejson.cgi?query=" + q + "&starttime=" + strconvFormat(stUnix) + "&endtime=" + strconvFormat(enUnix)
		if r := doGet(url, aliceTok); r.Code != http.StatusOK {
			t.Fatalf("archivejson query=%s failed: %d %s", q, r.Code, r.Body.String())
		}
	}

	// 4. Reports endpoints (availability, summary, histogram) respect contact scope.
	if r := doGet("/api/v1/reports/availability?from=3h", aliceTok); r.Code != http.StatusOK || strings.Contains(r.Body.String(), "host-b") {
		t.Fatalf("availability failed or leaked host-b: %d %s", r.Code, r.Body.String())
	}
	if r := doGet("/api/v1/reports/summary?from=3h&limit=10", aliceTok); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "HTTP") || strings.Contains(r.Body.String(), "host-b") {
		t.Fatalf("summary failed or leaked host-b: %d %s", r.Code, r.Body.String())
	}
	if r := doGet("/api/v1/reports/histogram?from=3h&bucket=hour", adminTok); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"CRITICAL":1`) {
		t.Fatalf("histogram failed: %d %s", r.Code, r.Body.String())
	}

	// 5. History ?from=&to=&state=&state_type= filter.
	if r := doGet("/api/v1/history?type=state&from=3h&state=CRITICAL&state_type=hard", adminTok); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "HTTP") || strings.Contains(r.Body.String(), "host-b") {
		t.Fatalf("filtered history failed: %d %s", r.Code, r.Body.String())
	}

	// 6. Global downtimes / comments / acknowledgements respect contact scope.
	for _, ep := range []struct {
		path, want, forbid string
	}{
		{"/api/v1/downtimes", "maint-a", "maint-b"},
		{"/api/v1/comments", "note-a", "note-b"},
		{"/api/v1/acknowledgements", "ack-a", "ack-b"},
	} {
		r := doGet(ep.path, aliceTok)
		if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), ep.want) || strings.Contains(r.Body.String(), ep.forbid) {
			t.Fatalf("%s scoping failed: %d %s", ep.path, r.Code, r.Body.String())
		}
	}

	// 7. cmd.cgi REST parity (expire_time, fixed/duration_sec/trigger_id/host_and_services, extended toggles).
	doPost := func(path string, payload any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+aliceTok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	expire := now.Add(time.Hour).Format(time.RFC3339)
	if r := doPost("/api/v1/commands/acknowledge", map[string]any{"host_name": "host-a", "comment": "exp", "expire_time": expire}); r.Code != http.StatusOK {
		t.Fatalf("ack expire_time failed: %d %s", r.Code, r.Body.String())
	}
	if r := doPost("/api/v1/commands/downtime", map[string]any{"host_name": "host-a", "comment": "flex", "fixed": false, "duration_sec": 600, "trigger_id": "42", "host_and_services": true}); r.Code != http.StatusOK {
		t.Fatalf("downtime extended failed: %d %s", r.Code, r.Body.String())
	}
	for _, feat := range []string{"passive_checks", "event_handler", "flap_detection"} {
		if r := doPost("/api/v1/commands/toggle", map[string]any{"host_name": "host-a", "feature": feat, "enabled": false}); r.Code != http.StatusOK {
			t.Fatalf("toggle %s failed: %d %s", feat, r.Code, r.Body.String())
		}
	}

	broker.mu.Lock()
	defer broker.mu.Unlock()
	if len(broker.cmds) != 5 {
		t.Fatalf("expected 5 dispatched commands, got %d", len(broker.cmds))
	}
	if broker.cmds[0].ExpiresAt == nil {
		t.Fatal("expected ack ExpiresAt to be set")
	}
	if broker.cmds[1].Kind != domain.CmdScheduleHostSvcDowntime || broker.cmds[1].Duration != 600*time.Second || broker.cmds[1].TriggerID != "42" || broker.cmds[1].Fixed == nil || *broker.cmds[1].Fixed {
		t.Fatalf("unexpected extended downtime cmd: %+v", broker.cmds[1])
	}
	if broker.cmds[2].Kind != domain.CmdDisablePassiveChecks || broker.cmds[3].Kind != domain.CmdDisableEventHandler || broker.cmds[4].Kind != domain.CmdDisableFlapDetection {
		t.Fatalf("unexpected toggle kinds: %s, %s, %s", broker.cmds[2].Kind, broker.cmds[3].Kind, broker.cmds[4].Kind)
	}
}

func strconvFormat(v int64) string {
	return json.Number(strings.TrimSpace(string(mustJSON(v)))).String()
}
