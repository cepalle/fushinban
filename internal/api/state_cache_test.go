// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestConfigSnapshot_ParsedObjectsCachedOnce(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"hash": "snap-cache-v1",
		"hosts": []domain.Host{
			{Name: "web-01", SLATarget: 99.9, SLAWindow: "30d", SLAPeriod: "24x7"},
		},
		"services": []domain.Service{
			{HostName: "web-01", Description: "HTTP", SLATarget: 99.95},
		},
		"host_groups": []domain.HostGroup{
			{Name: "web", Members: []string{"web-01"}},
		},
		"service_groups": []domain.ServiceGroup{
			{Name: "frontend", Members: []domain.ServiceKey{{HostName: "web-01", Description: "HTTP"}}},
		},
		"time_periods": []domain.TimePeriod{
			{Name: "24x7", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: {{StartMin: 0, EndMin: 1440}}}},
		},
		"realms": []domain.Realm{
			{Name: "us-east"},
			{Name: "eu-west", Default: true},
		},
		"collector_sources": []domain.CollectorSource{
			{Name: "vcenter-1", SourceType: "vmware"},
		},
		"discovery_rules": []domain.DiscoveryRule{
			{Name: "linux-web", OS: "linux"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	snap, err := newConfigSnapshot("snap-cache-v1", raw)
	if err != nil {
		t.Fatal(err)
	}
	if snap.objects != nil {
		t.Fatal("expected parsedObjects to be lazily populated on first call")
	}

	const goroutines = 8
	results := make([]*parsedConfigObjects, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := range goroutines {
		go func(idx int) {
			defer wg.Done()
			objs, pErr := snap.parsedObjects()
			if pErr != nil {
				t.Errorf("parsedObjects err: %v", pErr)
				return
			}
			results[idx] = objs
		}(i)
	}
	wg.Wait()

	first := results[0]
	if first == nil {
		t.Fatal("expected non-nil parsedConfigObjects")
	}
	for i := 1; i < goroutines; i++ {
		if results[i] != first {
			t.Fatalf("expected identical cached pointer across concurrent callers")
		}
	}
	if len(first.Hosts) != 1 || len(first.Services) != 1 || len(first.HostGroups) != 1 ||
		len(first.ServiceGroups) != 1 || len(first.Realms) != 2 ||
		len(first.CollectorSources) != 1 || len(first.DiscoveryRules) != 1 || first.tpEval == nil {
		t.Fatalf("unexpected parsed objects: %+v", first)
	}
}

func TestHandleConfigObjectSchema_PopulatesRealms(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash": "schema-realms-v1",
			"realms": []domain.Realm{
				{Name: "us-east"},
				{Name: "All", Default: true},
				{Name: "eu-west"},
				{Name: "eu-west"}, // duplicate should be compacted
			},
			"time_periods": []domain.TimePeriod{{Name: "24x7"}},
		},
	}
	srv := NewServer(Options{
		Broker:      broker,
		ConfigFiles: broker,
		Store:       st,
		JWTSecret:   "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/config/object-schema", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("object-schema status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Realms []string `json:"realms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	want := []string{"All", "eu-west", "us-east"}
	if !slices.Equal(resp.Realms, want) {
		t.Fatalf("object-schema realms = %v, want %v", resp.Realms, want)
	}
}

type countingAuthStore struct {
	store.Store
	getUserByIDCalls atomic.Int32
}

func (c *countingAuthStore) GetUserByID(ctx context.Context, id int64) (*store.User, error) {
	c.getUserByIDCalls.Add(1)
	return c.Store.GetUserByID(ctx, id)
}

func TestSavedViews_NoNPlusOnePrincipalResolution(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()
	st := &countingAuthStore{Store: base}

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash": "views-nplus1",
			"contacts": []map[string]any{
				{"name": "bob-c", "contact_groups": []string{"team-web"}},
			},
			"contact_groups": []map[string]any{
				{"name": "team-web", "members": []string{"bob-c"}},
			},
		},
	}

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		AuthStore: st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()

	bob, err := st.CreateUser(ctx, store.User{Username: "bob", Role: "operator", ContactName: "bob-c"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := srv.Auth().IssueToken(bob)
	if err != nil {
		t.Fatal(err)
	}

	// Seed 15 group-shared views so any N+1 contactOf call would fire >= 15 times.
	for i := range 15 {
		if _, err := st.SaveSavedView(ctx, store.SavedView{
			ID:             fmt.Sprintf("view-%02d", i),
			Name:           fmt.Sprintf("Team Portal %d", i),
			Kind:           "portal",
			Owner:          "alice",
			Shared:         true,
			ShareScope:     "groups",
			ShareGroups:    []string{"team-web"},
			ShareAccess:    "view",
			DefaultForTeam: i == 7,
		}); err != nil {
			t.Fatal(err)
		}
	}

	st.getUserByIDCalls.Store(0)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/views", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/views status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listed []store.SavedView
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 15 {
		t.Fatalf("expected 15 visible views, got %d", len(listed))
	}
	if calls := st.getUserByIDCalls.Load(); calls != 1 {
		t.Fatalf("GET /api/v1/views called GetUserByID %d times for 15 views, want 1", calls)
	}

	st.getUserByIDCalls.Store(0)
	dreq := httptest.NewRequest(http.MethodGet, "/api/v1/views/default", nil)
	dreq.Header.Set("Authorization", "Bearer "+tok)
	drec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(drec, dreq)
	if drec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/views/default status=%d body=%s", drec.Code, drec.Body.String())
	}
	if calls := st.getUserByIDCalls.Load(); calls != 1 {
		t.Fatalf("GET /api/v1/views/default called GetUserByID %d times for 15 views, want 1", calls)
	}
}
