// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestSSEHub_InitialSyncAndOversizedEventCompaction(t *testing.T) {
	hub := newSSEHub(nil, 8, 64)
	defer hub.Close()

	// 1. initial_sync events are collapsed to compact {"reason":"initial_sync"} while preserving type="initial_sync".
	hugeSyncData := json.RawMessage(`{"hosts":["` + strings.Repeat("h", 200<<10) + `"]}`)
	syncID := hub.Record(domain.StreamEvent{
		Type:      string(domain.BrokInitialSync),
		Source:    "scheduler-1",
		Timestamp: time.Now().UTC(),
		Data:      hugeSyncData,
	})
	if syncID == 0 {
		t.Fatal("expected non-zero ID for initial_sync")
	}

	// 2. Any non-initial_sync event exceeding maxSSEEventBytes is collapsed into a compact resync_object event.
	hugeHostData := json.RawMessage(`{"output":"` + strings.Repeat("x", maxSSEEventBytes+4096) + `"}`)
	oversizedID := hub.Record(domain.StreamEvent{
		Type:      string(domain.BrokHostStatus),
		Source:    "scheduler-1",
		Timestamp: time.Now().UTC(),
		Data:      hugeHostData,
	})
	if oversizedID != syncID+1 {
		t.Fatalf("expected sequential ID %d, got %d", syncID+1, oversizedID)
	}

	// 3. Normal-sized events are preserved verbatim.
	normalID := hub.Record(domain.StreamEvent{
		Type:      string(domain.BrokHostStatus),
		Source:    "scheduler-1",
		Timestamp: time.Now().UTC(),
		Data:      json.RawMessage(`{"name":"web-01","state":0}`),
	})

	replayed, needResync, reason, _, _ := hub.Replay(hub.formatEventID(0))
	if needResync || reason != "" || len(replayed) != 3 {
		t.Fatalf("expected 3 replayed events without resync, got len=%d need=%v reason=%q", len(replayed), needResync, reason)
	}

	// Verify initial_sync compaction.
	if replayed[0].Type != string(domain.BrokInitialSync) {
		t.Fatalf("expected initial_sync type preserved, got %q", replayed[0].Type)
	}
	if len(replayed[0].Raw) > 512 {
		t.Fatalf("expected compact initial_sync payload, got %d bytes", len(replayed[0].Raw))
	}
	var syncEv domain.StreamEvent
	if err := json.Unmarshal(replayed[0].Raw, &syncEv); err != nil {
		t.Fatalf("unmarshal compact initial_sync: %v", err)
	}
	if syncEv.Type != "initial_sync" || string(syncEv.Data) != `{"reason":"initial_sync"}` {
		t.Fatalf("unexpected compact initial_sync event: %+v data=%s", syncEv, string(syncEv.Data))
	}

	// Verify oversized event compaction.
	if replayed[1].Type != "resync_object" {
		t.Fatalf("expected oversized event compacted to resync_object, got %q", replayed[1].Type)
	}
	if len(replayed[1].Raw) > 512 {
		t.Fatalf("expected compact resync_object payload, got %d bytes", len(replayed[1].Raw))
	}
	var overEv struct {
		Type string `json:"type"`
		Data struct {
			OriginalType string `json:"original_type"`
			Reason       string `json:"reason"`
			Truncated    bool   `json:"truncated"`
		} `json:"data"`
	}
	if err := json.Unmarshal(replayed[1].Raw, &overEv); err != nil {
		t.Fatalf("unmarshal compact oversized event: %v", err)
	}
	if overEv.Type != "resync_object" || overEv.Data.OriginalType != "host_status" || overEv.Data.Reason != "oversized_event" || !overEv.Data.Truncated {
		t.Fatalf("unexpected compact oversized payload: %+v", overEv)
	}

	// Verify normal event untouched.
	if replayed[2].ID != normalID || replayed[2].Type != "host_status" || !strings.Contains(string(replayed[2].Raw), "web-01") {
		t.Fatalf("unexpected normal event: id=%d type=%q raw=%s", replayed[2].ID, replayed[2].Type, string(replayed[2].Raw))
	}
}

func TestSSEHub_ByteBudgetEvictionAndRedactedAccounting(t *testing.T) {
	hub := newSSEHub(nil, 8, 64)
	defer hub.Close()
	hub.maxRingBytes = 2048

	payload := json.RawMessage(`{"host":"web-01","output":"` + strings.Repeat("a", 400) + `","password":"secret"}`)
	var ids []uint64
	for range 10 {
		ids = append(ids, hub.Record(domain.StreamEvent{
			Type:   string(domain.BrokHostStatus),
			Source: "s1",
			Data:   payload,
		}))
	}

	hub.mu.Lock()
	ringBytesAfterRecord := hub.ringBytes
	ringCountAfterRecord := hub.ringCount
	oldestIdx := (hub.ringHead - hub.ringCount + sseRingCapacity) % sseRingCapacity
	oldestID := hub.ring[oldestIdx].ID
	// Verify evicted ring slots are explicitly nilled so GC can reclaim them.
	evictedSlot := (oldestIdx - 1 + sseRingCapacity) % sseRingCapacity
	evictedIsNil := hub.ring[evictedSlot] == nil
	hub.mu.Unlock()

	if ringBytesAfterRecord > hub.maxRingBytes {
		t.Fatalf("ringBytes %d exceeded budget %d", ringBytesAfterRecord, hub.maxRingBytes)
	}
	if ringCountAfterRecord >= len(ids) || oldestID <= ids[0] {
		t.Fatalf("expected oldest events evicted by byte budget: count=%d oldestID=%d firstID=%d", ringCountAfterRecord, oldestID, ids[0])
	}
	if !evictedIsNil {
		t.Fatalf("expected evicted ring slot %d to be nilled", evictedSlot)
	}

	// Replaying from an evicted ID triggers buffer_overflow resync cleanly.
	_, needResync, reason, gotOldest, gotLatest := hub.Replay(hub.formatEventID(ids[0]))
	if !needResync || reason != "buffer_overflow" || gotOldest != oldestID || gotLatest != ids[len(ids)-1] {
		t.Fatalf("expected buffer_overflow resync for evicted ID: need=%v reason=%q oldest=%d latest=%d", needResync, reason, gotOldest, gotLatest)
	}

	// Replaying right at oldestID-1 succeeds without resync.
	items, needResync, reason, _, _ := hub.Replay(hub.formatEventID(oldestID - 1))
	if needResync || reason != "" || len(items) != ringCountAfterRecord {
		t.Fatalf("expected clean replay from floor %d: len=%d need=%v reason=%q", oldestID-1, len(items), needResync, reason)
	}

	// Trigger lazy viewer + operator redaction on retained records; cached redacted slices
	// are accounted against maxRingBytes and evict older entries to stay within budget.
	for _, rec := range items {
		_ = rec.RedactedRaw()
		_ = rec.OperatorRedactedRaw()
	}

	hub.mu.Lock()
	ringBytesAfterRedact := hub.ringBytes
	ringCountAfterRedact := hub.ringCount
	hub.mu.Unlock()

	if ringBytesAfterRedact > hub.maxRingBytes {
		t.Fatalf("ringBytes %d exceeded budget %d after lazy redaction", ringBytesAfterRedact, hub.maxRingBytes)
	}
	if ringCountAfterRedact >= ringCountAfterRecord {
		t.Fatalf("expected lazy redaction caches to trigger further eviction: before=%d after=%d", ringCountAfterRecord, ringCountAfterRedact)
	}
}

func TestConfigSnapshot_FreesRawObjsAndRedactsLazily(t *testing.T) {
	type sentinel struct {
		Tag string `json:"tag"`
		pad [64]byte
	}
	collected := make(chan struct{})

	makeSnap := func() *configSnapshot {
		s := &sentinel{Tag: "gc-check"}
		runtime.AddCleanup(s, func(done chan struct{}) {
			close(done)
		}, collected)

		objs := map[string]any{
			"sentinel": s,
			"contacts": []domain.Contact{
				{Name: "bob"},
				{Name: "alice"},
			},
			"user_macros": map[string]any{
				"$USER1$": "/usr/lib/nagios/plugins",
				"$USER2$": "super-secret-macro",
			},
			"hosts": []map[string]any{
				{
					"host_name":     "web-01",
					"check_command": "check_db!user!bangsecret",
					"custom_vars": map[string]any{
						"_API_KEY": "secret-api-key",
						"_TEAM":    "platform",
					},
				},
			},
		}
		return newConfigSnapshot("hash-v1", objs)
	}

	snap := makeSnap()
	if snap.objs != nil {
		t.Fatal("expected configSnapshot.objs to be cleared to nil immediately upon creation")
	}

	// Verify objects inside the original objs graph are reclaimed by GC while snap remains live.
	deadline := time.Now().Add(3 * time.Second)
	for {
		runtime.GC()
		select {
		case <-collected:
			goto gcDone
		default:
			if time.Now().After(deadline) {
				runtime.KeepAlive(snap)
				t.Fatal("raw objs graph sentinel was NOT garbage-collected while configSnapshot stayed alive")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
gcDone:

	// Admin projection preserves raw secrets.
	adminBody, err := snap.marshalAdmin()
	if err != nil {
		t.Fatalf("marshalAdmin: %v", err)
	}
	if !strings.Contains(string(adminBody), "super-secret-macro") || !strings.Contains(string(adminBody), "secret-api-key") {
		t.Fatalf("expected adminBody to retain raw secrets, got: %s", string(adminBody))
	}

	// Contacts projection was serialized eagerly before clearing objs.
	contactsBody, err := snap.marshalContacts()
	if err != nil {
		t.Fatalf("marshalContacts: %v", err)
	}
	if string(contactsBody) != `["alice","bob"]` {
		t.Fatalf("unexpected contactsBody: %s", string(contactsBody))
	}

	// Redacted projection is computed lazily from adminBody and strips all secrets.
	if snap.redactedBody != nil {
		t.Fatal("expected redactedBody to be lazily computed, not populated eagerly")
	}
	redactedBody, err := snap.marshalRedacted()
	if err != nil {
		t.Fatalf("marshalRedacted: %v", err)
	}
	out := string(redactedBody)
	for _, secret := range []string{"super-secret-macro", "secret-api-key", "bangsecret"} {
		if strings.Contains(out, secret) {
			t.Fatalf("marshalRedacted leaked %q in %s", secret, out)
		}
	}
	for _, keep := range []string{"web-01", "platform"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("marshalRedacted lost benign field %q in %s", keep, out)
		}
	}
	runtime.KeepAlive(snap)
}

func TestComputeImpactGraph_OnlyConvertsKeptEdgesAndServerCloseOIDC(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h1", State: domain.HostDown, IsProblem: true})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h2", State: domain.HostUnreachable, IsImpact: true})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h3", State: domain.HostUnreachable, IsImpact: true})

	brk := &stubBroker{
		edges: []graph.Edge{
			{From: graph.HostNode("h1"), To: graph.HostNode("h2"), Kind: "host_dependency"},
			{From: graph.HostNode("h2"), To: graph.HostNode("h3"), Kind: "host_dependency"},
			{From: graph.HostNode("ghost-a"), To: graph.HostNode("ghost-b"), Kind: "host_dependency"},
		},
	}

	srv := NewServer(Options{
		Broker:    brk,
		Store:     st,
		JWTSecret: strings.Repeat("k", 32),
		OIDC:      &OIDCConfig{},
	})
	if !srv.oidc.ownsHTTPClient {
		t.Fatal("expected Server's default OIDC provider to own its internal HTTP client")
	}
	defer srv.Close()

	// 1. Unrooted graph must filter out edges referencing non-present nodes (ghost-a -> ghost-b).
	payload, err := srv.computeImpactGraph(ctx, "req-1", "", 2, 10)
	if err != nil {
		t.Fatalf("computeImpactGraph unrooted: %v", err)
	}
	var resp struct {
		Nodes []impactNodeDTO `json:"nodes"`
		Edges []impactEdgeDTO `json:"edges"`
	}
	if err := json.Unmarshal(payload.body, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Nodes) != 3 || len(resp.Edges) != 2 {
		t.Fatalf("expected 3 nodes and 2 kept edges (excluding ghost edge), got nodes=%d edges=%d", len(resp.Nodes), len(resp.Edges))
	}

	// 2. Rooted graph (root=h1, radius=1) builds adjacency once and keeps only h1->h2.
	rootedPayload, err := srv.computeImpactGraph(ctx, "req-2", "h1", 1, 10)
	if err != nil {
		t.Fatalf("computeImpactGraph rooted: %v", err)
	}
	resp.Nodes = nil
	resp.Edges = nil
	if err := json.Unmarshal(rootedPayload.body, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Nodes) != 2 || len(resp.Edges) != 1 || resp.Edges[0].From != "host:h1" || resp.Edges[0].To != "host:h2" {
		t.Fatalf("expected 2 nodes and 1 edge h1->h2, got nodes=%d edges=%+v", len(resp.Nodes), resp.Edges)
	}

	// Custom caller-supplied HTTP client must NOT be marked owned.
	customCli := &http.Client{}
	srvCustom := NewServer(Options{
		Store:     st,
		JWTSecret: strings.Repeat("m", 32),
		OIDC:      &OIDCConfig{HTTPClient: customCli},
	})
	if srvCustom.oidc.ownsHTTPClient {
		t.Fatal("expected caller-supplied OIDC HTTPClient not to be marked owned")
	}
	srvCustom.Close()
}

func TestMetricsEndpoint_IncludesGoRuntimeMetrics(t *testing.T) {
	st := memory.New()
	defer st.Close()
	srv := NewServer(Options{
		Store:     st,
		JWTSecret: strings.Repeat("m", 32),
	})
	defer srv.Close()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"go_goroutines ",
		"go_memstats_alloc_bytes ",
		"go_memstats_heap_inuse_bytes ",
		"go_gc_cycles_total ",
		"go_gc_gogc_percent ",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected /metrics to contain %q, got:\n%s", want, body)
		}
	}
}
