// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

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

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestPoller_HealthEndpointsUnauthenticated(t *testing.T) {
	d, err := New(Options{
		Name:   "poller-health",
		Token:  "secret-token",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RolePoller): "poller-role-tok",
			},
		},
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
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

func TestPoller_OutboundRoleTokenAndWaitMsHint(t *testing.T) {
	const (
		sharedTok = "shared-tok"
		pollerTok = "poller-role-tok"
	)

	var (
		mu          sync.Mutex
		gotTokens   []string
		gotWaitMs   []int
		gotLeaseReq atomic.Int32
	)
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/checks/lease" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req rpc.LeaseChecksRequest
		_ = rpc.DecodeJSON(r, &req)
		mu.Lock()
		gotTokens = append(gotTokens, r.Header.Get(rpc.TokenHeader))
		gotWaitMs = append(gotWaitMs, req.WaitMs)
		mu.Unlock()
		gotLeaseReq.Add(1)
		rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{})
	}))
	defer sched.Close()

	sh, sp := hostPortOf(t, sched)
	ep := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Active: true}

	// Default PollInterval (200ms >= 100ms) sends per-role token and non-zero WaitMs.
	d, err := New(Options{
		Name:   "poller-role",
		Token:  sharedTok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RolePoller): pollerTok,
			},
		},
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	d.ApplyConfig(rpc.PushConfigRequest{
		Active: true,
		Peers:  rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{ep}},
	})

	d.leaseFrom(context.Background(), sched.URL, 8)

	// Tiny PollInterval (25ms < 100ms) keeps WaitMs == 0 so fast unit tests stay instant.
	dFast, err := New(Options{
		Name:         "poller-fast",
		Token:        sharedTok,
		PollInterval: 25 * time.Millisecond,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RolePoller): pollerTok,
			},
		},
	})
	if err != nil {
		t.Fatalf("poller.New fast: %v", err)
	}
	dFast.ApplyConfig(rpc.PushConfigRequest{
		Active: true,
		Peers:  rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{ep}},
	})
	dFast.leaseFrom(context.Background(), sched.URL, 8)

	if gotLeaseReq.Load() != 2 {
		t.Fatalf("expected 2 lease requests, got %d", gotLeaseReq.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if gotTokens[0] != pollerTok || gotTokens[1] != pollerTok {
		t.Fatalf("expected outbound per-role token %q, got %v", pollerTok, gotTokens)
	}
	if gotWaitMs[0] <= 0 {
		t.Fatalf("expected positive WaitMs for 200ms PollInterval, got %d", gotWaitMs[0])
	}
	if gotWaitMs[1] != 0 {
		t.Fatalf("expected WaitMs=0 for 25ms test PollInterval, got %d", gotWaitMs[1])
	}
}
