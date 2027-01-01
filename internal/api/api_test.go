// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/packs"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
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

	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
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
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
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

	// Now only 1 admin remains: demotion must be blocked with 409 Conflict (transactional ErrLastAdmin).
	if rec := doAPIReq(handler, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", adminUser.ID), adminTok, map[string]string{"role": "operator"}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"last_admin_protected"`) {
		t.Fatalf("expected 409 last_admin_protected blocking last-admin demotion, got %d %s", rec.Code, rec.Body.String())
	}

	// Even a different admin token (Sub != adminUser.ID) must be blocked from deleting the last remaining admin with 409 Conflict.
	ghostUser, err := st.CreateUser(ctx, store.User{
		Username: "ghost-viewer", PasswordHash: "x", Role: "viewer", DisplayName: "Ghost Viewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherAdminTok, _, err := srv.Auth().IssueTokenWithVersion(&store.User{
		ID: ghostUser.ID, Username: "ghost-admin", Role: "admin", DisplayName: "Ghost Admin",
	}, ghostUser.TokenVersion)
	if err != nil {
		t.Fatal(err)
	}
	if rec := doAPIReq(handler, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d", adminUser.ID), otherAdminTok, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"last_admin_protected"`) {
		t.Fatalf("expected 409 last_admin_protected blocking last-admin deletion, got %d %s", rec.Code, rec.Body.String())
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
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	loopbackPolicy := netguard.DefaultStrictPolicy()
	loopbackPolicy.AllowLoopback = true
	srv := NewServer(Options{
		Broker:          brk,
		Store:           st,
		JWTSecret:       "test-secret",
		LoginRateLimit:  NewRateLimiter(100, time.Minute),
		DiscoveryPolicy: &loopbackPolicy,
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

	// Viewer and operator cannot start a discovery scan (admin-only -> 403).
	for _, tok := range []string{viewerTok, opTok} {
		if rec := doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", tok, map[string]any{
			"targets": "127.0.0.1",
			"ports":   []int{tcpPort},
		}); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin discovery scan, got %d", rec.Code)
		}
	}

	// Validation errors return 400.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", adminTok, map[string]any{
		"targets": "   ",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty targets, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", adminTok, map[string]any{
		"targets": "10.0.0.0/23",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >256 CIDR targets, got %d %s", rec.Code, rec.Body.String())
	}

	// Non-admin callers cannot list discovery runs (admin-only).
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/discovery/runs", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer GET discovery runs, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/discovery/runs", opTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator GET discovery runs, got %d", rec.Code)
	}

	// Initially GET /api/v1/discovery/runs returns an empty JSON array (not null) for admin.
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/discovery/runs", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET discovery runs failed: %d", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected empty JSON array [], got %s", rec.Body.String())
	}

	// Admin executes real scan against local TCP + HTTP ports.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/discovery/scan", adminTok, map[string]any{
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
	if run.ID == "" || run.TriggeredBy != "admin" || run.HostsFound != 1 || len(run.Results) != 1 {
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

	// Admin reads persisted runs via GET /api/v1/discovery/runs (non-admin denied).
	rec = doAPIReq(handler, http.MethodGet, "/api/v1/discovery/runs", adminTok, nil)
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
		if a.Action == "DISCOVERY_SCAN" && a.Actor == "admin" && a.Target == "127.0.0.1" {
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
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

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
		req.RemoteAddr = ip + ":54321"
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

	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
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

// mockCommandRouter records the commands it is given.
type mockCommandRouter struct {
	mu   sync.Mutex
	cmds []domain.ExternalCommand
}

func (m *mockCommandRouter) SubmitPassive(context.Context, rpc.PassiveCheckRequest) error { return nil }

func (m *mockCommandRouter) SendCommand(_ context.Context, cmd domain.ExternalCommand) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cmds = append(m.cmds, cmd)
	return nil
}

func (m *mockCommandRouter) snapshot() []domain.ExternalCommand {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.ExternalCommand(nil), m.cmds...)
}

type mockConfigFileBroker struct {
	mu        sync.Mutex
	files     map[string]domain.ConfigFileEntry
	protected map[string]bool
	version   int
}

func newMockConfigFileBroker(initial map[string]string) *mockConfigFileBroker {
	m := &mockConfigFileBroker{
		files:     make(map[string]domain.ConfigFileEntry, len(initial)),
		protected: map[string]bool{"shinken.cfg": true},
	}
	now := time.Now().UTC()
	for p, c := range initial {
		sum := sha256.Sum256([]byte(c))
		m.files[p] = domain.ConfigFileEntry{
			Path:      p,
			Content:   c,
			SHA256:    hex.EncodeToString(sum[:]),
			Size:      int64(len(c)),
			UpdatedAt: now,
		}
	}
	return m
}

func (m *mockConfigFileBroker) ListConfigFiles(_ context.Context) ([]domain.ConfigFileEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.ConfigFileEntry, 0, len(m.files))
	for _, f := range m.files {
		f.Content = ""
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (m *mockConfigFileBroker) GetConfigFile(_ context.Context, relPath string) (*domain.ConfigFileEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[relPath]
	if !ok {
		return nil, fmt.Errorf("config file %q not found", relPath)
	}
	cp := f
	return &cp, nil
}

// saveEach stands for an Arbiter that applies several changes together.
func saveEach(ctx context.Context, b interface {
	SaveConfigFile(context.Context, rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error)
	DeleteConfigFile(context.Context, string) error
}, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error) {
	var out rpc.SaveConfigFilesResponse
	for _, ch := range req.Changes {
		if ch.Delete {
			if err := b.DeleteConfigFile(ctx, ch.Path); err != nil {
				return out, err
			}
			out.Files = append(out.Files, rpc.SavedConfigFile{Path: ch.Path, Deleted: true})
			continue
		}
		resp, err := b.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{Path: ch.Path, Content: ch.Content, Author: req.Author, ExpectedSHA256: ch.ExpectedSHA256, DelegatedContact: req.DelegatedContact})
		if err != nil {
			return out, err
		}
		out.Files = append(out.Files, rpc.SavedConfigFile{Path: resp.Path, SHA256: resp.SHA256, PreviousContent: resp.PreviousContent})
	}
	return out, nil
}

func (m *mockConfigFileBroker) SaveConfigFiles(ctx context.Context, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error) {
	return saveEach(ctx, m, req)
}

func (m *mockConfigFileBroker) SaveConfigFile(_ context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(req.Path, "..") || !strings.HasSuffix(req.Path, ".cfg") {
		return rpc.SaveConfigFileResponse{OK: false, Message: "invalid config path"}, errors.New("invalid config path")
	}
	if strings.Contains(req.Content, "INVALID_CONFIG") {
		return rpc.SaveConfigFileResponse{OK: false, Message: "validation failed: unknown check_command"}, errors.New("validation failed: unknown check_command")
	}
	prev := ""
	if existing, ok := m.files[req.Path]; ok {
		prev = existing.Content
	}
	sum := sha256.Sum256([]byte(req.Content))
	sha := hex.EncodeToString(sum[:])
	m.files[req.Path] = domain.ConfigFileEntry{
		Path:      req.Path,
		Content:   req.Content,
		SHA256:    sha,
		Size:      int64(len(req.Content)),
		UpdatedAt: time.Now().UTC(),
	}
	m.version++
	return rpc.SaveConfigFileResponse{
		OK:              true,
		Path:            req.Path,
		SHA256:          sha,
		PreviousContent: prev,
		ConfigHash:      fmt.Sprintf("hash-v%d", m.version),
		Message:         "validated and reloaded",
	}, nil
}

func (m *mockConfigFileBroker) DeleteConfigFile(_ context.Context, relPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.protected[relPath] {
		return errors.New("cannot delete protected core config file")
	}
	if _, ok := m.files[relPath]; !ok {
		return fmt.Errorf("config file %q not found", relPath)
	}
	delete(m.files, relPath)
	return nil
}

func seedTestUsers(t *testing.T, srv *Server, st store.Store) (adminTok, opTok, viewerTok string) {
	t.Helper()
	ctx := context.Background()
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "adminpass"); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	handler := srv.Handler()
	adminTok = loginForToken(t, handler, "admin", "adminpass")
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "op1", "password": "op1password", "role": "operator", "display_name": "Operator",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("create operator failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "viewer1", "password": "viewerpass", "role": "viewer", "display_name": "Viewer",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("create viewer failed: %d %s", rec.Code, rec.Body.String())
	}
	opTok = loginForToken(t, handler, "op1", "op1password")
	viewerTok = loginForToken(t, handler, "viewer1", "viewerpass")
	return adminTok, opTok, viewerTok
}

func TestAPI_OIDCConfigDisabledAndEnabled(t *testing.T) {
	st := memory.New()
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	// 1. Explicitly disabled OIDC config.
	disabledSrv := NewServer(Options{
		Broker:    brk,
		Store:     st,
		JWTSecret: "test-secret",
		OIDC:      &OIDCConfig{},
	})
	rec := doAPIReq(disabledSrv.Handler(), http.MethodGet, "/api/v1/auth/oidc/config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on oidc config (disabled), got %d %s", rec.Code, rec.Body.String())
	}
	var cfgResp struct {
		Enabled      bool   `json:"enabled"`
		ProviderName string `json:"provider_name"`
		LoginURL     string `json:"login_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode oidc config: %v", err)
	}
	if cfgResp.Enabled || cfgResp.LoginURL != "/api/v1/auth/oidc/login" {
		t.Fatalf("unexpected disabled oidc config: %+v", cfgResp)
	}
	if recLogin := doAPIReq(disabledSrv.Handler(), http.MethodGet, "/api/v1/auth/oidc/login", "", nil); recLogin.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on oidc login when disabled, got %d", recLogin.Code)
	}

	// 2. Explicitly enabled OIDC config via Options.OIDC.
	enabledSrv := NewServer(Options{
		Broker:    brk,
		Store:     st,
		JWTSecret: "test-secret",
		OIDC: &OIDCConfig{
			IssuerURL:   "https://idp.example.test",
			ClientID:    "fushinban-web",
			RedirectURL: "https://fushinban.example.test/api/v1/auth/oidc/callback",
			DisplayName: "Keycloak SSO",
		},
	})
	rec = doAPIReq(enabledSrv.Handler(), http.MethodGet, "/api/v1/auth/oidc/config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on oidc config (enabled), got %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode enabled oidc config: %v", err)
	}
	if !cfgResp.Enabled || cfgResp.ProviderName != "Keycloak SSO" || cfgResp.LoginURL != "/api/v1/auth/oidc/login" {
		t.Fatalf("unexpected enabled oidc config: %+v", cfgResp)
	}

	// 3. Fallback to OIDCConfigFromEnv when Options.OIDC is nil.
	t.Setenv("FUSHINBAN_OIDC_ISSUER_URL", "https://env-idp.example.test")
	t.Setenv("FUSHINBAN_OIDC_CLIENT_ID", "env-client")
	t.Setenv("FUSHINBAN_OIDC_REDIRECT_URL", "https://fushinban.example.test/api/v1/auth/oidc/callback")
	t.Setenv("FUSHINBAN_OIDC_DISPLAY_NAME", "Env Okta")

	envSrv := NewServer(Options{
		Broker:    brk,
		Store:     st,
		JWTSecret: "test-secret",
	})
	rec = doAPIReq(envSrv.Handler(), http.MethodGet, "/api/v1/auth/oidc/config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on env oidc config, got %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode env oidc config: %v", err)
	}
	if !cfgResp.Enabled || cfgResp.ProviderName != "Env Okta" {
		t.Fatalf("unexpected env oidc config: %+v", cfgResp)
	}
}

func TestAPI_ContactDowntimesAndRBAC(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	router := &mockCommandRouter{}
	srv.commands = router
	_, opTok, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	// Empty list returns [] rather than null.
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/contact-downtimes", viewerTok, nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected 200 [], got %d %s", rec.Code, rec.Body.String())
	}

	now := time.Now().UTC()
	_ = st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: "cd-1", ContactName: "alice", Author: "op1", Comment: "PTO",
		StartTime: now.Add(-10 * time.Minute), EndTime: now.Add(2 * time.Hour), Active: true,
	})
	_ = st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: "cd-2", ContactName: "bob", Author: "op1", Comment: "Old",
		StartTime: now.Add(-4 * time.Hour), EndTime: now.Add(-2 * time.Hour), Active: false,
	})

	// Viewer lists all, by contact, and active-only.
	rec = doAPIReq(handler, http.MethodGet, "/api/v1/contact-downtimes", viewerTok, nil)
	var list []domain.ContactDowntime
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || len(list) != 2 {
		t.Fatalf("expected 2 contact downtimes, got %d len=%d", rec.Code, len(list))
	}

	rec = doAPIReq(handler, http.MethodGet, "/api/v1/contact-downtimes?contact=alice&active=true", viewerTok, nil)
	list = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || len(list) != 1 || list[0].ContactName != "alice" {
		t.Fatalf("expected 1 active downtime for alice, got %d %+v", rec.Code, list)
	}

	// Viewer blocked from scheduling or canceling contact downtimes.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/contact-downtime", viewerTok, map[string]any{
		"contact_name": "alice", "comment": "nope",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer POST contact-downtime, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodDelete, "/api/v1/commands/contact-downtime/cd-1", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer DELETE contact-downtime, got %d", rec.Code)
	}

	// Validation errors.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/contact-downtime", opTok, map[string]any{
		"contact_name": "   ",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty contact_name, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/contact-downtime", opTok, map[string]any{
		"contact_name": "alice",
		"start_time":   now.Add(2 * time.Hour),
		"end_time":     now.Add(1 * time.Hour),
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when end_time <= start_time, got %d", rec.Code)
	}

	// Operator schedules contact downtime (defaults start=now, end=start+2h) and cancels one.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/commands/contact-downtime", opTok, map[string]any{
		"contact_name": "alice",
		"comment":      "On vacation",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("schedule contact downtime failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAPIReq(handler, http.MethodDelete, "/api/v1/commands/contact-downtime/cd-1", opTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel contact downtime failed: %d %s", rec.Code, rec.Body.String())
	}

	cmds := router.snapshot()
	if len(cmds) != 2 {
		t.Fatalf("expected 2 global commands dispatched, got %d", len(cmds))
	}
	if cmds[0].Kind != domain.CmdScheduleContactDowntime || cmds[0].ContactName != "alice" || cmds[0].Author != "op1" {
		t.Fatalf("unexpected schedule command: %+v", cmds[0])
	}
	if cmds[0].StartTime == nil || cmds[0].EndTime == nil || cmds[0].EndTime.Sub(*cmds[0].StartTime) != 2*time.Hour {
		t.Fatalf("expected default 2h downtime window, got start=%v end=%v", cmds[0].StartTime, cmds[0].EndTime)
	}
	if cmds[1].Kind != domain.CmdCancelContactDowntime || cmds[1].TargetID != "cd-1" || cmds[1].Author != "op1" {
		t.Fatalf("unexpected cancel command: %+v", cmds[1])
	}

	audits, _ := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	seen := make(map[string]bool)
	for _, a := range audits {
		seen[a.Action] = true
	}
	if !seen["SCHEDULE_CONTACT_DOWNTIME"] || !seen["CANCEL_CONTACT_DOWNTIME"] {
		t.Fatalf("expected contact downtime audit entries, got %+v", audits)
	}
}

func TestAPI_RawExternalCommand(t *testing.T) {
	ctx := context.Background()
	st := memory.New()

	var mu sync.Mutex
	var schedCmds []domain.ExternalCommand
	var passiveReqs []rpc.PassiveCheckRequest
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/command":
			var cmd domain.ExternalCommand
			_ = json.NewDecoder(r.Body).Decode(&cmd)
			mu.Lock()
			schedCmds = append(schedCmds, cmd)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/rpc/passive":
			var req rpc.PassiveCheckRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			passiveReqs = append(passiveReqs, req)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer schedSrv.Close()

	schedAddr := schedSrv.Listener.Addr().(*net.TCPAddr)
	const testRPCToken = "test-rpc-token"
	brk, err := broker.New(broker.Options{Name: "broker-1", Token: testRPCToken, Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	pushPayload, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash: "h1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{
				Name: "sched-1", Role: domain.RoleScheduler, Realm: "All",
				Address: schedAddr.IP.String(), Port: schedAddr.Port, Active: true,
			}},
		},
	})
	pushRec := httptest.NewRecorder()
	pushReq := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(pushPayload))
	pushReq.Header.Set(rpc.TokenHeader, testRPCToken)
	pushReq.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	brk.Handler().ServeHTTP(pushRec, pushReq)
	if pushRec.Code != http.StatusOK {
		t.Fatalf("push broker config failed: %d %s", pushRec.Code, pushRec.Body.String())
	}

	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	_, opTok, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	// Viewer blocked with 403.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", viewerTok, map[string]string{
		"command": "SCHEDULE_FORCED_HOST_CHECK;web-01",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer raw command, got %d", rec.Code)
	}

	// Invalid raw commands return 400.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "SHUTDOWN_PROGRAM",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("an operator stopped the program: %d %s", rec.Code, rec.Body)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty raw command, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "[1700000000] UNKNOWN_COMMAND;foo",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported raw command, got %d", rec.Code)
	}

	// Valid host command -> routes to scheduler /rpc/command.
	rec := doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;op1;Working on it",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("raw host ack failed: %d %s", rec.Code, rec.Body.String())
	}
	var rawResp struct {
		OK         bool   `json:"ok"`
		ParsedKind string `json:"parsed_kind"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &rawResp)
	if !rawResp.OK || rawResp.ParsedKind != string(domain.CmdAcknowledge) {
		t.Fatalf("unexpected raw ack response: %+v", rawResp)
	}

	// Valid passive check -> routes to broker.SubmitPassive -> scheduler /rpc/passive.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;2;CRITICAL - timeout | latency=420ms",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("raw passive check failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &rawResp)
	if !rawResp.OK || rawResp.ParsedKind != string(domain.CmdPassiveCheckResult) {
		t.Fatalf("unexpected raw passive response: %+v", rawResp)
	}

	// Valid contact downtime -> routes to globalCommandBroker.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "SCHEDULE_CONTACT_DOWNTIME;oncall;1700000000;1700003600;op1;Maintenance",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("raw contact downtime failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &rawResp)
	if !rawResp.OK || rawResp.ParsedKind != string(domain.CmdScheduleContactDowntime) {
		t.Fatalf("unexpected raw contact downtime response: %+v", rawResp)
	}

	// A hostless cancel goes to every scheduler.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "DEL_HOST_DOWNTIME;dt-77",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("raw del host downtime failed: %d %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	gotSched := slices.Clone(schedCmds)
	gotPassive := len(passiveReqs)
	var firstPassive rpc.PassiveCheckRequest
	if gotPassive > 0 {
		firstPassive = passiveReqs[0]
	}
	mu.Unlock()
	if len(gotSched) != 3 || gotPassive != 1 {
		t.Fatalf("expected 3 scheduler commands & 1 passive check, got sched=%+v passive=%d", gotSched, gotPassive)
	}
	if gotSched[1].Kind != domain.CmdScheduleContactDowntime || gotSched[2].Kind != domain.CmdCancelDowntime {
		t.Fatalf("unexpected global commands: %+v", gotSched[1:])
	}
	if firstPassive.HostName != "web-01" || firstPassive.ServiceDesc != "HTTP" || firstPassive.ExitCode != 2 || firstPassive.PerfdataRaw != "latency=420ms" {
		t.Fatalf("unexpected passive check payload: %+v", firstPassive)
	}
	audits, _ := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	rawAuditCount := 0
	for _, a := range audits {
		if a.Action == "RAW_EXTERNAL_COMMAND" {
			rawAuditCount++
		}
	}
	if rawAuditCount != 4 {
		t.Fatalf("expected 4 RAW_EXTERNAL_COMMAND audits, got %d", rawAuditCount)
	}
}

type errCommandBroker struct {
	err error
}

func (b errCommandBroker) SendCommand(_ context.Context, _ domain.ExternalCommand) error {
	return b.err
}

func (b errCommandBroker) SubmitPassive(_ context.Context, _ rpc.PassiveCheckRequest) error {
	return b.err
}

func TestAPI_CommandErrorStatusMapping(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	opUser, err := st.CreateUser(ctx, store.User{Username: "op1", Role: "operator", PasswordHash: "x", DisplayName: "Operator 1"})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		err      error
		wantCode int
		wantSlug string
	}{
		{
			name:     "404 unknown downtime",
			err:      &rpc.HTTPError{Method: http.MethodPost, URL: "http://sched/rpc/command", StatusCode: http.StatusNotFound, Body: `{"error":"not found: unknown downtime \"missing\""}`},
			wantCode: http.StatusNotFound,
			wantSlug: "not_found",
		},
		{
			name:     "400 invalid command",
			err:      &rpc.HTTPError{Method: http.MethodPost, URL: "http://sched/rpc/command", StatusCode: http.StatusBadRequest, Body: `{"error":"bad target"}`},
			wantCode: http.StatusBadRequest,
			wantSlug: "invalid_input",
		},
		{
			name:     "joined 404 from all schedulers",
			err:      errors.Join(&rpc.HTTPError{StatusCode: http.StatusNotFound, Body: `{"error":"unknown downtime"}`}, &rpc.HTTPError{StatusCode: http.StatusNotFound, Body: `{"error":"unknown downtime"}`}),
			wantCode: http.StatusNotFound,
			wantSlug: "not_found",
		},
		{
			name:     "mixed 404 and 503 stays 502",
			err:      errors.Join(&rpc.HTTPError{StatusCode: http.StatusNotFound, Body: `{"error":"unknown downtime"}`}, &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable, Body: `{"error":"inactive"}`}),
			wantCode: http.StatusBadGateway,
			wantSlug: "upstream_unavailable",
		},
		{
			name:     "transport error stays 502",
			err:      errors.New("dial tcp 127.0.0.1:7768: connection refused"),
			wantCode: http.StatusBadGateway,
			wantSlug: "upstream_unavailable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := NewServer(Options{
				Store:     st,
				JWTSecret: "test-jwt-secret-cmd-err-mapping-0123456789",
			})
			srv.commands = errCommandBroker{err: tc.err}
			tok, _, err := srv.Auth().IssueTokenWithVersion(opUser, opUser.TokenVersion)
			if err != nil {
				t.Fatal(err)
			}
			rec := doAPIReq(srv.Handler(), http.MethodDelete, "/api/v1/commands/downtime/missing", tok, nil)
			if rec.Code != tc.wantCode {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.wantCode, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"code":"`+tc.wantSlug+`"`) {
				t.Fatalf("expected problem code %q in %s", tc.wantSlug, rec.Body.String())
			}
		})
	}
}

func TestAPI_ConfigFileEditorRevisionsAndRollback(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	// Non-admin blocked from config files and revisions (admin-only -> 403).
	for _, tok := range []string{viewerTok, opTok} {
		if rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/files", tok, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin GET /config/files, got %d", rec.Code)
		}
		if rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/file?path=hosts.cfg", tok, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin GET /config/file, got %d", rec.Code)
		}
		if rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/revisions", tok, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin GET /config/revisions, got %d", rec.Code)
		}
	}

	// Without configFileBroker capability, admin gets 503.
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/files", adminTok, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 without configFileBroker, got %d", rec.Code)
	}

	mockCF := newMockConfigFileBroker(map[string]string{
		"shinken.cfg": "define realm { realm_name All }",
		"hosts.cfg":   "define host { host_name web-01\n address 10.0.0.1\n }",
		"extra.cfg":   "define host { host_name temp-01\n address 10.0.0.9\n }",
	})
	srv.configFiles = mockCF

	// List files (admin-only).
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/files", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list config files failed: %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Files []domain.ConfigFileEntry `json:"files"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Files) != 3 {
		t.Fatalf("expected 3 config files, got %+v", listResp.Files)
	}

	// Get file validation & 404.
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/file", adminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when path missing, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/config/file?path=missing.cfg", adminTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing file, got %d", rec.Code)
	}
	rec = doAPIReq(handler, http.MethodGet, "/api/v1/config/file?path=hosts.cfg", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get hosts.cfg failed: %d %s", rec.Code, rec.Body.String())
	}
	var fileEntry domain.ConfigFileEntry
	_ = json.Unmarshal(rec.Body.Bytes(), &fileEntry)
	if !strings.Contains(fileEntry.Content, "web-01") {
		t.Fatalf("unexpected hosts.cfg content: %+v", fileEntry)
	}

	// RBAC: viewer and operator blocked from PUT/DELETE/rollback.
	for _, tok := range []string{viewerTok, opTok} {
		if rec := doAPIReq(handler, http.MethodPut, "/api/v1/config/file", tok, map[string]string{
			"path": "hosts.cfg", "content": "define host { host_name web-02 }",
		}); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin PUT config file, got %d", rec.Code)
		}
		if rec := doAPIReq(handler, http.MethodDelete, "/api/v1/config/file?path=extra.cfg", tok, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin DELETE config file, got %d", rec.Code)
		}
		if rec := doAPIReq(handler, http.MethodPost, "/api/v1/config/revisions/1/rollback", tok, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin rollback, got %d", rec.Code)
		}
	}

	// Admin invalid config rejected with 422 and clear detail + structured errors.
	rec = doAPIReq(handler, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{
		"path":    "hosts.cfg",
		"content": "INVALID_CONFIG broken",
		"message": "bad edit",
	})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unknown check_command") {
		t.Fatalf("expected 422 with validation detail, got %d %s", rec.Code, rec.Body.String())
	}

	// Admin saves v1 and v2 edits.
	v1 := "define host { host_name web-01\n address 10.0.0.10\n }"
	v2 := "define host { host_name web-01\n address 10.0.0.20\n }"
	rec = doAPIReq(handler, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{
		"path": "hosts.cfg", "content": v1, "message": "Update IP to .10",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save v1 failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAPIReq(handler, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{
		"path": "hosts.cfg", "content": v2, "message": "Update IP to .20",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save v2 failed: %d %s", rec.Code, rec.Body.String())
	}

	// List revisions (admin-only).
	rec = doAPIReq(handler, http.MethodGet, "/api/v1/config/revisions?path=hosts.cfg&limit=10", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list revisions failed: %d %s", rec.Code, rec.Body.String())
	}
	var revs []domain.ConfigRevision
	_ = json.Unmarshal(rec.Body.Bytes(), &revs)
	if len(revs) != 2 {
		t.Fatalf("expected 2 revisions for hosts.cfg, got %d", len(revs))
	}
	latestRev := revs[0]
	if latestRev.Content != v2 || latestRev.PreviousContent != v1 {
		t.Fatalf("unexpected latest revision: %+v", latestRev)
	}

	// Smart rollback of currently active revision (v2) restores PreviousContent (v1).
	rec = doAPIReq(handler, http.MethodPost, fmt.Sprintf("/api/v1/config/revisions/%d/rollback", latestRev.ID), adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback active revision failed: %d %s", rec.Code, rec.Body.String())
	}
	cur, err := mockCF.GetConfigFile(ctx, "hosts.cfg")
	if err != nil || cur.Content != v1 {
		t.Fatalf("expected hosts.cfg rolled back to v1, got err=%v content=%q", err, cur.Content)
	}

	// Rolling back rev2 again (now current is v1 != rev2.Content) restores rev2.Content (v2).
	rec = doAPIReq(handler, http.MethodPost, fmt.Sprintf("/api/v1/config/revisions/%d/rollback", latestRev.ID), adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback to historical revision failed: %d %s", rec.Code, rec.Body.String())
	}
	cur, err = mockCF.GetConfigFile(ctx, "hosts.cfg")
	if err != nil || cur.Content != v2 {
		t.Fatalf("expected hosts.cfg restored to v2, got err=%v entry=%+v", err, cur)
	}

	// Unknown / malformed revision rollback IDs.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/config/revisions/99999/rollback", adminTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown revision rollback, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/config/revisions/abc/rollback", adminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-numeric revision rollback, got %d", rec.Code)
	}

	// Delete protected file returns 422; delete extra.cfg succeeds and saves deletion revision.
	if rec := doAPIReq(handler, http.MethodDelete, "/api/v1/config/file?path=shinken.cfg", adminTok, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 deleting protected file, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAPIReq(handler, http.MethodDelete, "/api/v1/config/file?path=extra.cfg", adminTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting extra.cfg, got %d %s", rec.Code, rec.Body.String())
	}
	extraRevs, _ := st.ListConfigRevisions(ctx, "extra.cfg", 10)
	if len(extraRevs) != 1 || extraRevs[0].Content != "" || !strings.Contains(extraRevs[0].PreviousContent, "temp-01") {
		t.Fatalf("expected deletion revision for extra.cfg, got %+v", extraRevs)
	}
}

func TestAPI_MonitoringPacksListAndInstall(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	mockCF := newMockConfigFileBroker(map[string]string{
		"shinken.cfg": "define realm { realm_name All }",
	})
	srv.configFiles = mockCF
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	// GET /api/v1/packs returns all 15 built-in monitoring packs initially uninstalled.
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/packs", viewerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/packs failed: %d %s", rec.Code, rec.Body.String())
	}
	var packList []domain.PackManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &packList); err != nil {
		t.Fatalf("decode packs: %v", err)
	}
	if len(packList) != 15 {
		t.Fatalf("expected 15 built-in packs, got %d", len(packList))
	}
	for _, p := range packList {
		if p.Installed {
			t.Fatalf("expected pack %q initially uninstalled", p.Name)
		}
	}

	targetPack := packList[0].Name

	// Non-admin cannot install packs.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/packs/"+targetPack+"/install", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer install pack, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/packs/"+targetPack+"/install", opTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator install pack, got %d", rec.Code)
	}

	// Unknown pack returns 404.
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/packs/does-not-exist/install", adminTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown pack, got %d", rec.Code)
	}

	// Admin installs targetPack.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/packs/"+targetPack+"/install", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("install pack %q failed: %d %s", targetPack, rec.Code, rec.Body.String())
	}
	var installResp struct {
		OK         bool   `json:"ok"`
		Pack       string `json:"pack"`
		Path       string `json:"path"`
		ConfigHash string `json:"config_hash"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &installResp)
	wantPath := fmt.Sprintf("packs/pack-%s.cfg", targetPack)
	if !installResp.OK || installResp.Pack != targetPack || installResp.Path != wantPath || installResp.ConfigHash == "" {
		t.Fatalf("unexpected install pack response: %+v", installResp)
	}

	// GET /api/v1/packs now reports targetPack as installed=true.
	rec = doAPIReq(handler, http.MethodGet, "/api/v1/packs", viewerTok, nil)
	packList = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &packList)
	installedCount := 0
	for _, p := range packList {
		if p.Name == targetPack {
			if !p.Installed {
				t.Fatalf("expected pack %q to be marked installed=true", targetPack)
			}
			installedCount++
		} else if p.Installed {
			t.Fatalf("expected pack %q to remain uninstalled", p.Name)
		}
	}
	if installedCount != 1 {
		t.Fatalf("expected exactly 1 installed pack, got %d", installedCount)
	}

	revs, _ := st.ListConfigRevisions(ctx, wantPath, 10)
	if len(revs) != 1 {
		t.Fatalf("expected 1 config revision for installed pack %s, got %d", wantPath, len(revs))
	}
	audits, _ := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	foundInstallAudit := false
	for _, a := range audits {
		if a.Action == "INSTALL_PACK" && a.Target == targetPack {
			foundInstallAudit = true
			break
		}
	}
	if !foundInstallAudit {
		t.Fatalf("expected INSTALL_PACK audit for %q, got %+v", targetPack, audits)
	}
}

func TestAPI_RetentionMaintenanceStatsAndPrune(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()

	// Insert perfdata (10 days old, 2 days old, recent) and history (2 days old, recent).
	_ = st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: now.Add(-10 * 24 * time.Hour), HostName: "h1", Metric: "cpu", Value: 10},
		{Time: now.Add(-2 * 24 * time.Hour), HostName: "h1", Metric: "cpu", Value: 20},
		{Time: now.Add(-10 * time.Minute), HostName: "h1", Metric: "cpu", Value: 30},
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "h1", State: "DOWN", StateType: domain.StateHard,
		OccurredAt: now.Add(-2 * 24 * time.Hour),
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "h1", State: "UP", StateType: domain.StateHard,
		OccurredAt: now.Add(-5 * time.Minute),
	})

	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	// Viewer and operator blocked from reading retention stats (admin-only -> 403).
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/admin/maintenance/stats", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer maintenance stats, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodGet, "/api/v1/admin/maintenance/stats", opTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator maintenance stats, got %d", rec.Code)
	}

	// Admin reads retention stats.
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/admin/maintenance/stats", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET maintenance stats failed: %d %s", rec.Code, rec.Body.String())
	}
	var stats domain.RetentionStats
	_ = json.Unmarshal(rec.Body.Bytes(), &stats)
	if stats.PerfdataRows != 3 || stats.HistoryRows != 2 {
		t.Fatalf("unexpected initial retention stats: %+v", stats)
	}

	// Viewer and operator blocked from prune (403).
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/admin/maintenance/prune", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer prune, got %d", rec.Code)
	}
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/admin/maintenance/prune", opTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator prune, got %d", rec.Code)
	}

	// Malformed JSON returns 400.
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/maintenance/prune", strings.NewReader("{bad"))
	badReq.Header.Set("Authorization", "Bearer "+adminTok)
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on malformed prune JSON, got %d", badRec.Code)
	}

	// Admin prune with empty body uses defaults (7d perfdata -> prunes 10d point, retains 2d and recent).
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty-body prune failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &stats)
	if stats.PerfdataRows != 2 || stats.PrunedLastRun != 1 || stats.HourlyRollupRows == 0 || stats.LastRunAt == nil {
		t.Fatalf("unexpected stats after default prune: %+v", stats)
	}

	// Admin prune with custom overrides (perfdata_days=1, history_days=1 -> prunes 2d perfdata & 2d history).
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, map[string]int{
		"perfdata_days": 1,
		"history_days":  1,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("custom prune failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &stats)
	if stats.PerfdataRows != 1 || stats.HistoryRows != 1 || stats.PrunedLastRun != 2 {
		t.Fatalf("unexpected stats after custom prune: %+v", stats)
	}

	// Audit log recorded RUN_RETENTION_MAINTENANCE.
	audits, _ := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	foundAudit := false
	for _, a := range audits {
		if a.Action == "RUN_RETENTION_MAINTENANCE" && a.Actor == "admin" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected RUN_RETENTION_MAINTENANCE audit entry, got %+v", audits)
	}
}

func TestAPI_MigrateLegacyConfigPreviewAndApply(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	mockCF := newMockConfigFileBroker(map[string]string{})
	srv.configFiles = mockCF
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	legacySnippet := `
interval_length=60
define module {
    module_name livestatus
    module_type livestatus
}
define command {
    command_name legacy_ping
    command_line /usr/lib/nagios/plugins/check_ping -H $HOSTADDRESS$ -w 200,20% -c 500,60% -p 3
}
define host {
    host_name             legacy-node-01
    address               10.10.0.5
    check_command         legacy_ping
    normal_check_interval 5
    retry_check_interval  1
    criticity             4
}
`

	// Viewer can preview (dry-run), cannot apply (403).
	rec := doAPIReq(handler, http.MethodPost, "/api/v1/config/migrate", viewerTok, map[string]any{
		"filename": "client.cfg",
		"content":  legacySnippet,
		"apply":    false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer migrate preview failed: %d %s", rec.Code, rec.Body.String())
	}
	var previewResp struct {
		OK      bool `json:"ok"`
		Applied bool `json:"applied"`
		Report  struct {
			SourceFormat string `json:"source_format"`
			CombinedCfg  string `json:"combined_cfg"`
			Validation   struct {
				Valid bool `json:"valid"`
			} `json:"validation"`
			Conversions []any `json:"conversions"`
		} `json:"report"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &previewResp); err != nil {
		t.Fatalf("decode preview response: %v", err)
	}
	if !previewResp.OK || previewResp.Applied || previewResp.Report.SourceFormat != "shinken-2.x" || !previewResp.Report.Validation.Valid {
		t.Fatalf("unexpected preview response: %+v", previewResp)
	}
	if !strings.Contains(previewResp.Report.CombinedCfg, "builtin://check_icmp") || !strings.Contains(previewResp.Report.CombinedCfg, "business_impact") {
		t.Fatalf("expected converted directives in CombinedCfg:\n%s", previewResp.Report.CombinedCfg)
	}

	// Operator blocked from apply=true (403).
	if rec := doAPIReq(handler, http.MethodPost, "/api/v1/config/migrate", opTok, map[string]any{
		"content": legacySnippet,
		"apply":   true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator migrate apply, got %d", rec.Code)
	}

	// Admin apply=true saves to Arbiter config file, records revision & audit entry.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/config/migrate", adminTok, map[string]any{
		"filename":    "client.cfg",
		"content":     legacySnippet,
		"apply":       true,
		"target_path": "packs/imported-client.cfg",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin migrate apply failed: %d %s", rec.Code, rec.Body.String())
	}
	var applyResp struct {
		OK         bool   `json:"ok"`
		Applied    bool   `json:"applied"`
		Path       string `json:"path"`
		ConfigHash string `json:"config_hash"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &applyResp)
	if !applyResp.OK || !applyResp.Applied || applyResp.Path != "packs/imported-client.cfg" {
		t.Fatalf("unexpected apply response: %+v", applyResp)
	}
	revs, _ := st.ListConfigRevisions(ctx, "packs/imported-client.cfg", 10)
	if len(revs) != 1 {
		t.Fatalf("expected 1 revision recorded for imported config, got %d", len(revs))
	}
	audits, _ := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	foundMigAudit := false
	for _, a := range audits {
		if a.Action == "MIGRATE_LEGACY_CONFIG" && a.Target == "packs/imported-client.cfg" {
			foundMigAudit = true
			break
		}
	}
	if !foundMigAudit {
		t.Fatalf("expected MIGRATE_LEGACY_CONFIG audit entry, got %+v", audits)
	}
}

func TestAPI_MonitoringPacksCustomRegistryOverlay(t *testing.T) {
	overlayDir := t.TempDir()
	packDir := filepath.Join(overlayDir, "custom-redis")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "pack.json"), []byte(`{
		"name": "custom-redis",
		"version": "1.2.0",
		"description": "Custom Redis overlay pack",
		"category": "database",
		"tags": ["redis", "overlay"]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "commands.cfg"), []byte(`
define command {
	command_name check_custom_redis
	command_line builtin://check_tcp -H $HOSTADDRESS$ -p 6379
}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := packs.NewEmbeddedRegistry()
	if err != nil {
		t.Fatalf("NewEmbeddedRegistry: %v", err)
	}
	if err := reg.LoadDir(overlayDir); err != nil {
		t.Fatalf("LoadDir: %v", err)
	}

	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		Packs:          reg,
		JWTSecret:      "test-secret",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	mockCF := newMockConfigFileBroker(map[string]string{
		"shinken.cfg": "define realm { realm_name All }",
	})
	srv.configFiles = mockCF
	adminTok, _, viewerTok := seedTestUsers(t, srv, st)
	handler := srv.Handler()

	// GET /api/v1/packs includes custom-redis alongside the 6 built-in packs.
	rec := doAPIReq(handler, http.MethodGet, "/api/v1/packs", viewerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/packs failed: %d %s", rec.Code, rec.Body.String())
	}
	var packList []domain.PackManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &packList); err != nil {
		t.Fatalf("decode packs: %v", err)
	}
	foundCustom := false
	for _, p := range packList {
		if p.Name == "custom-redis" && p.Version == "1.2.0" {
			foundCustom = true
			break
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom-redis pack in GET /api/v1/packs, got %+v", packList)
	}

	// Admin installs custom-redis via POST /api/v1/packs/custom-redis/install.
	rec = doAPIReq(handler, http.MethodPost, "/api/v1/packs/custom-redis/install", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("install custom-redis failed: %d %s", rec.Code, rec.Body.String())
	}
	saved, err := mockCF.GetConfigFile(context.Background(), "packs/pack-custom-redis.cfg")
	if err != nil || !strings.Contains(saved.Content, "check_custom_redis") {
		t.Fatalf("expected installed custom-redis config file, got entry=%+v err=%v", saved, err)
	}
}

type authStoreOnly struct {
	store.AuthStore
}

func TestAuth_NarrowAuthStoreInterface(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	narrow := authStoreOnly{AuthStore: mem}

	authMgr := NewAuthManager("test-secret", time.Hour)
	if err := authMgr.SeedDefaultAdmin(ctx, narrow, "admin", "secret123"); err != nil {
		t.Fatalf("SeedDefaultAdmin with AuthStore-only: %v", err)
	}
	u, err := narrow.GetUserByUsername(ctx, "admin")
	if err != nil || u == nil || u.Role != "admin" {
		t.Fatalf("expected seeded admin via AuthStore-only, got user=%+v err=%v", u, err)
	}

	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:   "https://idp.example.com",
		ClientID:    "client-1",
		RedirectURL: "https://fushinban.example.com/api/v1/auth/oidc/callback",
	}, narrow, authMgr, nil)
	if !provider.Enabled() {
		t.Fatal("expected OIDCProvider enabled with AuthStore-only")
	}
	if provider.audit != nil {
		t.Fatal("expected nil audit appender for AuthStore-only implementation")
	}
	provisioned, err := provider.provisionOrUpdateUser(ctx, "https://idp.example.com", "sub-1", "oidc-alice", "Alice", "operator")
	if err != nil || provisioned == nil || provisioned.Role != "operator" {
		t.Fatalf("provisionOrUpdateUser with AuthStore-only failed: user=%+v err=%v", provisioned, err)
	}
}

type omitLongOutputSpyStore struct {
	*memory.Store
	mu          sync.Mutex
	hostFilters []store.HostFilter
	svcFilters  []store.ServiceFilter
}

func (s *omitLongOutputSpyStore) recordHost(f store.HostFilter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostFilters = append(s.hostFilters, f)
}

func (s *omitLongOutputSpyStore) recordService(f store.ServiceFilter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.svcFilters = append(s.svcFilters, f)
}

func (s *omitLongOutputSpyStore) lastHostOmit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostFilters[len(s.hostFilters)-1].OmitLongOutput
}

func (s *omitLongOutputSpyStore) lastServiceOmit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.svcFilters[len(s.svcFilters)-1].OmitLongOutput
}

func stripHostLongOutputs(items []domain.HostStatus, omit bool) []domain.HostStatus {
	if !omit {
		return items
	}
	for i := range items {
		items[i].LongOutput = ""
	}
	return items
}

func stripServiceLongOutputs(items []domain.ServiceStatus, omit bool) []domain.ServiceStatus {
	if !omit {
		return items
	}
	for i := range items {
		items[i].LongOutput = ""
	}
	return items
}

func (s *omitLongOutputSpyStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	s.recordHost(f)
	items, err := s.Store.ListHosts(ctx, f)
	return stripHostLongOutputs(items, f.OmitLongOutput), err
}

func (s *omitLongOutputSpyStore) ListHostsPage(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	s.recordHost(f)
	items, total, err := s.Store.ListHostsPage(ctx, f)
	return stripHostLongOutputs(items, f.OmitLongOutput), total, err
}

func (s *omitLongOutputSpyStore) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	s.recordHost(f)
	items, next, total, err := s.Store.ListHostsKeyset(ctx, f)
	return stripHostLongOutputs(items, f.OmitLongOutput), next, total, err
}

func (s *omitLongOutputSpyStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	s.recordService(f)
	items, err := s.Store.ListServices(ctx, f)
	return stripServiceLongOutputs(items, f.OmitLongOutput), err
}

func (s *omitLongOutputSpyStore) ListServicesPage(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, int, error) {
	s.recordService(f)
	items, total, err := s.Store.ListServicesPage(ctx, f)
	return stripServiceLongOutputs(items, f.OmitLongOutput), total, err
}

func (s *omitLongOutputSpyStore) ListServicesKeyset(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, string, int, error) {
	s.recordService(f)
	items, next, total, err := s.Store.ListServicesKeyset(ctx, f)
	return stripServiceLongOutputs(items, f.OmitLongOutput), next, total, err
}

func TestAPI_IncludeLongOutput(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	spy := &omitLongOutputSpyStore{Store: mem}
	now := time.Now().UTC()

	const (
		hostSecret = "HostLongSecret99"
		hostLong   = "line1 host detail\ntoken=" + hostSecret
		svcSecret  = "SvcLongSecret88"
		svcLong    = "line1 service detail\npassword=" + svcSecret
	)
	if err := mem.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "app-01", Alias: "App 01", Address: "10.0.2.1", Realm: "All",
		State: domain.HostUp, StateType: domain.StateHard,
		Output: "OK", LongOutput: hostLong, LastCheck: &now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "app-01", Description: "HTTP", Realm: "All",
		State: domain.ServiceOK, StateType: domain.StateHard,
		Output: "OK", LongOutput: svcLong, LastCheck: &now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Options{
		Store:          spy,
		JWTSecret:      strings.Repeat("l", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, _, viewerTok := seedTestUsers(t, srv, mem)
	h := srv.Handler()

	// 1. List endpoints omit long_output by default (and when explicitly false), across keyset & paginated paths.
	for _, path := range []string{"/api/v1/hosts", "/api/v1/hosts?include_long_output=false", "/api/v1/hosts?offset=0"} {
		rec := doAPIReq(h, http.MethodGet, path, adminTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		if !spy.lastHostOmit() {
			t.Fatalf("GET %s: expected OmitLongOutput=true", path)
		}
		var items []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != 1 {
			t.Fatalf("GET %s: unexpected body %s (err=%v)", path, rec.Body.String(), err)
		}
		if _, exists := items[0]["long_output"]; exists {
			t.Fatalf("GET %s: expected long_output omitted, got %v", path, items[0]["long_output"])
		}
	}
	for _, path := range []string{"/api/v1/services", "/api/v1/services?include_long_output=false", "/api/v1/services?offset=0"} {
		rec := doAPIReq(h, http.MethodGet, path, adminTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		if !spy.lastServiceOmit() {
			t.Fatalf("GET %s: expected OmitLongOutput=true", path)
		}
		var items []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != 1 {
			t.Fatalf("GET %s: unexpected body %s (err=%v)", path, rec.Body.String(), err)
		}
		if _, exists := items[0]["long_output"]; exists {
			t.Fatalf("GET %s: expected long_output omitted, got %v", path, items[0]["long_output"])
		}
	}

	// 2. include_long_output=true and =1 include long_output, redacted for viewer and unredacted for admin.
	for _, q := range []string{"include_long_output=true", "include_long_output=1", "include_long_output=true&offset=0"} {
		for _, tc := range []struct {
			role, tok  string
			wantRedact bool
		}{
			{"viewer", viewerTok, true},
			{"admin", adminTok, false},
		} {
			hPath := "/api/v1/hosts?" + q
			hRec := doAPIReq(h, http.MethodGet, hPath, tc.tok, nil)
			if hRec.Code != http.StatusOK {
				t.Fatalf("%s GET %s failed: %d %s", tc.role, hPath, hRec.Code, hRec.Body.String())
			}
			if spy.lastHostOmit() {
				t.Fatalf("%s GET %s: expected OmitLongOutput=false", tc.role, hPath)
			}
			var hosts []map[string]any
			if err := json.Unmarshal(hRec.Body.Bytes(), &hosts); err != nil || len(hosts) != 1 {
				t.Fatalf("%s GET %s: unexpected body %s (err=%v)", tc.role, hPath, hRec.Body.String(), err)
			}
			gotHostLong, _ := hosts[0]["long_output"].(string)
			if tc.wantRedact {
				if !strings.Contains(gotHostLong, "[REDACTED]") || strings.Contains(gotHostLong, hostSecret) {
					t.Fatalf("viewer GET %s: expected redacted long_output, got %q", hPath, gotHostLong)
				}
			} else if gotHostLong != hostLong {
				t.Fatalf("admin GET %s: expected %q, got %q", hPath, hostLong, gotHostLong)
			}

			sPath := "/api/v1/services?" + q
			sRec := doAPIReq(h, http.MethodGet, sPath, tc.tok, nil)
			if sRec.Code != http.StatusOK {
				t.Fatalf("%s GET %s failed: %d %s", tc.role, sPath, sRec.Code, sRec.Body.String())
			}
			if spy.lastServiceOmit() {
				t.Fatalf("%s GET %s: expected OmitLongOutput=false", tc.role, sPath)
			}
			var svcs []map[string]any
			if err := json.Unmarshal(sRec.Body.Bytes(), &svcs); err != nil || len(svcs) != 1 {
				t.Fatalf("%s GET %s: unexpected body %s (err=%v)", tc.role, sPath, sRec.Body.String(), err)
			}
			gotSvcLong, _ := svcs[0]["long_output"].(string)
			if tc.wantRedact {
				if !strings.Contains(gotSvcLong, "[REDACTED]") || strings.Contains(gotSvcLong, svcSecret) {
					t.Fatalf("viewer GET %s: expected redacted long_output, got %q", sPath, gotSvcLong)
				}
			} else if gotSvcLong != svcLong {
				t.Fatalf("admin GET %s: expected %q, got %q", sPath, svcLong, gotSvcLong)
			}
		}
	}

	// 3. GET /api/v1/hosts/{name} returns full host.long_output (redacted for viewer, unredacted for admin)
	// while nested services[*].long_output is omitted.
	for _, tc := range []struct {
		role, tok  string
		wantRedact bool
	}{
		{"viewer", viewerTok, true},
		{"admin", adminTok, false},
	} {
		rec := doAPIReq(h, http.MethodGet, "/api/v1/hosts/app-01", tc.tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/hosts/app-01 failed: %d %s", tc.role, rec.Code, rec.Body.String())
		}
		if !spy.lastServiceOmit() {
			t.Fatalf("%s GET /api/v1/hosts/app-01: expected nested ListServices OmitLongOutput=true", tc.role)
		}
		var detail struct {
			Host     map[string]any   `json:"host"`
			Services []map[string]any `json:"services"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode host detail: %v", err)
		}
		gotHostLong, _ := detail.Host["long_output"].(string)
		if tc.wantRedact {
			if !strings.Contains(gotHostLong, "[REDACTED]") || strings.Contains(gotHostLong, hostSecret) {
				t.Fatalf("viewer host detail: expected redacted host.long_output, got %q", gotHostLong)
			}
		} else if gotHostLong != hostLong {
			t.Fatalf("admin host detail: expected %q, got %q", hostLong, gotHostLong)
		}
		if len(detail.Services) != 1 {
			t.Fatalf("expected 1 nested service, got %d", len(detail.Services))
		}
		if _, exists := detail.Services[0]["long_output"]; exists {
			t.Fatalf("%s host detail: expected nested services[0].long_output omitted, got %v", tc.role, detail.Services[0]["long_output"])
		}

		// ?include_long_output=true includes nested services[*].long_output (still RBAC-redacted for viewer).
		recFull := doAPIReq(h, http.MethodGet, "/api/v1/hosts/app-01?include_long_output=true", tc.tok, nil)
		if recFull.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/hosts/app-01?include_long_output=true failed: %d %s", tc.role, recFull.Code, recFull.Body.String())
		}
		if spy.lastServiceOmit() {
			t.Fatalf("%s GET /api/v1/hosts/app-01?include_long_output=true: expected OmitLongOutput=false", tc.role)
		}
		var detailFull struct {
			Services []map[string]any `json:"services"`
		}
		if err := json.Unmarshal(recFull.Body.Bytes(), &detailFull); err != nil {
			t.Fatalf("decode full host detail: %v", err)
		}
		gotNestedLong, _ := detailFull.Services[0]["long_output"].(string)
		if tc.wantRedact {
			if !strings.Contains(gotNestedLong, "[REDACTED]") || strings.Contains(gotNestedLong, svcSecret) {
				t.Fatalf("viewer full host detail: expected redacted nested service long_output, got %q", gotNestedLong)
			}
		} else if gotNestedLong != svcLong {
			t.Fatalf("admin full host detail: expected %q, got %q", svcLong, gotNestedLong)
		}
	}

	// 4. GET /api/v1/services/{host}/{service} returns full service.long_output (redacted for viewer, unredacted for admin).
	for _, tc := range []struct {
		role, tok  string
		wantRedact bool
	}{
		{"viewer", viewerTok, true},
		{"admin", adminTok, false},
	} {
		rec := doAPIReq(h, http.MethodGet, "/api/v1/services/app-01/HTTP", tc.tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/services/app-01/HTTP failed: %d %s", tc.role, rec.Code, rec.Body.String())
		}
		var detail struct {
			Service map[string]any `json:"service"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode service detail: %v", err)
		}
		gotSvcLong, _ := detail.Service["long_output"].(string)
		if tc.wantRedact {
			if !strings.Contains(gotSvcLong, "[REDACTED]") || strings.Contains(gotSvcLong, svcSecret) {
				t.Fatalf("viewer service detail: expected redacted service.long_output, got %q", gotSvcLong)
			}
		} else if gotSvcLong != svcLong {
			t.Fatalf("admin service detail: expected %q, got %q", svcLong, gotSvcLong)
		}
	}
}

func TestDeleteOutputDictionaryRBACAndAudit(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	defer mem.Close()

	srv := NewServer(Options{
		Store:          mem,
		JWTSecret:      strings.Repeat("d", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, mem)
	h := srv.Handler()

	// Unused dict.
	rawUnused := []byte("unused-api-dict-bytes-01234567890123456789")
	unusedDict := outputcodec.Dictionary{
		ID:            72001,
		FamilyKey:     "cmd:check_api_del_unused",
		Kind:          outputcodec.DictKindRaw,
		ContentSHA256: outputcodec.SHA256Hex(string(rawUnused)),
		Bytes:         rawUnused,
		SampleCount:   4,
	}
	if err := mem.SaveOutputDictionary(ctx, unusedDict); err != nil {
		t.Fatal(err)
	}

	// Viewer and operator get 403.
	for _, tc := range []struct{ role, tok string }{{"viewer", viewerTok}, {"operator", opTok}} {
		rec := doAPIReq(h, http.MethodDelete, "/api/v1/admin/output-dictionaries/72001", tc.tok, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s DELETE output dict expected 403, got %d %s", tc.role, rec.Code, rec.Body.String())
		}
	}

	// Admin gets 200 and audit log entry is recorded.
	rec := doAPIReq(h, http.MethodDelete, "/api/v1/admin/output-dictionaries/72001", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin DELETE unused dict expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	audits, err := mem.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var sawAudit bool
	for _, a := range audits {
		if a.Action == "DELETE_OUTPUT_DICTIONARY" && strings.Contains(a.Target, "72001") {
			sawAudit = true
			break
		}
	}
	if !sawAudit {
		t.Fatalf("expected DELETE_OUTPUT_DICTIONARY audit log entry, got %+v", audits)
	}

	// Deleting missing dict returns 404.
	if rec := doAPIReq(h, http.MethodDelete, "/api/v1/admin/output-dictionaries/72001", adminTok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing dict expected 404, got %d %s", rec.Code, rec.Body.String())
	}

	// Deleting invalid ID returns 400.
	if rec := doAPIReq(h, http.MethodDelete, "/api/v1/admin/output-dictionaries/notanint", adminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("DELETE invalid dict ID expected 400, got %d %s", rec.Code, rec.Body.String())
	}

	// Deleting in-use dict returns 409.
	fam := outputcodec.FamilyKey(string(domain.ObjectHost), "check_api_del_used", "")
	makeOut := func(i int) string {
		var b strings.Builder
		for line := range 50 {
			fmt.Fprintf(&b, "[OK] host=api-%02d line=%d status=steady_state latency=%d.5ms detail=replicating_wal_segment\n", i, line, line+i)
		}
		return b.String()
	}
	samples := make([][]byte, 20)
	for i := range samples {
		samples[i] = []byte(makeOut(i))
	}
	usedDict, err := outputcodec.TrainDictionary(fam, samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}
	if err := mem.SaveOutputDictionary(ctx, usedDict); err != nil {
		t.Fatal(err)
	}
	if err := mem.OutputCodec().RegisterDictionary(usedDict); err != nil {
		t.Fatal(err)
	}
	if err := mem.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "api-used-host", Realm: "All", State: domain.HostUp, Output: "OK",
		LongOutput: makeOut(1), CheckCommand: "check_api_del_used", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if rec := doAPIReq(h, http.MethodDelete, fmt.Sprintf("/api/v1/admin/output-dictionaries/%d", usedDict.ID), adminTok, nil); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE in-use dict expected 409, got %d %s", rec.Code, rec.Body.String())
	}
}
