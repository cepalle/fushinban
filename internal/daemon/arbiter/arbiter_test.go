// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func hostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	addr := srv.Listener.Addr().String()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, _ := strconv.Atoi(p)
	return h, port
}

func TestArbiter_DispatchFailoverAndHotReload(t *testing.T) {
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
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(cfgPath, []byte(validCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	makeSat := func(name string, activeOut *bool, hashOut *string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/rpc/ping" {
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info:       domain.DaemonInfo{Name: name, Role: domain.RoleScheduler, Realm: "All", Healthy: true},
					ConfigHash: *hashOut,
				})
				return
			}
			if r.URL.Path == "/rpc/config" {
				var req rpc.PushConfigRequest
				_ = rpc.DecodeJSON(r, &req)
				*activeOut = req.Active
				*hashOut = req.ConfigHash
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
	}

	var pActive, sActive bool
	var pHash, sHash string
	primary := makeSat("sched-1", &pActive, &pHash)
	spare := makeSat("sched-spare", &sActive, &sHash)
	defer spare.Close()

	ph, pp := hostPort(t, primary)
	sh, sp := hostPort(t, spare)

	arb, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: tmp,
		MaxMissed: 2,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: ph, Port: pp, Spare: false},
			{Name: "sched-spare", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Spare: true},
		},
	})
	if err != nil {
		t.Fatalf("New arbiter: %v", err)
	}

	ctx := context.Background()
	arb.Reconcile(ctx)
	if !pActive || sActive {
		t.Fatalf("expected primary active and spare inactive, got p=%v s=%v", pActive, sActive)
	}

	// Kill primary -> after MaxMissed reconciles, spare must be promoted automatically.
	primary.Close()
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	if !sActive {
		t.Fatalf("expected spare scheduler to take over after primary failure")
	}

	// Bad reload must fail without corrupting active config hash.
	oldHash := arb.Topology().ConfigHash
	if err := os.WriteFile(cfgPath, []byte("define host { host_name broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := arb.Reload(ctx); err == nil {
		t.Fatal("expected bad reload to return error")
	}
	if arb.Topology().ConfigHash != oldHash {
		t.Fatalf("expected config hash preserved across failed reload")
	}
	_ = time.Second
}
