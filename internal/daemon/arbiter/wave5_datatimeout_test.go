// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestWave5_EffectiveSatelliteTimeout(t *testing.T) {
	if got := effectiveSatelliteTimeout(3*time.Second, 0); got != 3*time.Second {
		t.Fatalf("got %v want 3s", got)
	}
	if got := effectiveSatelliteTimeout(3*time.Second, 750*time.Millisecond); got != 750*time.Millisecond {
		t.Fatalf("got %v want 750ms", got)
	}
}

func TestWave5_PingRespectsSatelliteDataTimeout(t *testing.T) {
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(400 * time.Millisecond):
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: domain.DaemonInfo{Name: "poller-slow", Role: domain.RolePoller, Healthy: true}})
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()

	u, err := url.Parse(slowSrv.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	port, _ := strconv.Atoi(u.Port())

	d, err := New(Options{
		Name:      "arbiter-to-test",
		ConfigDir: t.TempDir(),
		Address:   "127.0.0.1",
		Port:      7770,
		Satellites: []domain.SatelliteConfig{
			{
				Name:        "poller-slow",
				Role:        domain.RolePoller,
				Realm:       "All",
				Address:     u.Hostname(),
				Port:        port,
				DataTimeout: 60 * time.Millisecond,
			},
		},
	})
	if err != nil {
		t.Fatalf("arbiter.New: %v", err)
	}

	start := time.Now()
	outcomes := d.pingPeers(context.Background())
	elapsed := time.Since(start)
	if len(outcomes) != 1 || outcomes[0].err == nil {
		t.Fatalf("expected timeout error for poller-slow, got %+v", outcomes)
	}
	if elapsed >= 350*time.Millisecond {
		t.Fatalf("ping did not honor satellite DataTimeout=60ms; elapsed=%v", elapsed)
	}
}

func TestWave5_BrokersManagingArbiters(t *testing.T) {
	sats := map[string]satState{
		"broker-a": {cfg: domain.SatelliteConfig{Name: "broker-a", Role: domain.RoleBroker, ManageArbiters: true}},
		"broker-b": {cfg: domain.SatelliteConfig{Name: "broker-b", Role: domain.RoleBroker, ManageArbiters: false}},
		"poller-1": {cfg: domain.SatelliteConfig{Name: "poller-1", Role: domain.RolePoller, ManageArbiters: true}},
	}
	got := brokersManagingArbiters(sats)
	if len(got) != 1 || got[0] != "broker-a" {
		t.Fatalf("got %v want [broker-a]", got)
	}
}
