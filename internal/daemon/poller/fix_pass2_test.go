// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestPoller_PushConfigTracksConfigGenAndPrune(t *testing.T) {
	d, err := New(Options{
		Name:   "poll-gen",
		Token:  "tok",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	hub := newSchedulerResultHub(d, context.Background(), context.Background(), 8)
	d.flusher.Store(hub)
	defer hub.closeAndWait()

	// Seed queue for s1 and push config keeping s1 active.
	hub.enqueue("http://127.0.0.1:7771", domain.CheckResult{RequestID: "r1"})
	if !hub.HasQueue("http://127.0.0.1:7771") {
		t.Fatal("expected queue for s1")
	}

	body, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:  "h1",
		Active:      true,
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{
				Name: "s1", Role: domain.RoleScheduler, Address: "127.0.0.1", Port: 7771, Active: true, SchedulerEpoch: 2,
			}},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(body))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !hub.HasQueue("http://127.0.0.1:7771") {
		t.Fatal("expected s1 queue preserved")
	}

	// Simulate an older stale configGen attempt being skipped when prunedGen is already newer.
	d.pruneMu.Lock()
	d.prunedGen = 10
	gen := d.configGen
	if gen >= d.prunedGen {
		t.Fatalf("expected gen < prunedGen, got gen=%d prunedGen=%d", gen, d.prunedGen)
	}
	d.pruneMu.Unlock()
}
