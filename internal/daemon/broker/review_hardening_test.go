// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestBroker_RejectsZeroSchedulerEpochWhenCurrentPositive(t *testing.T) {
	st := memory.New()
	d, err := New(Options{
		Name:   "broker-epoch",
		Token:  "tok",
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	d.mu.Lock()
	d.schedState["sched-1"] = schedIngestState{schedulerEpoch: 5}
	d.mu.Unlock()
	d.leaderEpoch.Store(3)

	h := d.Handler()

	// POST /rpc/config with SchedulerEpoch: 0 must fail closed with 409.
	cfgBody, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    3,
		SchedulerEpoch: 0,
	})
	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(cfgBody))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on /rpc/config with zero scheduler_epoch, got %d: %s", rec.Code, rec.Body.String())
	}

	// POST /rpc/retention with SchedulerEpoch: 0 must fail closed with 409.
	retBody, _ := json.Marshal(rpc.RetentionRequest{
		SchedulerName:  "sched-1",
		HostNames:      []string{"web-01"},
		LeaderEpoch:    3,
		SchedulerEpoch: 0,
	})
	req = httptest.NewRequest(http.MethodPost, "/rpc/retention", bytes.NewReader(retBody))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleScheduler))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on /rpc/retention with zero scheduler_epoch, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestBroker_HealthEndpointsRoleTokenAndGzip(t *testing.T) {
	const (
		sharedTok = "shared-tok"
		brokerTok = "broker-role-tok"
	)
	var (
		mu       sync.Mutex
		gotToken string
		gotEnc   string
	)
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotToken = r.Header.Get(rpc.TokenHeader)
		gotEnc = r.Header.Get("Content-Encoding")
		mu.Unlock()
		var req rpc.CommandRequest
		_ = rpc.DecodeJSON(r, &req)
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	defer sched.Close()

	st := newHAStore()
	d := mustNew(t, Options{
		Name:   "broker-health-role",
		Token:  sharedTok,
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RoleBroker): brokerTok,
			},
		},
	})
	h := d.Handler()

	// Unauthenticated /healthz and /readyz return 200 OK when initialized and store is healthy.
	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on unauthenticated %s, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	// Store ping error makes /readyz return 503 while /healthz stays 200.
	st.mu.Lock()
	st.pingErr = errors.New("db down")
	st.mu.Unlock()
	recReady := httptest.NewRecorder()
	h.ServeHTTP(recReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /readyz when store ping fails, got %d", recReady.Code)
	}
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz even when store ping fails, got %d", recHealth.Code)
	}
	st.mu.Lock()
	st.pingErr = nil
	st.mu.Unlock()

	// Outbound RPC uses per-role broker token and gzip-compresses large requests.
	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.mu.Unlock()
	if err := d.SendCommand(context.Background(), domain.ExternalCommand{
		Kind:     domain.CmdAddComment,
		HostName: "web-01",
		Author:   "ops",
		Comment:  strings.Repeat("large comment payload ", 120),
	}); err != nil {
		t.Fatalf("SendCommand: %v", err)
	}
	mu.Lock()
	tok, enc := gotToken, gotEnc
	mu.Unlock()
	if tok != brokerTok {
		t.Fatalf("expected outbound broker role token %q, got %q", brokerTok, tok)
	}
	if enc != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip on large broker RPC request, got %q", enc)
	}
}

type retryableBatchStore struct {
	*memory.Store
	mu          sync.Mutex
	batchSizes  []int
	returnErrFn func() error
}

func (s *retryableBatchStore) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	s.mu.Lock()
	s.batchSizes = append(s.batchSizes, len(broks))
	fn := s.returnErrFn
	s.mu.Unlock()
	if fn != nil {
		if err := fn(); err != nil {
			return err
		}
	}
	return s.Store.ApplyBroksBatchFenced(ctx, schedulerName, schedEpoch, ingestLeaseKey, ingestLeaseEpoch, broks, lastSeq)
}

func TestBroker_RetryableDBErrorNeverTriggersOneByOne(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p1, _ := json.Marshal(domain.HostStatus{Name: "h1", State: domain.HostUp, Output: "ok", UpdatedAt: now})
	p2, _ := json.Marshal(domain.HostStatus{Name: "h2", State: domain.HostUp, Output: "ok", UpdatedAt: now})
	p3, _ := json.Marshal(domain.HostStatus{Name: "h3", State: domain.HostUp, Output: "ok", UpdatedAt: now})

	broks := []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: p1},
		{Seq: 2, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: p2},
		{Seq: 3, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: p3},
	}
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Broks: broks, LastSeq: 3, SchedulerEpoch: 1})
	}))
	defer sched.Close()

	st := &retryableBatchStore{
		Store: memory.New(),
		returnErrFn: func() error {
			return fmt.Errorf("%w: connection reset by peer", store.ErrTransient)
		},
	}
	d := mustNew(t, Options{
		Name:   "broker-retryable",
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	sh, sp := hostPortOf(t, sched)
	ep := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}

	for range maxBrokRetries + 2 {
		d.drainSchedulerBroks(context.Background(), ep)
	}

	st.mu.Lock()
	sizes := append([]int(nil), st.batchSizes...)
	st.mu.Unlock()
	if len(sizes) != maxBrokRetries+2 {
		t.Fatalf("expected exactly %d batch calls (ZERO one-by-one fallbacks), got %d calls: %v", maxBrokRetries+2, len(sizes), sizes)
	}
	for i, sz := range sizes {
		if sz != 3 {
			t.Fatalf("call %d had batch size %d, expected full batch 3 (no ingestOneByOne)", i, sz)
		}
	}
	if d.DeadLettered() != 0 {
		t.Fatalf("retryable DB errors must never dead-letter broks, got %d", d.DeadLettered())
	}
}

func TestBroker_LocalSSEOverflowClosesSlowSubscriberAndOmitsPerfdata(t *testing.T) {
	now := time.Now().UTC()
	d := mustNew(t, Options{
		Name:   "broker-sse-overflow",
		Store:  memory.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	slowSub, cancelSlow := d.Subscribe()
	defer cancelSlow()
	fastSub, cancelFast := d.Subscribe()
	defer cancelFast()

	// BrokPerfdata must be consistently omitted from local SSE fanout too.
	d.publish(StreamEvent{Type: string(domain.BrokPerfdata), Source: "sched-1", Timestamp: now})
	select {
	case ev := <-fastSub:
		t.Fatalf("expected BrokPerfdata omitted from local SSE, got %+v", ev)
	default:
	}

	// Drain fastSub concurrently while letting slowSub overflow its 1024-event channel.
	var fastCount atomic.Int64
	fastDone := make(chan struct{})
	go func() {
		defer close(fastDone)
		for range 1030 {
			if _, ok := <-fastSub; !ok {
				return
			}
			fastCount.Add(1)
		}
	}()

	for i := range 1030 {
		d.publish(StreamEvent{
			Type:      string(domain.BrokHostStatus),
			Source:    "sched-1",
			Timestamp: now,
			Data:      json.RawMessage(fmt.Sprintf(`{"seq":%d}`, i)),
		})
	}

	select {
	case <-fastDone:
	case <-time.After(2 * time.Second):
		t.Fatal("fast subscriber timed out draining events")
	}
	if fastCount.Load() != 1030 {
		t.Fatalf("expected fast subscriber to receive all 1030 events, got %d", fastCount.Load())
	}
	if d.DroppedLocalSSE() == 0 {
		t.Fatal("expected DroppedLocalSSE > 0 after slow subscriber overflow")
	}

	// Drain buffered items from slowSub and verify it is closed cleanly (signaling resync).
	drained := 0
	closed := false
	for range 1030 {
		if _, ok := <-slowSub; !ok {
			closed = true
			break
		}
		drained++
	}
	if !closed {
		t.Fatalf("expected overflowing slow subscriber channel to be closed for resync (drained=%d)", drained)
	}
}

func TestBroker_DrainForShutdownAndWaitParam(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	initPayload, _ := json.Marshal(domain.HostStatus{
		Name: "init-host", State: domain.HostUp, Output: "initial", UpdatedAt: now,
	})
	hostPayload, _ := json.Marshal(domain.HostStatus{
		Name: "drain-host", State: domain.HostUp, Output: "flushed", UpdatedAt: now,
	})
	var (
		mu       sync.Mutex
		seenWait []string
		serve2   atomic.Bool
	)
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		mu.Lock()
		seenWait = append(seenWait, r.URL.Query().Get("wait"))
		mu.Unlock()
		if after == "0" {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				Broks:          []domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: initPayload}},
				LastSeq:        1,
				SchedulerEpoch: 1,
			})
			return
		}
		if !serve2.Load() {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 1, SchedulerEpoch: 1})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:          []domain.Brok{{Seq: 2, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: hostPayload}},
			LastSeq:        2,
			SchedulerEpoch: 1,
		})
	}))
	defer sched.Close()

	st := memory.New()
	d := mustNew(t, Options{
		Name:              "broker-drain-shutdown",
		PollInterval:      120 * time.Millisecond,
		Store:             st,
		RetentionInterval: -1,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.active = true
	d.configPushed = true
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()

	// Wait until poller has completed initial cold_start (seq 1) and an idle poll with ?wait=120ms.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seenWait)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	waits := append([]string(nil), seenWait...)
	mu.Unlock()
	foundWait := false
	for _, w := range waits {
		if w == "120ms" {
			foundWait = true
			break
		}
	}
	if !foundWait {
		cancel()
		<-runDone
		t.Fatalf("expected FetchBroksWithWait to pass ?wait=120ms after cold start, got %v", waits)
	}

	// Publish a last-second brok and invoke DrainForShutdown before canceling Run.
	serve2.Store(true)
	if err := d.DrainForShutdown(context.Background(), 2*time.Second); err != nil {
		cancel()
		<-runDone
		t.Fatalf("DrainForShutdown: %v", err)
	}

	// /readyz must now report 503 (draining).
	recReady := httptest.NewRecorder()
	d.Handler().ServeHTTP(recReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recReady.Code != http.StatusServiceUnavailable {
		cancel()
		<-runDone
		t.Fatalf("expected /readyz 503 after DrainForShutdown, got %d", recReady.Code)
	}

	h, err := st.GetHost(context.Background(), "drain-host")
	if err != nil || h.Output != "flushed" {
		cancel()
		<-runDone
		t.Fatalf("expected DrainForShutdown to flush final brok, got %+v err=%v", h, err)
	}

	cancel()
	<-runDone
}

func TestBroker_ReleaseLeaseSerializesWithInFlightDrainAndDoesNotResurrectHeldLease(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	hostPayload, _ := json.Marshal(domain.HostStatus{
		Name: "in-flight-host", State: domain.HostUp, Output: "persisted", UpdatedAt: now,
	})

	inFetch := make(chan struct{})
	releaseFetch := make(chan struct{})
	var fetchOnce sync.Once
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetchOnce.Do(func() {
			close(inFetch)
			<-releaseFetch
		})
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:          []domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: hostPayload}},
			LastSeq:        1,
			SchedulerEpoch: 1,
		})
	}))
	defer sched.Close()

	st := newHAStore()
	d := mustNew(t, Options{
		Name:   "broker-release-serialize",
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	sh, sp := hostPortOf(t, sched)
	ep := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}
	schedLock := d.schedulerLock(ep.Name)

	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		d.drainSchedulerBroks(context.Background(), ep)
	}()

	select {
	case <-inFetch:
	case <-time.After(2 * time.Second):
		t.Fatal("drainSchedulerBroks never entered FetchBroks")
	}

	// Start concurrent releaseSchedulerLease while drainSchedulerBroks is mid-cycle holding schedLock.
	relDone := make(chan struct{})
	go func() {
		defer close(relDone)
		d.releaseSchedulerLease(context.Background(), ep.Name, schedLock)
	}()

	// Release must wait behind schedLock — lease must NOT be released out from under the in-flight flush.
	select {
	case <-relDone:
		t.Fatal("releaseSchedulerLease returned while drainSchedulerBroks still held schedLock")
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := st.GetLease(context.Background(), "broker:ingest:sched-1"); err != nil {
		t.Fatalf("expected lease to remain held during in-flight drain, got err=%v", err)
	}

	// Unblock FetchBroks: in-flight drain persists brok 1 with valid lease, then release clears state and releases DB lease.
	close(releaseFetch)
	select {
	case <-drainDone:
	case <-time.After(2 * time.Second):
		t.Fatal("drainSchedulerBroks did not finish")
	}
	select {
	case <-relDone:
	case <-time.After(2 * time.Second):
		t.Fatal("releaseSchedulerLease did not finish")
	}

	h, err := st.GetHost(context.Background(), "in-flight-host")
	if err != nil || h.Output != "persisted" {
		t.Fatalf("expected in-flight drain brok persisted under lease, got %+v err=%v", h, err)
	}
	if _, err := st.GetLease(context.Background(), "broker:ingest:sched-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected DB lease released after drain completed, got err=%v", err)
	}
	d.mu.RLock()
	stAfter := d.schedState[ep.Name]
	d.mu.RUnlock()
	if stAfter.heldLease != "" {
		t.Fatalf("expected heldLease cleared and not resurrected, got %+v", stAfter)
	}
}
