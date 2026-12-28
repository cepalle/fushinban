// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"encoding/json"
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
	"github.com/cepalle/shinken-go/internal/netguard"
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

func TestReactionner_FailClosedTLS(t *testing.T) {
	_, err := New(Options{
		Name:   "reactionner-tls-fail",
		Token:  "tok",
		TLS:    rpc.TLSConfig{CertFile: "/nonexistent/cert.pem", KeyFile: "/nonexistent/key.pem"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected reactionner.New to fail closed with invalid TLS config, got nil error")
	}

	_, err = New(Options{
		Name:   "reactionner-tls-ca-fail",
		Token:  "tok",
		TLS:    rpc.TLSConfig{CAFile: "/nonexistent/ca.pem"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected reactionner.New to fail closed with missing CA file, got nil error")
	}
}

func TestReactionner_LeaseDispatchNotificationsAndEventHandlers(t *testing.T) {
	const tok = "react-secret"

	var (
		mu          sync.Mutex
		webhookReqs []domain.NotificationRequest
		submitted   = make(map[string]domain.NotificationResult)
		seenRoles   []string
	)

	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req domain.NotificationRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		webhookReqs = append(webhookReqs, req)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer webhookSrv.Close()

	pending := []domain.NotificationRequest{
		{
			ID:               "notif-1",
			Kind:             "notification",
			ObjectType:       domain.ObjectHost,
			HostName:         "payment-gw-01",
			NotificationType: "PROBLEM",
			State:            "DOWN",
			Output:           "CRITICAL - packet loss 100%",
			ContactName:      "oncall-sre",
			CommandName:      "notify-webhook",
			CommandLine:      "builtin://notify_webhook " + webhookSrv.URL,
			Timeout:          5 * time.Second,
			Realm:            "All",
		},
		{
			ID:               "eh-1",
			Kind:             "event_handler",
			ObjectType:       domain.ObjectService,
			HostName:         "web-01",
			ServiceDesc:      "HTTP Latency",
			NotificationType: "EVENT_HANDLER",
			State:            "CRITICAL",
			Output:           "CRITICAL - 502 Bad Gateway",
			CommandName:      "remediate-log",
			CommandLine:      "builtin://remediate_log restart nginx worker",
			Timeout:          5 * time.Second,
			Realm:            "All",
		},
	}

	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenRoles = append(seenRoles, r.Header.Get(rpc.RoleHeader))
		mu.Unlock()
		switch r.URL.Path {
		case "/rpc/actions/lease":
			mu.Lock()
			out := pending
			pending = nil
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: out})
		case "/rpc/actions/results":
			var req rpc.SubmitActionResultsRequest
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
	defer schedSrv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	whPolicy := netguard.DefaultStrictPolicy()
	whPolicy.AllowLoopback = true
	r, err := New(Options{
		Name:     "reactionner-1",
		Realm:    "All",
		Address:  "127.0.0.1",
		Port:     7769,
		Token:    tok,
		Notifier: plugins.NewMultiNotifier(logger, plugins.WithNotifierOptions(plugins.NotifierOptions{NetPolicy: &whPolicy})),
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	reactSrv := httptest.NewServer(r.Handler())
	defer reactSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	cli := rpc.NewClient(tok, 5*time.Second)
	if err := cli.PushConfig(context.Background(), reactSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "hash-react",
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
	go func() { done <- r.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(submitted)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reactionner Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reactionner shutdown timed out")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenRoles) == 0 {
		t.Fatal("expected at least one RPC call to scheduler")
	}
	for _, role := range seenRoles {
		if role != "reactionner" {
			t.Fatalf("expected X-Shinken-Role=reactionner, got %q", role)
		}
	}
	if len(webhookReqs) != 1 || webhookReqs[0].HostName != "payment-gw-01" || webhookReqs[0].NotificationType != "PROBLEM" {
		t.Fatalf("unexpected webhook deliveries: %+v", webhookReqs)
	}
	nRes, okN := submitted["notif-1"]
	if !okN || !nRes.Success || nRes.Kind != "notification" || nRes.ReactionnerName != "reactionner-1" {
		t.Fatalf("unexpected notif-1 result: %+v ok=%v", nRes, okN)
	}
	ehRes, okE := submitted["eh-1"]
	if !okE || !ehRes.Success || ehRes.Kind != "event_handler" || ehRes.NotificationType != "EVENT_HANDLER" ||
		!strings.Contains(ehRes.Output, "remediated web-01/HTTP Latency (CRITICAL): restart nginx worker") {
		t.Fatalf("unexpected eh-1 result: %+v ok=%v", ehRes, okE)
	}

	ping, err := cli.Ping(context.Background(), reactSrv.URL)
	if err != nil {
		t.Fatalf("Ping reactionner: %v", err)
	}
	if ping.ConfigHash != "hash-react" || ping.Stats.ActionsSent != 2 || ping.Stats.Errors != 0 {
		t.Fatalf("unexpected reactionner ping/stats: %+v", ping)
	}
}

func TestReactionner_PerSchedulerFlushIsolation(t *testing.T) {
	const tok = "react-iso-tok"

	releaseSlow := make(chan struct{})
	slowHit := make(chan struct{}, 1)
	fastGot := make(chan domain.NotificationResult, 4)

	var (
		mu         sync.Mutex
		slowLeased bool
		fastLeased bool
	)

	schedSlow := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/actions/lease":
			mu.Lock()
			var out []domain.NotificationRequest
			if !slowLeased {
				slowLeased = true
				out = []domain.NotificationRequest{{
					ID:          "act-slow",
					Kind:        "notification",
					ObjectType:  domain.ObjectHost,
					HostName:    "slow-host",
					CommandLine: "builtin://notify_log",
				}}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: out})
		case "/rpc/actions/results":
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
		case "/rpc/actions/lease":
			mu.Lock()
			var out []domain.NotificationRequest
			if !fastLeased {
				fastLeased = true
				out = []domain.NotificationRequest{{
					ID:          "act-fast",
					Kind:        "notification",
					ObjectType:  domain.ObjectHost,
					HostName:    "fast-host",
					CommandLine: "builtin://notify_log",
				}}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: out})
		case "/rpc/actions/results":
			var req rpc.SubmitActionResultsRequest
			_ = rpc.DecodeJSON(r, &req)
			for _, res := range req.Results {
				fastGot <- res
			}
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer schedFast.Close()

	d, err := New(Options{
		Name:         "reactionner-iso",
		Token:        tok,
		Workers:      4,
		DrainTimeout: 300 * time.Millisecond,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	reactSrv := httptest.NewServer(d.Handler())
	defer reactSrv.Close()

	sh, sp := hostPortOf(t, schedSlow)
	fh, fp := hostPortOf(t, schedFast)
	cli := rpc.NewClient(tok, 5*time.Second)
	if err := cli.PushConfig(context.Background(), reactSrv.URL, rpc.PushConfigRequest{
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
	go func() { done <- d.Run(ctx) }()

	select {
	case <-slowHit:
	case <-time.After(3 * time.Second):
		cancel()
		close(releaseSlow)
		t.Fatal("slow scheduler never received SubmitActionResults")
	}

	select {
	case res := <-fastGot:
		if res.RequestID != "act-fast" || !res.Success {
			t.Fatalf("unexpected fast action result: %+v", res)
		}
	case <-time.After(1 * time.Second):
		cancel()
		close(releaseSlow)
		t.Fatal("healthy scheduler was head-of-line blocked by slow scheduler")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reactionner Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		close(releaseSlow)
		t.Fatal("reactionner shutdown hung on slow scheduler")
	}
	close(releaseSlow)
}

type blockingNotifier struct {
	started   chan string
	release   chan struct{}
	sendCalls atomic.Int64
}

func (n *blockingNotifier) Send(ctx context.Context, req domain.NotificationRequest) domain.NotificationResult {
	n.sendCalls.Add(1)
	if n.started != nil {
		select {
		case n.started <- req.ID:
		default:
		}
	}
	select {
	case <-n.release:
		return domain.NotificationResult{
			RequestID: req.ID,
			Kind:      req.Kind,
			HostName:  req.HostName,
			Success:   true,
			Output:    "delivered before drain",
			SentAt:    time.Now().UTC(),
		}
	case <-ctx.Done():
		return domain.NotificationResult{
			RequestID: req.ID,
			Kind:      req.Kind,
			HostName:  req.HostName,
			Success:   false,
			Error:     ctx.Err().Error(),
			Output:    "failed by context cancel",
			SentAt:    time.Now().UTC(),
		}
	}
}

func TestReactionner_GracefulDrain_CompletesInFlightAndDiscardsQueued(t *testing.T) {
	const tok = "react-drain-ok"

	var (
		mu        sync.Mutex
		submitted []domain.NotificationResult
		leased    bool
	)

	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/actions/lease":
			mu.Lock()
			var out []domain.NotificationRequest
			if !leased {
				leased = true
				out = []domain.NotificationRequest{
					{ID: "act-1", Kind: "notification", HostName: "h1"},
					{ID: "act-2", Kind: "notification", HostName: "h2"},
				}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: out})
		case "/rpc/actions/results":
			var req rpc.SubmitActionResultsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			submitted = append(submitted, req.Results...)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer sched.Close()

	notif := &blockingNotifier{
		started: make(chan string, 4),
		release: make(chan struct{}),
	}
	d, err := New(Options{
		Name:         "reactionner-drain",
		Token:        tok,
		Workers:      1,
		DrainTimeout: 2 * time.Second,
		Notifier:     notif,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	reactSrv := httptest.NewServer(d.Handler())
	defer reactSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli := rpc.NewClient(tok, 5*time.Second)
	if err := cli.PushConfig(context.Background(), reactSrv.URL, rpc.PushConfigRequest{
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
	go func() { done <- d.Run(ctx) }()

	select {
	case id := <-notif.started:
		if id != "act-1" {
			t.Fatalf("expected act-1 to start first, got %q", id)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for act-1 to start")
	}

	cancel()
	time.Sleep(60 * time.Millisecond)
	close(notif.release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reactionner Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reactionner drain timed out")
	}

	if got := notif.sendCalls.Load(); got != 1 {
		t.Fatalf("expected queued act-2 to be discarded without sending; got %d sends", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(submitted) != 1 || submitted[0].RequestID != "act-1" || !submitted[0].Success {
		t.Fatalf("expected only cleanly-finished act-1 submitted, got %+v", submitted)
	}
}

func TestReactionner_GracefulDrain_NeverSubmitsAbortedNotificationOnTimeout(t *testing.T) {
	const tok = "react-drain-abort"

	var (
		mu        sync.Mutex
		submitted []domain.NotificationResult
		leased    bool
	)

	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/actions/lease":
			mu.Lock()
			var out []domain.NotificationRequest
			if !leased {
				leased = true
				out = []domain.NotificationRequest{
					{ID: "stuck-act-1", Kind: "notification", HostName: "h1"},
				}
			}
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{Actions: out})
		case "/rpc/actions/results":
			var req rpc.SubmitActionResultsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			submitted = append(submitted, req.Results...)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
	})))
	defer sched.Close()

	notif := &blockingNotifier{
		started: make(chan string, 2),
		release: make(chan struct{}),
	}
	d, err := New(Options{
		Name:         "reactionner-abort",
		Token:        tok,
		Workers:      2,
		DrainTimeout: 120 * time.Millisecond,
		Notifier:     notif,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	reactSrv := httptest.NewServer(d.Handler())
	defer reactSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli := rpc.NewClient(tok, 5*time.Second)
	if err := cli.PushConfig(context.Background(), reactSrv.URL, rpc.PushConfigRequest{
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
	go func() { done <- d.Run(ctx) }()

	select {
	case <-notif.started:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for stuck-act-1 to start")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reactionner Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reactionner abort drain timed out")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(submitted) != 0 {
		t.Fatalf("expected ZERO results submitted for shutdown-aborted notification, got %+v", submitted)
	}
	info := d.Info()
	if info.Stats.ActionsSent != 0 || info.Stats.Errors != 0 {
		t.Fatalf("expected zero sent/errors for shutdown-aborted notification, got %+v", info.Stats)
	}
}

func TestReactionner_FairRotatingSlotDivision(t *testing.T) {
	const tok = "react-slot-tok"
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
			var req rpc.LeaseActionsRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			tickSum += req.Max
			hitCounts[idx] += req.Max
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{})
		})))
		defer servers[i].Close()
		h, p := hostPortOf(t, servers[i])
		endpoints[i] = rpc.PeerEndpoint{
			Name: "sched-" + strconv.Itoa(i), Role: domain.RoleScheduler, Realm: "All", Address: h, Port: p, Active: true,
		}
	}

	d, err := New(Options{
		Name:    "reactionner-slots",
		Token:   tok,
		Workers: 4,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	d.mu.Lock()
	d.active = true
	d.schedulers = endpoints
	d.mu.Unlock()

	jobs := make(chan actionJob, 4)
	jobs <- actionJob{schedURL: "dummy"}
	jobs <- actionJob{schedURL: "dummy"}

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
			t.Fatalf("expected fair rotation across 3 ticks, got %v", hitCounts)
		}
	}
}

type spyArgsNotifier struct {
	mu        sync.Mutex
	sendCalls int
	argsCalls int
	lastArgv  []string
}

func (s *spyArgsNotifier) Send(_ context.Context, req domain.NotificationRequest) domain.NotificationResult {
	s.mu.Lock()
	s.sendCalls++
	s.mu.Unlock()
	return domain.NotificationResult{RequestID: req.ID, Success: true, Output: "via Send"}
}

func (s *spyArgsNotifier) SendArgs(_ context.Context, argv []string, req domain.NotificationRequest) domain.NotificationResult {
	s.mu.Lock()
	s.argsCalls++
	s.lastArgv = append([]string(nil), argv...)
	s.mu.Unlock()
	return domain.NotificationResult{
		RequestID: req.ID,
		Success:   true,
		Output:    "via SendArgs: " + strings.Join(argv, "|"),
	}
}

func TestReactionner_CommandArgsWired(t *testing.T) {
	spy := &spyArgsNotifier{}
	d, err := New(Options{
		Name:     "reactionner-args-spy",
		Notifier: spy,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}

	act := domain.NotificationRequest{
		ID:               "eh-argv-1",
		Kind:             "event_handler",
		ObjectType:       domain.ObjectService,
		HostName:         "app-01",
		ServiceDesc:      "API",
		NotificationType: "EVENT_HANDLER",
		State:            "CRITICAL",
		CommandArgs:      []string{"builtin://remediate_log", "restart worker", "pool-1"},
	}
	res := d.sendAction(context.Background(), act)
	if spy.argsCalls != 1 || spy.sendCalls != 0 {
		t.Fatalf("expected SendArgs called once and Send 0 times, got args=%d send=%d", spy.argsCalls, spy.sendCalls)
	}
	if len(spy.lastArgv) != 3 || spy.lastArgv[1] != "restart worker" || !res.Success {
		t.Fatalf("unexpected SendArgs dispatch: argv=%q res=%+v", spy.lastArgv, res)
	}

	// Verify real *plugins.MultiNotifier works end-to-end with CommandArgs and empty CommandLine.
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dReal, err := New(Options{
		Name:     "reactionner-args-real",
		Notifier: plugins.NewMultiNotifier(logger),
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("reactionner.New real: %v", err)
	}
	resReal := dReal.sendAction(context.Background(), act)
	if !resReal.Success || resReal.RequestID != "eh-argv-1" ||
		!strings.Contains(resReal.Output, "remediated app-01/API (CRITICAL): restart worker pool-1") {
		t.Fatalf("unexpected MultiNotifier SendArgs result: %+v", resReal)
	}
}
