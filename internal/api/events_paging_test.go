// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// Every event of both histories appears once, in order, whatever the size of the pages.
func TestEventConsole_PagesLoseNothing(t *testing.T) {
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	// Many changes at the same time, and notifications that are mostly older.
	for i := range 30 {
		if err := st.AppendStateHistory(t.Context(), domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: "h", State: "DOWN", OccurredAt: now.Add(-time.Duration(i/7) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 20 {
		if err := st.AppendNotification(t.Context(), store.NotificationLogEntry{
			ObjectType: domain.ObjectHost, HostName: "h", State: "DOWN", OccurredAt: now.Add(-time.Duration(3+i/3) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	srv := NewServer(Options{Broker: &stubEnterpriseBroker{}, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
	defer srv.Close()
	admin, err := st.CreateUser(t.Context(), store.User{Username: "admin", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := srv.Auth().IssueToken(admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1, 4, 7, 50} {
		seen := make(map[string]bool)
		last := now.Add(time.Hour)
		cursor := ""
		for page := 0; ; page++ {
			if page > 60 {
				t.Fatalf("limit %d: the pages never end", limit)
			}
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/events?limit=%d&cursor=%s", limit, cursor), nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			var got struct {
				NextCursor string         `json:"next_cursor"`
				Events     []ConsoleEvent `json:"events"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
				t.Fatalf("status %d: %v", w.Code, err)
			}
			for _, ev := range got.Events {
				if seen[ev.ID] {
					t.Fatalf("limit %d: %s appears twice", limit, ev.ID)
				}
				if ev.OccurredAt.After(last) {
					t.Fatalf("limit %d: %s is out of order", limit, ev.ID)
				}
				seen[ev.ID], last = true, ev.OccurredAt
			}
			if cursor = got.NextCursor; cursor == "" {
				break
			}
		}
		if len(seen) != 50 {
			t.Errorf("limit %d: %d events, want 50", limit, len(seen))
		}
	}
}

func TestEventConsole_TimeRangeValidationAndRelativeFrom(t *testing.T) {
	st := memory.New()
	defer st.Close()
	fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	srv := NewServer(Options{Broker: &stubEnterpriseBroker{}, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
	srv.nowFunc = func() time.Time { return fixedNow }
	defer srv.Close()

	admin, err := st.CreateUser(t.Context(), store.User{Username: "admin", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := srv.Auth().IssueToken(admin)
	if err != nil {
		t.Fatal(err)
	}

	// to < from must return 400 invalid_time_range.
	reqBad := httptest.NewRequest(http.MethodGet, "/api/v1/events?from=2026-06-15T11:00:00Z&to=2026-06-15T10:00:00Z", nil)
	reqBad.Header.Set("Authorization", "Bearer "+token)
	wBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for to < from, got %d: %s", wBad.Code, wBad.Body.String())
	}

	// Relative 'from' is anchored to 'to' (so from=1h&to=2h queries [now-3h, now-2h] without failing to < from).
	reqRel := httptest.NewRequest(http.MethodGet, "/api/v1/events?from=1h&to=2h", nil)
	reqRel.Header.Set("Authorization", "Bearer "+token)
	wRel := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wRel, reqRel)
	if wRel.Code != http.StatusOK {
		t.Fatalf("expected 200 for from=1h&to=2h (from relative to to), got %d: %s", wRel.Code, wRel.Body.String())
	}

	// Time range `from=1h` filters historical state changes & notifications server-side
	// while ALWAYS keeping active open root problems even when they started long before `from`.
	oldProblemStart := fixedNow.Add(-48 * time.Hour)
	if err := st.SyncSchedulerState(t.Context(), "scheduler-1", nil, []domain.ServiceStatus{
		{
			HostName: "db-01", Description: "Replication", State: domain.ServiceCritical,
			StateType: domain.StateHard, IsProblem: true, EffectiveBusinessImpact: 5,
			Output: "CRITICAL - lag 48h", ProblemStartedAt: &oldProblemStart,
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, h := range []domain.StateHistoryEntry{
		{ObjectType: domain.ObjectHost, HostName: "web-recent", State: "DOWN", OccurredAt: fixedNow.Add(-20 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "web-old", State: "DOWN", OccurredAt: fixedNow.Add(-5 * time.Hour)},
	} {
		if err := st.AppendStateHistory(t.Context(), h); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AppendNotification(t.Context(), store.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "web-old", State: "DOWN",
		NotificationType: "PROBLEM", ContactName: "oncall", OccurredAt: fixedNow.Add(-5 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	reqWindow := httptest.NewRequest(http.MethodGet, "/api/v1/events?from=1h", nil)
	reqWindow.Header.Set("Authorization", "Bearer "+token)
	wWindow := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wWindow, reqWindow)
	if wWindow.Code != http.StatusOK {
		t.Fatalf("expected 200 for from=1h, got %d: %s", wWindow.Code, wWindow.Body.String())
	}
	var got struct {
		OpenProblemsCount int            `json:"open_problems_count"`
		Events            []ConsoleEvent `json:"events"`
	}
	if err := json.Unmarshal(wWindow.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal from=1h response: %v", err)
	}
	if got.OpenProblemsCount != 1 {
		t.Fatalf("expected open_problems_count=1, got %d", got.OpenProblemsCount)
	}
	var gotIDs []string
	for _, ev := range got.Events {
		gotIDs = append(gotIDs, ev.Kind+":"+ev.HostName)
	}
	wantIDs := []string{"problem:db-01", "state_change:web-recent"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("from=1h returned %v, want %v (open problem must never be hidden, old history must be filtered)", gotIDs, wantIDs)
	}
}

// The whole state is searched and counted, however many problems matter more.
func TestEventConsole_FindsProblemsBeyondAFullPage(t *testing.T) {
	st := memory.New()
	defer st.Close()
	const noise = store.MaxProblemPage + 20
	services := []domain.ServiceStatus{
		{HostName: "app", Description: "last", State: domain.ServiceUnknown, IsProblem: true, Realm: "Pacific", Output: "needle password=TopSecretDB"},
	}
	for i := range noise {
		services = append(services, domain.ServiceStatus{
			HostName: "app", Description: fmt.Sprintf("noise %d", i), State: domain.ServiceCritical,
			IsProblem: true, EffectiveBusinessImpact: 5, Acknowledged: true,
		})
	}
	if err := st.SyncSchedulerState(t.Context(), "scheduler-1", nil, services); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Options{Broker: &stubEnterpriseBroker{}, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
	defer srv.Close()

	for _, role := range []string{"admin", "viewer"} {
		user, err := st.CreateUser(t.Context(), store.User{Username: role, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := srv.Auth().IssueToken(user)
		if err != nil {
			t.Fatal(err)
		}
		secret := 1
		if role == "viewer" {
			secret = 0
		}
		for query, want := range map[string]int{
			"":                 noise + 1,
			"q=needle":         1,
			"q=pacific":        1,
			"q=unknown":        1,
			"q=TopSecretDB":    secret,
			"state=unknown":    1,
			"unhandled=true":   1,
			"state=WARNING":    0,
			"q=needle&state=x": 0,
		} {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/events?kind=problem&"+query, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			var got struct {
				Count  int            `json:"open_problems_count"`
				Events []ConsoleEvent `json:"events"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
				t.Fatalf("status %d: %v", w.Code, err)
			}
			if got.Count != want || len(got.Events) != min(want, store.MaxProblemPage) {
				t.Errorf("%s, %q: %d problems, %d shown; want %d", role, query, got.Count, len(got.Events), want)
			}
		}
	}
}

// A place keeps its own problems and its own past, whatever the history knows about groups.
func TestEventConsole_KeepsToAPlace(t *testing.T) {
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC()
	hosts := []domain.HostStatus{
		{Name: "web-1", Realm: "Paris", HostGroups: []string{"web"}, State: domain.HostDown, IsProblem: true, EffectiveBusinessImpact: 4},
		{Name: "db-1", Realm: "Lyon", HostGroups: []string{"db"}, EffectiveBusinessImpact: 2},
	}
	services := []domain.ServiceStatus{
		{HostName: "web-1", Description: "HTTP", Realm: "Paris", State: domain.ServiceOK, EffectiveBusinessImpact: 2},
		{HostName: "db-1", Description: "SQL", Realm: "Lyon", ServiceGroups: []string{"data"}, State: domain.ServiceCritical, IsProblem: true, EffectiveBusinessImpact: 2},
	}
	if err := st.SyncSchedulerState(t.Context(), "scheduler-1", hosts, services); err != nil {
		t.Fatal(err)
	}
	for _, e := range []domain.StateHistoryEntry{
		{ObjectType: domain.ObjectHost, HostName: "web-1", State: "DOWN", OccurredAt: now.Add(-time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "OK", OccurredAt: now.Add(-2 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "db-1", State: "UP", OccurredAt: now.Add(-3 * time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "SQL", State: "CRITICAL", OccurredAt: now.Add(-4 * time.Minute)},
	} {
		if err := st.AppendStateHistory(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	srv := NewServer(Options{Broker: &stubEnterpriseBroker{}, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
	defer srv.Close()
	user, err := st.CreateUser(t.Context(), store.User{Username: "admin", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := srv.Auth().IssueToken(user)
	if err != nil {
		t.Fatal(err)
	}

	for query, want := range map[string][]string{
		"":                             {"problem web-1/", "problem db-1/SQL", "state_change web-1/", "state_change web-1/HTTP", "state_change db-1/", "state_change db-1/SQL"},
		"realm=paris":                  {"problem web-1/", "state_change web-1/", "state_change web-1/HTTP"},
		"hostgroup=db":                 {"problem db-1/SQL", "state_change db-1/", "state_change db-1/SQL"},
		"servicegroup=data":            {"problem db-1/SQL", "state_change db-1/SQL"},
		"check=HTTP":                   {"state_change web-1/HTTP"},
		"host=web-1":                   {"problem web-1/", "state_change web-1/", "state_change web-1/HTTP"},
		"business_impact=4":            {"problem web-1/", "state_change web-1/"},
		"hostgroup=web&realm=Lyon":     {},
		"realm=Lyon&kind=problem":      {"problem db-1/SQL"},
		"realm=Lyon&kind=state_change": {"state_change db-1/", "state_change db-1/SQL"},
	} {
		rec := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/events?"+query, token, nil)
		var body struct {
			Count  int            `json:"open_problems_count"`
			Events []ConsoleEvent `json:"events"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%q: status %d: %v", query, rec.Code, err)
		}
		got, problems := []string{}, 0
		for _, e := range body.Events {
			got = append(got, e.Kind+" "+e.HostName+"/"+e.ServiceDesc)
			if e.Kind == "problem" {
				problems++
			}
		}
		if !slices.Equal(got, want) || body.Count != problems {
			t.Errorf("%q: got %q (%d problems), want %q", query, got, body.Count, want)
		}
	}
}
