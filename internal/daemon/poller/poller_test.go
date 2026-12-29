// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

func TestPoller_FailClosedTLS(t *testing.T) {
	_, err := New(Options{
		Name:   "poller-tls-fail",
		Token:  "tok",
		TLS:    rpc.TLSConfig{CertFile: "/nonexistent/cert.pem", KeyFile: "/nonexistent/key.pem"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected poller.New to fail closed with invalid TLS config, got nil error")
	}

	_, err = New(Options{
		Name:   "poller-tls-ca-fail",
		Token:  "tok",
		TLS:    rpc.TLSConfig{CAFile: "/nonexistent/ca.pem"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected poller.New to fail closed with missing CA file, got nil error")
	}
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
		seenRoles []string
	)

	schedEU := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenRoles = append(seenRoles, r.Header.Get(rpc.RoleHeader))
		mu.Unlock()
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

	p, err := New(Options{
		Name:    "poller-eu",
		Realm:   "Europe",
		Address: "127.0.0.1",
		Port:    7771,
		Token:   tok,
		Workers: 4,
		Runner:  plugins.NewHybridRunner(),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	pollerSrv := httptest.NewServer(p.Handler())
	defer pollerSrv.Close()

	euHost, euPort := hostPortOf(t, schedEU)
	usHost, usPort := hostPortOf(t, schedUS)

	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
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
	if len(seenRoles) == 0 {
		t.Fatal("expected at least one RPC call to sched-eu")
	}
	for _, role := range seenRoles {
		if role != "poller" {
			t.Fatalf("expected X-Shinken-Role=poller, got %q", role)
		}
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

func TestPoller_PerSchedulerFlushIsolation(t *testing.T) {
	const tok = "poller-iso-tok"

	releaseSlow := make(chan struct{})
	slowHit := make(chan struct{}, 1)
	fastGot := make(chan domain.CheckResult, 4)

	var (
		mu         sync.Mutex
		slowLeased bool
		fastLeased bool
	)

	schedSlow := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/checks/lease":
			mu.Lock()
			var out []domain.CheckRequest
			if !slowLeased {
				slowLeased = true
				out = []domain.CheckRequest{{
					ID:          "slow-1",
					ObjectType:  domain.ObjectHost,
					HostName:    "slow-host",
					CommandLine: "builtin://check_dummy 0 OK",
					Timeout:     2 * time.Second,
				}}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{Checks: out})
		case "/rpc/checks/results":
			select {
			case slowHit <- struct{}{}:
			default:
			}
			select {
			case <-releaseSlow:
			case <-r.Context().Done():
			}
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer schedSlow.Close()

	schedFast := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/checks/lease":
			mu.Lock()
			var out []domain.CheckRequest
			if !fastLeased {
				fastLeased = true
				out = []domain.CheckRequest{{
					ID:          "fast-1",
					ObjectType:  domain.ObjectHost,
					HostName:    "fast-host",
					CommandLine: "builtin://check_dummy 0 OK - fast",
					Timeout:     2 * time.Second,
				}}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{Checks: out})
		case "/rpc/checks/results":
			var req rpc.SubmitResultsRequest
			if err := rpc.DecodeJSON(r, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, res := range req.Results {
				fastGot <- res
			}
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer schedFast.Close()

	p, err := New(Options{
		Name:         "poller-iso",
		Token:        tok,
		Workers:      4,
		DrainTimeout: 300 * time.Millisecond,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	pollerSrv := httptest.NewServer(p.Handler())
	defer pollerSrv.Close()

	sh, sp := hostPortOf(t, schedSlow)
	fh, fp := hostPortOf(t, schedFast)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), pollerSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "iso-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-slow", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Active: true},
				{Name: "sched-fast", Role: domain.RoleScheduler, Realm: "All", Address: fh, Port: fp, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	// Wait for slow scheduler's flusher to block on /rpc/checks/results.
	select {
	case <-slowHit:
	case <-time.After(3 * time.Second):
		cancel()
		close(releaseSlow)
		t.Fatal("slow scheduler never received SubmitResults")
	}

	// Healthy fast scheduler MUST still receive its results promptly while schedSlow is blocked.
	select {
	case res := <-fastGot:
		if res.RequestID != "fast-1" || res.ExitCode != 0 {
			t.Fatalf("unexpected fast result: %+v", res)
		}
	case <-time.After(1 * time.Second):
		cancel()
		close(releaseSlow)
		t.Fatal("healthy scheduler was head-of-line blocked by slow scheduler")
	}

	// Cancel Run while schedSlow is still blocked and verify shutdown returns cleanly within flush grace.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("poller Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		close(releaseSlow)
		t.Fatal("poller shutdown hung on slow scheduler")
	}
	close(releaseSlow)
}

type blockingRunner struct {
	started   chan string
	release   chan struct{}
	abortCode int
	execCalls atomic.Int64
}

func (r *blockingRunner) Execute(ctx context.Context, req domain.CheckRequest) domain.CheckResult {
	r.execCalls.Add(1)
	if r.started != nil {
		select {
		case r.started <- req.ID:
		default:
		}
	}
	select {
	case <-r.release:
		return domain.CheckResult{
			RequestID:  req.ID,
			ObjectType: req.ObjectType,
			HostName:   req.HostName,
			ExitCode:   0,
			Output:     "OK - completed before drain",
			CheckTime:  time.Now().UTC(),
		}
	case <-ctx.Done():
		return domain.CheckResult{
			RequestID:  req.ID,
			ObjectType: req.ObjectType,
			HostName:   req.HostName,
			ExitCode:   r.abortCode,
			Output:     "CRITICAL - aborted by context cancel",
			Error:      ctx.Err().Error(),
			CheckTime:  time.Now().UTC(),
		}
	}
}

func TestPoller_GracefulDrain_CompletesInFlightAndDiscardsQueued(t *testing.T) {
	const tok = "poller-drain-ok"

	var (
		mu        sync.Mutex
		submitted []domain.CheckResult
		leased    bool
	)

	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/checks/lease":
			mu.Lock()
			var out []domain.CheckRequest
			if !leased {
				leased = true
				// 1 worker -> chk-1 runs immediately, chk-2 sits queued in jobs.
				out = []domain.CheckRequest{
					{ID: "chk-1", ObjectType: domain.ObjectHost, HostName: "h1", CommandLine: "dummy", Timeout: 5 * time.Second},
					{ID: "chk-2", ObjectType: domain.ObjectHost, HostName: "h2", CommandLine: "dummy", Timeout: 5 * time.Second},
				}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{Checks: out})
		case "/rpc/checks/results":
			var req rpc.SubmitResultsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			submitted = append(submitted, req.Results...)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer sched.Close()

	runner := &blockingRunner{
		started:   make(chan string, 4),
		release:   make(chan struct{}),
		abortCode: 2,
	}
	p, err := New(Options{
		Name:         "poller-drain",
		Token:        tok,
		Workers:      1,
		DrainTimeout: 2 * time.Second,
		Runner:       runner,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	pollerSrv := httptest.NewServer(p.Handler())
	defer pollerSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), pollerSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "drain-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	// Wait until chk-1 is in-flight.
	select {
	case id := <-runner.started:
		if id != "chk-1" {
			t.Fatalf("expected chk-1 to start first, got %q", id)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for chk-1 to start")
	}

	// Trigger SIGTERM shutdown while chk-1 is running and chk-2 is queued in jobs.
	cancel()
	time.Sleep(60 * time.Millisecond)
	// Allow chk-1 to complete cleanly within DrainTimeout.
	close(runner.release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("poller Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("poller drain timed out")
	}

	if got := runner.execCalls.Load(); got != 1 {
		t.Fatalf("expected queued chk-2 to be discarded without executing; got %d executions", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(submitted) != 1 || submitted[0].RequestID != "chk-1" || submitted[0].ExitCode != 0 {
		t.Fatalf("expected only cleanly-finished chk-1 submitted, got %+v", submitted)
	}
}

func TestPoller_GracefulDrain_NeverSubmitsAbortedProbeOnTimeout(t *testing.T) {
	const tok = "poller-drain-abort"

	var (
		mu        sync.Mutex
		submitted []domain.CheckResult
		leased    bool
	)

	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/checks/lease":
			mu.Lock()
			var out []domain.CheckRequest
			if !leased {
				leased = true
				out = []domain.CheckRequest{
					{ID: "stuck-1", ObjectType: domain.ObjectHost, HostName: "stuck-host", CommandLine: "dummy", Timeout: 10 * time.Second},
				}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{Checks: out})
		case "/rpc/checks/results":
			var req rpc.SubmitResultsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			submitted = append(submitted, req.Results...)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer sched.Close()

	runner := &blockingRunner{
		started:   make(chan string, 2),
		release:   make(chan struct{}), // never released; aborted only by execCancel
		abortCode: 2,                   // would be a fake CRITICAL if submitted!
	}
	p, err := New(Options{
		Name:         "poller-abort",
		Token:        tok,
		Workers:      2,
		DrainTimeout: 120 * time.Millisecond,
		Runner:       runner,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	pollerSrv := httptest.NewServer(p.Handler())
	defer pollerSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), pollerSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "abort-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	select {
	case <-runner.started:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for stuck-1 to start")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("poller Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("poller abort drain timed out")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(submitted) != 0 {
		t.Fatalf("expected ZERO results submitted for shutdown-aborted probe (no fake CRITICALs), got %+v", submitted)
	}
	info := p.Info()
	if info.Stats.ChecksInFlight != 0 || info.Stats.ChecksExecuted != 0 {
		t.Fatalf("unexpected stats after aborted drain: %+v", info.Stats)
	}
}

func TestPoller_FairRotatingSlotDivision(t *testing.T) {
	// Unit verification of distributeSlots invariant across edge cases.
	for _, tc := range []struct {
		freeSlots, workers, n int
	}{
		{freeSlots: 1, workers: 8, n: 4},
		{freeSlots: 2, workers: 8, n: 5},
		{freeSlots: 7, workers: 8, n: 3},
		{freeSlots: 100, workers: 16, n: 2},
	} {
		totals := make([]int, tc.n)
		for tick := uint64(0); tick < uint64(tc.n); tick++ {
			q := distributeSlots(tc.freeSlots, tc.workers, tc.n, tick)
			sum := 0
			for i, v := range q {
				if v < 0 || v > tc.workers {
					t.Fatalf("invalid quota %d for %+v", v, tc)
				}
				sum += v
				totals[i] += v
			}
			if sum > tc.freeSlots {
				t.Fatalf("over-leased: sum=%d > freeSlots=%d for %+v (quotas=%v)", sum, tc.freeSlots, tc, q)
			}
		}
		// Over exactly n ticks, every scheduler must receive identical total capacity.
		for i := 1; i < tc.n; i++ {
			if totals[i] != totals[0] {
				t.Fatalf("unfair rotation across %d ticks for %+v: totals=%v", tc.n, tc, totals)
			}
		}
	}

	// End-to-end pollOnce verification across 3 schedulers with freeSlots=2 (< len(targets)).
	const tok = "poller-slot-tok"
	var (
		mu        sync.Mutex
		tickSum   int
		hitCounts = make([]int, 3)
	)
	servers := make([]*httptest.Server, 3)
	endpoints := make([]rpc.PeerEndpoint, 3)
	for i := range servers {
		idx := i
		servers[i] = httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpc.LeaseChecksRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			tickSum += req.Max
			hitCounts[idx] += req.Max
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{})
		})))
		defer servers[i].Close()
		h, p := hostPortOf(t, servers[i])
		endpoints[i] = rpc.PeerEndpoint{
			Name: "sched-" + strconv.Itoa(i), Role: domain.RoleScheduler, Realm: "All", Address: h, Port: p, Active: true,
		}
	}

	d, err := New(Options{
		Name:    "poller-slots",
		Token:   tok,
		Workers: 4,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	d.mu.Lock()
	d.active = true
	d.schedulers = endpoints
	d.mu.Unlock()

	// Channel capacity 4 with 2 occupied -> freeSlots == 2 across 3 schedulers.
	jobs := make(chan job, 4)
	jobs <- job{schedURL: "dummy"}
	jobs <- job{schedURL: "dummy"}

	for tick := 0; tick < 3; tick++ {
		mu.Lock()
		tickSum = 0
		mu.Unlock()
		d.pollOnce(context.Background(), jobs)
		mu.Lock()
		if tickSum != 2 {
			mu.Unlock()
			t.Fatalf("tick %d: expected total leased max == 2 (<= freeSlots), got %d", tick, tickSum)
		}
		mu.Unlock()
	}

	mu.Lock()
	defer mu.Unlock()
	for _, c := range hitCounts {
		if c != 2 {
			t.Fatalf("expected fair rotation (each scheduler gets 2 total across 3 ticks), got %v", hitCounts)
		}
	}
}

type spyArgsRunner struct {
	mu           sync.Mutex
	executeCalls int
	argsCalls    int
	lastArgv     []string
	lastTimeout  time.Duration
}

func (s *spyArgsRunner) Execute(_ context.Context, req domain.CheckRequest) domain.CheckResult {
	s.mu.Lock()
	s.executeCalls++
	s.mu.Unlock()
	return domain.CheckResult{RequestID: req.ID, ExitCode: 0, Output: "via Execute"}
}

func (s *spyArgsRunner) ExecuteArgs(_ context.Context, argv []string, timeout time.Duration) domain.CheckResult {
	s.mu.Lock()
	s.argsCalls++
	s.lastArgv = append([]string(nil), argv...)
	s.lastTimeout = timeout
	s.mu.Unlock()
	return domain.CheckResult{
		ExitCode: 0,
		Output:   "via ExecuteArgs: " + strings.Join(argv, "|"),
	}
}

func TestPoller_CommandArgsWired(t *testing.T) {
	spy := &spyArgsRunner{}
	d, err := New(Options{
		Name:   "poller-args-spy",
		Runner: spy,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}

	schedAt := time.Now().Add(-25 * time.Millisecond)
	req := domain.CheckRequest{
		ID:          "argv-1",
		ObjectType:  domain.ObjectService,
		HostName:    "db-01",
		ServiceDesc: "Replication",
		CommandLine: "",
		CommandArgs: []string{"builtin://check_dummy", "0", "OK - arg with spaces"},
		Timeout:     7 * time.Second,
		ScheduledAt: schedAt,
	}
	res := d.runCheck(context.Background(), req)
	if spy.argsCalls != 1 || spy.executeCalls != 0 {
		t.Fatalf("expected ExecuteArgs called once and Execute 0 times, got args=%d exec=%d", spy.argsCalls, spy.executeCalls)
	}
	if len(spy.lastArgv) != 3 || spy.lastArgv[2] != "OK - arg with spaces" || spy.lastTimeout != 7*time.Second {
		t.Fatalf("unexpected argv/timeout passed to ExecuteArgs: argv=%q timeout=%v", spy.lastArgv, spy.lastTimeout)
	}
	if res.RequestID != "argv-1" || res.ObjectType != domain.ObjectService || res.HostName != "db-01" || res.ServiceDesc != "Replication" {
		t.Fatalf("missing request metadata on ExecuteArgs result: %+v", res)
	}
	if res.LatencyMs <= 0 {
		t.Fatalf("expected LatencyMs populated from ScheduledAt, got %v", res.LatencyMs)
	}

	// Verify real *plugins.HybridRunner works end-to-end with CommandArgs and empty CommandLine.
	dReal, err := New(Options{
		Name:   "poller-args-hybrid",
		Runner: plugins.NewHybridRunner(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New hybrid: %v", err)
	}
	resReal := dReal.runCheck(context.Background(), req)
	if resReal.RequestID != "argv-1" || resReal.HostName != "db-01" || resReal.ServiceDesc != "Replication" ||
		resReal.ExitCode != 0 || !strings.Contains(resReal.Output, "OK - arg with spaces") || resReal.LatencyMs <= 0 {
		t.Fatalf("unexpected HybridRunner ExecuteArgs result: %+v", resReal)
	}
}

func TestPoller_AuthFailClosedAndLeaderEpochZeroRejected(t *testing.T) {
	const tok = "poller-acl-tok"
	p, err := New(Options{
		Name:   "poller-acl",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	// Shared token with omitted X-Shinken-Role must fail closed (403).
	noRoleCli := rpc.NewClient(tok, 3*time.Second)
	err = noRoleCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{ConfigHash: "h1", Active: true, LeaderEpoch: 2})
	if !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 without X-Shinken-Role, got %v", err)
	}

	// Wrong role must fail closed (403).
	wrongRoleCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RolePoller)})
	err = wrongRoleCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{ConfigHash: "h1", Active: true, LeaderEpoch: 2})
	if !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 with wrong X-Shinken-Role=poller, got %v", err)
	}

	// Valid arbiter role promotes LeaderEpoch=2 and SchedulerEpoch=5.
	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{
		ConfigHash:  "h1",
		Active:      true,
		LeaderEpoch: 2,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "s1", Role: domain.RoleScheduler, Address: "127.0.0.1", Port: 7771, Active: true, SchedulerEpoch: 5},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig with arbiter role failed: %v", err)
	}

	ping, err := arbCli.Ping(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if ping.LeaderEpoch != 2 || ping.SchedulerEpoch != 5 {
		t.Fatalf("expected LeaderEpoch=2 SchedulerEpoch=5 in ping, got %+v", ping)
	}

	// Once curLeader > 0, LeaderEpoch == 0 must be rejected with 409 Conflict.
	err = arbCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{ConfigHash: "h2", Active: true, LeaderEpoch: 0})
	if !rpc.IsHTTPStatus(err, http.StatusConflict) {
		t.Fatalf("expected 409 for LeaderEpoch=0 once promoted, got %v", err)
	}
}

func TestPoller_PrunedSchedulerOneShotNoFlusherLeak(t *testing.T) {
	const tok = "poller-prune-tok"
	gotPruned := make(chan domain.CheckResult, 4)
	schedPruned := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpc.SubmitResultsRequest
		_ = rpc.DecodeJSON(r, &req)
		for _, res := range req.Results {
			gotPruned <- res
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer schedPruned.Close()

	d, err := New(Options{
		Name:   "poller-prune",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	hub := newSchedulerResultHub(d, context.Background(), context.Background(), resultQueueCapacity)

	// Start flusher for schedPruned, then prune it away.
	if !hub.enqueue(schedPruned.URL, domain.CheckResult{RequestID: "pre-prune"}) {
		t.Fatal("expected pre-prune enqueue to succeed")
	}
	hub.prune(map[string]bool{"http://127.0.0.1:1": true})

	select {
	case res := <-gotPruned:
		if res.RequestID != "pre-prune" {
			t.Fatalf("unexpected pre-prune result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pre-prune flush")
	}

	// Enqueue after prune: must deliver one-shot WITHOUT recreating a queue/flusher entry.
	if !hub.enqueue(schedPruned.URL, domain.CheckResult{RequestID: "post-prune"}) {
		t.Fatal("expected post-prune one-shot enqueue to succeed")
	}
	select {
	case res := <-gotPruned:
		if res.RequestID != "post-prune" {
			t.Fatalf("unexpected post-prune result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-prune one-shot submit")
	}

	if hub.HasQueue(schedPruned.URL) {
		t.Fatal("expected pruned scheduler NOT to recreate a permanent flusher entry in hub.queues")
	}
	hub.closeAndWait()
}

func TestPoller_SubmitResultsTransientRetry(t *testing.T) {
	const tok = "poller-retry-tok"
	var attempts atomic.Int32
	delivered := make(chan []domain.CheckResult, 1)

	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n <= 2 {
			rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "transient"})
			return
		}
		var req rpc.SubmitResultsRequest
		_ = rpc.DecodeJSON(r, &req)
		delivered <- req.Results
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:   "poller-retry",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	hub := newSchedulerResultHub(d, context.Background(), context.Background(), resultQueueCapacity)
	hub.enqueue(sched.URL, domain.CheckResult{RequestID: "retry-1", ExitCode: 0})

	select {
	case batch := <-delivered:
		if len(batch) != 1 || batch[0].RequestID != "retry-1" {
			t.Fatalf("unexpected retried batch: %+v", batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for retried SubmitResults batch")
	}
	hub.closeAndWait()

	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts (1 initial + 2 retries), got %d", attempts.Load())
	}
	if d.Info().Stats.Errors != 0 {
		t.Fatalf("expected 0 errors after transient retry succeeded, got %d", d.Info().Stats.Errors)
	}
}

func TestPoller_DecoupledPollingBlackholedScheduler(t *testing.T) {
	const tok = "poller-decoupled-tok"
	var healthyHits atomic.Int64
	stopBH := make(chan struct{})

	schedBlackhole := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stopBH:
		case <-r.Context().Done():
		}
	})))
	defer schedBlackhole.Close()
	defer close(stopBH)

	schedHealthy := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		healthyHits.Add(1)
		rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{})
	})))
	defer schedHealthy.Close()

	d, err := New(Options{
		Name:    "poller-decoupled",
		Token:   tok,
		Workers: 4,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	bh, bp := hostPortOf(t, schedBlackhole)
	hh, hp := hostPortOf(t, schedHealthy)
	d.mu.Lock()
	d.active = true
	d.schedulers = []rpc.PeerEndpoint{
		{Name: "bh", Role: domain.RoleScheduler, Realm: "All", Address: bh, Port: bp, Active: true},
		{Name: "ok", Role: domain.RoleScheduler, Realm: "All", Address: hh, Port: hp, Active: true},
	}
	d.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	if err := d.Run(ctx); err != nil {
		t.Fatalf("poller.Run: %v", err)
	}
	if hits := healthyHits.Load(); hits < 3 {
		t.Fatalf("expected healthy scheduler polled >=3 times in 900ms despite blackholed peer, got %d", hits)
	}
}

func TestPoller_LargeResultBatchGzipAndByteBudget(t *testing.T) {
	const (
		tok         = "poller-gzip-tok"
		totalItems  = 64
		payloadSize = 100 << 10 // 100 KiB
	)
	var (
		mu          sync.Mutex
		batches     int
		maxBatchLen int
		sawGzip     bool
		gotResults  = make(map[string]int, totalItems)
	)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpc.SubmitResultsRequest
		if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
			satelliteStatus := http.StatusBadRequest
			if strings.Contains(err.Error(), "too large") {
				satelliteStatus = http.StatusRequestEntityTooLarge
			}
			rpc.WriteJSON(w, satelliteStatus, map[string]string{"error": err.Error()})
			return
		}
		mu.Lock()
		batches++
		if len(req.Results) > maxBatchLen {
			maxBatchLen = len(req.Results)
		}
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
			sawGzip = true
		}
		for _, res := range req.Results {
			gotResults[res.RequestID] = len(res.LongOutput)
		}
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:   "poller-gzip",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	hub := newSchedulerResultHub(d, context.Background(), context.Background(), resultQueueCapacity)

	baseLine := strings.Repeat("metric=42 status=OK host=web-01 detail=steady_state\n", 2048)[:payloadSize]
	for i := range totalItems {
		res := domain.CheckResult{
			RequestID:  fmt.Sprintf("chk-%02d", i),
			ObjectType: domain.ObjectService,
			HostName:   fmt.Sprintf("web-%02d", i),
			Output:     "OK - large payload",
			LongOutput: baseLine,
		}
		if !hub.enqueue(sched.URL, res) {
			t.Fatalf("failed to enqueue result %d", i)
		}
	}
	hub.closeAndWait()

	mu.Lock()
	defer mu.Unlock()
	if !sawGzip {
		t.Fatal("expected poller SubmitResults to send Content-Encoding: gzip")
	}
	if batches < 4 {
		t.Fatalf("expected 64 x 100 KiB results split into >=4 batches under 2 MiB budget, got %d (maxBatch=%d)", batches, maxBatchLen)
	}
	if len(gotResults) != totalItems {
		t.Fatalf("expected %d delivered results, got %d", totalItems, len(gotResults))
	}
	for id, n := range gotResults {
		if n != payloadSize {
			t.Fatalf("result %s length mismatch: got %d want %d", id, n, payloadSize)
		}
	}
	if d.Info().Stats.Errors != 0 {
		t.Fatalf("expected 0 poller errors, got %d", d.Info().Stats.Errors)
	}
}
