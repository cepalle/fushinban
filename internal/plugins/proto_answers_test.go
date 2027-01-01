// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/domain"
)

// serveTCP answers every connection with handle and returns the port.
func serveTCP(t *testing.T, ln net.Listener, handle func(net.Conn)) string {
	t.Helper()
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				handle(conn)
			}()
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func listenLoopback(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func TestCheckJSON_Options(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := map[string]string{"/number": `42`, "/text": `"up"`, "/pipe": `{"state":"a|b","load":0.5}`, "/broken": `<html>`}[r.URL.Path]
		_, _ = fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	r := loopbackRunner()
	for _, tc := range []struct {
		args         string
		want         int
		output, perf string
	}{
		// Without --path, the options apply to the whole document.
		{"-u /number -w 30 -c 60", 1, "document=42", "value=42;30;60"},
		{"-u /number -w 50 -c 60", 0, "document=42", "value=42;50;60"},
		{"-u /text --expect up", 0, "", ""},
		{"-u /text --expect down", 2, `expected "down"`, ""},
		{"-u /pipe --contains nothing", 2, "does not contain", ""},
		{"-u /pipe --contains load", 0, "", ""},
		{"-u /pipe -w 1 -c 2", 3, "more precise --path", ""},
		{"-u /pipe --path state -w 1", 3, "non-numeric", ""},
		{"-u /pipe --path state", 0, "state=a¦b", "time="},
		{"-u /number -m HEAD", 0, "HTTP 200", "time="},
		{"-u /number -m HEAD -w 1", 3, "HEAD has no body", ""},
		{"-u /broken", 2, "invalid JSON", ""},
		// Thresholds typed in seconds are converted to the unit of the performance data.
		{"-u /number --time-warn 2 --time-crit 5.5", 0, "", ";2000;5500;0"},
	} {
		res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_json -H " + srv.URL + " " + tc.args})
		if res.ExitCode != tc.want || !strings.Contains(res.Output, tc.output) || !strings.Contains(res.PerfdataRaw, tc.perf) {
			t.Errorf("%s: got exit=%d output=%q perf=%q", tc.args, res.ExitCode, res.Output, res.PerfdataRaw)
		}
	}
}

// A renewed certificate must be seen at the next check, whatever the TLS version.
func TestCertificateRenewalIsSeen(t *testing.T) {
	expiring := &selfSignedTLSConfig(t, time.Now().Add(3*24*time.Hour)).Certificates[0]
	renewed := &selfSignedTLSConfig(t, time.Now().Add(90*24*time.Hour)).Certificates[0]
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		var current atomic.Pointer[tls.Certificate]
		current.Store(expiring)
		port := serveTCP(t, tls.NewListener(listenLoopback(t), &tls.Config{
			MinVersion: tls.VersionTLS12, MaxVersion: version,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return current.Load(), nil },
		}), func(conn net.Conn) {
			_, _ = fmt.Fprint(conn, "220 mx ESMTP\r\n")
			_, _ = conn.Read(make([]byte, 16))
		})
		r := loopbackRunner()
		for _, command := range []string{
			"builtin://check_smtp -H 127.0.0.1 --implicit-tls -k --cert-warn 20 --cert-crit 5 -p " + port,
			"builtin://check_tls -H 127.0.0.1 -k -w 20 -c 5 -p " + port,
		} {
			current.Store(expiring)
			for range 2 {
				if res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: command}); res.ExitCode != 2 {
					t.Fatalf("TLS %x: expected CRITICAL before the renewal, got %+v", version, res)
				}
			}
			current.Store(renewed)
			if res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: command}); res.ExitCode != 0 {
				t.Fatalf("TLS %x: the renewed certificate was not seen: %+v", version, res)
			}
		}
	}
}

func TestCheckSMTP_MultilineBanner(t *testing.T) {
	port := serveTCP(t, listenLoopback(t), func(conn net.Conn) {
		_, _ = fmt.Fprint(conn, "220-mx.example.com ESMTP | no spam\r\n220 ready\r\n")
		_, _ = conn.Read(make([]byte, 16))
	})
	res := loopbackRunner().Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_smtp -H 127.0.0.1 -p " + port})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "ESMTP ¦ no spam / 220 ready") || !strings.HasPrefix(res.PerfdataRaw, "time=") {
		t.Fatalf("got %+v", res)
	}
}

// sslmode "prefer" is the default: a server without TLS must still be reached in plain text.
func TestCheckPostgres_PreferWithoutTLS(t *testing.T) {
	const sslRequest = 80877103
	port := serveTCP(t, listenLoopback(t), func(conn net.Conn) {
		br := bufio.NewReader(conn)
		var header [8]byte
		if _, err := io.ReadFull(br, header[:]); err != nil {
			return
		}
		if binary.BigEndian.Uint32(header[4:]) == sslRequest {
			_, _ = conn.Write([]byte("N"))
			return
		}
		msg := "SFATAL\x00VFATAL\x00C28P01\x00Mpassword authentication failed\x00\x00"
		_, _ = conn.Write(append(binary.BigEndian.AppendUint32([]byte("E"), uint32(len(msg)+4)), msg...))
	})
	r := loopbackRunner()
	res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_postgres -H 127.0.0.1 -p " + port})
	if res.ExitCode != 2 || !strings.Contains(res.Output, "password authentication failed") {
		t.Fatalf("the plain-text attempt did not reach the server: %+v", res)
	}
	res = r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_postgres --sslmode require -H 127.0.0.1 -p " + port})
	if res.ExitCode != 2 || strings.Contains(res.Output, "password authentication failed") {
		t.Fatalf("sslmode require must not fall back to plain text: %+v", res)
	}
}

func TestCheckPostgres_UnprivilegedRole(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FUSHINBAN_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	const role = "fushinban_probe_test"
	drop := func() {
		if _, err := admin.Exec(ctx, "DROP ROLE IF EXISTS "+role); err != nil {
			t.Errorf("drop role: %v", err)
		}
	}
	drop()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN PASSWORD 'probe'"); err != nil {
		t.Skipf("the test account cannot create a role: %v", err)
	}
	defer drop()

	cfg := admin.Config()
	command := fmt.Sprintf("builtin://check_postgres -H %s -p %d -d %s -U %s --password probe --mode ", cfg.Host, cfg.Port, cfg.Database, role)
	r := loopbackRunner()
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: command + "tx-age"}); res.ExitCode != 3 || !strings.Contains(res.Output, "pg_monitor") {
		t.Fatalf("tx-age cannot answer without the rights, got %+v", res)
	}
	if _, err := admin.Exec(ctx, "GRANT pg_monitor TO "+role); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ping", "connections", "tx-age -w 86400 -c 86400", "replication-lag"} {
		if res := r.Execute(ctx, domain.CheckRequest{CommandLine: command + mode}); res.ExitCode != 0 {
			t.Fatalf("mode %s with pg_monitor: %+v", mode, res)
		}
	}
}
