// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

type capturedSMTPMessage struct {
	MailFrom string
	RcptTo   []string
	AuthRaw  string
	Data     string
}

func startMockSMTPServer(t *testing.T) (host, port string, getMessages func() []capturedSMTPMessage) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("mock smtp listen: %v", err)
	}
	var mu sync.Mutex
	var msgs []capturedSMTPMessage

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, errAcc := ln.Accept()
			if errAcc != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
				writeLine := func(s string) {
					_, _ = rw.WriteString(s + "\r\n")
					_ = rw.Flush()
				}
				writeLine("220 mock-smtp.local ESMTP ready")
				var cur capturedSMTPMessage
				for {
					line, errRead := rw.ReadString('\n')
					if errRead != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO "):
						writeLine("250-mock-smtp.local")
						writeLine("250 AUTH PLAIN")
					case strings.HasPrefix(upper, "HELO "):
						writeLine("250 mock-smtp.local")
					case strings.HasPrefix(upper, "AUTH PLAIN "):
						cur.AuthRaw = strings.TrimSpace(line[len("AUTH PLAIN "):])
						writeLine("235 2.7.0 Authentication successful")
					case strings.HasPrefix(upper, "MAIL FROM:"):
						cur.MailFrom = strings.TrimSpace(line[len("MAIL FROM:"):])
						writeLine("250 2.1.0 OK")
					case strings.HasPrefix(upper, "RCPT TO:"):
						cur.RcptTo = append(cur.RcptTo, strings.TrimSpace(line[len("RCPT TO:"):]))
						writeLine("250 2.1.5 OK")
					case upper == "DATA":
						writeLine("354 End data with <CR><LF>.<CR><LF>")
						var dataBuf strings.Builder
						for {
							dLine, errData := rw.ReadString('\n')
							if errData != nil {
								return
							}
							trimmed := strings.TrimRight(dLine, "\r\n")
							if trimmed == "." {
								break
							}
							dataBuf.WriteString(trimmed)
							dataBuf.WriteString("\r\n")
						}
						cur.Data = dataBuf.String()
						mu.Lock()
						msgs = append(msgs, cur)
						mu.Unlock()
						cur = capturedSMTPMessage{}
						writeLine("250 2.0.0 Queued")
					case upper == "QUIT":
						writeLine("221 2.0.0 Bye")
						return
					default:
						writeLine("250 OK")
					}
				}
			}(conn)
		}
	}()

	h, p, _ := net.SplitHostPort(ln.Addr().String())
	return h, p, func() []capturedSMTPMessage {
		mu.Lock()
		defer mu.Unlock()
		out := make([]capturedSMTPMessage, len(msgs))
		copy(out, msgs)
		return out
	}
}

func TestMultiNotifier_SMTP_RealTCPMockServer(t *testing.T) {
	host, port, getMessages := startMockSMTPServer(t)
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)))

	// 1. Flag-driven SMTP delivery.
	res := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "smtp-1",
		ObjectType:       domain.ObjectService,
		HostName:         "db-primary-01",
		ServiceDesc:      "PostgreSQL",
		NotificationType: "PROBLEM",
		State:            "CRITICAL",
		Output:           "connection refused",
		ContactName:      "dba-oncall",
		CommandName:      "notify-smtp",
		CommandLine:      fmt.Sprintf(`builtin://notify_smtp -H %s -p %s -f alerts@shinken.local -t dba@example.com,ops@example.com -s "CRITICAL db-primary-01/PostgreSQL"`, host, port),
	})
	if !res.Success {
		t.Fatalf("SMTP delivery failed: %+v", res)
	}

	msgs := getMessages()
	if len(msgs) != 1 {
		t.Fatalf("expected 1 SMTP message, got %d", len(msgs))
	}
	m := msgs[0]
	if m.MailFrom != "<alerts@shinken.local>" {
		t.Fatalf("unexpected MAIL FROM: %q", m.MailFrom)
	}
	if len(m.RcptTo) != 2 || m.RcptTo[0] != "<dba@example.com>" || m.RcptTo[1] != "<ops@example.com>" {
		t.Fatalf("unexpected RCPT TO: %v", m.RcptTo)
	}
	if !strings.Contains(m.Data, "Subject: CRITICAL db-primary-01/PostgreSQL") || !strings.Contains(m.Data, "connection refused") {
		t.Fatalf("unexpected SMTP DATA:\n%s", m.Data)
	}

	// 2. Environment variable fallbacks + SMTP AUTH PLAIN + ContactEmail fallback.
	t.Setenv("SHINKEN_SMTP_HOST", host)
	t.Setenv("SHINKEN_SMTP_PORT", port)
	t.Setenv("SHINKEN_SMTP_FROM", "env-sender@shinken.local")
	t.Setenv("SHINKEN_SMTP_USER", "smtp-user")
	t.Setenv("SHINKEN_SMTP_PASSWORD", "smtp-secret")

	res2 := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "smtp-2",
		ObjectType:       domain.ObjectHost,
		HostName:         "edge-01",
		NotificationType: "RECOVERY",
		State:            "UP",
		Output:           "PING OK",
		ContactName:      "sre",
		ContactEmail:     "sre@example.com",
		CommandName:      "notify-smtp",
		CommandLine:      "builtin://notify_smtp",
	})
	if !res2.Success {
		t.Fatalf("env-fallback SMTP delivery failed: %+v", res2)
	}
	msgs = getMessages()
	if len(msgs) != 2 {
		t.Fatalf("expected 2 SMTP messages, got %d", len(msgs))
	}
	m2 := msgs[1]
	if m2.MailFrom != "<env-sender@shinken.local>" {
		t.Fatalf("unexpected env MAIL FROM: %q", m2.MailFrom)
	}
	if len(m2.RcptTo) != 1 || m2.RcptTo[0] != "<sre@example.com>" {
		t.Fatalf("unexpected ContactEmail RCPT TO: %v", m2.RcptTo)
	}
	expectedAuth := base64.StdEncoding.EncodeToString([]byte("\x00smtp-user\x00smtp-secret"))
	if m2.AuthRaw != expectedAuth {
		t.Fatalf("expected AUTH PLAIN %q, got %q", expectedAuth, m2.AuthRaw)
	}
	if !strings.Contains(m2.Data, "[Shinken RECOVERY] edge-01 is UP") {
		t.Fatalf("unexpected default subject in SMTP DATA:\n%s", m2.Data)
	}
}

func TestMultiNotifier_RemediateLogAndWebhook(t *testing.T) {
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)))

	res := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "eh-1",
		Kind:             "event_handler",
		ObjectType:       domain.ObjectService,
		HostName:         "web-01",
		ServiceDesc:      "Nginx",
		NotificationType: "EVENT_HANDLER",
		State:            "CRITICAL",
		Output:           "502 Bad Gateway",
		CommandName:      "restart-nginx",
		CommandLine:      "builtin://remediate_log restart nginx worker",
	})
	if !res.Success || res.Kind != "event_handler" || !strings.Contains(res.Output, "remediated web-01/Nginx (CRITICAL): restart nginx worker") {
		t.Fatalf("remediate_log unexpected result: %+v", res)
	}

	var hookReq domain.NotificationRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&hookReq)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	resHook := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "eh-2",
		Kind:             "event_handler",
		ObjectType:       domain.ObjectService,
		HostName:         "web-01",
		ServiceDesc:      "Nginx",
		NotificationType: "EVENT_HANDLER",
		State:            "CRITICAL",
		CommandName:      "remediate-hook",
		CommandLine:      "builtin://remediate_webhook " + srv.URL,
	})
	if !resHook.Success || resHook.Kind != "event_handler" || hookReq.Kind != "event_handler" || hookReq.ServiceDesc != "Nginx" {
		t.Fatalf("remediate_webhook unexpected: res=%+v hookReq=%+v", resHook, hookReq)
	}
}

func TestMultiNotifier_ExternalSecurityAndPathEscapeRejection(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. External commands disabled by default.
	nDefault := NewMultiNotifier(discard)
	resDisabled := nDefault.Send(context.Background(), domain.NotificationRequest{
		ID:          "ext-1",
		CommandName: "custom-script",
		CommandLine: "/usr/local/bin/remediate.sh",
	})
	if resDisabled.Success || !strings.Contains(resDisabled.Error, "disabled") {
		t.Fatalf("expected external command disabled error, got %+v", resDisabled)
	}

	// 2. Path confinement rejects relative traversal and absolute paths outside allowedDir.
	allowedDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideBin := filepath.Join(outsideDir, "outside-tool")

	nConfined := NewMultiNotifier(discard).WithAllowedPluginDir(allowedDir)

	for _, badCmd := range []string{
		"../outside-tool",
		"sub/../../outside-tool",
		outsideBin,
	} {
		res := nConfined.Send(context.Background(), domain.NotificationRequest{
			ID:          "ext-escape",
			CommandName: "escape",
			CommandLine: fmt.Sprintf("%q arg1", badCmd),
		})
		if res.Success || !strings.Contains(res.Error, "escapes allowed directory") {
			t.Fatalf("expected path-escape rejection for %q, got %+v", badCmd, res)
		}
	}

	// 3. Confined binary inside allowedDir executes cleanly via exec.CommandContext.
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exeBytes, err := os.ReadFile(selfExe)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	allowedBin := filepath.Join(allowedDir, "confined_helper"+filepath.Ext(selfExe))
	if err := os.WriteFile(allowedBin, exeBytes, 0o755); err != nil {
		t.Fatalf("write confined helper: %v", err)
	}

	resOK := nConfined.Send(context.Background(), domain.NotificationRequest{
		ID:          "ext-ok",
		Kind:        "event_handler",
		CommandName: "confined-helper",
		CommandLine: fmt.Sprintf("%q -test.list=^TestMultiNotifier_Webhook$", filepath.Base(allowedBin)),
		Timeout:     10 * time.Second,
	})
	if !resOK.Success || !strings.Contains(resOK.Output, "TestMultiNotifier_Webhook") {
		t.Fatalf("expected confined binary execution to succeed, got %+v", resOK)
	}
}
