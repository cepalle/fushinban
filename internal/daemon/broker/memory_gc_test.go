// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestBroker_PublishCompactsLocalInitialSyncAndEmitsPeerResync(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := memory.New()

	d := mustNew(t, Options{
		Name:   "broker-init-compact",
		Store:  st,
		Logger: discard,
	})
	sub, unsub := d.Subscribe()
	defer unsub()

	hugeHosts := make([]domain.HostStatus, 100)
	for i := range hugeHosts {
		hugeHosts[i] = domain.HostStatus{
			Name:      fmt.Sprintf("host-%03d", i),
			Output:    strings.Repeat("large-output-", 50),
			UpdatedAt: now,
		}
	}
	hugePayload, err := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts:         hugeHosts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hugePayload) < 32<<10 {
		t.Fatalf("expected large initial_sync payload, got %d bytes", len(hugePayload))
	}

	d.publish(StreamEvent{
		Type:      string(domain.BrokInitialSync),
		Source:    "sched-1",
		Timestamp: now,
		Data:      hugePayload,
	})

	// Local SSE subscriber keeps Type=BrokInitialSync, but Data is compacted to a tiny marker.
	select {
	case ev := <-sub:
		if ev.Type != string(domain.BrokInitialSync) {
			t.Fatalf("expected local SSE type=%q, got %q", domain.BrokInitialSync, ev.Type)
		}
		if len(ev.Data) >= 256 {
			t.Fatalf("expected compact local SSE initial_sync marker (<256B), got %d bytes: %s", len(ev.Data), string(ev.Data))
		}
		var marker map[string]any
		if err := json.Unmarshal(ev.Data, &marker); err != nil {
			t.Fatalf("invalid local initial_sync marker JSON: %v", err)
		}
		if marker["reason"] != "initial_sync" || marker["origin"] != d.instanceID {
			t.Fatalf("unexpected local initial_sync marker: %+v", marker)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for local SSE initial_sync event")
	}

	// Peer EventBus queue still receives Type="resync_object" with the same compact marker.
	select {
	case busEv := <-d.busQueue:
		if busEv.Type != "resync_object" {
			t.Fatalf("expected peer busQueue type=resync_object, got %q", busEv.Type)
		}
		if len(busEv.Data) >= 256 {
			t.Fatalf("expected compact peer resync_object marker, got %d bytes", len(busEv.Data))
		}
		var marker map[string]any
		if err := json.Unmarshal(busEv.Data, &marker); err != nil {
			t.Fatalf("invalid peer marker JSON: %v", err)
		}
		if marker["reason"] != "initial_sync" || marker["origin"] != d.instanceID {
			t.Fatalf("unexpected peer marker: %+v", marker)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for busQueue resync_object")
	}
}

func TestBroker_HandlePushConfigInvalidatesCachesAndCompactConfigBytes(t *testing.T) {
	const tok = "cache-inv-tok"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var cfgHits, edgeHits atomic.Int32
	arb := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "arb-1", Role: domain.RoleArbiter, Active: true, Healthy: true},
			})
		case "/rpc/config-objects":
			n := cfgHits.Add(1)
			// Return pretty-printed JSON to confirm compact caching.
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, "{\n  \"version\": %d,\n  \"hosts\": [\n    {\"name\": \"web-01\"}\n  ]\n}\n", n)
		case "/rpc/impact-graph":
			edgeHits.Add(1)
			rpc.WriteJSON(w, http.StatusOK, map[string]any{
				"edges": []graph.Edge{{From: graph.HostNode("gw"), To: graph.HostNode("web-01")}},
			})
		default:
			http.NotFound(w, r)
		}
	})))
	defer arb.Close()

	d := mustNew(t, Options{
		Name:       "broker-cache-inv",
		Token:      tok,
		ArbiterURL: arb.URL,
		Store:      memory.New(),
		Logger:     discard,
	})
	h := d.Handler()

	push := func(hash string, active bool) {
		t.Helper()
		body, _ := json.Marshal(rpc.PushConfigRequest{
			ConfigHash:  hash,
			Active:      active,
			LeaderEpoch: 1,
		})
		req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(body))
		req.Header.Set(rpc.TokenHeader, tok)
		req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PushConfig(hash=%s, active=%v): status=%d body=%s", hash, active, rec.Code, rec.Body.String())
		}
	}

	ctx := context.Background()
	push("hash-1", true)

	objs1, err := d.GetConfigObjects(ctx)
	if err != nil || objs1["version"] != float64(1) {
		t.Fatalf("GetConfigObjects #1: %+v err=%v", objs1, err)
	}
	if _, err := d.GetEdges(ctx); err != nil {
		t.Fatalf("GetEdges #1: %v", err)
	}

	// Verify cached config bytes are compact (no newlines/indentation) and cached hit does not refetch.
	d.mu.RLock()
	cachedBytes := d.cfgCache
	cachedHash := d.cfgCacheHash
	d.mu.RUnlock()
	if cachedHash != "hash-1" || len(cachedBytes) == 0 || bytes.Contains(cachedBytes, []byte("\n")) {
		t.Fatalf("expected compact raw JSON cached for hash-1, got hash=%q bytes=%q", cachedHash, string(cachedBytes))
	}
	if objs1b, err := d.GetConfigObjects(ctx); err != nil || objs1b["version"] != float64(1) || cfgHits.Load() != 1 {
		t.Fatalf("expected cache hit on same hash, got objs=%+v err=%v hits=%d", objs1b, err, cfgHits.Load())
	}

	// Same hash + active=true keeps caches intact.
	push("hash-1", true)
	d.mu.RLock()
	if len(d.cfgCache) == 0 || len(d.edgesCache) == 0 {
		d.mu.RUnlock()
		t.Fatal("expected caches preserved when configHash unchanged and active=true")
	}
	d.mu.RUnlock()

	// Hash change invalidates both cfgCache and edgesCache immediately.
	push("hash-2", true)
	d.mu.RLock()
	if d.cfgCache != nil || d.cfgCacheHash != "" || d.edgesCache != nil || d.edgesCacheHash != "" {
		d.mu.RUnlock()
		t.Fatalf("expected caches cleared on hash change, got cfg=%d(%q) edges=%d(%q)",
			len(d.cfgCache), d.cfgCacheHash, len(d.edgesCache), d.edgesCacheHash)
	}
	d.mu.RUnlock()

	objs2, err := d.GetConfigObjects(ctx)
	if err != nil || objs2["version"] != float64(2) || cfgHits.Load() != 2 {
		t.Fatalf("expected fresh fetch after hash change, got objs=%+v err=%v hits=%d", objs2, err, cfgHits.Load())
	}
	if _, err := d.GetEdges(ctx); err != nil || edgeHits.Load() != 2 {
		t.Fatalf("expected fresh edges fetch after hash change, err=%v hits=%d", err, edgeHits.Load())
	}

	// Standby transition (active=false) clears both caches even when configHash is unchanged.
	push("hash-2", false)
	d.mu.RLock()
	if d.cfgCache != nil || d.cfgCacheHash != "" || d.edgesCache != nil || d.edgesCacheHash != "" {
		d.mu.RUnlock()
		t.Fatalf("expected caches cleared on standby push, got cfg=%d(%q) edges=%d(%q)",
			len(d.cfgCache), d.cfgCacheHash, len(d.edgesCache), d.edgesCacheHash)
	}
	d.mu.RUnlock()
}

func TestBroker_ModuleByteBudgetDropsExcessAndRecoversAfterDrain(t *testing.T) {
	now := time.Now().UTC()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var handled atomic.Int32

	slow := newRecordingModule("slow-budget")
	slow.onHandle = func(ctx context.Context, _ []domain.Brok) error {
		if handled.Add(1) == 1 {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		select {
		case slow.gotCh <- struct{}{}:
		default:
		}
		return nil
	}

	d := mustNew(t, Options{
		Name:   "broker-mod-budget",
		Store:  memory.New(),
		Logger: discard,
		Modules: []BrokerModule{
			slow,
		},
	})
	defer d.CloseModules()

	// Tighten byte budget on the runner to test deterministic enforcement without allocating >32 MiB.
	d.modMu.Lock()
	runner := d.modules["slow-budget"]
	runner.maxQueuedBytes = 2048
	d.modMu.Unlock()

	makeBatch := func(payloadLen int) []domain.Brok {
		return []domain.Brok{{
			Seq:       1,
			Type:      domain.BrokHostStatus,
			Timestamp: now,
			Source:    "sched-1",
			Payload:   json.RawMessage(`{"o":"` + strings.Repeat("A", payloadLen) + `"}`),
		}}
	}

	// Batch 1 is popped immediately and blocks in HandleBroks (queuedBytes returns to 0 on pop).
	d.dispatchModules(makeBatch(600))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for module worker to start first batch")
	}

	// Wait briefly so runner.run has decremented queuedBytes after pop.
	deadline := time.Now().Add(time.Second)
	for runner.queuedBytes.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Each batch is ~900 bytes (750 payload + source + 128 overhead).
	// Budget is 2048 bytes -> 2 batches fit queued (~1800B), 3rd & 4th must be dropped by byte budget!
	d.dispatchModules(makeBatch(750))
	d.dispatchModules(makeBatch(750))
	d.dispatchModules(makeBatch(750))
	d.dispatchModules(makeBatch(750))

	if got := runner.dropped.Load(); got != 2 {
		t.Fatalf("expected 2 batches dropped by byte budget, got %d (queuedBytes=%d)", got, runner.queuedBytes.Load())
	}
	if got := d.DroppedDispatch(); got != 2 {
		t.Fatalf("expected daemon dispatchDropped=2, got %d", got)
	}
	if qb := runner.queuedBytes.Load(); qb <= 0 || qb > 2048 {
		t.Fatalf("expected queuedBytes within (0, 2048], got %d", qb)
	}

	// Release slow handler -> queued batches drain, queuedBytes returns to 0, and new batch is accepted!
	close(release)
	for range 3 {
		select {
		case <-slow.gotCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for drained batches (handled=%d)", handled.Load())
		}
	}
	deadline = time.Now().Add(time.Second)
	for runner.queuedBytes.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if qb := runner.queuedBytes.Load(); qb != 0 {
		t.Fatalf("expected queuedBytes=0 after drain, got %d", qb)
	}

	d.dispatchModules(makeBatch(750))
	select {
	case <-slow.gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected module to accept new batch after draining below byte budget")
	}
	if runner.dropped.Load() != 2 {
		t.Fatalf("expected no additional drop after drain, got %d", runner.dropped.Load())
	}
}

func TestBroker_IngestWatchUnknownBrokMapCapped(t *testing.T) {
	var w ingestWatch
	logged := 0
	for i := range 120 {
		if w.firstUnknown(domain.BrokType(fmt.Sprintf("unknown_type_%03d", i))) {
			logged++
		}
	}
	if logged != maxTrackedUnknownBrokTypes {
		t.Fatalf("expected exactly %d firstUnknown true results, got %d", maxTrackedUnknownBrokTypes, logged)
	}
	w.mu.Lock()
	n := len(w.unknown)
	w.mu.Unlock()
	if n != maxTrackedUnknownBrokTypes {
		t.Fatalf("expected ingestWatch.unknown capped at %d, got %d", maxTrackedUnknownBrokTypes, n)
	}
}
