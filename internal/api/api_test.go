// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func doAPIReq(handler http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func loginForToken(t *testing.T, handler http.Handler, username, password string) string {
	t.Helper()
	rec := doAPIReq(handler, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": username,
		"password": password,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login %q failed: %d %s", username, rec.Code, rec.Body.String())
	}
	var resp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	return resp.Token
}

func TestAPI_AuthRBACLivestatusAndValidator(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "payment-gw-01", Alias: "Payment GW", Address: "10.0.1.9", Realm: "All",
		State: domain.HostDown, StateType: domain.StateHard, IsProblem: true,
		BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactCritical,
		Output: "DOWN", LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "payment-gw-01", Description: "Link", Realm: "All",
		State: domain.ServiceCritical, StateType: domain.StateHard, IsImpact: true,
		BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh,
		Output: "CRITICAL", LastCheck: &now, UpdatedAt: now,
	})

	brk := broker.New(broker.Options{Name: "broker-1", Store: st})
	srv := NewServer(Options{Broker: brk, Store: st, JWTSecret: "test-secret"})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	// Unauthenticated blocked.
	if rec := doAPIReq(handler, "GET", "/api/v1/overview", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	adminTok := loginForToken(t, handler, "admin", "secret123")

	// Create viewer user.
	rec := doAPIReq(handler, "POST", "/api/v1/users", adminTok, map[string]string{
		"username": "viewer1", "password": "viewerpass", "role": "viewer", "display_name": "Viewer",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create viewer failed: %d %s", rec.Code, rec.Body.String())
	}
	viewerTok := loginForToken(t, handler, "viewer1", "viewerpass")

	// Viewer can read overview, cannot run commands or reload.
	if rec := doAPIReq(handler, "GET", "/api/v1/overview", viewerTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("viewer overview failed: %d", rec.Code)
	}
	if rec := doAPIReq(handler, "POST", "/api/v1/commands/acknowledge", viewerTok, map[string]any{"host_name": "payment-gw-01", "comment": "nope"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected viewer blocked with 403 on command, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, "POST", "/api/v1/config/reload", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected viewer blocked with 403 on reload, got %d", rec.Code)
	}

	// Livestatus query.
	lsQ := "GET hosts\nColumns: name state effective_business_impact\nFilter: is_problem = 1\n"
	rec = doAPIReq(handler, "POST", "/api/v1/livestatus", viewerTok, map[string]string{"query": lsQ})
	if rec.Code != http.StatusOK {
		t.Fatalf("livestatus failed: %d %s", rec.Code, rec.Body.String())
	}
	var lsOut lsResult
	_ = json.Unmarshal(rec.Body.Bytes(), &lsOut)
	if lsOut.Count != 1 || lsOut.Rows[0][0] != "payment-gw-01" {
		t.Fatalf("unexpected livestatus result: %+v", lsOut)
	}

	// Livestatus Stats query.
	rec = doAPIReq(handler, "POST", "/api/v1/livestatus", viewerTok, map[string]string{
		"query": "GET services\nStats: state = 2\n",
	})
	_ = json.Unmarshal(rec.Body.Bytes(), &lsOut)
	if lsOut.Count != 1 || lsOut.Rows[0][0].(float64) != 1 {
		t.Fatalf("unexpected livestatus stats result: %+v", lsOut)
	}

	// Config validator sandbox.
	rec = doAPIReq(handler, "POST", "/api/v1/config/validate", viewerTok, map[string]string{
		"filename": "sandbox.cfg",
		"content":  "define host { host_name h1\n check_command missing_cmd\n }",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("validate failed: %d %s", rec.Code, rec.Body.String())
	}
	var valOut struct {
		Valid  bool  `json:"valid"`
		Errors []any `json:"errors"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &valOut)
	if valOut.Valid || len(valOut.Errors) == 0 {
		t.Fatalf("expected invalid sandbox config, got %+v", valOut)
	}
}

func TestAPI_UsersCRUDAndAdminProtection(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	brk := broker.New(broker.Options{Name: "broker-1", Store: st})
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	adminUser, err := st.GetUserByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	adminTok := loginForToken(t, handler, "admin", "adminpass")

	// Create operator and second admin.
	rec := doAPIReq(handler, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "op1", "password": "op1password", "role": "operator", "display_name": "Ops One",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create op1 failed: %d %s", rec.Code, rec.Body.String())
	}
	var op1 store.User
	_ = json.Unmarshal(rec.Body.Bytes(), &op1)

	rec = doAPIReq(handler, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "admin2", "password": "admin2pass", "role": "admin", "display_name": "Backup Admin",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create admin2 failed: %d %s", rec.Code, rec.Body.String())
	}
	var admin2 store.User
	_ = json.Unmarshal(rec.Body.Bytes(), &admin2)

	opTok := loginForToken(t, handler, "op1", "op1password")

	// Non-admin cannot update or delete users.
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", op1.ID), opTok, map[string]string{"role": "admin"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator PUT user, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", admin2.ID), opTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator DELETE user, got %d", rec.Code)
	}

	// Partial update (role only) preserves display_name and password.
	rec = doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", op1.ID), adminTok, map[string]string{
		"role": "viewer",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("partial PUT user failed: %d %s", rec.Code, rec.Body.String())
	}
	var updated store.User
	_ = json.Unmarshal(rec.Body.Bytes(), &updated)
	if updated.Role != "viewer" || updated.DisplayName != "Ops One" {
		t.Fatalf("unexpected partial update result: %+v", updated)
	}
	if strings.Contains(rec.Body.String(), "password_hash") {
		t.Fatalf("response must not leak password_hash: %s", rec.Body.String())
	}

	// Full update: role + display_name + password reset.
	rec = doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", op1.ID), adminTok, map[string]string{
		"role":         "operator",
		"display_name": "Ops Renamed",
		"password":     "newsecret99",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("full PUT user failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &updated)
	if updated.Role != "operator" || updated.DisplayName != "Ops Renamed" {
		t.Fatalf("unexpected full update result: %+v", updated)
	}

	// Old password fails; new password succeeds.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "op1", "password": "op1password"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old password rejected with 401, got %d", rec.Code)
	}
	_ = loginForToken(t, handler, "op1", "newsecret99")

	// Validation errors on PUT.
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", op1.ID), adminTok, map[string]string{"role": "superadmin"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid role, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", op1.ID), adminTok, map[string]string{"password": "short"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for short password, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPut, "/api/v1/users/99999", adminTok, map[string]string{"display_name": "Ghost"}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown user PUT, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPut, "/api/v1/users/not-an-id", adminTok, map[string]string{"display_name": "Bad"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-numeric user ID, got %d", rec.Code)
	}

	// Self-delete is always blocked (even while 2 admins exist).
	if rec := doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", adminUser.ID), adminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking self-delete, got %d %s", rec.Code, rec.Body.String())
	}

	// Demoting admin2 while 2 admins exist succeeds; promoting back succeeds; deleting admin2 succeeds.
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", admin2.ID), adminTok, map[string]string{"role": "operator"}); rec.Code != http.StatusOK {
		t.Fatalf("expected demoting second admin to succeed, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", admin2.ID), adminTok, map[string]string{"role": "admin"}); rec.Code != http.StatusOK {
		t.Fatalf("expected re-promoting second admin to succeed, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", admin2.ID), adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected deleting second admin to succeed, got %d %s", rec.Code, rec.Body.String())
	}
	var delResp map[string]bool
	_ = json.Unmarshal(rec.Body.Bytes(), &delResp)
	if !delResp["ok"] {
		t.Fatalf("expected {\"ok\": true} on delete, got %s", rec.Body.String())
	}

	// Deleting op1 succeeds; deleting again returns 404.
	if rec := doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", op1.ID), adminTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected deleting op1 to succeed, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", op1.ID), adminTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting already-deleted user, got %d", rec.Code)
	}

	// Now only 1 admin remains: demotion must be blocked with 400.
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", adminUser.ID), adminTok, map[string]string{"role": "operator"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking last-admin demotion, got %d %s", rec.Code, rec.Body.String())
	}

	// Even a different admin token (Sub != adminUser.ID) must be blocked from deleting the last remaining admin.
	otherAdminTok, _, err := srv.Auth().IssueToken(&store.User{
		ID: 9999, Username: "ghost-admin", Role: "admin", DisplayName: "Ghost Admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", adminUser.ID), otherAdminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking last-admin deletion, got %d %s", rec.Code, rec.Body.String())
	}

	// Verify audit trail captured CREATE_USER, UPDATE_USER, DELETE_USER.
	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	actions := make(map[string]int)
	for _, a := range audits {
		actions[a.Action]++
	}
	for _, want := range []string{"CREATE_USER", "UPDATE_USER", "DELETE_USER"} {
		if actions[want] == 0 {
			t.Fatalf("expected audit action %s to be recorded, got %+v", want, actions)
		}
	}
}

func TestAPI_DiscoveryScanPersistenceAndRBAC(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	brk := broker.New(broker.Options{Name: "broker-1", Store: st})
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	adminTok := loginForToken(t, handler, "admin", "adminpass")

	// Create operator and viewer.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "op1", "password": "op1password", "role": "operator", "display_name": "Operator",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("create operator failed: %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "viewer1", "password": "viewerpass", "role": "viewer", "display_name": "Viewer",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("create viewer failed: %d", rec.Code)
	}
	opTok := loginForToken(t, handler, "op1", "op1password")
	viewerTok := loginForToken(t, handler, "viewer1", "viewerpass")

	// Start a real local TCP listener and a real HTTP test server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	tcpPort := ln.Addr().(*net.TCPAddr).Port

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><head><title>Shinken API Target</title></head><body>ok</body></html>"))
	}))
	defer httpSrv.Close()
	httpPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	// Viewer cannot start a discovery scan (403).
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", viewerTok, map[string]any{
		"targets": "127.0.0.1",
		"ports":   []int{tcpPort},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer discovery scan, got %d", rec.Code)
	}

	// Validation errors return 400.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", opTok, map[string]any{
		"targets": "   ",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty targets, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", opTok, map[string]any{
		"targets": "10.0.0.0/23",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >256 CIDR targets, got %d %s", rec.Code, rec.Body.String())
	}

	// Initially GET /api/v1/discovery/runs returns an empty JSON array (not null).
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/discovery/runs", viewerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET discovery runs failed: %d", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected empty JSON array [], got %s", rec.Body.String())
	}

	// Operator executes real scan against local TCP + HTTP ports.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", opTok, map[string]any{
		"targets":    "127.0.0.1",
		"ports":      []int{tcpPort, httpPort},
		"timeout_ms": 1000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("discovery scan failed: %d %s", rec.Code, rec.Body.String())
	}
	var run domain.DiscoveryRun
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode DiscoveryRun: %v", err)
	}
	if run.ID == "" || run.TriggeredBy != "op1" || run.HostsFound != 1 || len(run.Results) != 1 {
		t.Fatalf("unexpected DiscoveryRun summary: %+v", run)
	}
	hostRes := run.Results[0]
	if hostRes.Address != "127.0.0.1" {
		t.Fatalf("expected address 127.0.0.1, got %q", hostRes.Address)
	}
	if !slices.Contains(hostRes.OpenPorts, tcpPort) || !slices.Contains(hostRes.OpenPorts, httpPort) {
		t.Fatalf("expected open ports %d and %d, got %v", tcpPort, httpPort, hostRes.OpenPorts)
	}
	if hostRes.HTTPTitle != "Shinken API Target" {
		t.Fatalf("expected HTTP title 'Shinken API Target', got %q", hostRes.HTTPTitle)
	}
	if !strings.Contains(run.GeneratedCfg, "define host") {
		t.Fatalf("expected Nagios host definition in generated_cfg, got:\n%s", run.GeneratedCfg)
	}

	// Viewer reads persisted runs via GET /api/v1/discovery/runs.
	rec = doAPIReq(handler, http.MethodGet, "/api/v1/discovery/runs", viewerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET discovery runs failed: %d %s", rec.Code, rec.Body.String())
	}
	var runs []domain.DiscoveryRun
	if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
		t.Fatalf("decode discovery runs: %v", err)
	}
	if len(runs) != 1 || runs[0].ID != run.ID || runs[0].HostsFound != 1 {
		t.Fatalf("unexpected persisted runs: %+v", runs)
	}

	// Verify DISCOVERY_SCAN audit log entry.
	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, a := range audits {
		if a.Action == "DISCOVERY_SCAN" && a.Actor == "op1" && a.Target == "127.0.0.1" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected DISCOVERY_SCAN audit entry, got %+v", audits)
	}
}

func TestAPI_LoginRateLimiting(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	brk := broker.New(broker.Options{Name: "broker-1", Store: st})

	// Verify default login rate limiter when LoginRateLimit is omitted.
	defaultSrv := NewServer(Options{Broker: brk, Store: st, JWTSecret: "test-secret"})
	if defaultSrv.loginLimiter == nil || defaultSrv.loginLimiter.limit != 20 {
		t.Fatalf("expected default login limiter (20/min), got %+v", defaultSrv.loginLimiter)
	}

	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(3, time.Minute),
	})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	sendLogin := func(ip, password string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(map[string]string{"username": "admin", "password": password})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Real-IP", ip)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// First 3 attempts from same IP pass through rate limiter.
	for i := range 3 {
		rec := sendLogin("198.51.100.10", "wrongpass")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}

	// 4th attempt exceeds burst limit -> 429 Too Many Requests + Retry-After header.
	rec := sendLogin("198.51.100.10", "secret123")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 4th request, got %d %s", rec.Code, rec.Body.String())
	}
	retryAfter := rec.Header().Get("Retry-After")
	secs, err := strconv.Atoi(retryAfter)
	if err != nil || secs < 1 {
		t.Fatalf("expected positive integer Retry-After header, got %q (err=%v)", retryAfter, err)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected application/problem+json, got %q", ct)
	}

	// Distinct client IP is unaffected and logs in cleanly.
	recOther := sendLogin("198.51.100.20", "secret123")
	if recOther.Code != http.StatusOK {
		t.Fatalf("expected 200 for separate IP, got %d %s", recOther.Code, recOther.Body.String())
	}
}

func TestAPI_LivestatusSharedEngine(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", Alias: "Web 01", Address: "10.0.1.10", Realm: "EU",
		HostGroups: []string{"web"}, State: domain.HostUp, StateType: domain.StateHard,
		Output: "OK", BusinessImpact: domain.ImpactMedium, EffectiveBusinessImpact: domain.ImpactMedium,
		LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "db-01", Alias: "DB 01", Address: "10.0.1.20", Realm: "EU",
		HostGroups: []string{"databases"}, State: domain.HostDown, StateType: domain.StateHard,
		IsProblem: true, Output: "CRITICAL - timeout", BusinessImpact: domain.ImpactCritical,
		EffectiveBusinessImpact: domain.ImpactCritical, LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", Realm: "EU",
		State: domain.ServiceOK, StateType: domain.StateHard, Output: "HTTP 200 OK",
		LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "db-01", Description: "PostgreSQL", Realm: "EU",
		State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true,
		Output: "CRITICAL - connection refused", LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertDaemon(ctx, domain.DaemonInfo{
		Name: "arbiter-1", Role: domain.RoleArbiter, Realm: "All",
		Address: "127.0.0.1", Port: 7770, Active: true, Healthy: true,
		Version: "2.0.0", LastHeartbeat: now, StartedAt: now,
	})
	_ = st.UpsertDaemon(ctx, domain.DaemonInfo{
		Name: "scheduler-eu", Role: domain.RoleScheduler, Realm: "EU",
		Address: "127.0.0.1", Port: 7768, Active: true, Healthy: false,
		Version: "2.0.0", LastHeartbeat: now, StartedAt: now,
	})

	brk := broker.New(broker.Options{Name: "broker-1", Store: st})
	srv := NewServer(Options{Broker: brk, Store: st, JWTSecret: "test-secret"})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	tok := loginForToken(t, handler, "admin", "secret123")

	runLS := func(query string) (int, map[string]any, lsResult) {
		rec := doAPIReq(handler, http.MethodPost, "/api/v1/livestatus", tok, map[string]string{"query": query})
		var raw map[string]any
		var out lsResult
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, raw, out
	}

	// 1. Hosts query + exact response shape verification.
	code, raw, out := runLS("GET hosts\nColumns: name state realm\nFilter: state = 1\n")
	if code != http.StatusOK {
		t.Fatalf("hosts query failed: %d", code)
	}
	for _, key := range []string{"columns", "rows", "count", "duration_ms"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("missing response field %q in %+v", key, raw)
		}
	}
	if len(raw) != 4 {
		t.Fatalf("expected exact 4 keys {columns, rows, count, duration_ms}, got %+v", raw)
	}
	if out.Count != 1 || len(out.Rows) != 1 || out.Rows[0][0] != "db-01" {
		t.Fatalf("unexpected hosts result: %+v", out)
	}

	// 2. Services query.
	code, _, out = runLS("GET services\nColumns: host_name description state\nFilter: host_name = web-01\n")
	if code != http.StatusOK || out.Count != 1 || out.Rows[0][1] != "HTTP" {
		t.Fatalf("unexpected services result: code=%d %+v", code, out)
	}

	// 3. Stats aggregation query.
	code, _, out = runLS("GET services\nStats: state = 0\nStats: state = 2\n")
	if code != http.StatusOK || out.Count != 1 || len(out.Rows) != 1 {
		t.Fatalf("unexpected stats result: code=%d %+v", code, out)
	}
	if out.Rows[0][0].(float64) != 1 || out.Rows[0][1].(float64) != 1 {
		t.Fatalf("expected [1, 1] stats counts, got %+v", out.Rows[0])
	}

	// 4. Daemons table (newly available via shared internal/livestatus engine).
	code, _, out = runLS("GET daemons\nColumns: name role healthy\nFilter: healthy = 1\n")
	if code != http.StatusOK || out.Count != 1 || out.Rows[0][0] != "arbiter-1" || out.Rows[0][1] != "arbiter" {
		t.Fatalf("unexpected daemons result: code=%d %+v", code, out)
	}

	// 5. Invalid Livestatus query returns 400 Bad Request.
	code, _, _ = runLS("GET unknown_table\n")
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown table, got %d", code)
	}
}
