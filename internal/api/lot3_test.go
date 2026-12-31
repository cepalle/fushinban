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

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestLot3_GroupScopedPortalsAndBatchPerfdata(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	_ = st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{HostName: "web-01", ServiceDesc: "HTTP", Metric: "time", Value: 0.12, UOM: "s", Time: now.Add(-10 * time.Minute)},
		{HostName: "web-01", ServiceDesc: "HTTP", Metric: "time", Value: 0.15, UOM: "s", Time: now.Add(-5 * time.Minute)},
		{HostName: "web-02", ServiceDesc: "HTTP", Metric: "time", Value: 0.22, UOM: "s", Time: now.Add(-5 * time.Minute)},
		{HostName: "db-01", ServiceDesc: "PG", Metric: "conn", Value: 40, Time: now.Add(-5 * time.Minute)},
	})

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash": "lot3",
			"contacts": []map[string]any{
				{"name": "alice-c", "contact_groups": []string{"team-web"}},
				{"name": "bob-c", "contact_groups": []string{"team-web"}},
				{"name": "charlie-c", "contact_groups": []string{"team-db"}},
			},
			"contact_groups": []map[string]any{
				{"name": "team-web", "members": []string{"alice-c", "bob-c"}},
				{"name": "team-db", "members": []string{"charlie-c"}},
			},
			"hosts": []map[string]any{
				{"name": "web-01", "contact_groups": []string{"team-web"}},
				{"name": "web-02", "contact_groups": []string{"team-web"}},
				{"name": "db-01", "contact_groups": []string{"team-db"}},
			},
			"services": []map[string]any{
				{"host_name": "web-01", "description": "HTTP", "contact_groups": []string{"team-web"}},
				{"host_name": "web-02", "description": "HTTP", "contact_groups": []string{"team-web"}},
				{"host_name": "db-01", "description": "PG", "contact_groups": []string{"team-db"}},
			},
		},
	}

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()

	alice, _ := st.CreateUser(ctx, store.User{Username: "alice", Role: "operator", ContactName: "alice-c", DisplayName: "Alice"})
	bob, _ := st.CreateUser(ctx, store.User{Username: "bob", Role: "operator", ContactName: "bob-c", DisplayName: "Bob"})
	charlie, _ := st.CreateUser(ctx, store.User{Username: "charlie", Role: "operator", ContactName: "charlie-c", DisplayName: "Charlie"})

	aliceTok, _, _ := srv.Auth().IssueToken(alice)
	bobTok, _, _ := srv.Auth().IssueToken(bob)
	charlieTok, _, _ := srv.Auth().IssueToken(charlie)

	doReq := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Alice creates a group-shared editable portal marked default for team-web.
	w := doReq(http.MethodPost, "/api/v1/views", aliceTok, map[string]any{
		"name":             "Web SRE Wall",
		"kind":             "portal",
		"team":             "web",
		"share_scope":      "groups",
		"share_groups":     []string{"team-web"},
		"share_access":     "edit",
		"default_for_team": true,
		"layout":           map[string]any{"widgets": []map[string]any{{"id": "w1", "type": "counters"}}},
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create group portal status=%d body=%s", w.Code, w.Body.String())
	}
	var created store.SavedView
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	// 2. Bob (same group team-web) sees it, resolves it as default, and CAN edit layout (share_access=edit),
	//    but CANNOT change sharing settings or delete it.
	w = doReq(http.MethodGet, "/api/v1/views", bobTok, nil)
	var bobViews []store.SavedView
	_ = json.Unmarshal(w.Body.Bytes(), &bobViews)
	if len(bobViews) != 1 || bobViews[0].ID != created.ID {
		t.Fatalf("expected bob in team-web to see portal, got %+v", bobViews)
	}
	w = doReq(http.MethodGet, "/api/v1/views/default", bobTok, nil)
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(created.ID)) {
		t.Fatalf("expected bob default view to resolve %s, got %d %s", created.ID, w.Code, w.Body.String())
	}
	w = doReq(http.MethodPut, "/api/v1/views/"+created.ID, bobTok, map[string]any{
		"layout": map[string]any{"widgets": []map[string]any{{"id": "w1", "type": "weather"}}},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expected bob (edit access) to update layout, got %d %s", w.Code, w.Body.String())
	}
	w = doReq(http.MethodPut, "/api/v1/views/"+created.ID, bobTok, map[string]any{
		"share_scope": "all",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-owner tries to escalate share_scope, got %d", w.Code)
	}

	// 3. Charlie (team-db) does NOT see team-web's group portal and gets 403 on direct GET.
	w = doReq(http.MethodGet, "/api/v1/views", charlieTok, nil)
	var charlieViews []store.SavedView
	_ = json.Unmarshal(w.Body.Bytes(), &charlieViews)
	if len(charlieViews) != 0 {
		t.Fatalf("expected charlie (team-db) to see 0 views, got %+v", charlieViews)
	}
	w = doReq(http.MethodGet, "/api/v1/views/"+created.ID, charlieTok, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for charlie reading team-web portal, got %d", w.Code)
	}

	// 4. Multi-object perfdata batch: Bob queries web-01 & web-02 in one call (200),
	//    but including db-01 (outside team-web scope) returns 403!
	w = doReq(http.MethodPost, "/api/v1/perfdata/batch", bobTok, map[string]any{
		"from": "1h",
		"targets": []map[string]any{
			{"host": "web-01", "service": "HTTP", "metric": "time"},
			{"host": "web-02", "service": "HTTP", "metric": "time"},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("perfdata batch status=%d body=%s", w.Code, w.Body.String())
	}
	var batch struct {
		Series []perfdataBatchSeries `json:"series"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &batch)
	if len(batch.Series) != 2 || len(batch.Series[0].Points) != 2 || len(batch.Series[1].Points) != 1 {
		t.Fatalf("unexpected batch perfdata response: %+v", batch)
	}

	w = doReq(http.MethodPost, "/api/v1/perfdata/batch", bobTok, map[string]any{
		"from": "1h",
		"targets": []map[string]any{
			{"host": "web-01", "service": "HTTP"},
			{"host": "db-01", "service": "PG"},
		},
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope target in batch perfdata, got %d", w.Code)
	}
}
