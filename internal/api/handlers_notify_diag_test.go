// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type stubResyncBroker struct {
	*stubBroker
	resyncFn func(ctx context.Context, name string) (rpc.ResyncDaemonResponse, error)
}

func (b *stubResyncBroker) ResyncDaemon(ctx context.Context, name string) (rpc.ResyncDaemonResponse, error) {
	if b.resyncFn != nil {
		return b.resyncFn(ctx, name)
	}
	return rpc.ResyncDaemonResponse{OK: true, Daemon: name, ConfigHash: "hash-1"}, nil
}

func seedNotifyDiagServer(t *testing.T, resyncFn func(context.Context, string) (rpc.ResyncDaemonResponse, error)) (*Server, *memory.Store, string, string, string) {
	t.Helper()
	st := memory.New()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	cfgObjs := map[string]any{
		"hash": "diag-hash-1",
		"time_periods": []domain.TimePeriod{
			{
				Name: "24x7",
				Weekdays: map[time.Weekday][]domain.TimeRange{
					time.Sunday:    {{StartMin: 0, EndMin: 1440}},
					time.Monday:    {{StartMin: 0, EndMin: 1440}},
					time.Tuesday:   {{StartMin: 0, EndMin: 1440}},
					time.Wednesday: {{StartMin: 0, EndMin: 1440}},
					time.Thursday:  {{StartMin: 0, EndMin: 1440}},
					time.Friday:    {{StartMin: 0, EndMin: 1440}},
					time.Saturday:  {{StartMin: 0, EndMin: 1440}},
				},
			},
		},
		"commands": []domain.Command{
			{Name: "notify-log-cmd", CommandLine: "builtin://notify_log"},
			{Name: "notify-webhook-ssrf", CommandLine: "builtin://notify_webhook http://127.0.0.1:9999/hook --secret supersecret123"},
			{Name: "notify-external", CommandLine: "/usr/bin/sendmail -t $CONTACTEMAIL$"},
		},
		"contacts": []domain.Contact{
			{
				Name:                        "alice",
				Alias:                       "Alice",
				Email:                       "alice-private@example.internal",
				Pager:                       "+33600000001",
				HostNotificationsEnabled:    true,
				ServiceNotificationsEnabled: true,
				HostNotificationPeriod:      "24x7",
				ServiceNotificationPeriod:   "24x7",
				HostNotificationOptions:     []string{"d", "u", "r"},
				ServiceNotificationOptions:  []string{"w", "c", "u", "r"},
				HostNotificationCommands:    []string{"notify-log-cmd!token=secret-arg"},
				ServiceNotificationCommands: []string{"notify-log-cmd!token=secret-arg"},
			},
			{
				Name:                        "bob",
				Alias:                       "Bob",
				Email:                       "bob-private@example.internal",
				Pager:                       "+33600000002",
				HostNotificationsEnabled:    true,
				ServiceNotificationsEnabled: true,
				HostNotificationPeriod:      "24x7",
				ServiceNotificationPeriod:   "24x7",
				HostNotificationOptions:     []string{"d", "u", "r"},
				ServiceNotificationOptions:  []string{"w", "c", "u", "r"},
				HostNotificationCommands:    []string{"notify-webhook-ssrf"},
				ServiceNotificationCommands: []string{"notify-external"},
			},
		},
		"contact_groups": []domain.ContactGroup{
			{Name: "team-a", Members: []string{"alice", "bob"}},
		},
		"hosts": []domain.Host{
			{
				Name:                 "host-a",
				NotificationsEnabled: true,
				NotificationPeriod:   "24x7",
				NotificationOptions:  []string{"d", "u", "r"},
				BusinessImpact:       domain.ImpactHigh,
				ContactGroups:        []string{"team-a"},
			},
			{
				Name:                 "host-b",
				NotificationsEnabled: true,
				NotificationPeriod:   "24x7",
				NotificationOptions:  []string{"d", "u", "r"},
				Contacts:             []string{"bob"},
			},
		},
		"services": []domain.Service{
			{
				HostName:             "host-a",
				Description:          "HTTP",
				NotificationsEnabled: true,
				NotificationPeriod:   "24x7",
				NotificationOptions:  []string{"w", "c", "r"},
				BusinessImpact:       domain.ImpactHigh,
				Contacts:             []string{"alice", "bob"},
			},
		},
	}

	_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{
		Name:                 "host-a",
		State:                domain.HostDown,
		StateType:            domain.StateHard,
		NotificationsEnabled: true,
		BusinessImpact:       domain.ImpactHigh,
		UpdatedAt:            now,
	})
	_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{
		Name:                 "host-b",
		State:                domain.HostUp,
		StateType:            domain.StateHard,
		NotificationsEnabled: true,
		UpdatedAt:            now,
	})
	_ = st.UpsertServiceStatus(context.Background(), domain.ServiceStatus{
		HostName:             "host-a",
		Description:          "HTTP",
		State:                domain.ServiceCritical,
		StateType:            domain.StateHard,
		NotificationsEnabled: true,
		BusinessImpact:       domain.ImpactHigh,
		UpdatedAt:            now,
	})

	brk := &stubResyncBroker{
		stubBroker: &stubBroker{cfgObjs: cfgObjs},
		resyncFn:   resyncFn,
	}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      strings.Repeat("d", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	srv.nowFunc = func() time.Time { return now }
	t.Cleanup(srv.Close)

	adminTok, _, _ := seedTestUsers(t, srv, st)
	// Create a contact-scoped viewer mapped to "alice".
	rec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username":     "alice-viewer",
		"password":     "alicepass123",
		"role":         "viewer",
		"contact_name": "alice",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create alice-viewer failed: %d %s", rec.Code, rec.Body.String())
	}
	aliceTok := loginForToken(t, srv.Handler(), "alice-viewer", "alicepass123")

	recOp := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "ops-user",
		"password": "opspass1234",
		"role":     "operator",
	})
	if recOp.Code != http.StatusCreated {
		t.Fatalf("create ops-user failed: %d %s", recOp.Code, recOp.Body.String())
	}
	opTok := loginForToken(t, srv.Handler(), "ops-user", "opspass1234")
	return srv, st, adminTok, opTok, aliceTok
}

func TestAPI_SimulateNotification_ScopeRedactionAndRouting(t *testing.T) {
	srv, st, adminTok, _, aliceTok := seedNotifyDiagServer(t, nil)
	h := srv.Handler()

	// Contact-scoped viewer is blocked with 403 on host-b (outside alice's scope).
	rec := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", aliceTok, map[string]any{
		"host_name": "host-b",
		"state":     "DOWN",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope host-b, got %d %s", rec.Code, rec.Body.String())
	}

	// Contact-scoped viewer can simulate host-a, sees contact names & eligibility,
	// NEVER sees private emails/pagers or !secret-arg command arguments!
	rec = doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", aliceTok, map[string]any{
		"host_name":           "host-a",
		"state":               "DOWN",
		"notification_type":   "PROBLEM",
		"notification_number": 1,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for in-scope host-a, got %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"bob-private@example.internal", "alice-private@example.internal", "+33600000002", "secret-arg"} {
		if strings.Contains(body, secret) {
			t.Fatalf("simulate leaked sensitive value %q to viewer: %s", secret, body)
		}
	}
	var sim fsm.NotificationSimulationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &sim); err != nil {
		t.Fatalf("unmarshal simulation result: %v", err)
	}
	if !sim.WouldNotify || len(sim.Contacts) != 2 {
		t.Fatalf("unexpected simulation result: %+v", sim)
	}

	// Active contact downtime on bob is reflected in simulation.
	now := srv.nowTime()
	_ = st.UpsertContactDowntime(context.Background(), domain.ContactDowntime{
		ID:          "cdt-bob",
		ContactName: "bob",
		StartTime:   now.Add(-time.Hour),
		EndTime:     now.Add(time.Hour),
		Active:      true,
	})
	recDT := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
		"host_name": "host-a",
		"state":     "DOWN",
	})
	if recDT.Code != http.StatusOK {
		t.Fatalf("simulate with contact downtime failed: %d %s", recDT.Code, recDT.Body.String())
	}
	var simDT fsm.NotificationSimulationResult
	_ = json.Unmarshal(recDT.Body.Bytes(), &simDT)
	foundBobDT := false
	for _, c := range simDT.Contacts {
		if c.ContactName == "bob" && !c.Eligible && c.SuppressedReason == "contact_downtime" {
			foundBobDT = true
		}
	}
	if !foundBobDT {
		t.Fatalf("expected bob suppressed by contact_downtime, got %+v", simDT.Contacts)
	}

	// Unknown host returns 404 for admin.
	if rec404 := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
		"host_name": "missing-host",
	}); rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing host, got %d %s", rec404.Code, rec404.Body.String())
	}

	// Invalid state returns 400.
	if rec400 := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
		"host_name": "host-a",
		"state":     "BOGUS_STATE",
	}); rec400.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid state, got %d %s", rec400.Code, rec400.Body.String())
	}
}

func TestAPI_AdminTestNotification_RBACSSRFAndAudit(t *testing.T) {
	srv, st, adminTok, opTok, aliceTok := seedNotifyDiagServer(t, nil)
	h := srv.Handler()

	// Viewer and operator are forbidden (admin-only).
	for name, tok := range map[string]string{"viewer": aliceTok, "operator": opTok} {
		rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/notifications/test", tok, map[string]any{
			"contact_name": "alice",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d %s", name, rec.Code, rec.Body.String())
		}
	}

	// Admin dispatches synthetic test notification through builtin://notify_log.
	rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/notifications/test", adminTok, map[string]any{
		"contact_name": "alice",
		"message":      "Pager drill",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for builtin notify_log test, got %d %s", rec.Code, rec.Body.String())
	}
	var resp NotificationTestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode test response: %v", err)
	}
	if !resp.OK || resp.Channel != "notify_log" || resp.Command != "notify-log-cmd" {
		t.Fatalf("unexpected test notification response: %+v", resp)
	}

	// Verify TEST_NOTIFICATION audit log entry was written.
	audits, err := st.ListAudit(context.Background(), store.HistoryFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	foundAudit := false
	for _, a := range audits {
		if a.Action == "TEST_NOTIFICATION" && a.Target == "alice" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected TEST_NOTIFICATION audit log entry for alice, got %+v", audits)
	}

	// SSRF protection: webhook targeting 127.0.0.1 is blocked by netguard.DefaultStrictPolicy!
	recSSRF := doAPIReq(h, http.MethodPost, "/api/v1/admin/notifications/test", adminTok, map[string]any{
		"contact_name": "bob",
		"command_name": "notify-webhook-ssrf",
	})
	if recSSRF.Code != http.StatusOK {
		t.Fatalf("expected 200 diagnostic payload on blocked SSRF webhook, got %d %s", recSSRF.Code, recSSRF.Body.String())
	}
	var ssrfResp NotificationTestResponse
	_ = json.Unmarshal(recSSRF.Body.Bytes(), &ssrfResp)
	if ssrfResp.OK || ssrfResp.Error == "" {
		t.Fatalf("expected SSRF webhook blocked with ok=false and error, got %+v", ssrfResp)
	}
	if strings.Contains(recSSRF.Body.String(), "supersecret123") {
		t.Fatalf("webhook secret leaked in response: %s", recSSRF.Body.String())
	}

	// External OS binary command is rejected with 400 (zero arbitrary shell execution!).
	recExt := doAPIReq(h, http.MethodPost, "/api/v1/admin/notifications/test", adminTok, map[string]any{
		"contact_name": "bob",
		"command_name": "notify-external",
	})
	if recExt.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting external OS command, got %d %s", recExt.Code, recExt.Body.String())
	}

	// Caller-injected !arguments on non-contact command are rejected with 400.
	recInj := doAPIReq(h, http.MethodPost, "/api/v1/admin/notifications/test", adminTok, map[string]any{
		"contact_name": "bob",
		"command_name": "notify-log-cmd!injected",
	})
	if recInj.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting injected !arguments, got %d %s", recInj.Code, recInj.Body.String())
	}
}

func TestAPI_ResyncDaemon_RBACErrorsAndAudit(t *testing.T) {
	srv, st, adminTok, opTok, aliceTok := seedNotifyDiagServer(t, func(_ context.Context, name string) (rpc.ResyncDaemonResponse, error) {
		switch name {
		case "poller-1":
			return rpc.ResyncDaemonResponse{OK: true, Daemon: name, Role: domain.RolePoller, ConfigHash: "diag-hash-1", Message: "pushed"}, nil
		case "unknown-sat":
			return rpc.ResyncDaemonResponse{OK: false, Daemon: name, Error: "daemon not found"}, &rpc.HTTPError{StatusCode: http.StatusNotFound, Method: "POST", URL: "/rpc/daemons/unknown-sat/resync", Body: `{"error":"daemon not found"}`}
		case "arb-down":
			return rpc.ResyncDaemonResponse{OK: false, Daemon: name}, errors.New("no active arbiter available")
		default:
			return rpc.ResyncDaemonResponse{OK: false, Daemon: name, Error: "connection refused"}, &rpc.HTTPError{StatusCode: http.StatusBadGateway, Method: "POST", URL: "/rpc/daemons/x/resync", Body: `{"error":"push failed"}`}
		}
	})
	h := srv.Handler()

	// Non-admins blocked with 403.
	for _, tok := range []string{aliceTok, opTok} {
		if rec := doAPIReq(h, http.MethodPost, "/api/v1/topology/daemons/poller-1/resync", tok, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin resync, got %d", rec.Code)
		}
	}

	// Admin 200 OK + audit entry.
	rec := doAPIReq(h, http.MethodPost, "/api/v1/topology/daemons/poller-1/resync", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for poller-1 resync, got %d %s", rec.Code, rec.Body.String())
	}
	audits, _ := st.ListAudit(context.Background(), store.HistoryFilter{Limit: 20})
	found := false
	for _, a := range audits {
		if a.Action == "RESYNC_DAEMON" && a.Target == "poller-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected RESYNC_DAEMON audit entry for poller-1, got %+v", audits)
	}

	// Unknown daemon -> 404.
	if rec404 := doAPIReq(h, http.MethodPost, "/api/v1/topology/daemons/unknown-sat/resync", adminTok, nil); rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown-sat, got %d %s", rec404.Code, rec404.Body.String())
	}

	// Arbiter unavailable -> 503.
	if rec503 := doAPIReq(h, http.MethodPost, "/api/v1/topology/daemons/arb-down/resync", adminTok, nil); rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when arbiter unavailable, got %d %s", rec503.Code, rec503.Body.String())
	}
}

func TestAPI_SimulateNotification_FutureDowntimeProblemDurationAndConcurrentIndex(t *testing.T) {
	srv, st, adminTok, _, _ := seedNotifyDiagServer(t, nil)
	h := srv.Handler()
	now := srv.nowTime()

	// Configure a host with first_notification_delay=5m that has been UP for 10 days.
	tenDaysAgo := now.Add(-10 * 24 * time.Hour)
	_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{
		Name:                 "host-b",
		State:                domain.HostUp,
		StateType:            domain.StateHard,
		NotificationsEnabled: true,
		LastStateChange:      &tenDaysAgo,
		LastHardStateChange:  &tenDaysAgo,
		UpdatedAt:            now,
	})
	// Schedule a future host downtime on host-a [now+2h, now+4h] (not active now!).
	_ = st.UpsertDowntime(context.Background(), domain.Downtime{
		ID:         "dt-future-host-a",
		ObjectType: domain.ObjectHost,
		HostName:   "host-a",
		StartTime:  now.Add(2 * time.Hour),
		EndTime:    now.Add(4 * time.Hour),
		Fixed:      true,
	})

	// Simulating host-a at now+3h MUST see the future scheduled downtime!
	recFutureHost := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
		"host_name": "host-a",
		"state":     "DOWN",
		"timestamp": now.Add(3 * time.Hour).Format(time.RFC3339),
	})
	if recFutureHost.Code != http.StatusOK {
		t.Fatalf("future host simulate failed: %d %s", recFutureHost.Code, recFutureHost.Body.String())
	}
	var simHost fsm.NotificationSimulationResult
	_ = json.Unmarshal(recFutureHost.Body.Bytes(), &simHost)
	if simHost.WouldNotify || !simHost.HasSuppressionReason("in_downtime") {
		t.Fatalf("expected future host downtime suppression at +3h, got %+v", simHost)
	}

	// Simulating service host-a/HTTP at now+3h MUST also inherit parent host's future downtime!
	recFutureSvc := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
		"host_name":    "host-a",
		"service_desc": "HTTP",
		"state":        "CRITICAL",
		"timestamp":    now.Add(3 * time.Hour).Format(time.RFC3339),
	})
	if recFutureSvc.Code != http.StatusOK {
		t.Fatalf("future service simulate failed: %d %s", recFutureSvc.Code, recFutureSvc.Body.String())
	}
	var simSvc fsm.NotificationSimulationResult
	_ = json.Unmarshal(recFutureSvc.Body.Bytes(), &simSvc)
	if simSvc.WouldNotify || !simSvc.HasSuppressionReason("in_downtime") {
		t.Fatalf("expected parent host future downtime to suppress service at +3h, got %+v", simSvc)
	}

	// problem_duration_sec > 30 days is rejected with 400.
	if recCap := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
		"host_name":            "host-a",
		"problem_duration_sec": maxSimProblemDurationSec + 1,
	}); recCap.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >30d problem_duration_sec, got %d %s", recCap.Code, recCap.Body.String())
	}

	// Concurrent simulation stress test exercising lazy parsedObjects() indexes + errgroup runtime loader under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doAPIReq(h, http.MethodPost, "/api/v1/notifications/simulate", adminTok, map[string]any{
				"host_name":            "host-a",
				"service_desc":         "HTTP",
				"state":                "CRITICAL",
				"problem_duration_sec": 600,
			})
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent simulate returned %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
}

func TestAPI_TestNotification_NotifierPolicyIsolationRemediateBlockedAndURLRedaction(t *testing.T) {
	var hitCount atomic.Int32
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitCount.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer webhookSrv.Close()

	secretHookURL := webhookSrv.URL + "/ingest/secret-path-987?token=secret-tok-xyz&sig=sig555"

	buildSrv := func(discPolicy, notifierPolicy *netguard.Policy) (*Server, *memory.Store, string) {
		st := memory.New()
		cfgObjs := map[string]any{
			"hash": "policy-hash-1",
			"commands": []domain.Command{
				{Name: "notify-custom-webhook", CommandLine: "builtin://notify_webhook " + secretHookURL},
				{Name: "remediate-wh", CommandLine: "builtin://remediate_webhook " + secretHookURL},
				{Name: "remediate-lg", CommandLine: "builtin://remediate_log"},
			},
			"contacts": []domain.Contact{
				{
					Name:                     "sre",
					HostNotificationsEnabled: true,
					HostNotificationCommands: []string{"notify-custom-webhook"},
				},
			},
		}
		srv := NewServer(Options{
			Broker:          &stubBroker{cfgObjs: cfgObjs},
			Store:           st,
			JWTSecret:       strings.Repeat("p", 32),
			LoginRateLimit:  NewRateLimiter(100, time.Minute),
			OIDC:            &OIDCConfig{},
			DiscoveryPolicy: discPolicy,
			NotifierPolicy:  notifierPolicy,
		})
		t.Cleanup(srv.Close)
		adminTok, _, _ := seedTestUsers(t, srv, st)
		return srv, st, adminTok
	}

	// 1. Permissive DiscoveryPolicy MUST NOT relax test-alert SSRF protection when NotifierPolicy is unset!
	permissiveDisc := netguard.Policy{AllowLoopback: true, AllowPrivate: true}
	srvStrict, stStrict, adminStrict := buildSrv(&permissiveDisc, nil)

	recBlocked := doAPIReq(srvStrict.Handler(), http.MethodPost, "/api/v1/admin/notifications/test", adminStrict, map[string]any{
		"contact_name": "sre",
		"command_name": "notify-custom-webhook",
	})
	if recBlocked.Code != http.StatusOK {
		t.Fatalf("expected 200 diagnostic response for blocked webhook, got %d %s", recBlocked.Code, recBlocked.Body.String())
	}
	var blockedResp NotificationTestResponse
	_ = json.Unmarshal(recBlocked.Body.Bytes(), &blockedResp)
	if blockedResp.OK {
		t.Fatalf("DiscoveryPolicy leaked into testNotifier! Expected blocked webhook, got %+v", blockedResp)
	}
	if hitCount.Load() != 0 {
		t.Fatalf("expected 0 requests to loopback webhook under default NotifierPolicy, got %d", hitCount.Load())
	}

	// Verify secret webhook path & query tokens are NEVER leaked in response OR audit log!
	respRaw := recBlocked.Body.String()
	for _, secret := range []string{"secret-path-987", "secret-tok-xyz", "sig555"} {
		if strings.Contains(respRaw, secret) {
			t.Fatalf("failed test-alert response leaked %q: %s", secret, respRaw)
		}
	}
	audits, err := stStrict.ListAudit(context.Background(), store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, a := range audits {
		details := string(a.Details)
		for _, secret := range []string{"secret-path-987", "secret-tok-xyz", "sig555"} {
			if strings.Contains(details, secret) {
				t.Fatalf("TEST_NOTIFICATION audit entry leaked %q: %s", secret, details)
			}
		}
	}

	// 2. remediate_* commands/channels are strictly rejected with HTTP 400!
	for _, body := range []map[string]any{
		{"contact_name": "sre", "command_name": "remediate-wh"},
		{"contact_name": "sre", "command_name": "remediate-lg"},
		{"contact_name": "sre", "channel": "remediate_webhook"},
		{"contact_name": "sre", "channel": "remediate_log"},
	} {
		recRem := doAPIReq(srvStrict.Handler(), http.MethodPost, "/api/v1/admin/notifications/test", adminStrict, body)
		if recRem.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 rejecting remediate test %v, got %d %s", body, recRem.Code, recRem.Body.String())
		}
	}

	// 3. Explicit NotifierPolicy allowing loopback DOES allow test webhook delivery!
	allowNotifier := netguard.Policy{AllowLoopback: true}
	srvAllow, _, adminAllow := buildSrv(nil, &allowNotifier)
	recOK := doAPIReq(srvAllow.Handler(), http.MethodPost, "/api/v1/admin/notifications/test", adminAllow, map[string]any{
		"contact_name": "sre",
		"command_name": "notify-custom-webhook",
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with explicit NotifierPolicy, got %d %s", recOK.Code, recOK.Body.String())
	}
	var okResp NotificationTestResponse
	_ = json.Unmarshal(recOK.Body.Bytes(), &okResp)
	if !okResp.OK || hitCount.Load() != 1 {
		t.Fatalf("expected webhook delivered with explicit NotifierPolicy, resp=%+v hits=%d", okResp, hitCount.Load())
	}
}

type stubTopoBroker struct {
	*stubBroker
	topo rpc.TopologySnapshot
}

func (b *stubTopoBroker) GetTopology(_ context.Context) (rpc.TopologySnapshot, error) {
	return b.topo, nil
}

func TestAPI_Topology_RedactsLastPushErrorForNonAdmins(t *testing.T) {
	st := memory.New()
	topoSnap := rpc.TopologySnapshot{
		ConfigHash: "topo-hash-1",
		Realms:     []domain.Realm{{Name: "All", Default: true}},
		Daemons: []domain.DaemonInfo{
			{
				Name:          "sched-1",
				Role:          domain.RoleScheduler,
				Realm:         "All",
				Active:        true,
				Healthy:       true,
				LastPushError: "rpc POST https://10.0.0.5:7768/rpc/config: tls certificate error",
			},
		},
	}
	srv := NewServer(Options{
		Broker:         &stubTopoBroker{stubBroker: &stubBroker{}, topo: topoSnap},
		Store:          st,
		JWTSecret:      strings.Repeat("t", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	t.Cleanup(srv.Close)

	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)

	// Viewer and operator get empty last_push_error.
	for name, tok := range map[string]string{"viewer": viewerTok, "operator": opTok} {
		rec := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/topology", tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/topology failed: %d %s", name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "tls certificate error") || strings.Contains(rec.Body.String(), "last_push_error") {
			t.Fatalf("%s response leaked last_push_error: %s", name, rec.Body.String())
		}
	}

	// Admin STILL sees the full last_push_error (and previous calls did not mutate shared broker snapshot!).
	recAdmin := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/topology", adminTok, nil)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/topology failed: %d %s", recAdmin.Code, recAdmin.Body.String())
	}
	var gotAdmin rpc.TopologySnapshot
	if err := json.Unmarshal(recAdmin.Body.Bytes(), &gotAdmin); err != nil {
		t.Fatalf("unmarshal admin topology: %v", err)
	}
	if len(gotAdmin.Daemons) != 1 || gotAdmin.Daemons[0].LastPushError != topoSnap.Daemons[0].LastPushError {
		t.Fatalf("expected admin to see raw last_push_error, got %+v", gotAdmin.Daemons)
	}
}
