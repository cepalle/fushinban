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

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestReconcilePure_PushErrorAndNeedsConfigStreakDiagnostics(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	st := satState{
		cfg: domain.SatelliteConfig{
			Name:    "sched-1",
			Role:    domain.RoleScheduler,
			Realm:   "All",
			Address: "127.0.0.1",
			Port:    7768,
		},
		active:  true,
		healthy: true,
		epoch:   1,
	}

	// Failed push populates last_push_error on both satState and DaemonInfo.
	failed := applyPushFailed(st, "rpc POST /rpc/config returned HTTP 503:\n hydration failed")
	if failed.lastPushError == "" || failed.info.LastPushError != failed.lastPushError {
		t.Fatalf("expected sanitized last_push_error, got %+v", failed.info)
	}
	if strings.Contains(failed.info.LastPushError, "\n") {
		t.Fatalf("expected single-line sanitized push error, got %q", failed.info.LastPushError)
	}

	// Ping outcome preserves last_push_error and surfaces needs_config_streak after epoch backoff.
	pinged := applySatellitePingOutcome(failed, pingOutcome{
		name: "sched-1",
		resp: rpc.PingResponse{
			NeedsConfig: true,
			Info:        domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Active: true},
		},
	}, 3, now)
	if pinged.state.info.LastPushError != failed.lastPushError {
		t.Fatalf("expected ping to preserve last_push_error, got %q", pinged.state.info.LastPushError)
	}

	assigned := assignSchedulerEpochsAt(map[string]satState{"sched-1": pinged.state}, 1, failoverTransition{}, now, 3*time.Second)
	if got := assigned.satellites["sched-1"].info.NeedsConfigStreak; got != 1 {
		t.Fatalf("expected NeedsConfigStreak == 1 on DaemonInfo, got %d", got)
	}

	// Successful push clears last_push_error.
	okState := applyPushSucceeded(assigned.satellites["sched-1"], pushedConfig{hash: "h2", active: true}, rpc.PushConfigRequest{
		ConfigHash: "h2",
		Active:     true,
	})
	if okState.lastPushError != "" || okState.info.LastPushError != "" {
		t.Fatalf("expected push success to clear last_push_error, got %q", okState.info.LastPushError)
	}

	// prepareTargetResync clears pushed marker and backoff retry timer.
	resynced := prepareTargetResync(okState)
	if resynced.pushed != nil || !resynced.needsConfigRetryAt.IsZero() {
		t.Fatalf("expected prepareTargetResync to clear pushed/retryAt, got %+v", resynced)
	}
}

func TestArbiter_ResyncDaemonAndPushErrorDiagnostics(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "demo.cfg")
	validCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name web-01
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(cfgPath, []byte(validCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		failPush  atomic.Bool
		pushCount atomic.Int32
		lastHash  atomic.Value
	)
	lastHash.Store("")
	failPush.Store(true)

	pollerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			h, _ := lastHash.Load().(string)
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "poller-1", Role: domain.RolePoller, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			pushCount.Add(1)
			if failPush.Load() {
				rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "poller busy"})
				return
			}
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			lastHash.Store(req.ConfigHash)
			rpc.WriteOK(w)
		default:
			http.NotFound(w, r)
		}
	}))
	defer pollerSrv.Close()

	pHost, pPort := hostPort(t, pollerSrv)
	clk := clock.NewFake(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	arb, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: tmp,
		Address:   "127.0.0.1",
		Port:      7770,
		Token:     "tok-resync",
		Clock:     clk,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Satellites: []domain.SatelliteConfig{
			{Name: "poller-1", Role: domain.RolePoller, Realm: "All", Address: pHost, Port: pPort},
			{Name: "dmz-poller", Role: domain.RolePoller, Realm: "All", Passive: true},
		},
	})
	if err != nil {
		t.Fatalf("arbiter.New: %v", err)
	}

	// Initial Reconcile fails to push to poller-1 -> Topology surfaces last_push_error.
	arb.Reconcile(context.Background())
	topo := arb.Topology()
	var pollerInfo domain.DaemonInfo
	for _, dm := range topo.Daemons {
		if dm.Name == "poller-1" {
			pollerInfo = dm
		}
	}
	if !strings.Contains(pollerInfo.LastPushError, "503") {
		t.Fatalf("expected LastPushError to capture 503 failure, got %q", pollerInfo.LastPushError)
	}

	// Allow push and invoke targeted ResyncDaemon via HTTP RPC.
	failPush.Store(false)
	arbSrv := httptest.NewServer(arb.Handler())
	defer arbSrv.Close()

	client := rpc.NewClient("tok-resync", 5*time.Second)
	client.SetRole(string(domain.RoleBroker))

	res, err := client.ResyncDaemon(context.Background(), arbSrv.URL, "poller-1")
	if err != nil {
		t.Fatalf("ResyncDaemon(poller-1): %v", err)
	}
	if !res.OK || res.Daemon != "poller-1" || res.ConfigHash == "" {
		t.Fatalf("unexpected resync response: %+v", res)
	}
	if got, _ := lastHash.Load().(string); got != res.ConfigHash {
		t.Fatalf("poller did not receive pushed hash %q (got %q)", res.ConfigHash, got)
	}

	// Topology clears last_push_error after targeted resync succeeds.
	topoAfter := arb.Topology()
	for _, dm := range topoAfter.Daemons {
		if dm.Name == "poller-1" && dm.LastPushError != "" {
			t.Fatalf("expected LastPushError cleared after successful resync, got %q", dm.LastPushError)
		}
	}

	// Passive satellite resync returns 200 OK with queued message.
	dmzRes, err := client.ResyncDaemon(context.Background(), arbSrv.URL, "dmz-poller")
	if err != nil || !dmzRes.OK {
		t.Fatalf("expected passive resync ok, got %+v err=%v", dmzRes, err)
	}

	// Unknown daemon returns HTTP 404.
	_, err = client.ResyncDaemon(context.Background(), arbSrv.URL, "does-not-exist")
	if !rpc.IsHTTPStatus(err, http.StatusNotFound) {
		t.Fatalf("expected 404 for unknown daemon, got %v", err)
	}

	// Arbiter self returns HTTP 400.
	_, err = client.ResyncDaemon(context.Background(), arbSrv.URL, "arbiter-1")
	if !rpc.IsHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("expected 400 for arbiter self, got %v", err)
	}

	// Standby arbiter returns HTTP 503.
	arb.mu.Lock()
	arb.setActiveLocked(false)
	arb.mu.Unlock()
	_, err = client.ResyncDaemon(context.Background(), arbSrv.URL, "poller-1")
	if !rpc.IsHTTPStatus(err, http.StatusServiceUnavailable) {
		t.Fatalf("expected 503 from standby arbiter, got %v", err)
	}

	// Direct method check on ErrDaemonNotFound when active again.
	arb.mu.Lock()
	arb.setActiveLocked(true)
	arb.mu.Unlock()
	if _, directErr := arb.ResyncDaemon(context.Background(), "missing"); !errors.Is(directErr, ErrDaemonNotFound) {
		t.Fatalf("expected ErrDaemonNotFound, got %v", directErr)
	}
}

type fakeResyncScheduler struct {
	name      string
	srv       *httptest.Server
	failPing  atomic.Bool
	failPush  atomic.Bool
	mu        sync.Mutex
	hash      string
	hosts     []string
	pushCount int
	pushLog   *[]string
	logMu     *sync.Mutex
}

func newFakeResyncScheduler(t *testing.T, name string, logMu *sync.Mutex, pushLog *[]string) *fakeResyncScheduler {
	t.Helper()
	fs := &fakeResyncScheduler{name: name, logMu: logMu, pushLog: pushLog}
	fs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			if fs.failPing.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			fs.mu.Lock()
			h := fs.hash
			active := len(fs.hosts) > 0
			fs.mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: name, Role: domain.RoleScheduler, Realm: "All", Active: active, Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			if fs.failPush.Load() {
				rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hydration failed"})
				return
			}
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			hosts := make([]string, 0)
			if req.Active && req.Slice != nil {
				for _, h := range req.Slice.Hosts {
					hosts = append(hosts, h.Name)
				}
				slices.Sort(hosts)
			}
			fs.mu.Lock()
			fs.hash = req.ConfigHash
			fs.hosts = hosts
			fs.pushCount++
			fs.mu.Unlock()
			if logMu != nil && pushLog != nil {
				logMu.Lock()
				*pushLog = append(*pushLog, name)
				logMu.Unlock()
			}
			rpc.WriteOK(w)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fs.srv.Close)
	return fs
}

func (f *fakeResyncScheduler) ownedHosts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.hosts)
}

func setupTwoSchedulerArbiter(t *testing.T) (*Daemon, *fakeResyncScheduler, *fakeResyncScheduler, *sync.Mutex, *[]string) {
	t.Helper()
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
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
define host {
	host_name h2
	address 127.0.0.2
	check_command chk
	check_period 24x7
	notification_period 24x7
}
define host {
	host_name h3
	address 127.0.0.3
	check_command chk
	check_period 24x7
	notification_period 24x7
}
define host {
	host_name h4
	address 127.0.0.4
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "hosts.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		logMu   sync.Mutex
		pushLog []string
	)
	s1 := newFakeResyncScheduler(t, "sched-1", &logMu, &pushLog)
	s2 := newFakeResyncScheduler(t, "sched-2", &logMu, &pushLog)
	// Start with only sched-1 healthy so sched-1 takes all 4 hosts first.
	s2.failPing.Store(true)

	h1, p1 := hostPort(t, s1.srv)
	h2, p2 := hostPort(t, s2.srv)
	clk := clock.NewFake(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	arb, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: tmp,
		Address:   "127.0.0.1",
		Port:      7770,
		Token:     "tok-multi",
		MaxMissed: 1,
		Clock:     clk,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: h1, Port: p1},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: h2, Port: p2},
		},
	})
	if err != nil {
		t.Fatalf("arbiter.New: %v", err)
	}

	// Initial reconcile: sched-1 owns all 4 hosts.
	arb.Reconcile(context.Background())
	if got := s1.ownedHosts(); len(got) != 4 {
		t.Fatalf("expected sched-1 to own all 4 hosts initially, got %v", got)
	}
	return arb, s1, s2, &logMu, &pushLog
}

func assertCompleteDisjointOwnership(t *testing.T, s1Hosts, s2Hosts []string, want []string) {
	t.Helper()
	seen := make(map[string]string)
	for _, h := range s1Hosts {
		seen[h] = "sched-1"
	}
	for _, h := range s2Hosts {
		if prev, dup := seen[h]; dup {
			t.Fatalf("double ownership detected for host %q (%s and sched-2): s1=%v s2=%v", h, prev, s1Hosts, s2Hosts)
		}
		seen[h] = "sched-2"
	}
	for _, h := range want {
		if _, ok := seen[h]; !ok {
			t.Fatalf("unmonitored/dropped host %q: s1=%v s2=%v", h, s1Hosts, s2Hosts)
		}
	}
}

func TestArbiter_ResyncDaemon_MultiSchedulerSafetyAndRetry(t *testing.T) {
	allHosts := []string{"h1", "h2", "h3", "h4"}

	t.Run("resyncing losing scheduler while gaining scheduler push fails drops zero hosts", func(t *testing.T) {
		arb, s1, s2, _, _ := setupTwoSchedulerArbiter(t)

		// sched-2 comes up healthy (pings ok), but its /rpc/config push fails.
		s2.failPing.Store(false)
		s2.failPush.Store(true)
		// Run hysteresis ticks until sched-2 is promoted/active and attempts Phase 2a.
		for range 3 {
			arb.Reconcile(context.Background())
		}
		if len(s2.ownedHosts()) != 0 || len(s1.ownedHosts()) != 4 {
			t.Fatalf("expected sched-1 to retain all 4 hosts while sched-2 fails, got s1=%v s2=%v", s1.ownedHosts(), s2.ownedHosts())
		}

		// Admin triggers ResyncDaemon on the LOSING scheduler (sched-1).
		// Must NOT bypass Phase 2a->2b deferral or drop hosts from sched-1!
		res, err := arb.ResyncDaemon(context.Background(), "sched-1")
		if err == nil || res.OK {
			t.Fatalf("expected ResyncDaemon(sched-1) to fail/defer while gaining sched-2 fails, got res=%+v err=%v", res, err)
		}
		if !strings.Contains(res.Error, "deferred") {
			t.Fatalf("expected deferral error message, got %q", res.Error)
		}
		assertCompleteDisjointOwnership(t, s1.ownedHosts(), s2.ownedHosts(), allHosts)
		if len(s1.ownedHosts()) != 4 {
			t.Fatalf("sched-1 dropped hosts despite failed gainer! s1=%v s2=%v", s1.ownedHosts(), s2.ownedHosts())
		}
	})

	t.Run("resyncing gaining scheduler pushes gainer before loser with zero double ownership", func(t *testing.T) {
		arb, s1, s2, logMu, pushLog := setupTwoSchedulerArbiter(t)

		// Bring sched-2 healthy while failing its push so rebalance is pending.
		s2.failPing.Store(false)
		s2.failPush.Store(true)
		for range 3 {
			arb.Reconcile(context.Background())
		}

		// Clear push log, allow sched-2 push, and call ResyncDaemon on GAINING scheduler (sched-2).
		logMu.Lock()
		*pushLog = nil
		logMu.Unlock()
		s2.failPush.Store(false)

		res, err := arb.ResyncDaemon(context.Background(), "sched-2")
		if err != nil || !res.OK {
			t.Fatalf("ResyncDaemon(sched-2) failed: res=%+v err=%v", res, err)
		}
		assertCompleteDisjointOwnership(t, s1.ownedHosts(), s2.ownedHosts(), allHosts)
		if len(s1.ownedHosts()) == 0 || len(s2.ownedHosts()) == 0 {
			t.Fatalf("expected hosts split across both schedulers, got s1=%v s2=%v", s1.ownedHosts(), s2.ownedHosts())
		}

		logMu.Lock()
		order := slices.Clone(*pushLog)
		logMu.Unlock()
		if len(order) < 2 || order[0] != "sched-2" || order[1] != "sched-1" {
			t.Fatalf("expected gaining sched-2 pushed strictly BEFORE losing sched-1, got order=%v", order)
		}
	})

	t.Run("failed Phase 2b push to losing scheduler retries cleanly on next reconcile", func(t *testing.T) {
		arb, s1, s2, _, _ := setupTwoSchedulerArbiter(t)

		// Allow sched-2 to succeed in Phase 2a, while failing sched-1 in Phase 2b!
		s2.failPing.Store(false)
		s2.failPush.Store(false)
		s1.failPush.Store(true)
		for range 3 {
			arb.Reconcile(context.Background())
		}

		// Right now Phase 2a succeeded on sched-2, while Phase 2b failed on sched-1 -> transient overlap.
		if len(s2.ownedHosts()) == 0 {
			t.Fatalf("expected sched-2 to have gained hosts in Phase 2a, got %v", s2.ownedHosts())
		}
		if len(s1.ownedHosts()) != 4 {
			t.Fatalf("expected sched-1 still holding old 4 hosts after failed Phase 2b, got %v", s1.ownedHosts())
		}

		// Recover sched-1 and run a single normal Reconcile: needsPush (via hostsHash)
		// MUST detect sched-1's stale host set and push its reduced slice!
		s1.failPush.Store(false)
		arb.Reconcile(context.Background())

		assertCompleteDisjointOwnership(t, s1.ownedHosts(), s2.ownedHosts(), allHosts)
		if len(s1.ownedHosts()) == 4 {
			t.Fatalf("losing scheduler sched-1 was never retried (permanent double ownership): s1=%v s2=%v", s1.ownedHosts(), s2.ownedHosts())
		}
	})
}
