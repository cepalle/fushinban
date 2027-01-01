// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/fushinban/internal/daemon/arbiter"
	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/daemon/scheduler"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/postgres"
)

const chaosTestSchema = "fushinban_ha_chaos_test"

const chaosBaseConfig = `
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
	command_line builtin://check_dummy 0 OK - healthy
}
define host {
	host_name seed-host-1
	address 10.77.0.1
	check_command chk_ok
	check_period 24x7
	notification_period 24x7
}
`

func withSearchPath(dsn, schema string) (string, error) {
	trimmed := strings.TrimSpace(dsn)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return "", fmt.Errorf("parse database url: %w", err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	parts := strings.Fields(trimmed)
	filtered := make([]string, 0, len(parts)+1)
	for _, p := range parts {
		if strings.HasPrefix(strings.ToLower(p), "search_path=") {
			continue
		}
		filtered = append(filtered, p)
	}
	filtered = append(filtered, "search_path="+schema)
	return strings.Join(filtered, " "), nil
}

// openChaosPostgresStore connects to real PostgreSQL 16 using an isolated schema
// (search_path=fushinban_ha_chaos_test) and truncates all tables before each test so
// HA chaos tests never collide with postgres_test.go in parallel CI.
func openChaosPostgresStore(t *testing.T) *postgres.Store {
	t.Helper()
	st, _ := openPostgresSchema(t, chaosTestSchema)
	return st
}

// openPostgresSchema empties a schema and returns a store on it, with its connection string.
func openPostgresSchema(t *testing.T, schema string) (*postgres.Store, string) {
	t.Helper()

	baseDSN := strings.TrimSpace(os.Getenv("FUSHINBAN_TEST_DATABASE_URL"))
	if baseDSN == "" {
		t.Skip("FUSHINBAN_TEST_DATABASE_URL not set; skipping real PostgreSQL 16 HA chaos test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, baseDSN)
	if err != nil {
		t.Fatalf("pgxpool.New(baseDSN): %v", err)
	}
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+schema); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	adminPool.Close()

	isolatedDSN, err := withSearchPath(baseDSN, schema)
	if err != nil {
		t.Fatalf("withSearchPath: %v", err)
	}

	st, err := postgres.Open(ctx, isolatedDSN)
	if err != nil {
		t.Fatalf("postgres.Open(schema=%s): %v", schema, err)
	}
	t.Cleanup(st.Close)

	var currentSchema string
	if err := st.Pool().QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		t.Fatalf("verify current_schema: %v", err)
	}
	if currentSchema != schema {
		t.Fatalf("expected isolated search_path schema %q, got %q", schema, currentSchema)
	}

	rows, err := st.Pool().Query(ctx, `
		SELECT tablename
		FROM pg_tables
		WHERE schemaname = current_schema()
		  AND tablename <> 'schema_migrations'
		ORDER BY tablename
	`)
	if err != nil {
		t.Fatalf("list isolated schema tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate isolated schema tables: %v", err)
	}
	if len(tables) > 0 {
		if _, err := st.Pool().Exec(ctx, "TRUNCATE TABLE "+strings.Join(tables, ", ")+" RESTART IDENTITY CASCADE"); err != nil {
			t.Fatalf("truncate isolated schema tables: %v", err)
		}
	}
	return st, isolatedDSN
}

func writeChaosArbiterConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "extra"), 0o755); err != nil {
		t.Fatalf("mkdir extra: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_file=base.cfg\ncfg_dir=extra\n"), 0o600); err != nil {
		t.Fatalf("write shinken.cfg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.cfg"), []byte(chaosBaseConfig), 0o600); err != nil {
		t.Fatalf("write base.cfg: %v", err)
	}
	return dir
}

func hostPortFromURL(t *testing.T, rawURL string) (string, int) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse URL %q: %v", rawURL, err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host:port %q: %v", u.Host, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port %q: %v", portStr, err)
	}
	return host, port
}

type sseCollector struct {
	mu     sync.Mutex
	events []broker.StreamEvent
	notify chan struct{}
	done   chan struct{}
}

func newSSECollector(ch <-chan broker.StreamEvent) *sseCollector {
	c := &sseCollector{
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	go func() {
		defer close(c.done)
		for ev := range ch {
			c.mu.Lock()
			c.events = append(c.events, ev)
			c.mu.Unlock()
			select {
			case c.notify <- struct{}{}:
			default:
			}
		}
	}()
	return c
}

func (c *sseCollector) hasEvent(pred func(broker.StreamEvent) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.events, pred)
}

func (c *sseCollector) waitFor(timeout time.Duration, pred func(broker.StreamEvent) bool) bool {
	if c.hasEvent(pred) {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-c.notify:
			if c.hasEvent(pred) {
				return true
			}
		case <-c.done:
			return c.hasEvent(pred)
		case <-timer.C:
			return c.hasEvent(pred)
		}
	}
}

func (c *sseCollector) snapshot() []broker.StreamEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]broker.StreamEvent, len(c.events))
	copy(cp, c.events)
	return cp
}

// TestHAChaos_DualArbiterLeaseFailoverAndCanonicalConfig verifies real PostgreSQL 16
// split-brain Arbiter leader election, standby 409 Conflict mutation fencing, canonical
// config persistence in canonical_config_files, and automatic failover takeover with
// strictly increasing LeaderEpoch and local ConfigDir materialization on the spare.
func TestHAChaos_DualArbiterLeaseFailoverAndCanonicalConfig(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx := context.Background()
	const tok = "chaos-arbiter-token"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Two completely separate local ConfigDirs pointing at the same PostgreSQL 16 Store.
	dir1 := writeChaosArbiterConfigDir(t)
	dir2 := writeChaosArbiterConfigDir(t)

	arb1, err := arbiter.New(arbiter.Options{
		Name:              "arbiter-1",
		ConfigDir:         dir1,
		Address:           "127.0.0.1",
		Port:              17870,
		Token:             tok,
		HeartbeatInterval: 100 * time.Millisecond,
		LeaseTTL:          1 * time.Second,
		Store:             st,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("arbiter.New(arbiter-1): %v", err)
	}

	arb2, err := arbiter.New(arbiter.Options{
		Name:              "arbiter-2",
		ConfigDir:         dir2,
		Address:           "127.0.0.1",
		Port:              17871,
		Spare:             true,
		Token:             tok,
		HeartbeatInterval: 100 * time.Millisecond,
		LeaseTTL:          1 * time.Second,
		Store:             st,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("arbiter.New(arbiter-2): %v", err)
	}

	if arb1.Active() || arb2.Active() {
		t.Fatalf("expected both Arbiters inactive before lease acquisition, got arb1=%v arb2=%v", arb1.Active(), arb2.Active())
	}

	// Start both real Arbiters concurrently to exercise PostgreSQL 16 HA lease contention.
	ctx1, cancel1 := context.WithCancel(ctx)
	ctx2, cancel2 := context.WithCancel(ctx)
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)
	go func() { done1 <- arb1.Run(ctx1) }()
	go func() { done2 <- arb2.Run(ctx2) }()

	var stop1Once, stop2Once sync.Once
	stop1 := func() {
		stop1Once.Do(func() {
			cancel1()
			if runErr := <-done1; runErr != nil {
				t.Errorf("arbiter-1 Run error: %v", runErr)
			}
		})
	}
	stop2 := func() {
		stop2Once.Do(func() {
			cancel2()
			if runErr := <-done2; runErr != nil {
				t.Errorf("arbiter-2 Run error: %v", runErr)
			}
		})
	}
	t.Cleanup(func() {
		stop1()
		stop2()
	})

	// Wait until one Arbiter acquires leadership and seeds canonical_config_files.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if arb1.Active() != arb2.Active() {
			if files, lerr := st.ListCanonicalConfigFiles(ctx); lerr == nil && len(files) >= 2 {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Allow multiple concurrent renewal ticks to verify strict mutual exclusion (no split-brain).
	time.Sleep(350 * time.Millisecond)

	a1Active, a2Active := arb1.Active(), arb2.Active()
	if a1Active == a2Active {
		t.Fatalf("expected strictly ONE active Arbiter, got arbiter-1=%v arbiter-2=%v", a1Active, a2Active)
	}

	type arbNode struct {
		name   string
		daemon *arbiter.Daemon
		dir    string
		stop   func()
	}
	node1 := arbNode{name: "arbiter-1", daemon: arb1, dir: dir1, stop: stop1}
	node2 := arbNode{name: "arbiter-2", daemon: arb2, dir: dir2, stop: stop2}

	leader, standby := node1, node2
	if a2Active {
		leader, standby = node2, node1
	}

	initialEpoch := leader.daemon.LeaderEpoch()
	if initialEpoch < 1 {
		t.Fatalf("expected leader %s LeaderEpoch >= 1, got %d", leader.name, initialEpoch)
	}
	if standby.daemon.Active() {
		t.Fatalf("expected standby %s Active() == false", standby.name)
	}

	// Verify real PostgreSQL ha_leases row matches the elected leader.
	lease, err := st.GetLease(ctx, "arbiter:leader")
	if err != nil {
		t.Fatalf("GetLease(arbiter:leader): %v", err)
	}
	if !strings.HasPrefix(lease.Holder, leader.name+":") || lease.Epoch != initialEpoch {
		t.Fatalf("ha_leases mismatch: got holder=%q epoch=%d, want prefix=%q epoch=%d",
			lease.Holder, lease.Epoch, leader.name+":", initialEpoch)
	}

	newHostCfg := `
define host {
	host_name chaos-failover-host
	address 10.77.0.99
	check_command chk_ok
	check_period 24x7
	notification_period 24x7
}
`
	putFileHTTP := func(d *arbiter.Daemon, req rpc.SaveConfigFileRequest) *httptest.ResponseRecorder {
		raw, mErr := json.Marshal(req)
		if mErr != nil {
			t.Fatalf("marshal SaveConfigFileRequest: %v", mErr)
		}
		httpReq := httptest.NewRequest(http.MethodPut, "/rpc/files", bytes.NewReader(raw))
		httpReq.Header.Set(rpc.TokenHeader, tok)
		httpReq.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		httpReq.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		d.Handler().ServeHTTP(rec, httpReq)
		return rec
	}

	// Standby MUST reject SaveConfigFile with HTTP 409 Conflict AND direct method error.
	standbyRec := putFileHTTP(standby.daemon, rpc.SaveConfigFileRequest{
		Path:    "extra/standby-denied.cfg",
		Content: newHostCfg,
		Author:  "chaos-test",
	})
	if standbyRec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict from standby %s PUT /rpc/files, got %d: %s",
			standby.name, standbyRec.Code, standbyRec.Body.String())
	}
	if _, err := standby.daemon.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{
		Path:    "extra/standby-denied.cfg",
		Content: newHostCfg,
		Author:  "chaos-test",
	}); err == nil {
		t.Fatalf("expected standby %s SaveConfigFile to return an error", standby.name)
	}

	// Leader MUST succeed and persist extra/failover-host.cfg into PostgreSQL canonical_config_files.
	leaderRec := putFileHTTP(leader.daemon, rpc.SaveConfigFileRequest{
		Path:    "extra/failover-host.cfg",
		Content: newHostCfg,
		Author:  "chaos-admin",
	})
	if leaderRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 OK from leader %s PUT /rpc/files, got %d: %s",
			leader.name, leaderRec.Code, leaderRec.Body.String())
	}

	canonFile, err := st.GetCanonicalConfigFile(ctx, "extra/failover-host.cfg")
	if err != nil {
		t.Fatalf("GetCanonicalConfigFile(extra/failover-host.cfg): %v", err)
	}
	if !strings.Contains(canonFile.Content, "chaos-failover-host") {
		t.Fatalf("canonical_config_files content missing chaos-failover-host: %q", canonFile.Content)
	}
	var pgCanonCount int
	if err := st.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM canonical_config_files WHERE path = $1", "extra/failover-host.cfg",
	).Scan(&pgCanonCount); err != nil || pgCanonCount != 1 {
		t.Fatalf("expected 1 canonical_config_files row for extra/failover-host.cfg, got count=%d err=%v", pgCanonCount, err)
	}

	// Confirm standby's separate local ConfigDir does NOT have the file before takeover.
	standbyTargetFile := filepath.Join(standby.dir, "extra", "failover-host.cfg")
	if _, statErr := os.Stat(standbyTargetFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected %s not to exist on standby disk before failover, statErr=%v", standbyTargetFile, statErr)
	}

	// Stop the elected leader (releases its PG lease) and verify spare takeover.
	leader.stop()
	if leader.daemon.Active() {
		t.Fatalf("expected stopped leader %s Active() == false", leader.name)
	}

	// Wait for the running spare to acquire leadership, materialize canonical config, and reload.
	hasHost := func(objs map[string]any, hostName string) bool {
		raw, mErr := json.Marshal(objs["hosts"])
		if mErr != nil {
			return false
		}
		var hosts []domain.Host
		if uErr := json.Unmarshal(raw, &hosts); uErr != nil {
			return false
		}
		for _, h := range hosts {
			if h.Name == hostName {
				return true
			}
		}
		return false
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if standby.daemon.Active() &&
			standby.daemon.LeaderEpoch() > initialEpoch &&
			hasHost(standby.daemon.ConfigObjects(), "chaos-failover-host") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	if !standby.daemon.Active() {
		t.Fatalf("expected spare %s to become active after leader %s stopped", standby.name, leader.name)
	}
	takeoverEpoch := standby.daemon.LeaderEpoch()
	if takeoverEpoch <= initialEpoch {
		t.Fatalf("expected spare %s LeaderEpoch > %d after takeover, got %d", standby.name, initialEpoch, takeoverEpoch)
	}

	// Verify PostgreSQL ha_leases reflects the spare at the higher fencing epoch.
	leaseAfter, err := st.GetLease(ctx, "arbiter:leader")
	if err != nil {
		t.Fatalf("GetLease after takeover: %v", err)
	}
	if !strings.HasPrefix(leaseAfter.Holder, standby.name+":") || leaseAfter.Epoch <= initialEpoch {
		t.Fatalf("unexpected ha_leases after takeover: %+v (want prefix=%q epoch>%d)", leaseAfter, standby.name+":", initialEpoch)
	}

	// Verify the spare materialized the leader's edited .cfg onto its own local ConfigDir.
	materializedBytes, err := os.ReadFile(standbyTargetFile)
	if err != nil {
		t.Fatalf("expected spare %s to materialize %s on takeover: %v", standby.name, standbyTargetFile, err)
	}
	if !strings.Contains(string(materializedBytes), "chaos-failover-host") {
		t.Fatalf("materialized config file %s missing chaos-failover-host: %q", standbyTargetFile, string(materializedBytes))
	}

	// Verify the spare serves chaos-failover-host over HTTP /rpc/config-objects too.
	httpReq := httptest.NewRequest(http.MethodGet, "/rpc/config-objects", nil)
	httpReq.Header.Set(rpc.TokenHeader, tok)
	httpReq.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
	objRec := httptest.NewRecorder()
	standby.daemon.Handler().ServeHTTP(objRec, httpReq)
	if objRec.Code != http.StatusOK {
		t.Fatalf("spare GET /rpc/config-objects returned %d: %s", objRec.Code, objRec.Body.String())
	}
	var servedObjs map[string]any
	if err := json.Unmarshal(objRec.Body.Bytes(), &servedObjs); err != nil {
		t.Fatalf("decode spare /rpc/config-objects: %v", err)
	}
	if !hasHost(servedObjs, "chaos-failover-host") {
		t.Fatalf("spare %s /rpc/config-objects did not serve chaos-failover-host: %s", standby.name, objRec.Body.String())
	}

	// Confirm the former leader cannot split-brain reclaim while the spare holds the lease.
	leader.daemon.Reconcile(ctx)
	if leader.daemon.Active() {
		t.Fatalf("former leader %s unexpectedly reclaimed active status while %s holds lease", leader.name, standby.name)
	}
}

// TestHAChaos_DualActiveActiveBrokersNoDuplicateRowsAndSharedSSE runs a real Scheduler
// with two concurrent Brokers connected to the same real PostgreSQL 16 Store and proves:
//  1. Single-ingestor lease + transactional idempotent batching writes exact 1x rows in
//     perfdata_points and state_history (zero N*x duplication across multi-Broker polls).
//  2. Durable brok_cursors advances cleanly in PostgreSQL.
//  3. Both Brokers deliver live SSE updates over PostgreSQL LISTEN/NOTIFY EventBus.
//  4. Stopping the elected ingestor Broker fails over ingestion cleanly to the remaining
//     Broker from the durable cursor without duplicating earlier rows.
func TestHAChaos_DualActiveActiveBrokersNoDuplicateRowsAndSharedSSE(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx := context.Background()
	const (
		tok            = "chaos-broker-token"
		schedName      = "sched-chaos-1"
		schedEpoch     = int64(3)
		hostName       = "chaos-web-01"
		serviceDesc    = "HTTP"
		ingestLeaseKey = "broker:ingest:" + schedName
	)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Start a real Scheduler over loopback HTTP RPC.
	sched, err := scheduler.New(scheduler.Options{
		Name:    schedName,
		Realm:   "All",
		Address: "127.0.0.1",
		Token:   tok,
		Logger:  discard,
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	schedSrv := httptest.NewServer(sched.Handler())
	defer schedSrv.Close()
	sh, sp := hostPortFromURL(t, schedSrv.URL)

	schedCtx, cancelSched := context.WithCancel(ctx)
	schedDone := make(chan error, 1)
	go func() { schedDone <- sched.Run(schedCtx) }()
	t.Cleanup(func() {
		cancelSched()
		if runErr := <-schedDone; runErr != nil {
			t.Errorf("scheduler Run error: %v", runErr)
		}
	})

	// Configure Scheduler with passive host + service so only our explicit check results run.
	if err := sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "chaos-broker-cfg-v1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: schedEpoch,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{
				Name:                 hostName,
				Alias:                "Chaos Web 01",
				Address:              "10.88.0.1",
				Realm:                "All",
				ActiveChecksEnabled:  false,
				PassiveChecksEnabled: true,
				MaxCheckAttempts:     1,
				BusinessImpact:       domain.ImpactHigh,
			}},
			Services: []domain.Service{{
				HostName:             hostName,
				Description:          serviceDesc,
				DisplayName:          serviceDesc,
				Realm:                "All",
				ActiveChecksEnabled:  false,
				PassiveChecksEnabled: true,
				MaxCheckAttempts:     1,
				BusinessImpact:       domain.ImpactHigh,
			}},
		},
	}); err != nil {
		t.Fatalf("sched.ApplyConfig: %v", err)
	}

	// Create two real active-active Brokers connected to the SAME real PostgreSQL 16 Store.
	brk1, err := broker.New(broker.Options{
		Name:              "broker-1",
		Realm:             "All",
		Address:           "127.0.0.1",
		Token:             tok,
		IngestLeaseTTL:    2 * time.Second,
		RetentionInterval: -1,
		Store:             st,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("broker.New(broker-1): %v", err)
	}
	brk2, err := broker.New(broker.Options{
		Name:              "broker-2",
		Realm:             "All",
		Address:           "127.0.0.1",
		Token:             tok,
		IngestLeaseTTL:    2 * time.Second,
		RetentionInterval: -1,
		Store:             st,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("broker.New(broker-2): %v", err)
	}

	rpcCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	pushBrokerConfig := func(b *broker.Daemon) {
		t.Helper()
		srv := httptest.NewServer(b.Handler())
		defer srv.Close()
		if pushErr := rpcCli.PushConfig(ctx, srv.URL, rpc.PushConfigRequest{
			ConfigHash:     "chaos-broker-cfg-v1",
			Active:         true,
			LeaderEpoch:    1,
			SchedulerEpoch: schedEpoch,
			Peers: rpc.PeerDirectory{
				Schedulers: []rpc.PeerEndpoint{{
					Name:           schedName,
					Role:           domain.RoleScheduler,
					Realm:          "All",
					Address:        sh,
					Port:           sp,
					Active:         true,
					LeaderEpoch:    1,
					SchedulerEpoch: schedEpoch,
				}},
				HostRoutes: map[string]string{hostName: schedSrv.URL},
			},
		}); pushErr != nil {
			t.Fatalf("PushConfig(%s): %v", b.Info().Name, pushErr)
		}
	}
	pushBrokerConfig(brk1)
	pushBrokerConfig(brk2)

	// Subscribe SSE channels on BOTH broker-1 and broker-2 BEFORE starting loops.
	sub1, unsub1 := brk1.Subscribe()
	sub2, unsub2 := brk2.Subscribe()
	col1 := newSSECollector(sub1)
	col2 := newSSECollector(sub2)

	ctx1, cancel1 := context.WithCancel(ctx)
	ctx2, cancel2 := context.WithCancel(ctx)
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)
	go func() { done1 <- brk1.Run(ctx1) }()
	go func() { done2 <- brk2.Run(ctx2) }()

	var stop1Once, stop2Once sync.Once
	stop1 := func() {
		stop1Once.Do(func() {
			cancel1()
			if runErr := <-done1; runErr != nil {
				t.Errorf("broker-1 Run error: %v", runErr)
			}
			unsub1()
			<-col1.done
		})
	}
	stop2 := func() {
		stop2Once.Do(func() {
			cancel2()
			if runErr := <-done2; runErr != nil {
				t.Errorf("broker-2 Run error: %v", runErr)
			}
			unsub2()
			<-col2.done
		})
	}
	t.Cleanup(func() {
		stop1()
		stop2()
	})

	// Wait until BOTH Brokers have live PostgreSQL LISTEN shinken_broks subscriptions
	// using a non-intrusive probe event on the EventBus.
	const probeType = "chaos_listen_ready_probe"
	probePayload := []byte(`{"origin":"chaos-probe","event":{"type":"` + probeType + `","source":"chaos-probe"}}`)
	isProbe := func(ev broker.StreamEvent) bool { return ev.Type == probeType }

	probeDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(probeDeadline) {
		if err := st.PublishEvent(ctx, probePayload); err != nil {
			t.Fatalf("PublishEvent(probe): %v", err)
		}
		if col1.hasEvent(isProbe) && col2.hasEvent(isProbe) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !col1.hasEvent(isProbe) || !col2.hasEvent(isProbe) {
		t.Fatalf("PostgreSQL LISTEN/NOTIFY EventBus not ready on both brokers: broker-1=%v broker-2=%v",
			col1.hasEvent(isProbe), col2.hasEvent(isProbe))
	}

	// Wait until one Broker has acquired the ingestor lease and persisted the initial sync brok cursor.
	var initialCursor *store.BrokCursor
	initDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(initDeadline) {
		l, lerr := st.GetLease(ctx, ingestLeaseKey)
		c, cerr := st.GetBrokCursor(ctx, schedName)
		if lerr == nil && l != nil && cerr == nil && c != nil && c.LastSeq >= 1 {
			initialCursor = c
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if initialCursor == nil {
		t.Fatal("timed out waiting for initial ingestor lease & brok_cursors persistence")
	}

	// Submit real host/service check results with perfdata & OK -> CRITICAL transition into Scheduler.
	submitCheck := func(req rpc.PassiveCheckRequest) {
		t.Helper()
		req.Author = "chaos-harness"
		req.LeaderEpoch = 1
		req.SchedulerEpoch = schedEpoch
		if err := rpcCli.SubmitPassive(ctx, schedSrv.URL, req); err != nil {
			t.Fatalf("SubmitPassive(%s/%s exit=%d): %v", req.HostName, req.ServiceDesc, req.ExitCode, err)
		}
	}

	// 1. Host PENDING -> UP (1 state_history row, 1 perfdata point: rta)
	submitCheck(rpc.PassiveCheckRequest{
		HostName:    hostName,
		ExitCode:    0,
		Output:      "UP - host reachable",
		PerfdataRaw: "rta=10.5ms;50;100;0",
	})
	// 2. Service PENDING -> OK (1 state_history row, 2 perfdata points: resp_ms, req_s)
	submitCheck(rpc.PassiveCheckRequest{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ExitCode:    0,
		Output:      "OK - 200 healthy",
		PerfdataRaw: "resp_ms=12.4ms;100;250;0 req_s=450",
	})
	// 3. Service OK -> CRITICAL (1 state_history row, 2 perfdata points: resp_ms, req_s)
	submitCheck(rpc.PassiveCheckRequest{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ExitCode:    2,
		Output:      "CRITICAL - 503 backend down",
		PerfdataRaw: "resp_ms=890.0ms;100;250;0 req_s=12",
	})

	phase1SchedSeq := sched.FetchBroks(0, 1).LastSeq
	if phase1SchedSeq <= uint64(initialCursor.LastSeq) {
		t.Fatalf("expected scheduler brok seq to advance beyond %d, got %d", initialCursor.LastSeq, phase1SchedSeq)
	}

	// Wait until PostgreSQL reflects CRITICAL state and brok_cursors reaches phase1SchedSeq.
	phase1Deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(phase1Deadline) {
		svc, serr := st.GetService(ctx, hostName, serviceDesc)
		cur, cerr := st.GetBrokCursor(ctx, schedName)
		if serr == nil && svc.State == domain.ServiceCritical &&
			cerr == nil && cur.LastSeq >= int64(phase1SchedSeq) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Let both Brokers run concurrently across multiple additional poll cycles (3+ cycles @ 200ms).
	time.Sleep(700 * time.Millisecond)

	// Assert exact 1x rows in PostgreSQL perfdata_points (1 + 2 + 2 = 5) and state_history (1 + 1 + 1 = 3).
	countRows := func(table string) int {
		t.Helper()
		var n int
		if qErr := st.Pool().QueryRow(ctx,
			"SELECT COUNT(*) FROM "+table+" WHERE host_name = $1", hostName,
		).Scan(&n); qErr != nil {
			t.Fatalf("count %s: %v", table, qErr)
		}
		return n
	}

	if perfCnt := countRows("perfdata_points"); perfCnt != 5 {
		t.Fatalf("expected exact 1x perfdata_points count=5 (zero duplicates), got %d", perfCnt)
	}
	if histCnt := countRows("state_history"); histCnt != 3 {
		t.Fatalf("expected exact 1x state_history count=3 (zero duplicates), got %d", histCnt)
	}

	// Verify durable brok_cursors table advanced cleanly in PostgreSQL.
	curPhase1, err := st.GetBrokCursor(ctx, schedName)
	if err != nil {
		t.Fatalf("GetBrokCursor phase 1: %v", err)
	}
	if curPhase1.SchedulerEpoch != schedEpoch || curPhase1.LastSeq != int64(phase1SchedSeq) {
		t.Fatalf("brok_cursors mismatch: got epoch=%d last_seq=%d, want epoch=%d last_seq=%d",
			curPhase1.SchedulerEpoch, curPhase1.LastSeq, schedEpoch, phase1SchedSeq)
	}

	// Verify BOTH broker-1 and broker-2 delivered the live SSE updates (host UP, service CRITICAL, state_history CRITICAL).
	isHostUpSSE := func(ev broker.StreamEvent) bool {
		if ev.Type != string(domain.BrokHostStatus) {
			return false
		}
		var h domain.HostStatus
		return json.Unmarshal(ev.Data, &h) == nil && h.Name == hostName && h.State == domain.HostUp
	}
	isSvcCritSSE := func(ev broker.StreamEvent) bool {
		if ev.Type != string(domain.BrokServiceStatus) {
			return false
		}
		var s domain.ServiceStatus
		return json.Unmarshal(ev.Data, &s) == nil &&
			s.HostName == hostName && s.Description == serviceDesc &&
			s.State == domain.ServiceCritical && s.Output == "CRITICAL - 503 backend down"
	}
	isHistCritSSE := func(ev broker.StreamEvent) bool {
		if ev.Type != string(domain.BrokStateHistory) {
			return false
		}
		var h domain.StateHistoryEntry
		return json.Unmarshal(ev.Data, &h) == nil &&
			h.HostName == hostName && h.ServiceDesc == serviceDesc && h.State == "CRITICAL"
	}

	for _, pair := range []struct {
		name string
		col  *sseCollector
	}{
		{name: "broker-1", col: col1},
		{name: "broker-2", col: col2},
	} {
		if !pair.col.waitFor(4*time.Second, isHostUpSSE) {
			t.Fatalf("%s SSE stream missed host_status UP event (received %d events)", pair.name, len(pair.col.snapshot()))
		}
		if !pair.col.waitFor(4*time.Second, isSvcCritSSE) {
			t.Fatalf("%s SSE stream missed service_status CRITICAL event (received %d events)", pair.name, len(pair.col.snapshot()))
		}
		if !pair.col.waitFor(4*time.Second, isHistCritSSE) {
			t.Fatalf("%s SSE stream missed state_history CRITICAL event (received %d events)", pair.name, len(pair.col.snapshot()))
		}
	}

	// Identify the currently elected ingestor Broker from PostgreSQL ha_leases and stop it.
	leasePhase1, err := st.GetLease(ctx, ingestLeaseKey)
	if err != nil {
		t.Fatalf("GetLease(%s): %v", ingestLeaseKey, err)
	}
	electedName := leasePhase1.Holder
	leaseEpochBefore := leasePhase1.Epoch

	var (
		remainingName string
		remainingCol  *sseCollector
		stopElected   func()
	)
	switch {
	case strings.HasPrefix(electedName, "broker-1:"):
		remainingName = "broker-2"
		remainingCol = col2
		stopElected = stop1
	case strings.HasPrefix(electedName, "broker-2:"):
		remainingName = "broker-1"
		remainingCol = col1
		stopElected = stop2
	default:
		t.Fatalf("unexpected ingestor lease holder %q", electedName)
	}

	stopElected()

	// Submit a subsequent recovery check (CRITICAL -> OK, 1 new state_history row, 1 new perfdata point).
	submitCheck(rpc.PassiveCheckRequest{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ExitCode:    0,
		Output:      "OK - recovered after broker failover",
		PerfdataRaw: "resp_ms=9.8ms;100;250;0",
	})
	phase2SchedSeq := sched.FetchBroks(0, 1).LastSeq

	// Wait for the remaining Broker to take over the ingestor lease and persist the new check result.
	failoverDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(failoverDeadline) {
		l, lerr := st.GetLease(ctx, ingestLeaseKey)
		svc, serr := st.GetService(ctx, hostName, serviceDesc)
		cur, cerr := st.GetBrokCursor(ctx, schedName)
		if lerr == nil && strings.HasPrefix(l.Holder, remainingName+":") &&
			serr == nil && svc.State == domain.ServiceOK && svc.Output == "OK - recovered after broker failover" &&
			cerr == nil && cur.LastSeq >= int64(phase2SchedSeq) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Run a couple more poll cycles on the surviving Broker to verify zero duplicate inserts.
	time.Sleep(500 * time.Millisecond)

	leasePhase2, err := st.GetLease(ctx, ingestLeaseKey)
	if err != nil {
		t.Fatalf("GetLease after failover: %v", err)
	}
	if !strings.HasPrefix(leasePhase2.Holder, remainingName+":") {
		t.Fatalf("expected remaining broker %q to hold ingest lease after failover, got %q", remainingName, leasePhase2.Holder)
	}
	if leasePhase2.Epoch <= leaseEpochBefore {
		t.Fatalf("expected ingest lease epoch to increment past %d on takeover, got %d", leaseEpochBefore, leasePhase2.Epoch)
	}

	svcAfter, err := st.GetService(ctx, hostName, serviceDesc)
	if err != nil || svcAfter.State != domain.ServiceOK || svcAfter.Output != "OK - recovered after broker failover" {
		t.Fatalf("expected service recovered OK after broker failover, got %+v err=%v", svcAfter, err)
	}

	curPhase2, err := st.GetBrokCursor(ctx, schedName)
	if err != nil {
		t.Fatalf("GetBrokCursor phase 2: %v", err)
	}
	if curPhase2.SchedulerEpoch != schedEpoch || curPhase2.LastSeq != int64(phase2SchedSeq) || curPhase2.LastSeq <= curPhase1.LastSeq {
		t.Fatalf("expected durable cursor advance from %d to %d (epoch=%d), got %+v",
			curPhase1.LastSeq, phase2SchedSeq, schedEpoch, curPhase2)
	}

	// Exact 1x totals after failover: 5 + 1 = 6 perfdata_points, 3 + 1 = 4 state_history (zero duplication of earlier rows!).
	if perfCnt := countRows("perfdata_points"); perfCnt != 6 {
		t.Fatalf("expected exact 1x perfdata_points count=6 after failover (no earlier row duplication), got %d", perfCnt)
	}
	if histCnt := countRows("state_history"); histCnt != 4 {
		t.Fatalf("expected exact 1x state_history count=4 after failover (no earlier row duplication), got %d", histCnt)
	}

	isSvcRecoveredSSE := func(ev broker.StreamEvent) bool {
		if ev.Type != string(domain.BrokServiceStatus) {
			return false
		}
		var s domain.ServiceStatus
		return json.Unmarshal(ev.Data, &s) == nil &&
			s.HostName == hostName && s.Description == serviceDesc &&
			s.State == domain.ServiceOK && s.Output == "OK - recovered after broker failover"
	}
	if !remainingCol.waitFor(3*time.Second, isSvcRecoveredSSE) {
		t.Fatalf("surviving broker %s SSE stream missed recovery event", remainingName)
	}
}

// TestHAChaos_ZombieSchedulerEpochFencingPreventsRegression verifies against real PostgreSQL 16
// that stale zombie Scheduler writes (ApplyBroksBatchWithCursor and SyncSchedulerStateFenced at
// scheduler_epoch = 1, and out-of-order brok_seq at epoch = 2) are strictly rejected or ignored
// without regressing host/service CRITICAL state or cursor watermarks written at epoch 2, seq 10.
func TestHAChaos_ZombieSchedulerEpochFencingPreventsRegression(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	const (
		schedName   = "sched-epoch-1"
		zombieName  = "sched-zombie-split"
		hostName    = "fenced-core-01"
		serviceDesc = "Database"
	)

	// Step 1: Authoritative Scheduler at scheduler_epoch = 2, brok_seq = 10 writes CRITICAL outage state.
	critHost := domain.HostStatus{
		Name:                    hostName,
		Alias:                   "Fenced Core 01",
		Address:                 "10.99.0.10",
		Realm:                   "All",
		State:                   domain.HostDown,
		StateType:               domain.StateHard,
		Attempt:                 3,
		MaxAttempts:             3,
		Output:                  "CRITICAL - primary outage at epoch 2",
		BusinessImpact:          domain.ImpactCritical,
		EffectiveBusinessImpact: domain.ImpactCritical,
		IsProblem:               true,
		SchedulerName:           schedName,
		LastCheck:               &now,
		UpdatedAt:               now,
	}
	critSvc := domain.ServiceStatus{
		HostName:                hostName,
		Description:             serviceDesc,
		DisplayName:             serviceDesc,
		Realm:                   "All",
		State:                   domain.ServiceCritical,
		StateType:               domain.StateHard,
		Attempt:                 3,
		MaxAttempts:             3,
		Output:                  "CRITICAL - database unreachable at epoch 2",
		BusinessImpact:          domain.ImpactCritical,
		EffectiveBusinessImpact: domain.ImpactCritical,
		IsProblem:               true,
		SchedulerName:           schedName,
		LastCheck:               &now,
		UpdatedAt:               now,
	}

	critHostRaw, err := json.Marshal(critHost)
	if err != nil {
		t.Fatalf("marshal critHost: %v", err)
	}
	critSvcRaw, err := json.Marshal(critSvc)
	if err != nil {
		t.Fatalf("marshal critSvc: %v", err)
	}

	if err := st.ApplyBroksBatchWithCursor(ctx, schedName, 2, []domain.Brok{
		{Seq: 10, Type: domain.BrokHostStatus, Timestamp: now, Source: schedName, Payload: critHostRaw},
		{Seq: 10, Type: domain.BrokServiceStatus, Timestamp: now, Source: schedName, Payload: critSvcRaw},
	}, 10); err != nil {
		t.Fatalf("ApplyBroksBatchWithCursor(epoch=2, seq=10): %v", err)
	}

	assertRemainsCriticalAtEpoch2 := func(stage string) {
		t.Helper()
		h, gErr := st.GetHost(ctx, hostName)
		if gErr != nil {
			t.Fatalf("%s: GetHost(%s): %v", stage, hostName, gErr)
		}
		if h.State != domain.HostDown || h.Output != "CRITICAL - primary outage at epoch 2" || !h.IsProblem {
			t.Fatalf("%s: host regressed! got state=%s output=%q is_problem=%v", stage, h.State, h.Output, h.IsProblem)
		}
		var hostEpoch, hostSeq int64
		if qErr := st.Pool().QueryRow(ctx,
			"SELECT scheduler_epoch, brok_seq FROM host_states WHERE name = $1", hostName,
		).Scan(&hostEpoch, &hostSeq); qErr != nil {
			t.Fatalf("%s: query host_states fencing cols: %v", stage, qErr)
		}
		if hostEpoch != 2 || hostSeq != 10 {
			t.Fatalf("%s: host_states fencing columns regressed: got epoch=%d seq=%d, want epoch=2 seq=10",
				stage, hostEpoch, hostSeq)
		}

		svc, sErr := st.GetService(ctx, hostName, serviceDesc)
		if sErr != nil {
			t.Fatalf("%s: GetService(%s/%s): %v", stage, hostName, serviceDesc, sErr)
		}
		if svc.State != domain.ServiceCritical || svc.Output != "CRITICAL - database unreachable at epoch 2" || !svc.IsProblem {
			t.Fatalf("%s: service regressed! got state=%s output=%q is_problem=%v", stage, svc.State, svc.Output, svc.IsProblem)
		}
		var svcEpoch, svcSeq int64
		if qErr := st.Pool().QueryRow(ctx,
			"SELECT scheduler_epoch, brok_seq FROM service_states WHERE host_name = $1 AND description = $2",
			hostName, serviceDesc,
		).Scan(&svcEpoch, &svcSeq); qErr != nil {
			t.Fatalf("%s: query service_states fencing cols: %v", stage, qErr)
		}
		if svcEpoch != 2 || svcSeq != 10 {
			t.Fatalf("%s: service_states fencing columns regressed: got epoch=%d seq=%d, want epoch=2 seq=10",
				stage, svcEpoch, svcSeq)
		}

		cur, cErr := st.GetBrokCursor(ctx, schedName)
		if cErr != nil {
			t.Fatalf("%s: GetBrokCursor(%s): %v", stage, schedName, cErr)
		}
		if cur.SchedulerEpoch != 2 || cur.LastSeq != 10 {
			t.Fatalf("%s: brok_cursors regressed: got epoch=%d last_seq=%d, want epoch=2 last_seq=10",
				stage, cur.SchedulerEpoch, cur.LastSeq)
		}
	}

	assertRemainsCriticalAtEpoch2("initial-epoch-2")

	// Prepare stale zombie UP/OK payloads from scheduler_epoch = 1.
	zombieHost := critHost
	zombieHost.State = domain.HostUp
	zombieHost.Output = "UP - stale zombie scheduler epoch 1"
	zombieHost.IsProblem = false

	zombieSvc := critSvc
	zombieSvc.State = domain.ServiceOK
	zombieSvc.Output = "OK - stale zombie scheduler epoch 1"
	zombieSvc.IsProblem = false

	zombieHostRaw, err := json.Marshal(zombieHost)
	if err != nil {
		t.Fatalf("marshal zombieHost: %v", err)
	}
	zombieSvcRaw, err := json.Marshal(zombieSvc)
	if err != nil {
		t.Fatalf("marshal zombieSvc: %v", err)
	}

	// Attack 1: Same-scheduler zombie ApplyBroksBatchWithCursor at epoch = 1 (even with huge seq = 999)
	// MUST be strictly rejected with store.ErrStaleEpoch.
	err = st.ApplyBroksBatchWithCursor(ctx, schedName, 1, []domain.Brok{
		{Seq: 999, Type: domain.BrokHostStatus, Timestamp: now, Source: schedName, Payload: zombieHostRaw},
		{Seq: 999, Type: domain.BrokServiceStatus, Timestamp: now, Source: schedName, Payload: zombieSvcRaw},
	}, 999)
	if !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("expected store.ErrStaleEpoch from zombie ApplyBroksBatchWithCursor(epoch=1), got %v", err)
	}
	assertRemainsCriticalAtEpoch2("after-zombie-batch-same-scheduler")

	// Attack 2: Cross-scheduler split-brain zombie ApplyBroksBatchWithCursor at epoch = 1 from a
	// different scheduler name (no prior brok_cursors row): SQL row-level epoch WHERE guard MUST ignore regression.
	zombieHostCross := zombieHost
	zombieHostCross.SchedulerName = zombieName
	zombieSvcCross := zombieSvc
	zombieSvcCross.SchedulerName = zombieName
	zombieHostCrossRaw, _ := json.Marshal(zombieHostCross)
	zombieSvcCrossRaw, _ := json.Marshal(zombieSvcCross)

	if err := st.ApplyBroksBatchWithCursor(ctx, zombieName, 1, []domain.Brok{
		{Seq: 999, Type: domain.BrokHostStatus, Timestamp: now, Source: zombieName, Payload: zombieHostCrossRaw},
		{Seq: 999, Type: domain.BrokServiceStatus, Timestamp: now, Source: zombieName, Payload: zombieSvcCrossRaw},
	}, 999); err != nil {
		t.Fatalf("cross-scheduler ApplyBroksBatchWithCursor(epoch=1) returned unexpected error: %v", err)
	}
	assertRemainsCriticalAtEpoch2("after-zombie-batch-cross-scheduler")

	// Attack 3: Same-epoch out-of-order brok_seq regression (epoch = 2, seq = 5 < 10)
	// MUST be strictly rejected with store.ErrStaleEpoch AND must not regress state or brok_cursors.last_seq.
	if err := st.ApplyBroksBatchWithCursor(ctx, schedName, 2, []domain.Brok{
		{Seq: 5, Type: domain.BrokHostStatus, Timestamp: now, Source: schedName, Payload: zombieHostRaw},
		{Seq: 5, Type: domain.BrokServiceStatus, Timestamp: now, Source: schedName, Payload: zombieSvcRaw},
	}, 5); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("expected store.ErrStaleEpoch from out-of-order same-epoch ApplyBroksBatchWithCursor(epoch=2, seq=5), got %v", err)
	}
	assertRemainsCriticalAtEpoch2("after-out-of-order-seq-5")

	// Attack 4: Zombie SyncSchedulerStateFenced at scheduler_epoch = 1 with old UP/OK state
	// MUST return store.ErrStaleEpoch and preserve CRITICAL state at epoch 2.
	if err := st.SyncSchedulerStateFenced(ctx, schedName, 1,
		[]domain.HostStatus{zombieHost},
		[]domain.ServiceStatus{zombieSvc},
	); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("expected store.ErrStaleEpoch from zombie SyncSchedulerStateFenced(epoch=1), got %v", err)
	}
	assertRemainsCriticalAtEpoch2("after-zombie-sync-same-scheduler")

	// Attack 5: Zombie SyncSchedulerStateFenced at epoch = 1 with empty slices trying to wipe
	// the scheduler's inventory MUST also return store.ErrStaleEpoch and delete nothing.
	if err := st.SyncSchedulerStateFenced(ctx, schedName, 1, nil, nil); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("expected store.ErrStaleEpoch from zombie empty SyncSchedulerStateFenced(epoch=1), got %v", err)
	}
	assertRemainsCriticalAtEpoch2("after-zombie-sync-empty-wipe")

	// Attack 6: Cross-scheduler zombie SyncSchedulerStateFenced at epoch = 1 attempting to overwrite
	// fenced-core-01 with UP/OK MUST be ignored by PostgreSQL row-level epoch fencing.
	if err := st.SyncSchedulerStateFenced(ctx, zombieName, 1,
		[]domain.HostStatus{zombieHostCross},
		[]domain.ServiceStatus{zombieSvcCross},
	); err != nil {
		t.Fatalf("cross-scheduler SyncSchedulerStateFenced(epoch=1) returned unexpected error: %v", err)
	}
	assertRemainsCriticalAtEpoch2("after-zombie-sync-cross-scheduler")

	// Positive sanity check: a legitimate newer epoch (scheduler_epoch = 3, brok_seq = 1)
	// cleanly advances the state, proving fencing blocks only stale regressions.
	recoveredHost := critHost
	recoveredHost.State = domain.HostUp
	recoveredHost.Output = "UP - recovered at epoch 3"
	recoveredHost.IsProblem = false
	recoveredHostRaw, _ := json.Marshal(recoveredHost)

	if err := st.ApplyBroksBatchWithCursor(ctx, schedName, 3, []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: schedName, Payload: recoveredHostRaw},
	}, 1); err != nil {
		t.Fatalf("ApplyBroksBatchWithCursor(epoch=3, seq=1): %v", err)
	}
	gotRecovered, err := st.GetHost(ctx, hostName)
	if err != nil || gotRecovered.State != domain.HostUp || gotRecovered.Output != "UP - recovered at epoch 3" {
		t.Fatalf("expected forward epoch=3 update to succeed, got %+v err=%v", gotRecovered, err)
	}
}
