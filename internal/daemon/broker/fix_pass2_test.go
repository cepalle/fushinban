// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func testHostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	h, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("Atoi: %v", err)
	}
	return h, port
}

func TestBroker_PushConfigClonesHostRoutes(t *testing.T) {
	d, err := New(Options{
		Name:   "brk-clone",
		Token:  "tok",
		Store:  memory.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	reqRoutes := map[string]string{"h1": "http://127.0.0.1:9001"}
	body, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:  "cfg1",
		Active:      true,
		LeaderEpoch: 1,
		Peers:       rpc.PeerDirectory{HostRoutes: reqRoutes},
	})
	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(body))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	reqRoutes["h1"] = "http://mutated"
	d.mu.RLock()
	got := d.hostRoutes["h1"]
	d.mu.RUnlock()
	if got != "http://127.0.0.1:9001" {
		t.Fatalf("expected cloned hostRoutes, got %q", got)
	}
}

func TestBroker_IngestorEpochZeroRejectedAndEmptyBatchUpdatesEpoch(t *testing.T) {
	var call atomic.Int32
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := call.Add(1)
		switch n {
		case 1:
			// Epoch 0 when curEpoch > 0 must be rejected without calling store.
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        10,
				SchedulerEpoch: 0,
				Broks:          []domain.Brok{{Seq: 10, Type: domain.BrokHostStatus}},
			})
		case 2:
			// Empty batch with bumped epoch must update d.schedulerEpoch and force after=0.
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        5,
				SchedulerEpoch: 7,
			})
		default:
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        0,
				SchedulerEpoch: 7,
			})
		}
	}))
	defer schedSrv.Close()
	sh, sp := testHostPort(t, schedSrv)

	d, err := New(Options{
		Name:   "brk-ing",
		Store:  memory.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.schedState["sched-1"] = schedIngestState{
		schedulerEpoch: 5,
		lastSeq:        5,
		cursorLoaded:   true,
	}
	d.mu.Unlock()

	ep := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}
	d.drainSchedulerBroks(context.Background(), ep)
	if got := d.processed.Load(); got != 0 {
		t.Fatalf("expected epoch=0 brok batch rejected, processed=%d", got)
	}

	d.drainSchedulerBroks(context.Background(), ep)
	d.mu.RLock()
	st := d.schedState["sched-1"]
	d.mu.RUnlock()
	gotEpoch := st.schedulerEpoch
	gotSeq := st.lastSeq
	if gotEpoch != 7 || gotSeq != 0 {
		t.Fatalf("expected empty batch epoch advance to update epoch=7 seq=0, got epoch=%d seq=%d", gotEpoch, gotSeq)
	}
	if call.Load() != 3 {
		t.Fatalf("expected exactly 3 FetchBroks calls (no maxRounds spin), got %d", call.Load())
	}
}

func TestBroker_SubmitPassiveTriesAlternateReceiverAndFallsBackToScheduler(t *testing.T) {
	var recv1Calls, recv2Calls, schedCalls atomic.Int32
	recv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		recv1Calls.Add(1)
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "down"})
	}))
	defer recv1.Close()
	recv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := recv2Calls.Add(1)
		if n == 1 {
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "down"})
	}))
	defer recv2.Close()
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		schedCalls.Add(1)
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	defer sched.Close()

	r1h, r1p := testHostPort(t, recv1)
	r2h, r2p := testHostPort(t, recv2)
	sh, sp := testHostPort(t, sched)

	d, err := New(Options{
		Name:   "brk-passive",
		Token:  "tok",
		Store:  memory.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.receivers = []rpc.PeerEndpoint{
		{Name: "r1", Role: domain.RoleReceiver, Address: r1h, Port: r1p, Active: true},
		{Name: "r2", Role: domain.RoleReceiver, Address: r2h, Port: r2p, Active: true},
	}
	d.schedulers = []rpc.PeerEndpoint{
		{Name: "s1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true},
	}
	d.mu.Unlock()

	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{HostName: "h1", ExitCode: 0, Output: "OK"}); err != nil {
		t.Fatalf("expected failover to receiver 2, got %v", err)
	}
	if recv1Calls.Load() != 1 || recv2Calls.Load() != 1 || schedCalls.Load() != 0 {
		t.Fatalf("unexpected calls r1=%d r2=%d sched=%d", recv1Calls.Load(), recv2Calls.Load(), schedCalls.Load())
	}

	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{HostName: "h1", ExitCode: 0, Output: "OK"}); err != nil {
		t.Fatalf("expected fallback to scheduler, got %v", err)
	}
	if schedCalls.Load() != 1 {
		t.Fatalf("expected scheduler fallback call=1, got %d", schedCalls.Load())
	}
}

func TestBroker_GetTopologyNilStoreAndCacheCloning(t *testing.T) {
	dNil, err := New(Options{
		Name:   "brk-nil-store",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dNil.GetTopology(context.Background()); err == nil {
		t.Fatal("expected error when store is nil in GetTopology")
	}

	arb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/impact-graph":
			rpc.WriteJSON(w, http.StatusOK, map[string]any{
				"edges": []graph.Edge{{From: graph.HostNode("a"), To: graph.HostNode("b"), Kind: domain.EdgeKindParent}},
			})
		case "/rpc/config-objects":
			rpc.WriteJSON(w, http.StatusOK, map[string]any{
				"hosts": []any{map[string]any{"name": "h1"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer arb.Close()

	d, err := New(Options{
		Name:       "brk-cache",
		ArbiterURL: arb.URL,
		Store:      memory.New(),
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.configHash = "h1"
	d.mu.Unlock()

	edges1, err := d.GetEdges(context.Background())
	if err != nil || len(edges1) != 1 {
		t.Fatalf("GetEdges: edges=%v err=%v", edges1, err)
	}
	edges1[0].From = graph.HostNode("mutated")
	edges2, err := d.GetEdges(context.Background())
	if err != nil || edges2[0].From != graph.HostNode("a") {
		t.Fatalf("expected cloned edges cache, got %v err=%v", edges2, err)
	}

	objs1, err := d.GetConfigObjects(context.Background())
	if err != nil {
		t.Fatalf("GetConfigObjects: %v", err)
	}
	objs1["hosts"].([]any)[0].(map[string]any)["name"] = "mutated"
	objs2, err := d.GetConfigObjects(context.Background())
	if err != nil {
		t.Fatalf("GetConfigObjects second call: %v", err)
	}
	if objs2["hosts"].([]any)[0].(map[string]any)["name"] != "h1" {
		t.Fatalf("expected cloned config objects cache, got %+v", objs2)
	}
}

type orderTrackingLeaseStore struct {
	*memory.Store
	mu     sync.Mutex
	events []string
	held   bool
}

func (s *orderTrackingLeaseStore) AcquireOrRenewLease(_ context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "acquire")
	s.held = true
	return store.Lease{Key: key, Holder: holder, Epoch: 1, ExpiresAt: time.Now().Add(ttl)}, true, nil
}

func (s *orderTrackingLeaseStore) ReleaseLease(_ context.Context, _, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "release")
	s.held = false
	return nil
}

func (s *orderTrackingLeaseStore) GetLease(_ context.Context, _ string) (*store.Lease, error) {
	return nil, store.ErrNotFound
}

func TestBroker_ReactivationWaitsForDrainingPollerBeforeReacquiringLease(t *testing.T) {
	var fetchCalls atomic.Int32
	inFinalDrain := make(chan struct{})
	releaseDrain := make(chan struct{})
	var closeOnce sync.Once
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fetchCalls.Add(1) >= 2 {
			closeOnce.Do(func() { close(inFinalDrain) })
			<-releaseDrain
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 0, SchedulerEpoch: 1})
	}))
	defer schedSrv.Close()
	sh, sp := testHostPort(t, schedSrv)

	ls := &orderTrackingLeaseStore{Store: memory.New()}
	d, err := New(Options{
		Name:   "brk-drain-order",
		Store:  ls,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ep := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}
	d.mu.Lock()
	d.active = true
	d.configPushed = true
	d.schedulers = []rpc.PeerEndpoint{ep}
	d.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()

	// Wait until the initial poller is blocked in a FetchBroks call.
	select {
	case <-inFinalDrain:
	case <-time.After(2 * time.Second):
		t.Fatal("initial poller never reached FetchBroks")
	}

	// Deactivate, wait a moment for reconcile to enter stopWithFinalDrain, then reactivate
	// while the old poller is still blocked in its final drain.
	d.mu.Lock()
	d.schedulers = nil
	d.mu.Unlock()
	d.signalSchedulersChanged()
	time.Sleep(40 * time.Millisecond)

	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{ep}
	d.mu.Unlock()
	d.signalSchedulersChanged()
	time.Sleep(40 * time.Millisecond)

	// Unblock old poller's final drain and wait until new poller re-acquires after release.
	close(releaseDrain)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ls.mu.Lock()
		held := ls.held
		hasRelThenAcq := false
		for i := 0; i+1 < len(ls.events); i++ {
			if ls.events[i] == "release" && ls.events[i+1] == "acquire" {
				hasRelThenAcq = true
				break
			}
		}
		ls.mu.Unlock()
		if held && hasRelThenAcq {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	ls.mu.Lock()
	held := ls.held
	events := append([]string(nil), ls.events...)
	ls.mu.Unlock()

	cancel()
	<-done

	if !held {
		t.Fatalf("expected active reactivated poller to hold lease after old drain exited; events=%v", events)
	}
	relIdx := -1
	for i, ev := range events {
		if ev == "release" {
			relIdx = i
			break
		}
	}
	if relIdx == -1 || relIdx == len(events)-1 {
		t.Fatalf("expected release followed by reactivation acquire, got events=%v", events)
	}
}
