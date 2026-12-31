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
	"fmt"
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

		// Second concurrent connection must be closed immediately (no synchronous write on accept goroutine).
		c2, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c2.Close()
		_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 16)
		if n, rErr := c2.Read(buf); n != 0 || rErr == nil {
			t.Fatalf("expected immediate close on connection limit reached, got n=%d err=%v", n, rErr)
		}

		// Closing c1 frees the slot so a subsequent client succeeds cleanly.
		_ = c1.Close()
		var c3 net.Conn
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			conn, dErr := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
			if dErr != nil {
				continue
			}
			_, _ = conn.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\n\n"))
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			var hdr [16]byte
			if _, rErr := conn.Read(hdr[:]); rErr == nil && strings.HasPrefix(string(hdr[:]), "200") {
				c3 = conn
				break
			}
			_ = conn.Close()
			time.Sleep(10 * time.Millisecond)
		}
		if c3 == nil {
			t.Fatal("expected subsequent client to succeed after slot freed")
		}
		_ = c3.Close()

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
	// Non-exact query hint (host_name substring superset) MUST NOT push the user's Limit=1,
	// and instead bounds the store scan at maxScanRows()+1.
	if _, err := Execute(ctx, spy, "GET services\nFilter: host_name = WEB-01\nLimit: 1\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastSvcFilter.Limit != maxScanRows()+1 || spy.lastSvcFilter.Query != "WEB-01" {
		t.Fatalf("expected Query=WEB-01 with Limit=%d (bounded scan, not pushed Limit=1), got %+v", maxScanRows()+1, spy.lastSvcFilter)
	}

	// 2. Cancelled context stops scan loop immediately.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Execute(cancelCtx, spy, "GET hosts\n"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 3. Scan cap (> maxScanRows) rejects query instead of unbounded scan.
	limitMemory(t, 1<<30)
	many := make([]domain.HostStatus, maxScanRows()+1)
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
		Output: "OK password=topsecret", LongOutput: "detail token=xyz", PerfdataRaw: "latency=1ms",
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

func TestExecute_AndFilterLimitBypassBlockedAndQueryCaps(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)
	spy := &spyLimitStore{QueryStore: st}

	// 1. Cumulative Filter + And: 2 bypass > maxQueryFilters must fail with 400.
	var sb strings.Builder
	sb.WriteString("GET hosts\nFilter: state = 0\n")
	for range maxQueryFilters {
		sb.WriteString("Filter: state = 0\nAnd: 2\n")
	}
	if _, err := Execute(ctx, spy, sb.String()); err == nil || StatusCode(err) != 400 || !strings.Contains(err.Error(), "too many Filter/Stats") {
		t.Fatalf("expected 400 blocking And:2 filter-limit bypass, got %v", err)
	}

	// 2. Unknown filter/stats column rejected with 400.
	if _, err := Execute(ctx, spy, "GET hosts\nFilter: bogus_col = 1\n"); err == nil || StatusCode(err) != 400 || !strings.Contains(err.Error(), "unknown filter column") {
		t.Fatalf("expected 400 for unknown filter column, got %v", err)
	}
	if _, err := Execute(ctx, spy, "GET hosts\nStats: bogus_col = 1\n"); err == nil || StatusCode(err) != 400 || !strings.Contains(err.Error(), "unknown filter column") {
		t.Fatalf("expected 400 for unknown stats column, got %v", err)
	}

	// 3. Columns count capped at maxQueryColumns (64) and deduplicated.
	tooManyCols := make([]string, maxQueryColumns+1)
	for i := range tooManyCols {
		tooManyCols[i] = "name"
	}
	if _, err := Execute(ctx, spy, "GET hosts\nColumns: "+strings.Join(tooManyCols, " ")+"\n"); err == nil || StatusCode(err) != 400 {
		t.Fatalf("expected 400 for >%d columns, got %v", maxQueryColumns, err)
	}
	dedupRes, err := Execute(ctx, spy, "GET hosts\nColumns: name NAME state state\nLimit: 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(dedupRes.Columns) != 2 || dedupRes.Columns[0] != "name" || dedupRes.Columns[1] != "state" {
		t.Fatalf("expected deduplicated [name state] columns, got %v", dedupRes.Columns)
	}

	// 4. Max query size (64 KiB) enforced in shared Execute path.
	huge := "GET hosts\nFilter: name = " + strings.Repeat("a", maxQuerySize) + "\n"
	if _, err := Execute(ctx, spy, huge); err == nil || StatusCode(err) != 400 || !strings.Contains(err.Error(), "maximum allowed size") {
		t.Fatalf("expected 400 for >64KiB query in Execute, got %v", err)
	}

	// 5. is_problem/acknowledged/in_downtime pushdown (while realm stays case-insensitive).
	if _, err := Execute(ctx, spy, "GET hosts\nFilter: is_problem = 1\nFilter: acknowledged = 0\nFilter: in_downtime = 0\nFilter: realm = us\n"); err != nil {
		t.Fatal(err)
	}
	if !spy.lastHostFilter.Problem || !spy.lastHostFilter.Unhandled || spy.lastHostFilter.Realm != "" {
		t.Fatalf("expected Problem=true Unhandled=true Realm=\"\", got %+v", spy.lastHostFilter)
	}
}

func TestExecute_FailClosedRedaction(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "secret-h", State: domain.HostUp,
		CheckCommand: "check_http!-p secret", EventHandler: "restart!pw",
		Output: "OK token=abc", LongOutput: "disk full on /var", PerfdataRaw: "p=1",
		CustomVars: map[string]string{"API_KEY": "super-secret-val"},
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "secret-h", Description: "SecretSvc", State: domain.ServiceOK,
		CheckCommand: "check_svc!-p secret", CustomVars: map[string]string{"DB_PASS": "hunter2"},
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "secret-h", State: "DOWN",
		StateType: domain.StateHard, Attempt: 1, Output: "FAIL token=logsecret", OccurredAt: time.Now().UTC(),
	})

	for _, role := range []string{"", "viewer"} {
		res, err := ExecuteWithOptions(ctx, st,
			"GET hosts\nColumns: name check_command event_handler output plugin_output long_plugin_output perf_data custom_variables\nFilter: name = secret-h\n",
			ExecuteOptions{Role: role},
		)
		if err != nil {
			t.Fatalf("role=%q err=%v", role, err)
		}
		if res.Count != 1 {
			t.Fatalf("role=%q expected 1 row, got %d", role, res.Count)
		}
		// Like the REST API: commands are hidden, and only the secrets of what is meant to be read.
		for colIdx, want := range []any{"secret-h", "[REDACTED]", "[REDACTED]", "OK token=[REDACTED]", "OK token=[REDACTED]", "disk full on /var", "p=1"} {
			if res.Rows[0][colIdx] != want {
				t.Fatalf("role=%q col %s: got %v, want %v", role, res.Columns[colIdx], res.Rows[0][colIdx], want)
			}
		}
		if m, ok := res.Rows[0][7].(map[string]string); !ok || m["API_KEY"] != "[REDACTED]" {
			t.Fatalf("role=%q expected custom_variables map[string]string with redacted values, got %#v", role, res.Rows[0][7])
		}
		oracle, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name\nFilter: output ~ token=abc\n", ExecuteOptions{Role: role})
		if err != nil || oracle.Count != 0 {
			t.Fatalf("role=%q expected output filter oracle blocked, got count=%d err=%v", role, oracle.Count, err)
		}
		cvOracle, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name\nFilter: custom_variables ~~ super-secret-val\n", ExecuteOptions{Role: role})
		if err != nil || cvOracle.Count != 0 {
			t.Fatalf("role=%q expected custom_variables filter oracle blocked, got count=%d err=%v", role, cvOracle.Count, err)
		}
		svcRes, err := ExecuteWithOptions(ctx, st,
			"GET services\nColumns: custom_variables\nFilter: description = SecretSvc\n",
			ExecuteOptions{Role: role},
		)
		if err != nil || svcRes.Count != 1 {
			t.Fatalf("role=%q expected service custom_variables row, got res=%+v err=%v", role, svcRes, err)
		}
		if m, ok := svcRes.Rows[0][0].(map[string]string); !ok || m["DB_PASS"] != "[REDACTED]" {
			t.Fatalf("role=%q expected service custom_variables map[string]string redacted, got %#v", role, svcRes.Rows[0][0])
		}
		logRes, err := ExecuteWithOptions(ctx, st,
			"GET log\nColumns: output plugin_output message\nFilter: host_name = secret-h\n",
			ExecuteOptions{Role: role},
		)
		if err != nil || logRes.Count != 1 || logRes.Rows[0][0] != "FAIL token=[REDACTED]" || logRes.Rows[0][1] != "FAIL token=[REDACTED]" || strings.Contains(fmt.Sprint(logRes.Rows[0][2]), "logsecret") {
			t.Fatalf("role=%q expected log output redacted, got res=%+v err=%v", role, logRes, err)
		}
		logOracle, err := ExecuteWithOptions(ctx, st, "GET log\nColumns: host_name\nFilter: message ~~ logsecret\n", ExecuteOptions{Role: role})
		if err != nil || logOracle.Count != 0 {
			t.Fatalf("role=%q expected log message filter oracle blocked, got count=%d err=%v", role, logOracle.Count, err)
		}
	}

	for _, role := range []string{"operator", "admin"} {
		roleRes, err := ExecuteWithOptions(ctx, st,
			"GET hosts\nColumns: check_command event_handler output long_plugin_output perf_data custom_variables\nFilter: name = secret-h\n",
			ExecuteOptions{Role: role},
		)
		if err != nil {
			t.Fatalf("role=%q err=%v", role, err)
		}
		if roleRes.Rows[0][0] != "check_http!-p secret" || roleRes.Rows[0][2] != "OK token=abc" || roleRes.Rows[0][4] != "p=1" {
			t.Fatalf("expected %s to see raw fields, got %+v", role, roleRes.Rows[0])
		}
		if m, ok := roleRes.Rows[0][5].(map[string]string); !ok || m["API_KEY"] != "super-secret-val" {
			t.Fatalf("expected %s to see raw custom_variables, got %#v", role, roleRes.Rows[0][5])
		}
	}
}

func TestExecute_NewHeadersValidationAndFilterCap(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)

	badQueries := []string{
		"GET hosts\nSort: nonexistent asc\n",
		"GET hosts\nSort: name sideways\n",
		"GET hosts\nSort: name asc extra\n",
		"GET hosts\nOffset: -1\n",
		"GET hosts\nOffset: abc\n",
		"GET hosts\nSeparators: 10 59 44\n",
		"GET hosts\nSeparators: 10 59 44 128\n",
		"GET hosts\nSeparators: 10 -1 44 124\n",
		"GET hosts\nNegate:\n",
		"GET hosts\nFilter: state = 0\nNegate: 1\n",
		"GET hosts\nFilter: bogus = 1\nNegate:\n",
		"GET hosts\nStatsNegate:\n",
		"GET hosts\nStats: state = 0\nStatsNegate: extra\n",
	}
	for _, q := range badQueries {
		if _, err := Execute(ctx, st, q); err == nil || StatusCode(err) != 400 {
			t.Errorf("expected 400 for query %q, got %v", q, err)
		}
	}

	// Cumulative maxQueryFilters cannot be bypassed using Negate:.
	var sb strings.Builder
	sb.WriteString("GET hosts\n")
	for range maxQueryFilters + 1 {
		sb.WriteString("Filter: state = 0\nNegate:\n")
	}
	if _, err := Execute(ctx, st, sb.String()); err == nil || StatusCode(err) != 400 {
		t.Fatalf("expected 400 blocking maxQueryFilters bypass with Negate:, got %v", err)
	}
}

func TestTCPServer_DefaultViewerKeepAliveFramingPerIPCapAndTLSMinVersion(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "tcp-sec", State: domain.HostUp, CheckCommand: "check_secret", Output: "secret-out",
	})

	// 1. Default TCPServer role is viewer (redacted), and pipelined KeepAlive queries
	// whose combined bytes exceed MaxQuerySize succeed with accurate per-query budgets.
	t.Run("default_viewer_and_pipelined_keepalive", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		srv := NewTCPServer(TCPServerOptions{
			Store:        st,
			ReadTimeout:  3 * time.Second,
			WriteTimeout: 3 * time.Second,
			MaxQuerySize: 150,
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(sCtx, ln) }()

		conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		q1 := "GET hosts\nColumns: name check_command output\nFilter: name = tcp-sec\nFilter: state = 0\nResponseHeader: fixed16\nKeepAlive: on\n\n"
		q2 := "GET status\nColumns: total_hosts\nResponseHeader: fixed16\nKeepAlive: off\n\n"
		if len(q1) > 150 || len(q2) > 150 || len(q1)+len(q2) <= 150 {
			t.Fatalf("test invariant violated: len(q1)=%d len(q2)=%d", len(q1), len(q2))
		}
		// Send both pipelined in one Write so bufio.Reader prefetches q2 while reading q1.
		if _, err := conn.Write([]byte(q1 + q2)); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		code1, body1 := readFixed16Response(t, br)
		if code1 != 200 || !strings.Contains(string(body1), "[REDACTED]") || strings.Contains(string(body1), "check_secret") {
			t.Fatalf("expected default viewer redaction on q1, got %d %q", code1, string(body1))
		}
		code2, body2 := readFixed16Response(t, br)
		if code2 != 200 || strings.TrimSpace(string(body2)) != "[[4]]" {
			t.Fatalf("expected pipelined q2 to succeed cleanly, got %d %q", code2, string(body2))
		}

		cancel()
		<-done
	})

	// 2. Per-IP connection cap rejects excess connections from the same IP with 503.
	t.Run("max_conns_per_ip", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		srv := NewTCPServer(TCPServerOptions{
			Store:          st,
			ReadTimeout:    3 * time.Second,
			WriteTimeout:   3 * time.Second,
			MaxConnections: 10,
			MaxConnsPerIP:  2,
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(sCtx, ln) }()

		hold := func() net.Conn {
			c, dErr := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
			if dErr != nil {
				t.Fatal(dErr)
			}
			_, _ = c.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\nKeepAlive: on\n\n"))
			code, _ := readFixed16Response(t, bufio.NewReader(c))
			if code != 200 {
				t.Fatalf("expected 200 on held conn, got %d", code)
			}
			return c
		}
		c1 := hold()
		defer c1.Close()
		c2 := hold()
		defer c2.Close()

		c3, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c3.Close()
		_ = c3.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 16)
		if n, rErr := c3.Read(buf); n != 0 || rErr == nil {
			t.Fatalf("expected immediate close on per-IP connection limit, got n=%d err=%v", n, rErr)
		}

		cancel()
		<-done
	})

	// 3. TLSConfig is cloned and MinVersion upgraded to >= TLS 1.2 without mutating caller config.
	t.Run("tls_min_version_enforced", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(2),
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
		cert, _ := x509.ParseCertificate(der)
		pool := x509.NewCertPool()
		pool.AddCert(cert)

		callerTLS := &tls.Config{
			MinVersion:   tls.VersionTLS10,
			Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		srv := NewTCPServer(TCPServerOptions{Store: st, TLSConfig: callerTLS})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(sCtx, ln) }()

		if _, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			MinVersion: tls.VersionTLS10,
			MaxVersion: tls.VersionTLS11,
			RootCAs:    pool,
			ServerName: "127.0.0.1",
		}); err == nil {
			t.Fatal("expected TLS 1.1 client handshake rejected by server enforcing TLS 1.2")
		}
		if callerTLS.MinVersion != tls.VersionTLS10 {
			t.Fatalf("caller TLSConfig must not be mutated, got MinVersion=%x", callerTLS.MinVersion)
		}

		cancel()
		<-done
	})
}

func TestTCPServer_TLSStalledClientsDoNotDeadlockAcceptLoop(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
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
	serverTLS := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
	clientTLS := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
		ServerName: "127.0.0.1",
	}

	// 1. 33 stalled raw TCP clients (sending 0 bytes) against MaxConnsPerIP=32 MUST NOT deadlock accept loop.
	t.Run("max_conns_per_ip_tls_no_deadlock", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		srv := NewTCPServer(TCPServerOptions{
			Store:          st,
			ReadTimeout:    5 * time.Second,
			WriteTimeout:   5 * time.Second,
			MaxConnections: 64,
			MaxConnsPerIP:  32,
			TLSConfig:      serverTLS,
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(sCtx, ln) }()

		stalled := make([]net.Conn, 0, 32)
		defer func() {
			for _, c := range stalled {
				_ = c.Close()
			}
		}()
		for range 32 {
			c, dErr := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
			if dErr != nil {
				t.Fatalf("dial stalled tcp client: %v", dErr)
			}
			stalled = append(stalled, c)
		}
		// Give the accept loop a moment to register all 32 slots, then open #33 (sending 0 bytes!).
		time.Sleep(50 * time.Millisecond)
		c33, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial stalled #33: %v", err)
		}
		defer c33.Close()
		// #33 must be rejected and closed immediately without hanging in TLS handshake on accept goroutine.
		_ = c33.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 8)
		if n, rErr := c33.Read(buf); n != 0 || rErr == nil {
			t.Fatalf("expected #33 closed immediately, got n=%d err=%v", n, rErr)
		}

		// Close one stalled connection to free a slot; client #34 must complete a real TLS query promptly.
		_ = stalled[0].Close()
		stalled = stalled[1:]

		var gotBody string
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tlsConn, dErr := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", ln.Addr().String(), clientTLS)
			if dErr != nil {
				time.Sleep(15 * time.Millisecond)
				continue
			}
			_ = tlsConn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = tlsConn.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\n\n"))
			code, body := readFixed16Response(t, bufio.NewReader(tlsConn))
			_ = tlsConn.Close()
			if code == 200 {
				gotBody = strings.TrimSpace(string(body))
				break
			}
		}
		if gotBody != "[[3]]" {
			t.Fatalf("expected TLS client #34 to succeed after slot freed, got %q", gotBody)
		}

		cancel()
		<-done
	})

	// 2. Stalled raw TCP clients exceeding global MaxConnections also must not deadlock TLS accept loop.
	t.Run("max_connections_tls_no_deadlock", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		srv := NewTCPServer(TCPServerOptions{
			Store:          st,
			ReadTimeout:    5 * time.Second,
			WriteTimeout:   5 * time.Second,
			MaxConnections: 2,
			MaxConnsPerIP:  10,
			TLSConfig:      serverTLS,
		})
		done := make(chan error, 1)
		go func() { done <- srv.Serve(sCtx, ln) }()

		c1, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c1.Close()
		c2, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c2.Close()
		time.Sleep(50 * time.Millisecond)

		c3, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c3.Close()
		_ = c3.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 8)
		if n, rErr := c3.Read(buf); n != 0 || rErr == nil {
			t.Fatalf("expected c3 closed immediately on global limit, got n=%d err=%v", n, rErr)
		}

		_ = c1.Close()
		var ok bool
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tlsConn, dErr := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", ln.Addr().String(), clientTLS)
			if dErr != nil {
				time.Sleep(15 * time.Millisecond)
				continue
			}
			_ = tlsConn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = tlsConn.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\n\n"))
			code, body := readFixed16Response(t, bufio.NewReader(tlsConn))
			_ = tlsConn.Close()
			if code == 200 && strings.TrimSpace(string(body)) == "[[3]]" {
				ok = true
				break
			}
		}
		if !ok {
			t.Fatal("expected TLS client #4 to succeed after global slot freed")
		}

		cancel()
		<-done
	})
}

func TestExecute_ViewerRedactsDowntimesAndCommentsAndBlocksFilterOracles(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)
	now := time.Now().UTC()

	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID:         "dt-sec-1",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		Author:     "ops",
		Comment:    "Maintenance rotating password=dtSecret999 and https://hooks.slack.com/services/T1/B1/DtHookSecret",
		Active:     true,
		StartTime:  now.Add(-time.Minute),
		EndTime:    now.Add(time.Hour),
		CreatedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertComment(ctx, domain.Comment{
		ID:         "cm-sec-1",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		Author:     "ops",
		Content:    "Investigating token leak: Bearer cmBearer888888 -api-token cmApiTok777",
		Persistent: true,
		CreatedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}

	for _, role := range []string{"", "viewer"} {
		dtRes, err := ExecuteWithOptions(ctx, st, "GET downtimes\nColumns: id comment\nFilter: id = dt-sec-1\n", ExecuteOptions{Role: role})
		if err != nil || dtRes.Count != 1 {
			t.Fatalf("role=%q downtimes query failed: res=%+v err=%v", role, dtRes, err)
		}
		dtComment, _ := dtRes.Rows[0][1].(string)
		if strings.Contains(dtComment, "dtSecret999") || strings.Contains(dtComment, "DtHookSecret") || !strings.Contains(dtComment, "[REDACTED]") || !strings.Contains(dtComment, "Maintenance rotating") {
			t.Fatalf("role=%q expected scrubbed downtime comment, got %q", role, dtComment)
		}
		// Filter oracle against raw secret must return 0 matches.
		dtOracle, err := ExecuteWithOptions(ctx, st, "GET downtimes\nColumns: id\nFilter: comment ~~ dtSecret999\n", ExecuteOptions{Role: role})
		if err != nil || dtOracle.Count != 0 {
			t.Fatalf("role=%q expected downtime filter oracle blocked, got count=%d err=%v", role, dtOracle.Count, err)
		}

		cmRes, err := ExecuteWithOptions(ctx, st, "GET comments\nColumns: id content comment\nFilter: id = cm-sec-1\n", ExecuteOptions{Role: role})
		if err != nil || cmRes.Count != 1 {
			t.Fatalf("role=%q comments query failed: res=%+v err=%v", role, cmRes, err)
		}
		for idx := 1; idx <= 2; idx++ {
			cmText, _ := cmRes.Rows[0][idx].(string)
			if strings.Contains(cmText, "cmBearer888888") || strings.Contains(cmText, "cmApiTok777") || !strings.Contains(cmText, "[REDACTED]") || !strings.Contains(cmText, "Investigating token leak") {
				t.Fatalf("role=%q col %d expected scrubbed comment content, got %q", role, idx, cmText)
			}
		}
		cmOracle, err := ExecuteWithOptions(ctx, st, "GET comments\nColumns: id\nFilter: content ~~ cmBearer888888\n", ExecuteOptions{Role: role})
		if err != nil || cmOracle.Count != 0 {
			t.Fatalf("role=%q expected comment content filter oracle blocked, got count=%d err=%v", role, cmOracle.Count, err)
		}
		cmStatsOracle, err := ExecuteWithOptions(ctx, st, "GET comments\nStats: comment ~~ cmApiTok777\n", ExecuteOptions{Role: role})
		if err != nil || cmStatsOracle.Count != 1 || cmStatsOracle.Rows[0][0] != 0 {
			t.Fatalf("role=%q expected comment stats oracle blocked, got res=%+v err=%v", role, cmStatsOracle, err)
		}
	}

	// Operator and admin continue to see unredacted operational notes.
	for _, role := range []string{"operator", "admin"} {
		dtRes, err := ExecuteWithOptions(ctx, st, "GET downtimes\nColumns: comment\nFilter: id = dt-sec-1\n", ExecuteOptions{Role: role})
		if err != nil || dtRes.Count != 1 || !strings.Contains(dtRes.Rows[0][0].(string), "dtSecret999") {
			t.Fatalf("role=%q expected raw downtime comment, got res=%+v err=%v", role, dtRes, err)
		}
		cmRes, err := ExecuteWithOptions(ctx, st, "GET comments\nColumns: content\nFilter: id = cm-sec-1\n", ExecuteOptions{Role: role})
		if err != nil || cmRes.Count != 1 || !strings.Contains(cmRes.Rows[0][0].(string), "cmBearer888888") {
			t.Fatalf("role=%q expected raw comment content, got res=%+v err=%v", role, cmRes, err)
		}
	}
}
