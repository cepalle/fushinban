// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestReactionner_HealthEndpointsUnauthenticated(t *testing.T) {
	d, err := New(Options{
		Name:   "react-health",
		Token:  "secret-token",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RoleReactionner): "react-role-tok",
			},
		},
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	h := d.Handler()

	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on unauthenticated %s, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestReactionner_OutboundRoleTokenGzipAndWaitMs(t *testing.T) {
	const (
		sharedTok = "shared-tok"
		reactTok  = "react-role-tok"
	)

	var (
		mu          sync.Mutex
		leaseTokens []string
		leaseWaits  []int
		submitToken string
		submitEnc   string
	)
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/actions/lease":
			var req rpc.LeaseActionsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			leaseTokens = append(leaseTokens, r.Header.Get(rpc.TokenHeader))
			leaseWaits = append(leaseWaits, req.WaitMs)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{})
		case "/rpc/actions/results":
			var req rpc.SubmitActionResultsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			submitToken = r.Header.Get(rpc.TokenHeader)
			submitEnc = r.Header.Get("Content-Encoding")
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sched.Close()

	sh, sp := hostPortOf(t, sched)
	ep := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Active: true}

	d, err := New(Options{
		Name:   "react-role",
		Token:  sharedTok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RoleReactionner): reactTok,
			},
		},
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	d.ApplyConfig(rpc.PushConfigRequest{
		Active: true,
		Peers:  rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{ep}},
	})

	d.leaseFrom(context.Background(), sched.URL, 8)

	// Send a large action result (>1 KiB) to verify GzipRequests: true compresses the body.
	hub := newSchedulerActionHub(d, context.Background(), context.Background(), actionQueueCapacity)
	hub.enqueue(sched.URL, domain.NotificationResult{
		RequestID: "gzip-act-1",
		HostName:  "web-01",
		Success:   true,
		Output:    strings.Repeat("notification detail line\n", 100),
	})
	hub.closeAndWait()

	// Tiny PollInterval (< 100ms) keeps WaitMs == 0.
	dFast, err := New(Options{
		Name:         "react-fast",
		Token:        sharedTok,
		PollInterval: 20 * time.Millisecond,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RoleReactionner): reactTok,
			},
		},
	})
	if err != nil {
		t.Fatalf("reactionner.New fast: %v", err)
	}
	dFast.ApplyConfig(rpc.PushConfigRequest{
		Active: true,
		Peers:  rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{ep}},
	})
	dFast.leaseFrom(context.Background(), sched.URL, 8)

	mu.Lock()
	defer mu.Unlock()
	if len(leaseTokens) != 2 || leaseTokens[0] != reactTok || leaseTokens[1] != reactTok {
		t.Fatalf("expected outbound reactionner role token %q, got %v", reactTok, leaseTokens)
	}
	if leaseWaits[0] <= 0 {
		t.Fatalf("expected positive WaitMs for 250ms PollInterval, got %d", leaseWaits[0])
	}
	if leaseWaits[1] != 0 {
		t.Fatalf("expected WaitMs=0 for 20ms PollInterval, got %d", leaseWaits[1])
	}
	if submitToken != reactTok {
		t.Fatalf("expected submit token %q, got %q", reactTok, submitToken)
	}
	if submitEnc != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip on large SubmitActionResults, got %q", submitEnc)
	}
}

func TestReactionner_OneShotRetriesOnPrunedScheduler(t *testing.T) {
	const tok = "react-oneshot-retry"
	var attempts atomic.Int32
	delivered := make(chan domain.NotificationResult, 1)

	schedPruned := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) <= 2 {
			rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "scheduler demoting"})
			return
		}
		var req rpc.SubmitActionResultsRequest
		_ = rpc.DecodeJSON(r, &req)
		if len(req.Results) > 0 {
			delivered <- req.Results[0]
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer schedPruned.Close()

	d, err := New(Options{
		Name:   "react-oneshot",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	// Use short backoffs in unit test to keep runtime snappy while exercising all retries.
	d.retryBackoffs = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 15 * time.Millisecond, 20 * time.Millisecond}

	hub := newSchedulerActionHub(d, context.Background(), context.Background(), actionQueueCapacity)
	hub.prune(map[string]bool{"http://127.0.0.1:1": true})

	if !hub.enqueue(schedPruned.URL, domain.NotificationResult{RequestID: "act-pruned-1", Success: true}) {
		t.Fatal("expected post-prune one-shot enqueue accepted")
	}

	select {
	case res := <-delivered:
		if res.RequestID != "act-pruned-1" {
			t.Fatalf("unexpected delivered result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retried one-shot action result")
	}
	hub.closeAndWait()

	if attempts.Load() != 3 {
		t.Fatalf("expected 3 one-shot attempts (1 initial + 2 retries), got %d", attempts.Load())
	}
	if d.Info().Stats.Errors != 0 {
		t.Fatalf("expected 0 errors after one-shot retry succeeded, got %d", d.Info().Stats.Errors)
	}
}
