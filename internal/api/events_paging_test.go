// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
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
