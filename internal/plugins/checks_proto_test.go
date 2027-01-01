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
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func loopbackRunner() *HybridRunner {
	p := netguard.MonitoringPolicy()
	p.AllowLoopback = true
	return NewHybridRunner(WithNetPolicy(p))
}

func selfSignedTLSConfig(t *testing.T, notAfter time.Time) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
}

func TestCheckJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-ok" && r.URL.Path == "/auth" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Custom") != "yes" && r.URL.Path == "/hdr" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"ok","components":{"db":{"latency_ms":42.5,"state":"ready"}},"items":[{"msg":"healthy node"}]}`)
	}))
	defer srv.Close()

	r := loopbackRunner()
	ctx := context.Background()

	// OK with dot-path string expect
	res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + " --path components.db.state --expect ready"})
	if res.ExitCode != 0 {
		t.Fatalf("expected OK, got %+v", res)
	}
	// Array index + contains
	res = r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + " --path items.0.msg --contains healthy"})
	if res.ExitCode != 0 {
		t.Fatalf("expected OK on array path, got %+v", res)
	}
	// Numeric thresholds WARNING / CRITICAL
	res = r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + " --path components.db.latency_ms -l db_ms -w 30 -c 60"})
	if res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "db_ms=42.5") {
		t.Fatalf("expected WARNING with perfdata db_ms=42.5, got %+v", res)
	}
	res = r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + " --path components.db.latency_ms -w 10 -c 40"})
	if res.ExitCode != 2 {
		t.Fatalf("expected CRITICAL, got %+v", res)
	}
	// Bearer & header
	res = r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + "/auth --bearer tok-ok --path status --expect ok"})
	if res.ExitCode != 0 {
		t.Fatalf("expected OK with bearer, got %+v", res)
	}
	res = r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + "/hdr --header 'X-Custom: yes' --path status --expect ok"})
	if res.ExitCode != 0 {
		t.Fatalf("expected OK with header, got %+v", res)
	}
	// Missing path -> CRITICAL
	res = r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u " + srv.URL + " --path does.not.exist"})
	if res.ExitCode != 2 {
		t.Fatalf("expected CRITICAL on missing path, got %+v", res)
	}
	// SSRF blocked with default policy
	defRunner := NewHybridRunner()
	res = defRunner.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_json -u http://169.254.169.254/latest/meta-data/"})
	if res.ExitCode != 2 || !strings.Contains(res.Output, "blocked") {
		t.Fatalf("expected IMDS blocked, got %+v", res)
	}
}

func TestCheckSMTP_PlainSTARTTLSImplicit(t *testing.T) {
	tlsCfg := selfSignedTLSConfig(t, time.Now().Add(10*24*time.Hour))

	// STARTTLS mock SMTP server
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
				_, _ = fmt.Fprint(conn, "220 mock.smtp ESMTP ready\r\n")
				br := bufio.NewReader(conn)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					upper := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(upper, "EHLO"):
						_, _ = fmt.Fprint(conn, "250-mock.smtp\r\n250 STARTTLS\r\n")
					case upper == "STARTTLS":
						_, _ = fmt.Fprint(conn, "220 Go ahead\r\n")
						tConn := tls.Server(conn, tlsCfg)
						if err := tConn.Handshake(); err != nil {
							return
						}
						conn = tConn
						br = bufio.NewReader(conn)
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

	// Plain
	res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_smtp -H %s -p %s -e 220", h, p)})
	if res.ExitCode != 0 {
		t.Fatalf("SMTP plain failed: %+v", res)
	}
	// STARTTLS with cert-warn=30 (cert valid 10 days -> WARNING)
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_smtp -H %s -p %s --starttls -k --cert-warn 30 --cert-crit 5", h, p)})
	if res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "cert_days_left=") {
		t.Fatalf("expected SMTP STARTTLS WARNING on cert expiry, got %+v", res)
	}

	// Implicit TLS mock SMTP server
	tln, err := tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tln.Close()
	go func() {
		for {
			c, err := tln.Accept()
			if err != nil {
				return
			}
			_, _ = fmt.Fprint(c, "220 smtps.mock ESMTP\r\n")
			_ = c.Close()
		}
	}()
	th, tp, _ := net.SplitHostPort(tln.Addr().String())
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_smtp -H %s -p %s --implicit-tls -k", th, tp)})
	if res.ExitCode != 0 {
		t.Fatalf("SMTP implicit TLS failed: %+v", res)
	}
}

func TestCheckSSH(t *testing.T) {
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
			_, _ = fmt.Fprint(c, "SSH-2.0-OpenSSH_9.6\r\n")
			_ = c.Close()
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_ssh -H %s -p %s", h, p)})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "OpenSSH_9.6") {
		t.Fatalf("SSH check failed: %+v", res)
	}
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_ssh -H %s -p %s -e SSH-9.9", h, p)})
	if res.ExitCode != 2 {
		t.Fatalf("expected SSH CRITICAL on banner mismatch, got %+v", res)
	}
}

func TestCheckRedis_PingAuthInfo(t *testing.T) {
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
				br := bufio.NewReader(conn)
				authed := false
				for {
					hdr, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if !strings.HasPrefix(hdr, "*") {
						return
					}
					var n int
					_, _ = fmt.Sscanf(hdr, "*%d", &n)
					args := make([]string, n)
					for i := range n {
						_, _ = br.ReadString('\n')
						val, err := br.ReadString('\n')
						if err != nil {
							return
						}
						args[i] = strings.TrimRight(val, "\r\n")
					}
					switch strings.ToUpper(args[0]) {
					case "AUTH":
						if args[len(args)-1] == "s3cr3t" {
							authed = true
							_, _ = fmt.Fprint(conn, "+OK\r\n")
						} else {
							_, _ = fmt.Fprint(conn, "-ERR invalid password\r\n")
						}
					case "PING":
						if !authed {
							_, _ = fmt.Fprint(conn, "-NOAUTH Authentication required\r\n")
							continue
						}
						_, _ = fmt.Fprint(conn, "+PONG\r\n")
					case "INFO":
						info := "# Memory\r\nused_memory:2048\r\nrole:master\r\n"
						_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(info), info)
					}
				}
			}(c)
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()

	// Auth failure -> CRITICAL
	res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_redis -H %s -p %s --password wrong", h, p)})
	if res.ExitCode != 2 {
		t.Fatalf("expected CRITICAL on bad password, got %+v", res)
	}
	// Ping OK
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_redis -H %s -p %s --password s3cr3t", h, p)})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "PONG") {
		t.Fatalf("Redis PING failed: %+v", res)
	}
	// Info numeric WARNING
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_redis -H %s -p %s --password s3cr3t --mode info --metric used_memory -w 1024 -c 4096", h, p)})
	if res.ExitCode != 1 || !strings.Contains(res.Output, "used_memory=2048") {
		t.Fatalf("expected Redis INFO WARNING, got %+v", res)
	}
	// Info string expect
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: fmt.Sprintf("builtin://check_redis -H %s -p %s --password s3cr3t --mode info --metric role --expect master", h, p)})
	if res.ExitCode != 0 {
		t.Fatalf("expected Redis role=master OK, got %+v", res)
	}
}

func TestCheckPostgres_NetguardAndLive(t *testing.T) {
	ctx := context.Background()
	defRunner := NewHybridRunner()
	// Default policy must block loopback/IMDS.
	res := defRunner.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_postgres -H 127.0.0.1 -p 5432 --sslmode disable"})
	if res.ExitCode != 2 || !strings.Contains(res.Output, "blocked") {
		t.Fatalf("expected check_postgres loopback blocked by netguard, got %+v", res)
	}

	dsn := strings.TrimSpace(os.Getenv("FUSHINBAN_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set; skipping live check_postgres modes")
	}
	// Parse host/port/user/password/db from URL
	srvURL := dsn
	var uHost, uPort, uUser, uPass, uDB string
	uDB = "postgres"
	uUser = "postgres"
	uPort = "5432"
	rest := strings.TrimPrefix(srvURL, "postgres://")
	rest = strings.TrimPrefix(rest, "postgresql://")
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		creds := rest[:at]
		rest = rest[at+1:]
		uUser, uPass, _ = strings.Cut(creds, ":")
	}
	hostPort, pathPart, _ := strings.Cut(rest, "/")
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		uHost, uPort = h, p
	} else {
		uHost = hostPort
	}
	if db, _, _ := strings.Cut(pathPart, "?"); db != "" {
		uDB = db
	}
	r := loopbackRunner()
	for _, mode := range []string{"ping", "connections", "replication-lag", "database-size", "tx-age"} {
		res = r.Execute(ctx, domain.CheckRequest{
			CommandLine: fmt.Sprintf("builtin://check_postgres -H %s -p %s -d %s -U %s --password %s --sslmode disable --mode %s", uHost, uPort, uDB, uUser, uPass, mode),
		})
		if res.ExitCode != 0 {
			t.Fatalf("check_postgres mode=%s failed: %+v", mode, res)
		}
	}
}

func TestCheckStatuspage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/summary.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"status":{"indicator":"minor","description":"Minor Service Outage"},
			"components":[
				{"name":"API","status":"operational","group":false},
				{"name":"Object Storage","status":"degraded_performance","group":false},
				{"name":"Core Group","status":"major_outage","group":true}
			],
			"incidents":[{"name":"Object Storage slow","status":"investigating","impact":"minor"}]
		}`)
	}))
	defer srv.Close()
	r := loopbackRunner()

	// Unfiltered -> WARNING (minor)
	res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_statuspage -u " + srv.URL})
	if res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "degraded=1") {
		t.Fatalf("expected WARNING degraded=1, got %+v", res)
	}
	// Component filter matching healthy API -> OK
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_statuspage -u " + srv.URL + " --component API"})
	if res.ExitCode != 0 {
		t.Fatalf("expected OK for operational API component, got %+v", res)
	}
	// Component filter matching nothing -> UNKNOWN
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_statuspage -u " + srv.URL + " --component NoSuchThing"})
	if res.ExitCode != 3 {
		t.Fatalf("expected UNKNOWN for missing component, got %+v", res)
	}
}
