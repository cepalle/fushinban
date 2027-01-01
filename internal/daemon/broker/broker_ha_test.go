// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// haStore wraps memory.Store with LeaseStore, BrokCursorStore, BrokBatchStore,
// and FencedStateStore for thorough HA unit & race testing.
type haStore struct {
	*memory.Store

	mu             sync.Mutex
	leases         map[string]store.Lease
	leaseEpochs    map[string]int64
	releasedKeys   []string
	cursors        map[string]store.BrokCursor
	schedEpochs    map[string]int64
	batchCalls     int
	batchBrokSizes []int
	fencedCalls    int
	cursorSaves    int

	pingErr         error
	upsertDaemonErr error
	applyBrokHook   func(ctx context.Context, b domain.Brok) error
	saveCursorErr   error
	publishErr      error
	publishDelay    time.Duration
	publishPayloads [][]byte
}

func newHAStore() *haStore {
	return &haStore{
		Store:       memory.New(),
		leases:      make(map[string]store.Lease),
		leaseEpochs: make(map[string]int64),
		cursors:     make(map[string]store.BrokCursor),
		schedEpochs: make(map[string]int64),
	}
}

var (
	_ store.LeaseStore       = (*haStore)(nil)
	_ store.BrokCursorStore  = (*haStore)(nil)
	_ store.BrokBatchStore   = (*haStore)(nil)
	_ store.FencedStateStore = (*haStore)(nil)
)

func (s *haStore) Ping(ctx context.Context) error {
	s.mu.Lock()
	err := s.pingErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Store.Ping(ctx)
}

func (s *haStore) UpsertDaemon(ctx context.Context, dm domain.DaemonInfo) error {
	s.mu.Lock()
	err := s.upsertDaemonErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Store.UpsertDaemon(ctx, dm)
}

func (s *haStore) ApplyBrok(ctx context.Context, b domain.Brok) error {
	s.mu.Lock()
	hook := s.applyBrokHook
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, b); err != nil {
			return err
		}
	}
	return s.Store.ApplyBrok(ctx, b)
}

func (s *haStore) PublishEvent(ctx context.Context, payload []byte) error {
	s.mu.Lock()
	delay := s.publishDelay
	pubErr := s.publishErr
	s.publishPayloads = append(s.publishPayloads, append([]byte(nil), payload...))
	s.mu.Unlock()
	if delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	if pubErr != nil {
		return pubErr
	}
	return s.Store.PublishEvent(ctx, payload)
}

func (s *haStore) AcquireOrRenewLease(_ context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	cur, ok := s.leases[key]
	if ok && cur.Holder != holder && cur.ExpiresAt.After(now) {
		return cur, false, nil
	}
	epoch := cur.Epoch
	if !ok || cur.Holder != holder {
		s.leaseEpochs[key]++
		epoch = s.leaseEpochs[key]
	}
	next := store.Lease{
		Key:       key,
		Holder:    holder,
		Epoch:     epoch,
		ExpiresAt: now.Add(ttl),
	}
	s.leases[key] = next
	return next, true, nil
}

func (s *haStore) ReleaseLease(_ context.Context, key, holder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.leases[key]
	if ok && cur.Holder == holder {
		delete(s.leases, key)
		s.releasedKeys = append(s.releasedKeys, key)
	}
	return nil
}

func (s *haStore) GetLease(_ context.Context, key string) (*store.Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.leases[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cur
	return &cp, nil
}

func (s *haStore) GetBrokCursor(_ context.Context, schedulerName string) (*store.BrokCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.cursors[schedulerName]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cur
	return &cp, nil
}

func (s *haStore) SaveBrokCursor(_ context.Context, cursor store.BrokCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveCursorErr != nil {
		return s.saveCursorErr
	}
	if cur, ok := s.cursors[cursor.SchedulerName]; ok && cur.SchedulerEpoch > 0 && cursor.SchedulerEpoch > 0 && cursor.SchedulerEpoch < cur.SchedulerEpoch {
		return store.ErrStaleEpoch
	}
	s.cursorSaves++
	s.cursors[cursor.SchedulerName] = cursor
	if cursor.SchedulerEpoch > s.schedEpochs[cursor.SchedulerName] {
		s.schedEpochs[cursor.SchedulerName] = cursor.SchedulerEpoch
	}
	return nil
}

func (s *haStore) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	for _, b := range broks {
		if err := s.ApplyBrok(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

func (s *haStore) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	if ingestLeaseKey != "" {
		s.mu.Lock()
		cur, ok := s.leases[ingestLeaseKey]
		s.mu.Unlock()
		if !ok || !cur.ExpiresAt.After(time.Now().UTC()) || cur.Epoch != ingestLeaseEpoch {
			return store.ErrLeaseNotHeld
		}
	}
	return s.ApplyBroksBatchWithCursor(ctx, schedulerName, schedEpoch, broks, lastSeq)
}

func (s *haStore) ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error {
	s.mu.Lock()
	s.batchCalls++
	s.batchBrokSizes = append(s.batchBrokSizes, len(broks))
	cur, hasCur := s.cursors[schedulerName]
	if hasCur && cur.SchedulerEpoch > 0 && epoch > 0 && epoch < cur.SchedulerEpoch {
		s.mu.Unlock()
		return store.ErrStaleEpoch
	}
	s.mu.Unlock()

	// Validate all payloads up front so failed batches roll back atomically like a real DB transaction.
	for _, b := range broks {
		if b.Type == domain.BrokHostStatus {
			var h domain.HostStatus
			if err := json.Unmarshal(b.Payload, &h); err != nil {
				return err
			}
		}
	}

	for _, b := range broks {
		if err := s.ApplyBrok(ctx, b); err != nil {
			return err
		}
	}

	s.mu.Lock()
	nextEpoch := max(epoch, s.schedEpochs[schedulerName])
	s.schedEpochs[schedulerName] = nextEpoch
	s.cursors[schedulerName] = store.BrokCursor{
		SchedulerName:  schedulerName,
		SchedulerEpoch: nextEpoch,
		LastSeq:        lastSeq,
		UpdatedAt:      time.Now().UTC(),
	}
	s.mu.Unlock()
	return nil
}

func (s *haStore) SyncSchedulerStateFenced(ctx context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	s.mu.Lock()
	s.fencedCalls++
	if cur := s.schedEpochs[schedulerName]; cur > 0 && epoch < cur {
		s.mu.Unlock()
		return store.ErrStaleEpoch
	}
	s.schedEpochs[schedulerName] = epoch
	s.mu.Unlock()
	return s.SyncSchedulerState(ctx, schedulerName, hosts, services)
}

func TestBroker_FailClosedTLSAndRoleHeader(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Missing key file when cert file is set -> must fail closed.
	if brk, err := New(Options{
		Name:   "broker-bad-tls-1",
		TLS:    rpc.TLSConfig{CertFile: filepath.Join(t.TempDir(), "missing.crt")},
		Store:  memory.New(),
		Logger: discard,
	}); err == nil || brk != nil {
		t.Fatalf("expected fail-closed error for incomplete mTLS config, got brk=%v err=%v", brk, err)
	}

	// 2. Nonexistent CA file -> must fail closed (never fall back to plaintext HTTP).
	if brk, err := New(Options{
		Name:   "broker-bad-tls-2",
		TLS:    rpc.TLSConfig{CAFile: filepath.Join(t.TempDir(), "nonexistent-ca.pem")},
		Store:  memory.New(),
		Logger: discard,
	}); err == nil || brk != nil {
		t.Fatalf("expected fail-closed error for missing CA file, got brk=%v err=%v", brk, err)
	}

	// 3. Valid client must set X-Fushinban-Role: broker on outgoing RPCs.
	const tok = "role-tok"
	var gotRole atomic.Value
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRole.Store(r.Header.Get(rpc.RoleHeader))
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 0})
	})))
	defer schedSrv.Close()

	brk := mustNew(t, Options{Name: "broker-role", Token: tok, Store: memory.New(), Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-role",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	brk.pollBroks(context.Background())
	if role, _ := gotRole.Load().(string); role != string(domain.RoleBroker) {
		t.Fatalf("expected outgoing X-Fushinban-Role=%q, got %q", domain.RoleBroker, role)
	}
}

func TestBroker_SingleIngestorLeaseElectionAndTakeover(t *testing.T) {
	const tok = "ha-lease-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	mkHostBrok := func(seq uint64, output string) domain.Brok {
		p, _ := json.Marshal(domain.HostStatus{
			Name: "web-01", State: domain.HostDown, StateType: domain.StateHard, Output: output, UpdatedAt: now,
		})
		return domain.Brok{Seq: seq, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: p}
	}

	var (
		mu         sync.Mutex
		broks      = []domain.Brok{mkHostBrok(1, "v1"), mkHostBrok(2, "v2")}
		seenAfters []uint64
		pollTotal  int
	)
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		mu.Lock()
		pollTotal++
		seenAfters = append(seenAfters, after)
		var out []domain.Brok
		var last uint64
		for _, b := range broks {
			if b.Seq > last {
				last = b.Seq
			}
			if b.Seq > after {
				out = append(out, b)
			}
		}
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:          out,
			LastSeq:        last,
			SchedulerEpoch: 7,
		})
	})))
	defer schedSrv.Close()

	st := newHAStore()
	brk1 := mustNew(t, Options{
		Name:              "broker-1",
		Token:             tok,
		Store:             st,
		IngestLeaseTTL:    10 * time.Second,
		RetentionInterval: -1,
		Logger:            discard,
	})
	brk2 := mustNew(t, Options{
		Name:              "broker-2",
		Token:             tok,
		Store:             st,
		IngestLeaseTTL:    10 * time.Second,
		RetentionInterval: -1,
		Logger:            discard,
	})

	sh, sp := hostPortOf(t, schedSrv)
	push := func(b *Daemon) {
		srv := httptest.NewServer(b.Handler())
		defer srv.Close()
		cli := newRoleClient(tok, domain.RoleArbiter)
		if err := cli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{
			ConfigHash: "cfg-ha",
			Active:     true,
			Peers: rpc.PeerDirectory{
				Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
			},
		}); err != nil {
			t.Fatalf("PushConfig: %v", err)
		}
	}
	push(brk1)
	push(brk2)

	// Start both Brokers running for EventBus SSE fan-out.
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	// Pre-acquire lease with broker-1 before starting Run so broker-1 deterministically owns it first.
	brk1.pollBroks(ctx1)

	// Verify lease key & holder (must include per-instance suffix so duplicate --name pods never collide).
	lease, err := st.GetLease(context.Background(), "broker:ingest:sched-1")
	if err != nil || lease.Holder != brk1.ingestHolder() || !strings.HasPrefix(lease.Holder, "broker-1:") {
		t.Fatalf("expected broker-1 (%q) to hold broker:ingest:sched-1, got %+v err=%v", brk1.ingestHolder(), lease, err)
	}

	// broker-2 must skip polling while broker-1 holds the lease!
	mu.Lock()
	pollsBeforeBrk2 := pollTotal
	mu.Unlock()
	brk2.pollBroks(ctx2)
	mu.Lock()
	pollsAfterBrk2 := pollTotal
	mu.Unlock()
	if pollsAfterBrk2 != pollsBeforeBrk2 {
		t.Fatalf("expected standby broker-2 to skip polling sched-1 while broker-1 holds lease, polls went %d -> %d", pollsBeforeBrk2, pollsAfterBrk2)
	}

	// Verify durable cursor was persisted at (epoch=7, lastSeq=2).
	cur, err := st.GetBrokCursor(context.Background(), "sched-1")
	if err != nil || cur.LastSeq != 2 || cur.SchedulerEpoch != 7 {
		t.Fatalf("expected durable cursor (epoch=7, seq=2), got %+v err=%v", cur, err)
	}

	// Run both Brokers and verify broker-2 receives live SSE events via EventBus while standby!
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)
	go func() { done1 <- brk1.Run(ctx1) }()
	go func() { done2 <- brk2.Run(ctx2) }()
	time.Sleep(50 * time.Millisecond)

	sub2, unsub2 := brk2.Subscribe()
	defer unsub2()

	// Append brok 3; broker-1 ingests it and fans out over EventBus to broker-2.
	mu.Lock()
	broks = append(broks, mkHostBrok(3, "v3-via-eventbus"))
	mu.Unlock()

	select {
	case ev := <-sub2:
		if ev.Type != string(domain.BrokHostStatus) {
			t.Fatalf("unexpected event type on standby broker-2: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventBus SSE fan-out on standby broker-2")
	}

	// Shut down broker-1 -> it MUST release broker:ingest:sched-1 cleanly!
	cancel1()
	<-done1

	st.mu.Lock()
	released := append([]string(nil), st.releasedKeys...)
	st.mu.Unlock()
	foundRelease := slices.Contains(released, "broker:ingest:sched-1")
	if !foundRelease {
		t.Fatalf("expected broker-1 shutdown to release broker:ingest:sched-1, released=%v", released)
	}

	// Append brok 4 -> broker-2 must acquire the lease, reload durable cursor (3), and ingest brok 4!
	mu.Lock()
	broks = append(broks, mkHostBrok(4, "v4-after-takeover"))
	mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h, gerr := st.GetHost(context.Background(), "web-01")
		if gerr == nil && h.Output == "v4-after-takeover" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	h, err := st.GetHost(context.Background(), "web-01")
	if err != nil || h.Output != "v4-after-takeover" {
		t.Fatalf("expected broker-2 takeover to ingest brok 4, got %+v err=%v", h, err)
	}

	lease, err = st.GetLease(context.Background(), "broker:ingest:sched-1")
	if err != nil || lease.Holder != brk2.ingestHolder() || !strings.HasPrefix(lease.Holder, "broker-2:") {
		t.Fatalf("expected broker-2 (%q) to hold ingest lease after takeover, got %+v err=%v", brk2.ingestHolder(), lease, err)
	}

	// Confirm broker-2 resumed from durable cursor 3 (never re-polled from 0 after takeover).
	mu.Lock()
	repolledZero := 0
	for _, a := range seenAfters {
		if a == 0 {
			repolledZero++
		}
	}
	mu.Unlock()
	if repolledZero != 1 {
		t.Fatalf("expected after=0 only on initial broker-1 cold start, saw afters=%v", seenAfters)
	}

	cancel2()
	<-done2
}

func TestBroker_BatchStoreSingleBrokAndStaleEpoch(t *testing.T) {
	const tok = "batch-epoch-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	hostPayload, _ := json.Marshal(domain.HostStatus{
		Name: "db-01", State: domain.HostUp, Output: "UP", UpdatedAt: now,
	})

	var (
		mu   sync.Mutex
		resp rpc.BrokBatchResponse
	)
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		out := resp
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, out)
	})))
	defer schedSrv.Close()

	st := newHAStore()
	brk := mustNew(t, Options{Name: "broker-batch", Token: tok, Store: st, Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-batch",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// 1. Single-brok batch MUST still call ApplyBroksBatchWithCursor in one transaction!
	mu.Lock()
	resp = rpc.BrokBatchResponse{
		Broks:          []domain.Brok{{Seq: 5, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: hostPayload}},
		LastSeq:        5,
		SchedulerEpoch: 10,
	}
	mu.Unlock()

	brk.pollBroks(context.Background())

	st.mu.Lock()
	if st.batchCalls != 1 || len(st.batchBrokSizes) != 1 || st.batchBrokSizes[0] != 1 {
		t.Fatalf("expected ApplyBroksBatchWithCursor called once with 1 brok, got calls=%d sizes=%v", st.batchCalls, st.batchBrokSizes)
	}
	cur := st.cursors["sched-1"]
	st.mu.Unlock()
	if cur.LastSeq != 5 || cur.SchedulerEpoch != 10 {
		t.Fatalf("expected cursor (epoch=10, seq=5), got %+v", cur)
	}

	// 2. Advance DB epoch externally to 12 (simulating newer scheduler), then send stale epoch 10 ->
	// ApplyBroksBatchWithCursor returns ErrStaleEpoch and broker MUST NOT regress cursor or fall back to ApplyBrok!
	_ = st.SaveBrokCursor(context.Background(), store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 12, LastSeq: 20})

	stalePayload, _ := json.Marshal(domain.HostStatus{
		Name: "db-01", State: domain.HostDown, Output: "STALE-SHOULD-NOT-APPLY", UpdatedAt: now,
	})
	mu.Lock()
	resp = rpc.BrokBatchResponse{
		Broks:          []domain.Brok{{Seq: 6, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: stalePayload}},
		LastSeq:        6,
		SchedulerEpoch: 10,
	}
	mu.Unlock()

	brk.pollBroks(context.Background())

	h, err := st.GetHost(context.Background(), "db-01")
	if err != nil || h.Output != "UP" {
		t.Fatalf("expected stale epoch brok rejected without fallback apply, got %+v err=%v", h, err)
	}
	brk.mu.RLock()
	schedSt := brk.schedState["sched-1"]
	brk.mu.RUnlock()
	gotSeq := schedSt.lastSeq
	gotEpoch := schedSt.schedulerEpoch
	if gotEpoch != 12 || gotSeq != 20 {
		t.Fatalf("expected broker to preserve/refresh authoritative cursor (epoch=12, seq=20), got (epoch=%d, seq=%d)", gotEpoch, gotSeq)
	}
}

func TestBroker_CursorOnlyAndFencedInitialSync(t *testing.T) {
	const tok = "fenced-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	initV1, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts:         []domain.HostStatus{{Name: "app-01", State: domain.HostUp, Output: "epoch-5", UpdatedAt: now}},
	})
	initStale, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts:         []domain.HostStatus{{Name: "app-01", State: domain.HostDown, Output: "stale-epoch-3", UpdatedAt: now}},
	})

	var (
		mu   sync.Mutex
		resp rpc.BrokBatchResponse
	)
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		out := resp
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, out)
	})))
	defer schedSrv.Close()

	st := newHAStore()
	brk := mustNew(t, Options{Name: "broker-fenced", Token: tok, Store: st, Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-fenced",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// 1. Apply BrokInitialSync with SchedulerEpoch=5 -> must persist atomically via BrokBatchStore.
	mu.Lock()
	resp = rpc.BrokBatchResponse{
		Broks:          []domain.Brok{{Seq: 1, Type: domain.BrokInitialSync, Timestamp: now, Source: "sched-1", Payload: initV1}},
		LastSeq:        1,
		SchedulerEpoch: 5,
	}
	mu.Unlock()
	brk.pollBroks(context.Background())

	st.mu.Lock()
	batchCalls := st.batchCalls
	cur := st.cursors["sched-1"]
	st.mu.Unlock()
	if batchCalls != 1 || cur.LastSeq != 1 || cur.SchedulerEpoch != 5 {
		t.Fatalf("expected fenced BrokBatchStore initial sync + cursor update, got batchCalls=%d cur=%+v", batchCalls, cur)
	}

	// 2. Stale epoch=3 initial sync (even if broker's in-memory epoch was cleared) -> rejected via ErrStaleEpoch, NOT dead-lettered!
	brk.mu.Lock()
	schedSt := brk.schedState["sched-1"]
	schedSt.schedulerEpoch = 0
	brk.schedState["sched-1"] = schedSt
	brk.mu.Unlock()
	mu.Lock()
	resp = rpc.BrokBatchResponse{
		Broks:          []domain.Brok{{Seq: 2, Type: domain.BrokInitialSync, Timestamp: now, Source: "sched-1", Payload: initStale}},
		LastSeq:        2,
		SchedulerEpoch: 3,
	}
	mu.Unlock()
	brk.pollBroks(context.Background())

	if brk.DeadLettered() != 0 {
		t.Fatalf("stale epoch must NOT be dead-lettered, got deadLettered=%d", brk.DeadLettered())
	}
	h, err := st.GetHost(context.Background(), "app-01")
	if err != nil || h.Output != "epoch-5" {
		t.Fatalf("expected stale fenced initial sync rejected, got %+v err=%v", h, err)
	}
}

func TestBroker_PoisonPillNoAmplificationAndDeadLetter(t *testing.T) {
	const tok = "poison-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	ok1Payload, _ := json.Marshal(domain.HostStatus{Name: "h1", State: domain.HostUp, Output: "ok-1", UpdatedAt: now})
	ok3Payload, _ := json.Marshal(domain.HostStatus{Name: "h3", State: domain.HostUp, Output: "ok-3", UpdatedAt: now})

	allBroks := []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: ok1Payload},
		{Seq: 2, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: json.RawMessage(`{"name": 12345}`)},
		{Seq: 3, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: ok3Payload},
	}

	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		var out []domain.Brok
		for _, b := range allBroks {
			if b.Seq > after {
				out = append(out, b)
			}
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Broks: out, LastSeq: 3})
	})))
	defer schedSrv.Close()

	st := newHAStore()
	var (
		applyMu     sync.Mutex
		appliedSeqs []uint64
	)
	st.applyBrokHook = func(_ context.Context, b domain.Brok) error {
		applyMu.Lock()
		appliedSeqs = append(appliedSeqs, b.Seq)
		applyMu.Unlock()
		return nil
	}

	brk := mustNew(t, Options{Name: "broker-poison", Token: tok, Store: st, Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-poison",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	sub, unsub := brk.Subscribe()
	defer unsub()

	ctx := context.Background()

	// Poll 1: batch fails on seq 2 -> individual loop applies seq 1, fails seq 2 (attempt 1) and BREAKS before seq 3!
	brk.pollBroks(ctx)
	if _, err := st.GetHost(ctx, "h1"); err != nil {
		t.Fatalf("expected seq=1 (h1) persisted on poll 1: %v", err)
	}
	if _, err := st.GetHost(ctx, "h3"); err == nil {
		t.Fatal("seq=3 (h3) MUST NOT be applied while seq=2 is failing (poison-pill amplification bug!)")
	}
	if brk.DeadLettered() != 0 {
		t.Fatalf("expected 0 dead-lettered after attempt 1, got %d", brk.DeadLettered())
	}

	// Poll 2: seq 2 fails (attempt 2) -> still breaks before seq 3!
	brk.pollBroks(ctx)
	if _, err := st.GetHost(ctx, "h3"); err == nil {
		t.Fatal("seq=3 (h3) MUST NOT be applied on attempt 2")
	}
	if brk.DeadLettered() != 0 {
		t.Fatalf("expected 0 dead-lettered after attempt 2, got %d", brk.DeadLettered())
	}

	// Poll 3: seq 2 fails (attempt 3 == maxBrokRetries) -> dead-lettered! Cursor advances past 2 and seq 3 applies ONCE!
	brk.pollBroks(ctx)
	if brk.DeadLettered() != 1 {
		t.Fatalf("expected 1 dead-lettered poison brok after attempt 3, got %d", brk.DeadLettered())
	}
	if h3, err := st.GetHost(ctx, "h3"); err != nil || h3.Output != "ok-3" {
		t.Fatalf("expected seq=3 (h3) persisted cleanly after dead-lettering seq=2, got %+v err=%v", h3, err)
	}

	// Verify seq=3 was only broadcast ONCE over SSE (zero amplification).
	var gotTypes []string
	for {
		select {
		case ev := <-sub:
			gotTypes = append(gotTypes, ev.Type)
		default:
			goto doneDrain
		}
	}
doneDrain:
	if len(gotTypes) != 2 {
		t.Fatalf("expected exactly 2 SSE events (seq 1 + seq 3), got %d: %v", len(gotTypes), gotTypes)
	}

	// Verify durable cursor advanced cleanly to 3.
	cur, err := st.GetBrokCursor(ctx, "sched-1")
	if err != nil || cur.LastSeq != 3 {
		t.Fatalf("expected durable cursor advanced to 3, got %+v err=%v", cur, err)
	}

	// Verify context cancellation errors NEVER dead-letter broks.
	st2 := memory.New()
	brk2 := mustNew(t, Options{Name: "broker-ctx-cancel", Token: tok, Store: st2, Logger: discard})
	ctxCanceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	brk2.pollBroks(ctxCanceled)
	if brk2.DeadLettered() != 0 {
		t.Fatalf("context cancellation must never dead-letter broks, got %d", brk2.DeadLettered())
	}
}

func TestBroker_EventBusAsyncCoalescingAndFiltering(t *testing.T) {
	const tok = "eb-coalesce-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	initPayload, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts:         []domain.HostStatus{{Name: "web-01", State: domain.HostUp, Output: "UP", UpdatedAt: now}},
	})
	perfPayload, _ := json.Marshal(domain.PerfdataBatchPayload{
		Points: []domain.PerfdataPoint{{Time: now, HostName: "web-01", Metric: "rta", Value: 1.2}},
	})

	// Build 122 broks: 1 initial_sync, 1 perfdata, and 120 service_status broks.
	broks := make([]domain.Brok, 0, 122)
	broks = append(broks,
		domain.Brok{Seq: 1, Type: domain.BrokInitialSync, Timestamp: now, Source: "sched-1", Payload: initPayload},
		domain.Brok{Seq: 2, Type: domain.BrokPerfdata, Timestamp: now, Source: "sched-1", Payload: perfPayload},
	)
	for i := range 120 {
		svcP, _ := json.Marshal(domain.ServiceStatus{
			HostName:    "web-01",
			Description: fmt.Sprintf("SVC-%03d", i),
			State:       domain.ServiceOK,
			Output:      "OK - healthy",
			UpdatedAt:   now,
		})
		broks = append(broks, domain.Brok{
			Seq:       uint64(3 + i),
			Type:      domain.BrokServiceStatus,
			Timestamp: now,
			Source:    "sched-1",
			Payload:   svcP,
		})
	}

	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		var out []domain.Brok
		for _, b := range broks {
			if b.Seq > after {
				out = append(out, b)
			}
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Broks: out, LastSeq: uint64(len(broks))})
	})))
	defer schedSrv.Close()

	st := newHAStore()
	// Add a 100ms delay per PublishEvent to prove pollBroks is NEVER blocked by slow pg_notify!
	st.publishDelay = 100 * time.Millisecond

	brk1 := mustNew(t, Options{Name: "broker-pub", Token: tok, Store: st, RetentionInterval: -1, Logger: discard})
	brk2 := mustNew(t, Options{Name: "broker-sub", Token: tok, Store: st, RetentionInterval: -1, Logger: discard})

	brk1Srv := httptest.NewServer(brk1.Handler())
	defer brk1Srv.Close()
	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brk1Srv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-eb",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// Test 1: pollBroks without Run must NOT block even when the queue is full.
	brkDirect := mustNew(t, Options{Name: "broker-direct", Token: tok, Store: memory.New(), Logger: discard})
	for range cap(brkDirect.busQueue) + 100 {
		brkDirect.publish(StreamEvent{Type: string(domain.BrokHostStatus), Source: "sched-1", Timestamp: now})
	}
	if brkDirect.busDropped.Load() == 0 {
		t.Fatal("expected bounded busQueue to drop excess events without blocking when Run is not started")
	}

	// Test 2: Run broker-1 and broker-2, poll 122 broks on broker-1.
	ctx, cancel := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)
	go func() { done1 <- brk1.Run(ctx) }()
	go func() { done2 <- brk2.Run(ctx) }()
	time.Sleep(40 * time.Millisecond)

	localSub, localUnsub := brk1.Subscribe()
	defer localUnsub()
	peerSub, peerUnsub := brk2.Subscribe()
	defer peerUnsub()

	start := time.Now()
	brk1.pollBroks(ctx)
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("pollBroks was blocked by slow PublishEvent (took %v; expected async non-blocking)", elapsed)
	}

	// Local SSE subscriber MUST receive 1 initial_sync + 120 service_status = 121 events,
	// consistently omitting high-volume BrokPerfdata just like peer Brokers!
	var localInitial, localPerf, localSvc int
	for range 121 {
		select {
		case ev := <-localSub:
			switch ev.Type {
			case string(domain.BrokInitialSync):
				localInitial++
			case string(domain.BrokPerfdata):
				localPerf++
			case string(domain.BrokServiceStatus):
				localSvc++
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out draining local SSE events: initial=%d perf=%d svc=%d", localInitial, localPerf, localSvc)
		}
	}
	if localInitial != 1 || localPerf != 0 || localSvc != 120 {
		t.Fatalf("unexpected local SSE counts (perfdata must be omitted consistently): initial=%d perf=%d svc=%d", localInitial, localPerf, localSvc)
	}

	// Peer Broker-2 MUST receive the 120 service_status events + 1 compact resync_object
	// marker for BrokInitialSync over coalesced EventBus (and ZERO raw initial_sync/perfdata).
	peerSvc := 0
	peerResync := 0
	peerDeadline := time.After(4 * time.Second)
	for peerSvc+peerResync < 121 {
		select {
		case ev := <-peerSub:
			if ev.Type == string(domain.BrokInitialSync) || ev.Type == string(domain.BrokPerfdata) {
				t.Fatalf("EventBus MUST skip %s, but peer broker-2 received it", ev.Type)
			}
			if ev.Type == "resync_object" {
				peerResync++
			} else {
				peerSvc++
			}
		case <-peerDeadline:
			t.Fatalf("timed out waiting for peer broker-2 EventBus events: svc=%d/120 resync=%d/1", peerSvc, peerResync)
		}
	}
	if peerSvc != 120 || peerResync != 1 {
		t.Fatalf("expected 120 service_status and 1 resync_object on peer broker-2, got svc=%d resync=%d", peerSvc, peerResync)
	}

	// Verify coalescing & strict < 7000-byte PG NOTIFY limit on every published payload!
	st.mu.Lock()
	payloads := append([][]byte(nil), st.publishPayloads...)
	st.mu.Unlock()
	if len(payloads) == 0 || len(payloads) >= 120 {
		t.Fatalf("expected coalesced EventBus batches (1..119), got %d PublishEvent calls for 121 events", len(payloads))
	}
	totalInBatches := 0
	for i, raw := range payloads {
		if len(raw) >= maxBusNotifyBytes {
			t.Fatalf("payload %d exceeded %d-byte limit: %d bytes", i, maxBusNotifyBytes, len(raw))
		}
		var env busBatchEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("payload %d invalid busBatchEnvelope JSON: %v", i, err)
		}
		if env.Origin != brk1.instanceID {
			t.Fatalf("payload %d unexpected origin %q", i, env.Origin)
		}
		totalInBatches += len(env.Events)
	}
	if totalInBatches != 121 {
		t.Fatalf("expected 121 total events (120 service_status + 1 resync_object) across coalesced batches, got %d", totalInBatches)
	}

	// Test 3: Verify runEventBusSubscriber also accepts legacy single busEventEnvelope (and skips own origin).
	legacyRaw, _ := json.Marshal(busEventEnvelope{
		Origin: "other-broker-instance",
		Event:  StreamEvent{Type: string(domain.BrokComment), Source: "sched-1", Timestamp: now},
	})
	selfRaw, _ := json.Marshal(busEventEnvelope{
		Origin: brk2.instanceID,
		Event:  StreamEvent{Type: string(domain.BrokDowntime), Source: "sched-1", Timestamp: now},
	})
	_ = st.Store.PublishEvent(ctx, selfRaw)
	_ = st.Store.PublishEvent(ctx, legacyRaw)

	select {
	case ev := <-peerSub:
		if ev.Type != string(domain.BrokComment) {
			t.Fatalf("expected legacy single busEventEnvelope (comment) and skipped self-echo, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for legacy single busEventEnvelope on broker-2")
	}

	cancel()
	<-done1
	<-done2
}

func TestBroker_IndependentPerSchedulerLoopsAndDynamicPushConfig(t *testing.T) {
	const tok = "indep-sched-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		slowEntered = make(chan struct{}, 1)
		slowRelease = make(chan struct{})
		fastPolls   atomic.Int64
		newPolls    atomic.Int64
	)

	schedSlow := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slowEntered <- struct{}{}:
		default:
		}
		select {
		case <-slowRelease:
		case <-r.Context().Done():
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 0})
	})))
	defer schedSlow.Close()
	defer close(slowRelease)

	schedFast := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fastPolls.Add(1)
		p, _ := json.Marshal(domain.HostStatus{Name: "fast-host", State: domain.HostUp, Output: fmt.Sprintf("poll-%d", n), UpdatedAt: now})
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:   []domain.Brok{{Seq: uint64(n), Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-fast", Payload: p}},
			LastSeq: uint64(n),
		})
	})))
	defer schedFast.Close()

	schedNew := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := newPolls.Add(1)
		p, _ := json.Marshal(domain.HostStatus{Name: "new-host", State: domain.HostUp, Output: "new-ok", UpdatedAt: now})
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:   []domain.Brok{{Seq: uint64(n), Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-new", Payload: p}},
			LastSeq: uint64(n),
		})
	})))
	defer schedNew.Close()

	st := newHAStore()
	brk := mustNew(t, Options{Name: "broker-indep", Token: tok, Store: st, RetentionInterval: -1, Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	slowH, slowP := hostPortOf(t, schedSlow)
	fastH, fastP := hostPortOf(t, schedFast)
	newH, newP := hostPortOf(t, schedNew)

	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-slow", Role: domain.RoleScheduler, Address: slowH, Port: slowP, Active: true},
				{Name: "sched-fast", Role: domain.RoleScheduler, Address: fastH, Port: fastP, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig 1: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- brk.Run(ctx) }()

	// Wait until sched-slow is actively blocked inside its HTTP handler.
	select {
	case <-slowEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sched-slow to start polling")
	}

	// While sched-slow is completely wedged, sched-fast MUST keep polling independently!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && fastPolls.Load() < 3 {
		time.Sleep(30 * time.Millisecond)
	}
	if fastPolls.Load() < 3 {
		t.Fatalf("expected sched-fast to complete >= 3 independent polls while sched-slow blocked, got %d", fastPolls.Load())
	}

	// Dynamically PushConfig: remove sched-slow, keep sched-fast, add sched-new!
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-2",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-fast", Role: domain.RoleScheduler, Address: fastH, Port: fastP, Active: true},
				{Name: "sched-new", Role: domain.RoleScheduler, Address: newH, Port: newP, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig 2: %v", err)
	}

	// sched-new must start polling dynamically and persist new-host!
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := st.GetHost(context.Background(), "new-host"); err == nil && h.Output == "new-ok" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if h, err := st.GetHost(context.Background(), "new-host"); err != nil || h.Output != "new-ok" {
		t.Fatalf("expected dynamically added sched-new to be polled, got %+v err=%v", h, err)
	}

	// Removing sched-slow must cancel its poller and release its ingest lease!
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := st.GetLease(context.Background(), "broker:ingest:sched-slow"); errors.Is(err, store.ErrNotFound) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := st.GetLease(context.Background(), "broker:ingest:sched-slow"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected removed sched-slow ingest lease to be released, err=%v", err)
	}

	cancel()
	<-runDone
}

func TestBroker_DetachedSingleflightContext(t *testing.T) {
	const tok = "sf-tok"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		edgeCalls atomic.Int64
		cfgCalls  atomic.Int64
		edgeGate  = make(chan struct{})
		edgeStart = make(chan struct{}, 1)
		cfgGate   = make(chan struct{})
		cfgStart  = make(chan struct{}, 1)
	)

	arbSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "arb-1", Role: domain.RoleArbiter, Active: true, Healthy: true},
			})
		case "/rpc/impact-graph":
			edgeCalls.Add(1)
			select {
			case edgeStart <- struct{}{}:
			default:
			}
			<-edgeGate
			rpc.WriteJSON(w, http.StatusOK, map[string]any{
				"edges": []graph.Edge{{From: graph.HostNode("gw-1"), To: graph.HostNode("web-01")}},
			})
		case "/rpc/config-objects":
			cfgCalls.Add(1)
			select {
			case cfgStart <- struct{}{}:
			default:
			}
			<-cfgGate
			rpc.WriteJSON(w, http.StatusOK, map[string]any{"hosts": []string{"web-01"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	defer arbSrv.Close()

	brk := mustNew(t, Options{
		Name:       "broker-sf",
		Token:      tok,
		ArbiterURL: arbSrv.URL,
		Store:      memory.New(),
		Logger:     discard,
	})

	// 1. Test GetEdges: caller 1 cancels mid-flight; caller 2 MUST succeed!
	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := brk.GetEdges(ctx1)
		errCh1 <- err
	}()

	<-edgeStart
	type edgeRes struct {
		edges []graph.Edge
		err   error
	}
	resCh2 := make(chan edgeRes, 1)
	go func() {
		edges, err := brk.GetEdges(context.Background())
		resCh2 <- edgeRes{edges: edges, err: err}
	}()
	time.Sleep(30 * time.Millisecond)

	// Disconnect caller 1 before releasing Arbiter response.
	cancel1()
	if err := <-errCh1; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected caller 1 to receive context.Canceled, got %v", err)
	}

	close(edgeGate)
	r2 := <-resCh2
	if r2.err != nil || len(r2.edges) != 1 || r2.edges[0].To.HostName != "web-01" {
		t.Fatalf("expected coalesced caller 2 GetEdges to succeed despite caller 1 cancel, got %+v", r2)
	}
	if edgeCalls.Load() != 1 {
		t.Fatalf("expected singleflight to hit Arbiter once for GetEdges, got %d", edgeCalls.Load())
	}

	// 2. Test ConfigObjectsJSON: caller 1 cancels mid-flight; caller 2 MUST succeed!
	ctx3, cancel3 := context.WithCancel(context.Background())
	errCh3 := make(chan error, 1)
	go func() {
		_, err := configObjects(ctx3, brk)
		errCh3 <- err
	}()

	<-cfgStart
	type cfgRes struct {
		objs map[string]any
		err  error
	}
	resCh4 := make(chan cfgRes, 1)
	go func() {
		objs, err := configObjects(context.Background(), brk)
		resCh4 <- cfgRes{objs: objs, err: err}
	}()
	time.Sleep(30 * time.Millisecond)

	cancel3()
	if err := <-errCh3; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected caller 1 ConfigObjectsJSON to receive context.Canceled, got %v", err)
	}

	close(cfgGate)
	r4 := <-resCh4
	if r4.err != nil || r4.objs["hosts"] == nil {
		t.Fatalf("expected coalesced caller 2 ConfigObjectsJSON to succeed despite caller 1 cancel, got %+v", r4)
	}
	if cfgCalls.Load() != 1 {
		t.Fatalf("expected singleflight to hit Arbiter once for ConfigObjectsJSON, got %d", cfgCalls.Load())
	}
}

func TestBroker_StandbyArbiterGuardAndTopologyErrors(t *testing.T) {
	const tok = "standby-arb-tok"
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		arb1Active   atomic.Bool
		arb2Active   atomic.Bool
		arb1TopoHits atomic.Int64
		arb2TopoHits atomic.Int64
	)
	// Initially BOTH arbiters are standby (Active == false)!
	arb1Active.Store(false)
	arb2Active.Store(false)

	makeArb := func(name string, active *atomic.Bool, hits *atomic.Int64, healthyDaemons bool) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc/ping":
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info: domain.DaemonInfo{Name: name, Role: domain.RoleArbiter, Active: active.Load(), Healthy: true},
				})
			case "/rpc/topology":
				hits.Add(1)
				rpc.WriteJSON(w, http.StatusOK, rpc.TopologySnapshot{
					ConfigHash: "hash-" + name,
					Source:     name,
					Daemons: []domain.DaemonInfo{
						{Name: "sched-1", Role: domain.RoleScheduler, Active: true, Healthy: healthyDaemons},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})))
	}

	arb1 := makeArb("arbiter-1", &arb1Active, &arb1TopoHits, false) // would overwrite healthy=false if polled while standby!
	defer arb1.Close()
	arb2 := makeArb("arbiter-2", &arb2Active, &arb2TopoHits, true)
	defer arb2.Close()

	st := newHAStore()
	// Seed a healthy daemon in store to verify standby Arbiter NEVER overwrites it with healthy=false!
	_ = st.UpsertDaemon(ctx, domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Active: true, Healthy: true})

	brk := mustNew(t, Options{
		Name:        "broker-standby-guard",
		Token:       tok,
		ArbiterURL:  arb1.URL,
		ArbiterURLs: []string{arb1.URL, arb2.URL},
		Store:       st,
		Logger:      discard,
	})

	// 1. Both arbiters standby -> pollTopology MUST NOT call /rpc/topology on either standby!
	brk.pollTopology(ctx)
	if arb1TopoHits.Load() != 0 || arb2TopoHits.Load() != 0 {
		t.Fatalf("expected 0 /rpc/topology calls when all arbiters are standby, got arb1=%d arb2=%d",
			arb1TopoHits.Load(), arb2TopoHits.Load())
	}
	daemons, _ := st.ListDaemons(ctx)
	if len(daemons) != 1 || !daemons[0].Healthy {
		t.Fatalf("expected stored sched-1 to remain healthy=true, got %+v", daemons)
	}

	// 2. Promote arb1 to active, verify it gets polled; then demote arb1 to standby (still HTTP 200!)
	// and promote arb2 to active -> pollTopology MUST immediately switch to arb2 without polling demoted arb1!
	arb1Active.Store(true)
	brk.pollTopology(ctx)
	if arb1TopoHits.Load() != 1 {
		t.Fatalf("expected arb1 polled once while active, got %d", arb1TopoHits.Load())
	}

	arb1Active.Store(false)
	arb2Active.Store(true)
	brk.pollTopology(ctx)
	if arb1TopoHits.Load() != 1 {
		t.Fatalf("expected demoted standby arb1 NOT to be polled again, got %d", arb1TopoHits.Load())
	}
	if arb2TopoHits.Load() != 1 {
		t.Fatalf("expected newly active arb2 to be polled, got %d", arb2TopoHits.Load())
	}
	daemons, _ = st.ListDaemons(ctx)
	if len(daemons) != 1 || !daemons[0].Healthy {
		t.Fatalf("expected sched-1 restored healthy=true from active arb2, got %+v", daemons)
	}

	// 3. UpsertDaemon errors must be logged & counted instead of silently discarded.
	st.mu.Lock()
	st.upsertDaemonErr = errors.New("db write error")
	st.mu.Unlock()
	errsBefore := brk.Info().Stats.Errors
	brk.pollTopology(ctx)
	if brk.Info().Stats.Errors <= errsBefore {
		t.Fatalf("expected UpsertDaemon failure to increment broker errors, before=%d after=%d",
			errsBefore, brk.Info().Stats.Errors)
	}
}

func TestBroker_SSEShutdownCloseAndNoDoubleClose(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	brk := mustNew(t, Options{
		Name:              "broker-sse-close",
		Store:             memory.New(),
		RetentionInterval: -1,
		Logger:            discard,
	})

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- brk.Run(ctx) }()
	time.Sleep(30 * time.Millisecond)

	ch1, cancelSub1 := brk.Subscribe()
	ch2, cancelSub2 := brk.Subscribe()

	// Cancel Run -> all subscriber channels MUST close cleanly!
	cancel()
	<-runDone

	if _, open := <-ch1; open {
		t.Fatal("expected subscriber channel 1 to be closed on Run exit")
	}
	if _, open := <-ch2; open {
		t.Fatal("expected subscriber channel 2 to be closed on Run exit")
	}

	// Calling cancel funcs after Run exit (even twice!) MUST NOT panic!
	cancelSub1()
	cancelSub1()
	cancelSub2()

	// Calling Subscribe() after shutdown MUST return an already-closed channel!
	chAfter, cancelAfter := brk.Subscribe()
	if _, open := <-chAfter; open {
		t.Fatal("expected Subscribe() after shutdown to return an already-closed channel")
	}
	cancelAfter()
}

func TestBroker_Readiness(t *testing.T) {
	const tok = "ready-tok"
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Nil store -> unready.
	brkNilStore := mustNew(t, Options{Name: "broker-nil-store", Logger: discard})
	if err := brkNilStore.Ready(ctx); err == nil {
		t.Fatal("expected Ready to fail when store is nil")
	}

	// 2. Store ping failure -> unready.
	stFail := newHAStore()
	stFail.pingErr = errors.New("connection refused")
	brkPingFail := mustNew(t, Options{Name: "broker-ping-fail", Store: stFail, Logger: discard})
	if err := brkPingFail.Ready(ctx); err == nil {
		t.Fatal("expected Ready to fail when store Ping fails")
	}

	// 3. Standalone (no arbiters/schedulers configured) + healthy store -> ready!
	brkStandalone := mustNew(t, Options{Name: "broker-standalone", Store: memory.New(), Logger: discard})
	if err := brkStandalone.Ready(ctx); err != nil {
		t.Fatalf("expected standalone broker to be ready, got: %v", err)
	}

	// 4. Clustered (arbiter configured): unready before push/sync, ready after PushConfig.
	arbSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "arb-1", Role: domain.RoleArbiter, Active: true, Healthy: true},
			})
		case "/rpc/topology":
			rpc.WriteJSON(w, http.StatusOK, rpc.TopologySnapshot{ConfigHash: "h1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	defer arbSrv.Close()

	brkPush := mustNew(t, Options{Name: "broker-push", Token: tok, ArbiterURL: arbSrv.URL, Store: memory.New(), Logger: discard})
	if err := brkPush.Ready(ctx); err == nil {
		t.Fatal("expected clustered broker to be unready before config push or topology sync")
	}
	brkPushSrv := httptest.NewServer(brkPush.Handler())
	defer brkPushSrv.Close()
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(ctx, brkPushSrv.URL, rpc.PushConfigRequest{ConfigHash: "h1", Active: true}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}
	if err := brkPush.Ready(ctx); err != nil {
		t.Fatalf("expected clustered broker to be ready after PushConfig, got: %v", err)
	}

	// 5. Clustered: ready after topology sync even without PushConfig.
	brkTopo := mustNew(t, Options{Name: "broker-topo", Token: tok, ArbiterURL: arbSrv.URL, Store: memory.New(), Logger: discard})
	if err := brkTopo.Ready(ctx); err == nil {
		t.Fatal("expected unready before topology sync")
	}
	brkTopo.pollTopology(ctx)
	if err := brkTopo.Ready(ctx); err != nil {
		t.Fatalf("expected ready after successful pollTopology, got: %v", err)
	}

	// 6. After Run exits, Ready returns error.
	runCtx, runCancel := context.WithCancel(ctx)
	runCancel()
	_ = brkTopo.Run(runCtx)
	if err := brkTopo.Ready(ctx); err == nil {
		t.Fatal("expected Ready to fail after broker shutdown")
	}
}

type recordingModule struct {
	name      string
	initCfg   map[string]any
	initCalls atomic.Int64
	closed    atomic.Int64
	mu        sync.Mutex
	received  []domain.Brok
	onHandle  func(ctx context.Context, broks []domain.Brok) error
	onInit    func(ctx context.Context, cfg map[string]any) error
	onClose   func() error
	gotCh     chan struct{}
}

func newRecordingModule(name string) *recordingModule {
	return &recordingModule{
		name:  name,
		gotCh: make(chan struct{}, 64),
	}
}

func (m *recordingModule) Name() string { return m.name }

func (m *recordingModule) Init(ctx context.Context, cfg map[string]any) error {
	m.initCalls.Add(1)
	m.mu.Lock()
	m.initCfg = cfg
	m.mu.Unlock()
	if m.onInit != nil {
		return m.onInit(ctx, cfg)
	}
	return nil
}

func (m *recordingModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	if m.onHandle != nil {
		return m.onHandle(ctx, broks)
	}
	m.mu.Lock()
	m.received = append(m.received, broks...)
	m.mu.Unlock()
	select {
	case m.gotCh <- struct{}{}:
	default:
	}
	return nil
}

func (m *recordingModule) Close() error {
	m.closed.Add(1)
	if m.onClose != nil {
		return m.onClose()
	}
	return nil
}

func TestBroker_ModulesRegistryIsolationAndLifecycle(t *testing.T) {
	const tok = "mod-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Register a package-level factory to test Options.EnabledModules wiring (like SatelliteConfig.Modules).
	var globalModInst *recordingModule
	var globalMu sync.Mutex
	RegisterModuleFactory("test-global-graphite", func() BrokerModule {
		m := newRecordingModule("test-global-graphite")
		globalMu.Lock()
		globalModInst = m
		globalMu.Unlock()
		return m
	})

	healthyMod := newRecordingModule("healthy-sink")
	failingMod := newRecordingModule("failing-sink")
	failingMod.onHandle = func(context.Context, []domain.Brok) error {
		return errors.New("sink temporary error")
	}
	panickingMod := newRecordingModule("panicking-sink")
	panickingMod.onHandle = func(context.Context, []domain.Brok) error {
		panic("boom in HandleBroks")
	}
	panickingMod.onClose = func() error {
		panic("boom in Close")
	}

	slowBlock := make(chan struct{})
	slowMod := newRecordingModule("slow-sink")
	slowMod.onHandle = func(ctx context.Context, _ []domain.Brok) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-slowBlock:
			return nil
		}
	}

	initPanicMod := newRecordingModule("init-panic-sink")
	initPanicMod.onInit = func(context.Context, map[string]any) error {
		panic("boom in Init")
	}

	hostPayload, _ := json.Marshal(domain.HostStatus{Name: "web-01", State: domain.HostUp, Output: "UP", UpdatedAt: now})
	var brokSeq atomic.Uint64
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		next := brokSeq.Load()
		if after >= next {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: next})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:   []domain.Brok{{Seq: next, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: hostPayload}},
			LastSeq: next,
		})
	})))
	defer schedSrv.Close()

	brk := mustNew(t, Options{
		Name:              "broker-mods",
		Token:             tok,
		Store:             memory.New(),
		RetentionInterval: -1,
		Logger:            discard,
		Modules:           []BrokerModule{healthyMod, failingMod, panickingMod, slowMod, initPanicMod},
		EnabledModules:    []string{"test-global-graphite", "healthy-sink"}, // healthy-sink skipped idempotently
		ModuleConfigs: map[string]map[string]any{
			"healthy-sink":         {"dsn": "http://metrics.local"},
			"test-global-graphite": {"prefix": "fushinban"},
		},
	})

	// Register an instance-scoped factory and enable it via EnableModules (matching SatelliteConfig.Modules).
	localFactoryMod := newRecordingModule("local-webhook")
	brk.RegisterModuleFactory("local-webhook", func() BrokerModule { return localFactoryMod })
	if err := brk.EnableModules([]string{"local-webhook", "local-webhook"}); err != nil {
		t.Fatalf("EnableModules local-webhook: %v", err)
	}

	// Verify Init received configs and panicking-init module was isolated (not added).
	if healthyMod.initCalls.Load() != 1 || healthyMod.initCfg["dsn"] != "http://metrics.local" {
		t.Fatalf("expected healthyMod Init with config, got calls=%d cfg=%v", healthyMod.initCalls.Load(), healthyMod.initCfg)
	}
	globalMu.Lock()
	gm := globalModInst
	globalMu.Unlock()
	if gm == nil || gm.initCalls.Load() != 1 || gm.initCfg["prefix"] != "fushinban" {
		t.Fatalf("expected global factory module initialized with config, got %+v", gm)
	}
	if localFactoryMod.initCalls.Load() != 1 {
		t.Fatalf("expected localFactoryMod initialized once, got %d", localFactoryMod.initCalls.Load())
	}

	// Push scheduler config and run Broker.
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()
	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-mod",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- brk.Run(ctx) }()

	// Emit a brok and poll -> even with slow/failing/panicking modules, ingestion completes immediately!
	brokSeq.Store(1)
	start := time.Now()
	brk.pollBroks(ctx)
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("slow module blocked brok ingestion (took %v)", time.Since(start))
	}

	// Saturate slowMod's bounded queue (> 256 batches) -> MUST NEVER block dispatch!
	satStart := time.Now()
	for range 300 {
		brk.dispatchModules([]domain.Brok{{Seq: 99, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: hostPayload}})
	}
	if time.Since(satStart) > 200*time.Millisecond {
		t.Fatalf("saturated slow module queue blocked dispatchModules (took %v)", time.Since(satStart))
	}

	// Verify healthy modules received broks asynchronously despite failing/panicking/slow siblings!
	for _, m := range []*recordingModule{healthyMod, gm, localFactoryMod} {
		select {
		case <-m.gotCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for healthy module %q to receive broks", m.name)
		}
	}

	// Shutdown Run(ctx) -> slowMod unblocks via ctx.Done(), panicking Close() is recovered, and ALL modules Close()!
	cancel()
	<-runDone
	close(slowBlock)

	for _, m := range []*recordingModule{healthyMod, failingMod, panickingMod, slowMod, gm, localFactoryMod} {
		if m.closed.Load() != 1 {
			t.Fatalf("expected module %q Close() called once on Run exit, got %d", m.name, m.closed.Load())
		}
	}
	if initPanicMod.closed.Load() != 0 {
		t.Fatalf("failed-init module should not have been started/closed, got %d", initPanicMod.closed.Load())
	}
}

type fakeSQLStateErr struct {
	code string
	msg  string
}

func (e fakeSQLStateErr) Error() string    { return e.msg }
func (e fakeSQLStateErr) SQLState() string { return e.code }

func TestBroker_TransientErrorDoesNotDeadLetter(t *testing.T) {
	const tok = "trans-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	okPayload, _ := json.Marshal(domain.HostStatus{Name: "h1", State: domain.HostUp, Output: "ok", UpdatedAt: now})
	broks := []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: okPayload},
	}
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Broks: broks, LastSeq: 1})
	})))
	defer schedSrv.Close()

	st := newHAStore()
	transientErrs := []error{
		errors.New("pool exhausted"),
		fakeSQLStateErr{code: "40P01", msg: "deadlock detected"},
		fakeSQLStateErr{code: "40001", msg: "serialization failure"},
		fakeSQLStateErr{code: "57P01", msg: "terminating connection due to administrator command"},
		fakeSQLStateErr{code: "55P03", msg: "could not obtain lock"},
	}
	var errIdx atomic.Int32
	st.applyBrokHook = func(_ context.Context, _ domain.Brok) error {
		i := int(errIdx.Load())
		if i < len(transientErrs) {
			return transientErrs[i]
		}
		return fakeSQLStateErr{code: "22P02", msg: "invalid input syntax"}
	}

	brk := mustNew(t, Options{Name: "broker-trans", Token: tok, Store: st, Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()
	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-t", Active: true,
		Peers: rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}},
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for i := range transientErrs {
		errIdx.Store(int32(i))
		for range maxBrokRetries + 1 {
			brk.pollBroks(ctx)
		}
	}
	if brk.DeadLettered() != 0 {
		t.Fatalf("transient DB errors must NEVER dead-letter broks, got deadLettered=%d", brk.DeadLettered())
	}
	brk.mu.RLock()
	seq := brk.schedState["sched-1"].lastSeq
	brk.mu.RUnlock()
	if seq != 0 {
		t.Fatalf("lastSeq must remain 0 during transient errors, got %d", seq)
	}

	// Permanent SQLSTATE 22P02 must dead-letter after maxBrokRetries attempts.
	errIdx.Store(int32(len(transientErrs)))
	for range maxBrokRetries {
		brk.pollBroks(ctx)
	}
	if brk.DeadLettered() != 1 {
		t.Fatalf("expected SQLSTATE 22P02 to dead-letter after %d retries, got %d", maxBrokRetries, brk.DeadLettered())
	}
}

func TestBroker_CursorSaveFailureDoesNotAdvanceLastSeq(t *testing.T) {
	const tok = "curfail-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	okPayload, _ := json.Marshal(domain.HostStatus{Name: "h1", State: domain.HostUp, Output: "ok", UpdatedAt: now})
	broks := []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: okPayload},
		{Seq: 2, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: json.RawMessage(`{"name": 999}`)},
	}
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Broks: broks, LastSeq: 2})
	})))
	defer schedSrv.Close()

	st := &failingCursorBatchStore{Store: memory.New(), saveErr: errors.New("cursor write failed")}

	brk := mustNew(t, Options{Name: "broker-curfail", Token: tok, Store: st, Logger: discard})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()
	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-cf", Active: true,
		Peers: rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}},
	}); err != nil {
		t.Fatal(err)
	}

	brk.pollBroks(context.Background())

	brk.mu.RLock()
	gotSeq := brk.schedState["sched-1"].lastSeq
	brk.mu.RUnlock()
	if gotSeq != 0 {
		t.Fatalf("expected lastSeq to stay 0 when fenced cursor persist fails, got %d", gotSeq)
	}
	if brk.Info().Stats.Errors == 0 {
		t.Fatal("expected broker errors incremented on cursor save failure")
	}
}

type failingCursorBatchStore struct {
	*memory.Store
	saveErr error
}

func (s *failingCursorBatchStore) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	if len(broks) == 0 {
		return s.saveErr
	}
	return s.Store.ApplyBroksBatchFenced(ctx, schedulerName, schedEpoch, ingestLeaseKey, ingestLeaseEpoch, broks, lastSeq)
}

func TestBroker_EventBusOversizedPublishErrorAndLocalReconnect(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	st := newHAStore()
	brkPub := mustNew(t, Options{Name: "broker-pub-ov", Store: st, RetentionInterval: -1, Logger: discard})
	brkSub := mustNew(t, Options{Name: "broker-sub-ov", Store: st, RetentionInterval: -1, Logger: discard})

	ctx, cancel := context.WithCancel(context.Background())
	donePub := make(chan error, 1)
	doneSub := make(chan error, 1)
	go func() { donePub <- brkPub.Run(ctx) }()
	go func() { doneSub <- brkSub.Run(ctx) }()
	time.Sleep(40 * time.Millisecond)

	localSub, unsubLocal := brkPub.Subscribe()
	defer unsubLocal()
	peerSub, unsubPeer := brkSub.Subscribe()
	defer unsubPeer()

	// 1. Oversized event (>7KB) increments busDropped, sets busResyncNeeded, and emits resync_object to peer (NOT local overflow resync).
	hugePayload, _ := json.Marshal(map[string]string{"blob": strings.Repeat("Z", maxBusNotifyBytes+500)})
	brkPub.publish(StreamEvent{Type: string(domain.BrokHostStatus), Source: "sched-1", Timestamp: now, Data: hugePayload})

	select {
	case ev := <-peerSub:
		if ev.Type != "resync_object" {
			t.Fatalf("expected peer resync_object for oversized event, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for peer resync_object after oversized event")
	}
	if brkPub.DroppedPublish() == 0 {
		t.Fatal("expected busDropped incremented on oversized event")
	}
	// Local subscriber must receive ONLY the original host_status event, NOT an overflow resync_object.
	select {
	case ev := <-localSub:
		if ev.Type != string(domain.BrokHostStatus) {
			t.Fatalf("expected local host_status, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out draining local host_status")
	}
	select {
	case extra := <-localSub:
		t.Fatalf("local subscriber must NOT receive overflow resync_object, got %+v", extra)
	case <-time.After(100 * time.Millisecond):
	}

	// 2. PublishEvent failure restores busResyncNeeded=true.
	st.mu.Lock()
	st.publishErr = errors.New("pg notify failed")
	st.mu.Unlock()
	brkPub.publish(StreamEvent{Type: string(domain.BrokServiceStatus), Source: "sched-1", Timestamp: now})
	time.Sleep(100 * time.Millisecond)
	if !brkPub.busResyncNeeded.Load() {
		t.Fatal("expected busResyncNeeded restored to true after PublishEvent error")
	}
	st.mu.Lock()
	st.publishErr = nil
	st.mu.Unlock()

	// 3. Subscriber accepts compacted envelope AND synthetic origin:"local_reconnect".
	reconnectEnv := []byte(`{"origin":"local_reconnect","events":[{"type":"resync_object","source":"local_reconnect","data":{"reason":"reconnect","truncated":true}}]}`)
	if err := st.Store.PublishEvent(ctx, reconnectEnv); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-peerSub:
		if ev.Type != "resync_object" || ev.Source != "local_reconnect" {
			t.Fatalf("expected synthetic local_reconnect resync_object, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for local_reconnect resync_object")
	}

	cancel()
	<-donePub
	<-doneSub
}

func TestBroker_ActiveArbiterURLHighestEpochAndReplaceArbiters(t *testing.T) {
	const tok = "arb-epoch-tok"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	makeArb := func(name string, epoch int64) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:        domain.DaemonInfo{Name: name, Role: domain.RoleArbiter, Active: true, Healthy: true},
				LeaderEpoch: epoch,
			})
		})))
	}
	arbLow := makeArb("arb-low", 2)
	defer arbLow.Close()
	arbHigh := makeArb("arb-high", 7)
	defer arbHigh.Close()
	arbNew := makeArb("arb-new", 9)
	defer arbNew.Close()

	brk := mustNew(t, Options{
		Name:        "broker-arb-epoch",
		Token:       tok,
		ArbiterURL:  arbLow.URL,
		ArbiterURLs: []string{arbLow.URL, arbHigh.URL},
		Store:       memory.New(),
		Logger:      discard,
	})

	picked, err := brk.activeArbiterURL(context.Background())
	if err != nil {
		t.Fatalf("activeArbiterURL: %v", err)
	}
	if picked != arbHigh.URL {
		t.Fatalf("expected highest LeaderEpoch arbiter %s, got %s", arbHigh.URL, picked)
	}

	// handlePushConfig with Peers.Arbiters replaces arbiterURLs instead of appending forever.
	nh, np := hostPortOf(t, arbNew)
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "cfg-rep",
		Active:      true,
		LeaderEpoch: 9,
		Peers: rpc.PeerDirectory{
			Arbiters: []rpc.PeerEndpoint{{Name: "arb-new", Role: domain.RoleArbiter, Address: nh, Port: np, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}
	cands := brk.arbiterCandidates()
	if len(cands) != 1 || cands[0] != arbNew.URL {
		t.Fatalf("expected arbiterURLs replaced with [%s], got %v", arbNew.URL, cands)
	}
}

func TestBroker_SendCommandAndSubmitPassiveRetryOn503And409(t *testing.T) {
	const tok = "retry-tok"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		statusCode atomic.Int32
		gotCmdReq  atomic.Value
		gotPassive atomic.Int32
	)
	schedOld := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, int(statusCode.Load()), map[string]string{"error": "wrong owner"})
	})))
	defer schedOld.Close()

	schedNew := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/command":
			var req rpc.CommandRequest
			_ = rpc.DecodeJSON(r, &req)
			gotCmdReq.Store(req)
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		case "/rpc/passive":
			gotPassive.Add(1)
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer schedNew.Close()

	oh, op := hostPortOf(t, schedOld)
	nh, np := hostPortOf(t, schedNew)

	for _, code := range []int{http.StatusMisdirectedRequest, http.StatusServiceUnavailable, http.StatusConflict} {
		statusCode.Store(int32(code))
		gotPassive.Store(0)

		brk := mustNew(t, Options{Name: "broker-retry", Token: tok, Store: memory.New(), Logger: discard})
		brk.leaderEpoch.Store(4)
		brk.mu.Lock()
		brk.configPushed = true
		brk.active = true
		brk.schedulers = []rpc.PeerEndpoint{
			{Name: "sched-old", Role: domain.RoleScheduler, Address: oh, Port: op, Active: true, SchedulerEpoch: 1},
			{Name: "sched-new", Role: domain.RoleScheduler, Address: nh, Port: np, Active: true, SchedulerEpoch: 3},
		}
		brk.hostRoutes = map[string]string{"web-01": schedOld.URL}
		brk.mu.Unlock()

		if err := brk.SendCommand(context.Background(), domain.ExternalCommand{
			Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "web-01",
		}); err != nil {
			t.Fatalf("HTTP %d: SendCommand retry failed: %v", code, err)
		}
		req, _ := gotCmdReq.Load().(rpc.CommandRequest)
		if req.LeaderEpoch != 4 || req.SchedulerEpoch != 3 || req.HostName != "web-01" {
			t.Fatalf("HTTP %d: unexpected CommandRequest epochs/host: %+v", code, req)
		}

		// Reset stale route for SubmitPassive check.
		brk.mu.Lock()
		brk.hostRoutes["web-01"] = schedOld.URL
		brk.mu.Unlock()
		if err := brk.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{HostName: "web-01", ExitCode: 0, Output: "OK"}); err != nil {
			t.Fatalf("HTTP %d: SubmitPassive retry failed: %v", code, err)
		}
		if gotPassive.Load() != 1 {
			t.Fatalf("HTTP %d: expected SubmitPassive retry to hit schedNew once, got %d", code, gotPassive.Load())
		}
	}
}

func TestBroker_StandbyEpochGuardsAndAuthFailClosed(t *testing.T) {
	const tok = "guard-tok"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var topoHits atomic.Int32
	arbSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: domain.DaemonInfo{Name: "arb-1", Role: domain.RoleArbiter, Active: true}})
		case "/rpc/topology":
			topoHits.Add(1)
			rpc.WriteJSON(w, http.StatusOK, rpc.TopologySnapshot{ConfigHash: "h1"})
		}
	})))
	defer arbSrv.Close()

	brk := mustNew(t, Options{Name: "broker-guard", Token: tok, ArbiterURL: arbSrv.URL, Store: memory.New(), Logger: discard})
	brk.mu.Lock()
	brk.schedState["sched-1"] = schedIngestState{schedulerEpoch: 5}
	brk.mu.Unlock()
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	// Missing X-Fushinban-Role with shared token must fail closed (403) on /rpc/config and /rpc/retention.
	noRoleCli := rpc.NewClient(tok, 5*time.Second)
	if err := noRoleCli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{ConfigHash: "h1", Active: false}); !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 when X-Fushinban-Role omitted on /rpc/config, got %v", err)
	}
	if _, err := noRoleCli.FetchRetention(context.Background(), brkSrv.URL, rpc.RetentionRequest{SchedulerName: "sched-1"}); !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 when X-Fushinban-Role omitted on /rpc/retention, got %v", err)
	}

	// Push Active=false with LeaderEpoch=3, SchedulerEpoch=5 -> standby broker skips pollTopology DB writes.
	arbCli := newRoleClient(tok, domain.RoleArbiter)
	if err := arbCli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{ConfigHash: "h1", Active: false, LeaderEpoch: 3, SchedulerEpoch: 5}); err != nil {
		t.Fatalf("PushConfig standby: %v", err)
	}
	brk.pollTopology(context.Background())
	if topoHits.Load() != 0 {
		t.Fatalf("standby broker must not pollTopology, got %d hits", topoHits.Load())
	}

	// LeaderEpoch=0 rejected when curLeader > 0.
	if err := arbCli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{ConfigHash: "h2", Active: true, LeaderEpoch: 0}); !rpc.IsHTTPStatus(err, http.StatusConflict) {
		t.Fatalf("expected 409 for LeaderEpoch=0 when curLeader=3 on /rpc/config, got %v", err)
	}

	schedCli := newRoleClient(tok, domain.RoleScheduler)
	if _, err := schedCli.FetchRetention(context.Background(), brkSrv.URL, rpc.RetentionRequest{SchedulerName: "sched-1", LeaderEpoch: 0}); !rpc.IsHTTPStatus(err, http.StatusConflict) {
		t.Fatalf("expected 409 for LeaderEpoch=0 when curLeader=3 on /rpc/retention, got %v", err)
	}
	if _, err := schedCli.FetchRetention(context.Background(), brkSrv.URL, rpc.RetentionRequest{SchedulerName: "sched-1", LeaderEpoch: 3, SchedulerEpoch: 4}); !rpc.IsHTTPStatus(err, http.StatusConflict) {
		t.Fatalf("expected 409 for stale SchedulerEpoch=4 < 5, got %v", err)
	}

	// Ping includes SchedulerEpoch.
	pingResp, err := arbCli.Ping(context.Background(), brkSrv.URL)
	if err != nil || pingResp.SchedulerEpoch != 5 || pingResp.LeaderEpoch != 3 {
		t.Fatalf("expected ping SchedulerEpoch=5 LeaderEpoch=3, got %+v err=%v", pingResp, err)
	}
}

func TestBroker_ModulesClonePayloadAndFinalDrain(t *testing.T) {
	const tok = "clone-drain-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Mutating module must NOT corrupt sibling module's brok.Payload.
	mod1 := newRecordingModule("mutator")
	mod1.onHandle = func(_ context.Context, broks []domain.Brok) error {
		if len(broks) > 0 && len(broks[0].Payload) > 0 {
			broks[0].Payload[0] = 'X'
		}
		select {
		case mod1.gotCh <- struct{}{}:
		default:
		}
		return nil
	}
	mod2 := newRecordingModule("reader")
	var gotPayload atomic.Value
	mod2.onHandle = func(_ context.Context, broks []domain.Brok) error {
		if len(broks) > 0 {
			gotPayload.Store(string(broks[0].Payload))
		}
		select {
		case mod2.gotCh <- struct{}{}:
		default:
		}
		return nil
	}
	brk := mustNew(t, Options{
		Name:              "broker-clone",
		Token:             tok,
		Store:             memory.New(),
		RetentionInterval: -1,
		Logger:            discard,
		Modules:           []BrokerModule{mod1, mod2},
	})
	defer brk.CloseModules()

	orig := `{"name":"web-01"}`
	brk.dispatchModules([]domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Payload: json.RawMessage(orig)}})
	for _, m := range []*recordingModule{mod1, mod2} {
		select {
		case <-m.gotCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for module %s", m.name)
		}
	}
	if got, _ := gotPayload.Load().(string); got != orig {
		t.Fatalf("expected unmutated payload %q in sibling module, got %q", orig, got)
	}

	// 2. Marking an active Scheduler Active=false runs one short final drain before releasing lease.
	var finalBrokReady atomic.Bool
	finalPayload, _ := json.Marshal(domain.HostStatus{Name: "final-host", State: domain.HostUp, Output: "drained", UpdatedAt: now})
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if finalBrokReady.Load() {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				Broks:   []domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-drain", Payload: finalPayload}},
				LastSeq: 1,
			})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 0})
	})))
	defer schedSrv.Close()

	st := newHAStore()
	brkDrain := mustNew(t, Options{Name: "broker-drain", Token: tok, Store: st, RetentionInterval: -1, Logger: discard})
	brkSrv := httptest.NewServer(brkDrain.Handler())
	defer brkSrv.Close()
	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h1", Active: true,
		Peers: rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{{Name: "sched-drain", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- brkDrain.Run(ctx) }()
	time.Sleep(50 * time.Millisecond)

	finalBrokReady.Store(true)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h2", Active: true,
		Peers: rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{{Name: "sched-drain", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: false}}},
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := st.GetHost(context.Background(), "final-host"); err == nil && h.Output == "drained" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h, err := st.GetHost(context.Background(), "final-host"); err != nil || h.Output != "drained" {
		t.Fatalf("expected final drain to persist final-host, got %+v err=%v", h, err)
	}
	cancel()
	<-runDone
}

func TestBroker_ColdStartFetchesEarlyNotificationsOnlyWithoutCursor(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	var sawColdStart []string
	var mu sync.Mutex

	initRaw, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-cs",
		Hosts:         []domain.HostStatus{{Name: "h-cs", State: domain.HostUp, Output: "OK", UpdatedAt: now}},
	})
	notifRaw, _ := json.Marshal(domain.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "h-cs", NotificationType: "PROBLEM", State: "DOWN", ContactName: "ops", Output: "cold alert", OccurredAt: now,
	})
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cs := r.URL.Query().Get("cold_start")
		after := r.URL.Query().Get("after")
		mu.Lock()
		sawColdStart = append(sawColdStart, after+":"+cs)
		mu.Unlock()
		if after == "0" && cs == "1" {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        2,
				Reset:          true,
				SchedulerEpoch: 1,
				Broks: []domain.Brok{
					{Seq: 1, Type: domain.BrokNotification, Source: "sched-cs", Timestamp: now, Payload: notifRaw},
					{Seq: 2, Type: domain.BrokInitialSync, Source: "sched-cs", Timestamp: now, Payload: initRaw},
				},
			})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			LastSeq:        2,
			SchedulerEpoch: 1,
		})
	}))
	defer schedSrv.Close()
	sh, sp := testHostPort(t, schedSrv)
	ep := rpc.PeerEndpoint{Name: "sched-cs", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}

	// 1. Fresh store (empty brok_cursors): sends cold_start=1 and persists early notification.
	st1 := memory.New()
	brk1 := mustNew(t, Options{Name: "brk-cs-1", Store: st1, RetentionInterval: -1, Logger: discard})
	brk1.drainSchedulerBroks(context.Background(), ep)
	notifs1, err := st1.ListNotifications(context.Background(), store.HistoryFilter{Limit: 10})
	if err != nil || len(notifs1) != 1 || notifs1[0].Output != "cold alert" {
		t.Fatalf("expected 1 persisted cold-start notification, got %+v err=%v", notifs1, err)
	}
	mu.Lock()
	firstQuery := sawColdStart[0]
	sawColdStart = nil
	mu.Unlock()
	if firstQuery != "0:1" {
		t.Fatalf("expected cold-start query 0:1, got %q", firstQuery)
	}

	// 2. Restarted Broker with existing brok cursor: does NOT send cold_start=1 and does not duplicate.
	st2 := memory.New()
	if err := st2.SaveBrokCursor(context.Background(), store.BrokCursor{SchedulerName: "sched-cs", SchedulerEpoch: 1, LastSeq: 2, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	brk2 := mustNew(t, Options{Name: "brk-cs-2", Store: st2, RetentionInterval: -1, Logger: discard})
	brk2.drainSchedulerBroks(context.Background(), ep)
	mu.Lock()
	secondQuery := sawColdStart[0]
	mu.Unlock()
	if secondQuery != "2:" {
		t.Fatalf("expected resumed broker query 2:, got %q", secondQuery)
	}
	notifs2, err := st2.ListNotifications(context.Background(), store.HistoryFilter{Limit: 10})
	if err != nil || len(notifs2) != 0 {
		t.Fatalf("expected 0 notifications replayed for resumed broker, got %+v err=%v", notifs2, err)
	}
}

func TestBroker_SameNameInstancesNeverShareIngestLease(t *testing.T) {
	const tok = "dup-name-tok"
	now := time.Now().UTC().Truncate(time.Second)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var pollCount atomic.Int64
	p, _ := json.Marshal(domain.HostStatus{Name: "dup-h1", State: domain.HostUp, Output: "OK", UpdatedAt: now})
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pollCount.Add(1)
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:          []domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: p}},
			LastSeq:        1,
			SchedulerEpoch: 1,
		})
	})))
	defer schedSrv.Close()

	st := newHAStore()
	// Two rolling-update pods sharing the exact same --name ("broker-ha").
	brkA := mustNew(t, Options{Name: "broker-ha", Token: tok, Store: st, IngestLeaseTTL: 10 * time.Second, RetentionInterval: -1, Logger: discard})
	brkB := mustNew(t, Options{Name: "broker-ha", Token: tok, Store: st, IngestLeaseTTL: 10 * time.Second, RetentionInterval: -1, Logger: discard})

	if brkA.ingestHolder() == brkB.ingestHolder() {
		t.Fatalf("two Broker instances with the same Name must have distinct ingestHolder values, both got %q", brkA.ingestHolder())
	}
	if !strings.HasPrefix(brkA.ingestHolder(), "broker-ha:") || !strings.HasPrefix(brkB.ingestHolder(), "broker-ha:") {
		t.Fatalf("expected Name:instanceID format, got %q and %q", brkA.ingestHolder(), brkB.ingestHolder())
	}

	sh, sp := hostPortOf(t, schedSrv)
	for _, b := range []*Daemon{brkA, brkB} {
		srv := httptest.NewServer(b.Handler())
		cli := newRoleClient(tok, domain.RoleArbiter)
		if err := cli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{
			ConfigHash: "cfg-dup",
			Active:     true,
			Peers: rpc.PeerDirectory{
				Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
			},
		}); err != nil {
			srv.Close()
			t.Fatalf("PushConfig: %v", err)
		}
		srv.Close()
	}

	// Pod A acquires lease and polls sched-1 once.
	brkA.pollBroks(context.Background())
	if pollCount.Load() != 1 {
		t.Fatalf("expected pod A to poll once, got %d", pollCount.Load())
	}

	// Pod B (with the SAME --name!) must NOT share pod A's lease epoch and MUST skip polling!
	brkB.pollBroks(context.Background())
	if pollCount.Load() != 1 {
		t.Fatalf("pod B with duplicate --name double-ingested from sched-1! pollCount=%d", pollCount.Load())
	}
}
