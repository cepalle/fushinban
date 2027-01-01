// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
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

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func loopbackMonitoringPolicy() netguard.Policy {
	p := netguard.MonitoringPolicy()
	p.AllowLoopback = true
	return p
}

func loopbackWebhookPolicy() netguard.Policy {
	p := netguard.DefaultStrictPolicy()
	p.AllowLoopback = true
	return p
}

func TestBuiltins_HTTP_TCP_TLS_Dummy_Self_Sim(t *testing.T) {
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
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

	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierNetPolicy(loopbackWebhookPolicy()))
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
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierNetPolicy(loopbackWebhookPolicy()))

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
		CommandLine:      fmt.Sprintf(`builtin://notify_smtp -H %s -p %s -f alerts@fushinban.local -t dba@example.com,ops@example.com -s "CRITICAL db-primary-01/PostgreSQL"`, host, port),
	})
	if !res.Success {
		t.Fatalf("SMTP delivery failed: %+v", res)
	}

	msgs := getMessages()
	if len(msgs) != 1 {
		t.Fatalf("expected 1 SMTP message, got %d", len(msgs))
	}
	m := msgs[0]
	if m.MailFrom != "<alerts@fushinban.local>" {
		t.Fatalf("unexpected MAIL FROM: %q", m.MailFrom)
	}
	if len(m.RcptTo) != 2 || m.RcptTo[0] != "<dba@example.com>" || m.RcptTo[1] != "<ops@example.com>" {
		t.Fatalf("unexpected RCPT TO: %v", m.RcptTo)
	}
	if !strings.Contains(m.Data, "Subject: CRITICAL db-primary-01/PostgreSQL") || !strings.Contains(m.Data, "connection refused") {
		t.Fatalf("unexpected SMTP DATA:\n%s", m.Data)
	}

	// 2. Environment variable fallbacks (loaded once at construction) + SMTP AUTH PLAIN + ContactEmail fallback.
	t.Setenv("FUSHINBAN_SMTP_HOST", host)
	t.Setenv("FUSHINBAN_SMTP_PORT", port)
	t.Setenv("FUSHINBAN_SMTP_FROM", "env-sender@fushinban.local")
	t.Setenv("FUSHINBAN_SMTP_USER", "smtp-user")
	t.Setenv("FUSHINBAN_SMTP_PASSWORD", "smtp-secret")

	nEnv := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierNetPolicy(loopbackWebhookPolicy()))
	res2 := nEnv.Send(context.Background(), domain.NotificationRequest{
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
	if m2.MailFrom != "<env-sender@fushinban.local>" {
		t.Fatalf("unexpected env MAIL FROM: %q", m2.MailFrom)
	}
	if len(m2.RcptTo) != 1 || m2.RcptTo[0] != "<sre@example.com>" {
		t.Fatalf("unexpected ContactEmail RCPT TO: %v", m2.RcptTo)
	}
	expectedAuth := base64.StdEncoding.EncodeToString([]byte("\x00smtp-user\x00smtp-secret"))
	if m2.AuthRaw != expectedAuth {
		t.Fatalf("expected AUTH PLAIN %q, got %q", expectedAuth, m2.AuthRaw)
	}
	if !strings.Contains(m2.Data, "[Fushinban RECOVERY] edge-01 is UP") {
		t.Fatalf("unexpected default subject in SMTP DATA:\n%s", m2.Data)
	}
}

func TestMultiNotifier_RemediateLogAndWebhook(t *testing.T) {
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierNetPolicy(loopbackWebhookPolicy()))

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

func TestCheckICMP_TCPFallbackAndThresholds(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			c, errAcc := ln.Accept()
			if errAcc != nil {
				return
			}
			_ = c.Close()
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// Successful check_icmp via TCP fallback port.
	res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_icmp -H %s -p %s -n 4 -w 200,20%% -c 500,60%%", host, port),
		Timeout:     5 * time.Second,
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected check_icmp exit 0, got %+v", res)
	}
	if !strings.Contains(res.Output, "ICMP OK") {
		t.Fatalf("expected ICMP OK output, got %q", res.Output)
	}
	if !strings.Contains(res.PerfdataRaw, "pl=0%") || !strings.Contains(res.PerfdataRaw, "rta=") {
		t.Fatalf("expected rta and pl=0%% in perfdata, got %q", res.PerfdataRaw)
	}
	if len(res.Perfdata) != 2 || res.Perfdata[0].Label != "rta" || res.Perfdata[0].UOM != "ms" ||
		res.Perfdata[1].Label != "pl" || res.Perfdata[1].Value != 0 || res.Perfdata[1].UOM != "%" {
		t.Fatalf("unexpected parsed perfdata: %+v", res.Perfdata)
	}

	// check_ping alias works identically.
	resPing := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_ping -H %s -p %s -n 2", host, port),
		Timeout:     5 * time.Second,
	})
	if resPing.ExitCode != 0 || !strings.Contains(resPing.PerfdataRaw, "pl=0%") {
		t.Fatalf("check_ping alias failed: %+v", resPing)
	}

	// Closed loopback port triggers 100% packet loss -> CRITICAL.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen temp: %v", err)
	}
	_, closedPort, _ := net.SplitHostPort(closedLn.Addr().String())
	_ = closedLn.Close()

	resCrit := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_icmp -H 127.0.0.1 -p %s -n 2 -t 0.5", closedPort),
		Timeout:     5 * time.Second,
	})
	if resCrit.ExitCode != 2 || !strings.Contains(resCrit.PerfdataRaw, "pl=100%") {
		t.Fatalf("expected CRITICAL with pl=100%% for closed port, got %+v", resCrit)
	}

	// Invalid arguments -> UNKNOWN.
	resBad := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_icmp -H 127.0.0.1 -w invalid",
		Timeout:     3 * time.Second,
	})
	if resBad.ExitCode != 3 {
		t.Fatalf("expected exit 3 for invalid threshold, got %+v", resBad)
	}
}

func encodeTestBERUint(tag byte, v uint64) []byte {
	var raw [9]byte
	binary.BigEndian.PutUint64(raw[1:], v)
	start := 1
	for start < 8 && raw[start] == 0x00 {
		start++
	}
	if raw[start]&0x80 != 0 {
		start--
		raw[start] = 0x00
	}
	return encodeBERTLV(tag, raw[start:])
}

func startMockSNMPv2cAgent(t *testing.T, community string, mib map[string][]byte) (host, port string) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp listen: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })

	go func() {
		buf := make([]byte, 4096)
		for {
			n, remoteAddr, errRead := pc.ReadFrom(buf)
			if errRead != nil {
				return
			}
			// Decode incoming GetRequest-PDU.
			tag, msgBody, _, err := decodeBERTLV(buf[:n])
			if err != nil || tag != asn1Sequence {
				continue
			}
			tag, verBytes, rest, err := decodeBERTLV(msgBody)
			if err != nil || tag != asn1Integer {
				continue
			}
			ver, err := decodeBERInt(verBytes)
			if err != nil || ver != snmpVersion2c {
				continue
			}
			tag, commBytes, rest, err := decodeBERTLV(rest)
			if err != nil || tag != asn1OctetString || string(commBytes) != community {
				continue
			}
			tag, pduBody, _, err := decodeBERTLV(rest)
			if err != nil || tag != snmpPDUGetRequest {
				continue
			}
			tag, reqIDBytes, pduRest, err := decodeBERTLV(pduBody)
			if err != nil || tag != asn1Integer {
				continue
			}
			reqID, err := decodeBERInt(reqIDBytes)
			if err != nil {
				continue
			}
			// Skip error-status and error-index.
			_, _, pduRest, err = decodeBERTLV(pduRest)
			if err != nil {
				continue
			}
			_, _, pduRest, err = decodeBERTLV(pduRest)
			if err != nil {
				continue
			}
			tag, vbList, _, err := decodeBERTLV(pduRest)
			if err != nil || tag != asn1Sequence {
				continue
			}
			tag, vbEntry, _, err := decodeBERTLV(vbList)
			if err != nil || tag != asn1Sequence {
				continue
			}
			tag, oidBytes, _, err := decodeBERTLV(vbEntry)
			if err != nil || tag != asn1ObjectID {
				continue
			}
			reqOID, err := decodeBEROID(oidBytes)
			if err != nil {
				continue
			}

			valTLV, ok := mib[reqOID]
			if !ok {
				valTLV = encodeBERTLV(asn1NoSuchObject, nil)
			}
			oidTLV, _ := encodeBEROID(reqOID)
			vbResp := encodeBERTLV(asn1Sequence, append(oidTLV, valTLV...))
			vbRespList := encodeBERTLV(asn1Sequence, vbResp)

			var respPDUBody []byte
			respPDUBody = append(respPDUBody, encodeBERInt(reqID)...)
			respPDUBody = append(respPDUBody, encodeBERInt(0)...)
			respPDUBody = append(respPDUBody, encodeBERInt(0)...)
			respPDUBody = append(respPDUBody, vbRespList...)
			respPDU := encodeBERTLV(snmpPDUGetResponse, respPDUBody)

			var respMsgBody []byte
			respMsgBody = append(respMsgBody, encodeBERInt(snmpVersion2c)...)
			respMsgBody = append(respMsgBody, encodeBERTLV(asn1OctetString, []byte(community))...)
			respMsgBody = append(respMsgBody, respPDU...)
			respPacket := encodeBERTLV(asn1Sequence, respMsgBody)

			_, _ = pc.WriteTo(respPacket, remoteAddr)
		}
	}()

	h, p, _ := net.SplitHostPort(pc.LocalAddr().String())
	return h, p
}

func TestCheckSNMP_RealUDPMockAgent(t *testing.T) {
	refOID, err := encodeBEROID("1.3.6.1.4.1.8072.3.2.10")
	if err != nil {
		t.Fatalf("encodeBEROID: %v", err)
	}
	mib := map[string][]byte{
		"1.3.6.1.4.1.9999.1.0":   encodeBERInt(72),
		"1.3.6.1.2.1.1.1.0":      encodeBERTLV(asn1OctetString, []byte("Linux core-router-01 6.8.0-generic")),
		"1.3.6.1.2.1.1.3.0":      encodeTestBERUint(asn1TimeTicks, 123456),
		"1.3.6.1.2.1.2.2.1.10.1": encodeTestBERUint(asn1Gauge32, 85),
		"1.3.6.1.2.1.31.1.1.1.6": encodeTestBERUint(asn1Counter64, 9876543210123),
		"1.3.6.1.4.1.9999.2.0":   refOID,
		"1.3.6.1.4.1.9999.3.0":   encodeBERTLV(asn1Null, nil),
		"1.3.6.1.4.1.9999.4.0":   encodeBERTLV(asn1NoSuchInstance, nil),
	}

	host, port := startMockSNMPv2cAgent(t, "secret-ro", mib)
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// 1. INTEGER OK, WARNING, CRITICAL thresholds + perfdata.
	resOK := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.1.0 -w 80 -c 90 -l cpu_pct", host, port),
		Timeout:     3 * time.Second,
	})
	if resOK.ExitCode != 0 || len(resOK.Perfdata) != 1 || resOK.Perfdata[0].Label != "cpu_pct" || resOK.Perfdata[0].Value != 72 {
		t.Fatalf("SNMP INTEGER OK unexpected: %+v", resOK)
	}

	resWarn := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.1.0 -w 70 -c 90 -l cpu_pct", host, port),
		Timeout:     3 * time.Second,
	})
	if resWarn.ExitCode != 1 || !strings.Contains(resWarn.Output, "SNMP WARNING") {
		t.Fatalf("SNMP INTEGER WARNING unexpected: %+v", resWarn)
	}

	resCrit := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.1.0 -w 50 -c 70 -l cpu_pct", host, port),
		Timeout:     3 * time.Second,
	})
	if resCrit.ExitCode != 2 || !strings.Contains(resCrit.Output, "SNMP CRITICAL") {
		t.Fatalf("SNMP INTEGER CRITICAL unexpected: %+v", resCrit)
	}

	// 2. OCTET STRING with leading-dot OID + substring match & mismatch.
	resStrOK := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o .1.3.6.1.2.1.1.1.0 -s core-router-01 -l sysDescr", host, port),
		Timeout:     3 * time.Second,
	})
	if resStrOK.ExitCode != 0 || !strings.Contains(resStrOK.Output, "core-router-01") {
		t.Fatalf("SNMP OCTET STRING OK unexpected: %+v", resStrOK)
	}

	resStrCrit := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o .1.3.6.1.2.1.1.1.0 -s nonexistent-kernel -l sysDescr", host, port),
		Timeout:     3 * time.Second,
	})
	if resStrCrit.ExitCode != 2 || !strings.Contains(resStrCrit.Output, "expected substring") {
		t.Fatalf("SNMP OCTET STRING mismatch unexpected: %+v", resStrCrit)
	}

	// 3. Gauge32 warning threshold + TimeTicks + Counter64 + OID + NULL.
	resGauge := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.2.1.2.2.1.10.1 -w 80 -c 95 -l if_util", host, port),
		Timeout:     3 * time.Second,
	})
	if resGauge.ExitCode != 1 || len(resGauge.Perfdata) != 1 || resGauge.Perfdata[0].Value != 85 {
		t.Fatalf("SNMP Gauge32 unexpected: %+v", resGauge)
	}

	resTicks := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.2.1.1.3.0 -l uptime", host, port),
		Timeout:     3 * time.Second,
	})
	if resTicks.ExitCode != 0 || len(resTicks.Perfdata) != 1 || resTicks.Perfdata[0].Value != 123456 {
		t.Fatalf("SNMP TimeTicks unexpected: %+v", resTicks)
	}

	resC64 := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.2.1.31.1.1.1.6 -l ifHCInOctets", host, port),
		Timeout:     3 * time.Second,
	})
	if resC64.ExitCode != 0 || !strings.Contains(resC64.Output, "9876543210123") {
		t.Fatalf("SNMP Counter64 unexpected: %+v", resC64)
	}

	resOID := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.2.0 -l sysObjectID", host, port),
		Timeout:     3 * time.Second,
	})
	if resOID.ExitCode != 0 || !strings.Contains(resOID.Output, "1.3.6.1.4.1.8072.3.2.10") {
		t.Fatalf("SNMP OID value unexpected: %+v", resOID)
	}

	resNull := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.3.0", host, port),
		Timeout:     3 * time.Second,
	})
	if resNull.ExitCode != 0 || !strings.Contains(resNull.Output, "NULL") {
		t.Fatalf("SNMP NULL value unexpected: %+v", resNull)
	}

	// 4. Unknown OID (NoSuchObject) and NoSuchInstance -> UNKNOWN (3).
	resUnknown := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.99.0", host, port),
		Timeout:     3 * time.Second,
	})
	if resUnknown.ExitCode != 3 || !strings.Contains(resUnknown.Output, "NoSuchObject") {
		t.Fatalf("SNMP NoSuchObject unexpected: %+v", resUnknown)
	}

	resNoInst := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C secret-ro -o 1.3.6.1.4.1.9999.4.0", host, port),
		Timeout:     3 * time.Second,
	})
	if resNoInst.ExitCode != 3 || !strings.Contains(resNoInst.Output, "NoSuchInstance") {
		t.Fatalf("SNMP NoSuchInstance unexpected: %+v", resNoInst)
	}
}

func generateSelfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
}

func startMockNRPEv2Server(t *testing.T, useTLS bool) (host, port string) {
	t.Helper()
	var (
		ln  net.Listener
		err error
	)
	if useTLS {
		cert := generateSelfSignedCert(t)
		ln, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatalf("nrpe listen: %v", err)
	}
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
				var reqRaw [nrpePacketSizeV2]byte
				if _, err := io.ReadFull(c, reqRaw[:]); err != nil {
					return
				}
				reqPkt, err := decodeNRPEv2Packet(reqRaw)
				if err != nil || reqPkt.Version != nrpePacketVersion2 || reqPkt.Type != nrpePacketQuery {
					return
				}

				resp := nrpePacketV2{
					Version: nrpePacketVersion2,
					Type:    nrpePacketResponse,
				}
				corruptCRC := false
				switch reqPkt.Buffer {
				case "_NRPE_CHECK":
					resp.ResultCode = 0
					resp.Buffer = "NRPE v2.15"
				case "check_load!1,2,3":
					resp.ResultCode = 1
					resp.Buffer = "WARNING - load average: 2.10, 1.80, 1.50 | load1=2.10;1.5;3.0;0;"
				case "check_disk":
					resp.ResultCode = 2
					resp.Buffer = "DISK CRITICAL - free space: / 4% | /=96%;80;90;0;100"
				case "bad_crc":
					resp.ResultCode = 0
					resp.Buffer = "NRPE OK - tampered"
					corruptCRC = true
				default:
					resp.ResultCode = 3
					resp.Buffer = fmt.Sprintf("NRPE: Command '%s' not defined", reqPkt.Buffer)
				}

				respRaw, err := encodeNRPEv2Packet(resp)
				if err != nil {
					return
				}
				if corruptCRC {
					respRaw[4] ^= 0xff
				}
				_, _ = c.Write(respRaw[:])
			}(conn)
		}
	}()

	h, p, _ := net.SplitHostPort(ln.Addr().String())
	return h, p
}

func TestCheckNRPE_RealTCPAndTLSMockServer(t *testing.T) {
	plainHost, plainPort := startMockNRPEv2Server(t, false)
	tlsHost, tlsPort := startMockNRPEv2Server(t, true)
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// 1. Plain TCP: default _NRPE_CHECK -> exit 0.
	resOK := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -n", plainHost, plainPort),
		Timeout:     5 * time.Second,
	})
	if resOK.ExitCode != 0 || resOK.Output != "NRPE v2.15" {
		t.Fatalf("NRPE plain TCP OK unexpected: %+v", resOK)
	}

	// 2. Plain TCP: exit 1 with args & perfdata forwarding.
	resWarn := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -n -c check_load -a 1,2,3", plainHost, plainPort),
		Timeout:     5 * time.Second,
	})
	if resWarn.ExitCode != 1 || !strings.Contains(resWarn.Output, "load average") ||
		len(resWarn.Perfdata) != 1 || resWarn.Perfdata[0].Label != "load1" || resWarn.Perfdata[0].Value != 2.10 {
		t.Fatalf("NRPE plain TCP WARNING unexpected: %+v", resWarn)
	}

	// 3. Plain TCP: exit 2 with perfdata forwarding.
	resCrit := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -n -c check_disk", plainHost, plainPort),
		Timeout:     5 * time.Second,
	})
	if resCrit.ExitCode != 2 || !strings.Contains(resCrit.Output, "DISK CRITICAL") ||
		len(resCrit.Perfdata) != 1 || resCrit.Perfdata[0].Label != "/" || resCrit.Perfdata[0].Value != 96 {
		t.Fatalf("NRPE plain TCP CRITICAL unexpected: %+v", resCrit)
	}

	// 4. Plain TCP: corrupted CRC32 response rejected.
	resBadCRC := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -n -c bad_crc", plainHost, plainPort),
		Timeout:     5 * time.Second,
	})
	if resBadCRC.ExitCode != 3 || !strings.Contains(resBadCRC.Output, "CRC32") {
		t.Fatalf("NRPE bad CRC should return exit 3 with CRC32 error, got: %+v", resBadCRC)
	}

	// 5. TLS (-S -k): exit 0 and exit 2 over real TLS handshake.
	resTLSOK := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -S -k -c _NRPE_CHECK", tlsHost, tlsPort),
		Timeout:     5 * time.Second,
	})
	if resTLSOK.ExitCode != 0 || resTLSOK.Output != "NRPE v2.15" {
		t.Fatalf("NRPE TLS OK unexpected: %+v", resTLSOK)
	}

	resTLSCrit := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -k -c check_disk", tlsHost, tlsPort),
		Timeout:     5 * time.Second,
	})
	if resTLSCrit.ExitCode != 2 || len(resTLSCrit.Perfdata) != 1 || resTLSCrit.Perfdata[0].Value != 96 {
		t.Fatalf("NRPE TLS CRITICAL unexpected: %+v", resTLSCrit)
	}
}

func TestIsExternal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "check_http"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	with := NewHybridRunner(WithAllowedPluginDir(dir))
	without := NewHybridRunner()
	for _, tc := range []struct {
		runner *HybridRunner
		req    domain.CheckRequest
		want   bool
	}{
		{with, domain.CheckRequest{CommandArgs: []string{"builtin://check_http", "-H", "a"}}, false},
		{with, domain.CheckRequest{CommandArgs: []string{"check_http"}}, false},
		{with, domain.CheckRequest{CommandLine: filepath.ToSlash(dir) + "/check_http -H a"}, true}, // replaces the built-in check
		{with, domain.CheckRequest{CommandArgs: []string{filepath.Join(dir, "check_tcp")}}, false}, // not there: built-in
		{with, domain.CheckRequest{CommandArgs: []string{filepath.Join(dir, "check_mine")}}, true},
		{with, domain.CheckRequest{CommandArgs: []string{"check_mine"}}, true},
		{with, domain.CheckRequest{}, false},
		{without, domain.CheckRequest{CommandArgs: []string{"check_mine"}}, false}, // refused at once
	} {
		if got := tc.runner.IsExternal(tc.req); got != tc.want {
			t.Errorf("IsExternal(%q %q) = %v", tc.req.CommandLine, tc.req.CommandArgs, got)
		}
	}
}
