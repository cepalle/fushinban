// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

// A scheduled source reaches the addresses that the configuration allows, and no other one.
func TestScheduledCollectorsFollowTheDiscoveryPolicy(t *testing.T) {
	inventory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"host_name":"web-1","address":"10.0.0.1"}]`))
	}))
	defer inventory.Close()
	arb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Path {
		case "/rpc/ping":
			body = map[string]any{"info": map[string]any{"name": "arbiter-1", "role": "arbiter", "active": true}, "config_hash": "h1"}
		case "/rpc/config-objects":
			body = map[string]any{"collector_sources": []domain.CollectorSource{
				{Name: "cmdb", SourceType: "http_json", Address: inventory.URL, Enabled: true, Interval: time.Hour},
			}}
		default:
			body = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer arb.Close()

	for name, tc := range map[string]struct {
		policy netguard.Policy
		status string
	}{
		"default": {netguard.Policy{}, "error"},
		"allowed": {netguard.Policy{AllowLoopback: true}, "ok"},
	} {
		st := memory.New()
		d, err := New(Options{Name: "broker-1", ArbiterURL: arb.URL, Store: st, DiscoveryPolicy: tc.policy})
		if err != nil {
			t.Fatal(err)
		}
		d.configHash = "h1"
		if err := d.RunDueCollectorsOnce(t.Context(), time.Now(), nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		runs, err := st.ListCollectorRuns(t.Context(), "cmdb", 10)
		if err != nil || len(runs) != 1 || runs[0].Status != tc.status {
			t.Errorf("%s: runs = %+v, %v, want one %q", name, runs, err, tc.status)
		}
		st.Close()
	}
}
