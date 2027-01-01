// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/store/memory"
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

func TestRunDueCollectorsOnce_ShortCircuitsWhenNoneDueAndUsesBulkFilesRPC(t *testing.T) {
	var filesListCalls, filesBulkCalls, filesPerPathCalls atomic.Int32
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
		case "/rpc/files":
			if r.URL.Query().Get("path") != "" {
				filesPerPathCalls.Add(1)
				body = domain.ConfigFileEntry{Path: r.URL.Query().Get("path"), Content: "define host { host_name x }"}
			} else {
				filesListCalls.Add(1)
				if r.URL.Query().Get("include_content") == "true" {
					filesBulkCalls.Add(1)
				}
				body = map[string]any{"files": []domain.ConfigFileEntry{
					{Path: "hosts.cfg", Content: "define host { host_name existing }", SHA256: "abc", Size: 34},
				}}
			}
		default:
			body = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer arb.Close()

	st := memory.New()
	defer st.Close()
	d, err := New(Options{Name: "broker-1", ArbiterURL: arb.URL, Store: st, DiscoveryPolicy: netguard.Policy{AllowLoopback: true}})
	if err != nil {
		t.Fatal(err)
	}
	d.configHash = "h1"

	now := time.Now().UTC()
	// 1. Source is due -> fetches all files in ONE bulk RPC with zero per-file GETs.
	if err := d.RunDueCollectorsOnce(t.Context(), now, nil); err != nil {
		t.Fatalf("first RunDueCollectorsOnce: %v", err)
	}
	if filesBulkCalls.Load() != 1 || filesPerPathCalls.Load() != 0 {
		t.Fatalf("expected 1 bulk /rpc/files?include_content=true and 0 per-file GETs, got list=%d bulk=%d perPath=%d",
			filesListCalls.Load(), filesBulkCalls.Load(), filesPerPathCalls.Load())
	}

	// 2. Source is NOT due yet -> short-circuits with ZERO /rpc/files calls.
	if err := d.RunDueCollectorsOnce(t.Context(), now.Add(5*time.Minute), nil); err != nil {
		t.Fatalf("second RunDueCollectorsOnce: %v", err)
	}
	if filesListCalls.Load() != 1 || filesPerPathCalls.Load() != 0 {
		t.Fatalf("expected zero additional /rpc/files calls when no source is due, got list=%d perPath=%d",
			filesListCalls.Load(), filesPerPathCalls.Load())
	}
}
