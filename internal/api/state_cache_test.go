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

type blockingSnapshotStore struct {
	*memory.Store
	callNum  atomic.Int32
	blockOn  int32
	entered  chan struct{}
	release  chan struct{}
	delayPer time.Duration
}

func (b *blockingSnapshotStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	if f.StatesOnly {
		n := b.callNum.Add(1)
		if b.delayPer > 0 {
			time.Sleep(b.delayPer)
		}
		if n == b.blockOn {
			close(b.entered)
			select {
			case <-b.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return b.Store.ListHosts(ctx, f)
}

func TestStateSnapshotCache_ForgetPreventsStaleInFlightOverwriteAndStampsCompletion(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	defer mem.Close()

	st := &blockingSnapshotStore{
		Store:    mem,
		blockOn:  2, // block the background SWR reload
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
		delayPer: 15 * time.Millisecond,
	}
	if err := mem.SyncSchedulerState(ctx, "s1", []domain.HostStatus{{Name: "web-1", State: domain.HostDown, IsProblem: true, Acknowledged: false}}, nil); err != nil {
		t.Fatal(err)
	}

	cache := stateSnapshotCache{ttl: time.Minute}
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	first, err := cache.load(ctx, st, t0)
	if err != nil {
		t.Fatal(err)
	}
	// fetchedAt must be stamped at load completion (>= t0 + 10ms because delayPer is 15ms).
	if gotDelta := first.fetchedAt.Sub(t0); gotDelta < 10*time.Millisecond {
		t.Fatalf("fetchedAt delta = %v, want >= 10ms (stamped at load completion)", gotDelta)
	}

	// Trigger background SWR refresh (age > ttl && age < 2*ttl). It will block inside ListHosts (call #2).
	tSWR := first.fetchedAt.Add(time.Minute + time.Second)
	swrSnap, err := cache.load(ctx, st, tSWR)
	if err != nil {
		t.Fatal(err)
	}
	if swrSnap != first {
		t.Fatal("expected SWR to immediately return previous snapshot while refreshing")
	}
	<-st.entered

	// Mutate store (command took effect) and call forget() while the pre-forget SWR reload is still in flight.
	if err := mem.SyncSchedulerState(ctx, "s1", []domain.HostStatus{{Name: "web-1", State: domain.HostDown, IsProblem: true, Acknowledged: true}}, nil); err != nil {
		t.Fatal(err)
	}
	tCmd := tSWR.Add(time.Second)
	cache.forget(tCmd)

	// Post-forget caller must NOT coalesce onto the blocked pre-forget singleflight (c.sf.Forget("snapshot")).
	fresh, err := cache.load(ctx, st, tCmd.Add(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.hosts) != 1 || !fresh.hosts[0].Acknowledged {
		t.Fatalf("post-forget caller received stale state: %+v", fresh.hosts)
	}

	// Unblock the older pre-forget SWR reload and wait for it to finish.
	close(st.release)
	for deadline := time.Now().Add(5 * time.Second); cache.refreshing.Load() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}

	// Cache must still hold the fresh post-forget snapshot (gen prevented stale overwrite).
	cache.mu.RLock()
	cur := cache.cur
	cache.mu.RUnlock()
	if cur != fresh {
		t.Fatalf("in-flight pre-forget SWR reload overwrote post-forget cache entry")
	}
}

type scopedReadCounterStore struct {
	*memory.Store
	uncachedHostReads  atomic.Int32
	uncachedSvcReads   atomic.Int32
	snapshotHostReads  atomic.Int32
	overviewCalls      atomic.Int32
	daemonCalls        atomic.Int32
	filteredDTCalls    atomic.Int32
	filteredCmtCalls   atomic.Int32
	filteredAckCalls   atomic.Int32
	unfilteredOpsCalls atomic.Int32
}

func (c *scopedReadCounterStore) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	c.overviewCalls.Add(1)
	return c.Store.GetOverview(ctx)
}

func (c *scopedReadCounterStore) ListDaemons(ctx context.Context) ([]domain.DaemonInfo, error) {
	c.daemonCalls.Add(1)
	return c.Store.ListDaemons(ctx)
}

func (c *scopedReadCounterStore) ListDowntimes(ctx context.Context, h, s string, active bool) ([]domain.Downtime, error) {
	c.unfilteredOpsCalls.Add(1)
	return c.Store.ListDowntimes(ctx, h, s, active)
}

func (c *scopedReadCounterStore) ListDowntimesFiltered(ctx context.Context, f store.DowntimeFilter) ([]domain.Downtime, error) {
	if f.AllowedHosts != nil || f.AllowedServices != nil {
		c.filteredDTCalls.Add(1)
	}
	return c.Store.ListDowntimesFiltered(ctx, f)
}

func (c *scopedReadCounterStore) ListComments(ctx context.Context, h, s string) ([]domain.Comment, error) {
	c.unfilteredOpsCalls.Add(1)
	return c.Store.ListComments(ctx, h, s)
}

func (c *scopedReadCounterStore) ListCommentsFiltered(ctx context.Context, f store.CommentFilter) ([]domain.Comment, error) {
	if f.AllowedHosts != nil || f.AllowedServices != nil {
		c.filteredCmtCalls.Add(1)
	}
	return c.Store.ListCommentsFiltered(ctx, f)
}

func (c *scopedReadCounterStore) ListAcknowledgements(ctx context.Context, h, s string, active bool) ([]domain.Acknowledgement, error) {
	c.unfilteredOpsCalls.Add(1)
	return c.Store.ListAcknowledgements(ctx, h, s, active)
}

func (c *scopedReadCounterStore) ListAcknowledgementsFiltered(ctx context.Context, f store.AckFilter) ([]domain.Acknowledgement, error) {
	if f.AllowedHosts != nil || f.AllowedServices != nil {
		c.filteredAckCalls.Add(1)
	}
	return c.Store.ListAcknowledgementsFiltered(ctx, f)
}

func (c *scopedReadCounterStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	if f.StatesOnly {
		c.snapshotHostReads.Add(1)
	} else {
		c.uncachedHostReads.Add(1)
	}
	return c.Store.ListHosts(ctx, f)
}

func (c *scopedReadCounterStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	if !f.StatesOnly {
		c.uncachedSvcReads.Add(1)
	}
	return c.Store.ListServices(ctx, f)
}

func TestScopedOverviewAndImpactGraph_UseStateCache(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	defer mem.Close()
	st := &scopedReadCounterStore{Store: mem}
	br := newContactScopeBroker()
	srv := NewServer(Options{
		Broker:    br,
		Store:     st,
		JWTSecret: "test-secret-for-scoped-cache-32bytes!",
	})
	defer srv.Close()

	now := time.Now().UTC()
	_ = mem.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-a", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, UpdatedAt: now,
	})
	_ = mem.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-b", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, UpdatedAt: now,
	})
	_ = mem.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-a", Description: "HTTP", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, UpdatedAt: now,
	})
	_ = mem.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-b", Description: "DB", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, UpdatedAt: now,
	})
	_ = mem.UpsertDaemon(ctx, domain.DaemonInfo{Name: "broker-1", Role: domain.RoleBroker, Active: true, Healthy: true, LastHeartbeat: now})
	_ = mem.UpsertDaemon(ctx, domain.DaemonInfo{Name: "poller-1", Role: domain.RolePoller, Active: true, Healthy: false, LastHeartbeat: now})

	alice, err := mem.CreateUser(ctx, store.User{Username: "alice_v", Role: "viewer", ContactName: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := srv.issueSessionToken(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}

	for range 3 {
		recOv := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/overview", tok, nil)
		if recOv.Code != http.StatusOK {
			t.Fatalf("overview status=%d body=%s", recOv.Code, recOv.Body.String())
		}
		var ov store.OverviewStats
		if err := json.Unmarshal(recOv.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		if ov.TotalHosts != 1 || ov.TotalServices != 1 || ov.RootProblems != 2 {
			t.Fatalf("unexpected scoped overview: %+v", ov)
		}
		if ov.DaemonsTotal != 2 || ov.DaemonsHealthy != 1 || ov.StorageBackend != "In-Memory" {
			t.Fatalf("unexpected scoped overview daemon/backend summary: total=%d healthy=%d backend=%q",
				ov.DaemonsTotal, ov.DaemonsHealthy, ov.StorageBackend)
		}

		recIG := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/impact-graph", tok, nil)
		if recIG.Code != http.StatusOK {
			t.Fatalf("impact-graph status=%d body=%s", recIG.Code, recIG.Body.String())
		}

		recLS := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/livestatus", tok, map[string]string{
			"query": "GET services\nStats: state = 2\n",
		})
		if recLS.Code != http.StatusOK {
			t.Fatalf("livestatus status=%d body=%s", recLS.Code, recLS.Body.String())
		}
		var lsOut lsResult
		if err := json.Unmarshal(recLS.Body.Bytes(), &lsOut); err != nil {
			t.Fatal(err)
		}
		if lsOut.Count != 1 || lsOut.Rows[0][0].(float64) != 1 {
			t.Fatalf("unexpected scoped livestatus stats result: %+v", lsOut)
		}
	}

	if got := st.snapshotHostReads.Load(); got != 1 {
		t.Errorf("expected 1 cached stateSnapshotCache load across 9 scoped calls, got %d", got)
	}
	if got := st.uncachedHostReads.Load(); got != 0 {
		t.Errorf("expected 0 uncached ListHosts calls, got %d", got)
	}
	if got := st.uncachedSvcReads.Load(); got != 0 {
		t.Errorf("expected 0 uncached ListServices calls, got %d", got)
	}
	if got := st.overviewCalls.Load(); got != 0 {
		t.Errorf("expected 0 full-fleet GetOverview calls for contact-scoped overview, got %d", got)
	}
	if got := st.daemonCalls.Load(); got != 1 {
		t.Errorf("expected 1 cached ListDaemons call across 3 scoped overview requests, got %d", got)
	}

	// Verify /api/v1/downtimes, /comments, /acknowledgements push contact scope into Filtered store methods.
	for _, ep := range []string{"/api/v1/downtimes", "/api/v1/comments", "/api/v1/acknowledgements"} {
		rec := doAuthedJSON(t, srv, http.MethodGet, ep, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", ep, rec.Code, rec.Body.String())
		}
	}
	if st.filteredDTCalls.Load() != 1 || st.filteredCmtCalls.Load() != 1 || st.filteredAckCalls.Load() != 1 {
		t.Errorf("expected scoped filtered ops pushdown (1 each), got dt=%d cmt=%d ack=%d",
			st.filteredDTCalls.Load(), st.filteredCmtCalls.Load(), st.filteredAckCalls.Load())
	}
	if st.unfilteredOpsCalls.Load() != 0 {
		t.Errorf("expected 0 unfiltered ops list calls, got %d", st.unfilteredOpsCalls.Load())
	}
}
