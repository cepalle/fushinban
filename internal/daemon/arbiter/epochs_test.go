// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

// fakeSatellite answers pings like the real daemons: with the epochs it last accepted.
type fakeSatellite struct {
	cfg domain.SatelliteConfig

	mu     sync.Mutex
	down   bool
	state  rpc.PingResponse
	pushes []rpc.PushConfigRequest
}

func newFakeSatellite(t *testing.T, name string, role domain.DaemonRole, realm string, spare bool) *fakeSatellite {
	t.Helper()
	f := &fakeSatellite{cfg: domain.SatelliteConfig{Name: name, Role: role, Realm: realm, Spare: spare}}
	f.state.BootID = "boot-1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			rpc.WriteJSON(w, http.StatusServiceUnavailable, nil)
			return
		}
		if r.URL.Path == "/rpc/ping" {
			rpc.WriteJSON(w, http.StatusOK, f.state)
			return
		}
		var req rpc.PushConfigRequest
		if err := rpc.DecodeJSON(r, &req); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if req.LeaderEpoch < f.state.LeaderEpoch || req.SchedulerEpoch < f.state.SchedulerEpoch {
			rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale epoch"})
			return
		}
		f.pushes = append(f.pushes, req)
		f.state.ConfigHash, f.state.LeaderEpoch, f.state.SchedulerEpoch = req.ConfigHash, req.LeaderEpoch, req.SchedulerEpoch
		f.state.NeedsConfig = false
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	t.Cleanup(srv.Close)
	f.cfg.Address, f.cfg.Port = hostPort(t, srv)
	return f
}

func (f *fakeSatellite) set(change func(f *fakeSatellite)) {
	f.mu.Lock()
	change(f)
	f.mu.Unlock()
}

// taken returns the pushes received since the last call.
func (f *fakeSatellite) taken() []rpc.PushConfigRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.pushes
	f.pushes = nil
	return out
}

func newEpochArbiter(t *testing.T, change func(*Options), sats ...*fakeSatellite) *Daemon {
	t.Helper()
	dir := t.TempDir()
	const cfg = `
define realm {
  realm_name All
  realm_members Lyon,Paris
  default 1
}
define realm {
  realm_name Lyon
}
define realm {
  realm_name Paris
}
define command {
  command_name chk
  command_line builtin://check_dummy 0 OK
}
define host {
  host_name lyon-1
  address 10.0.0.1
  realm Lyon
  check_command chk
}
define host {
  host_name paris-1
  address 10.0.0.2
  realm Paris
  check_command chk
}
`
	if err := os.WriteFile(filepath.Join(dir, "base.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Name: "arb", ConfigDir: dir, MaxMissed: 2, FailoverDrainDelay: 1,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, s := range sats {
		opts.Satellites = append(opts.Satellites, s.cfg)
	}
	if change != nil {
		change(&opts)
	}
	arb, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return arb
}

func TestArbiter_FailoverOnlyConcernsTheDaemonsInvolved(t *testing.T) {
	lyon := newFakeSatellite(t, "sched-lyon", domain.RoleScheduler, "Lyon", false)
	spare := newFakeSatellite(t, "sched-lyon-spare", domain.RoleScheduler, "Lyon", true)
	paris := newFakeSatellite(t, "sched-paris", domain.RoleScheduler, "Paris", false)
	poller := newFakeSatellite(t, "poller", domain.RolePoller, "All", false)
	arb := newEpochArbiter(t, nil, lyon, spare, paris, poller)
	ctx := context.Background()

	arb.Reconcile(ctx)
	for _, s := range []*fakeSatellite{lyon, spare, paris, poller} {
		if got := s.taken(); len(got) != 1 {
			t.Fatalf("%s got %d configurations at start, want 1", s.cfg.Name, len(got))
		}
	}
	arb.Reconcile(ctx)

	lyon.set(func(f *fakeSatellite) { f.down = true })
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	got := spare.taken()
	if len(got) != 1 || !got[0].Active || got[0].SchedulerEpoch != 2 || len(got[0].Slice.Hosts) != 1 || got[0].Slice.Hosts[0].Name != "lyon-1" {
		t.Fatalf("the spare must take over lyon-1 with a new epoch, got %+v", got)
	}
	if got := paris.taken(); len(got) != 0 {
		t.Fatalf("sched-paris is not concerned, but got %d configurations", len(got))
	}
	pollerPush := poller.taken()
	if len(pollerPush) != 1 {
		t.Fatalf("the poller must learn who to ask now, got %d configurations", len(pollerPush))
	}
	for _, ep := range pollerPush[0].Peers.Schedulers {
		if want := map[string]int64{"sched-lyon": 2, "sched-lyon-spare": 2, "sched-paris": 1}[ep.Name]; ep.SchedulerEpoch != want {
			t.Fatalf("epoch of %s = %d, want %d", ep.Name, ep.SchedulerEpoch, want)
		}
	}
}

func TestArbiter_SchedulerThatNobodyReplacesKeepsItsHosts(t *testing.T) {
	only := newFakeSatellite(t, "sched", domain.RoleScheduler, "All", false)
	poller := newFakeSatellite(t, "poller", domain.RolePoller, "All", false)
	arb := newEpochArbiter(t, nil, only, poller)
	ctx := context.Background()
	arb.Reconcile(ctx)
	only.taken()
	poller.taken()

	only.set(func(f *fakeSatellite) { f.down = true })
	for range 4 {
		arb.Reconcile(ctx)
	}
	for _, req := range poller.taken() {
		if len(req.Peers.Schedulers) != 1 || !req.Peers.Schedulers[0].Active {
			t.Fatalf("pollers must keep asking the only scheduler, got %+v", req.Peers.Schedulers)
		}
	}

	only.set(func(f *fakeSatellite) { f.down = false })
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	got := only.taken()
	if len(got) != 1 || !got[0].Active || got[0].SchedulerEpoch != 1 {
		t.Fatalf("a reachable again scheduler must not be stopped, got %+v", got)
	}
}

func TestArbiter_GivesHostsAgainToASchedulerThatLostThem(t *testing.T) {
	a := newFakeSatellite(t, "sched-lyon", domain.RoleScheduler, "Lyon", false)
	b := newFakeSatellite(t, "sched-paris", domain.RoleScheduler, "Paris", false)
	arb := newEpochArbiter(t, nil, a, b)
	ctx := context.Background()
	arb.Reconcile(ctx)
	a.taken()
	b.taken()

	a.set(func(f *fakeSatellite) { f.state.NeedsConfig = true })
	arb.Reconcile(ctx)
	if got := a.taken(); len(got) != 1 || got[0].SchedulerEpoch != 2 {
		t.Fatalf("sched-lyon asked for its hosts, got %+v", got)
	}
	// The database knows more recent epochs than this Arbiter.
	a.set(func(f *fakeSatellite) { f.state.SchedulerEpoch = 40 })
	arb.Reconcile(ctx)
	if got := a.taken(); len(got) != 1 || got[0].SchedulerEpoch != 41 {
		t.Fatalf("expected epoch 41, got %+v", got)
	}
	arb.Reconcile(ctx)
	if na, nb := len(a.taken()), len(b.taken()); na+nb != 0 {
		t.Fatalf("nothing changed, but %d and %d configurations were sent", na, nb)
	}
}

func TestArbiter_NewLeaderContinuesAboveKnownEpochs(t *testing.T) {
	ctx := context.Background()
	t.Run("from the database", func(t *testing.T) {
		st := newHAMemoryStore()
		if _, err := st.TakeOverAlerts(ctx, domain.AlertOwner{ID: "gone/1", LeaderEpoch: 1, SchedulerEpoch: 12}, map[string]int64{"lyon-1": 0}); err != nil {
			t.Fatal(err)
		}
		sched := newFakeSatellite(t, "sched", domain.RoleScheduler, "All", false)
		newEpochArbiter(t, func(o *Options) { o.Store = st }, sched).Reconcile(ctx)
		if got := sched.taken(); len(got) != 1 || got[0].SchedulerEpoch != 13 {
			t.Fatalf("expected epoch 13, got %+v", got)
		}
	})
	t.Run("from the satellites", func(t *testing.T) {
		sched := newFakeSatellite(t, "sched", domain.RoleScheduler, "All", false)
		sched.state.LeaderEpoch, sched.state.SchedulerEpoch, sched.state.ConfigHash = 6, 9, "before"
		newEpochArbiter(t, nil, sched).Reconcile(ctx)
		if got := sched.taken(); len(got) != 1 || got[0].LeaderEpoch != 6 || got[0].SchedulerEpoch != 10 {
			t.Fatalf("expected epochs 6 and 10, got %+v", got)
		}
	})
}

func TestArbiter_SoleSchedulerIsOnlyPromisedWhenCertain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		single bool
		spare  bool
		want   bool
	}{
		{"single instance", true, false, true},
		{"another installation may use the database", false, false, false},
		{"there is a spare", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sched := newFakeSatellite(t, "sched", domain.RoleScheduler, "All", false)
			sats := []*fakeSatellite{sched}
			if tc.spare {
				sats = append(sats, newFakeSatellite(t, "spare", domain.RoleScheduler, "All", true))
			}
			newEpochArbiter(t, func(o *Options) { o.SingleInstance, o.Store = tc.single, memory.New() }, sats...).Reconcile(context.Background())
			if got := sched.taken(); len(got) != 1 || got[0].SoleScheduler != tc.want {
				t.Fatalf("got %+v, want SoleScheduler=%v", got, tc.want)
			}
		})
	}
}
