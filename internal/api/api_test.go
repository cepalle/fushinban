// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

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

	// Login as admin.
	doReq := func(method, path, token string, body any) *httptest.ResponseRecorder {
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

	// Unauthenticated blocked.
	if rec := doReq("GET", "/api/v1/overview", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	rec := doReq("POST", "/api/v1/auth/login", "", map[string]string{"username": "admin", "password": "secret123"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &loginResp)
	adminTok := loginResp.Token

	// Create viewer user.
	rec = doReq("POST", "/api/v1/users", adminTok, map[string]string{
		"username": "viewer1", "password": "viewerpass", "role": "viewer", "display_name": "Viewer",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create viewer failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq("POST", "/api/v1/auth/login", "", map[string]string{"username": "viewer1", "password": "viewerpass"})
	_ = json.Unmarshal(rec.Body.Bytes(), &loginResp)
	viewerTok := loginResp.Token

	// Viewer can read overview, cannot run commands or reload.
	if rec := doReq("GET", "/api/v1/overview", viewerTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("viewer overview failed: %d", rec.Code)
	}
	if rec := doReq("POST", "/api/v1/commands/acknowledge", viewerTok, map[string]any{"host_name": "payment-gw-01", "comment": "nope"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected viewer blocked with 403 on command, got %d", rec.Code)
	}
	if rec := doReq("POST", "/api/v1/config/reload", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected viewer blocked with 403 on reload, got %d", rec.Code)
	}

	// Livestatus query.
	lsQ := "GET hosts\nColumns: name state effective_business_impact\nFilter: is_problem = 1\n"
	rec = doReq("POST", "/api/v1/livestatus", viewerTok, map[string]string{"query": lsQ})
	if rec.Code != http.StatusOK {
		t.Fatalf("livestatus failed: %d %s", rec.Code, rec.Body.String())
	}
	var lsOut lsResult
	_ = json.Unmarshal(rec.Body.Bytes(), &lsOut)
	if lsOut.Count != 1 || lsOut.Rows[0][0] != "payment-gw-01" {
		t.Fatalf("unexpected livestatus result: %+v", lsOut)
	}

	// Livestatus Stats query.
	rec = doReq("POST", "/api/v1/livestatus", viewerTok, map[string]string{
		"query": "GET services\nStats: state = 2\n",
	})
	_ = json.Unmarshal(rec.Body.Bytes(), &lsOut)
	if lsOut.Count != 1 || lsOut.Rows[0][0].(float64) != 1 {
		t.Fatalf("unexpected livestatus stats result: %+v", lsOut)
	}

	// Config validator sandbox.
	rec = doReq("POST", "/api/v1/config/validate", viewerTok, map[string]string{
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
