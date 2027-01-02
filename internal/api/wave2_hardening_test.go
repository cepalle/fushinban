// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/packs"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// --- H19: Impact Graph Batch Fetching (No N+1) & Singleflight ---

type impactBatchSpyStore struct {
	*memory.Store
	getHostCalls           atomic.Int32
	getServiceCalls        atomic.Int32
	getHostsByNamesCalls   atomic.Int32
	getServicesByKeysCalls atomic.Int32
	listSubgraphCalls      atomic.Int32

	mu           sync.Mutex
	hostsOmit    []bool
	servicesOmit []bool

	blockSubgraph bool
	started       chan struct{}
	release       chan struct{}
	startOnce     sync.Once
}

func (s *impactBatchSpyStore) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	s.getHostCalls.Add(1)
	return s.Store.GetHost(ctx, name)
}

func (s *impactBatchSpyStore) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	s.getServiceCalls.Add(1)
	return s.Store.GetService(ctx, hostName, desc)
}

func (s *impactBatchSpyStore) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	s.getHostsByNamesCalls.Add(1)
	s.mu.Lock()
	s.hostsOmit = append(s.hostsOmit, omitLongOutput)
	s.mu.Unlock()
	return s.Store.GetHostsByNames(ctx, names, omitLongOutput)
}

func (s *impactBatchSpyStore) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	s.getServicesByKeysCalls.Add(1)
	s.mu.Lock()
	s.servicesOmit = append(s.servicesOmit, omitLongOutput)
	s.mu.Unlock()
	return s.Store.GetServicesByKeys(ctx, keys, omitLongOutput)
}

func (s *impactBatchSpyStore) ListImpactSubgraph(ctx context.Context, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	s.listSubgraphCalls.Add(1)
	if s.blockSubgraph {
		s.startOnce.Do(func() { close(s.started) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	return s.Store.ListImpactSubgraph(ctx, root, maxNodes)
}

func TestWave2_H19_ImpactGraphBatchExpansionAndSingleflight(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	now := time.Now().UTC()

	for i := 1; i <= 6; i++ {
		_ = mem.UpsertHostStatus(ctx, domain.HostStatus{
			Name: fmt.Sprintf("node-%02d", i), State: domain.HostDown, IsProblem: i == 1, UpdatedAt: now,
			LongOutput: strings.Repeat("L", 512),
		})
	}
	for i := 2; i <= 5; i++ {
		_ = mem.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: fmt.Sprintf("node-%02d", i), Description: "HTTP", State: domain.ServiceCritical, UpdatedAt: now,
			LongOutput: strings.Repeat("S", 512),
		})
	}

	edges := []graph.Edge{
		{From: graph.HostNode("node-01"), To: graph.HostNode("node-02"), Kind: domain.EdgeKind("host_dependency")},
		{From: graph.HostNode("node-02"), To: graph.HostNode("node-03"), Kind: domain.EdgeKind("host_dependency")},
		{From: graph.HostNode("node-03"), To: graph.HostNode("node-04"), Kind: domain.EdgeKind("host_dependency")},
		{From: graph.HostNode("node-04"), To: graph.HostNode("node-05"), Kind: domain.EdgeKind("host_dependency")},
		{From: graph.HostNode("node-05"), To: graph.HostNode("node-06"), Kind: domain.EdgeKind("host_dependency")},
		{From: graph.HostNode("node-02"), To: graph.ServiceNode("node-02", "HTTP"), Kind: domain.EdgeKind("host_service")},
		{From: graph.HostNode("node-03"), To: graph.ServiceNode("node-03", "HTTP"), Kind: domain.EdgeKind("host_service")},
		{From: graph.HostNode("node-04"), To: graph.ServiceNode("node-04", "HTTP"), Kind: domain.EdgeKind("host_service")},
	}

	spy := &impactBatchSpyStore{Store: mem}
	brk := &stubBroker{edges: edges}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          spy,
		JWTSecret:      strings.Repeat("h", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, _, viewerTok := seedTestUsers(t, srv, mem)
	h := srv.Handler()

	// 1. Rooted edge expansion uses batch GetHostsByNames + GetServicesByKeys (omitLongOutput=true) and 0 N+1 calls!
	rec := doAPIReq(h, http.MethodGet, "/api/v1/impact-graph?root=node-01&radius=3", viewerTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("impact-graph failed: %d %s", rec.Code, rec.Body.String())
	}
	var igResp struct {
		Nodes []impactNodeDTO `json:"nodes"`
		Edges []impactEdgeDTO `json:"edges"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &igResp); err != nil {
		t.Fatal(err)
	}
	// Radius 3 from node-01: hosts node-01..04 (4) + services node-02/HTTP, node-03/HTTP (2) = 6 nodes.
	if len(igResp.Nodes) != 6 {
		t.Fatalf("expected 6 nodes within radius 3, got %d: %+v", len(igResp.Nodes), igResp.Nodes)
	}
	if spy.getHostCalls.Load() != 0 || spy.getServiceCalls.Load() != 0 {
		t.Fatalf("expected 0 N+1 GetHost/GetService calls, got GetHost=%d GetService=%d", spy.getHostCalls.Load(), spy.getServiceCalls.Load())
	}
	if spy.getHostsByNamesCalls.Load() != 1 || spy.getServicesByKeysCalls.Load() != 1 {
		t.Fatalf("expected 1 batch host call and 1 batch service call, got hosts=%d services=%d", spy.getHostsByNamesCalls.Load(), spy.getServicesByKeysCalls.Load())
	}
	spy.mu.Lock()
	if len(spy.hostsOmit) != 1 || !spy.hostsOmit[0] || len(spy.servicesOmit) != 1 || !spy.servicesOmit[0] {
		spy.mu.Unlock()
		t.Fatalf("expected omitLongOutput=true on batch fetches, got hosts=%v svcs=%v", spy.hostsOmit, spy.servicesOmit)
	}
	spy.mu.Unlock()

	// 2. Singleflight deduplicates concurrent identical requests & caller cancellation does not poison siblings.
	sfSpy := &impactBatchSpyStore{
		Store:         mem,
		blockSubgraph: true,
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	sfSrv := NewServer(Options{
		Broker:         brk,
		Store:          sfSpy,
		JWTSecret:      strings.Repeat("h", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	sfH := sfSrv.Handler()

	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/impact-graph?root=node-01&radius=2", nil).WithContext(ctx1)
	req1.Header.Set("Authorization", "Bearer "+viewerTok)
	rec1 := httptest.NewRecorder()
	done1 := make(chan struct{})
	go func() {
		sfH.ServeHTTP(rec1, req1)
		close(done1)
	}()
	<-sfSpy.started

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/impact-graph?root=node-01&radius=2", nil)
	req2.Header.Set("Authorization", "Bearer "+viewerTok)
	rec2 := httptest.NewRecorder()
	done2 := make(chan struct{})
	go func() {
		sfH.ServeHTTP(rec2, req2)
		close(done2)
	}()
	// Distinct role bucket (admin) should NOT share viewer singleflight key.
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/impact-graph?root=node-01&radius=2", nil)
	reqAdmin.Header.Set("Authorization", "Bearer "+adminTok)
	recAdmin := httptest.NewRecorder()
	doneAdmin := make(chan struct{})
	go func() {
		sfH.ServeHTTP(recAdmin, reqAdmin)
		close(doneAdmin)
	}()

	time.Sleep(25 * time.Millisecond)
	runtime.Gosched()
	cancel1()
	<-done1
	close(sfSpy.release)
	<-done2
	<-doneAdmin

	if rec2.Code != http.StatusOK {
		t.Fatalf("expected sibling viewer request to succeed after caller 1 cancel, got %d %s", rec2.Code, rec2.Body.String())
	}
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected admin request to succeed, got %d %s", recAdmin.Code, recAdmin.Body.String())
	}
	// 2 viewer callers coalesced to 1 flight + 1 separate admin flight = 2 ListImpactSubgraph calls total.
	if got := sfSpy.listSubgraphCalls.Load(); got != 2 {
		t.Fatalf("expected 2 singleflight executions (1 viewer + 1 admin), got %d", got)
	}
}

// --- H12: Keyset Pagination SkipCount ---

type skipCountSpyStore struct {
	*memory.Store
	mu             sync.Mutex
	hostSkipCounts []bool
	svcSkipCounts  []bool
}

func (s *skipCountSpyStore) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	s.mu.Lock()
	s.hostSkipCounts = append(s.hostSkipCounts, f.SkipCount)
	s.mu.Unlock()
	return s.Store.ListHostsKeyset(ctx, f)
}

func (s *skipCountSpyStore) ListServicesKeyset(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, string, int, error) {
	s.mu.Lock()
	s.svcSkipCounts = append(s.svcSkipCounts, f.SkipCount)
	s.mu.Unlock()
	return s.Store.ListServicesKeyset(ctx, f)
}

func TestWave2_H12_KeysetPaginationSkipCount(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	now := time.Now().UTC()
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("h-%02d", i)
		_ = mem.UpsertHostStatus(ctx, domain.HostStatus{Name: name, State: domain.HostUp, UpdatedAt: now})
		_ = mem.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: name, Description: "PING", State: domain.ServiceOK, UpdatedAt: now})
	}
	spy := &skipCountSpyStore{Store: mem}
	srv := NewServer(Options{Store: spy, JWTSecret: strings.Repeat("k", 32), OIDC: &OIDCConfig{}})
	_, _, viewerTok := seedTestUsers(t, srv, mem)
	h := srv.Handler()

	// Hosts page 1 -> SkipCount=false, total=5, X-Total-Count=5.
	hp1 := doAPIReq(h, http.MethodGet, "/api/v1/hosts?limit=2&envelope=true", viewerTok, nil)
	if hp1.Code != http.StatusOK || hp1.Header().Get("X-Total-Count") != "5" {
		t.Fatalf("hosts page 1 failed: %d total=%q body=%s", hp1.Code, hp1.Header().Get("X-Total-Count"), hp1.Body.String())
	}
	var env1 struct {
		Items      []json.RawMessage `json:"items"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	_ = json.Unmarshal(hp1.Body.Bytes(), &env1)
	if env1.Total != 5 || len(env1.Items) != 2 || env1.NextCursor == "" {
		t.Fatalf("unexpected hosts page 1 envelope: %+v", env1)
	}

	// Hosts page 2 -> SkipCount=true, total=0 in envelope, X-Total-Count omitted.
	hp2 := doAPIReq(h, http.MethodGet, "/api/v1/hosts?limit=2&envelope=true&cursor="+url.QueryEscape(env1.NextCursor), viewerTok, nil)
	if hp2.Code != http.StatusOK || hp2.Header().Get("X-Total-Count") != "" {
		t.Fatalf("hosts page 2 failed: %d X-Total-Count=%q body=%s", hp2.Code, hp2.Header().Get("X-Total-Count"), hp2.Body.String())
	}
	var env2 struct {
		Items      []json.RawMessage `json:"items"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	_ = json.Unmarshal(hp2.Body.Bytes(), &env2)
	if env2.Total != 0 || len(env2.Items) != 2 || env2.NextCursor == "" {
		t.Fatalf("unexpected hosts page 2 envelope: %+v", env2)
	}

	// Services page 1 -> SkipCount=false, total=5; page 2 -> SkipCount=true, total=0.
	sp1 := doAPIReq(h, http.MethodGet, "/api/v1/services?limit=2&envelope=true", viewerTok, nil)
	var sEnv1 struct {
		Items      []json.RawMessage `json:"items"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	_ = json.Unmarshal(sp1.Body.Bytes(), &sEnv1)
	if sp1.Code != http.StatusOK || sp1.Header().Get("X-Total-Count") != "5" || sEnv1.Total != 5 || sEnv1.NextCursor == "" {
		t.Fatalf("unexpected services page 1: %d hdr=%q env=%+v", sp1.Code, sp1.Header().Get("X-Total-Count"), sEnv1)
	}
	sp2 := doAPIReq(h, http.MethodGet, "/api/v1/services?limit=2&envelope=true&cursor="+url.QueryEscape(sEnv1.NextCursor), viewerTok, nil)
	var sEnv2 struct {
		Items      []json.RawMessage `json:"items"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	_ = json.Unmarshal(sp2.Body.Bytes(), &sEnv2)
	if sp2.Code != http.StatusOK || sp2.Header().Get("X-Total-Count") != "" || sEnv2.Total != 0 || len(sEnv2.Items) != 2 {
		t.Fatalf("unexpected services page 2: %d hdr=%q env=%+v", sp2.Code, sp2.Header().Get("X-Total-Count"), sEnv2)
	}

	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.hostSkipCounts) != 2 || spy.hostSkipCounts[0] || !spy.hostSkipCounts[1] {
		t.Fatalf("expected host SkipCount=[false, true], got %v", spy.hostSkipCounts)
	}
	if len(spy.svcSkipCounts) != 2 || spy.svcSkipCounts[0] || !spy.svcSkipCounts[1] {
		t.Fatalf("expected service SkipCount=[false, true], got %v", spy.svcSkipCounts)
	}
}

// --- H16 & M8: Single-Dash Secret Flags, Config Cache Sharing & Config Singleflight ---

type countingConfigBroker struct {
	*stubBroker
	mu          sync.Mutex
	hash        string
	configCalls atomic.Int32
	block       bool
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
}

func (b *countingConfigBroker) GetTopology(_ context.Context) (rpc.TopologySnapshot, error) {
	b.mu.Lock()
	h := b.hash
	b.mu.Unlock()
	return rpc.TopologySnapshot{ConfigHash: h}, nil
}

func (b *countingConfigBroker) ConfigObjectsJSON(ctx context.Context) ([]byte, error) {
	b.configCalls.Add(1)
	if b.block {
		b.startOnce.Do(func() { close(b.started) })
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return json.Marshal(b.cfgObjs)
}

func TestWave2_H16_M8_SingleDashFlagsConfigCacheAndSingleflight(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:         "api-01",
		State:        domain.HostUp,
		CheckCommand: "check_cloud -password HostPass1 -secret-key HostSk2 -api-token HostTok3",
		EventHandler: "recover_cloud -password EvPass4",
		CustomVars: map[string]string{
			"_ENV":    "staging",
			"$USER3$": "MacroSecret5",
		},
		UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:     "api-01",
		Description:  "API",
		State:        domain.ServiceOK,
		CheckCommand: "check_api -password SvcPass6 -secret-key SvcSk7 -api-token SvcTok8",
		UpdatedAt:    now,
	})

	cfgObjs := map[string]any{
		"contacts": []any{
			map[string]any{"name": "bob", "email": "bob@corp.local"},
			map[string]any{"name": "alice", "email": "alice@corp.local"},
		},
		"commands": []any{
			map[string]any{
				"command_name": "check_single_dash",
				"command_line": "check_cloud -password CfgPass1 -secret-key CfgSk2 -api-token CfgTok3",
				"command_args": []string{"check_cloud", "-password", "ArgPass4", "-secret-key", "ArgSk5", "-api-token", "ArgTok6"},
				"any_args":     []any{"check_cloud", "-password", "AnyPass7", "-secret-key", "AnySk8", "-api-token", "AnyTok9"},
			},
		},
	}

	brk := &countingConfigBroker{
		stubBroker: &stubBroker{cfgObjs: cfgObjs},
		hash:       "cfg-v1",
	}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      strings.Repeat("f", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. H16: single-dash flags redacted on GET /api/v1/config for both viewer and operator (string, []string, []any).
	cfgSecrets := []string{"CfgPass1", "CfgSk2", "CfgTok3", "ArgPass4", "ArgSk5", "ArgTok6", "AnyPass7", "AnySk8", "AnyTok9"}
	for _, tc := range []struct{ role, tok string }{{"viewer", viewerTok}, {"operator", opTok}} {
		rec := doAPIReq(h, http.MethodGet, "/api/v1/config", tc.tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /config failed: %d %s", tc.role, rec.Code, rec.Body.String())
		}
		for _, sec := range cfgSecrets {
			if strings.Contains(rec.Body.String(), sec) {
				t.Fatalf("%s GET /config leaked single-dash secret %q: %s", tc.role, sec, rec.Body.String())
			}
		}
	}
	// Admin still sees full config.
	admCfg := doAPIReq(h, http.MethodGet, "/api/v1/config", adminTok, nil)
	for _, sec := range cfgSecrets {
		if !strings.Contains(admCfg.Body.String(), sec) {
			t.Fatalf("admin GET /config missing %q: %s", sec, admCfg.Body.String())
		}
	}

	// 2. H16 + M8: single-dash flags redacted on host & service views for operator and viewer.
	hostSvcSecrets := []string{"HostPass1", "HostSk2", "HostTok3", "EvPass4", "MacroSecret5", "SvcPass6", "SvcSk7", "SvcTok8"}
	for _, tc := range []struct{ role, tok string }{{"viewer", viewerTok}, {"operator", opTok}} {
		for _, path := range []string{"/api/v1/hosts", "/api/v1/hosts/api-01", "/api/v1/services", "/api/v1/services/api-01/API"} {
			rec := doAPIReq(h, http.MethodGet, path, tc.tok, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s GET %s failed: %d", tc.role, path, rec.Code)
			}
			for _, sec := range hostSvcSecrets {
				if strings.Contains(rec.Body.String(), sec) {
					t.Fatalf("%s GET %s leaked %q: %s", tc.role, path, sec, rec.Body.String())
				}
			}
		}
	}
	// Operator retains command name and operational command execution ability!
	opCmdRec := doAPIReq(h, http.MethodPost, "/api/v1/commands/force-check", opTok, map[string]string{"host_name": "api-01"})
	if opCmdRec.Code != http.StatusOK {
		t.Fatalf("operator force-check must still work, got %d %s", opCmdRec.Code, opCmdRec.Body.String())
	}

	// 3. M8: GET /api/v1/config/contacts shares the hash-keyed config cache with GET /api/v1/config!
	contactsRec := doAPIReq(h, http.MethodGet, "/api/v1/config/contacts", viewerTok, nil)
	if contactsRec.Code != http.StatusOK || strings.TrimSpace(contactsRec.Body.String()) != `["alice","bob"]` {
		t.Fatalf("unexpected contacts response: %d %s", contactsRec.Code, contactsRec.Body.String())
	}
	if calls := brk.configCalls.Load(); calls != 1 {
		t.Fatalf("expected 1 total ConfigObjectsJSON RPC shared across viewer/operator/admin /config and /config/contacts, got %d", calls)
	}
	// Changing ConfigHash invalidates the shared cache and triggers exactly 1 refresh.
	brk.mu.Lock()
	brk.hash = "cfg-v2"
	brk.mu.Unlock()
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/config/contacts", viewerTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("contacts refresh failed: %d", rec.Code)
	}
	if calls := brk.configCalls.Load(); calls != 2 {
		t.Fatalf("expected 2 total ConfigObjectsJSON RPCs after hash change, got %d", calls)
	}

	// 4. M8: GET /api/v1/config/contacts is protected by configReadLimiter (429).
	rlSrv := NewServer(Options{Broker: brk, Store: st, JWTSecret: strings.Repeat("f", 32), OIDC: &OIDCConfig{}})
	rlSrv.configReadLimiter = NewRateLimiter(1, time.Minute)
	rlSrv.mux = http.NewServeMux()
	rlSrv.routes()
	rlH := rlSrv.Handler()
	if rec := doAPIReq(rlH, http.MethodGet, "/api/v1/config/contacts", viewerTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("1st contacts expected 200, got %d", rec.Code)
	}
	if rec := doAPIReq(rlH, http.MethodGet, "/api/v1/config/contacts", viewerTok, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("2nd contacts expected 429 from configReadLimiter, got %d", rec.Code)
	}

	// 5. M8: Concurrent ConfigObjectsJSON refreshes coalesce via singleflight across /config and /config/contacts.
	sfBrk := &countingConfigBroker{
		stubBroker: &stubBroker{cfgObjs: cfgObjs},
		hash:       "cfg-sf",
		block:      true,
		started:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	sfSrv := NewServer(Options{Broker: sfBrk, Store: st, JWTSecret: strings.Repeat("f", 32), OIDC: &OIDCConfig{}})
	sfH := sfSrv.Handler()

	var wg sync.WaitGroup
	codes := make([]int, 6)
	paths := []string{"/api/v1/config", "/api/v1/config", "/api/v1/config/contacts", "/api/v1/config", "/api/v1/config/contacts", "/api/v1/config"}
	toks := []string{adminTok, viewerTok, viewerTok, opTok, opTok, adminTok}
	for i := range paths {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := doAPIReq(sfH, http.MethodGet, paths[idx], toks[idx], nil)
			codes[idx] = rec.Code
		}(i)
	}
	<-sfBrk.started
	time.Sleep(25 * time.Millisecond)
	close(sfBrk.release)
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("concurrent request %d (%s) expected 200, got %d", i, paths[i], code)
		}
	}
	if got := sfBrk.configCalls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced ConfigObjectsJSON RPC across 6 concurrent callers, got %d", got)
	}
}

// --- M10: SSE Heartbeat Revocation Fail-Closed After 3 Consecutive Errors ---

type scriptedTVStore struct {
	*memory.Store
	mu       sync.Mutex
	outcomes []error
	calls    int
}

func (s *scriptedTVStore) GetUserTokenVersion(ctx context.Context, userID int64) (int64, error) {
	s.mu.Lock()
	idx := s.calls
	s.calls++
	var err error
	if idx < len(s.outcomes) {
		err = s.outcomes[idx]
	} else if len(s.outcomes) > 0 {
		err = s.outcomes[len(s.outcomes)-1]
	}
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return s.Store.GetUserTokenVersion(ctx, userID)
}

func TestWave2_M10_SSEHeartbeatFailClosedAfterBoundedErrors(t *testing.T) {
	mem := memory.New()
	st := &scriptedTVStore{Store: mem}
	srv := NewServer(Options{
		Store:     st,
		JWTSecret: strings.Repeat("e", 32),
		OIDC:      &OIDCConfig{},
	})
	srv.sseHeartbeatInterval = 15 * time.Millisecond
	_, _, viewerTok := seedTestUsers(t, srv, mem)

	// Script outcomes AFTER seedTestUsers so seeding HTTP calls do not consume the sequence:
	// Call 0: requireStreamAuth initial check (nil -> OK)
	// Calls 1..2: 2 transient heartbeat errors (must stay open!)
	// Call 3: recovery (nil -> resets counter to 0!)
	// Calls 4..6: 3 consecutive transient errors -> MUST fail closed with session_expired!
	tvErr := errors.New("postgres connection lost")
	st.mu.Lock()
	st.calls = 0
	st.outcomes = []error{nil, tvErr, tvErr, nil, tvErr, tvErr, tvErr}
	st.mu.Unlock()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+viewerTok)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read SSE body: %v", err)
	}
	body := string(bodyBytes)

	st.mu.Lock()
	totalCalls := st.calls
	st.mu.Unlock()
	if totalCalls != 7 {
		t.Fatalf("expected 7 GetUserTokenVersion calls (1 initial + 2 err + 1 ok + 3 consecutive err), got %d; body:\n%s", totalCalls, body)
	}
	if !strings.Contains(body, "event: session_expired") || !strings.Contains(body, "auth_verification_unavailable") {
		t.Fatalf("expected SSE stream to fail closed with session_expired auth_verification_unavailable, got:\n%s", body)
	}
	// Verify 5 pings were emitted (2 transient errors + 1 recovery + 2 transient errors) before the 3rd consecutive failure closed the stream.
	if pings := strings.Count(body, "event: heartbeat"); pings != 5 {
		t.Fatalf("expected 5 pings before 3rd consecutive failure closed stream, got %d; body:\n%s", pings, body)
	}
}

// --- M11: Multi-Broker Last-Admin Guard, Optimistic Concurrency on Migrate & Packs, Rate Limits ---

func TestWave2_M11_MultiBrokerLastAdminOptimisticConcurrencyAndRateLimits(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	secret := strings.Repeat("u", 32)
	srv1 := NewServer(Options{Store: st, JWTSecret: secret, LoginRateLimit: NewRateLimiter(100, time.Minute), OIDC: &OIDCConfig{}})
	srv2 := NewServer(Options{Store: st, JWTSecret: secret, LoginRateLimit: NewRateLimiter(100, time.Minute), OIDC: &OIDCConfig{}})
	admin1Tok, _, _ := seedTestUsers(t, srv1, st)
	admin1, _ := st.GetUserByUsername(ctx, "admin")
	admin2, err := st.CreateUser(ctx, store.User{Username: "admin2", PasswordHash: admin1.PasswordHash, Role: "admin", DisplayName: "Admin 2"})
	if err != nil {
		t.Fatal(err)
	}
	admin2Tok, _, err := srv2.issueSessionToken(ctx, admin2)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Concurrent cross-Broker demotions of the two admins must leave at least 1 admin (one 200, one 409).
	var wg sync.WaitGroup
	var code1, code2 int
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		rec := doAPIReq(srv1.Handler(), http.MethodPut, fmt.Sprintf("/api/v1/users/%d", admin1.ID), admin1Tok, map[string]string{"role": "operator"})
		code1 = rec.Code
	}()
	go func() {
		defer wg.Done()
		<-start
		rec := doAPIReq(srv2.Handler(), http.MethodPut, fmt.Sprintf("/api/v1/users/%d", admin2.ID), admin2Tok, map[string]string{"role": "operator"})
		code2 = rec.Code
	}()
	close(start)
	wg.Wait()

	if (code1 != http.StatusOK || code2 != http.StatusConflict) && (code1 != http.StatusConflict || code2 != http.StatusOK) {
		t.Fatalf("expected one 200 and one 409 on concurrent multi-Broker admin demotions, got code1=%d code2=%d", code1, code2)
	}
	users, _ := st.ListUsers(ctx)
	adminCount := 0
	for _, u := range users {
		if u.Role == "admin" {
			adminCount++
		}
	}
	if adminCount != 1 {
		t.Fatalf("expected exactly 1 remaining admin, got %d", adminCount)
	}

	// 2. Optimistic concurrency on POST /api/v1/config/migrate (apply: true) and POST /api/v1/packs/{name}/install.
	targetPack := packs.List()[0].Name
	packRelPath := "packs/pack-" + targetPack + ".cfg"
	cf := newMockConfigFileBroker(map[string]string{
		"packs/imported-legacy.cfg": "define host { host_name existing\n address 10.0.0.1\n }",
		packRelPath:                 "define host { host_name old-pack\n address 10.0.0.2\n }",
	})
	st2 := memory.New()
	cfgSrv := NewServer(Options{
		ConfigFiles:    cf,
		Store:          st2,
		JWTSecret:      secret,
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	admTok, _, _ := seedTestUsers(t, cfgSrv, st2)
	h := cfgSrv.Handler()

	legacySnippet := `define host {
	host_name mig-host
	address 10.1.1.1
}`
	// Migrate with wrong expected_sha256 -> 409 Conflict.
	mig409 := doAPIReq(h, http.MethodPost, "/api/v1/config/migrate", admTok, map[string]any{
		"content":         legacySnippet,
		"apply":           true,
		"target_path":     "packs/imported-legacy.cfg",
		"expected_sha256": "deadbeef",
	})
	if mig409.Code != http.StatusConflict {
		t.Fatalf("migrate expected_sha256 mismatch: want 409, got %d %s", mig409.Code, mig409.Body.String())
	}
	// Migrate with wrong If-Match -> 412 Precondition Failed.
	mig412Req := httptest.NewRequest(http.MethodPost, "/api/v1/config/migrate", strings.NewReader(`{"content":"define host {\n host_name mig-host\n address 10.1.1.1\n}","apply":true,"target_path":"packs/imported-legacy.cfg"}`))
	mig412Req.Header.Set("Authorization", "Bearer "+admTok)
	mig412Req.Header.Set("If-Match", `"deadbeef"`)
	mig412Rec := httptest.NewRecorder()
	h.ServeHTTP(mig412Rec, mig412Req)
	if mig412Rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("migrate If-Match mismatch: want 412, got %d %s", mig412Rec.Code, mig412Rec.Body.String())
	}
	// Migrate with matching If-Match -> 200 + ETag + sha256.
	existingMig, _ := cf.GetConfigFile(ctx, "packs/imported-legacy.cfg")
	migOKReq := httptest.NewRequest(http.MethodPost, "/api/v1/config/migrate", strings.NewReader(`{"content":"define host {\n host_name mig-host\n address 10.1.1.1\n}","apply":true,"target_path":"packs/imported-legacy.cfg"}`))
	migOKReq.Header.Set("Authorization", "Bearer "+admTok)
	migOKReq.Header.Set("If-Match", `"`+existingMig.SHA256+`"`)
	migOKRec := httptest.NewRecorder()
	h.ServeHTTP(migOKRec, migOKReq)
	if migOKRec.Code != http.StatusOK || migOKRec.Header().Get("ETag") == "" || !strings.Contains(migOKRec.Body.String(), `"sha256"`) {
		t.Fatalf("migrate matching If-Match failed: %d etag=%q body=%s", migOKRec.Code, migOKRec.Header().Get("ETag"), migOKRec.Body.String())
	}

	// Pack install with wrong expected_sha256 -> 409 Conflict.
	packInstallURL := "/api/v1/packs/" + targetPack + "/install"
	pack409 := doAPIReq(h, http.MethodPost, packInstallURL, admTok, map[string]string{"expected_sha256": "deadbeef"})
	if pack409.Code != http.StatusConflict {
		t.Fatalf("pack install expected_sha256 mismatch: want 409, got %d %s", pack409.Code, pack409.Body.String())
	}
	// Pack install with wrong If-Match -> 412 Precondition Failed.
	pack412Req := httptest.NewRequest(http.MethodPost, packInstallURL, nil)
	pack412Req.Header.Set("Authorization", "Bearer "+admTok)
	pack412Req.Header.Set("If-Match", `"deadbeef"`)
	pack412Rec := httptest.NewRecorder()
	h.ServeHTTP(pack412Rec, pack412Req)
	if pack412Rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("pack install If-Match mismatch: want 412, got %d %s", pack412Rec.Code, pack412Rec.Body.String())
	}
	// Pack install with matching If-Match -> 200 + ETag + sha256.
	existingPack, _ := cf.GetConfigFile(ctx, packRelPath)
	packOKReq := httptest.NewRequest(http.MethodPost, packInstallURL, nil)
	packOKReq.Header.Set("Authorization", "Bearer "+admTok)
	packOKReq.Header.Set("If-Match", `"`+existingPack.SHA256+`"`)
	packOKRec := httptest.NewRecorder()
	h.ServeHTTP(packOKRec, packOKReq)
	if packOKRec.Code != http.StatusOK || packOKRec.Header().Get("ETag") == "" || !strings.Contains(packOKRec.Body.String(), `"sha256"`) {
		t.Fatalf("pack install matching If-Match failed: %d etag=%q body=%s", packOKRec.Code, packOKRec.Header().Get("ETag"), packOKRec.Body.String())
	}

	// 3. configLimiter applied consistently to PUT/DELETE users and PUT/DELETE/rollback config files & pack install.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPut, "/api/v1/users/9999", map[string]string{"display_name": "x"}},
		{http.MethodDelete, "/api/v1/users/9999", nil},
		{http.MethodPut, "/api/v1/config/file", map[string]string{"path": "a.cfg", "content": ""}},
		{http.MethodDelete, "/api/v1/config/file?path=a.cfg", nil},
		{http.MethodPost, "/api/v1/config/revisions/999/rollback", nil},
		{http.MethodPost, packInstallURL, nil},
	} {
		rlSrv := NewServer(Options{ConfigFiles: cf, Store: st2, JWTSecret: secret, OIDC: &OIDCConfig{}})
		rlSrv.configLimiter = NewRateLimiter(1, time.Minute)
		rlSrv.mux = http.NewServeMux()
		rlSrv.routes()
		rlH := rlSrv.Handler()
		_ = doAPIReq(rlH, tc.method, tc.path, admTok, tc.body)
		second := doAPIReq(rlH, tc.method, tc.path, admTok, tc.body)
		if second.Code != http.StatusTooManyRequests {
			t.Fatalf("%s %s 2nd request expected 429 from configLimiter, got %d %s", tc.method, tc.path, second.Code, second.Body.String())
		}
	}
}

// --- M12: OIDC Callback Hardening (Skip UserInfo, Accept Q-Weights, PostForm, Safe returnTo) ---

func TestWave2_M12_WantsJSONAcceptNegotiation(t *testing.T) {
	cases := []struct {
		accept string
		want   bool
	}{
		{"", false},
		{"*/*", false},
		{"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", false},
		{"text/html,application/xhtml+xml,application/xml;q=0.9,application/json;q=0.8", false},
		{"text/html, application/json", false},
		{"application/json;q=0", false},
		{"application/json;q=0.5, text/html;q=0.9", false},
		{"application/json;q=bad", false},
		{"application/json", true},
		{"application/json; charset=utf-8", true},
		{"application/json, text/plain, */*", true},
		{"application/json, text/html;q=0.5", true},
		{"text/html;q=0, application/json", true},
		{"application/problem+json", true},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback", nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		if got := wantsJSONResponse(req); got != tc.want {
			t.Errorf("wantsJSONResponse(Accept=%q) = %v, want %v", tc.accept, got, tc.want)
		}
	}
}

func TestWave2_M12_OIDCSkipUserInfoPostFormAcceptAndReturnTo(t *testing.T) {
	ctx := context.Background()
	idp := newMockOIDCIdP(t, "m12-secret")
	st := memory.New()
	auth := NewAuthManager(strings.Repeat("o", 32), time.Hour)

	var uiHits atomic.Int32
	brokenUI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		uiHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer brokenUI.Close()

	// No AdminGroups and no OperatorGroups configured -> UserInfo MUST NOT be called!
	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		ClientSecret:      "m12-secret",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		DefaultRole:       "viewer",
		AllowInsecureHTTP: true,
		HTTPClient:        idp.server.Client(),
	}, st, auth, nil)
	doc, err := provider.getDiscovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	docCopy := *doc
	docCopy.UserInfoEndpoint = brokenUI.URL
	provider.discovery = &docCopy
	provider.discoveryExp = time.Now().UTC().Add(time.Hour)

	startWithPath := func(loginPath string) (state, challenge, nonce string, cookie *http.Cookie) {
		t.Helper()
		rec := httptest.NewRecorder()
		provider.HandleLogin(rec, httptest.NewRequest(http.MethodGet, loginPath, nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("HandleLogin %s failed: %d", loginPath, rec.Code)
		}
		parsed, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := parsed.Query()
		for _, c := range rec.Result().Cookies() {
			if c.Name == OIDCStateCookieName {
				cookie = c
			}
		}
		return q.Get("state"), q.Get("code_challenge"), q.Get("nonce"), cookie
	}

	// 1. Browser Accept header + safe relative returnTo + broken UserInfo skipped -> 302 to /hosts?state=DOWN!
	state, challenge, nonce, stateCookie := startWithPath("/api/v1/auth/oidc/login?returnTo=" + url.QueryEscape("/hosts?state=DOWN"))
	idp.registerCode("code-m12-1", challenge)
	idp.mu.Lock()
	idp.signAlg = "RS256"
	idp.tamperSig = false
	idp.nextClaims = map[string]any{
		"iss":                idp.server.URL,
		"sub":                "sub-m12-1",
		"aud":                "fushinban-web",
		"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
		"nonce":              nonce,
		"preferred_username": "browser.user",
	}
	idp.mu.Unlock()

	cbRec := httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-m12-1&state="+url.QueryEscape(state), nil)
	cbReq.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,application/json;q=0.8")
	cbReq.AddCookie(stateCookie)
	provider.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/hosts?state=DOWN" {
		t.Fatalf("expected 302 to /hosts?state=DOWN, got %d loc=%q body=%s", cbRec.Code, cbRec.Header().Get("Location"), cbRec.Body.String())
	}
	if uiHits.Load() != 0 {
		t.Fatalf("expected 0 UserInfo calls when no AdminGroups/OperatorGroups configured, got %d", uiHits.Load())
	}

	// 2. return_to alias works, and unsafe returnTo values fall back to "/".
	for _, bad := range []string{"https://evil.example/pwn", "//evil.example", `/\evil.example`, "javascript:alert(1)", "/login?x=1", "/api/v1/auth/me"} {
		if got := sanitizeOIDCReturnTo(bad); got != "/" {
			t.Fatalf("sanitizeOIDCReturnTo(%q) = %q, want /", bad, got)
		}
	}
	stateAlias, challengeAlias, nonceAlias, cookieAlias := startWithPath("/api/v1/auth/oidc/login?return_to=" + url.QueryEscape("/problems"))
	idp.registerCode("code-m12-alias", challengeAlias)
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"iss":                idp.server.URL,
		"sub":                "sub-m12-alias",
		"aud":                "fushinban-web",
		"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
		"nonce":              nonceAlias,
		"preferred_username": "alias.user",
	}
	idp.mu.Unlock()
	aliasRec := httptest.NewRecorder()
	aliasReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-m12-alias&state="+url.QueryEscape(stateAlias), nil)
	aliasReq.AddCookie(cookieAlias)
	provider.HandleCallback(aliasRec, aliasReq)
	if aliasRec.Code != http.StatusFound || aliasRec.Header().Get("Location") != "/problems" {
		t.Fatalf("expected 302 to /problems via return_to alias, got %d loc=%q", aliasRec.Code, aliasRec.Header().Get("Location"))
	}

	// 3. POST callback (form_post) reads strictly r.PostForm: URL query params cannot inject error or override POST body.
	statePost, challengePost, noncePost, cookiePost := startWithPath("/api/v1/auth/oidc/login?returnTo=" + url.QueryEscape("/services"))
	idp.registerCode("code-m12-post", challengePost)
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"iss":                idp.server.URL,
		"sub":                "sub-m12-post",
		"aud":                "fushinban-web",
		"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
		"nonce":              noncePost,
		"preferred_username": "post.user",
	}
	idp.mu.Unlock()

	form := url.Values{"code": {"code-m12-post"}, "state": {statePost}}.Encode()
	postRec := httptest.NewRecorder()
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/oidc/callback?error=injected_query_error&code=wrong&state=wrong", strings.NewReader(form))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.AddCookie(cookiePost)
	provider.HandleCallback(postRec, postReq)
	if postRec.Code != http.StatusFound || postRec.Header().Get("Location") != "/services" {
		t.Fatalf("POST form_post must ignore URL query overrides and redirect to /services, got %d loc=%q body=%s", postRec.Code, postRec.Header().Get("Location"), postRec.Body.String())
	}

	// POST request with code/state ONLY in URL query (empty POST body) must be rejected with 400!
	queryOnlyPostRec := httptest.NewRecorder()
	queryOnlyPostReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/oidc/callback?code=x&state=y", strings.NewReader(""))
	queryOnlyPostReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	provider.HandleCallback(queryOnlyPostRec, queryOnlyPostReq)
	if queryOnlyPostRec.Code != http.StatusBadRequest {
		t.Fatalf("POST callback with query-only params expected 400, got %d %s", queryOnlyPostRec.Code, queryOnlyPostRec.Body.String())
	}
}

// --- H13: RetentionPolicy CommentsDays ---

func TestWave2_H13_MaintenancePruneCommentsDays(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()

	for _, c := range []domain.Comment{
		{ID: "c-old-ephem", ObjectType: domain.ObjectHost, HostName: "h1", Author: "ops", Content: "old ephem", Persistent: false, CreatedAt: now.Add(-40 * 24 * time.Hour)},
		{ID: "c-old-persist", ObjectType: domain.ObjectHost, HostName: "h1", Author: "ops", Content: "old persist", Persistent: true, CreatedAt: now.Add(-40 * 24 * time.Hour)},
		{ID: "c-new-ephem", ObjectType: domain.ObjectHost, HostName: "h1", Author: "ops", Content: "new ephem", Persistent: false, CreatedAt: now.Add(-2 * 24 * time.Hour)},
	} {
		if err := st.UpsertComment(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	srv := NewServer(Options{Store: st, JWTSecret: strings.Repeat("c", 32), OIDC: &OIDCConfig{}})
	adminTok, _, _ := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// Negative comments_days rejected with 400.
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, map[string]int{"comments_days": -1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for comments_days=-1, got %d %s", rec.Code, rec.Body.String())
	}

	// comments_days=30 prunes old non-persistent comment while preserving persistent and recent comments.
	rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, map[string]int{"comments_days": 30})
	if rec.Code != http.StatusOK {
		t.Fatalf("prune with comments_days=30 failed: %d %s", rec.Code, rec.Body.String())
	}
	remaining, err := st.ListComments(ctx, "h1", "")
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool, len(remaining))
	for _, c := range remaining {
		ids[c.ID] = true
	}
	if ids["c-old-ephem"] || !ids["c-old-persist"] || !ids["c-new-ephem"] {
		t.Fatalf("unexpected comments after comments_days=30 prune: %+v", remaining)
	}
}

func TestAPI_MaintenancePruneUsesConfiguredRetentionPolicy(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC()

	// Entry aged 10 days: kept by DefaultRetentionPolicy (90d), pruned by DefaultMemoryRetentionPolicy (7d).
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "h1", State: "DOWN", Output: "old-mem",
		OccurredAt: now.Add(-10 * 24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "h1", State: "UP", Output: "fresh",
		OccurredAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Options{
		Store:           st,
		RetentionPolicy: store.DefaultMemoryRetentionPolicy(),
		JWTSecret:       strings.Repeat("d", 32),
		OIDC:            &OIDCConfig{},
	})
	defer srv.Close()
	adminTok, _, _ := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// Empty body should apply the server's configured DefaultMemoryRetentionPolicy (7d history).
	rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("prune failed: %d %s", rec.Code, rec.Body.String())
	}
	hist, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "h1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Output != "fresh" {
		t.Fatalf("expected 10d-old history pruned by configured memory policy, got %+v", hist)
	}
}

func TestAPI_MaintenanceStatsAndPruneExposeEffectivePolicy(t *testing.T) {
	t.Run("default_policy_when_zero", func(t *testing.T) {
		st := memory.New()
		defer st.Close()
		srv := NewServer(Options{
			Store:     st,
			JWTSecret: strings.Repeat("p", 32),
			OIDC:      &OIDCConfig{},
		})
		defer srv.Close()
		adminTok, _, _ := seedTestUsers(t, srv, st)
		h := srv.Handler()

		def := store.DefaultRetentionPolicy()
		want := domain.EffectiveRetentionPolicy{
			PerfdataDays:     def.PerfdataDays,
			HourlyRollupDays: def.HourlyRollupDays,
			HistoryDays:      def.HistoryDays,
			NotificationDays: def.NotificationDays,
			AuditDays:        def.AuditDays,
			CommentsDays:     def.CommentsDays,
			OutputDictDays:   def.OutputDictDays,
		}

		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, "/api/v1/admin/maintenance/stats", nil},
			{http.MethodPost, "/api/v1/admin/maintenance/prune", map[string]any{}},
		} {
			rec := doAPIReq(h, tc.method, tc.path, adminTok, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s failed: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			var stats domain.RetentionStats
			if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
				t.Fatalf("decode %s: %v", tc.path, err)
			}
			if stats.EffectivePolicy == nil || *stats.EffectivePolicy != want {
				t.Fatalf("%s effective_policy = %+v, want %+v", tc.path, stats.EffectivePolicy, want)
			}
		}
	})

	t.Run("custom_server_policy_preserved_across_stats_and_prune_override", func(t *testing.T) {
		st := memory.New()
		defer st.Close()
		custom := store.RetentionPolicy{
			PerfdataDays:     14,
			HourlyRollupDays: 180,
			HistoryDays:      400,
			NotificationDays: 120,
			AuditDays:        730,
			CommentsDays:     60,
			OutputDictDays:   45,
		}
		srv := NewServer(Options{
			Store:           st,
			RetentionPolicy: custom,
			JWTSecret:       strings.Repeat("q", 32),
			OIDC:            &OIDCConfig{},
		})
		defer srv.Close()
		adminTok, _, _ := seedTestUsers(t, srv, st)
		h := srv.Handler()

		want := domain.EffectiveRetentionPolicy{
			PerfdataDays:     14,
			HourlyRollupDays: 180,
			HistoryDays:      400,
			NotificationDays: 120,
			AuditDays:        730,
			CommentsDays:     60,
			OutputDictDays:   45,
		}

		statsRec := doAPIReq(h, http.MethodGet, "/api/v1/admin/maintenance/stats", adminTok, nil)
		if statsRec.Code != http.StatusOK {
			t.Fatalf("stats failed: %d %s", statsRec.Code, statsRec.Body.String())
		}
		var stats domain.RetentionStats
		if err := json.Unmarshal(statsRec.Body.Bytes(), &stats); err != nil {
			t.Fatal(err)
		}
		if stats.EffectivePolicy == nil || *stats.EffectivePolicy != want {
			t.Fatalf("stats effective_policy = %+v, want %+v", stats.EffectivePolicy, want)
		}

		pruneRec := doAPIReq(h, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, map[string]int{"history_days": 30})
		if pruneRec.Code != http.StatusOK {
			t.Fatalf("prune failed: %d %s", pruneRec.Code, pruneRec.Body.String())
		}
		var pruned domain.RetentionStats
		if err := json.Unmarshal(pruneRec.Body.Bytes(), &pruned); err != nil {
			t.Fatal(err)
		}
		if pruned.EffectivePolicy == nil || *pruned.EffectivePolicy != want {
			t.Fatalf("prune effective_policy = %+v, want server baseline %+v", pruned.EffectivePolicy, want)
		}
	})
}

func TestAPI_BPRulePreviewResolvedRefsAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-1", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard,
		HostGroups: []string{"web"},
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-2", State: domain.HostDown, LastHardState: domain.HostDown, StateType: domain.StateHard,
		HostGroups: []string{"web"},
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "app*1", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-1", Description: "HTTP",
		State: domain.ServiceCritical, LastHardState: domain.ServiceOK, StateType: domain.StateSoft, // HARD state is OK!
		ServiceGroups: []string{"frontend"},
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-2", Description: "HTTP",
		State: domain.ServiceCritical, LastHardState: domain.ServiceCritical, StateType: domain.StateHard,
		ServiceGroups: []string{"frontend"},
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "app*1", Description: "API",
		State: domain.ServiceOK, LastHardState: domain.ServiceOK, StateType: domain.StateHard,
	})

	brk := &stubBroker{
		cfgObjs: map[string]any{
			"hosts": []domain.Host{
				{Name: "web-1", HostGroups: []string{"web"}, Labels: []string{"tier=front"}, Templates: []string{"linux-host"}},
				{Name: "web-2", HostGroups: []string{"web"}, Labels: []string{"tier=front"}, Templates: []string{"linux-host"}},
				{Name: "app*1"},
			},
			"services": []domain.Service{
				{HostName: "web-1", Description: "HTTP", ServiceGroups: []string{"frontend"}},
				{HostName: "web-2", Description: "HTTP", ServiceGroups: []string{"frontend"}},
				{HostName: "app*1", Description: "API"},
			},
			"host_groups": []domain.HostGroup{
				{Name: "web", Members: []string{"web-1", "web-2"}},
			},
			"service_groups": []domain.ServiceGroup{
				{Name: "frontend", Members: []domain.ServiceKey{
					{HostName: "web-1", Description: "HTTP"},
					{HostName: "web-2", Description: "HTTP"},
				}},
			},
		},
	}

	srv := NewServer(Options{
		Broker:    brk,
		Store:     st,
		JWTSecret: strings.Repeat("b", 32),
		OIDC:      &OIDCConfig{},
	})
	defer srv.Close()
	adminTok, _, _ := seedTestUsers(t, srv, st)
	h := srv.Handler()

	rec := doAPIReq(h, http.MethodPost, "/api/v1/bp-rules/preview", adminTok, map[string]any{
		"host_name":           "biz",
		"service_description": "Checkout",
		"expression":          `(50% of: g:web & h:web) & l:tier=front & t:linux-host & web-[1-2],HTTP & app\*1,API & g:empty`,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("bp-rule preview failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"resolved_refs":null`) || strings.Contains(rec.Body.String(), `"g:empty":null`) {
		t.Fatalf("resolved_refs must not contain nulls: %s", rec.Body.String())
	}

	var resp bpRulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode bp-rule preview: %v", err)
	}
	// Normalized expression must parenthesize nested ThresholdNode so it round-trips cleanly.
	if !strings.Contains(resp.Normalized, "(50% of: g:web & h:web)") {
		t.Fatalf("expected parenthesized threshold in normalized expression, got %q", resp.Normalized)
	}
	if resp.ResolvedRefs == nil {
		t.Fatal("expected non-nil resolved_refs")
	}
	if got := resp.ResolvedRefs["g:web"]; len(got) != 2 || got[0].HostName != "web-1" || got[0].State != "UP" || got[1].HostName != "web-2" || got[1].State != "DOWN" {
		t.Fatalf("unexpected resolved_refs[g:web]: %+v", got)
	}
	if got := resp.ResolvedRefs["h:web"]; len(got) != 2 {
		t.Fatalf("unexpected resolved_refs[h:web]: %+v", got)
	}
	if got := resp.ResolvedRefs["l:tier=front"]; len(got) != 2 {
		t.Fatalf("unexpected resolved_refs[l:tier=front]: %+v", got)
	}
	if got := resp.ResolvedRefs["t:linux-host"]; len(got) != 2 {
		t.Fatalf("unexpected resolved_refs[t:linux-host]: %+v", got)
	}
	// web-1,HTTP is SOFT CRITICAL with HARD OK -> must report HARD state "OK"!
	if got := resp.ResolvedRefs["web-[1-2],HTTP"]; len(got) != 2 || got[0].HostName != "web-1" || got[0].ServiceDesc != "HTTP" || got[0].State != "OK" || got[1].State != "CRITICAL" {
		t.Fatalf("unexpected resolved_refs[web-[1-2],HTTP]: %+v", got)
	}
	if got := resp.ResolvedRefs[`app\*1,API`]; len(got) != 1 || got[0].HostName != "app*1" || got[0].ServiceDesc != "API" || got[0].State != "OK" {
		t.Fatalf("unexpected resolved_refs[app\\*1,API]: %+v", got)
	}
	if got, ok := resp.ResolvedRefs["g:empty"]; !ok || got == nil || len(got) != 0 {
		t.Fatalf("expected non-nil empty slice for g:empty, got ok=%v val=%#v", ok, got)
	}
}
