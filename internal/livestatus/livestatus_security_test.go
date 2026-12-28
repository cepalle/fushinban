// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestExecute_CaseInsensitivePushdownUnknownColumnsAndRegexCap(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)

	// 1. Case-insensitive matching on host_name, realm, and groups (regression for pushdown bug).
	res, err := Execute(ctx, st, "GET services\nColumns: host_name description\nFilter: host_name = WEB-01\n")
	if err != nil {
		t.Fatalf("case-insensitive host_name query failed: %v", err)
	}
	if res.Count != 2 {
		t.Fatalf("expected 2 services for WEB-01 (case-insensitive), got %d: %+v", res.Count, res.Rows)
	}

	res, err = Execute(ctx, st, "GET hosts\nColumns: name realm\nFilter: realm = europe\nFilter: groups >= PROD\n")
	if err != nil {
		t.Fatalf("case-insensitive realm/groups query failed: %v", err)
	}
	if res.Count != 1 || res.Rows[0][0] != "web-01" {
		t.Fatalf("expected web-01 for realm=europe & groups>=PROD, got %+v", res)
	}

	// 2. Reject unknown Columns explicitly with 400.
	_, err = Execute(ctx, st, "GET hosts\nColumns: name nonexistent_column\n")
	if err == nil || StatusCode(err) != 400 || !strings.Contains(err.Error(), "unknown column") {
		t.Fatalf("expected 400 unknown column error, got: %v", err)
	}

	// 3. Reject overly long regex (> 512 chars) with 400.
	longRegex := strings.Repeat("a", maxFilterRegexLen+1)
	_, err = Execute(ctx, st, "GET hosts\nFilter: name ~ "+longRegex+"\n")
	if err == nil || StatusCode(err) != 400 || !strings.Contains(err.Error(), "maximum length") {
		t.Fatalf("expected 400 regex length cap error, got: %v", err)
	}

	// Regex right at the limit is allowed.
	okRegex := strings.Repeat("a", maxFilterRegexLen)
	if _, err := Execute(ctx, st, "GET hosts\nFilter: name ~ "+okRegex+"\n"); err != nil {
		t.Fatalf("expected regex of length %d to succeed, got: %v", maxFilterRegexLen, err)
	}
}

func TestTCPServer_OOMLineNoNewlineRejectedBounded(t *testing.T) {
	// Direct unit check on readQueryBlock with a multi-MB single line without '\n'.
	giant := strings.Repeat("X", 2*1024*1024)
	_, _, err := readQueryBlock(bufio.NewReaderSize(strings.NewReader(giant), 8192), 1024)
	if !errors.Is(err, errQueryTooLarge) {
		t.Fatalf("expected errQueryTooLarge on oversized line without newline, got: %v", err)
	}

	// End-to-end TCP test with small MaxQuerySize.
	st := seedTestStore(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewTCPServer(TCPServerOptions{
		Store:        st,
		ReadTimeout:  2 * time.Second,
		WriteTimeout: 2 * time.Second,
		MaxQuerySize: 256,
	})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Send 1 MiB without a newline; server must reject immediately without OOM.
	go func() {
		_, _ = conn.Write([]byte(strings.Repeat("A", 64*1024)))
	}()

	code, body := readFixed16Response(t, bufio.NewReader(conn))
	if code != 400 || !strings.Contains(string(body), "exceeds maximum") {
		t.Fatalf("expected 400 query too large, got %d %q", code, string(body))
	}

	cancel()
	<-done
}

func TestTCPServer_DefaultAddrMaxConnectionsCIDRAndTLS(t *testing.T) {
	if defaultListenAddr != "127.0.0.1:6557" {
		t.Fatalf("expected loopback default listen addr 127.0.0.1:6557, got %q", defaultListenAddr)
	}

	st := seedTestStore(t)

	// 1. MaxConnections semaphore blocks connections past limit with 503.
	t.Run("max_connections", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := NewTCPServer(TCPServerOptions{
			Store:          st,
			ReadTimeout:    3 * time.Second,
			WriteTimeout:   3 * time.Second,
			MaxConnections: 1,
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ctx, ln) }()

		// Hold slot 1 with an active KeepAlive connection.
		c1, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c1.Close()
		_, _ = c1.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\nKeepAlive: on\n\n"))
		code1, _ := readFixed16Response(t, bufio.NewReader(c1))
		if code1 != 200 {
			t.Fatalf("first client expected 200, got %d", code1)
		}

		// Second concurrent connection must be rejected with 503.
		c2, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c2.Close()
		code2, body2 := readFixed16Response(t, bufio.NewReader(c2))
		if code2 != 503 || !strings.Contains(string(body2), "connection limit") {
			t.Fatalf("expected 503 connection limit reached, got %d %q", code2, string(body2))
		}

		cancel()
		<-done
	})

	// 2. AllowedCIDRs rejects unauthorized peer IPs cleanly.
	t.Run("allowed_cidrs", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := NewTCPServer(TCPServerOptions{
			Store:        st,
			AllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("10.99.0.0/16")},
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ctx, ln) }()

		c, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 16)
		n, readErr := c.Read(buf)
		if n != 0 || readErr == nil {
			t.Fatalf("expected immediate close for disallowed IP 127.0.0.1, got n=%d err=%v", n, readErr)
		}

		cancel()
		<-done
	})

	// 3. Optional TLS listener serves encrypted Livestatus queries.
	t.Run("tls_listener", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: "127.0.0.1"},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		pool.AddCert(cert)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := NewTCPServer(TCPServerOptions{
			Store:        st,
			AllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
			TLSConfig: &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
			},
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ctx, ln) }()

		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    pool,
			ServerName: "127.0.0.1",
		})
		if err != nil {
			t.Fatalf("tls.Dial livestatus: %v", err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\n\n"))
		code, body := readFixed16Response(t, bufio.NewReader(conn))
		if code != 200 || strings.TrimSpace(string(body)) != "[[3]]" {
			t.Fatalf("unexpected TLS livestatus response: %d %q", code, string(body))
		}

		cancel()
		<-done
	})
}

type spyLimitStore struct {
	QueryStore
	lastHostFilter store.HostFilter
	lastSvcFilter  store.ServiceFilter
	manyHosts      []domain.HostStatus
}

func (s *spyLimitStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	s.lastHostFilter = f
	if len(s.manyHosts) > 0 {
		return s.manyHosts, nil
	}
	return s.QueryStore.ListHosts(ctx, f)
}

func (s *spyLimitStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	s.lastSvcFilter = f
	return s.QueryStore.ListServices(ctx, f)
}

func TestExecute_LimitPushdownCtxCancelMaxScanAndViewerRedaction(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)
	spy := &spyLimitStore{QueryStore: st}

	// 1. Exact filter + Limit pushes Limit into HostFilter/ServiceFilter.
	if _, err := Execute(ctx, spy, "GET hosts\nFilter: state = 0\nLimit: 2\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastHostFilter.Limit != 2 || spy.lastHostFilter.State != "UP" {
		t.Fatalf("expected pushed host Limit=2 State=UP, got %+v", spy.lastHostFilter)
	}
	// Non-exact query hint (host_name substring superset) MUST NOT push Limit.
	if _, err := Execute(ctx, spy, "GET services\nFilter: host_name = WEB-01\nLimit: 1\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastSvcFilter.Limit != 0 || spy.lastSvcFilter.Query != "WEB-01" {
		t.Fatalf("expected Query=WEB-01 with Limit=0 (not pushed), got %+v", spy.lastSvcFilter)
	}

	// 2. Cancelled context stops scan loop immediately.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Execute(cancelCtx, spy, "GET hosts\n"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 3. Scan cap (> maxScanRows) rejects query instead of unbounded scan.
	many := make([]domain.HostStatus, maxScanRows+1)
	for i := range many {
		many[i] = domain.HostStatus{Name: "h", State: domain.HostUp}
	}
	spy.manyHosts = many
	if _, err := Execute(ctx, spy, "GET hosts\n"); err == nil || StatusCode(err) != 413 {
		t.Fatalf("expected 413 max scan limit error, got %v", err)
	}
	spy.manyHosts = nil

	// 4. Viewer role redacts check_command/event_handler before filtering.
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "sec-host", State: domain.HostUp, CheckCommand: "check_db!user!supersecret", EventHandler: "ev!secret",
	})
	vRes, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name check_command event_handler\nFilter: name = sec-host\n", ExecuteOptions{Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if vRes.Count != 1 || vRes.Rows[0][1] != "[REDACTED]" || vRes.Rows[0][2] != "[REDACTED]" {
		t.Fatalf("expected redacted check_command/event_handler for viewer, got %+v", vRes)
	}
	oracleRes, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name\nFilter: check_command ~ supersecret\n", ExecuteOptions{Role: "viewer"})
	if err != nil || oracleRes.Count != 0 {
		t.Fatalf("expected viewer filter oracle blocked, got count=%d err=%v", oracleRes.Count, err)
	}
}
