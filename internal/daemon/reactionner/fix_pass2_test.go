// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestReactionner_PushConfigTracksConfigGenAndPrune(t *testing.T) {
	d, err := New(Options{
		Name:   "react-gen",
		Token:  "tok",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	hub := newSchedulerActionHub(d, context.Background(), context.Background(), 8)
	d.flusher.Store(hub)
	defer hub.closeAndWait()

	hub.enqueue("http://127.0.0.1:7772", domain.NotificationResult{RequestID: "a1"})
	if !hub.HasQueue("http://127.0.0.1:7772") {
		t.Fatal("expected queue for s1")
	}

	body, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:  "h1",
		Active:      true,
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{
				Name: "s1", Role: domain.RoleScheduler, Address: "127.0.0.1", Port: 7772, Active: true, SchedulerEpoch: 3,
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
	if !hub.HasQueue("http://127.0.0.1:7772") {
		t.Fatal("expected s1 queue preserved")
	}
	if d.peers.LeaderEpoch() != 1 || d.peers.SchedulerEpoch() != 3 {
		t.Fatalf("expected leaderEpoch=1 schedulerEpoch=3, got leader=%d sched=%d", d.peers.LeaderEpoch(), d.peers.SchedulerEpoch())
	}
	if !d.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h2", Active: true, LeaderEpoch: 2}) {
		t.Fatal("expected LeaderEpoch=2 config accepted")
	}
	if hub.HasQueue("http://127.0.0.1:7772") {
		t.Fatal("expected s1 queue pruned after removal from active schedulers")
	}
}
