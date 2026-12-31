// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

type countingFailStore struct {
	*memory.Store
	listServicesCalls atomic.Int32
	listHostsCalls    atomic.Int32
	failHistory       atomic.Bool
}

func (c *countingFailStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	c.listHostsCalls.Add(1)
	return c.Store.ListHosts(ctx, f)
}

func (c *countingFailStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	c.listServicesCalls.Add(1)
	return c.Store.ListServices(ctx, f)
}

func (c *countingFailStore) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	if c.failHistory.Load() {
		return nil, errors.New("db unavailable")
	}
	return c.Store.ListStateHistory(ctx, f)
}

func (c *countingFailStore) ListStateHistoryKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, string, error) {
	if c.failHistory.Load() {
		return nil, "", errors.New("db unavailable")
	}
	return c.Store.ListStateHistoryKeyset(ctx, f)
}

func TestLot1a_DefectsD7_D8_D9_D10_D14(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()
	st := &countingFailStore{Store: base}

	now := time.Now().UTC().Truncate(time.Second)

	// D7: an open root problem from 3 days ago, buried under 200 recent state changes.
	oldStart := now.Add(-72 * time.Hour)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "legacy-db", Realm: "prod", State: domain.HostDown, LastHardState: domain.HostDown,
		StateType: domain.StateHard, IsProblem: true, BusinessImpact: 5, EffectiveBusinessImpact: 5,
		Output: "3-day outage", ProblemStartedAt: &oldStart, LastCheck: &now,
	})
	for i := range 200 {
		_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "noisy-01", ServiceDesc: "CPU",
			State: "WARNING", StateType: domain.StateSoft, Attempt: 1,
			Output: fmt.Sprintf("spike-%d", i), OccurredAt: now.Add(-time.Duration(i) * time.Second),
		})
	}

	// D9: Pending host must NOT trigger storm; acknowledged critical problem must NOT trigger storm.
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "brand-new-01", Realm: "staging", State: domain.HostPending, LastHardState: domain.HostPending,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "ack-host", Realm: "acked", State: domain.HostDown, LastHardState: domain.HostDown,
		StateType: domain.StateHard, IsProblem: true, Acknowledged: true,
	})

	// D14: Service in SOFT CRITICAL whose LastHardState is OK must evaluate as OK in bp_rule preview!
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "app-01", Realm: "app", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "app-01", Description: "API", Realm: "app",
		State: domain.ServiceCritical, LastHardState: domain.ServiceOK, StateType: domain.StateSoft,
	})

	broker := &stubEnterpriseBroker{}
	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin", DisplayName: "Admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}
	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	// D7 check: old 3-day open problem MUST appear first on page 0 even with limit=20.
	w := doReq(http.MethodGet, "/api/v1/events?limit=20", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("D7 events status=%d body=%s", w.Code, w.Body.String())
	}
	var evResp struct {
		OpenProblemsCount int            `json:"open_problems_count"`
		NextCursor        string         `json:"next_cursor"`
		Events            []ConsoleEvent `json:"events"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &evResp)
	if evResp.OpenProblemsCount < 2 {
		t.Fatalf("D7 expected >=2 open problems, got %d", evResp.OpenProblemsCount)
	}
	foundOld := false
	for _, ev := range evResp.Events[:evResp.OpenProblemsCount] {
		if ev.HostName == "legacy-db" && ev.Kind == "problem" {
			foundOld = true
		}
	}
	if !foundOld {
		t.Fatalf("D7 3-day open problem legacy-db was dropped or not pinned first: %+v", evResp.Events[:min(5, len(evResp.Events))])
	}
	if evResp.NextCursor == "" {
		t.Fatal("D7 expected non-empty next_cursor for paginated history")
	}

	// D8 check: DB error MUST return 500, never an empty 200 OK!
	st.failHistory.Store(true)
	w = doReq(http.MethodGet, "/api/v1/events?kind=state_change", nil)
	st.failHistory.Store(false)
	if w.Code < 500 {
		t.Fatalf("D8 expected 5xx when DB fails, got %d body=%s", w.Code, w.Body.String())
	}

	// D9 & D10 check: Weather separates pending & handled problems, and caches across calls.
	st.listServicesCalls.Store(0)
	w1 := doReq(http.MethodGet, "/api/v1/weather?group_by=realm", nil)
	w2 := doReq(http.MethodGet, "/api/v1/weather?group_by=realm", nil)
	if w1.Code != http.StatusOK || w2.Code != http.StatusOK {
		t.Fatalf("D9/D10 weather failed: %d / %d", w1.Code, w2.Code)
	}
	if calls := st.listServicesCalls.Load(); calls != 1 {
		t.Fatalf("D10 expected 1 ListServices call across 2 cached weather requests, got %d", calls)
	}
	var weatherResp struct {
		Tiles []WeatherTile `json:"tiles"`
	}
	_ = json.Unmarshal(w1.Body.Bytes(), &weatherResp)
	byKey := make(map[string]WeatherTile)
	for _, tile := range weatherResp.Tiles {
		byKey[tile.Key] = tile
	}
	if byKey["staging"].Weather != "pending" || byKey["staging"].HostsPending != 1 || byKey["staging"].HostsDown != 0 {
		t.Fatalf("D9 pending host misclassified: %+v", byKey["staging"])
	}
	if byKey["acked"].Weather == "storm" || byKey["acked"].HandledProblems != 1 {
		t.Fatalf("D9 acknowledged problem triggered storm: %+v", byKey["acked"])
	}
	if byKey["prod"].Weather != "storm" || byKey["prod"].UnhandledCritical != 1 {
		t.Fatalf("D9 unhandled DOWN host should trigger storm: %+v", byKey["prod"])
	}

	// D14 check: BP rule preview must use HARD state (OK), not SOFT state (CRITICAL)!
	w = doReq(http.MethodPost, "/api/v1/bp-rules/preview", map[string]any{
		"host_name": "biz", "service_description": "App", "expression": "app-01,API",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("D14 bp-rule preview status=%d body=%s", w.Code, w.Body.String())
	}
	var bpResp struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &bpResp)
	if bpResp.State != "OK" {
		t.Fatalf("D14 expected OK (LastHardState for SOFT CRITICAL service), got %q", bpResp.State)
	}
}
