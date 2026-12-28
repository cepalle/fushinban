// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestBuiltins_HTTP_TCP_TLS_Dummy_Self_Sim(t *testing.T) {
	runner := NewHybridRunner()
	ctx := context.Background()

	// HTTP
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("status=healthy"))
	}))
	defer srv.Close()

	res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -H " + srv.URL + " -s healthy -e 200",
		Timeout:     3 * time.Second,
	})
	if res.ExitCode != 0 || len(res.Perfdata) != 2 {
		t.Fatalf("check_http failed: %+v", res)
	}

	// TCP
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		if c, errAcc := ln.Accept(); errAcc == nil {
			_ = c.Close()
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	res = runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_tcp -H " + host + " -p " + port,
		Timeout:     3 * time.Second,
	})
	if res.ExitCode != 0 {
		t.Fatalf("check_tcp failed: %+v", res)
	}

	// TLS
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()
	u, _ := url.Parse(tlsSrv.URL)
	th, tp, _ := net.SplitHostPort(u.Host)
	res = runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_tls -H " + th + " -p " + tp + " -k -w 0 -c 0",
		Timeout:     3 * time.Second,
	})
	if res.ExitCode != 0 || len(res.Perfdata) == 0 {
		t.Fatalf("check_tls failed: %+v", res)
	}

	// Dummy
	res = runner.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_dummy 2 CRITICAL - test | err=1;;;"})
	if res.ExitCode != 2 || !strings.Contains(res.Output, "CRITICAL") || len(res.Perfdata) != 1 {
		t.Fatalf("check_dummy unexpected: %+v", res)
	}

	// Self
	res = runner.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_self"})
	if res.ExitCode != 0 || len(res.Perfdata) != 3 {
		t.Fatalf("check_self unexpected: %+v", res)
	}

	// Sim
	res = runner.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_sim --mode crit --metric errors --warn 5 --crit 10"})
	if res.ExitCode != 2 || len(res.Perfdata) != 1 {
		t.Fatalf("check_sim crit unexpected: %+v", res)
	}
}

func TestMultiNotifier_Webhook(t *testing.T) {
	var received domain.NotificationRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "n1",
		HostName:         "payment-gw-01",
		NotificationType: "PROBLEM",
		State:            "DOWN",
		ContactName:      "oncall-sre",
		CommandName:      "notify-webhook",
		CommandLine:      "builtin://notify_webhook " + srv.URL,
	})
	if !res.Success || received.HostName != "payment-gw-01" {
		t.Fatalf("webhook notifier failed: res=%+v received=%+v", res, received)
	}
}
