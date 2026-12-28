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

func TestReactionner_LeaseDispatchNotificationsAndEventHandlers(t *testing.T) {
	const tok = "react-secret"

	var (
		mu          sync.Mutex
		webhookReqs []domain.NotificationRequest
		submitted   = make(map[string]domain.NotificationResult)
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
	r := New(Options{
		Name:     "reactionner-1",
		Realm:    "All",
		Address:  "127.0.0.1",
		Port:     7769,
		Token:    tok,
		Notifier: plugins.NewMultiNotifier(logger, plugins.WithNotifierOptions(plugins.NotifierOptions{NetPolicy: &whPolicy})),
		Logger:   logger,
	})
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
