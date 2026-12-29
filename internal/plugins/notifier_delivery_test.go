// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

func deliveryNotifier(t *testing.T, opts ...NotifierOption) *MultiNotifier {
	t.Helper()
	policy := netguard.MonitoringPolicy()
	policy.AllowLoopback = true
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), append(opts, WithNotifierNetPolicy(policy))...)
	t.Cleanup(n.Close)
	return n
}

func checkDelivery(t *testing.T, res domain.NotificationResult, wantSuccess, wantNotSent bool) {
	t.Helper()
	if res.Success != wantSuccess || res.NotSent != wantNotSent {
		t.Fatalf("success=%v not_sent=%v, want %v %v (error: %s)", res.Success, res.NotSent, wantSuccess, wantNotSent, res.Error)
	}
}

func TestWebhook_RetriesOnlyWhenNothingWasProcessed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int // 0 cuts the connection after reading the request
		wantCalls   int32
		wantSuccess bool
		wantNotSent bool
	}{
		{"accepted", 204, 1, true, false},
		{"unavailable", 503, 3, false, true},
		{"throttled", 429, 3, false, true},
		{"rejected", 400, 1, false, true},
		{"internal error may have posted the message", 500, 1, false, false},
		{"gateway timeout may have posted the message", 504, 1, false, false},
		{"connection cut may have posted the message", 0, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			res := deliveryNotifier(t).SendArgs(context.Background(), []string{"builtin://notify_webhook", srv.URL}, domain.NotificationRequest{ID: "n1"})
			checkDelivery(t, res, tc.wantSuccess, tc.wantNotSent)
			if calls.Load() != tc.wantCalls {
				t.Fatalf("receiver got %d requests, want %d", calls.Load(), tc.wantCalls)
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		res := deliveryNotifier(t).SendArgs(context.Background(), []string{"builtin://notify_webhook", url}, domain.NotificationRequest{ID: "n1"})
		checkDelivery(t, res, false, true)
	})
}

// smtpServer accepts one message and answers the end of DATA with finalReply, or hangs up
// without a word when finalReply is empty.
func smtpServer(t *testing.T, rcptReply, finalReply string) (host, port string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		in := bufio.NewReader(conn)
		inData := false
		fmt.Fprint(conn, "220 test\r\n")
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			switch {
			case inData:
				if line == "." {
					if finalReply == "" {
						return
					}
					inData = false
					fmt.Fprint(conn, finalReply+"\r\n")
				}
			case strings.HasPrefix(line, "RCPT"):
				fmt.Fprint(conn, rcptReply+"\r\n")
			case line == "DATA":
				inData = true
				fmt.Fprint(conn, "354 go ahead\r\n")
			default:
				fmt.Fprint(conn, "250 ok\r\n")
			}
		}
	}()
	host, port, _ = net.SplitHostPort(ln.Addr().String())
	return host, port
}

func TestSMTP_AmbiguousOnlyAfterTheFinalDot(t *testing.T) {
	for _, tc := range []struct {
		name, rcpt, final string
		wantSuccess       bool
		wantNotSent       bool
	}{
		{"accepted", "250 ok", "250 queued", true, false},
		{"recipient refused", "550 no such user", "250 queued", false, true},
		{"message refused", "250 ok", "452 mailbox full", false, true},
		{"connection lost after the message", "250 ok", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, port := smtpServer(t, tc.rcpt, tc.final)
			res := deliveryNotifier(t).SendArgs(context.Background(),
				[]string{"builtin://notify_smtp", "-H", host, "-p", port, "-t", "ops@example.com"},
				domain.NotificationRequest{ID: "n1", HostName: "web-1"})
			checkDelivery(t, res, tc.wantSuccess, tc.wantNotSent)
		})
	}
}

// TestExitCodeHelper is not a test: it is the external command run below.
func TestExitCodeHelper(t *testing.T) {
	if flag.NArg() != 1 {
		t.Skip("helper process only")
	}
	code, err := strconv.Atoi(flag.Arg(0))
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(code)
}

func TestExternalCommand_ExitCodeTellsWhetherToRetry(t *testing.T) {
	n := deliveryNotifier(t, WithNotifierAllowExternal(true), WithNotifierAllowUnconfinedExternal(true))
	run := func(argv ...string) domain.NotificationResult {
		return n.SendArgs(context.Background(), argv, domain.NotificationRequest{ID: "n1"})
	}
	helper := []string{os.Args[0], "-test.run=TestExitCodeHelper", "--"}
	checkDelivery(t, run(append(helper, "0")...), true, false)
	checkDelivery(t, run(append(helper, "75")...), false, true)
	checkDelivery(t, run(append(helper, "1")...), false, false)
	checkDelivery(t, run("shinken-no-such-command"), false, true)
}
