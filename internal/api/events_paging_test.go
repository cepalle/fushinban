// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
