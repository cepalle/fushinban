// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/daemon/arbiter"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func setupCheckDiagServer(t *testing.T, checkPolicy *netguard.Policy, maxConc int) (*Server, *memory.Store, map[string]string) {
	t.Helper()
	ctx := context.Background()
	st := memory.New()
	t.Cleanup(st.Close)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	brk := &stubBroker{
		cfgObjs: map[string]any{
			"hash": "check-diag-v1",
			"user_macros": map[string]string{
				"$USER1$": "builtin://",
				"$USER2$": "UltraSecretUser2Pass",
			},
			"commands": []domain.Command{
				{
					Name:        "check_http_app",
					CommandLine: "$USER1$check_http -H $HOSTADDRESS$ -S --token $_HOSTAPI_TOKEN$ -a $USER2$ $ARG1$",
				},
				{
					Name:        "check_dummy_app",
					CommandLine: "builtin://check_dummy $ARG1$ $ARG2$",
				},
				{
					Name:        "check_disk_ext",
					CommandLine: "/usr/lib/nagios/plugins/check_disk -w 20% -c 10%",
				},
			},
			"hosts": []domain.Host{
				{
					Name:                 "host-a",
					Address:              "10.10.0.1",
					Alias:                "Host Alpha",
					Contacts:             []string{"alice"},
					CheckCommand:         "check_http_app!--sni host-a.internal",
					CheckInterval:        5 * time.Minute,
					RetryInterval:        1 * time.Minute,
					MaxCheckAttempts:     3,
					CheckPeriod:          "24x7",
					ActiveChecksEnabled:  true,
					PassiveChecksEnabled: true,
					PollerTag:            "dc1",
					Realm:                "eu-west",
					CustomVars: map[string]string{
						"_ENV":       "prod",
						"_API_TOKEN": "HostASecretToken99",
					},
				},
				{
					Name:                 "host-b",
					Address:              "10.20.0.2",
					Alias:                "Host Beta",
					Contacts:             []string{"bob"},
					CheckCommand:         "check_disk_ext",
					CheckInterval:        10 * time.Minute,
					RetryInterval:        2 * time.Minute,
					MaxCheckAttempts:     5,
					CheckPeriod:          "24x7",
					ActiveChecksEnabled:  true,
					PassiveChecksEnabled: false,
					Realm:                "us-east",
					CustomVars: map[string]string{
						"_SECRET_KEY": "HostBSecretKey88",
					},
				},
				{
					Name:                 "host-passive",
					Address:              "10.30.0.3",
					Contacts:             []string{"alice"},
					PassiveChecksEnabled: true,
					Realm:                "eu-west",
				},
			},
			"services": []domain.Service{
				{
					HostName:             "host-a",
					Description:          "HTTP",
					Contacts:             []string{"alice"},
					CheckCommand:         "check_dummy_app!0!SavedPositionalArgSecret",
					CheckInterval:        1 * time.Minute,
					RetryInterval:        15 * time.Second,
					MaxCheckAttempts:     4,
					CheckPeriod:          "24x7",
					ActiveChecksEnabled:  true,
					PassiveChecksEnabled: true,
					Realm:                "eu-west",
				},
				{
					HostName:     "host-b",
					Description:  "DB",
					Contacts:     []string{"bob"},
					CheckCommand: "check_disk_ext",
					Realm:        "us-east",
				},
				{
					HostName:     "host-b",
					Description:  "PublicHTTP",
					Contacts:     []string{"carol"},
					CheckCommand: "check_dummy_app!0!carol-ok",
					Realm:        "us-east",
				},
			},
			"contacts": []domain.Contact{
				{Name: "alice"},
				{Name: "bob"},
				{Name: "carol"},
			},
			"time_periods": []domain.TimePeriod{
				{Name: "24x7"},
			},
		},
	}

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a", Address: "10.10.0.1", Realm: "eu-west",
		State: domain.HostUp, StateType: domain.StateHard, Output: "INITIAL HOST STATE",
		ActiveChecksEnabled: true, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-a", Description: "HTTP", Realm: "eu-west",
		State: domain.ServiceCritical, StateType: domain.StateHard, Output: "INITIAL SERVICE STATE",
		ActiveChecksEnabled: true, UpdatedAt: now,
	})

	srv := NewServer(Options{
		Broker:                  brk,
		Store:                   st,
		JWTSecret:               strings.Repeat("k", 32),
		LoginRateLimit:          NewRateLimiter(100, time.Minute),
		OIDC:                    &OIDCConfig{},
		CheckTestPolicy:         checkPolicy,
		MaxConcurrentCheckTests: maxConc,
	})
	srv.nowFunc = func() time.Time { return now }
	t.Cleanup(srv.Close)

	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)

	aliceViewer, err := st.CreateUser(ctx, store.User{Username: "alice_v", Role: "viewer", ContactName: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	aliceViewerTok, _, err := srv.issueSessionToken(ctx, aliceViewer)
	if err != nil {
		t.Fatal(err)
	}

	aliceEditor, err := st.CreateUser(ctx, store.User{
		Username: "alice_ed", Role: "operator", ContactName: "alice", CanManageConfig: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceEditorTok, _, err := srv.issueSessionToken(ctx, aliceEditor)
	if err != nil {
		t.Fatal(err)
	}

	carolViewer, err := st.CreateUser(ctx, store.User{Username: "carol_v", Role: "viewer", ContactName: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	carolViewerTok, _, err := srv.issueSessionToken(ctx, carolViewer)
	if err != nil {
		t.Fatal(err)
	}

	return srv, st, map[string]string{
		"admin":        adminTok,
		"operator":     opTok,
		"viewer":       viewerTok,
		"alice_viewer": aliceViewerTok,
		"alice_editor": aliceEditorTok,
		"carol_viewer": carolViewerTok,
	}
}

func TestAPI_CheckInspect_ScopeBeforeExistenceAndRBAC(t *testing.T) {
	srv, _, toks := setupCheckDiagServer(t, nil, 4)
	h := srv.Handler()

	// 1. Unauthenticated blocked.
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", "", CheckInspectRequest{HostName: "host-a"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", rec.Code)
	}

	// 2. Contact-scoped viewer gets identical 403 for existing out-of-scope AND non-existent hosts (zero existence oracle).
	outExisting := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_viewer"], CheckInspectRequest{HostName: "host-b"})
	outMissing := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_viewer"], CheckInspectRequest{HostName: "nonexistent-host"})
	if outExisting.Code != http.StatusForbidden || outMissing.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for both out-of-scope existing (%d) and missing (%d)", outExisting.Code, outMissing.Code)
	}
	outSvcExisting := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_viewer"], CheckInspectRequest{HostName: "host-b", ServiceDesc: "DB"})
	outSvcMissing := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_viewer"], CheckInspectRequest{HostName: "host-b", ServiceDesc: "MissingSvc"})
	if outSvcExisting.Code != http.StatusForbidden || outSvcMissing.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope services, got %d and %d", outSvcExisting.Code, outSvcMissing.Code)
	}
	// Service-only contact (carol on host-b/PublicHTTP) sees her service (200), but gets 403 for host-b, host-b/DB, and host-b/MissingSvc (zero existence oracle).
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["carol_viewer"], CheckInspectRequest{HostName: "host-b", ServiceDesc: "PublicHTTP"}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for carol's in-scope service, got %d %s", rec.Code, rec.Body.String())
	}
	for _, req := range []CheckInspectRequest{
		{HostName: "host-b"},
		{HostName: "host-b", ServiceDesc: "DB"},
		{HostName: "host-b", ServiceDesc: "MissingSvc"},
	} {
		if rec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["carol_viewer"], req); rec.Code != http.StatusForbidden {
			t.Fatalf("carol req=%+v expected 403, got %d %s", req, rec.Code, rec.Body.String())
		}
	}

	// Admin gets 404 for truly non-existent targets.
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["admin"], CheckInspectRequest{HostName: "nonexistent-host"}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for admin missing host, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Contact-scoped viewer inspects in-scope host-a: 200 OK, secrets strictly redacted.
	rec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_viewer"], CheckInspectRequest{HostName: "host-a"})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice_viewer inspect host-a failed: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"UltraSecretUser2Pass", "HostASecretToken99", "builtin://"} {
		if strings.Contains(body, secret) {
			t.Fatalf("viewer inspect leaked secret %q in %s", secret, body)
		}
	}
	var insp CheckInspectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &insp); err != nil {
		t.Fatal(err)
	}
	if !insp.IsBuiltin || insp.BuiltinPlugin != "check_http" || !insp.CanTestBuiltin {
		t.Fatalf("expected builtin check_http testable, got %+v", insp)
	}
	if insp.CheckInterval != "5m0s" || insp.RetryInterval != "1m0s" || insp.MaxCheckAttempts != 3 || insp.PollerTag != "dc1" || insp.Realm != "eu-west" {
		t.Fatalf("unexpected inspect summary: %+v", insp)
	}

	// 4. Viewer inspecting in-scope service with saved positional !args must NOT see saved !args.
	svcRec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_viewer"], CheckInspectRequest{HostName: "host-a", ServiceDesc: "HTTP"})
	if svcRec.Code != http.StatusOK {
		t.Fatalf("alice_viewer inspect service failed: %d %s", svcRec.Code, svcRec.Body.String())
	}
	if strings.Contains(svcRec.Body.String(), "SavedPositionalArgSecret") {
		t.Fatalf("viewer inspect leaked saved positional arg: %s", svcRec.Body.String())
	}

	// 5. Plain viewer and non-delegated operator cannot use command_override (403).
	for _, role := range []string{"viewer", "alice_viewer", "operator"} {
		for _, ov := range []string{"check_http_app!-k", "builtin://check_dummy 0 $USER2$"} {
			rOv := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks[role], CheckInspectRequest{
				HostName:        "host-a",
				CommandOverride: ov,
			})
			if rOv.Code != http.StatusForbidden {
				t.Fatalf("role=%s override=%q: expected 403, got %d %s", role, ov, rOv.Code, rOv.Body.String())
			}
		}
	}

	// 6. Delegated config editor MAY inspect command_override on in-scope host (secrets redacted, cross-host blocked),
	//    and is STILL 403 on out-of-scope host-b.
	edOut := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_editor"], CheckInspectRequest{
		HostName:        "host-b",
		CommandOverride: "builtin://check_dummy 0 test",
	})
	if edOut.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for delegated editor on out-of-scope host-b, got %d", edOut.Code)
	}

	edIn := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", toks["alice_editor"], CheckInspectRequest{
		HostName:        "host-a",
		CommandOverride: "builtin://check_dummy 0 $HOSTADDRESS$ $HOSTADDRESS:host-b$ $_HOSTAPI_TOKEN$ $USER2$ $_HOSTENV$",
	})
	if edIn.Code != http.StatusOK {
		t.Fatalf("expected 200 for delegated editor on in-scope host-a, got %d %s", edIn.Code, edIn.Body.String())
	}
	edBody := edIn.Body.String()
	for _, forbidden := range []string{"10.20.0.2", "HostASecretToken99", "UltraSecretUser2Pass"} {
		if strings.Contains(edBody, forbidden) {
			t.Fatalf("delegated editor inspect leaked %q: %s", forbidden, edBody)
		}
	}
	if !strings.Contains(edBody, "10.10.0.1") || !strings.Contains(edBody, "prod") {
		t.Fatalf("delegated editor inspect missing in-scope non-secret values: %s", edBody)
	}
}

func TestAPI_CheckTest_RBACExternalAndSSRF(t *testing.T) {
	var hits atomic.Int32
	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer localTarget.Close()
	u, err := url.Parse(localTarget.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Default strict netguard policy (AllowLoopback: false).
	srv, _, toks := setupCheckDiagServer(t, nil, 4)
	h := srv.Handler()

	// 1. RBAC: unauthenticated -> 401; viewer, operator, delegated editor -> 403.
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", "", CheckTestRequest{HostName: "host-a"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", rec.Code)
	}
	for _, role := range []string{"viewer", "alice_viewer", "operator", "alice_editor"} {
		rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks[role], CheckTestRequest{HostName: "host-a"})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role=%s expected 403 on admin check test, got %d %s", role, rec.Code, rec.Body.String())
		}
	}

	// 2. External plugin command strictly rejected with 400 external_plugin_forbidden.
	extRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{HostName: "host-b"})
	if extRec.Code != http.StatusBadRequest || !strings.Contains(extRec.Body.String(), "external_plugin_forbidden") {
		t.Fatalf("expected 400 external_plugin_forbidden, got %d %s", extRec.Code, extRec.Body.String())
	}

	// 3. Target without check_command rejected with 400 no_check_command.
	emptyRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{HostName: "host-passive"})
	if emptyRec.Code != http.StatusBadRequest || !strings.Contains(emptyRec.Body.String(), "no_check_command") {
		t.Fatalf("expected 400 no_check_command, got %d %s", emptyRec.Code, emptyRec.Body.String())
	}

	// 4. Negative timeout rejected with 400.
	negRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{HostName: "host-a", TimeoutSec: -1})
	if negRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative timeout_sec, got %d", negRec.Code)
	}

	// 5. SSRF protection: loopback target blocked under default policy (zero HTTP requests hit server).
	lbRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{
		HostName:        "host-a",
		CommandOverride: fmt.Sprintf("builtin://check_http -H %s -p %s -e 200", u.Hostname(), u.Port()),
		TimeoutSec:      5,
	})
	if lbRec.Code != http.StatusOK {
		t.Fatalf("expected 200 probe failure result for netguard-blocked target, got %d %s", lbRec.Code, lbRec.Body.String())
	}
	var lbResp CheckTestResponse
	if err := json.Unmarshal(lbRec.Body.Bytes(), &lbResp); err != nil {
		t.Fatal(err)
	}
	if lbResp.OK || lbResp.ExitCode == 0 || !lbResp.BlockedByPolicy || lbResp.State != "BLOCKED" || !strings.Contains(lbResp.Output, "FUSHINBAN_DISCOVERY_ALLOWED_CIDRS") {
		t.Fatalf("expected loopback probe blocked_by_policy=true state=BLOCKED, got %+v", lbResp)
	}
	if hits.Load() != 0 {
		t.Fatalf("netguard failed: local httptest server received %d requests", hits.Load())
	}

	// 6. SSRF protection: cloud IMDS 169.254.169.254 ALWAYS blocked even if AllowLoopback is enabled.
	imdsPolicy := netguard.MonitoringPolicy()
	imdsPolicy.AllowLoopback = true
	srvLB, _, toksLB := setupCheckDiagServer(t, &imdsPolicy, 4)
	imdsRec := doAPIReq(srvLB.Handler(), http.MethodPost, "/api/v1/admin/checks/test", toksLB["admin"], CheckTestRequest{
		HostName:        "host-a",
		CommandOverride: "builtin://check_http -H 169.254.169.254 -u /latest/meta-data/ -e 200",
		TimeoutSec:      3,
	})
	if imdsRec.Code != http.StatusOK {
		t.Fatalf("unexpected IMDS probe HTTP status: %d %s", imdsRec.Code, imdsRec.Body.String())
	}
	var imdsResp CheckTestResponse
	if err := json.Unmarshal(imdsRec.Body.Bytes(), &imdsResp); err != nil {
		t.Fatal(err)
	}
	if imdsResp.OK || imdsResp.ExitCode == 0 || !imdsResp.BlockedByPolicy || imdsResp.State != "BLOCKED" || !strings.Contains(strings.ToLower(imdsResp.Output), "netguard") {
		t.Fatalf("expected IMDS blocked_by_policy=true state=BLOCKED by netguard, got %+v", imdsResp)
	}
}

func TestAPI_CheckTest_LiveBuiltinPerfdataSecretScrubZeroMutationAndAudit(t *testing.T) {
	ctx := context.Background()
	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("healthy"))
	}))
	defer localTarget.Close()
	u, err := url.Parse(localTarget.URL)
	if err != nil {
		t.Fatal(err)
	}

	pol := netguard.Policy{AllowLoopback: true}
	srv, st, toks := setupCheckDiagServer(t, &pol, 4)
	h := srv.Handler()

	// 1. Live built-in check_http probe against allowed loopback httptest.Server.
	httpRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{
		HostName:        "host-a",
		ServiceDesc:     "HTTP",
		CommandOverride: fmt.Sprintf("builtin://check_http -H %s -p %s -s healthy -e 200", u.Hostname(), u.Port()),
		TimeoutSec:      99, // clamped to <= 15s
	})
	if httpRec.Code != http.StatusOK {
		t.Fatalf("check_http test failed: %d %s", httpRec.Code, httpRec.Body.String())
	}
	var httpResp CheckTestResponse
	if err := json.Unmarshal(httpRec.Body.Bytes(), &httpResp); err != nil {
		t.Fatal(err)
	}
	if !httpResp.OK || httpResp.ExitCode != 0 || httpResp.State != "OK" || httpResp.BuiltinPlugin != "check_http" {
		t.Fatalf("unexpected check_http test result: %+v", httpResp)
	}
	if len(httpResp.Perfdata) == 0 {
		t.Fatalf("expected parsed perfdata from check_http, got %+v", httpResp)
	}

	// 2. Built-in check_dummy returning multi-threshold perfdata + echoed secrets (must be scrubbed!).
	dummyRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{
		HostName:        "host-a",
		ServiceDesc:     "HTTP",
		CommandOverride: `builtin://check_dummy 1 "WARN token=$_HOSTAPI_TOKEN$ pass=$USER2$ | cpu=85%;80;95;0;100 mem=98%;80;95;0;100 disk=40%;80;95;0;100"`,
	})
	if dummyRec.Code != http.StatusOK {
		t.Fatalf("check_dummy test failed: %d %s", dummyRec.Code, dummyRec.Body.String())
	}
	dummyBody := dummyRec.Body.String()
	for _, secret := range []string{"HostASecretToken99", "UltraSecretUser2Pass"} {
		if strings.Contains(dummyBody, secret) {
			t.Fatalf("check test leaked secret %q in response: %s", secret, dummyBody)
		}
	}
	if strings.Contains(dummyBody, `"perfdata":null`) || strings.Contains(dummyBody, `"resolved_argv":null`) {
		t.Fatalf("response contains null slice: %s", dummyBody)
	}
	var dummyResp CheckTestResponse
	if err := json.Unmarshal(dummyRec.Body.Bytes(), &dummyResp); err != nil {
		t.Fatal(err)
	}
	if dummyResp.OK || dummyResp.ExitCode != 1 || dummyResp.State != "WARNING" || dummyResp.BuiltinPlugin != "check_dummy" {
		t.Fatalf("unexpected check_dummy response: %+v", dummyResp)
	}
	statuses := make(map[string]string, len(dummyResp.Perfdata))
	for _, m := range dummyResp.Perfdata {
		statuses[m.Label] = m.Status
	}
	if statuses["cpu"] != "warning" || statuses["mem"] != "critical" || statuses["disk"] != "ok" {
		t.Fatalf("unexpected evaluated perfdata statuses: %+v (metrics=%+v)", statuses, dummyResp.Perfdata)
	}

	// 3. Verify ZERO mutations to stateStore, state_history, perfdata_points, and notifications.
	svcState, err := st.GetService(ctx, "host-a", "HTTP")
	if err != nil {
		t.Fatal(err)
	}
	if svcState.State != domain.ServiceCritical || svcState.Output != "INITIAL SERVICE STATE" {
		t.Fatalf("check test mutated service state: %+v", svcState)
	}
	hostState, err := st.GetHost(ctx, "host-a")
	if err != nil {
		t.Fatal(err)
	}
	if hostState.State != domain.HostUp || hostState.Output != "INITIAL HOST STATE" {
		t.Fatalf("check test mutated host state: %+v", hostState)
	}
	if hist, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "host-a", Limit: 50}); err != nil || len(hist) != 0 {
		t.Fatalf("expected 0 state_history writes, got len=%d err=%v", len(hist), err)
	}
	if pts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{HostName: "host-a", ServiceDesc: "HTTP"}); err != nil || len(pts) != 0 {
		t.Fatalf("expected 0 perfdata writes, got len=%d err=%v", len(pts), err)
	}
	if notifs, err := st.ListNotifications(ctx, store.HistoryFilter{HostName: "host-a", Limit: 50}); err != nil || len(notifs) != 0 {
		t.Fatalf("expected 0 notification writes, got len=%d err=%v", len(notifs), err)
	}

	// 4. Verify concise secret-free TEST_CHECK audit entries.
	allAudits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var audits []domain.AuditEntry
	for _, a := range allAudits {
		if a.Action == "TEST_CHECK" {
			audits = append(audits, a)
		}
	}
	if len(audits) != 2 {
		t.Fatalf("expected 2 TEST_CHECK audit entries, got %d: %+v", len(audits), allAudits)
	}
	for _, a := range audits {
		if a.Actor != "admin" || a.Target != "host-a/HTTP" || a.Action != "TEST_CHECK" {
			t.Fatalf("unexpected audit metadata: %+v", a)
		}
		det := string(a.Details)
		for _, secret := range []string{"HostASecretToken99", "UltraSecretUser2Pass"} {
			if strings.Contains(det, secret) {
				t.Fatalf("TEST_CHECK audit leaked secret %q: %s", secret, det)
			}
		}
	}
}

func TestAPI_CheckTest_ConcurrencySemaphoreAndTimeout(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var closeOnce sync.Once
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		closeOnce.Do(func() { close(entered) })
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("done"))
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()
	u, err := url.Parse(slowSrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	pol := netguard.Policy{AllowLoopback: true}
	srv, _, toks := setupCheckDiagServer(t, &pol, 1) // max 1 concurrent test probe
	h := srv.Handler()

	reqBody := CheckTestRequest{
		HostName:        "host-a",
		CommandOverride: fmt.Sprintf("builtin://check_http -H %s -p %s -e 200", u.Hostname(), u.Port()),
		TimeoutSec:      5,
	}

	done1 := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done1 <- doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], reqBody)
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first check test did not reach target server in time")
	}

	// Second concurrent probe must be rejected immediately with 429 + Retry-After.
	rec2 := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], reqBody)
	if rec2.Code != http.StatusTooManyRequests || rec2.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After when semaphore full, got %d hdr=%q body=%s",
			rec2.Code, rec2.Header().Get("Retry-After"), rec2.Body.String())
	}

	close(release)
	rec1 := <-done1
	if rec1.Code != http.StatusOK {
		t.Fatalf("first check test failed after release: %d %s", rec1.Code, rec1.Body.String())
	}

	// Verify short timeout (timeout_sec: 1) cancels a stalled target cleanly.
	stallSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer stallSrv.Close()
	su, err := url.Parse(stallSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	stallRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", toks["admin"], CheckTestRequest{
		HostName:        "host-a",
		CommandOverride: fmt.Sprintf("builtin://check_http -H %s -p %s -e 200", su.Hostname(), su.Port()),
		TimeoutSec:      1,
	})
	elapsed := time.Since(start)
	if stallRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with failed probe outcome on timeout, got %d %s", stallRec.Code, stallRec.Body.String())
	}
	if elapsed > 4*time.Second {
		t.Fatalf("1s timeout_sec took too long: %v", elapsed)
	}
	var stallResp CheckTestResponse
	if err := json.Unmarshal(stallRec.Body.Bytes(), &stallResp); err != nil {
		t.Fatal(err)
	}
	if stallResp.OK || stallResp.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code on timed-out probe, got %+v", stallResp)
	}
}

func TestAPI_CheckDiag_RealCompilerArbiterUserMacrosIntegration(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	tcpHost, tcpPort, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	cfgDir := t.TempDir()
	mustWrite := func(name, content string) {
		t.Helper()
		if wErr := os.WriteFile(filepath.Join(cfgDir, name), []byte(content), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
	}
	mustWrite("resource.cfg", "$USER1$=builtin://\n$USER2$=SuperSecretUserMacro99\n")
	mustWrite("shinken.cfg", "resource_file=resource.cfg\ncfg_file=objects.cfg\n")
	mustWrite("objects.cfg", fmt.Sprintf(`
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name check_tcp_demo
	command_line $USER1$check_tcp -H $HOSTADDRESS$ -p $ARG1$
}
define command {
	command_name check_dummy_secret
	command_line $USER1$check_dummy 0 "user2=$USER2$"
}
define host {
	host_name tcp-demo
	address %s
	check_command check_tcp_demo!%s
	check_period 24x7
}
define service {
	host_name tcp-demo
	service_description SecretEcho
	check_command check_dummy_secret
	check_period 24x7
}
define service {
	host_name tcp-demo
	service_description AppSLA
	check_command bp_rule!tcp-demo,SecretEcho
	check_period 24x7
}
`, tcpHost, tcpPort))

	arb, err := arbiter.New(arbiter.Options{Name: "arb-int", ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("arbiter.New: %v", err)
	}

	st := memory.New()
	t.Cleanup(st.Close)

	pol := netguard.Policy{AllowLoopback: true}
	brk := &stubBroker{cfgObjs: arb.ConfigObjects()}
	srv := NewServer(Options{
		Broker:          brk,
		Store:           st,
		JWTSecret:       strings.Repeat("u", 32),
		LoginRateLimit:  NewRateLimiter(100, time.Minute),
		OIDC:            &OIDCConfig{},
		CheckTestPolicy: &pol,
	})
	t.Cleanup(srv.Close)
	adminTok, _, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. Inspect $USER1$check_tcp host -> must resolve to is_builtin: true, port preserved, no raw $USERn$ leak.
	inspRec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", adminTok, CheckInspectRequest{HostName: "tcp-demo"})
	if inspRec.Code != http.StatusOK {
		t.Fatalf("inspect tcp-demo failed: %d %s", inspRec.Code, inspRec.Body.String())
	}
	var insp CheckInspectResponse
	if err := json.Unmarshal(inspRec.Body.Bytes(), &insp); err != nil {
		t.Fatal(err)
	}
	if !insp.IsBuiltin || insp.BuiltinPlugin != "check_tcp" || !insp.CanTestBuiltin {
		t.Fatalf("expected $USER1$check_tcp to resolve as builtin check_tcp, got %+v", insp)
	}
	if strings.Contains(inspRec.Body.String(), "SuperSecretUserMacro99") {
		t.Fatalf("inspect leaked $USER2$: %s", inspRec.Body.String())
	}

	// 2. Live check test on $USER1$check_tcp host -> succeeds (exit 0) against real TCP listener!
	tcpTestRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", adminTok, CheckTestRequest{
		HostName:   "tcp-demo",
		TimeoutSec: 5,
	})
	if tcpTestRec.Code != http.StatusOK {
		t.Fatalf("live check_tcp test failed: %d %s", tcpTestRec.Code, tcpTestRec.Body.String())
	}
	var tcpTestResp CheckTestResponse
	if err := json.Unmarshal(tcpTestRec.Body.Bytes(), &tcpTestResp); err != nil {
		t.Fatal(err)
	}
	if !tcpTestResp.OK || tcpTestResp.ExitCode != 0 || tcpTestResp.BuiltinPlugin != "check_tcp" {
		t.Fatalf("expected live check_tcp OK, got %+v", tcpTestResp)
	}

	// 3. Inspect & test service referencing $USER2$ -> strictly [REDACTED] in both inspect and test output!
	secInspRec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", adminTok, CheckInspectRequest{
		HostName:    "tcp-demo",
		ServiceDesc: "SecretEcho",
	})
	if secInspRec.Code != http.StatusOK {
		t.Fatalf("inspect SecretEcho failed: %d %s", secInspRec.Code, secInspRec.Body.String())
	}
	if strings.Contains(secInspRec.Body.String(), "SuperSecretUserMacro99") || !strings.Contains(secInspRec.Body.String(), "[REDACTED]") {
		t.Fatalf("expected $USER2$ strictly [REDACTED] in inspect output, got %s", secInspRec.Body.String())
	}
	secTestRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", adminTok, CheckTestRequest{
		HostName:    "tcp-demo",
		ServiceDesc: "SecretEcho",
	})
	if secTestRec.Code != http.StatusOK {
		t.Fatalf("test SecretEcho failed: %d %s", secTestRec.Code, secTestRec.Body.String())
	}
	if strings.Contains(secTestRec.Body.String(), "SuperSecretUserMacro99") || !strings.Contains(secTestRec.Body.String(), "[REDACTED]") {
		t.Fatalf("expected $USER2$ strictly [REDACTED] in test output, got %s", secTestRec.Body.String())
	}

	// 4. GET /api/v1/config MUST NOT expose $USER2$ (or user_macros) for admin OR viewer!
	for _, tc := range []struct{ role, tok string }{{"admin", adminTok}, {"viewer", viewerTok}} {
		cfgRec := doAPIReq(h, http.MethodGet, "/api/v1/config", tc.tok, nil)
		if cfgRec.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/config failed: %d %s", tc.role, cfgRec.Code, cfgRec.Body.String())
		}
		if strings.Contains(cfgRec.Body.String(), "SuperSecretUserMacro99") || strings.Contains(cfgRec.Body.String(), `"user_macros"`) {
			t.Fatalf("%s GET /api/v1/config leaked user_macros: %s", tc.role, cfgRec.Body.String())
		}
	}

	// 5. BP rule service inspect reports command_name="bp_rule" and /admin/checks/test rejects cleanly.
	bpInspRec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", viewerTok, CheckInspectRequest{
		HostName:    "tcp-demo",
		ServiceDesc: "AppSLA",
	})
	if bpInspRec.Code != http.StatusOK {
		t.Fatalf("inspect bp_rule service failed: %d %s", bpInspRec.Code, bpInspRec.Body.String())
	}
	var bpInsp CheckInspectResponse
	if err := json.Unmarshal(bpInspRec.Body.Bytes(), &bpInsp); err != nil {
		t.Fatal(err)
	}
	if bpInsp.CommandName != "bp_rule" || !strings.Contains(bpInsp.CommandLineRedacted, "bp_rule:") || bpInsp.CanTestBuiltin {
		t.Fatalf("unexpected bp_rule inspect response: %+v", bpInsp)
	}
	bpTestRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", adminTok, CheckTestRequest{
		HostName:    "tcp-demo",
		ServiceDesc: "AppSLA",
	})
	if bpTestRec.Code != http.StatusBadRequest || !strings.Contains(bpTestRec.Body.String(), "bp_rule_not_testable") {
		t.Fatalf("expected 400 bp_rule_not_testable, got %d %s", bpTestRec.Code, bpTestRec.Body.String())
	}
}

func TestAPI_CheckInspect_DelegatedEditorSecretLeakRegressions(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	t.Cleanup(st.Close)

	brk := &stubBroker{
		cfgObjs: map[string]any{
			"hash": "delegated-h2-v1",
			"user_macros": map[string]string{
				"$USER1$": "builtin://",
				"$USER2$": "SuperSecretUserMacro99",
			},
			"commands": []domain.Command{
				{Name: "check_tcp_port", CommandLine: "$USER1$check_tcp -H $HOSTADDRESS$ -p $ARG1$"},
			},
			"hosts": []domain.Host{
				{
					Name:         "priv-a",
					Address:      "10.10.0.1",
					Contacts:     []string{"alice"},
					CheckCommand: "check_tcp_port!443",
					Notes:        "api=$_HOSTAPI_TOKEN$ user=$USER2$",
					ActionURL:    "https://ops.internal/a?k=$USER2$&t=$_HOSTAPI_TOKEN$",
					CustomVars: map[string]string{
						"_API_TOKEN": "HostAApiToken77",
						"_CMD_VAR":   "check_foo!BangSecret88",
					},
				},
				{
					Name:         "priv-b",
					Address:      "10.10.0.2",
					Contacts:     []string{"alice"},
					CheckCommand: "check_tcp_port!443!SavedArgSecret55",
					Notes:        "db=$_HOSTDB_PASSWORD$",
					CustomVars: map[string]string{
						"_DB_PASSWORD": "HostBDbPassword66",
					},
				},
			},
			"contacts": []domain.Contact{{Name: "alice"}},
		},
	}

	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      strings.Repeat("s", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	t.Cleanup(srv.Close)

	aliceEditor, err := st.CreateUser(ctx, store.User{
		Username: "alice_ed", Role: "operator", ContactName: "alice", CanManageConfig: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	editorTok, _, err := srv.issueSessionToken(ctx, aliceEditor)
	if err != nil {
		t.Fatal(err)
	}

	h := srv.Handler()
	allSecrets := []string{
		"HostAApiToken77",
		"SavedArgSecret55",
		"HostBDbPassword66",
		"SuperSecretUserMacro99",
		"BangSecret88",
	}

	for _, ov := range []string{
		"builtin://check_dummy 0 $HOSTNOTES$",
		"builtin://check_dummy 0 $HOSTCHECKCOMMAND:priv-b$",
		"builtin://check_dummy 0 $FOO$_HOSTDB_PASSWORD:priv-b$",
		"builtin://check_dummy 0 $HOSTACTIONURL$ $_HOSTCMD_VAR$ $HOSTNOTES:priv-b$",
	} {
		rec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", editorTok, CheckInspectRequest{
			HostName:        "priv-a",
			CommandOverride: ov,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("override %q failed: %d %s", ov, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, sec := range allSecrets {
			if strings.Contains(body, sec) {
				t.Fatalf("delegated editor inspect override %q leaked secret %q: %s", ov, sec, body)
			}
		}
	}

	// Unknown command error must not echo raw !args or inline password flags.
	unkRec := doAPIReq(h, http.MethodPost, "/api/v1/checks/inspect", editorTok, CheckInspectRequest{
		HostName:        "priv-a",
		CommandOverride: "does_not_exist!LeakBangSecret99",
	})
	if unkRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown command, got %d %s", unkRec.Code, unkRec.Body.String())
	}
	if strings.Contains(unkRec.Body.String(), "LeakBangSecret99") {
		t.Fatalf("unknown command 400 error leaked bang arg: %s", unkRec.Body.String())
	}
}
