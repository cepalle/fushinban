// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestLedger_ForgetsOnlyWhatNeverLeft(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	l := newLedger(clk)

	isNew, prev := l.receive("a")
	if !isNew || prev != nil {
		t.Fatal("first receipt must be new")
	}
	if isNew, prev = l.receive("a"); isNew || prev != nil {
		t.Fatal("an alert in progress must be ignored")
	}
	l.finish("a", domain.NotificationResult{NotSent: true})
	if isNew, _ = l.receive("a"); !isNew {
		t.Fatal("an alert that never left may be tried again")
	}
	l.finish("a", domain.NotificationResult{Error: "timeout"})
	if isNew, prev = l.receive("a"); isNew || prev == nil || prev.Error != "timeout" {
		t.Fatal("an ambiguous failure must be reported again, not resent")
	}

	l.receive("stuck")
	clk.Advance(ledgerTTL + time.Second)
	l.receive("b")
	if len(l.entries) != 2 {
		t.Fatalf("old finished entries must be dropped and running ones kept, got %v", l.entries)
	}
}

// The Scheduler offers the same alert on every poll, as it does when reports get lost. The
// Reactionner must send it once and keep reporting the outcome.
func TestReactionner_SameAlertOfferedAgainIsSentOnce(t *testing.T) {
	const tok = "ledger"
	var (
		reports   atomic.Int32
		mu        sync.Mutex
		instances = make(map[string]bool)
	)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/actions/lease":
			var req rpc.LeaseActionsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			instances[req.InstanceID] = true
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: []domain.NotificationRequest{{ID: "same", HostName: "h1"}}})
		case "/rpc/actions/results":
			reports.Add(1)
			w.WriteHeader(http.StatusConflict) // the report never gets through
		}
	})))
	defer sched.Close()

	notif := &blockingNotifier{started: make(chan string, 16), release: make(chan struct{})}
	close(notif.release)
	d, err := New(Options{Name: "r", Token: tok, MaxAlerts: 4, Notifier: notif, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	host, port := hostPortOf(t, sched)
	d.ApplyConfig(rpc.PushConfigRequest{
		Active: true,
		Peers:  rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{{Name: "s", Address: host, Port: port, Active: true}}},
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	for deadline := time.Now().Add(5 * time.Second); reports.Load() < 3 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if reports.Load() < 3 {
		t.Fatalf("the outcome was reported %d times, want it repeated", reports.Load())
	}
	if got := notif.sendCalls.Load(); got != 1 {
		t.Fatalf("the alert was sent %d times, want 1", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(instances) != 1 || instances[""] {
		t.Fatalf("instance IDs = %v, want one stable, non-empty ID", instances)
	}
}
