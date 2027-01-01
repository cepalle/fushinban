// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
	"github.com/cepalle/fushinban/internal/store/postgres"
)

func openIsolatedClusterPostgres(t *testing.T, baseDSN string) (*postgres.Store, func()) {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	schema := fmt.Sprintf("fushinban_cluster_test_%d_%s", time.Now().UnixNano(), hex.EncodeToString(suffix[:]))
	ident := pgx.Identifier{schema}.Sanitize()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, baseDSN)
	if err != nil {
		t.Fatalf("pgxpool.New(baseDSN): %v", err)
	}
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	adminPool.Close()

	isolatedDSN, err := withSearchPath(baseDSN, schema)
	if err != nil {
		t.Fatalf("withSearchPath: %v", err)
	}
	pg, err := postgres.Open(ctx, isolatedDSN)
	if err != nil {
		t.Fatalf("postgres.Open(schema=%s): %v", schema, err)
	}
	cleanup := func() {
		pg.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dropCancel()
		if pool, poolErr := pgxpool.New(dropCtx, baseDSN); poolErr == nil {
			if _, dropErr := pool.Exec(dropCtx, "DROP SCHEMA IF EXISTS "+ident+" CASCADE"); dropErr != nil {
				t.Logf("warning: drop isolated schema %s failed: %v", schema, dropErr)
			}
			pool.Close()
		} else {
			t.Logf("warning: connect to drop isolated schema %s failed: %v", schema, poolErr)
		}
	}
	return pg, cleanup
}

func TestAllInOne_EndToEnd(t *testing.T) {
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK - healthy | rtt=10ms;50;100;0
}
define command {
	command_name chk_crit
	command_line builtin://check_dummy 2 CRITICAL - link down
}
define command {
	command_name notify_log
	command_line builtin://notify_log
}
define contact {
	contact_name oncall
	email oncall@local
	host_notification_commands notify_log
	service_notification_commands notify_log
	host_notification_period 24x7
	service_notification_period 24x7
}
define host {
	host_name core-gw
	address 10.0.0.1
	check_command chk_crit
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
	contacts oncall
	business_impact 3
}
define host {
	host_name app-01
	address 10.0.0.2
	parents core-gw
	check_command chk_crit
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
	contacts oncall
	business_impact 5
}
define host {
	host_name web-01
	address 10.0.0.3
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
	contacts oncall
	business_impact 3
}
define service {
	host_name web-01
	service_description HTTP
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
	contacts oncall
}
define service {
	host_name web-01
	service_description Revenue BP
	check_command bp_rule!core-gw & web-01,HTTP
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
	contacts oncall
	business_impact 5
}
`
	if err := os.WriteFile(filepath.Join(tmp, "test.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var st store.Store = newMemoryStore(t)
	if dsn := os.Getenv("FUSHINBAN_TEST_DATABASE_URL"); dsn != "" {
		pg, cleanupPG := openIsolatedClusterPostgres(t, dsn)
		defer cleanupPG()
		st = pg
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	aio, err := NewAllInOne(AllInOneOptions{
		ConfigDir:            tmp,
		Token:                "test-secret",
		LivestatusAddr:       "127.0.0.1:0",
		MaxPlugins:           4,
		SuppressImpactAlerts: true,
		Store:                st,
		Logger:               logger,
	})
	if err != nil {
		t.Fatalf("NewAllInOne: %v", err)
	}
	if aio.LivestatusAddr() == "" {
		t.Fatal("expected non-empty LivestatusAddr when enabled")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- aio.Run(ctx)
	}()

	// Wait until all checks executed, bp_rule evaluated, and broker persisted everything.
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		gw, errG := st.GetHost(ctx, "core-gw")
		app, errA := st.GetHost(ctx, "app-01")
		bp, errB := st.GetService(ctx, "web-01", "Revenue BP")
		if errG == nil && errA == nil && errB == nil &&
			gw.State == domain.HostDown && gw.IsProblem &&
			app.State == domain.HostUnreachable && app.IsImpact &&
			bp.State == domain.ServiceCritical && bp.IsImpact {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	gw, err := st.GetHost(ctx, "core-gw")
	if err != nil || !gw.IsProblem || gw.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected core-gw root problem escalated to BI=5, got %+v err=%v", gw, err)
	}
	app, err := st.GetHost(ctx, "app-01")
	if err != nil || app.State != domain.HostUnreachable || !app.IsImpact {
		t.Fatalf("expected app-01 UNREACHABLE impact, got %+v err=%v", app, err)
	}
	bp, err := st.GetService(ctx, "web-01", "Revenue BP")
	if err != nil || bp.State != domain.ServiceCritical || !bp.IsImpact {
		t.Fatalf("expected Revenue BP CRITICAL impact, got %+v err=%v", bp, err)
	}

	// Verify command flow (acknowledge) and passive check flow through Receiver.
	if err := aio.Broker.SendCommand(ctx, domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "core-gw",
		Author: "tester", Comment: "tracking outage",
	}); err != nil {
		t.Fatalf("SendCommand ack: %v", err)
	}
	if err := aio.Broker.SubmitPassive(ctx, rpc.PassiveCheckRequest{
		HostName: "web-01", ServiceDesc: "HTTP", ExitCode: 1, Output: "WARNING - passive spike",
		Author: "ci",
	}); err != nil {
		t.Fatalf("SubmitPassive: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gw2, _ := st.GetHost(ctx, "core-gw")
		httpSvc, _ := st.GetService(ctx, "web-01", "HTTP")
		if gw2 != nil && gw2.Acknowledged && httpSvc != nil && httpSvc.State == domain.ServiceWarning {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	gw, _ = st.GetHost(ctx, "core-gw")
	if !gw.Acknowledged {
		t.Fatalf("expected core-gw acknowledged after command")
	}
	httpSvc, _ := st.GetService(ctx, "web-01", "HTTP")
	if httpSvc.State != domain.ServiceWarning {
		t.Fatalf("expected web-01/HTTP WARNING after passive check, got %s", httpSvc.State)
	}

	// Verify TCP Livestatus server responds over raw TCP.
	lsConn, err := net.DialTimeout("tcp", aio.LivestatusAddr(), 3*time.Second)
	if err != nil {
		t.Fatalf("dial TCP livestatus: %v", err)
	}
	_ = lsConn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = lsConn.Write([]byte("GET hosts\nColumns: name state\nFilter: name = core-gw\nOutputFormat: json\nResponseHeader: fixed16\n\n"))
	lsResp, err := io.ReadAll(bufio.NewReader(lsConn))
	_ = lsConn.Close()
	if err != nil {
		t.Fatalf("read TCP livestatus: %v", err)
	}
	if !strings.HasPrefix(string(lsResp), "200 ") || !strings.Contains(string(lsResp), "core-gw") {
		t.Fatalf("unexpected TCP livestatus response: %q", string(lsResp))
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("AllInOne exited with error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("AllInOne shutdown timed out")
	}
	st.Close()
	checkNoLeakedGoroutine(t)
}

func newMemoryStore(t *testing.T) *memory.Store {
	t.Helper()
	st := memory.New()
	t.Cleanup(st.Close)
	return st
}

// checkNoLeakedGoroutine fails when a goroutine is blocked for ever: nothing that still runs can
// wake it up.
func checkNoLeakedGoroutine(t *testing.T) {
	t.Helper()
	var report strings.Builder
	if err := pprof.Lookup("goroutineleak").WriteTo(&report, 1); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(report.String(), "cepalle/fushinban") {
		t.Errorf("goroutines leaked after shutdown:\n%s", report.String())
	}
}

func generateClusterTestTLS(t *testing.T) rpc.TLSConfig {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "cluster-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	nodeKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	nodeTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	nodeDER, err := x509.CreateCertificate(rand.Reader, nodeTmpl, caCert, &nodeKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "node.crt")
	keyFile := filepath.Join(dir, "node.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: nodeDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(nodeKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return rpc.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: caFile}
}

func TestAllInOne_MutualTLS(t *testing.T) {
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name tls-host
	address 127.0.0.1
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "tls.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	st := newMemoryStore(t)
	aio, err := NewAllInOne(AllInOneOptions{
		ConfigDir:  tmp,
		Token:      "mtls-tok",
		TLS:        generateClusterTestTLS(t),
		MaxPlugins: 2,
		Store:      st,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewAllInOne mTLS: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- aio.Run(ctx) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if h, errH := st.GetHost(ctx, "tls-host"); errH == nil && h.State == domain.HostUp {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	h, err := st.GetHost(ctx, "tls-host")
	if err != nil || h.State != domain.HostUp {
		t.Fatalf("expected tls-host UP over mTLS cluster RPC, got %+v err=%v", h, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("AllInOne mTLS exited with error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("AllInOne mTLS shutdown timed out")
	}
}

func TestAllInOne_PhasedShutdownClosesSSEAndCancelsCleanly(t *testing.T) {
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name shut-host
	address 127.0.0.1
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "shut.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	st := newMemoryStore(t)
	aio, err := NewAllInOne(AllInOneOptions{
		ConfigDir:  tmp,
		Token:      "shut-tok",
		MaxPlugins: 2,
		Store:      st,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewAllInOne: %v", err)
	}

	// Open an SSE subscription that is never manually cancelled — phased shutdown must close it!
	sseCh, _ := aio.Broker.Subscribe()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- aio.Run(ctx) }()

	// Cancel quickly (testing context-cancellable startup & clean phased shutdown).
	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("AllInOne phased shutdown error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("AllInOne phased shutdown timed out")
	}

	// Verify SSE channel was closed by Broker shutdown without hanging.
	drainDeadline := time.After(2 * time.Second)
	for {
		select {
		case _, open := <-sseCh:
			if !open {
				return
			}
		case <-drainDeadline:
			t.Fatal("expected SSE subscriber channel to be closed on AllInOne shutdown")
		}
	}
}

func TestAllInOne_PerRoleTokensAndCanonicalConfigStore(t *testing.T) {
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name role-host
	address 127.0.0.1
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "role.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	st := newMemoryStore(t)
	aio, err := NewAllInOne(AllInOneOptions{
		ConfigDir: tmp,
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RoleArbiter):     "tok-arbiter",
				string(domain.RoleScheduler):   "tok-scheduler",
				string(domain.RolePoller):      "tok-poller",
				string(domain.RoleReactionner): "tok-reactionner",
				string(domain.RoleBroker):      "tok-broker",
				string(domain.RoleReceiver):    "tok-receiver",
			},
		},
		MaxPlugins: 2,
		Store:      st,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewAllInOne with per-role tokens: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- aio.Run(ctx) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h, errH := st.GetHost(ctx, "role-host")
		files, errF := st.ListCanonicalConfigFiles(ctx)
		if errH == nil && h.State == domain.HostUp && errF == nil && len(files) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	h, err := st.GetHost(ctx, "role-host")
	if err != nil || h.State != domain.HostUp {
		t.Fatalf("expected role-host UP with per-role tokens, got %+v err=%v", h, err)
	}
	files, err := st.ListCanonicalConfigFiles(ctx)
	if err != nil || len(files) == 0 {
		t.Fatalf("expected CanonicalConfigStore seeded from AllInOne opts.Store, got files=%d err=%v", len(files), err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("AllInOne per-role tokens shutdown error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("AllInOne per-role tokens shutdown timed out")
	}
}

type sharedStoreWrapper struct {
	store.Store
}

func TestAllInOne_SingletonLeaseAndSecurityOptions(t *testing.T) {
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 127.0.0.1
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "base.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	credsDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Non-loopback NSCA without TLS or explicit NSCAAllowInsecure fails closed.
	if _, err := NewAllInOne(AllInOneOptions{
		ConfigDir: tmp,
		NSCAAddr:  "0.0.0.0:15667",
		Store:     newMemoryStore(t),
		Logger:    logger,
	}); err == nil {
		t.Fatal("expected NewAllInOne to reject non-loopback plaintext NSCA without NSCAAllowInsecure")
	}

	// 2. Shared non-memory store enforces allinone:singleton lease (prevents replicas: 2 split-brain).
	shared := sharedStoreWrapper{Store: newMemoryStore(t)}
	aio1, err := NewAllInOne(AllInOneOptions{
		ConfigDir:              tmp,
		Token:                  "tok",
		LivestatusAddr:         "127.0.0.1:0",
		LivestatusAllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		NSCAAddr:               "127.0.0.1:0",
		NSCAAllowedCIDRs:       []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		CredentialsDir:         credsDir,
		SingletonLeaseTTL:      5 * time.Second,
		Store:                  shared,
		Logger:                 logger,
	})
	if err != nil {
		t.Fatalf("first NewAllInOne on shared store failed: %v", err)
	}

	// Second concurrent all-in-one against the same shared store MUST fail fast!
	if aio2, err := NewAllInOne(AllInOneOptions{
		ConfigDir:         tmp,
		Token:             "tok",
		SingletonLeaseTTL: 5 * time.Second,
		Store:             shared,
		Logger:            logger,
	}); err == nil {
		aio2.ReleaseSingletonLease(context.Background())
		t.Fatal("expected second all-in-one on same shared store to fail fast on singleton lease conflict")
	} else if !strings.Contains(err.Error(), allInOneSingletonLeaseKey) {
		t.Fatalf("unexpected singleton conflict error: %v", err)
	}

	// Running and cleanly shutting down aio1 releases the singleton lease so a restart succeeds immediately.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- aio1.Run(ctx) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("aio1 Run error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("aio1 shutdown timed out")
	}

	aio3, err := NewAllInOne(AllInOneOptions{
		ConfigDir:         tmp,
		Token:             "tok",
		SingletonLeaseTTL: 5 * time.Second,
		Store:             shared,
		Logger:            logger,
	})
	if err != nil {
		t.Fatalf("expected restart after graceful shutdown to acquire singleton lease immediately, got: %v", err)
	}
	aio3.Close()
}
