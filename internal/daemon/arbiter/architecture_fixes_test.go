// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

// observingHAStore wraps haMemoryStore to observe/block lease renewals and canonical DB RPCs.
type observingHAStore struct {
	*haMemoryStore

	renewCalls         atomic.Int32
	listCanonicalCalls atomic.Int32

	mu          sync.Mutex
	putHook     func(ctx context.Context, file store.CanonicalConfigFile) error
	onRenewHook func(call int32)
}

func newObservingHAStore() *observingHAStore {
	return &observingHAStore{haMemoryStore: newHAMemoryStore()}
}

func (s *observingHAStore) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	n := s.renewCalls.Add(1)
	s.mu.Lock()
	hook := s.onRenewHook
	s.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return s.haMemoryStore.AcquireOrRenewLease(ctx, key, holder, ttl)
}

func (s *observingHAStore) ListCanonicalConfigFiles(ctx context.Context) ([]store.CanonicalConfigFile, error) {
	s.listCanonicalCalls.Add(1)
	return s.haMemoryStore.ListCanonicalConfigFiles(ctx)
}

func (s *observingHAStore) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaderEpoch int64) (*store.CanonicalConfigFile, error) {
	s.mu.Lock()
	hook := s.putHook
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, file); err != nil {
			return nil, err
		}
	}
	return s.haMemoryStore.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, leaseKey, leaderEpoch)
}

func (s *observingHAStore) PutCanonicalConfigFile(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	s.mu.Lock()
	hook := s.putHook
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, file); err != nil {
			return nil, err
		}
	}
	return s.haMemoryStore.PutCanonicalConfigFile(ctx, file, expectedSHA256)
}

// --- C3 Tests ---

func TestArbiter_BackgroundLeaseRenewalKeepsLeaseAliveDuringSlowPush(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	st := newObservingHAStore()

	const (
		leaseTTL = 150 * time.Millisecond
		pushWait = 420 * time.Millisecond // > 2.5x LeaseTTL
	)

	var (
		pushCount atomic.Int32
		leaseOK   atomic.Bool
	)
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
			})
		case "/rpc/config":
			timer := time.NewTimer(pushWait)
			defer timer.Stop()
			select {
			case <-r.Context().Done():
				w.WriteHeader(http.StatusRequestTimeout)
				return
			case <-timer.C:
			}
			// Verify the leader lease was kept alive throughout the slow ApplyConfig!
			if lease, err := st.GetLease(context.Background(), arbiterLeaderLeaseKey); err == nil && strings.HasPrefix(lease.Holder, "arbiter-1:") && lease.Epoch == 1 {
				leaseOK.Store(true)
			}
			pushCount.Add(1)
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer satSrv.Close()
	sh, sp := hostPort(t, satSrv)

	arb, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: dir,
		Store:     st,
		LeaseTTL:  leaseTTL,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	arb.Reconcile(context.Background())

	if pushCount.Load() != 1 {
		t.Fatalf("expected slow PushConfig (> 2.5x LeaseTTL) to succeed, got pushCount=%d", pushCount.Load())
	}
	if !leaseOK.Load() {
		t.Fatal("expected leader lease to remain held at epoch 1 at the end of slow PushConfig")
	}
	if got := st.renewCalls.Load(); got < 4 {
		t.Fatalf("expected background lease renewer to renew lease repeatedly during slow push, got %d AcquireOrRenewLease calls", got)
	}
	if !arb.Active() || arb.LeaderEpoch() != 1 {
		t.Fatalf("expected arbiter active at epoch 1 after slow push, got active=%v epoch=%d", arb.Active(), arb.LeaderEpoch())
	}
}

func TestArbiter_LeaseLossImmediatelyCancelsInFlightPush(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sabotage func(st *observingHAStore)
	}{
		{
			name: "lease_stolen_by_other_arbiter",
			sabotage: func(st *observingHAStore) {
				st.haMu.Lock()
				st.lastEpoch[arbiterLeaderLeaseKey]++
				st.leases[arbiterLeaderLeaseKey] = store.Lease{
					Key:       arbiterLeaderLeaseKey,
					Holder:    "arbiter-other",
					Epoch:     st.lastEpoch[arbiterLeaderLeaseKey],
					ExpiresAt: time.Now().UTC().Add(10 * time.Second),
				}
				st.haMu.Unlock()
			},
		},
		{
			name: "lease_renewal_db_error",
			sabotage: func(st *observingHAStore) {
				st.setLeaseErr(errors.New("postgres connection lost"))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeMinimalCfgDir(t)
			st := newObservingHAStore()

			pushStarted := make(chan struct{})
			pushCanceled := make(chan struct{})
			var startedOnce sync.Once

			satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/rpc/ping":
					rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
						Info: domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
					})
				case "/rpc/config":
					var req rpc.PushConfigRequest
					_ = rpc.DecodeJSON(r, &req)
					startedOnce.Do(func() { close(pushStarted) })
					select {
					case <-r.Context().Done():
						close(pushCanceled)
						return
					case <-time.After(10 * time.Second):
						rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
					}
				}
			}))
			defer satSrv.Close()
			sh, sp := hostPort(t, satSrv)

			arb, err := New(Options{
				Name:      "arbiter-1",
				ConfigDir: dir,
				Store:     st,
				LeaseTTL:  90 * time.Millisecond, // renews every 30ms; pushTimeout() is 20s
				Satellites: []domain.SatelliteConfig{
					{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
				},
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			if err != nil {
				t.Fatalf("New arb: %v", err)
			}

			recDone := make(chan struct{})
			start := time.Now()
			go func() {
				defer close(recDone)
				arb.Reconcile(context.Background())
			}()

			select {
			case <-pushStarted:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for PushConfig to start")
			}

			tc.sabotage(st)

			select {
			case <-pushCanceled:
			case <-time.After(2 * time.Second):
				t.Fatal("expected in-flight PushConfig request context to cancel promptly on lease loss")
			}

			select {
			case <-recDone:
			case <-time.After(2 * time.Second):
				t.Fatal("expected Reconcile to abort promptly after lease loss")
			}

			if elapsed := time.Since(start); elapsed >= 3*time.Second {
				t.Fatalf("expected Reconcile to abort well before 20s pushTimeout, took %v", elapsed)
			}
			if arb.Active() {
				t.Fatal("expected arbiter to step down after background lease loss")
			}
			arb.mu.RLock()
			pushed := arb.satellites["sched-1"].pushed
			arb.mu.RUnlock()
			if pushed != nil {
				t.Fatalf("expected pushed marker cleared after lease loss, got %+v", pushed)
			}
		})
	}
}

// --- C5 Tests ---

func TestArbiter_DisjointSiblingRealmsNeverDemoteSoleScheduler(t *testing.T) {
	dir := t.TempDir()
	const cfg = `
define realm {
  realm_name eu
  default 1
}
define realm {
  realm_name us
}
define command {
  command_name chk
  command_line builtin://check_dummy 0 OK
}
define host {
  host_name eu-host
  address 10.1.0.1
  realm eu
  check_command chk
}
define host {
  host_name us-host
  address 10.2.0.1
  realm us
  check_command chk
}
`
	if err := os.WriteFile(filepath.Join(dir, "realms.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	schedEU := newFakeSatellite(t, "sched-eu", domain.RoleScheduler, "eu", false)
	schedUS := newFakeSatellite(t, "sched-us", domain.RoleScheduler, "us", false)
	pollerEU := newFakeSatellite(t, "poller-eu", domain.RolePoller, "eu", false)
	broker := newFakeSatellite(t, "broker-1", domain.RoleBroker, "All", false)

	arb, err := New(Options{
		Name:      "arb-realms",
		ConfigDir: dir,
		MaxMissed: 2,
		Satellites: []domain.SatelliteConfig{
			schedEU.cfg, schedUS.cfg, pollerEU.cfg, broker.cfg,
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	ctx := context.Background()
	arb.Reconcile(ctx)

	brkInit := broker.taken()
	if len(brkInit) != 1 {
		t.Fatalf("expected 1 initial broker push, got %d", len(brkInit))
	}
	euURL := rpc.FormatBaseURL(schedEU.cfg.Address, schedEU.cfg.Port)
	usURL := rpc.FormatBaseURL(schedUS.cfg.Address, schedUS.cfg.Port)
	if brkInit[0].Peers.HostRoutes["eu-host"] != euURL || brkInit[0].Peers.HostRoutes["us-host"] != usURL {
		t.Fatalf("unexpected initial HostRoutes: %+v", brkInit[0].Peers.HostRoutes)
	}
	for _, ep := range brkInit[0].Peers.Schedulers {
		switch ep.Name {
		case "sched-eu":
			if !slices.Equal(ep.HostedRealms, []string{"eu"}) {
				t.Fatalf("expected sched-eu HostedRealms=[eu], got %v", ep.HostedRealms)
			}
		case "sched-us":
			if !slices.Equal(ep.HostedRealms, []string{"us"}) {
				t.Fatalf("expected sched-us HostedRealms=[us], got %v", ep.HostedRealms)
			}
		}
	}
	schedEU.taken()
	schedUS.taken()
	pollerEU.taken()

	// Partition sched-eu from Arbiter for > MaxMissed ticks while disjoint sibling sched-us stays alive.
	schedEU.set(func(f *fakeSatellite) { f.down = true })
	for range 4 {
		arb.Reconcile(ctx)
	}

	arb.mu.RLock()
	euActive := arb.satellites["sched-eu"].active
	usActive := arb.satellites["sched-us"].active
	arb.mu.RUnlock()
	if !euActive || !usActive {
		t.Fatalf("sole scheduler in disjoint realm eu MUST NOT be demoted when sibling us is alive: eu=%v us=%v", euActive, usActive)
	}
	// sched-us must NOT have received eu-host or been re-pushed!
	if got := schedUS.taken(); len(got) != 0 {
		t.Fatalf("disjoint sibling sched-us must not be touched during eu outage, got %+v", got)
	}
	// Broker's hostRoutes and PeerDirectory must still route eu-host to active sched-eu.
	for _, req := range broker.taken() {
		if req.Peers.HostRoutes["eu-host"] != euURL {
			t.Fatalf("expected eu-host to stay routed to sched-eu, got %+v", req.Peers.HostRoutes)
		}
		for _, ep := range req.Peers.Schedulers {
			if ep.Name == "sched-eu" && (!ep.Active || !slices.Equal(ep.HostedRealms, []string{"eu"})) {
				t.Fatalf("expected sched-eu to stay Active=true HostedRealms=[eu], got %+v", ep)
			}
		}
	}
	for _, req := range pollerEU.taken() {
		for _, ep := range req.Peers.Schedulers {
			if ep.Name == "sched-eu" && !ep.Active {
				t.Fatalf("expected poller-eu to still see sched-eu Active=true, got %+v", ep)
			}
		}
	}
}

func TestArbiter_HierarchicalParentChildRealmFailoverAndHostedRealms(t *testing.T) {
	dir := t.TempDir()
	const cfg = `
define realm {
  realm_name Europe
  realm_members France
  default 1
}
define realm {
  realm_name France
}
define realm {
  realm_name US
}
define command {
  command_name chk
  command_line builtin://check_dummy 0 OK
}
define host {
  host_name eu-web
  address 10.10.0.1
  realm Europe
  check_command chk
}
define host {
  host_name fr-web
  address 10.11.0.1
  realm France
  check_command chk
}
define host {
  host_name us-web
  address 10.12.0.1
  realm US
  check_command chk
}
`
	if err := os.WriteFile(filepath.Join(dir, "hier.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	schedEU := newFakeSatellite(t, "sched-europe", domain.RoleScheduler, "Europe", false)
	schedFR := newFakeSatellite(t, "sched-france", domain.RoleScheduler, "France", false)
	schedUS := newFakeSatellite(t, "sched-us", domain.RoleScheduler, "US", false)
	pollerFR := newFakeSatellite(t, "poller-fr", domain.RolePoller, "France", false)
	broker := newFakeSatellite(t, "broker-1", domain.RoleBroker, "All", false)

	arb, err := New(Options{
		Name:               "arb-hier",
		ConfigDir:          dir,
		MaxMissed:          2,
		FailoverDrainDelay: time.Millisecond,
		Satellites: []domain.SatelliteConfig{
			schedEU.cfg, schedFR.cfg, schedUS.cfg, pollerFR.cfg, broker.cfg,
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	ctx := context.Background()
	arb.Reconcile(ctx)
	schedEU.taken()
	schedFR.taken()
	schedUS.taken()
	pollerFR.taken()
	broker.taken()

	// 1. Kill child realm scheduler sched-france -> parent sched-europe IS healthy, so sched-france
	//    IS demoted, sched-europe absorbs fr-web, and HostedRealms becomes ["Europe", "France"]!
	schedFR.set(func(f *fakeSatellite) { f.down = true })
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)

	arb.mu.RLock()
	frActive := arb.satellites["sched-france"].active
	euActive := arb.satellites["sched-europe"].active
	arb.mu.RUnlock()
	if frActive || !euActive {
		t.Fatalf("expected sched-france demoted (false) and parent sched-europe active (true), got fr=%v eu=%v", frActive, euActive)
	}

	euPushes := schedEU.taken()
	if len(euPushes) != 1 || euPushes[0].Slice == nil || len(euPushes[0].Slice.Hosts) != 2 {
		t.Fatalf("expected parent sched-europe to absorb fr-web (2 hosts), got %+v", euPushes)
	}
	if got := schedUS.taken(); len(got) != 0 {
		t.Fatalf("disjoint sched-us must not be touched by France failover, got %+v", got)
	}

	polPushes := pollerFR.taken()
	if len(polPushes) != 1 {
		t.Fatalf("expected 1 push to poller-fr with updated HostedRealms, got %d", len(polPushes))
	}
	var sawEU, sawFR bool
	for _, ep := range polPushes[0].Peers.Schedulers {
		switch ep.Name {
		case "sched-europe":
			sawEU = true
			if !ep.Active || !slices.Equal(ep.HostedRealms, []string{"Europe", "France"}) {
				t.Fatalf("expected sched-europe Active=true HostedRealms=[Europe France], got %+v", ep)
			}
		case "sched-france":
			sawFR = true
			if ep.Active || len(ep.HostedRealms) != 0 {
				t.Fatalf("expected demoted sched-france Active=false HostedRealms=[], got %+v", ep)
			}
		}
	}
	if !sawEU || !sawFR {
		t.Fatalf("missing schedulers in poller-fr PeerDirectory: %+v", polPushes[0].Peers.Schedulers)
	}

	euURL := rpc.FormatBaseURL(schedEU.cfg.Address, schedEU.cfg.Port)
	brkPushes := broker.taken()
	if len(brkPushes) != 1 || brkPushes[0].Peers.HostRoutes["fr-web"] != euURL {
		t.Fatalf("expected broker HostRoutes[fr-web]=%s, got %+v", euURL, brkPushes)
	}

	// 2. Recover sched-france (2 pings for failback hysteresis), then kill parent sched-europe:
	//    Child sched-france and sibling sched-us are NOT ancestors of Europe, so sched-europe MUST NOT be demoted!
	schedFR.set(func(f *fakeSatellite) { f.down = false })
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	schedEU.taken()
	schedFR.taken()
	broker.taken()

	schedEU.set(func(f *fakeSatellite) { f.down = true })
	for range 4 {
		arb.Reconcile(ctx)
	}
	arb.mu.RLock()
	euActiveAfter := arb.satellites["sched-europe"].active
	arb.mu.RUnlock()
	if !euActiveAfter {
		t.Fatal("parent realm scheduler sched-europe MUST NOT be demoted when only child France and sibling US are alive")
	}
}

// --- M9 Tests ---

func TestArbiter_RoleScopedHostRoutesAndPeerDirectoryCache(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	h2Cfg := `
define host {
	host_name h2
	address 127.0.0.2
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(dir, "extra", "h2.cfg"), []byte(h2Cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	sched := newFakeSatellite(t, "sched-1", domain.RoleScheduler, "All", false)
	poller := newFakeSatellite(t, "poller-1", domain.RolePoller, "All", false)
	react := newFakeSatellite(t, "react-1", domain.RoleReactionner, "All", false)
	broker := newFakeSatellite(t, "broker-1", domain.RoleBroker, "All", false)
	recv := newFakeSatellite(t, "recv-1", domain.RoleReceiver, "All", false)

	arb, err := New(Options{
		Name:      "arb-m9",
		ConfigDir: dir,
		Satellites: []domain.SatelliteConfig{
			sched.cfg, poller.cfg, react.cfg, broker.cfg, recv.cfg,
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}

	ctx := context.Background()
	arb.Reconcile(ctx)

	schedURL := rpc.FormatBaseURL(sched.cfg.Address, sched.cfg.Port)

	// Scheduler, Poller, Reactionner MUST NOT receive HostRoutes.
	for _, sat := range []*fakeSatellite{sched, poller, react} {
		pushes := sat.taken()
		if len(pushes) != 1 {
			t.Fatalf("%s expected 1 push, got %d", sat.cfg.Name, len(pushes))
		}
		if len(pushes[0].Peers.HostRoutes) != 0 {
			t.Fatalf("%s (%s) must NOT receive HostRoutes, got %+v", sat.cfg.Name, sat.cfg.Role, pushes[0].Peers.HostRoutes)
		}
	}

	// Broker and Receiver MUST receive full HostRoutes.
	for _, sat := range []*fakeSatellite{broker, recv} {
		pushes := sat.taken()
		if len(pushes) != 1 {
			t.Fatalf("%s expected 1 push, got %d", sat.cfg.Name, len(pushes))
		}
		if len(pushes[0].Peers.HostRoutes) != 2 || pushes[0].Peers.HostRoutes["h1"] != schedURL || pushes[0].Peers.HostRoutes["h2"] != schedURL {
			t.Fatalf("%s (%s) expected full HostRoutes for h1 & h2, got %+v", sat.cfg.Name, sat.cfg.Role, pushes[0].Peers.HostRoutes)
		}
	}

	arb.mu.RLock()
	initialHashes := arb.peerCache.hashComputations
	arb.mu.RUnlock()
	if initialHashes != 1 {
		t.Fatalf("expected exactly 1 PeerDirectory hash computation after first reconcile, got %d", initialHashes)
	}

	// Repeated unchanged reconciles must hit cache (0 recomputations, 0 pushes).
	for range 5 {
		arb.Reconcile(ctx)
	}
	arb.mu.RLock()
	afterUnchanged := arb.peerCache.hashComputations
	arb.mu.RUnlock()
	if afterUnchanged != 1 {
		t.Fatalf("expected cached PeerDirectory hash reused across 5 unchanged reconciles, got %d computations", afterUnchanged)
	}
	for _, sat := range []*fakeSatellite{sched, poller, react, broker, recv} {
		if got := sat.taken(); len(got) != 0 {
			t.Fatalf("%s received %d unnecessary re-pushes on unchanged reconciles", sat.cfg.Name, len(got))
		}
	}

	// Config change invalidates cache and pushes updated HostRoutes only to Broker/Receiver.
	h3Cfg := `
define host {
	host_name h3
	address 127.0.0.3
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if _, err := arb.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{Path: "extra/h3.cfg", Content: h3Cfg}); err != nil {
		t.Fatalf("SaveConfigFile: %v", err)
	}

	arb.mu.RLock()
	afterReload := arb.peerCache.hashComputations
	arb.mu.RUnlock()
	if afterReload != 2 {
		t.Fatalf("expected cache invalidation on config change (2 hash computations), got %d", afterReload)
	}
	for _, sat := range []*fakeSatellite{sched, poller, react} {
		pushes := sat.taken()
		if len(pushes) != 1 || len(pushes[0].Peers.HostRoutes) != 0 {
			t.Fatalf("%s expected 1 push with stripped HostRoutes after config change, got %+v", sat.cfg.Name, pushes)
		}
	}
	for _, sat := range []*fakeSatellite{broker, recv} {
		pushes := sat.taken()
		if len(pushes) != 1 || len(pushes[0].Peers.HostRoutes) != 3 || pushes[0].Peers.HostRoutes["h3"] != schedURL {
			t.Fatalf("%s expected 1 push with 3 HostRoutes including h3, got %+v", sat.cfg.Name, pushes)
		}
	}
}

// --- M13 + M7 Tests ---

func TestArbiter_StandbySpareDefersCanonicalPullUntilLeaseAcquisition(t *testing.T) {
	st := newObservingHAStore()
	dir1 := writeMinimalCfgDir(t)
	dir2 := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	// Primary acquires lease, seeds canonical store, and saves an extra host file.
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
	arb1.Reconcile(ctx)
	extraHost := `
define host {
	host_name h-from-primary
	address 10.50.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if _, err := arb1.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{Path: "extra/primary.cfg", Content: extraHost}); err != nil {
		t.Fatalf("SaveConfigFile: %v", err)
	}

	// Reset canonical list counter before starting standby spare.
	st.listCanonicalCalls.Store(0)
	arb2, err := New(Options{
		Name:      "arbiter-spare",
		ConfigDir: dir2,
		Spare:     true,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Logger:    discard,
	})
	if err != nil {
		t.Fatalf("New standby spare arb2: %v", err)
	}

	// Startup MUST defer canonical pull when standby (opts.Spare && leaseStore != nil).
	if got := st.listCanonicalCalls.Load(); got != 0 {
		t.Fatalf("expected 0 ListCanonicalConfigFiles calls during standby spare startup, got %d", got)
	}
	if _, err := os.Stat(filepath.Join(dir2, "extra", "primary.cfg")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected standby spare NOT to pull canonical files onto disk at startup, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, ".fushinban")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected standby spare NOT to create .fushinban state dir at startup, stat err=%v", err)
	}
	if arb2.Topology().Counts["hosts"] != 1 {
		t.Fatalf("expected standby spare to serve local 1 host before takeover, got %d", arb2.Topology().Counts["hosts"])
	}

	// Reconciling while primary still holds the lease keeps disk untouched.
	arb2.Reconcile(ctx)
	if arb2.Active() {
		t.Fatal("expected spare to remain standby while primary holds lease")
	}
	if got := st.listCanonicalCalls.Load(); got != 0 {
		t.Fatalf("expected 0 canonical pulls while standby, got %d", got)
	}

	// Primary releases lease -> spare acquires lease and NOW pulls canonical config!
	arb1.releaseLeaderLease(ctx)
	arb2.Reconcile(ctx)
	if !arb2.Active() {
		t.Fatal("expected spare to acquire leader lease")
	}
	if got := st.listCanonicalCalls.Load(); got < 1 {
		t.Fatalf("expected canonical pull upon lease acquisition, got %d calls", got)
	}
	if _, err := os.Stat(filepath.Join(dir2, "extra", "primary.cfg")); err != nil {
		t.Fatalf("expected extra/primary.cfg pulled onto spare disk upon takeover: %v", err)
	}
	if arb2.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected spare to load 2 hosts after deferred canonical pull, got %d", arb2.Topology().Counts["hosts"])
	}
}

func TestArbiter_ReloadPreservesLiveStateOnCanonicalPutFailure(t *testing.T) {
	st := newObservingHAStore()
	dir := writeMinimalCfgDir(t)
	ctx := context.Background()

	arb, err := New(Options{
		Name:      "arb-reload-atomic",
		ConfigDir: dir,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	arb.Reconcile(ctx) // acquire lease & seed canonical DB
	origHash := arb.Topology().ConfigHash

	// Edit disk directly to add h2, then inject canonical DB write failure during Reload.
	h2Cfg := `
define host {
	host_name h-reload-fail
	address 10.77.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(dir, "extra", "h2.cfg"), []byte(h2Cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	injectedErr := errors.New("canonical db write timeout")
	st.mu.Lock()
	st.putHook = func(_ context.Context, _ store.CanonicalConfigFile) error { return injectedErr }
	st.mu.Unlock()

	resp, reloadErr := arb.Reload(ctx)
	if !errors.Is(reloadErr, injectedErr) || resp.OK {
		t.Fatalf("expected Reload to fail with injected canonical DB error, got resp=%+v err=%v", resp, reloadErr)
	}
	if arb.Topology().ConfigHash != origHash || arb.Topology().Counts["hosts"] != 1 {
		t.Fatalf("expected live d.cfg/snapshot UNCHANGED after Reload canonical DB failure, got hash=%s hosts=%d",
			arb.Topology().ConfigHash, arb.Topology().Counts["hosts"])
	}

	// Clear injected error -> Reload now succeeds and swaps live state atomically.
	st.mu.Lock()
	st.putHook = nil
	st.mu.Unlock()
	resp, reloadErr = arb.Reload(ctx)
	if reloadErr != nil || !resp.OK || arb.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected Reload to succeed once canonical DB recovers, got resp=%+v err=%v hosts=%d",
			resp, reloadErr, arb.Topology().Counts["hosts"])
	}
}

func TestArbiter_SkipsShinkenStateDirInMemoryValidationAndNonBlockingFileMu(t *testing.T) {
	st := newObservingHAStore()
	dir := writeMinimalCfgDir(t)
	ctx := context.Background()

	// Create a .cfg file inside .fushinban state dir to verify listConfigFilesLocked skips it.
	if err := os.MkdirAll(filepath.Join(dir, ".fushinban", "backup"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".fushinban", "internal.cfg"), []byte("# internal state\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	arb, err := New(Options{
		Name:      "arb-m7",
		ConfigDir: dir,
		Store:     st,
		LeaseTTL:  5 * time.Second,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arb: %v", err)
	}
	arb.Reconcile(ctx)

	// 1. ListConfigFiles must skip .fushinban/*.cfg; Get/Save/Delete must reject .fushinban paths.
	listed, err := arb.ListConfigFiles()
	if err != nil {
		t.Fatalf("ListConfigFiles: %v", err)
	}
	for _, f := range listed {
		if strings.Contains(f.Path, ".fushinban") {
			t.Fatalf("expected .fushinban to be skipped by ListConfigFiles, found %+v", f)
		}
	}
	if _, err := arb.GetConfigFile(".fushinban" + "/internal.cfg"); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected GetConfigFile(.fushinban/...) rejected with errInvalidConfigPath, got %v", err)
	}
	if _, err := arb.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{Path: ".fushinban" + "/x.cfg", Content: "# no\n"}); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected SaveConfigFile(.fushinban/...) rejected with errInvalidConfigPath, got %v", err)
	}
	if _, err := arb.DeleteConfigFile(ctx, ".fushinban"+"/internal.cfg"); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected DeleteConfigFile(.fushinban/...) rejected with errInvalidConfigPath, got %v", err)
	}

	// 2. Verify in-memory validation via config.ParseFiles + promotion of already-compiled config
	//    NEVER calls loadDirFn (zero /tmp copy, zero double-compile) AND releases fileMu across DB RPC!
	var loadDirCalls atomic.Int32
	origLoad := arb.loadDirFn
	arb.loadDirFn = func(p string) (*config.CompiledConfig, config.ValidationResult, error) {
		loadDirCalls.Add(1)
		return origLoad(p)
	}

	inDBCall := make(chan struct{})
	releaseDBCall := make(chan struct{})
	st.mu.Lock()
	st.putHook = func(_ context.Context, _ store.CanonicalConfigFile) error {
		close(inDBCall)
		<-releaseDBCall
		return nil
	}
	st.mu.Unlock()

	newHostCfg := `
define host {
	host_name h-inmem
	address 10.88.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	saveDone := make(chan error, 1)
	go func() {
		_, sErr := arb.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{
			Path:    "extra/inmem.cfg",
			Content: newHostCfg,
		})
		saveDone <- sErr
	}()

	select {
	case <-inDBCall:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SaveConfigFile to reach putCanonical")
	}

	// While SaveConfigFile is blocked in putCanonical DB RPC, concurrent file readers MUST NOT block on fileMu!
	readDone := make(chan error, 1)
	go func() {
		if _, rErr := arb.ListConfigFiles(); rErr != nil {
			readDone <- rErr
			return
		}
		_, rErr := arb.GetConfigFile("base.cfg")
		readDone <- rErr
	}()
	select {
	case rErr := <-readDone:
		if rErr != nil {
			close(releaseDBCall)
			t.Fatalf("concurrent file reader failed while putCanonical blocked: %v", rErr)
		}
	case <-time.After(1 * time.Second):
		close(releaseDBCall)
		t.Fatal("concurrent ListConfigFiles/GetConfigFile blocked on fileMu while putCanonical DB RPC was in flight")
	}

	close(releaseDBCall)
	if sErr := <-saveDone; sErr != nil {
		t.Fatalf("SaveConfigFile failed: %v", sErr)
	}
	st.mu.Lock()
	st.putHook = nil
	st.mu.Unlock()

	if got := loadDirCalls.Load(); got != 0 {
		t.Fatalf("expected 0 loadDirFn calls during SaveConfigFile (in-memory ParseFiles + direct promotion), got %d", got)
	}
	if arb.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected promoted CompiledConfig with 2 hosts, got %d", arb.Topology().Counts["hosts"])
	}
	absDir, _ := filepath.Abs(dir)
	if arb.Topology().Source != absDir {
		t.Fatalf("expected promoted CompiledConfig.Source=%q, got %q", absDir, arb.Topology().Source)
	}

	// DeleteConfigFile also validates in memory and promotes without calling loadDirFn.
	if _, err := arb.DeleteConfigFile(ctx, "extra/inmem.cfg"); err != nil {
		t.Fatalf("DeleteConfigFile: %v", err)
	}
	if got := loadDirCalls.Load(); got != 0 {
		t.Fatalf("expected 0 loadDirFn calls after DeleteConfigFile, got %d", got)
	}
	if arb.Topology().Counts["hosts"] != 1 {
		t.Fatalf("expected 1 host after in-memory DeleteConfigFile promotion, got %d", arb.Topology().Counts["hosts"])
	}
}

// --- H22 + H6 + L15 Tests ---

func TestArbiter_HealthEndpointsAndPerRoleOutboundToken(t *testing.T) {
	dir1 := writeMinimalCfgDir(t)
	dir2 := writeMinimalCfgDir(t)
	st := newHAMemoryStore()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		mu             sync.Mutex
		pingToken      string
		pushToken      string
		pushRole       string
		pushGzipHeader string
	)
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			pingToken = r.Header.Get(rpc.TokenHeader)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info: domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			pushToken = r.Header.Get(rpc.TokenHeader)
			pushRole = r.Header.Get(rpc.RoleHeader)
			pushGzipHeader = r.Header.Get("Content-Encoding")
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	}))
	defer satSrv.Close()
	sh, sp := hostPort(t, satSrv)

	roleTokens := map[string]string{
		"arbiter": "arbiter-role-secret",
		"broker":  "broker-role-secret",
	}

	primary, err := New(Options{
		Name:        "arb-primary",
		ConfigDir:   dir1,
		Store:       st,
		LeaseTTL:    5 * time.Second,
		Token:       "fallback-secret",
		AuthOptions: rpc.AuthOptions{RoleTokens: roleTokens},
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("New primary: %v", err)
	}
	spare, err := New(Options{
		Name:        "arb-spare",
		ConfigDir:   dir2,
		Spare:       true,
		Store:       st,
		LeaseTTL:    5 * time.Second,
		Token:       "fallback-secret",
		AuthOptions: rpc.AuthOptions{RoleTokens: roleTokens},
		Logger:      discard,
	})
	if err != nil {
		t.Fatalf("New spare: %v", err)
	}

	primary.Reconcile(context.Background())
	spare.Reconcile(context.Background())
	if !primary.Active() || spare.Active() {
		t.Fatalf("expected primary active and spare standby, got primary=%v spare=%v", primary.Active(), spare.Active())
	}

	// H22: /healthz and /readyz must return 200 OK unauthenticated on BOTH active primary and standby spare!
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"primary", primary.Handler()},
		{"standby-spare", spare.Handler()},
	} {
		for _, ep := range []string{"/healthz", "/readyz"} {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, ep, nil)
			req.RemoteAddr = "10.0.0.9:12345"
			tc.h.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("%s GET %s without auth = %d (%s), want 200 OK", tc.name, ep, rr.Code, rr.Body.String())
			}
		}
		// Auth must still be enforced on /rpc/*.
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/rpc/topology", nil)
		req.RemoteAddr = "10.0.0.9:12345"
		tc.h.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s GET /rpc/topology without auth = %d, want 401", tc.name, rr.Code)
		}
	}

	// H6 + L15: Outbound RPC client must use per-role arbiter token and gzip-compress PushConfig.
	mu.Lock()
	gotPingTok, gotPushTok, gotPushRole, gotGzip := pingToken, pushToken, pushRole, pushGzipHeader
	mu.Unlock()
	if gotPingTok != "arbiter-role-secret" || gotPushTok != "arbiter-role-secret" {
		t.Fatalf("expected outbound RPC token=arbiter-role-secret, got ping=%q push=%q", gotPingTok, gotPushTok)
	}
	if gotPushRole != string(domain.RoleArbiter) {
		t.Fatalf("expected outbound X-Fushinban-Role=arbiter, got %q", gotPushRole)
	}
	if !strings.EqualFold(gotGzip, "gzip") {
		t.Fatalf("expected GzipRequests=true on Arbiter RPC client, got Content-Encoding=%q", gotGzip)
	}

	// Verify fallback to opts.Token when RoleTokens omits arbiter.
	mu.Lock()
	pingToken = ""
	mu.Unlock()
	fallbackArb, err := New(Options{
		Name:        "arb-fallback",
		ConfigDir:   dir1,
		Token:       "fallback-secret",
		AuthOptions: rpc.AuthOptions{RoleTokens: map[string]string{"broker": "broker-only"}},
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("New fallbackArb: %v", err)
	}
	fallbackArb.Reconcile(context.Background())
	mu.Lock()
	gotFallbackTok := pingToken
	mu.Unlock()
	if gotFallbackTok != "fallback-secret" {
		t.Fatalf("expected fallback outbound token=fallback-secret, got %q", gotFallbackTok)
	}
}
