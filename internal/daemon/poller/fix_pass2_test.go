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
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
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

	// Pushing a newer config without s1 prunes its queue; a stale leader epoch is rejected.
	if !d.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h2", Active: true, LeaderEpoch: 2}) {
		t.Fatal("expected LeaderEpoch=2 config accepted")
	}
	if hub.HasQueue("http://127.0.0.1:7771") {
		t.Fatal("expected s1 queue pruned after removal from active schedulers")
	}
	if d.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h1", Active: true, LeaderEpoch: 1}) {
		t.Fatal("expected stale LeaderEpoch=1 config rejected")
	}
}

// When the Scheduler of a spooled batch was replaced, every active one gets the batch, once.
func TestDrainSpool_GivesTheBatchToEveryNewScheduler(t *testing.T) {
	var got [2]int
	var down atomic.Bool
	down.Store(true)
	var peers []rpc.PeerEndpoint
	for i := range got {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpc.SubmitResultsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Replayed || len(req.Results) != 1 {
				t.Errorf("request %+v, %v, want one replayed result", req, err)
			}
			if i == 1 && down.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			got[i]++
			rpc.WriteOK(w)
		}))
		defer srv.Close()
		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil {
			t.Fatal(err)
		}
		peers = append(peers, rpc.PeerEndpoint{Name: "s" + u.Port(), Role: domain.RoleScheduler, Address: u.Hostname(), Port: port, Active: true})
	}
	d, err := New(Options{Name: "p", Token: "tok", SpoolDir: t.TempDir(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if !d.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h1", Active: true, LeaderEpoch: 1, Peers: rpc.PeerDirectory{Schedulers: peers}}) {
		t.Fatal("the configuration was refused")
	}
	if err := d.spool.Push("http://127.0.0.1:1", []domain.CheckResult{{RequestID: "chk-1", HostName: "h"}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := d.DrainSpoolOnce(t.Context()); err == nil || d.spool.Pending() != 1 {
			t.Fatalf("err = %v, %d pending: a Scheduler does not answer, the batch must stay", err, d.spool.Pending())
		}
	}
	down.Store(false)
	if n, err := d.DrainSpoolOnce(t.Context()); err != nil || n != 1 || d.spool.Pending() != 0 {
		t.Fatalf("replayed %d, %v, %d pending", n, err, d.spool.Pending())
	}
	if got != [2]int{1, 1} {
		t.Fatalf("the Schedulers got the batch %v times, want once each", got)
	}
}
