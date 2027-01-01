// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func TestCheckHTTP_ExtendedFlags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/post":
			b, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.Header.Get("X-Probe") != "fushinban" || r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("alice:secret")) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprintf(w, "ACK:%s Host:%s", string(b), r.Host)
		case "/put":
			if r.Method != http.MethodPut {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_, _ = fmt.Fprint(w, "Healthy Service 42")
		}
	}))
	defer srv.Close()

	_, srvPort, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	r := loopbackRunner()
	ctx := context.Background()

	// POST + Content-Type + Basic Auth + custom header + Host override + IP override + regex
	res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_http",
			"-u", "http://vhost.example:" + srvPort + "/post",
			"-I", "127.0.0.1",
			"-P", `{"ok":true}`,
			"-T", "application/json",
			"-a", "alice:secret",
			"--header", "X-Probe: fushinban",
			"-r", `ACK:\{"ok":true\}.*Host:vhost\.example`,
		},
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected check_http POST+IP+auth+regex OK, got %+v", res)
	}

	// Custom method -j PUT + case-insensitive regex -R
	res = r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/put", "-j", "PUT", "-R", "healthy service \\d+"},
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected check_http PUT -R OK, got %+v", res)
	}

	// Case-sensitive -r fails on lowercase
	res = r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/put", "-j", "PUT", "-r", "healthy service"},
	})
	if res.ExitCode != 2 {
		t.Fatalf("expected check_http -r mismatch CRITICAL, got %+v", res)
	}

	// SSRF guard still blocks -I 169.254.169.254
	defRunner := NewHybridRunner()
	res = defRunner.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", "http://public.example/", "-I", "169.254.169.254"},
	})
	if res.ExitCode != 2 || !strings.Contains(res.Output, "blocked") {
		t.Fatalf("expected netguard to block IMDS -I override, got %+v", res)
	}

	// HTTPS with --sni and -I override
	tlsCfg := selfSignedTLSConfig(t, time.Now().Add(48*time.Hour))
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.ServerName != "localhost" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprint(w, "TLS-SNI-OK")
	}))
	ts.TLS = tlsCfg
	ts.StartTLS()
	defer ts.Close()
	_, tsPort, _ := net.SplitHostPort(strings.TrimPrefix(ts.URL, "https://"))
	res = r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_http", "-S", "-k", "-H", "other.example", "-p", tsPort, "-I", "127.0.0.1", "--sni", "localhost", "-r", "TLS-SNI-OK",
		},
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected HTTPS --sni check_http OK, got %+v", res)
	}
}

func TestCheckTCP_SendExpectQuitAndTLS(t *testing.T) {
	tlsCfg := selfSignedTLSConfig(t, time.Now().Add(24*time.Hour))
	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	quitSeen := make(chan bool, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(line) == "PING" {
					_, _ = fmt.Fprint(conn, "PONG\r\n")
				}
				q, err := br.ReadString('\n')
				if err == nil && strings.TrimSpace(q) == "QUIT" {
					select {
					case quitSeen <- true:
					default:
					}
				}
			}(c)
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	res := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", h, "-p", p, "-S", "-k", "-s", `PING\r\n`, "-e", "PONG", "-q", `QUIT\r\n`},
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected check_tcp TLS send/expect/quit OK, got %+v", res)
	}
	select {
	case <-quitSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("expected QUIT string to be sent")
	}

	res = r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", h, "-p", p, "-S", "-k", "-s", `PING\r\n`, "-e", "NOPE"},
	})
	if res.ExitCode != 2 {
		t.Fatalf("expected check_tcp expect mismatch CRITICAL, got %+v", res)
	}
}

func TestCheckDNS_CustomServerAndRecordTypes(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()

	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			msg := buf[:n]
			if len(msg) < 12 {
				continue
			}
			id := msg[0:2]
			_, qEnd, err := decodeDNSName(msg, 12)
			if err != nil || qEnd+4 > len(msg) {
				continue
			}
			qtype := binary.BigEndian.Uint16(msg[qEnd : qEnd+2])
			question := msg[12 : qEnd+4]

			var resp []byte
			hdr := make([]byte, 12)
			copy(hdr[0:2], id)
			binary.BigEndian.PutUint16(hdr[2:4], 0x8400) // QR=1, AA=1
			binary.BigEndian.PutUint16(hdr[4:6], 1)
			binary.BigEndian.PutUint16(hdr[6:8], 1)
			resp = append(resp, hdr...)
			resp = append(resp, question...)
			// Pointer to question name (0xC00C)
			resp = append(resp, 0xC0, 0x0C)
			var ansMeta [10]byte
			binary.BigEndian.PutUint16(ansMeta[0:2], qtype)
			binary.BigEndian.PutUint16(ansMeta[2:4], dnsClassIN)
			binary.BigEndian.PutUint32(ansMeta[4:8], 60)

			var rdata []byte
			switch qtype {
			case dnsTypeMX:
				rdata = []byte{0, 10, 4, 'm', 'a', 'i', 'l', 7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 0}
			case dnsTypeTXT:
				txt := "v=spf1 include:example.com ~all"
				rdata = append([]byte{byte(len(txt))}, []byte(txt)...)
			case dnsTypeCNAME:
				rdata = []byte{6, 't', 'a', 'r', 'g', 'e', 't', 7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 0}
			case dnsTypeSRV:
				rdata = []byte{0, 10, 0, 5, 0x01, 0xBB, 3, 'a', 'p', 'i', 7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 0}
			case dnsTypePTR:
				rdata = []byte{3, 'w', 'e', 'b', 7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 0}
			default:
				rdata = []byte{203, 0, 113, 42}
			}
			binary.BigEndian.PutUint16(ansMeta[8:10], uint16(len(rdata)))
			resp = append(resp, ansMeta[:]...)
			resp = append(resp, rdata...)
			_, _ = pc.WriteTo(resp, addr)
		}
	}()

	r := loopbackRunner()
	ctx := context.Background()
	srvAddr := pc.LocalAddr().String()

	cases := []struct {
		qtype  string
		host   string
		expect string
	}{
		{"A", "example.com", "203.0.113.42"},
		{"MX", "example.com", "10 mail.example"},
		{"TXT", "example.com", "v=spf1"},
		{"CNAME", "www.example.com", "target.example"},
		{"SRV", "_https._tcp.example.com", "10 5 443 api.example"},
		{"PTR", "203.0.113.42", "web.example"},
	}
	for _, tc := range cases {
		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_dns", "-s", srvAddr, "-H", tc.host, "-q", tc.qtype, "-A", "-a", tc.expect},
		})
		if res.ExitCode != 0 {
			t.Fatalf("check_dns qtype=%s failed: %+v", tc.qtype, res)
		}
	}

	// Default policy must block private/IMDS DNS server
	defRunner := NewHybridRunner()
	res := defRunner.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_dns", "-s", "169.254.169.254:53", "-H", "example.com", "-q", "MX"},
	})
	if res.ExitCode != 2 || !strings.Contains(res.Output, "blocked") {
		t.Fatalf("expected netguard to block IMDS DNS server, got %+v", res)
	}
}

func TestCheckSMTP_AuthAndCustomCmd(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = fmt.Fprint(conn, "220 mock.smtp ESMTP\r\n")
				br := bufio.NewReader(conn)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					upper := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(upper, "EHLO"):
						_, _ = fmt.Fprint(conn, "250-mock.smtp\r\n250 AUTH PLAIN LOGIN\r\n")
					case strings.HasPrefix(upper, "AUTH PLAIN "):
						want := base64.StdEncoding.EncodeToString([]byte("\x00alice\x00s3cr3t"))
						if strings.TrimPrefix(trimmed, "AUTH PLAIN ") == want {
							_, _ = fmt.Fprint(conn, "235 OK\r\n")
						} else {
							_, _ = fmt.Fprint(conn, "535 Auth failed\r\n")
						}
					case upper == "AUTH LOGIN":
						_, _ = fmt.Fprint(conn, "334 VXNlcm5hbWU6\r\n")
						u, _ := br.ReadString('\n')
						_, _ = fmt.Fprint(conn, "334 UGFzc3dvcmQ6\r\n")
						p, _ := br.ReadString('\n')
						if strings.TrimSpace(u) == base64.StdEncoding.EncodeToString([]byte("alice")) &&
							strings.TrimSpace(p) == base64.StdEncoding.EncodeToString([]byte("s3cr3t")) {
							_, _ = fmt.Fprint(conn, "235 OK\r\n")
						} else {
							_, _ = fmt.Fprint(conn, "535 Auth failed\r\n")
						}
					case strings.HasPrefix(upper, "NOOP"):
						_, _ = fmt.Fprint(conn, "250 OK\r\n")
					case upper == "QUIT":
						_, _ = fmt.Fprint(conn, "221 Bye\r\n")
						return
					}
				}
			}(c)
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	ctx := context.Background()

	if res := r.Execute(ctx, domain.CheckRequest{CommandArgs: []string{"builtin://check_smtp", "-H", h, "-p", p, "-A", "PLAIN", "-U", "alice", "-P", "s3cr3t", "-C", "NOOP"}}); res.ExitCode != 0 {
		t.Fatalf("SMTP AUTH PLAIN failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandArgs: []string{"builtin://check_smtp", "-H", h, "-p", p, "-A", "LOGIN", "-U", "alice", "-P", "s3cr3t"}}); res.ExitCode != 0 {
		t.Fatalf("SMTP AUTH LOGIN failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandArgs: []string{"builtin://check_smtp", "-H", h, "-p", p, "-A", "LOGIN", "-U", "alice", "-P", "wrong"}}); res.ExitCode != 2 {
		t.Fatalf("expected SMTP bad auth CRITICAL, got %+v", res)
	}
}

func TestCheckSSH_RemoteVersion(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = fmt.Fprint(c, "SSH-2.0-OpenSSH_9.6p1 Ubuntu\r\n")
			_ = c.Close()
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	if res := r.Execute(context.Background(), domain.CheckRequest{CommandArgs: []string{"builtin://check_ssh", "-H", h, "-p", p, "-r", "OpenSSH_9.6"}}); res.ExitCode != 0 {
		t.Fatalf("expected SSH -r OK, got %+v", res)
	}
	if res := r.Execute(context.Background(), domain.CheckRequest{CommandArgs: []string{"builtin://check_ssh", "-H", h, "-p", p, "-r", "OpenSSH_8.9"}}); res.ExitCode != 2 {
		t.Fatalf("expected SSH -r mismatch CRITICAL, got %+v", res)
	}
}

func TestCheckSNMP_V1(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			msgBody, _, err := expectTLV(buf[:n], asn1Sequence, "seq")
			if err != nil {
				continue
			}
			verB, rest, err := expectTLV(msgBody, asn1Integer, "ver")
			if err != nil {
				continue
			}
			ver, _ := decodeBERInt(verB)
			if ver != snmpVersion1 {
				continue
			}
			commB, rest, _ := expectTLV(rest, asn1OctetString, "comm")
			pduB, _, _ := expectTLV(rest, snmpPDUGetRequest, "pdu")
			reqIDB, _, _ := expectTLV(pduB, asn1Integer, "reqid")
			reqID, _ := decodeBERInt(reqIDB)

			oidTLV, _ := encodeBEROID("1.3.6.1.2.1.1.1.0")
			vb := encodeBERTLV(asn1Sequence, append(oidTLV, encodeBERTLV(asn1OctetString, []byte("Linux v1"))...))
			vbList := encodeBERTLV(asn1Sequence, vb)
			var respPDU []byte
			respPDU = append(respPDU, encodeBERInt(reqID)...)
			respPDU = append(respPDU, encodeBERInt(0)...)
			respPDU = append(respPDU, encodeBERInt(0)...)
			respPDU = append(respPDU, vbList...)
			var respMsg []byte
			respMsg = append(respMsg, encodeBERInt(snmpVersion1)...)
			respMsg = append(respMsg, encodeBERTLV(asn1OctetString, commB)...)
			respMsg = append(respMsg, encodeBERTLV(snmpPDUGetResponse, respPDU)...)
			_, _ = pc.WriteTo(encodeBERTLV(asn1Sequence, respMsg), addr)
		}
	}()
	h, p, _ := net.SplitHostPort(pc.LocalAddr().String())
	r := loopbackRunner()
	res := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://check_snmp", "-P", "1", "-H", h, "-p", p, "-C", "public", "-o", "1.3.6.1.2.1.1.1.0"},
	})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "Linux v1") {
		t.Fatalf("expected SNMPv1 OK, got %+v", res)
	}
}

func TestNotifier_WebhookHeadersHMAC_SMTPLoginHTML(t *testing.T) {
	var gotHeader, gotSig string
	var gotBody []byte
	wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("X-Tenant")
		gotSig = r.Header.Get("X-Fushinban-Signature-256")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer wh.Close()

	p := netguard.DefaultStrictPolicy()
	p.AllowLoopback = true
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierNetPolicy(p))
	res := n.SendArgs(context.Background(), []string{
		"builtin://notify_webhook", wh.URL, "--header", "X-Tenant: acme", "--secret", "topsecret",
	}, domain.NotificationRequest{
		ID: "n1", HostName: "web-01", NotificationType: domain.NotificationProblem, State: "CRITICAL", Output: "boom",
	})
	if !res.Success {
		t.Fatalf("webhook failed: %+v", res)
	}
	if gotHeader != "acme" {
		t.Fatalf("expected X-Tenant=acme, got %q", gotHeader)
	}
	mac := hmac.New(sha256.New, []byte("topsecret"))
	mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature mismatch: got=%q want=%q", gotSig, wantSig)
	}

	// SMTP AUTH LOGIN + multipart/alternative HTML
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dataCh := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = fmt.Fprint(c, "220 mock.smtp ESMTP\r\n")
		br := bufio.NewReader(c)
		inData := false
		var data strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					dataCh <- data.String()
					inData = false
					_, _ = fmt.Fprint(c, "250 Queued\r\n")
					continue
				}
				data.WriteString(line)
				continue
			}
			upper := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(upper, "EHLO"):
				_, _ = fmt.Fprint(c, "250-mock.smtp\r\n250 AUTH LOGIN\r\n")
			case upper == "AUTH LOGIN":
				_, _ = fmt.Fprint(c, "334 VXNlcm5hbWU6\r\n")
				_, _ = br.ReadString('\n')
				_, _ = fmt.Fprint(c, "334 UGFzc3dvcmQ6\r\n")
				_, _ = br.ReadString('\n')
				_, _ = fmt.Fprint(c, "235 OK\r\n")
			case strings.HasPrefix(upper, "MAIL FROM"), strings.HasPrefix(upper, "RCPT TO"):
				_, _ = fmt.Fprint(c, "250 OK\r\n")
			case upper == "DATA":
				_, _ = fmt.Fprint(c, "354 End data with <CR><LF>.<CR><LF>\r\n")
				inData = true
			case upper == "QUIT":
				_, _ = fmt.Fprint(c, "221 Bye\r\n")
				return
			}
		}
	}()
	h, port, _ := net.SplitHostPort(ln.Addr().String())
	res = n.SendArgs(context.Background(), []string{
		"builtin://notify_smtp", "-H", h, "-p", port, "-t", "ops@example.com", "-u", "u", "-P", "pw", "-A", "LOGIN", "--html",
	}, domain.NotificationRequest{
		ID: "n2", HostName: "web-01", NotificationType: domain.NotificationProblem, State: "CRITICAL", Output: "<alert>",
	})
	if !res.Success {
		t.Fatalf("SMTP LOGIN HTML failed: %+v", res)
	}
	rawMsg := <-dataCh
	if !strings.Contains(rawMsg, "multipart/alternative") || !strings.Contains(rawMsg, "text/html") || !strings.Contains(rawMsg, "&lt;alert&gt;") {
		t.Fatalf("expected escaped HTML multipart email, got:\n%s", rawMsg)
	}
}

func TestDynamicEnvMacros_StripsSecrets(t *testing.T) {
	dir := t.TempDir()
	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(dir, "dyn_env.cmd")
		if err := os.WriteFile(scriptPath, []byte("@echo off\r\nset\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(dir, "dyn_env.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nenv\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	dyn := map[string]string{
		"NAGIOS_HOSTNAME":           "dyn-host",
		"FUSHINBAN_MACRO_TIER":      "gold",
		"FUSHINBAN_MACRO_API_TOKEN": "must-strip",
		"FUSHINBAN_JWT_SECRET":      "must-strip-jwt",
		"EVIL_VAR":                  "must-strip-evil",
	}

	runner := NewHybridRunner(WithAllowedPluginDir(dir))
	res := runner.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{filepath.Base(scriptPath)}, Timeout: 5 * time.Second, Env: dyn,
	})
	if res.ExitCode != 0 {
		t.Fatalf("Execute with macro environment failed: %+v", res)
	}
	out := res.Output + "\n" + res.LongOutput
	if !strings.Contains(out, "NAGIOS_HOSTNAME=dyn-host") || !strings.Contains(out, "FUSHINBAN_MACRO_TIER=gold") {
		t.Fatalf("missing expected dynamic macro env vars:\n%s", out)
	}
	for _, bad := range []string{"must-strip", "FUSHINBAN_MACRO_API_TOKEN", "FUSHINBAN_JWT_SECRET", "EVIL_VAR"} {
		if strings.Contains(out, bad) {
			t.Fatalf("dynamic env leaked forbidden key/value %q:\n%s", bad, out)
		}
	}

	notifier := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierAllowedPluginDir(dir))
	nRes := notifier.SendArgs(context.Background(), []string{filepath.Base(scriptPath)}, domain.NotificationRequest{
		ID: "dyn-n", HostName: "dyn-host", Timeout: 5 * time.Second, Env: dyn,
	})
	if !nRes.Success {
		t.Fatalf("SendArgs with macro environment failed: %+v", nRes)
	}
	if !strings.Contains(nRes.Output, "NAGIOS_HOSTNAME=dyn-host") || !strings.Contains(nRes.Output, "FUSHINBAN_MACRO_TIER=gold") {
		t.Fatalf("notifier missing expected dynamic macro env vars:\n%s", nRes.Output)
	}
	for _, bad := range []string{"must-strip", "FUSHINBAN_MACRO_API_TOKEN", "FUSHINBAN_JWT_SECRET", "EVIL_VAR"} {
		if strings.Contains(nRes.Output, bad) {
			t.Fatalf("notifier dynamic env leaked forbidden key/value %q:\n%s", bad, nRes.Output)
		}
	}
}

func TestNoBodyDoesNotWaitForAnEndlessPage(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r := loopbackRunner()
	start := time.Now()
	res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL, "-j", "GET", "--no-body"},
	})
	if took := time.Since(start); res.ExitCode != 0 || took > 2*time.Second {
		t.Fatalf("after %s: %+v", took, res)
	}
}
