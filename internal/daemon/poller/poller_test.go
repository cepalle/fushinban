// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func hostPortOf(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	h, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("Atoi port: %v", err)
	}
	return h, port
}

func TestPoller_LeaseExecuteSubmitAndStats(t *testing.T) {
	const tok = "poller-secret"

	pending := []domain.CheckRequest{
		{
			ID:          "chk-1",
			ObjectType:  domain.ObjectHost,
			HostName:    "web-01",
			CommandLine: "builtin://check_dummy 0 OK - ping healthy | rtt=4ms;50;100;0",
			Timeout:     5 * time.Second,
			ScheduledAt: time.Now().UTC(),
			Realm:       "Europe",
			Scheduler:   "sched-eu",
		},
		{
			ID:          "chk-2",
			ObjectType:  domain.ObjectService,
			HostName:    "web-01",
			ServiceDesc: "HTTP",
			CommandLine: "builtin://check_dummy 2 CRITICAL - timeout",
			Timeout:     5 * time.Second,
			ScheduledAt: time.Now().UTC(),
			Realm:       "Europe",
			Scheduler:   "sched-eu",
		},
	}

	var (
		mu        sync.Mutex
		submitted = make(map[string]domain.CheckResult)
		wrongHits int
	)

	schedEU := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/checks/lease":
			var req rpc.LeaseChecksRequest
			if err := rpc.DecodeJSON(r, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			out := pending
			pending = nil
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{Checks: out})
		case "/rpc/checks/results":
			var req rpc.SubmitResultsRequest
			if err := rpc.DecodeJSON(r, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			for _, res := range req.Results {
				submitted[res.RequestID] = res
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	defer schedEU.Close()

	// Scheduler in another realm must be skipped by a Europe-scoped poller.
	schedUS := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		wrongHits++
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{})
	})))
	defer schedUS.Close()

	p := New(Options{
		Name:    "poller-eu",
		Realm:   "Europe",
		Address: "127.0.0.1",
		Port:    7771,
		Token:   tok,
		Workers: 4,
		Runner:  plugins.NewHybridRunner(),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	pollerSrv := httptest.NewServer(p.Handler())
	defer pollerSrv.Close()

	euHost, euPort := hostPortOf(t, schedEU)
	usHost, usPort := hostPortOf(t, schedUS)

	cli := rpc.NewClient(tok, 5*time.Second)
	if err := cli.PushConfig(context.Background(), pollerSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "hash-eu",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "Europe", Address: euHost, Port: euPort, Active: true},
				{Name: "sched-us", Role: domain.RoleScheduler, Realm: "US", Address: usHost, Port: usPort, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(submitted)
		mu.Unlock()
		if n == 2 && p.Info().Stats.ChecksInFlight == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("poller Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("poller shutdown timed out")
	}

	mu.Lock()
	defer mu.Unlock()
	if wrongHits != 0 {
		t.Fatalf("expected Europe poller to skip US scheduler, got %d requests", wrongHits)
	}
	r1, ok1 := submitted["chk-1"]
	if !ok1 || r1.ExitCode != 0 || r1.PollerName != "poller-eu" || len(r1.Perfdata) != 1 || r1.Perfdata[0].Label != "rtt" {
		t.Fatalf("unexpected chk-1 result: %+v ok=%v", r1, ok1)
	}
	r2, ok2 := submitted["chk-2"]
	if !ok2 || r2.ExitCode != 2 || !strings.Contains(r2.Output, "CRITICAL - timeout") || r2.PollerName != "poller-eu" {
		t.Fatalf("unexpected chk-2 result: %+v ok=%v", r2, ok2)
	}

	ping, err := cli.Ping(context.Background(), pollerSrv.URL)
	if err != nil {
		t.Fatalf("Ping poller: %v", err)
	}
	if ping.ConfigHash != "hash-eu" || ping.Stats.ChecksExecuted != 2 || ping.Stats.ChecksInFlight != 0 || ping.Stats.Errors != 0 {
		t.Fatalf("unexpected poller ping/stats: %+v", ping)
	}
}
