// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func TestNotifySMTP_ExtraBodyCannotInjectRawHTML(t *testing.T) {
	runSend := func(args []string) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		dataCh := make(chan string, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
			_, _ = fmt.Fprint(c, "220 mock.smtp ESMTP\r\n")
			br := bufio.NewReader(c)
			inData := false
			var body strings.Builder
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if inData {
					if line == ".\r\n" {
						dataCh <- body.String()
						inData = false
						_, _ = fmt.Fprint(c, "250 OK\r\n")
						continue
					}
					body.WriteString(line)
					continue
				}
				upper := strings.ToUpper(strings.TrimSpace(line))
				switch {
				case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "MAIL FROM"), strings.HasPrefix(upper, "RCPT TO"):
					_, _ = fmt.Fprint(c, "250 OK\r\n")
				case upper == "DATA":
					_, _ = fmt.Fprint(c, "354 Go\r\n")
					inData = true
				case upper == "QUIT":
					_, _ = fmt.Fprint(c, "221 Bye\r\n")
					return
				}
			}
		}()
		h, port, _ := net.SplitHostPort(ln.Addr().String())
		n := deliveryNotifier(t)
		fullArgs := append([]string{"builtin://notify_smtp", "-H", h, "-p", port, "-t", "ops@example.com"}, args...)
		res := n.SendArgs(context.Background(), fullArgs, domain.NotificationRequest{
			ID: "html-inj", HostName: "web-01", NotificationType: domain.NotificationProblem, State: "CRITICAL",
		})
		if !res.Success {
			t.Fatalf("notify_smtp failed: %+v", res)
		}
		return <-dataCh
	}

	payload := "<html><body><script>alert(1)</script></body></html>"

	// 1. Without --html, <html in positional extraBody MUST NOT auto-promote to text/html.
	plainMsg := runSend([]string{payload})
	if strings.Contains(plainMsg, "text/html") || strings.Contains(plainMsg, "multipart/alternative") {
		t.Fatalf("extraBody unexpectedly promoted plain email to HTML:\n%s", plainMsg)
	}

	// 2. With --html, <html in positional extraBody MUST be HTML-escaped inside <pre>, never injected raw.
	htmlMsg := runSend([]string{"--html", payload})
	_, htmlPart, hasHTML := strings.Cut(htmlMsg, "Content-Type: text/html; charset=UTF-8")
	if !hasHTML {
		t.Fatalf("expected multipart HTML email when --html set:\n%s", htmlMsg)
	}
	if strings.Contains(htmlPart, "<script>alert(1)</script>") {
		t.Fatalf("raw unescaped <script> tag injected into HTML part:\n%s", htmlPart)
	}
	if !strings.Contains(htmlPart, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("expected HTML-escaped extraBody in HTML part:\n%s", htmlPart)
	}
}

func TestSMTPLoginAuth_EnforcesTLSOnNonLoopback(t *testing.T) {
	auth := smtpLoginAuth{username: "u", password: "pw", host: "smtp.example.com"}

	// Unencrypted remote server (e.g. STARTTLS downgrade) MUST be refused.
	if _, _, err := auth.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: false}); err == nil {
		t.Fatal("expected smtpLoginAuth.Start to refuse unencrypted non-loopback connection")
	}

	// Mismatched hostname MUST be refused even with TLS.
	if _, _, err := auth.Start(&smtp.ServerInfo{Name: "other.example.com", TLS: true}); err == nil {
		t.Fatal("expected smtpLoginAuth.Start to refuse mismatched server hostname")
	}

	// Encrypted connection with matching hostname succeeds.
	if mech, _, err := auth.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true}); err != nil || mech != "LOGIN" {
		t.Fatalf("expected TLS LOGIN to succeed, got mech=%q err=%v", mech, err)
	}

	// Loopback without TLS succeeds (matching smtp.PlainAuth).
	localAuth := smtpLoginAuth{username: "u", password: "pw", host: "127.0.0.1"}
	if mech, _, err := localAuth.Start(&smtp.ServerInfo{Name: "127.0.0.1", TLS: false}); err != nil || mech != "LOGIN" {
		t.Fatalf("expected loopback LOGIN to succeed, got mech=%q err=%v", mech, err)
	}

	// Explicit -tls-mode=none opt-in (allowPlaintext=true) succeeds.
	insecureAuth := smtpLoginAuth{username: "u", password: "pw", host: "smtp.example.com", allowPlaintext: true}
	if mech, _, err := insecureAuth.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: false}); err != nil || mech != "LOGIN" {
		t.Fatalf("expected explicit allowPlaintext LOGIN to succeed, got mech=%q err=%v", mech, err)
	}
}

func TestCheckTCP_FragmentedMultiReadExpect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_, _ = conn.Write([]byte("220 "))
				time.Sleep(20 * time.Millisecond)
				_, _ = conn.Write([]byte("mail.example.local "))
				time.Sleep(20 * time.Millisecond)
				_, _ = conn.Write([]byte("ESMTP READY\r\n"))
				// Keep connection open briefly to verify check_tcp stops as soon as expect matches.
				time.Sleep(2 * time.Second)
			}(c)
		}
	}()

	h, p, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	start := time.Now()
	res := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", h, "-p", p, "-e", "ESMTP READY"},
		Timeout:     2 * time.Second,
	})
	elapsed := time.Since(start)
	if res.ExitCode != 0 {
		t.Fatalf("expected fragmented banner match OK, got %+v", res)
	}
	if elapsed > time.Second {
		t.Fatalf("expected check_tcp to stop reading immediately on match, took %v", elapsed)
	}
}

func TestCheckHTTP_ConnectIPAndSNIResetOnCrossHostRedirect(t *testing.T) {
	var mu sync.Mutex
	var targetSNI string
	var targetHit bool

	// Destination HTTPS server (different host/port from origin).
	destSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targetHit = true
		if r.TLS != nil {
			targetSNI = r.TLS.ServerName
		}
		mu.Unlock()
		_, _ = io.WriteString(w, "DEST-OK")
	}))
	defer destSrv.Close()

	// Build redirect target URL using localhost so its hostname differs from initial "origin.example".
	_, destPort, _ := net.SplitHostPort(strings.TrimPrefix(destSrv.URL, "https://"))
	destURL := "https://localhost:" + destPort + "/final"

	// Origin HTTPS server reached via -I 127.0.0.1 --sni origin-sni.example.
	var originSNI string
	originSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.TLS != nil {
			originSNI = r.TLS.ServerName
		}
		mu.Unlock()
		http.Redirect(w, r, destURL, http.StatusFound)
	}))
	defer originSrv.Close()
	_, originPort, _ := net.SplitHostPort(strings.TrimPrefix(originSrv.URL, "https://"))

	pol := netguard.MonitoringPolicy()
	pol.AllowLoopback = true
	runner := NewHybridRunner(WithNetPolicy(pol))
	res := runner.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_http", "-S", "-k",
			"-H", "origin.example", "-p", originPort,
			"-I", "127.0.0.1", "--sni", "origin-sni.example",
			"-f", "follow", "-s", "DEST-OK",
		},
		Timeout: 5 * time.Second,
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected cross-host redirect with -I/--sni to succeed, got %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if originSNI != "origin-sni.example" {
		t.Fatalf("origin SNI = %q, want origin-sni.example", originSNI)
	}
	if !targetHit {
		t.Fatal("expected redirect destination server to be reached")
	}
	if targetSNI != "localhost" {
		t.Fatalf("destination SNI = %q, want localhost (must reset --sni on cross-host redirect)", targetSNI)
	}
	_ = tls.VersionTLS12
}

func v3TrapWithEngineAndMsgID(t *testing.T, engine []byte, user, authProto, authPass, privProto, privPass string, boots, engineTime int64, msgID int32) []byte {
	t.Helper()
	scoped := encodeBERTLV(asn1Sequence, concat(octets(string(engine)), octets(""), encodeBERTLV(snmpPDUTrapV2, trapPDU(t))))
	authKey, macLen, err := snmpDeriveLocalizedKey(authPass, engine, authProto)
	if err != nil {
		t.Fatal(err)
	}
	flags := byte(snmpFlagAuth)
	msgData := scoped
	var privParams []byte
	if privProto != "" {
		flags |= snmpFlagPriv
		privKey, _, err := snmpDeriveLocalizedKey(privPass, engine, authProto)
		if err != nil {
			t.Fatal(err)
		}
		cipher, pp, err := snmpEncryptScopedPDU(privProto, privKey, boots, engineTime, scoped)
		if err != nil {
			t.Fatal(err)
		}
		privParams = pp
		msgData = encodeBERTLV(asn1OctetString, cipher)
	}
	msg := encodeSNMPv3Raw(msgID, flags, snmpUSMParams{
		EngineID: engine, EngineBoots: boots, EngineTime: engineTime, UserName: user,
		AuthParams: make([]byte, macLen), PrivParams: privParams,
	}, msgData)
	if err := signSNMPv3Message(msg, authKey, authProto); err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestSNMPTrapV3_EngineIDBindingExactReplayAndLRU(t *testing.T) {
	users, err := ReadTrapUsers(strings.NewReader(`
createUser -e 0x8000000001020304 bob MD5 "bob passphrase"
createUser alice SHA256 "auth passphrase" AES "priv passphrase"
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || len(users[0].EngineID) != 8 {
		t.Fatalf("expected EngineID preserved for bob, got %+v", users)
	}

	d, err := NewTrapDecoder(nil, users)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	d.now = func() time.Time { return now }
	d.maxEngines = 3

	bobEngine := []byte{0x80, 0, 0, 0, 1, 2, 3, 4}
	wrongEngine := []byte{0x80, 0, 0, 0, 9, 9, 9, 9}

	// 1. EngineID binding enforced: bob with wrong EngineID is refused.
	badBob := v3TrapWithEngineAndMsgID(t, wrongEngine, "bob", "MD5", "bob passphrase", "", "", 1, 100, 1)
	if _, _, err := d.Decode(badBob, trapSource); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("expected bob with mismatched EngineID refused, got %v", err)
	}
	// bob with matching EngineID is accepted.
	goodBob := v3TrapWithEngineAndMsgID(t, bobEngine, "bob", "MD5", "bob passphrase", "", "", 1, 100, 1)
	if _, _, err := d.Decode(goodBob, trapSource); err != nil {
		t.Fatalf("expected bob with matching EngineID accepted, got %v", err)
	}

	// 2. Exact duplicate replay INSIDE the 150s window MUST be rejected!
	if _, _, err := d.Decode(goodBob, trapSource); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("expected exact replay inside 150s window refused, got %v", err)
	}
	// Same second, different msgID MUST be accepted.
	goodBob2 := v3TrapWithEngineAndMsgID(t, bobEngine, "bob", "MD5", "bob passphrase", "", "", 1, 100, 2)
	if _, _, err := d.Decode(goodBob2, trapSource); err != nil {
		t.Fatalf("expected distinct msgID in same second accepted, got %v", err)
	}

	// 3. Bounded LRU eviction: filling capacity=3 evicts ONLY the least-recently-used engine,
	//    never wiping all entries!
	e1 := []byte{0x80, 0, 0, 1}
	e2 := []byte{0x80, 0, 0, 2}
	e3 := []byte{0x80, 0, 0, 3}
	m1 := v3TrapWithEngineAndMsgID(t, e1, "alice", "SHA256", "auth passphrase", "AES", "priv passphrase", 1, 200, 10)
	m2 := v3TrapWithEngineAndMsgID(t, e2, "alice", "SHA256", "auth passphrase", "AES", "priv passphrase", 1, 200, 11)
	m3 := v3TrapWithEngineAndMsgID(t, e3, "alice", "SHA256", "auth passphrase", "AES", "priv passphrase", 1, 200, 12)
	if _, _, err := d.Decode(m1, trapSource); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.Decode(m2, trapSource); err != nil {
		t.Fatal(err)
	}
	// Now LRU order (MRU -> LRU) is: e2, e1, bobEngine (size=3).
	// Sending m3 must evict ONLY bobEngine, preserving e1 and e2 anti-replay state!
	if _, _, err := d.Decode(m3, trapSource); err != nil {
		t.Fatal(err)
	}
	if len(d.engines) != 3 {
		t.Fatalf("expected 3 engines retained via LRU, got %d", len(d.engines))
	}
	// Replaying m1 and m2 MUST STILL BE REFUSED (not wiped!).
	if _, _, err := d.Decode(m1, trapSource); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("LRU eviction wiped active engine e1 anti-replay state: err=%v", err)
	}
	if _, _, err := d.Decode(m2, trapSource); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("LRU eviction wiped active engine e2 anti-replay state: err=%v", err)
	}
}

func TestReadTrapUsers_RejectsInvalidEngineID(t *testing.T) {
	if _, err := ReadTrapUsers(strings.NewReader("createUser -e nothex bob MD5 pass")); err == nil {
		t.Fatal("expected invalid -e hex engineID to be rejected")
	}
	if _, err := ReadTrapUsers(strings.NewReader("createUser -e")); err == nil {
		t.Fatal("expected dangling -e to be rejected")
	}
}
