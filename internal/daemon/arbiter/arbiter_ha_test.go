// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// haMemoryStore wraps *memory.Store and implements store.LeaseStore and
// store.CanonicalConfigStore for comprehensive Arbiter HA unit tests.
type haMemoryStore struct {
	*memory.Store

	haMu             sync.Mutex
	leases           map[string]store.Lease
	lastEpoch        map[string]int64
	leaseErr         error
	listCanonicalErr error
	releaseCnt       atomic.Int32

	canonical map[string]store.CanonicalConfigFile
}

var (
	_ store.Store                = (*haMemoryStore)(nil)
	_ store.LeaseStore           = (*haMemoryStore)(nil)
	_ store.CanonicalConfigStore = (*haMemoryStore)(nil)
)

func newHAMemoryStore() *haMemoryStore {
	return &haMemoryStore{
		Store:     memory.New(),
		leases:    make(map[string]store.Lease),
		lastEpoch: make(map[string]int64),
		canonical: make(map[string]store.CanonicalConfigFile),
	}
}

func (s *haMemoryStore) setLeaseErr(err error) {
	s.haMu.Lock()
	s.leaseErr = err
	s.haMu.Unlock()
}

func (s *haMemoryStore) setListCanonicalErr(err error) {
	s.haMu.Lock()
	s.listCanonicalErr = err
	s.haMu.Unlock()
}

func (s *haMemoryStore) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return store.Lease{}, false, ctx.Err()
	}
	s.haMu.Lock()
	defer s.haMu.Unlock()
	if s.leaseErr != nil {
		return store.Lease{}, false, s.leaseErr
	}
	now := time.Now().UTC()
	cur, ok := s.leases[key]
	if ok && cur.ExpiresAt.After(now) {
		if cur.Holder == holder {
			cur.ExpiresAt = now.Add(ttl)
			s.leases[key] = cur
			return cur, true, nil
		}
		return cur, false, nil
	}
	nextEpoch := s.lastEpoch[key] + 1
	s.lastEpoch[key] = nextEpoch
	l := store.Lease{
		Key:       key,
		Holder:    holder,
		Epoch:     nextEpoch,
		ExpiresAt: now.Add(ttl),
	}
	s.leases[key] = l
	return l, true, nil
}

func (s *haMemoryStore) ReleaseLease(_ context.Context, key, holder string) error {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	s.releaseCnt.Add(1)
	if cur, ok := s.leases[key]; ok && cur.Holder == holder {
		delete(s.leases, key)
	}
	return nil
}

func (s *haMemoryStore) GetLease(_ context.Context, key string) (*store.Lease, error) {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	cur, ok := s.leases[key]
	if !ok || !cur.ExpiresAt.After(time.Now().UTC()) {
		return nil, store.ErrNotFound
	}
	cp := cur
	return &cp, nil
}

func (s *haMemoryStore) ListCanonicalConfigFiles(_ context.Context) ([]store.CanonicalConfigFile, error) {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	if s.listCanonicalErr != nil {
		return nil, s.listCanonicalErr
	}
	out := make([]store.CanonicalConfigFile, 0, len(s.canonical))
	for _, f := range s.canonical {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (s *haMemoryStore) GetCanonicalConfigFile(_ context.Context, path string) (*store.CanonicalConfigFile, error) {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	f, ok := s.canonical[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := f
	return &cp, nil
}

func (s *haMemoryStore) PutCanonicalConfigFile(_ context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	cur, existed := s.canonical[file.Path]
	if expectedSHA256 != "" {
		if !existed || !strings.EqualFold(cur.SHA256, expectedSHA256) {
			return nil, store.ErrConflict
		}
	}
	if file.SHA256 == "" {
		file.SHA256 = sha256Hex([]byte(file.Content))
	}
	file.Version = cur.Version + 1
	if file.UpdatedAt.IsZero() {
		file.UpdatedAt = time.Now().UTC()
	}
	s.canonical[file.Path] = file
	cp := file
	return &cp, nil
}

func (s *haMemoryStore) DeleteCanonicalConfigFile(_ context.Context, path string) error {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	if _, ok := s.canonical[path]; !ok {
		return store.ErrNotFound
	}
	delete(s.canonical, path)
	return nil
}

func (s *haMemoryStore) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaderEpoch int64) (*store.CanonicalConfigFile, error) {
	if leaseKey != "" {
		s.haMu.Lock()
		cur, ok := s.leases[leaseKey]
		s.haMu.Unlock()
		if !ok || !cur.ExpiresAt.After(time.Now().UTC()) || cur.Epoch != leaderEpoch {
			return nil, store.ErrLeaseNotHeld
		}
	}
	return s.PutCanonicalConfigFile(ctx, file, expectedSHA256)
}

func (s *haMemoryStore) DeleteCanonicalConfigFileFenced(ctx context.Context, path, expectedSHA256, leaseKey string, leaderEpoch int64) error {
	s.haMu.Lock()
	if leaseKey != "" {
		cur, ok := s.leases[leaseKey]
		if !ok || !cur.ExpiresAt.After(time.Now().UTC()) || cur.Epoch != leaderEpoch {
			s.haMu.Unlock()
			return store.ErrLeaseNotHeld
		}
	}
	cur, ok := s.canonical[path]
	if !ok {
		s.haMu.Unlock()
		return store.ErrNotFound
	}
	if expectedSHA256 != "" && !strings.EqualFold(cur.SHA256, expectedSHA256) {
		s.haMu.Unlock()
		return store.ErrConflict
	}
	delete(s.canonical, path)
	s.haMu.Unlock()
	return nil
}

func (s *haMemoryStore) ApplyCanonicalConfigBatchFenced(_ context.Context, leaseKey string, leaderEpoch int64, puts []domain.ConfigFileEntry, deletes []string) error {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	if leaseKey != "" {
		cur, ok := s.leases[leaseKey]
		if !ok || !cur.ExpiresAt.After(time.Now().UTC()) || cur.Epoch != leaderEpoch {
			return store.ErrLeaseNotHeld
		}
	}
	now := time.Now().UTC()
	for _, path := range deletes {
		delete(s.canonical, path)
	}
	for _, p := range puts {
		sha := p.SHA256
		if sha == "" {
			sha = sha256Hex([]byte(p.Content))
		}
		ts := p.UpdatedAt
		if ts.IsZero() {
			ts = now
		}
		cur := s.canonical[p.Path]
		s.canonical[p.Path] = store.CanonicalConfigFile{
			Path:      p.Path,
			Content:   p.Content,
			SHA256:    sha,
			Version:   cur.Version + 1,
			UpdatedAt: ts,
		}
	}
	return nil
}

func (s *haMemoryStore) SeedCanonicalConfigFiles(_ context.Context, files []store.CanonicalConfigFile) (bool, error) {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	if len(s.canonical) > 0 {
		return false, nil
	}
	for _, f := range files {
		if f.SHA256 == "" {
			f.SHA256 = sha256Hex([]byte(f.Content))
		}
		f.Version = 1
		if f.UpdatedAt.IsZero() {
			f.UpdatedAt = time.Now().UTC()
		}
		s.canonical[f.Path] = f
	}
	return len(files) > 0, nil
}

const minimalValidCfg = `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`

func writeMinimalCfgDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "extra"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_file=base.cfg\ncfg_dir=extra\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.cfg"), []byte(minimalValidCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestArbiter_LeaseFencingMonotonicEpochsAndReleaseOnShutdown(t *testing.T) {
	st := newHAMemoryStore()
	dir1 := writeMinimalCfgDir(t)
	dir2 := writeMinimalCfgDir(t)

	var (
		mu          sync.Mutex
		pushes      []rpc.PushConfigRequest
		satHash     string
		satSchedEp  int64
		pingSchedEp atomic.Int64
	)
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			h := satHash
			ep := satSchedEp
			mu.Unlock()
			if override := pingSchedEp.Load(); override > ep {
				ep = override
			}
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:           domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				ConfigHash:     h,
				SchedulerEpoch: ep,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			if err := rpc.DecodeJSON(r, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			satHash = req.ConfigHash
			satSchedEp = req.SchedulerEpoch
			pushes = append(pushes, req)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer satSrv.Close()
	sh, sp := hostPort(t, satSrv)

	sats := []domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	arb1, err := New(Options{
		Name:              "arbiter-1",
		ConfigDir:         dir1,
		Address:           "127.0.0.1",
		Port:              17770,
		HeartbeatInterval: 20 * time.Millisecond,
		LeaseTTL:          5 * time.Second,
		Store:             st,
		Satellites:        sats,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("New arb1: %v", err)
	}
	arb2, err := New(Options{
		Name:              "arbiter-2",
		ConfigDir:         dir2,
		Address:           "127.0.0.1",
		Port:              17771,
		HeartbeatInterval: 20 * time.Millisecond,
		LeaseTTL:          5 * time.Second,
		Store:             st,
		Satellites:        sats,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("New arb2: %v", err)
	}

	// Both start standby until LeaseStore acquisition succeeds.
	if arb1.Active() || arb2.Active() {
		t.Fatalf("expected both arbiters inactive before lease acquisition, got arb1=%v arb2=%v", arb1.Active(), arb2.Active())
	}

	ctx := context.Background()

	// Run arb1 briefly so it acquires lease=1, pushes config, then cancels and releases lease cleanly.
	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- arb1.Run(runCtx) }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if arb1.Active() {
			mu.Lock()
			n := len(pushes)
			mu.Unlock()
			if n >= 1 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !arb1.Active() || arb1.LeaderEpoch() != 1 {
		cancelRun()
		<-runDone
		t.Fatalf("expected arb1 active with epoch 1, got active=%v epoch=%d", arb1.Active(), arb1.LeaderEpoch())
	}

	// Verify TopologySnapshot, PingResponse, PushConfigRequest, and PeerEndpoint carry epochs.
	topo := arb1.Topology()
	if topo.LeaderEpoch != 1 {
		cancelRun()
		<-runDone
		t.Fatalf("expected Topology.LeaderEpoch=1, got %d", topo.LeaderEpoch)
	}
	rec := httptest.NewRecorder()
	pingReq := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
	pingReq.RemoteAddr = "127.0.0.1:1234"
	arb1.Handler().ServeHTTP(rec, pingReq)
	var pingResp rpc.PingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &pingResp); err != nil {
		cancelRun()
		<-runDone
		t.Fatalf("decode ping: %v", err)
	}
	if !pingResp.Info.Active || pingResp.LeaderEpoch != 1 || pingResp.SchedulerEpoch != 1 {
		cancelRun()
		<-runDone
		t.Fatalf("unexpected ping response epochs: %+v", pingResp)
	}

	mu.Lock()
	firstPush := pushes[0]
	mu.Unlock()
	if firstPush.LeaderEpoch != 1 || firstPush.SchedulerEpoch != 1 {
		cancelRun()
		<-runDone
		t.Fatalf("expected push LeaderEpoch=1 SchedulerEpoch=1, got %d/%d", firstPush.LeaderEpoch, firstPush.SchedulerEpoch)
	}
	if len(firstPush.Peers.Schedulers) != 1 || firstPush.Peers.Schedulers[0].LeaderEpoch != 1 || firstPush.Peers.Schedulers[0].SchedulerEpoch != 1 {
		cancelRun()
		<-runDone
		t.Fatalf("expected PeerEndpoint epochs populated, got %+v", firstPush.Peers.Schedulers)
	}

	// While arb1 holds lease, arb2 stays standby and must NOT dispatch or allow config mutations.
	arb2.Reconcile(ctx)
	if arb2.Active() {
		cancelRun()
		<-runDone
		t.Fatal("expected arb2 to remain standby while arb1 holds lease")
	}
	rawPut, _ := json.Marshal(rpc.SaveConfigFileRequest{Path: "extra/denied.cfg", Content: minimalValidCfg})
	rec = httptest.NewRecorder()
	putReq2 := httptest.NewRequest(http.MethodPut, "/rpc/files", bytes.NewReader(rawPut))
	putReq2.RemoteAddr = "127.0.0.1:1234"
	arb2.Handler().ServeHTTP(rec, putReq2)
	if rec.Code != http.StatusConflict {
		cancelRun()
		<-runDone
		t.Fatalf("expected HTTP 409 on standby PUT /rpc/files, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	delReq2 := httptest.NewRequest(http.MethodDelete, "/rpc/files?path=base.cfg", nil)
	delReq2.RemoteAddr = "127.0.0.1:1234"
	arb2.Handler().ServeHTTP(rec, delReq2)
	if rec.Code != http.StatusConflict {
		cancelRun()
		<-runDone
		t.Fatalf("expected HTTP 409 on standby DELETE /rpc/files, got %d: %s", rec.Code, rec.Body.String())
	}

	// Shut down arb1 -> must release lease cleanly.
	cancelRun()
	if err := <-runDone; err != nil {
		t.Fatalf("arb1 Run returned error: %v", err)
	}
	if st.releaseCnt.Load() < 1 {
		t.Fatal("expected arb1 to release leader lease on Run exit")
	}
	if arb1.Active() {
		t.Fatal("expected arb1 inactive after Run exit")
	}

	// Simulate satellite reporting higher SchedulerEpoch=7 from prior cluster history;
	// arb2 taking over MUST seed its schedulerEpoch monotonically (>= 7)!
	pingSchedEp.Store(7)
	arb2.Reconcile(ctx)
	if !arb2.Active() || arb2.LeaderEpoch() != 2 {
		t.Fatalf("expected arb2 active with LeaderEpoch=2 after takeover, got active=%v epoch=%d", arb2.Active(), arb2.LeaderEpoch())
	}
	if arb2.SchedulerEpoch() < 7 {
		t.Fatalf("expected arb2 to seed monotonic SchedulerEpoch >= 7 from satellite ping, got %d", arb2.SchedulerEpoch())
	}
	mu.Lock()
	lastPush := pushes[len(pushes)-1]
	pushCountAfterTakeover := len(pushes)
	mu.Unlock()
	if lastPush.LeaderEpoch != 2 || lastPush.SchedulerEpoch != 8 {
		t.Fatalf("expected arb2 takeover push LeaderEpoch=2 SchedulerEpoch=8, got %d/%d", lastPush.LeaderEpoch, lastPush.SchedulerEpoch)
	}

	// arb1 reconciling while arb2 holds lease stays stepped down and does not push.
	arb1.Reconcile(ctx)
	if arb1.Active() {
		t.Fatal("expected arb1 to remain stepped down while arb2 holds lease")
	}
	mu.Lock()
	if len(pushes) != pushCountAfterTakeover {
		mu.Unlock()
		t.Fatalf("expected stepped-down arb1 not to push, got %d pushes vs %d", len(pushes), pushCountAfterTakeover)
	}
	mu.Unlock()

	// LeaseStore transient error forces arb2 to step down cleanly without dispatching.
	st.setLeaseErr(errors.New("postgres unavailable"))
	arb2.Reconcile(ctx)
	if arb2.Active() {
		t.Fatal("expected arb2 to step down on LeaseStore error")
	}
}

func TestArbiter_CanonicalConfigStoreSyncOptimisticLockAndGuards(t *testing.T) {
	st := newHAMemoryStore()
	dir1 := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. ReadOnlyConfig rejects PUT and DELETE with HTTP 403 Forbidden.
	roArb, err := New(Options{
		Name:           "arbiter-ro",
		ConfigDir:      dir1,
		ReadOnlyConfig: true,
		Logger:         discard,
	})
	if err != nil {
		t.Fatalf("New roArb: %v", err)
	}
	rawPut, _ := json.Marshal(rpc.SaveConfigFileRequest{Path: "extra/ro.cfg", Content: minimalValidCfg})
	rec := httptest.NewRecorder()
	putReq := httptest.NewRequest(http.MethodPut, "/rpc/files", bytes.NewReader(rawPut))
	putReq.RemoteAddr = "127.0.0.1:1234"
	roArb.Handler().ServeHTTP(rec, putReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 on ReadOnlyConfig PUT, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	delReq := httptest.NewRequest(http.MethodDelete, "/rpc/files?path=base.cfg", nil)
	delReq.RemoteAddr = "127.0.0.1:1234"
	roArb.Handler().ServeHTTP(rec, delReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 on ReadOnlyConfig DELETE, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Active leader seeds CanonicalConfigStore on first acquisition.
	arb1, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: dir1,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Logger:    discard,
	})
	if err != nil {
		t.Fatalf("New arb1: %v", err)
	}
	ctx := context.Background()
	arb1.Reconcile(ctx)
	if !arb1.Active() {
		t.Fatal("expected arb1 to become active leader")
	}
	seeded, err := st.ListCanonicalConfigFiles(ctx)
	if err != nil || len(seeded) != 2 {
		t.Fatalf("expected 2 seeded canonical files (base.cfg, shinken.cfg), got len=%d err=%v", len(seeded), err)
	}

	// 3. Optimistic ExpectedSHA256 enforcement.
	baseEntry, err := arb1.GetConfigFile("base.cfg")
	if err != nil {
		t.Fatalf("GetConfigFile base.cfg: %v", err)
	}
	putHTTP := func(a *Daemon, req rpc.SaveConfigFileRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(req)
		rr := httptest.NewRecorder()
		putHTTPReq := httptest.NewRequest(http.MethodPut, "/rpc/files", bytes.NewReader(raw))
		putHTTPReq.RemoteAddr = "127.0.0.1:1234"
		a.Handler().ServeHTTP(rr, putHTTPReq)
		return rr
	}

	// Mismatched ExpectedSHA256 -> HTTP 409 Conflict.
	rec = putHTTP(arb1, rpc.SaveConfigFileRequest{
		Path:           "base.cfg",
		Content:        minimalValidCfg + "\n# edit\n",
		ExpectedSHA256: "deadbeef",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 on SHA mismatch, got %d: %s", rec.Code, rec.Body.String())
	}

	// Matching ExpectedSHA256 -> HTTP 200 OK.
	updatedBase := minimalValidCfg + "\n# comment-v2\n"
	rec = putHTTP(arb1, rpc.SaveConfigFileRequest{
		Path:           "base.cfg",
		Content:        updatedBase,
		Author:         "ops",
		ExpectedSHA256: baseEntry.SHA256,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 on matching SHA, got %d: %s", rec.Code, rec.Body.String())
	}

	// Canonical store conflict (simulate concurrent canonical update with different SHA) -> HTTP 409 Conflict.
	curBase, _ := arb1.GetConfigFile("base.cfg")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path:    "base.cfg",
		Content: minimalValidCfg + "\n# external-update\n",
		SHA256:  sha256Hex([]byte(minimalValidCfg + "\n# external-update\n")),
	}, "")
	rec = putHTTP(arb1, rpc.SaveConfigFileRequest{
		Path:           "base.cfg",
		Content:        minimalValidCfg + "\n# stale-writer\n",
		ExpectedSHA256: curBase.SHA256,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 on canonical store ErrConflict, got %d: %s", rec.Code, rec.Body.String())
	}
	// Restore canonical base.cfg to match disk before next steps.
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path:    "base.cfg",
		Content: curBase.Content,
		SHA256:  curBase.SHA256,
	}, "")

	// 4. Save extra/h2.cfg on arb1 -> persisted in CanonicalConfigStore.
	h2Cfg := `
define host {
	host_name h2
	address 127.0.0.2
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	rec = putHTTP(arb1, rpc.SaveConfigFileRequest{Path: "extra/h2.cfg", Content: h2Cfg, Author: "admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("save extra/h2.cfg failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "extra/h2.cfg"); err != nil {
		t.Fatalf("expected extra/h2.cfg in canonical store: %v", err)
	}

	// 5. Spare arbiter starts with an EMPTY local ConfigDir and hydrates from CanonicalConfigStore on startup!
	dir2 := t.TempDir()
	arb2, err := New(Options{
		Name:      "arbiter-2",
		ConfigDir: dir2,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Logger:    discard,
	})
	if err != nil {
		t.Fatalf("New arb2 with empty dir + canonical store: %v", err)
	}
	if arb2.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected arb2 to hydrate 2 hosts on startup from canonical store, got %d", arb2.Topology().Counts["hosts"])
	}

	// 6. Save extra/h3.cfg on arb1 AFTER arb2 booted, then hand off lease to arb2:
	//    arb2 MUST sync extra/h3.cfg on leader acquisition and reload to 3 hosts!
	h3Cfg := `
define host {
	host_name h3
	address 127.0.0.3
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	rec = putHTTP(arb1, rpc.SaveConfigFileRequest{Path: "extra/h3.cfg", Content: h3Cfg, Author: "admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("save extra/h3.cfg failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = st.ReleaseLease(ctx, arbiterLeaderLeaseKey, arb1.leaseHolder())

	arb2.Reconcile(ctx)
	if !arb2.Active() {
		t.Fatal("expected arb2 to acquire lease")
	}
	if arb2.Topology().Counts["hosts"] != 3 {
		t.Fatalf("expected arb2 to sync extra/h3.cfg on takeover and have 3 hosts, got %d", arb2.Topology().Counts["hosts"])
	}

	// 7. Delete extra/h3.cfg on arb2 -> deleted from canonical store -> hand back to arb1 -> arb1 prunes extra/h3.cfg!
	rec = httptest.NewRecorder()
	delH3Req := httptest.NewRequest(http.MethodDelete, "/rpc/files?path=extra/h3.cfg", nil)
	delH3Req.RemoteAddr = "127.0.0.1:1234"
	arb2.Handler().ServeHTTP(rec, delH3Req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete extra/h3.cfg on arb2 failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "extra/h3.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected extra/h3.cfg deleted from canonical store, got err=%v", err)
	}

	_ = st.ReleaseLease(ctx, arbiterLeaderLeaseKey, arb2.leaseHolder())
	arb1.Reconcile(ctx) // steps down? No, lease was released so arb1 acquires!
	// Ensure arb1 knew it wasn't active before takeover by simulating brief loss first.
	_ = st.ReleaseLease(ctx, arbiterLeaderLeaseKey, arb1.leaseHolder())
	arb2.Reconcile(ctx)
	arb1.Reconcile(ctx) // arb1 steps down because arb2 holds lease
	_ = st.ReleaseLease(ctx, arbiterLeaderLeaseKey, arb2.leaseHolder())
	arb1.Reconcile(ctx) // arb1 acquires lease -> syncs canonical store -> prunes extra/h3.cfg!
	if !arb1.Active() {
		t.Fatal("expected arb1 active after re-acquiring lease")
	}
	if arb1.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected arb1 to prune deleted extra/h3.cfg on takeover and have 2 hosts, got %d", arb1.Topology().Counts["hosts"])
	}
	if _, err := os.Stat(filepath.Join(dir1, "extra", "h3.cfg")); !os.IsNotExist(err) {
		t.Fatal("expected extra/h3.cfg removed from arb1 local ConfigDir after canonical sync")
	}
}

func TestArbiter_SaveConfigFileRollbackOnReloadFailure(t *testing.T) {
	st := newHAMemoryStore()
	dir := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	arb, err := New(Options{
		Name:      "arbiter-rb",
		ConfigDir: dir,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Logger:    discard,
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	ctx := context.Background()
	arb.Reconcile(ctx) // acquire lease & seed canonical store

	origDisk, err := os.ReadFile(filepath.Join(dir, "base.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	origHash := arb.Topology().ConfigHash

	// Inject disk write failure AFTER in-memory validation and canonical DB write succeed.
	arb.writeFileFn = func(*os.Root, string, []byte) error {
		return errors.New("injected disk write failure")
	}

	// Case 1: Updating existing file must roll back canonical store and leave disk + live config untouched.
	if _, err := arb.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{
		Path:    "base.cfg",
		Content: minimalValidCfg + "\n# should-rollback\n",
	}); err == nil {
		t.Fatal("expected SaveConfigFile error on injected disk write failure")
	}
	afterDisk, err := os.ReadFile(filepath.Join(dir, "base.cfg"))
	if err != nil || string(afterDisk) != string(origDisk) {
		t.Fatalf("expected base.cfg untouched on disk, got err=%v content=%q", err, string(afterDisk))
	}
	cf, err := st.GetCanonicalConfigFile(ctx, "base.cfg")
	if err != nil || cf.Content != string(origDisk) {
		t.Fatalf("expected base.cfg rolled back in canonical store, got err=%v content=%q", err, cf.Content)
	}
	if arb.Topology().ConfigHash != origHash {
		t.Fatal("expected live config hash preserved after write failure rollback")
	}

	// Case 2: Creating a brand-new file must remove canonical store entry on rollback.
	newCfg := `
define host {
	host_name h-rollback
	address 127.0.0.99
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if _, err := arb.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{
		Path:    "extra/new-rb.cfg",
		Content: newCfg,
	}); err == nil {
		t.Fatal("expected SaveConfigFile error for new file on injected disk write failure")
	}
	if _, err := os.Stat(filepath.Join(dir, "extra", "new-rb.cfg")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created file absent on rollback, stat err=%v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "extra/new-rb.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected newly created file removed from canonical store on rollback, got err=%v", err)
	}
}

func TestArbiter_ConfineConfigPathSymlinkEscapeAndCopyDir(t *testing.T) {
	parent := t.TempDir()
	cfgDir := filepath.Join(parent, "cfg")
	outsideDir := filepath.Join(parent, "outside")
	if err := os.MkdirAll(filepath.Join(cfgDir, "extra"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "shinken.cfg"), []byte("cfg_file=base.cfg\ncfg_dir=extra\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "base.cfg"), []byte(minimalValidCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.cfg"), []byte(minimalValidCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Probe whether this environment permits creating file symlinks (unprivileged Windows
	// requires Admin/Developer Mode for file symlinks, but NTFS directory junctions work unprivileged).
	probeLink := filepath.Join(cfgDir, "probe.cfg")
	if err := os.Symlink(filepath.Join(outsideDir, "secret.cfg"), probeLink); err != nil {
		if runtime.GOOS == "windows" {
			// Verify real OS reparse-point escape rejection via NTFS directory junction.
			escapeDir := filepath.Join(cfgDir, "extra", "escape_dir")
			cmd := exec.Command("cmd", "/c", "mklink", "/J", escapeDir, outsideDir)
			if out, jerr := cmd.CombinedOutput(); jerr != nil {
				t.Skipf("symlinks and junctions unavailable: symlink=%v junction=%v (%s)", err, jerr, string(out))
			}
			defer func() { _ = os.Remove(escapeDir) }()

			if _, cerr := confineConfigPath(cfgDir, "extra/escape_dir/secret.cfg"); !errors.Is(cerr, errInvalidConfigPath) {
				t.Fatalf("expected errInvalidConfigPath for existing file via escaping junction, got %v", cerr)
			}
			if _, cerr := confineConfigPath(cfgDir, "extra/escape_dir/new_pwn.cfg"); !errors.Is(cerr, errInvalidConfigPath) {
				t.Fatalf("expected errInvalidConfigPath for non-existent file via escaping junction, got %v", cerr)
			}
			if _, cerr := collectVirtualConfigFiles(cfgDir, fileOverlay{}); !errors.Is(cerr, errInvalidConfigPath) {
				t.Fatalf("expected collectVirtualConfigFiles to reject escaping junction, got %v", cerr)
			}
			return
		}
		t.Skipf("os.Symlink unavailable in this environment: %v", err)
	}
	_ = os.Remove(probeLink)

	// 1. Existing symlink pointing outside ConfigDir must be rejected by confineConfigPath & HTTP API.
	escapeFile := filepath.Join(cfgDir, "extra", "escape.cfg")
	if err := os.Symlink(filepath.Join(outsideDir, "secret.cfg"), escapeFile); err != nil {
		t.Fatal(err)
	}
	if _, err := confineConfigPath(cfgDir, "extra/escape.cfg"); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected errInvalidConfigPath for escaping file symlink, got %v", err)
	}

	// 2. Symlink directory pointing outside ConfigDir with a non-existent target file must be rejected!
	escapeDir := filepath.Join(cfgDir, "extra", "escape_dir")
	if err := os.Symlink(outsideDir, escapeDir); err != nil {
		t.Fatal(err)
	}
	if _, err := confineConfigPath(cfgDir, "extra/escape_dir/new_pwn.cfg"); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected errInvalidConfigPath for non-existent file under escaping dir symlink, got %v", err)
	}

	// 3. Dangling symlink pointing outside ConfigDir must be rejected!
	danglingLink := filepath.Join(cfgDir, "extra", "dangling.cfg")
	if err := os.Symlink(filepath.Join(outsideDir, "does_not_exist.cfg"), danglingLink); err != nil {
		t.Fatal(err)
	}
	if _, err := confineConfigPath(cfgDir, "extra/dangling.cfg"); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected errInvalidConfigPath for dangling escaping symlink, got %v", err)
	}

	// 4. collectVirtualConfigFiles must reject escaping symlinks inside ConfigDir.
	if _, err := collectVirtualConfigFiles(cfgDir, fileOverlay{}); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected collectVirtualConfigFiles to reject escaping symlink, got %v", err)
	}

	// Remove escaping symlinks; test valid internal regular-file symlink collection & confinement!
	_ = os.Remove(escapeFile)
	_ = os.Remove(escapeDir)
	_ = os.Remove(danglingLink)

	internalSrc := filepath.Join(cfgDir, "host_template.txt")
	internalHostCfg := `
define host {
	host_name h-linked
	address 127.0.0.55
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(internalSrc, []byte(internalHostCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	internalLink := filepath.Join(cfgDir, "extra", "linked.cfg")
	if err := os.Symlink(internalSrc, internalLink); err != nil {
		t.Fatal(err)
	}

	if _, err := confineConfigPath(cfgDir, "extra/linked.cfg"); err != nil {
		t.Fatalf("expected valid intra-ConfigDir symlink to be accepted, got %v", err)
	}

	vFiles, err := collectVirtualConfigFiles(cfgDir, fileOverlay{})
	if err != nil {
		t.Fatalf("collectVirtualConfigFiles with valid internal symlink failed: %v", err)
	}
	if copied, ok := vFiles["extra/linked.cfg"]; !ok || !strings.Contains(copied, "h-linked") {
		t.Fatalf("expected collectVirtualConfigFiles to read internal regular-file symlink, got ok=%v content=%q", ok, copied)
	}
}

func TestArbiter_PerSatelliteTrackingGzipRoleAndIsolatesFailure(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		schedMu     sync.Mutex
		schedHash   string
		schedPushes int
		sawGzip     bool
		sawRole     string
	)
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			schedMu.Lock()
			h := schedHash
			schedMu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			if err := rpc.DecodeJSON(r, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			schedMu.Lock()
			schedPushes++
			schedHash = req.ConfigHash
			if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
				sawGzip = true
			}
			sawRole = r.Header.Get(rpc.RoleHeader)
			schedMu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer schedSrv.Close()

	var (
		recvFail   atomic.Bool
		recvPushes atomic.Int32
		recvHashMu sync.Mutex
		recvHash   string
	)
	recvFail.Store(true)
	recvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			recvHashMu.Lock()
			h := recvHash
			recvHashMu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "recv-1", Role: domain.RoleReceiver, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			recvPushes.Add(1)
			if recvFail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			recvHashMu.Lock()
			recvHash = req.ConfigHash
			recvHashMu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer recvSrv.Close()

	sh, sp := hostPort(t, schedSrv)
	rh, rp := hostPort(t, recvSrv)

	arb, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: dir,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
			{Name: "recv-1", Role: domain.RoleReceiver, Realm: "All", Address: rh, Port: rp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	ctx := context.Background()
	for range 5 {
		arb.Reconcile(ctx)
	}

	schedMu.Lock()
	gotSchedPushes := schedPushes
	gotGzip := sawGzip
	gotRole := sawRole
	schedMu.Unlock()

	if gotSchedPushes != 1 {
		t.Fatalf("expected healthy sched-1 pushed EXACTLY ONCE despite 5 failing recv-1 pushes, got %d", gotSchedPushes)
	}
	if recvPushes.Load() != 5 {
		t.Fatalf("expected failing recv-1 retried 5 times, got %d", recvPushes.Load())
	}
	if !gotGzip {
		t.Fatal("expected Arbiter RPC client to gzip-compress PushConfig requests")
	}
	if gotRole != string(domain.RoleArbiter) {
		t.Fatalf("expected X-Fushinban-Role=%q, got %q", domain.RoleArbiter, gotRole)
	}

	// Receiver recovers -> ONLY recv-1 is pushed; sched-1 remains at 1 push.
	recvFail.Store(false)
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)

	schedMu.Lock()
	gotSchedPushes = schedPushes
	schedMu.Unlock()
	if gotSchedPushes != 1 {
		t.Fatalf("expected sched-1 still at 1 push after recv-1 recovery, got %d", gotSchedPushes)
	}
	if recvPushes.Load() != 6 {
		t.Fatalf("expected recv-1 synced on 6th push and silent on 7th, got %d", recvPushes.Load())
	}

	// Simulate cold restart of sched-1 (empty ConfigHash on ping) -> Arbiter detects restart,
	// increments SchedulerEpoch, re-pushes sched-1 AND updates PeerDirectory epoch on recv-1.
	schedMu.Lock()
	schedHash = ""
	schedMu.Unlock()
	arb.Reconcile(ctx)
	schedMu.Lock()
	gotSchedPushes = schedPushes
	schedMu.Unlock()
	if gotSchedPushes != 2 || recvPushes.Load() != 7 || arb.SchedulerEpoch() != 2 {
		t.Fatalf("expected restart re-push with bumped epoch (sched=2, recv=7, epoch=2), got sched=%d recv=%d epoch=%d",
			gotSchedPushes, recvPushes.Load(), arb.SchedulerEpoch())
	}
}

func TestArbiter_MultiPrimaryFailoverAndOrderedDrain(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	type pushEvent struct {
		name           string
		active         bool
		drain          bool
		leaderEpoch    int64
		schedulerEpoch int64
		at             time.Time
	}

	var (
		evMu   sync.Mutex
		events []pushEvent
	)

	type fakeSat struct {
		name   string
		role   domain.DaemonRole
		down   atomic.Bool
		mu     sync.Mutex
		active bool
		hash   string
		epoch  int64
		srv    *httptest.Server
	}

	makeFakeSat := func(name string, role domain.DaemonRole) *fakeSat {
		fs := &fakeSat{name: name, role: role}
		fs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if fs.down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			switch r.URL.Path {
			case "/rpc/ping":
				fs.mu.Lock()
				h, ep, act := fs.hash, fs.epoch, fs.active
				fs.mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info:           domain.DaemonInfo{Name: name, Role: role, Realm: "All", Healthy: true, Active: act},
					ConfigHash:     h,
					SchedulerEpoch: ep,
				})
			case "/rpc/config":
				var req rpc.PushConfigRequest
				_ = rpc.DecodeJSON(r, &req)
				fs.mu.Lock()
				fs.active = req.Active
				fs.hash = req.ConfigHash
				fs.epoch = req.SchedulerEpoch
				fs.mu.Unlock()
				evMu.Lock()
				events = append(events, pushEvent{
					name:           name,
					active:         req.Active,
					drain:          req.Drain,
					leaderEpoch:    req.LeaderEpoch,
					schedulerEpoch: req.SchedulerEpoch,
					at:             time.Now(),
				})
				evMu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			}
		}))
		return fs
	}

	s1 := makeFakeSat("sched-1", domain.RoleScheduler)
	defer s1.srv.Close()
	s2 := makeFakeSat("sched-2", domain.RoleScheduler)
	defer s2.srv.Close()
	sp1 := makeFakeSat("sched-spare-1", domain.RoleScheduler)
	defer sp1.srv.Close()
	sp2 := makeFakeSat("sched-spare-2", domain.RoleScheduler)
	defer sp2.srv.Close()
	pol := makeFakeSat("poller-1", domain.RolePoller)
	defer pol.srv.Close()

	s1h, s1p := hostPort(t, s1.srv)
	s2h, s2p := hostPort(t, s2.srv)
	sp1h, sp1p := hostPort(t, sp1.srv)
	sp2h, sp2p := hostPort(t, sp2.srv)
	polh, polp := hostPort(t, pol.srv)

	drainDelay := 60 * time.Millisecond
	arb, err := New(Options{
		Name:               "arbiter-1",
		ConfigDir:          dir,
		MaxMissed:          2,
		FailoverDrainDelay: drainDelay,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p, Spare: false},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: s2h, Port: s2p, Spare: false},
			{Name: "sched-spare-1", Role: domain.RoleScheduler, Realm: "All", Address: sp1h, Port: sp1p, Spare: true},
			{Name: "sched-spare-2", Role: domain.RoleScheduler, Realm: "All", Address: sp2h, Port: sp2p, Spare: true},
			{Name: "poller-1", Role: domain.RolePoller, Realm: "All", Address: polh, Port: polp, Spare: false},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	isActive := func(fs *fakeSat) bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return fs.active
	}

	ctx := context.Background()
	arb.Reconcile(ctx)
	if !isActive(s1) || !isActive(s2) || isActive(sp1) || isActive(sp2) {
		t.Fatalf("initial active state mismatch: s1=%v s2=%v sp1=%v sp2=%v", isActive(s1), isActive(s2), isActive(sp1), isActive(sp2))
	}

	// 1. Multi-primary failover: kill ONLY sched-2 while sched-1 stays healthy!
	//    sched-spare-1 MUST be promoted (1 spare per unhealthy primary), while sched-spare-2 stays inactive.
	s2.down.Store(true)
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	if !isActive(s1) || !isActive(sp1) || isActive(sp2) {
		t.Fatalf("expected s1=true sp1=true sp2=false after 1 primary failed, got s1=%v sp1=%v sp2=%v", isActive(s1), isActive(sp1), isActive(sp2))
	}
	if arb.SchedulerEpoch() != 2 {
		t.Fatalf("expected SchedulerEpoch=2 after first failover, got %d", arb.SchedulerEpoch())
	}

	// 2. Kill sched-1 too -> BOTH spares must now be active!
	s1.down.Store(true)
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	if !isActive(sp1) || !isActive(sp2) {
		t.Fatalf("expected both spares active when both primaries failed, got sp1=%v sp2=%v", isActive(sp1), isActive(sp2))
	}
	if arb.SchedulerEpoch() != 3 {
		t.Fatalf("expected SchedulerEpoch=3 after second failover, got %d", arb.SchedulerEpoch())
	}

	// 3. Ordered failover on primary recovery: bring sched-2 back!
	//    Tick 1 holds spare active due to failback hysteresis; tick 2 demotes one reachable
	//    spare (sched-spare-2) with Active=false and old SchedulerEpoch=3 FIRST, waits >=
	//    FailoverDrainDelay, increments SchedulerEpoch -> 4, promotes sched-2 (Phase 2a),
	//    and THEN finalizes demotion of sched-spare-2 (Phase 2b)!
	evMu.Lock()
	events = nil
	evMu.Unlock()

	s2.down.Store(false)
	arb.Reconcile(ctx)
	if isActive(s2) || !isActive(sp1) || !isActive(sp2) {
		t.Fatalf("expected failback hysteresis on tick 1 (s2=false sp1=true sp2=true), got s2=%v sp1=%v sp2=%v", isActive(s2), isActive(sp1), isActive(sp2))
	}
	arb.Reconcile(ctx)

	if !isActive(s2) || !isActive(sp1) || isActive(sp2) {
		t.Fatalf("expected s2=true sp1=true sp2=false after s2 recovery, got s2=%v sp1=%v sp2=%v", isActive(s2), isActive(sp1), isActive(sp2))
	}
	if arb.SchedulerEpoch() != 4 {
		t.Fatalf("expected SchedulerEpoch=4 after ordered failback, got %d", arb.SchedulerEpoch())
	}

	evMu.Lock()
	recorded := append([]pushEvent(nil), events...)
	evMu.Unlock()

	var drainEv, finalizeDemoteEv, promoteEv *pushEvent
	for i := range recorded {
		ev := &recorded[i]
		if ev.name == "sched-spare-2" && !ev.active {
			if ev.drain && drainEv == nil {
				drainEv = ev
			} else if !ev.drain {
				finalizeDemoteEv = ev
			}
		}
		if ev.name == "sched-2" && ev.active {
			promoteEv = ev
		}
	}
	if drainEv == nil || finalizeDemoteEv == nil || promoteEv == nil {
		t.Fatalf("expected Phase 1 drain, Phase 2 finalize demote, and promote events, got %+v", recorded)
	}
	if drainEv.schedulerEpoch != 3 {
		t.Fatalf("expected Phase 1 drain push to carry old SchedulerEpoch=3, got %d", drainEv.schedulerEpoch)
	}
	if finalizeDemoteEv.schedulerEpoch != 4 {
		t.Fatalf("expected Phase 2 finalize demote push to carry incremented SchedulerEpoch=4, got %d", finalizeDemoteEv.schedulerEpoch)
	}
	if promoteEv.schedulerEpoch != 4 {
		t.Fatalf("expected promote push to carry incremented SchedulerEpoch=4, got %d", promoteEv.schedulerEpoch)
	}
	gap := promoteEv.at.Sub(drainEv.at)
	if gap < drainDelay-10*time.Millisecond {
		t.Fatalf("expected promote push to wait at least FailoverDrainDelay (%v) after drain push, got %v", drainDelay, gap)
	}

	// 4. Context cancellation during FailoverDrainDelay aborts promotion cleanly without pushing Active=true.
	arb.opts.FailoverDrainDelay = 2 * time.Second
	evMu.Lock()
	events = nil
	evMu.Unlock()

	s1.down.Store(false)
	arb.Reconcile(ctx) // hysteresis tick 1 (keeps s1 inactive)
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	arb.Reconcile(cancelCtx)
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected cancelled FailoverDrainDelay to return promptly, took %v", elapsed)
	}

	evMu.Lock()
	cancelEvents := append([]pushEvent(nil), events...)
	evMu.Unlock()
	for _, ev := range cancelEvents {
		if ev.name == "sched-1" && ev.active {
			t.Fatalf("expected no promotion push to sched-1 when ctx cancelled during drain delay, got %+v", cancelEvents)
		}
	}
}

func TestArbiter_ConsistentHashDispatchStabilityAndFallback(t *testing.T) {
	var b strings.Builder
	b.WriteString(`
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define contact {
	contact_name ops
	email ops@example.com
	host_notification_period 24x7
	service_notification_period 24x7
	host_notification_commands chk
	service_notification_commands chk
}
define realm {
	realm_name Global
	default 1
	realm_members EU
}
define realm {
	realm_name EU
}
`)
	const numHosts = 200
	for i := range numHosts {
		realm := "Global"
		if i%10 == 0 {
			realm = "EU" // child realm falls back to parent Global when no EU scheduler exists
		}
		fmt.Fprintf(&b, `
define host {
	host_name host-%03d
	address 10.0.%d.%d
	check_command chk
	check_period 24x7
	notification_period 24x7
	realm %s
	_ENV prod
}
define service {
	host_name host-%03d
	service_description ping
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`, i, i/250, (i%250)+1, realm, i)
	}
	b.WriteString(`
define hostdependency {
	host_name host-001
	dependent_host_name host-002
	execution_failure_criteria d
}
define hostescalation {
	host_name host-001
	first_notification 2
	last_notification 5
	contacts ops
}
`)

	raw, err := config.ParseText("ring.cfg", b.String())
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	compiled, val, err := config.Compile(raw)
	if err != nil || !val.Valid {
		t.Fatalf("Compile: err=%v issues=%+v", err, val.Errors)
	}

	scheds3 := []domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "Global"},
		{Name: "sched-2", Role: domain.RoleScheduler, Realm: "Global"},
		{Name: "sched-3", Role: domain.RoleScheduler, Realm: "Global"},
	}
	plan3 := compiled.BuildDispatchPlan(scheds3)
	owners3 := make(map[string]string, numHosts)
	totalHosts := 0
	totalSvcs := 0
	for sName, sl := range plan3 {
		if len(sl.Hosts) < 20 {
			t.Fatalf("expected balanced consistent-hash distribution on %s, got only %d hosts", sName, len(sl.Hosts))
		}
		totalHosts += len(sl.Hosts)
		totalSvcs += len(sl.Services)
		for _, h := range sl.Hosts {
			owners3[h.Name] = sName
		}
		// Every service must be co-located with its host owner.
		for _, svc := range sl.Services {
			if owners3[svc.HostName] != "" && owners3[svc.HostName] != sName {
				t.Fatalf("service %s/%s assigned to %s instead of host owner %s", svc.HostName, svc.Description, sName, owners3[svc.HostName])
			}
		}
	}
	if totalHosts != numHosts || totalSvcs != numHosts {
		t.Fatalf("expected %d hosts and %d services across slices, got %d/%d", numHosts, numHosts, totalHosts, totalSvcs)
	}

	// Verify dependency & escalation routing and deep-clone isolation.
	o1 := owners3["host-001"]
	o2 := owners3["host-002"]
	if len(plan3[o1].HostEscalations) != 1 || plan3[o1].HostEscalations[0].HostName != "host-001" {
		t.Fatalf("expected hostescalation routed to host-001 owner %s, got %+v", o1, plan3[o1].HostEscalations)
	}
	if len(plan3[o1].HostDependencies) == 0 || len(plan3[o2].HostDependencies) == 0 {
		t.Fatalf("expected hostdependency routed to both owners %s and %s", o1, o2)
	}
	// Mutating one slice's CustomVars must not mutate CompiledConfig.
	plan3[o1].Hosts[0].CustomVars["_ENV"] = "mutated"
	if compiled.Hosts[plan3[o1].Hosts[0].Name].CustomVars["_ENV"] != "prod" {
		t.Fatal("expected deep clone isolation between dispatch slice and CompiledConfig")
	}

	// Remove sched-3: ZERO hosts on sched-1 or sched-2 may reshuffle to each other!
	scheds2 := scheds3[:2]
	plan2 := compiled.BuildDispatchPlan(scheds2)
	owners2 := make(map[string]string, numHosts)
	for sName, sl := range plan2 {
		for _, h := range sl.Hosts {
			owners2[h.Name] = sName
		}
	}
	for hostName, prevOwner := range owners3 {
		if prevOwner == "sched-3" {
			continue
		}
		if owners2[hostName] != prevOwner {
			t.Fatalf("consistent hash reshuffled unaffected host %s from %s to %s when sched-3 was removed", hostName, prevOwner, owners2[hostName])
		}
	}

	// Add sched-4: ZERO hosts may move between sched-1, sched-2, sched-3; only moves INTO sched-4 allowed!
	scheds4 := append(append([]domain.SatelliteConfig(nil), scheds3...), domain.SatelliteConfig{
		Name: "sched-4", Role: domain.RoleScheduler, Realm: "Global",
	})
	plan4 := compiled.BuildDispatchPlan(scheds4)
	owners4 := make(map[string]string, numHosts)
	for sName, sl := range plan4 {
		for _, h := range sl.Hosts {
			owners4[h.Name] = sName
		}
	}
	movedTo4 := 0
	for hostName, prevOwner := range owners3 {
		newOwner := owners4[hostName]
		if newOwner == "sched-4" {
			movedTo4++
			continue
		}
		if newOwner != prevOwner {
			t.Fatalf("consistent hash reshuffled host %s from %s to %s when sched-4 was added", hostName, prevOwner, newOwner)
		}
	}
	if movedTo4 < 15 || movedTo4 > 100 {
		t.Fatalf("expected ~25%% (~50/200) hosts moved to sched-4, got %d", movedTo4)
	}
}

func TestArbiter_LockFreeReadersConfigObjectsAndReconcileSerialization(t *testing.T) {
	dir := t.TempDir()
	richCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define contact {
	contact_name alice
	email alice@example.com
	host_notification_period 24x7
	service_notification_period 24x7
	host_notification_commands chk
	service_notification_commands chk
}
define contactgroup {
	contactgroup_name z-cg
	members alice
}
define contactgroup {
	contactgroup_name a-cg
	members alice
}
define hostgroup {
	hostgroup_name z-hg
	members h1
}
define hostgroup {
	hostgroup_name a-hg
	members h1
}
define servicegroup {
	servicegroup_name z-sg
	members h1,HTTP
}
define servicegroup {
	servicegroup_name a-sg
	members h1,HTTP
}
define host {
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
define service {
	host_name h1
	service_description HTTP
	check_command chk
	check_period 24x7
	notification_period 24x7
}
define hostescalation {
	host_name h1
	first_notification 5
	last_notification 10
	contacts alice
}
define hostescalation {
	host_name h1
	first_notification 2
	last_notification 4
	contacts alice
}
`
	if err := os.WriteFile(filepath.Join(dir, "rich.cfg"), []byte(richCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var inFlight atomic.Int32
	var maxConcurrent atomic.Int32
	slowSat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/ping" {
			cur := inFlight.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
			})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	defer slowSat.Close()
	sh, sp := hostPort(t, slowSat)

	arb, err := New(Options{
		Name:      "arbiter-lockfree",
		ConfigDir: dir,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	// 1. Verify ConfigObjects includes sorted host_escalations, host_groups, service_groups, contact_groups.
	objs := arb.ConfigObjects()
	cgs, ok := objs["contact_groups"].([]domain.ContactGroup)
	if !ok || len(cgs) != 2 || cgs[0].Name != "a-cg" || cgs[1].Name != "z-cg" {
		t.Fatalf("unexpected sorted contact_groups: %+v", objs["contact_groups"])
	}
	hgs, ok := objs["host_groups"].([]domain.HostGroup)
	if !ok || len(hgs) != 2 || hgs[0].Name != "a-hg" || hgs[1].Name != "z-hg" {
		t.Fatalf("unexpected sorted host_groups: %+v", objs["host_groups"])
	}
	sgs, ok := objs["service_groups"].([]domain.ServiceGroup)
	if !ok || len(sgs) != 2 || sgs[0].Name != "a-sg" || sgs[1].Name != "z-sg" {
		t.Fatalf("unexpected sorted service_groups: %+v", objs["service_groups"])
	}
	hescs, ok := objs["host_escalations"].([]domain.HostEscalation)
	if !ok || len(hescs) != 2 || hescs[0].FirstNotification != 2 || hescs[1].FirstNotification != 5 {
		t.Fatalf("unexpected sorted host_escalations: %+v", objs["host_escalations"])
	}

	// 2. Verify lock-free readers do NOT block even when d.mu.Lock() is held!
	arb.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = arb.Active()
		_ = arb.LeaderEpoch()
		_ = arb.SchedulerEpoch()
		_ = arb.ConfigObjects()
		_ = arb.Edges()
		_ = arb.DiscoveryRules()
		_ = arb.ConfigSnapshot()
		rr := httptest.NewRecorder()
		pingRRReq := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		pingRRReq.RemoteAddr = "127.0.0.1:1234"
		arb.Handler().ServeHTTP(rr, pingRRReq)
		if rr.Code != http.StatusOK {
			t.Errorf("expected /rpc/ping 200 while d.mu held, got %d", rr.Code)
		}
	}()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		arb.mu.Unlock()
		t.Fatal("lock-free readers deadlocked/blocked behind d.mu.Lock()")
	}
	arb.mu.Unlock()

	// 3. Verify Reconcile serialization (reconcileMu prevents overlapping pings to same satellite).
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			arb.Reconcile(context.Background())
		})
	}
	// Concurrently exercise readers & reloads under -race.
	for range 4 {
		wg.Go(func() {
			for range 5 {
				_ = arb.ConfigObjects()
				_ = arb.Edges()
				_ = arb.DiscoveryRules()
				_ = arb.ConfigSnapshot()
				_, _ = arb.ListConfigFiles()
				_, _ = arb.GetConfigFile("rich.cfg")
				_ = arb.Topology()
			}
		})
	}
	wg.Go(func() {
		_, _ = arb.Reload(context.Background())
	})
	wg.Wait()

	if maxConcurrent.Load() > 1 {
		t.Fatalf("expected Reconcile serialization (max 1 concurrent ping to sched-1), saw %d", maxConcurrent.Load())
	}
}

func TestArbiter_PerPeerSchemeOverridesAndDecoupledReloadContext(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	tlsCfg := generateArbiterTestTLS(t)
	srvTLS, err := tlsCfg.ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Fail-closed TLS check on bad cert path.
	if _, err := New(Options{
		Name:      "arbiter-bad-tls",
		ConfigDir: dir,
		TLS:       rpc.TLSConfig{CertFile: filepath.Join(dir, "missing.crt"), KeyFile: filepath.Join(dir, "missing.key")},
		Logger:    discard,
	}); err == nil {
		t.Fatal("expected New to fail closed on invalid TLS cert/key files")
	}

	var (
		mu         sync.Mutex
		pushedBy   = make(map[string]rpc.PushConfigRequest)
		schedHash  string
		httpHash   string
		brokerHash string
	)

	// 1. HTTPS scheduler (default TLS scheme)
	tlsSched := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			h := schedHash
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "sched-tls", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			schedHash = req.ConfigHash
			pushedBy["sched-tls"] = req
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	tlsSched.TLS = srvTLS
	tlsSched.StartTLS()
	defer tlsSched.Close()

	// 2. Plain HTTP scheduler via PeerSchemes["sched-http"] = "http"
	httpSched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			h := httpHash
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "sched-http", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			httpHash = req.ConfigHash
			pushedBy["sched-http"] = req
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer httpSched.Close()

	// 3. Plain HTTP broker via explicit "http://" prefix on Address with separate Port!
	httpBroker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			h := brokerHash
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "broker-http", Role: domain.RoleBroker, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			brokerHash = req.ConfigHash
			pushedBy["broker-http"] = req
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer httpBroker.Close()

	th, tp := hostPort(t, tlsSched)
	hh, hp := hostPort(t, httpSched)
	bh, bp := hostPort(t, httpBroker)

	arb, err := New(Options{
		Name:        "arbiter-mixed",
		ConfigDir:   dir,
		Address:     "127.0.0.1",
		Port:        17775,
		TLS:         tlsCfg,
		PeerSchemes: map[string]string{"sched-http": "http"},
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-tls", Role: domain.RoleScheduler, Realm: "All", Address: th, Port: tp},
			{Name: "sched-http", Role: domain.RoleScheduler, Realm: "All", Address: hh, Port: hp},
			{Name: "broker-http", Role: domain.RoleBroker, Realm: "All", Address: "http://" + bh, Port: bp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("New mixed-scheme arb: %v", err)
	}

	arb.Reconcile(context.Background())

	mu.Lock()
	if len(pushedBy) != 3 {
		mu.Unlock()
		t.Fatalf("expected all 3 mixed HTTP/HTTPS peers pushed, got %d (%v)", len(pushedBy), pushedBy)
	}
	dirPushed := pushedBy["sched-tls"].Peers
	mu.Unlock()

	if !strings.HasPrefix(dirPushed.ArbiterURL, "https://") {
		t.Fatalf("expected https ArbiterURL, got %q", dirPushed.ArbiterURL)
	}
	wantBrokerURL := fmt.Sprintf("http://%s:%d", bh, bp)
	if dirPushed.BrokerURL != wantBrokerURL {
		t.Fatalf("expected plain http BrokerURL=%q (preserving port), got %q", wantBrokerURL, dirPushed.BrokerURL)
	}
	schemeByName := make(map[string]string)
	for _, ep := range dirPushed.Schedulers {
		schemeByName[ep.Name] = ep.Scheme
	}
	if schemeByName["sched-tls"] != "https" || schemeByName["sched-http"] != "http" {
		t.Fatalf("expected per-peer schemes sched-tls=https sched-http=http, got %+v", schemeByName)
	}

	// Verify Reload decouples Reconcile from an already-cancelled HTTP request context!
	newHost := `
define host {
	host_name h-decoupled
	address 127.0.0.88
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(dir, "extra", "decoupled.cfg"), []byte(newHost), 0o600); err != nil {
		t.Fatal(err)
	}
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	reloadResp, err := arb.Reload(cancelledCtx)
	if err != nil || !reloadResp.OK {
		t.Fatalf("Reload with cancelled ctx failed: resp=%+v err=%v", reloadResp, err)
	}
	mu.Lock()
	gotTLS := schedHash
	gotHTTP := httpHash
	mu.Unlock()
	if gotTLS != reloadResp.ConfigHash || gotHTTP != reloadResp.ConfigHash {
		t.Fatalf("expected decoupled Reconcile to push new hash %s despite cancelled caller ctx, got tls=%s http=%s", reloadResp.ConfigHash, gotTLS, gotHTTP)
	}
}

func TestArbiter_RebalancePhase2aBeforePhase2bAndBrokersLast(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString(`
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
`)
	for i := range 24 {
		fmt.Fprintf(&b, `
define host {
	host_name host-%02d
	address 10.1.0.%d
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`, i, i+1)
	}
	if err := os.WriteFile(filepath.Join(dir, "hosts.cfg"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu         sync.Mutex
		order      []string
		hbTTLs     = make(map[string]time.Duration)
		s2Down     atomic.Bool
		s2FailPush atomic.Bool
	)
	type fakeNode struct {
		name string
		role domain.DaemonRole
		mu   sync.Mutex
		hash string
		ep   int64
		srv  *httptest.Server
	}
	makeNode := func(name string, role domain.DaemonRole) *fakeNode {
		fn := &fakeNode{name: name, role: role}
		fn.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if name == "sched-2" && s2Down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			switch r.URL.Path {
			case "/rpc/ping":
				fn.mu.Lock()
				h, ep := fn.hash, fn.ep
				fn.mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info:           domain.DaemonInfo{Name: name, Role: role, Realm: "All", Healthy: true},
					ConfigHash:     h,
					SchedulerEpoch: ep,
				})
			case "/rpc/config":
				var req rpc.PushConfigRequest
				_ = rpc.DecodeJSON(r, &req)
				mu.Lock()
				order = append(order, name)
				hbTTLs[name] = req.HeartbeatLeaseTTL
				mu.Unlock()
				if name == "sched-2" && s2FailPush.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				// Small delay on phase 2a gainer so any concurrent push to loser/broker would be caught.
				if name == "sched-2" && req.Active {
					time.Sleep(25 * time.Millisecond)
				}
				fn.mu.Lock()
				fn.hash = req.ConfigHash
				fn.ep = req.SchedulerEpoch
				fn.mu.Unlock()
				mu.Lock()
				order = append(order, name+":done")
				mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			}
		}))
		return fn
	}

	s1 := makeNode("sched-1", domain.RoleScheduler)
	defer s1.srv.Close()
	s2 := makeNode("sched-2", domain.RoleScheduler)
	defer s2.srv.Close()
	brk := makeNode("broker-1", domain.RoleBroker)
	defer brk.srv.Close()

	s1h, s1p := hostPort(t, s1.srv)
	s2h, s2p := hostPort(t, s2.srv)
	bh, bp := hostPort(t, brk.srv)

	// Start with sched-2 down so sched-1 owns all 24 hosts after MaxMissed=2.
	s2Down.Store(true)
	arb, err := New(Options{
		Name:              "arbiter-rebalance",
		ConfigDir:         dir,
		MaxMissed:         2,
		HeartbeatInterval: 2 * time.Second,
		LeaseTTL:          12 * time.Second,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: s2h, Port: s2p},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	ctx := context.Background()
	arb.Reconcile(ctx)
	arb.Reconcile(ctx) // confirms sched-2 down

	// Verify HeartbeatLeaseTTL >= max(3*HeartbeatInterval, LeaseTTL, 15s) = 15s.
	mu.Lock()
	if hbTTLs["sched-1"] != 15*time.Second || hbTTLs["broker-1"] != 15*time.Second {
		mu.Unlock()
		t.Fatalf("expected HeartbeatLeaseTTL=15s, got %+v", hbTTLs)
	}
	mu.Unlock()

	// Bring sched-2 back; first check failure in Phase 2a defers losing sched-1 and broker-1.
	mu.Lock()
	order = nil
	mu.Unlock()
	s2Down.Store(false)
	s2FailPush.Store(true)
	arb.Reconcile(ctx) // hysteresis tick 1 (passive)
	mu.Lock()
	order = nil
	mu.Unlock()
	arb.Reconcile(ctx) // tick 2: sched-2 promoted in Phase 2a -> fails 500
	mu.Lock()
	failOrder := append([]string(nil), order...)
	mu.Unlock()
	for _, ev := range failOrder {
		if ev == "sched-1" || ev == "broker-1" {
			t.Fatalf("expected sched-1 and broker-1 deferred when phase 2a gainer sched-2 failed, got order=%v", failOrder)
		}
	}

	// Now let sched-2 succeed -> strict ordering: sched-2 finishes BEFORE sched-1 starts, and broker-1 runs LAST!
	s2FailPush.Store(false)
	mu.Lock()
	order = nil
	mu.Unlock()
	arb.Reconcile(ctx)

	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()

	idx := func(target string) int {
		for i, v := range gotOrder {
			if v == target {
				return i
			}
		}
		return -1
	}
	iS2Done := idx("sched-2:done")
	iS1Start := idx("sched-1")
	iS1Done := idx("sched-1:done")
	iBrkStart := idx("broker-1")
	if iS2Done < 0 || iS1Start < 0 || iS1Done < 0 || iBrkStart < 0 {
		t.Fatalf("missing expected push events in rebalance order: %v", gotOrder)
	}
	if iS2Done >= iS1Start {
		t.Fatalf("expected gainer sched-2 to finish Phase 2a before loser sched-1 starts Phase 2b, got %v", gotOrder)
	}
	if iS1Done >= iBrkStart {
		t.Fatalf("expected broker-1 pushed strictly after Phase 2b loser sched-1 finishes, got %v", gotOrder)
	}
}

func TestArbiter_SatellitesFileAndExcludeCanonicalFiles(t *testing.T) {
	st := newHAMemoryStore()
	dir := writeMinimalCfgDir(t)
	extDir := t.TempDir()
	extSatFile := filepath.Join(extDir, "cluster-sats.cfg")
	satCfg := `
define scheduler {
	scheduler_name sched-ext
	address 127.0.0.1
	port 17768
	realm All
}
`
	if err := os.WriteFile(extSatFile, []byte(satCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// Place local satellites.cfg and excluded files inside ConfigDir.
	localSatContent := "# local-only satellites\n"
	localNodeContent := "# local node override\n"
	keepContent := "# excluded subfile\n"
	if err := os.WriteFile(filepath.Join(dir, "satellites.cfg"), []byte(localSatContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "local-node.cfg"), []byte(localNodeContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra", "keep.cfg"), []byte(keepContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pre-populate stale excluded entries in canonical store to confirm materializeCanonicalFiles ignores them.
	ctx := context.Background()
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "shinken.cfg", Content: "cfg_file=base.cfg\ncfg_dir=extra\n", SHA256: sha256Hex([]byte("cfg_file=base.cfg\ncfg_dir=extra\n"))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "base.cfg", Content: minimalValidCfg, SHA256: sha256Hex([]byte(minimalValidCfg))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "satellites.cfg", Content: "# stale-canonical\n", SHA256: sha256Hex([]byte("# stale-canonical\n"))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "local-node.cfg", Content: "# stale-local\n", SHA256: sha256Hex([]byte("# stale-local\n"))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "extra/keep.cfg", Content: "# stale-keep\n", SHA256: sha256Hex([]byte("# stale-keep\n"))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "cluster-sats.cfg", Content: "# stale-ext\n", SHA256: sha256Hex([]byte("# stale-ext\n"))}, "")

	arb, err := New(Options{
		Name:                  "arbiter-ext-sat",
		ConfigDir:             dir,
		SatellitesFile:        extSatFile,
		ExcludeCanonicalFiles: []string{"local-node.cfg", "extra/keep.cfg"},
		Store:                 st,
		LeaseTTL:              5 * time.Second,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb with SatellitesFile: %v", err)
	}

	// 1. External SatellitesFile was loaded and compiled.
	foundExt := false
	for _, dm := range arb.Topology().Daemons {
		if dm.Name == "sched-ext" && dm.Port == 17768 {
			foundExt = true
		}
	}
	if !foundExt {
		t.Fatalf("expected sched-ext from external SatellitesFile in Topology, got %+v", arb.Topology().Daemons)
	}

	// 2. Materialization did NOT overwrite local excluded files.
	for rel, want := range map[string]string{
		"satellites.cfg": localSatContent,
		"local-node.cfg": localNodeContent,
		"extra/keep.cfg": keepContent,
	} {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("excluded file %s was overwritten/removed: err=%v got=%q want=%q", rel, err, string(got), want)
		}
	}

	// 3. ListConfigFiles excludes satellites.cfg and ExcludeCanonicalFiles.
	listed, err := arb.ListConfigFiles()
	if err != nil {
		t.Fatalf("ListConfigFiles: %v", err)
	}
	if len(listed) != 2 || listed[0].Path != "base.cfg" || listed[1].Path != "shinken.cfg" {
		t.Fatalf("expected only [base.cfg shinken.cfg] from ListConfigFiles, got %+v", listed)
	}

	// 4. Acquire lease, confirm SaveConfigFile and DeleteConfigFile reject excluded files.
	arb.Reconcile(ctx)
	for _, exPath := range []string{"satellites.cfg", "extra/satellites.cfg", "cluster-sats.cfg", "local-node.cfg", "extra/keep.cfg"} {
		if _, err := arb.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{Path: exPath, Content: "# nope\n"}); !errors.Is(err, errInvalidConfigPath) {
			t.Fatalf("expected SaveConfigFile(%q) to fail with errInvalidConfigPath, got %v", exPath, err)
		}
		if _, err := arb.DeleteConfigFile(ctx, exPath); !errors.Is(err, errInvalidConfigPath) {
			t.Fatalf("expected DeleteConfigFile(%q) to fail with errInvalidConfigPath, got %v", exPath, err)
		}
	}

	// 5. Reload must NOT overwrite or delete excluded entries in canonical store.
	if _, err := arb.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if cf, err := st.GetCanonicalConfigFile(ctx, "satellites.cfg"); err != nil || cf.Content != "# stale-canonical\n" {
		t.Fatalf("expected Reload to leave excluded canonical satellites.cfg untouched, got cf=%+v err=%v", cf, err)
	}
	if cf, err := st.GetCanonicalConfigFile(ctx, "local-node.cfg"); err != nil || cf.Content != "# stale-local\n" {
		t.Fatalf("expected Reload to leave excluded canonical local-node.cfg untouched, got cf=%+v err=%v", cf, err)
	}

	// 6. Fresh empty canonical store seeding excludes satellites.cfg & ExcludeCanonicalFiles.
	emptyStore := newHAMemoryStore()
	arbSeed, err := New(Options{
		Name:                  "arbiter-seed",
		ConfigDir:             dir,
		SatellitesFile:        extSatFile,
		ExcludeCanonicalFiles: []string{"local-node.cfg", "extra/keep.cfg"},
		Store:                 emptyStore,
		LeaseTTL:              5 * time.Second,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arbSeed: %v", err)
	}
	arbSeed.Reconcile(ctx)
	seeded, err := emptyStore.ListCanonicalConfigFiles(ctx)
	if err != nil {
		t.Fatalf("ListCanonicalConfigFiles: %v", err)
	}
	if len(seeded) != 2 || seeded[0].Path != "base.cfg" || seeded[1].Path != "shinken.cfg" {
		t.Fatalf("expected seedCanonicalConfigLocked to exclude satellites & local files, got %+v", seeded)
	}
}

func TestArbiter_CanonicalSyncTakeoverErrorAbortsAndRetries(t *testing.T) {
	st := newHAMemoryStore()
	dir := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	// Seed canonical store with an extra host that local dir does not yet have.
	hLatest := `
define host {
	host_name h-latest
	address 10.9.9.9
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "shinken.cfg", Content: "cfg_file=base.cfg\ncfg_dir=extra\n", SHA256: sha256Hex([]byte("cfg_file=base.cfg\ncfg_dir=extra\n"))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "base.cfg", Content: minimalValidCfg, SHA256: sha256Hex([]byte(minimalValidCfg))}, "")
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "extra/latest.cfg", Content: hLatest, SHA256: sha256Hex([]byte(hLatest))}, "")

	var (
		mu     sync.Mutex
		pushes []rpc.PushConfigRequest
	)
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			pushes = append(pushes, req)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer satSrv.Close()
	sh, sp := hostPort(t, satSrv)

	// Fail canonical listing during New() so local dir stays stale (1 host).
	st.setListCanonicalErr(errors.New("transient db blip"))
	arb, err := New(Options{
		Name:      "arbiter-takeover",
		ConfigDir: dir,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	if arb.Topology().Counts["hosts"] != 1 {
		t.Fatalf("expected stale local dir with 1 host before sync, got %d", arb.Topology().Counts["hosts"])
	}

	// First Reconcile acquires lease, hits transient canonical DB error -> MUST abort without pushing stale config!
	arb.Reconcile(ctx)
	mu.Lock()
	nAfterErr := len(pushes)
	mu.Unlock()
	if nAfterErr != 0 {
		t.Fatalf("expected 0 pushes when syncCanonicalConfigOnTakeover fails, got %d", nAfterErr)
	}

	// Clear transient DB error -> next Reconcile retries canonical sync, reloads h-latest, and pushes fresh config!
	st.setListCanonicalErr(nil)
	arb.Reconcile(ctx)
	if arb.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected 2 hosts after canonical sync retry, got %d", arb.Topology().Counts["hosts"])
	}
	mu.Lock()
	if len(pushes) != 1 || pushes[0].Slice == nil || len(pushes[0].Slice.Hosts) != 2 {
		mu.Unlock()
		t.Fatalf("expected 1 push with 2 synced hosts after retry, got %+v", pushes)
	}
	mu.Unlock()
}

func TestArbiter_ReloadPropagatesDeletionToCanonicalStore(t *testing.T) {
	st := newHAMemoryStore()
	dir := writeMinimalCfgDir(t)
	ctx := context.Background()

	dropCfg := `
define host {
	host_name h-drop
	address 10.2.2.2
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(dir, "extra", "dropme.cfg"), []byte(dropCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	arb, err := New(Options{
		Name:                  "arbiter-reload-del",
		ConfigDir:             dir,
		ExcludeCanonicalFiles: []string{"extra/keep.cfg"},
		Store:                 st,
		LeaseTTL:              5 * time.Second,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	arb.Reconcile(ctx) // seeds base.cfg, shinken.cfg, extra/dropme.cfg

	// Add excluded entry in canonical store to confirm Reload deletion skips excluded paths.
	_, _ = st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{Path: "extra/keep.cfg", Content: "# keep\n", SHA256: sha256Hex([]byte("# keep\n"))}, "")

	// Remove extra/dropme.cfg directly from disk and trigger Reload.
	if err := os.Remove(filepath.Join(dir, "extra", "dropme.cfg")); err != nil {
		t.Fatal(err)
	}
	if _, err := arb.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	if _, err := st.GetCanonicalConfigFile(ctx, "extra/dropme.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected extra/dropme.cfg deleted from canonical store on Reload, got err=%v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "extra/keep.cfg"); err != nil {
		t.Fatalf("expected excluded extra/keep.cfg retained in canonical store, got err=%v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "base.cfg"); err != nil {
		t.Fatalf("expected base.cfg retained in canonical store, got err=%v", err)
	}
}

func TestArbiter_LeaseStoreFailoverAndMonotonicEpochAdoption(t *testing.T) {
	dir1 := writeMinimalCfgDir(t)
	dir2 := writeMinimalCfgDir(t)
	st := newHAMemoryStore()
	ctx := context.Background()

	var (
		mu       sync.Mutex
		pushes   []rpc.PushConfigRequest
		satHash  string
		satEp    int64
		satLedEp int64
	)
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			h, ep, lep := satHash, satEp, satLedEp
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:           domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				ConfigHash:     h,
				LeaderEpoch:    lep,
				SchedulerEpoch: ep,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			satHash = req.ConfigHash
			satEp = req.SchedulerEpoch
			satLedEp = req.LeaderEpoch
			pushes = append(pushes, req)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer satSrv.Close()
	sh, sp := hostPort(t, satSrv)

	sats := []domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	primary, err := New(Options{
		Name:       "arbiter-1",
		ConfigDir:  dir1,
		Spare:      false,
		Store:      st,
		LeaseTTL:   5 * time.Second,
		Satellites: sats,
		Logger:     discard,
	})
	if err != nil {
		t.Fatalf("New primary: %v", err)
	}
	spare, err := New(Options{
		Name:       "arbiter-spare",
		ConfigDir:  dir2,
		Spare:      true,
		Store:      st,
		LeaseTTL:   5 * time.Second,
		Satellites: sats,
		Logger:     discard,
	})
	if err != nil {
		t.Fatalf("New spare: %v", err)
	}

	// Simulate prior cluster history on the satellite (SchedulerEpoch=9) before spare acquires lease.
	mu.Lock()
	satEp = 9
	mu.Unlock()

	spare.Reconcile(ctx)
	if !spare.Active() || spare.LeaderEpoch() != 1 || spare.SchedulerEpoch() != 10 {
		t.Fatalf("expected spare active with epochs 1/10, got active=%v %d/%d", spare.Active(), spare.LeaderEpoch(), spare.SchedulerEpoch())
	}

	// Primary stays standby while spare holds the lease.
	primary.Reconcile(ctx)
	if primary.Active() {
		t.Fatal("expected primary standby while spare holds DB lease")
	}

	// Spare releases lease -> primary acquires strictly higher LeaderEpoch=2 and continues above SchedulerEpoch=10!
	spare.releaseLeaderLease(ctx)
	primary.Reconcile(ctx)
	if !primary.Active() || primary.LeaderEpoch() != 2 || primary.SchedulerEpoch() != 11 {
		t.Fatalf("expected primary to acquire lease with epochs 2/11, got active=%v %d/%d", primary.Active(), primary.LeaderEpoch(), primary.SchedulerEpoch())
	}
	mu.Lock()
	last := pushes[len(pushes)-1]
	mu.Unlock()
	if last.LeaderEpoch != 2 || last.SchedulerEpoch != 11 {
		t.Fatalf("expected satellite push with epochs 2/11, got %+v", last)
	}
}

func TestArbiter_BootTick1StabilityFailbackHysteresisAndPushTimeoutCap(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	ctx := context.Background()

	var pDown atomic.Bool
	pDown.Store(true)
	makeSat := func(name string, down *atomic.Bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if down != nil && down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			switch r.URL.Path {
			case "/rpc/ping":
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info: domain.DaemonInfo{Name: name, Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				})
			case "/rpc/config":
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			}
		}))
	}
	primary := makeSat("sched-1", &pDown)
	defer primary.Close()
	spare := makeSat("sched-spare", nil)
	defer spare.Close()
	ph, pp := hostPort(t, primary)
	sh, sp := hostPort(t, spare)

	arb, err := New(Options{
		Name:      "arbiter-boot",
		ConfigDir: dir,
		MaxMissed: 2,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: ph, Port: pp, Spare: false},
			{Name: "sched-spare", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Spare: true},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	isSatActive := func(name string) bool {
		arb.mu.RLock()
		defer arb.mu.RUnlock()
		return arb.satellites[name].active
	}

	// Boot tick 1: primary unreachable once (< MaxMissed=2) -> NO premature failover!
	arb.Reconcile(ctx)
	if !isSatActive("sched-1") || isSatActive("sched-spare") || arb.SchedulerEpoch() != 1 {
		t.Fatalf("expected no premature failover on boot tick 1: primary=%v spare=%v epoch=%d",
			isSatActive("sched-1"), isSatActive("sched-spare"), arb.SchedulerEpoch())
	}

	// Tick 2: primary hits MaxMissed=2 -> NOW spare promotes!
	arb.Reconcile(ctx)
	if isSatActive("sched-1") || !isSatActive("sched-spare") || arb.SchedulerEpoch() != 2 {
		t.Fatalf("expected failover after MaxMissed=2 ticks: primary=%v spare=%v epoch=%d",
			isSatActive("sched-1"), isSatActive("sched-spare"), arb.SchedulerEpoch())
	}

	// Recovery tick 1: streak=1 < 2 -> holds spare active.
	pDown.Store(false)
	arb.Reconcile(ctx)
	if isSatActive("sched-1") || !isSatActive("sched-spare") {
		t.Fatalf("expected failback hysteresis after 1 healthy ping: primary=%v spare=%v",
			isSatActive("sched-1"), isSatActive("sched-spare"))
	}

	// Flap down resets streak, so next single healthy ping STILL holds spare active.
	pDown.Store(true)
	arb.Reconcile(ctx)
	pDown.Store(false)
	arb.Reconcile(ctx)
	if isSatActive("sched-1") || !isSatActive("sched-spare") {
		t.Fatalf("expected streak reset on flap: primary=%v spare=%v",
			isSatActive("sched-1"), isSatActive("sched-spare"))
	}

	// Second consecutive healthy ping -> fails back!
	arb.Reconcile(ctx)
	if !isSatActive("sched-1") || isSatActive("sched-spare") {
		t.Fatalf("expected failback after 2 consecutive healthy pings: primary=%v spare=%v",
			isSatActive("sched-1"), isSatActive("sched-spare"))
	}

	// Verify pushTimeout() equals max(20s, 2*LeaseTTL) capped at 60s (no 4s livelock cap).
	for _, tc := range []struct {
		ttl  time.Duration
		want time.Duration
	}{
		{50 * time.Millisecond, 20 * time.Second},
		{5 * time.Second, 20 * time.Second},
		{10 * time.Second, 20 * time.Second},
		{15 * time.Second, 30 * time.Second},
		{45 * time.Second, 60 * time.Second},
	} {
		arb.opts.LeaseTTL = tc.ttl
		if got := arb.pushTimeout(); got != tc.want {
			t.Fatalf("pushTimeout(%v) = %v, want %v", tc.ttl, got, tc.want)
		}
	}
}

func TestArbiter_DaemonAuthMiddlewareFailClosedWithoutRoleHeader(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	arb, err := New(Options{
		Name:      "arbiter-auth",
		ConfigDir: dir,
		Token:     "shared-secret",
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	h := arb.Handler()

	doReq := func(path, token, role string) int {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:4321"
		if token != "" {
			req.Header.Set(rpc.TokenHeader, token)
		}
		if role != "" {
			req.Header.Set(rpc.RoleHeader, role)
		}
		h.ServeHTTP(rr, req)
		return rr.Code
	}

	// /rpc/topology requires arbiter or broker role and MUST fail closed when X-Fushinban-Role is omitted.
	if code := doReq("/rpc/topology", "shared-secret", ""); code != http.StatusForbidden {
		t.Fatalf("expected 403 when X-Fushinban-Role omitted with shared token, got %d", code)
	}
	if code := doReq("/rpc/topology", "shared-secret", string(domain.RolePoller)); code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed role poller, got %d", code)
	}
	if code := doReq("/rpc/topology", "shared-secret", string(domain.RoleArbiter)); code != http.StatusOK {
		t.Fatalf("expected 200 for allowed role arbiter, got %d", code)
	}
	if code := doReq("/rpc/topology", "shared-secret", string(domain.RoleBroker)); code != http.StatusOK {
		t.Fatalf("expected 200 for allowed role broker, got %d", code)
	}
	if code := doReq("/rpc/topology", "wrong-token", string(domain.RoleArbiter)); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", code)
	}
	// /rpc/ping accepts any valid authenticated caller even without a role restriction.
	if code := doReq("/rpc/ping", "shared-secret", ""); code != http.StatusOK {
		t.Fatalf("expected 200 on /rpc/ping with valid shared token, got %d", code)
	}
}
