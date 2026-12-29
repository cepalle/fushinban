// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/daemon/poller"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/receiver"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/postgres"
)

type hiccupLeaseStore struct {
	*postgres.Store
	failRemaining atomic.Int32
}

func (h *hiccupLeaseStore) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if h.failRemaining.Load() > 0 {
		if h.failRemaining.Add(-1) >= 0 {
			return store.Lease{}, false, errors.New("simulated transient postgresql connection blip")
		}
	}
	return h.Store.AcquireOrRenewLease(ctx, key, holder, ttl)
}

type interceptBatchStore struct {
	*postgres.Store
	onFencedBatch func(ctx context.Context, schedName string, schedEpoch int64, ingestKey string, ingestEpoch int64, broks []domain.Brok, lastSeq int64) (bool, error)
}

func (i *interceptBatchStore) ApplyBroksBatchFenced(
	ctx context.Context,
	schedName string,
	schedEpoch int64,
	ingestKey string,
	ingestEpoch int64,
	broks []domain.Brok,
	lastSeq int64,
) error {
	if i.onFencedBatch != nil {
		if handled, err := i.onFencedBatch(ctx, schedName, schedEpoch, ingestKey, ingestEpoch, broks, lastSeq); handled {
			return err
		}
	}
	return i.Store.ApplyBroksBatchFenced(ctx, schedName, schedEpoch, ingestKey, ingestEpoch, broks, lastSeq)
}

func writeMultiHostChaosConfig(t *testing.T, hosts []string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_file=base.cfg\n"), 0o600); err != nil {
		t.Fatalf("write shinken.cfg: %v", err)
	}
	var sb strings.Builder
	sb.WriteString(`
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
`)
	for i, h := range hosts {
		sb.WriteString("define host {\n")
		sb.WriteString("  host_name " + h + "\n")
		sb.WriteString("  address 10.88.0." + string(rune('1'+(i%9))) + "\n")
		sb.WriteString("  check_command chk_ok\n")
		sb.WriteString("  check_period 24x7\n")
		sb.WriteString("  notification_period 24x7\n")
		sb.WriteString("  max_check_attempts 1\n")
		sb.WriteString("}\n")
		sb.WriteString("define service {\n")
		sb.WriteString("  host_name " + h + "\n")
		sb.WriteString("  service_description HTTP\n")
		sb.WriteString("  check_command chk_ok\n")
		sb.WriteString("  check_period 24x7\n")
		sb.WriteString("  notification_period 24x7\n")
		sb.WriteString("  max_check_attempts 1\n")
		sb.WriteString("}\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "base.cfg"), []byte(sb.String()), 0o600); err != nil {
		t.Fatalf("write base.cfg: %v", err)
	}
	return dir
}

// Scenario 1: Arbiter PG hiccup x3 -> arbiter-2 failover without HTTP 409 or fabricated local epoch.
func TestHAChaos_StageB_ArbiterPGHiccupFailoverNo409(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgDir := writeChaosArbiterConfigDir(t)

	sched, err := scheduler.New(scheduler.Options{
		Name:   "sched-1",
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	schedSrv := httptest.NewServer(sched.Handler())
	defer schedSrv.Close()
	sh, sp := hostPortFromURL(t, schedSrv.URL)

	hiccup := &hiccupLeaseStore{Store: st}
	sats := []domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
	}

	arb1, err := arbiter.New(arbiter.Options{
		Name:       "arbiter-1",
		ConfigDir:  cfgDir,
		Store:      hiccup,
		LeaseTTL:   300 * time.Millisecond,
		Satellites: sats,
		Logger:     discard,
	})
	if err != nil {
		t.Fatalf("arb1.New: %v", err)
	}
	arb2, err := arbiter.New(arbiter.Options{
		Name:       "arbiter-2",
		ConfigDir:  cfgDir,
		Store:      st,
		LeaseTTL:   300 * time.Millisecond,
		Satellites: sats,
		Logger:     discard,
	})
	if err != nil {
		t.Fatalf("arb2.New: %v", err)
	}

	arb1.Reconcile(ctx)
	if !arb1.Active() || arb1.LeaderEpoch() != 1 || sched.LeaderEpoch() != 1 {
		t.Fatalf("expected arb1 leader epoch=1 on sched-1, got arb1=%v/%d sched=%d",
			arb1.Active(), arb1.LeaderEpoch(), sched.LeaderEpoch())
	}

	// Simulate 3 consecutive PG blips on arbiter-1; it must step down cleanly without bumping epoch locally.
	hiccup.failRemaining.Store(3)
	for range 3 {
		arb1.Reconcile(ctx)
	}
	if arb1.Active() {
		t.Fatal("expected arb1 to step down after PG hiccups")
	}
	if arb1.LeaderEpoch() != 1 {
		t.Fatalf("expected arb1 NOT to fabricate local epoch beyond PG epoch 1, got %d", arb1.LeaderEpoch())
	}

	// Wait for lease TTL to expire so arbiter-2 legitimately takes over epoch=2 from PostgreSQL.
	time.Sleep(400 * time.Millisecond)

	arb2.Reconcile(ctx)
	if !arb2.Active() || arb2.LeaderEpoch() != 2 {
		t.Fatalf("expected arb2 to acquire PG lease epoch=2, got active=%v epoch=%d", arb2.Active(), arb2.LeaderEpoch())
	}
	if sched.LeaderEpoch() != 2 || !sched.Active() {
		t.Fatalf("expected sched-1 to accept arb2 epoch=2 without 409, got active=%v epoch=%d",
			sched.Active(), sched.LeaderEpoch())
	}

	// Once PG recovers for arb1, it must observe arb2 holds epoch=2 and stay standby.
	arb1.Reconcile(ctx)
	if arb1.Active() || arb1.LeaderEpoch() != 1 {
		t.Fatalf("expected arb1 to remain standby with epoch=1, got active=%v epoch=%d", arb1.Active(), arb1.LeaderEpoch())
	}
}

// Scenario 2: Real 2-phase ordered failover drain with zero lost broks in PostgreSQL 16.
func TestHAChaos_StageB_TwoPhaseDrainZeroLostBroks(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgDir := writeChaosArbiterConfigDir(t)

	sched1, err := scheduler.New(scheduler.Options{Name: "sched-1", Logger: discard})
	if err != nil {
		t.Fatalf("sched1.New: %v", err)
	}
	sched2, err := scheduler.New(scheduler.Options{Name: "sched-2", Logger: discard})
	if err != nil {
		t.Fatalf("sched2.New: %v", err)
	}
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	s1Srv := httptest.NewServer(sched1.Handler())
	defer s1Srv.Close()
	s2Srv := httptest.NewServer(sched2.Handler())
	defer s2Srv.Close()
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	s1h, s1p := hostPortFromURL(t, s1Srv.URL)
	s2h, s2p := hostPortFromURL(t, s2Srv.URL)
	bh, bp := hostPortFromURL(t, bSrv.URL)

	arb, err := arbiter.New(arbiter.Options{
		Name:               "arbiter-1",
		ConfigDir:          cfgDir,
		Store:              st,
		MaxMissed:          2,
		FailoverDrainDelay: 400 * time.Millisecond,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p, Spare: false},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: s2h, Port: s2p, Spare: true},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp, Spare: false},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("arb.New: %v", err)
	}

	brkDone := make(chan struct{})
	go func() {
		defer close(brkDone)
		_ = brk.Run(ctx)
	}()
	defer func() {
		cancel()
		<-brkDone
	}()

	arb.Reconcile(ctx)
	if !sched1.Active() || sched2.Active() {
		t.Fatalf("expected sched-1 active, sched-2 standby; got s1=%v s2=%v", sched1.Active(), sched2.Active())
	}

	// Emit a critical state change on sched-1 right before putting it into Phase 1 Drain.
	if err := sched1.ExecuteCommand(domain.ExternalCommand{
		Kind:       domain.CmdPassiveCheckResult,
		ObjectType: domain.ObjectHost,
		HostName:   "seed-host-1",
		ExitCode:   1,
		Output:     "DOWN - final pre-drain brok",
	}); err != nil {
		t.Fatalf("passive down on sched-1: %v", err)
	}

	// Manually invoke Phase 1 Drain: scheduling/leasing stops immediately, yet GET /rpc/broks
	// continues serving remaining buffered broks with Draining=true so broker-1 flushes them to PG16.
	if err := sched1.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     arb.ConfigSnapshot().Hash,
		Active:         false,
		Drain:          true,
		LeaderEpoch:    arb.LeaderEpoch(),
		SchedulerEpoch: arb.SchedulerEpoch(),
	}); err != nil {
		t.Fatalf("Phase 1 drain ApplyConfig: %v", err)
	}
	if sched1.Active() || !sched1.Draining() {
		t.Fatalf("expected sched-1 active=false draining=true, got active=%v draining=%v", sched1.Active(), sched1.Draining())
	}
	if checks := sched1.LeaseChecks("poller-1", 10); len(checks) != 0 {
		t.Fatalf("expected zero leased checks while draining, got %d", len(checks))
	}

	cli, err := rpc.NewClientWithOptions(rpc.ClientOptions{Timeout: 3 * time.Second, Role: string(domain.RoleBroker)})
	if err != nil {
		t.Fatalf("rpc client: %v", err)
	}
	brokResp, err := cli.FetchBroks(ctx, s1Srv.URL, 0, 100)
	if err != nil {
		t.Fatalf("GET /rpc/broks must remain available during Phase 1 Drain: %v", err)
	}
	if !brokResp.Draining {
		t.Fatal("expected BrokBatchResponse.Draining=true during Phase 1 Drain")
	}

	// Wait for broker-1's 200ms poll loop to drain the DOWN brok into PostgreSQL 16.
	deadline := time.Now().Add(3 * time.Second)
	var drained bool
	for time.Now().Before(deadline) {
		h, gErr := st.GetHost(ctx, "seed-host-1")
		if gErr == nil && h != nil && h.State == domain.HostDown && strings.Contains(h.Output, "final pre-drain brok") {
			drained = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !drained {
		h, gErr := st.GetHost(ctx, "seed-host-1")
		t.Fatalf("expected pre-drain DOWN brok drained into PG16, got host=%+v err=%v", h, gErr)
	}

	// Phase 2 full demotion clears Draining and disables /rpc/broks.
	if err := sched1.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     arb.ConfigSnapshot().Hash,
		Active:         false,
		Drain:          false,
		LeaderEpoch:    arb.LeaderEpoch(),
		SchedulerEpoch: arb.SchedulerEpoch() + 1,
	}); err != nil {
		t.Fatalf("Phase 2 demote ApplyConfig: %v", err)
	}
	if sched1.Draining() || sched1.Active() {
		t.Fatalf("expected sched-1 fully demoted after Phase 2, got active=%v draining=%v", sched1.Active(), sched1.Draining())
	}
	if _, err := cli.FetchBroks(ctx, s1Srv.URL, 0, 100); err == nil {
		t.Fatal("expected GET /rpc/broks rejected after Phase 2 full demotion")
	}
}

// Scenario 3: Surviving active scheduler-1 keeps live state on peer failover (does NOT overwrite already-owned hosts from PG16).
func TestHAChaos_StageB_SurvivingSchedulerPreservesLiveState(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	hostNames := make([]string, 0, 20)
	for i := range 20 {
		hostNames = append(hostNames, "srv-"+string(rune('a'+i)))
	}
	cfgDir := writeMultiHostChaosConfig(t, hostNames)

	sched1, err := scheduler.New(scheduler.Options{Name: "sched-1", Logger: discard})
	if err != nil {
		t.Fatalf("sched1.New: %v", err)
	}
	var s2Down atomic.Bool
	sched2, err := scheduler.New(scheduler.Options{Name: "sched-2", Logger: discard})
	if err != nil {
		t.Fatalf("sched2.New: %v", err)
	}
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	s1Srv := httptest.NewServer(sched1.Handler())
	defer s1Srv.Close()
	s2Inner := sched2.Handler()
	s2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s2Down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s2Inner.ServeHTTP(w, r)
	}))
	defer s2Srv.Close()
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	s1h, s1p := hostPortFromURL(t, s1Srv.URL)
	s2h, s2p := hostPortFromURL(t, s2Srv.URL)
	bh, bp := hostPortFromURL(t, bSrv.URL)

	arb, err := arbiter.New(arbiter.Options{
		Name:               "arbiter-1",
		ConfigDir:          cfgDir,
		Store:              st,
		MaxMissed:          1,
		FailoverDrainDelay: 100 * time.Millisecond,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: s2h, Port: s2p},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("arb.New: %v", err)
	}
	arb.Reconcile(ctx)

	// Pick one host owned by sched-1 and one host owned by sched-2.
	var s1Owned, s2Owned string
	for _, h := range hostNames {
		if s1Owned == "" {
			if err := sched1.ExecuteCommand(domain.ExternalCommand{
				Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
				HostName: h, ExitCode: 1, Output: "DOWN - authoritative live state on sched-1",
			}); err == nil {
				s1Owned = h
				continue
			}
		}
		if s2Owned == "" {
			if err := sched2.ExecuteCommand(domain.ExternalCommand{
				Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
				HostName: h, ExitCode: 1, Output: "DOWN - persisted state from sched-2",
			}); err == nil {
				s2Owned = h
			}
		}
	}
	if s1Owned == "" || s2Owned == "" {
		t.Fatalf("expected hosts distributed across both schedulers, got s1Owned=%q s2Owned=%q", s1Owned, s2Owned)
	}

	// Acknowledge s1Owned live on sched-1 (NOT persisted to PG16).
	if err := sched1.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost,
		HostName: s1Owned, Author: "ops", Comment: "live ack",
	}); err != nil {
		t.Fatalf("ack on sched-1: %v", err)
	}

	// Write STALE UP state for s1Owned into PG16, and genuine DOWN state for s2Owned into PG16.
	now := time.Now().UTC()
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: s1Owned, State: domain.HostUp, Output: "UP - stale pg row", Acknowledged: false, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed stale s1Owned in PG16: %v", err)
	}
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: s2Owned, State: domain.HostDown, Output: "DOWN - retained from sched-2", Acknowledged: true, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed retained s2Owned in PG16: %v", err)
	}

	// Kill sched-2 -> arbiter bumps SchedulerEpoch and rebalances s2Owned onto surviving sched-1.
	s2Down.Store(true)
	arb.Reconcile(ctx)

	batch := sched1.FetchBroks(0, 100)
	if len(batch.Broks) == 0 {
		t.Fatal("expected initial sync brok from surviving sched-1 after rebalance")
	}
	var syncPayload domain.InitialSyncPayload
	if err := json.Unmarshal(batch.Broks[0].Payload, &syncPayload); err != nil {
		t.Fatalf("unmarshal sync payload: %v", err)
	}
	var gotS1, gotS2 *domain.HostStatus
	for i := range syncPayload.Hosts {
		h := &syncPayload.Hosts[i]
		switch h.Name {
		case s1Owned:
			gotS1 = h
		case s2Owned:
			gotS2 = h
		}
	}
	if gotS1 == nil || gotS1.State != domain.HostDown || !gotS1.Acknowledged || !strings.Contains(gotS1.Output, "authoritative live state") {
		t.Fatalf("surviving sched-1 overwrote already-owned host %s! got=%+v", s1Owned, gotS1)
	}
	if gotS2 == nil || gotS2.State != domain.HostDown || !gotS2.Acknowledged || !strings.Contains(gotS2.Output, "retained from sched-2") {
		t.Fatalf("surviving sched-1 failed to hydrate newly acquired host %s! got=%+v", s2Owned, gotS2)
	}
}

// Scenario 4: Fast Scheduler restart with new BootID bumps epoch and persists new broks cleanly.
func TestHAChaos_StageB_FastSchedulerRestartBootID(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgDir := writeChaosArbiterConfigDir(t)

	schedA, err := scheduler.New(scheduler.Options{Name: "sched-1", Logger: discard})
	if err != nil {
		t.Fatalf("schedA.New: %v", err)
	}
	schedB, err := scheduler.New(scheduler.Options{Name: "sched-1", Logger: discard})
	if err != nil {
		t.Fatalf("schedB.New: %v", err)
	}
	if schedA.BootID() == "" || schedA.BootID() == schedB.BootID() {
		t.Fatalf("expected distinct non-empty BootIDs, got A=%q B=%q", schedA.BootID(), schedB.BootID())
	}

	var swap atomic.Bool
	hA, hB := schedA.Handler(), schedB.Handler()
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if swap.Load() {
			hB.ServeHTTP(w, r)
			return
		}
		hA.ServeHTTP(w, r)
	}))
	defer schedSrv.Close()

	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	sh, sp := hostPortFromURL(t, schedSrv.URL)
	bh, bp := hostPortFromURL(t, bSrv.URL)

	arb, err := arbiter.New(arbiter.Options{
		Name:      "arbiter-1",
		ConfigDir: cfgDir,
		Store:     st,
		MaxMissed: 3,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("arb.New: %v", err)
	}

	brkDone := make(chan struct{})
	go func() {
		defer close(brkDone)
		_ = brk.Run(ctx)
	}()
	defer func() {
		cancel()
		<-brkDone
	}()

	arb.Reconcile(ctx)
	epoch1 := arb.SchedulerEpoch()
	if err := schedA.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
		HostName: "seed-host-1", ExitCode: 1, Output: "DOWN - boot A",
	}); err != nil {
		t.Fatalf("passive on schedA: %v", err)
	}

	// Wait for broker to persist epoch1 cursor in PG16.
	waitCursor := func(wantEpoch int64, wantOutput string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			cur, cErr := st.GetBrokCursor(ctx, "sched-1")
			h, hErr := st.GetHost(ctx, "seed-host-1")
			if cErr == nil && cur != nil && cur.SchedulerEpoch == wantEpoch &&
				hErr == nil && h != nil && strings.Contains(h.Output, wantOutput) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		cur, _ := st.GetBrokCursor(ctx, "sched-1")
		h, _ := st.GetHost(ctx, "seed-host-1")
		t.Fatalf("timeout waiting for epoch=%d output=%q; got cursor=%+v host=%+v", wantEpoch, wantOutput, cur, h)
	}
	waitCursor(epoch1, "boot A")

	// Instant restart: swap schedA -> schedB with ZERO missed pings!
	swap.Store(true)
	arb.Reconcile(ctx)
	if arb.SchedulerEpoch() <= epoch1 {
		t.Fatalf("expected BootID change to bump SchedulerEpoch above %d, got %d", epoch1, arb.SchedulerEpoch())
	}
	if !schedB.Active() {
		t.Fatal("expected restarted schedB to receive config and become active immediately")
	}
	if err := schedB.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
		HostName: "seed-host-1", ExitCode: 0, Output: "UP - boot B",
	}); err != nil {
		t.Fatalf("passive on schedB: %v", err)
	}
	waitCursor(arb.SchedulerEpoch(), "boot B")
}

// Scenario 5: Stale Broker ingestor lease epoch is rejected in SQL tx and emits NO SSE/module dispatch.
func TestHAChaos_StageB_StaleBrokerIngestLeaseRejected(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	const schedName = "sched-lease-fence"
	const leaseKey = "broker:ingest:" + schedName
	now := time.Now().UTC()

	l1, held, err := st.AcquireOrRenewLease(ctx, leaseKey, "broker-1", 100*time.Millisecond)
	if err != nil || !held || l1.Epoch != 1 {
		t.Fatalf("broker-1 AcquireOrRenewLease: lease=%+v held=%v err=%v", l1, held, err)
	}
	time.Sleep(180 * time.Millisecond)
	l2, held, err := st.AcquireOrRenewLease(ctx, leaseKey, "broker-2", 10*time.Second)
	if err != nil || !held || l2.Epoch != 2 {
		t.Fatalf("broker-2 AcquireOrRenewLease: lease=%+v held=%v err=%v", l2, held, err)
	}

	rawHost, _ := json.Marshal(domain.HostStatus{
		Name: "fenced-host", State: domain.HostDown, Output: "DOWN - stale broker-1", UpdatedAt: now,
	})
	err = st.ApplyBroksBatchFenced(ctx, schedName, 1, leaseKey, l1.Epoch, []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: schedName, Payload: rawHost},
	}, 1)
	if !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("expected store.ErrLeaseNotHeld for stale ingest lease epoch=1, got %v", err)
	}
	if _, gErr := st.GetHost(ctx, "fenced-host"); !errors.Is(gErr, store.ErrNotFound) {
		t.Fatalf("expected stale ingest batch NOT persisted, got err=%v", gErr)
	}

	// Verify real broker.Daemon suppresses SSE fanout when ApplyBroksBatchFenced returns ErrLeaseNotHeld.
	// Use a distinct scheduler name so broker-stale acquires the lease first, then loses it right at persist time.
	const staleSchedName = "sched-lease-fence-2"
	var (
		mu         sync.Mutex
		sawErrChan = make(chan struct{}, 1)
	)
	wrapped := &interceptBatchStore{
		Store: st,
		onFencedBatch: func(ctx context.Context, sn string, se int64, ik string, ie int64, broks []domain.Brok, lastSeq int64) (bool, error) {
			if sn == staleSchedName {
				mu.Lock()
				select {
				case sawErrChan <- struct{}{}:
				default:
				}
				mu.Unlock()
				return true, store.ErrLeaseNotHeld
			}
			return false, nil
		},
	}

	brk, err := broker.New(broker.Options{Name: "broker-stale", Store: wrapped, IngestLeaseTTL: 5 * time.Second, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	subCh, unsub := brk.Subscribe()
	defer unsub()
	collector := newSSECollector(subCh)

	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks:          []domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: staleSchedName, Payload: rawHost}},
			LastSeq:        1,
			SchedulerEpoch: 1,
		})
	}))
	defer schedSrv.Close()
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	sh, sp := hostPortFromURL(t, schedSrv.URL)
	arbCli, err := rpc.NewClientWithOptions(rpc.ClientOptions{Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err != nil {
		t.Fatalf("rpc arbiter client: %v", err)
	}
	if err := arbCli.PushConfig(ctx, bSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "cfg-1",
		Active:      true,
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: staleSchedName, Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig to broker: %v", err)
	}

	brkDone := make(chan struct{})
	go func() {
		defer close(brkDone)
		_ = brk.Run(ctx)
	}()
	defer func() {
		cancel()
		<-brkDone
	}()

	select {
	case <-sawErrChan:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for broker to hit ErrLeaseNotHeld")
	}
	time.Sleep(100 * time.Millisecond)
	collector.mu.Lock()
	evCount := len(collector.events)
	collector.mu.Unlock()
	if evCount != 0 {
		t.Fatalf("expected ZERO SSE events emitted when ingest lease rejected, got %d", evCount)
	}
}

// Scenario 6: applySingleBrok fallback persists valid host/service updates via ApplyBroksBatchFenced (never epoch=0 ApplyBrok).
func TestHAChaos_StageB_ApplySingleBrokFallbackFenced(t *testing.T) {
	st := openChaosPostgresStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	const schedName = "sched-fallback"
	now := time.Now().UTC()
	var (
		batchAttempted atomic.Bool
		singleCalls    atomic.Int32
	)
	wrapped := &interceptBatchStore{
		Store: st,
		onFencedBatch: func(ctx context.Context, sn string, se int64, ik string, ie int64, broks []domain.Brok, lastSeq int64) (bool, error) {
			if len(broks) > 1 {
				batchAttempted.Store(true)
				return true, errors.New("simulated transient multi-brok batch failure")
			}
			if len(broks) == 1 {
				if ik == "" || ie <= 0 || se != 3 {
					t.Errorf("expected single-brok fallback to pass real fencing epochs (schedEpoch=3, ingestKey!=empty, ingestEpoch>0), got se=%d ik=%q ie=%d",
						se, ik, ie)
				}
				singleCalls.Add(1)
			}
			return false, nil
		},
	}

	brk, err := broker.New(broker.Options{Name: "broker-fb", Store: wrapped, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	hostPayload, _ := json.Marshal(domain.HostStatus{
		Name: "fb-host-1", State: domain.HostDown, Output: "DOWN - fenced fallback host", IsProblem: true, UpdatedAt: now,
	})
	svcPayload, _ := json.Marshal(domain.ServiceStatus{
		HostName: "fb-host-1", Description: "HTTP", State: domain.ServiceCritical, Output: "CRITICAL - fenced fallback svc", IsProblem: true, UpdatedAt: now,
	})

	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		if after == "2" {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 2, SchedulerEpoch: 3})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
			Broks: []domain.Brok{
				{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: schedName, Payload: hostPayload},
				{Seq: 2, Type: domain.BrokServiceStatus, Timestamp: now, Source: schedName, Payload: svcPayload},
			},
			LastSeq:        2,
			SchedulerEpoch: 3,
		})
	}))
	defer schedSrv.Close()
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	sh, sp := hostPortFromURL(t, schedSrv.URL)
	arbCli, err := rpc.NewClientWithOptions(rpc.ClientOptions{Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err != nil {
		t.Fatalf("rpc arbiter client: %v", err)
	}
	if err := arbCli.PushConfig(ctx, bSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "cfg-fb",
		Active:      true,
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: schedName, Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	brkDone := make(chan struct{})
	go func() {
		defer close(brkDone)
		_ = brk.Run(ctx)
	}()
	defer func() {
		cancel()
		<-brkDone
	}()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		h, hErr := st.GetHost(ctx, "fb-host-1")
		svc, sErr := st.GetService(ctx, "fb-host-1", "HTTP")
		if hErr == nil && h != nil && sErr == nil && svc != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if !batchAttempted.Load() || singleCalls.Load() < 2 {
		t.Fatalf("expected multi-brok batch attempt and >=2 fenced single-brok calls, got batch=%v single=%d",
			batchAttempted.Load(), singleCalls.Load())
	}

	var hostEpoch, svcEpoch int64
	if err := st.Pool().QueryRow(ctx, "SELECT scheduler_epoch FROM host_states WHERE name = $1", "fb-host-1").Scan(&hostEpoch); err != nil {
		t.Fatalf("query host_states epoch: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, "SELECT scheduler_epoch FROM service_states WHERE host_name = $1 AND description = $2", "fb-host-1", "HTTP").Scan(&svcEpoch); err != nil {
		t.Fatalf("query service_states epoch: %v", err)
	}
	if hostEpoch != 3 || svcEpoch != 3 {
		t.Fatalf("expected persisted scheduler_epoch=3 via fenced applySingleBrok, got host=%d svc=%d", hostEpoch, svcEpoch)
	}
}

func TestHAChaos_StageB_SharedTokenMissingRoleRejected(t *testing.T) {
	const tok = "chaos-shared-secret"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgDir := writeChaosArbiterConfigDir(t)

	arb, err := arbiter.New(arbiter.Options{Name: "arb-1", ConfigDir: cfgDir, Token: tok, Logger: discard})
	if err != nil {
		t.Fatalf("arbiter.New: %v", err)
	}
	sched, err := scheduler.New(scheduler.Options{Name: "sched-1", Token: tok, Logger: discard})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	poll, err := poller.New(poller.Options{Name: "poll-1", Token: tok, Logger: discard})
	if err != nil {
		t.Fatalf("poller.New: %v", err)
	}
	react, err := reactionner.New(reactionner.Options{Name: "react-1", Token: tok, Logger: discard})
	if err != nil {
		t.Fatalf("reactionner.New: %v", err)
	}
	brk, err := broker.New(broker.Options{Name: "brk-1", Token: tok, Store: memory.New(), Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	recv, err := receiver.New(receiver.Options{Name: "recv-1", Token: tok, Logger: discard})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}

	checks := []struct {
		daemon  string
		handler http.Handler
		method  string
		path    string
		body    string
	}{
		{"arbiter", arb.Handler(), http.MethodGet, "/rpc/topology", ""},
		{"arbiter", arb.Handler(), http.MethodPut, "/rpc/files", `{}`},
		{"scheduler", sched.Handler(), http.MethodPost, "/rpc/config", `{}`},
		{"scheduler", sched.Handler(), http.MethodPost, "/rpc/checks/lease", `{}`},
		{"poller", poll.Handler(), http.MethodPost, "/rpc/config", `{}`},
		{"reactionner", react.Handler(), http.MethodPost, "/rpc/config", `{}`},
		{"broker", brk.Handler(), http.MethodPost, "/rpc/config", `{}`},
		{"broker", brk.Handler(), http.MethodPost, "/rpc/retention", `{}`},
		{"receiver", recv.Handler(), http.MethodPost, "/rpc/config", `{}`},
		{"receiver", recv.Handler(), http.MethodPost, "/rpc/passive", `{}`},
		{"receiver", recv.Handler(), http.MethodPost, "/rpc/command", `{}`},
	}

	for _, tc := range checks {
		var bodyReader io.Reader
		if tc.body != "" {
			bodyReader = strings.NewReader(tc.body)
		}
		req := httptest.NewRequest(tc.method, tc.path, bodyReader)
		req.Header.Set(rpc.TokenHeader, tok)
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Errorf("%s %s %s with shared token and omitted X-Shinken-Role returned %d, want 401/403",
				tc.daemon, tc.method, tc.path, rec.Code)
		}
	}
}

func TestHAChaos_StageB_LeaderEpochZeroRejectedAfterPromotion(t *testing.T) {
	const tok = "chaos-epoch-secret"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	sched, _ := scheduler.New(scheduler.Options{Name: "sched-1", Token: tok, Logger: discard})
	poll, _ := poller.New(poller.Options{Name: "poll-1", Token: tok, Logger: discard})
	react, _ := reactionner.New(reactionner.Options{Name: "react-1", Token: tok, Logger: discard})
	brk, _ := broker.New(broker.Options{Name: "brk-1", Token: tok, Store: memory.New(), Logger: discard})
	recv, _ := receiver.New(receiver.Options{Name: "recv-1", Token: tok, Logger: discard})

	arbCli, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:   tok,
		Timeout: 3 * time.Second,
		Role:    string(domain.RoleArbiter),
	})
	if err != nil {
		t.Fatalf("rpc.NewClientWithOptions: %v", err)
	}

	targets := []struct {
		name    string
		handler http.Handler
	}{
		{"scheduler", sched.Handler()},
		{"poller", poll.Handler()},
		{"reactionner", react.Handler()},
		{"broker", brk.Handler()},
		{"receiver", recv.Handler()},
	}
	for _, tc := range targets {
		srv := httptest.NewServer(tc.handler)
		if err := arbCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{
			ConfigHash:     "cfg-1",
			Active:         true,
			LeaderEpoch:    2,
			SchedulerEpoch: 1,
		}); err != nil {
			srv.Close()
			t.Fatalf("%s promote PushConfig(epoch=2) failed: %v", tc.name, err)
		}
		err := arbCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{
			ConfigHash:     "cfg-2",
			Active:         true,
			LeaderEpoch:    0,
			SchedulerEpoch: 1,
		})
		srv.Close()
		if !rpc.IsHTTPStatus(err, http.StatusConflict) {
			t.Errorf("%s accepted LeaderEpoch=0 after promotion to epoch=2 (got err=%v, want HTTP 409)", tc.name, err)
		}
	}
}

func TestHAChaos_StageB_TwoSchedulerRebalancePreservesState(t *testing.T) {
	st := memory.New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	hostNames := make([]string, 0, 12)
	for i := range 12 {
		hostNames = append(hostNames, "reb-host-"+string(rune('a'+i)))
	}
	cfgDir := writeMultiHostChaosConfig(t, hostNames)

	sched1, err := scheduler.New(scheduler.Options{Name: "sched-1", Logger: discard})
	if err != nil {
		t.Fatalf("sched1.New: %v", err)
	}
	sched2, err := scheduler.New(scheduler.Options{Name: "sched-2", Logger: discard})
	if err != nil {
		t.Fatalf("sched2.New: %v", err)
	}
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	s1Srv := httptest.NewServer(sched1.Handler())
	defer s1Srv.Close()
	s2Srv := httptest.NewServer(sched2.Handler())
	defer s2Srv.Close()
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	s1h, s1p := hostPortFromURL(t, s1Srv.URL)
	s2h, s2p := hostPortFromURL(t, s2Srv.URL)
	bh, bp := hostPortFromURL(t, bSrv.URL)

	// Start with only sched-1 active owning all 12 hosts.
	arb1, err := arbiter.New(arbiter.Options{
		Name:               "arbiter-1",
		ConfigDir:          cfgDir,
		Store:              st,
		LeaseTTL:           5 * time.Second,
		FailoverDrainDelay: 100 * time.Millisecond,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("arb1.New: %v", err)
	}

	brkDone := make(chan struct{})
	go func() {
		defer close(brkDone)
		_ = brk.Run(ctx)
	}()
	defer func() {
		cancel()
		<-brkDone
	}()

	arb1.Reconcile(ctx)
	for _, h := range hostNames {
		if err := sched1.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
			HostName: h, ExitCode: 1, Output: "DOWN - pre-rebalance",
		}); err != nil {
			t.Fatalf("set %s DOWN on sched-1: %v", h, err)
		}
		if err := sched1.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService,
			HostName: h, ServiceDesc: "HTTP", ExitCode: 2, Output: "CRITICAL - pre-rebalance",
		}); err != nil {
			t.Fatalf("set %s/HTTP CRIT on sched-1: %v", h, err)
		}
	}

	// Wait for Broker to persist all 12 hosts & services into memory.Store.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		allSynced := true
		for _, h := range hostNames {
			hs, hErr := st.GetHost(ctx, h)
			sv, sErr := st.GetService(ctx, h, "HTTP")
			if hErr != nil || hs == nil || hs.State != domain.HostDown || sErr != nil || sv == nil || sv.State != domain.ServiceCritical {
				allSynced = false
				break
			}
		}
		if allSynced {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Trigger rebalance by adding sched-2 to a new Arbiter sharing the same store (wait for lease).
	// Instead, construct arb2 with both schedulers and let it take over after releasing arb1's lease.
	if err := st.ReleaseLease(ctx, "arbiter:leader", "arbiter-1"); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}
	arb2, err := arbiter.New(arbiter.Options{
		Name:               "arbiter-2",
		ConfigDir:          cfgDir,
		Store:              st,
		LeaseTTL:           5 * time.Second,
		FailoverDrainDelay: 100 * time.Millisecond,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: s2h, Port: s2p},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("arb2.New: %v", err)
	}
	arb2.Reconcile(ctx)

	// Verify EVERY host and service retained its DOWN/CRITICAL state across both schedulers!
	seenHosts := make(map[string]domain.HostStatus)
	seenSvcs := make(map[string]domain.ServiceStatus)
	for _, s := range []*scheduler.Daemon{sched1, sched2} {
		batch := s.FetchBroks(0, 100)
		if len(batch.Broks) == 0 {
			continue
		}
		var payload domain.InitialSyncPayload
		if err := json.Unmarshal(batch.Broks[0].Payload, &payload); err != nil {
			t.Fatalf("unmarshal initial sync: %v", err)
		}
		for _, h := range payload.Hosts {
			seenHosts[h.Name] = h
		}
		for _, sv := range payload.Services {
			seenSvcs[sv.HostName+"/"+sv.Description] = sv
		}
	}
	for _, h := range hostNames {
		hs, ok := seenHosts[h]
		if !ok || hs.State != domain.HostDown || !strings.Contains(hs.Output, "pre-rebalance") {
			t.Fatalf("host %s lost state during 2-scheduler rebalance: ok=%v host=%+v", h, ok, hs)
		}
		sv, ok := seenSvcs[h+"/HTTP"]
		if !ok || sv.State != domain.ServiceCritical || !strings.Contains(sv.Output, "pre-rebalance") {
			t.Fatalf("service %s/HTTP lost state during 2-scheduler rebalance: ok=%v svc=%+v", h, ok, sv)
		}
	}
	if !sched1.Active() || !sched2.Active() {
		t.Fatalf("expected both schedulers active after rebalance, got s1=%v s2=%v", sched1.Active(), sched2.Active())
	}
}

func TestHAChaos_StageB_MultiSchedulerOutboxNoCollisionAndRetryOnRestart(t *testing.T) {
	st := memory.New()
	adapter := storeOutboxAdapter{store: st}
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	buildSlice := func(hostName string) *domain.RealmConfigSlice {
		return &domain.RealmConfigSlice{
			Realm: "All",
			TimePeriods: []domain.TimePeriod{{
				Name: "24x7",
				Weekdays: map[time.Weekday][]domain.TimeRange{
					time.Sunday: {{StartMin: 0, EndMin: 1440}}, time.Monday: {{StartMin: 0, EndMin: 1440}},
					time.Tuesday: {{StartMin: 0, EndMin: 1440}}, time.Wednesday: {{StartMin: 0, EndMin: 1440}},
					time.Thursday: {{StartMin: 0, EndMin: 1440}}, time.Friday: {{StartMin: 0, EndMin: 1440}},
					time.Saturday: {{StartMin: 0, EndMin: 1440}},
				},
			}},
			Commands: []domain.Command{
				{Name: "chk_ok", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify_ops", CommandLine: "builtin://notify_log"},
			},
			Contacts: []domain.Contact{{
				Name:                        "oncall",
				Email:                       "oncall@local",
				HostNotificationPeriod:      "24x7",
				ServiceNotificationPeriod:   "24x7",
				HostNotificationCommands:    []string{"notify_ops"},
				ServiceNotificationCommands: []string{"notify_ops"},
				HostNotificationOptions:     []string{"d", "u", "r"},
				ServiceNotificationOptions:  []string{"w", "u", "c", "r"},
				HostNotificationsEnabled:    true,
				ServiceNotificationsEnabled: true,
			}},
			Hosts: []domain.Host{{
				Name:                 hostName,
				Address:              "10.0.0.1",
				CheckCommand:         "chk_ok",
				CheckPeriod:          "24x7",
				NotificationPeriod:   "24x7",
				NotificationOptions:  []string{"d", "u", "r"},
				MaxCheckAttempts:     1,
				Contacts:             []string{"oncall"},
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
			}},
		}
	}

	s1, err := scheduler.New(scheduler.Options{Name: "sched-1", Outbox: adapter, Logger: discard})
	if err != nil {
		t.Fatalf("sched-1 New: %v", err)
	}
	s2, err := scheduler.New(scheduler.Options{Name: "sched-2", Outbox: adapter, Logger: discard})
	if err != nil {
		t.Fatalf("sched-2 New: %v", err)
	}
	if err := s1.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "ob-1", Active: true, LeaderEpoch: 1, SchedulerEpoch: 1, Slice: buildSlice("ob-host-1")}); err != nil {
		t.Fatalf("s1 ApplyConfig: %v", err)
	}
	if err := s2.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "ob-1", Active: true, LeaderEpoch: 1, SchedulerEpoch: 1, Slice: buildSlice("ob-host-2")}); err != nil {
		t.Fatalf("s2 ApplyConfig: %v", err)
	}

	// Trigger PROBLEM notifications on BOTH schedulers simultaneously.
	for _, tc := range []struct {
		s *scheduler.Daemon
		h string
	}{{s1, "ob-host-1"}, {s2, "ob-host-2"}} {
		if err := tc.s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
			HostName: tc.h, ExitCode: 1, Output: "DOWN - outbox chaos",
		}); err != nil {
			t.Fatalf("passive down %s: %v", tc.h, err)
		}
	}

	acts1 := s1.LeaseActions("react-1", 10)
	acts2 := s2.LeaseActions("react-1", 10)
	if len(acts1) != 1 || len(acts2) != 1 {
		t.Fatalf("expected 1 leased action on each scheduler, got s1=%d s2=%d", len(acts1), len(acts2))
	}
	if acts1[0].ID == acts2[0].ID || strings.HasPrefix(acts1[0].ID, "act-") || strings.HasPrefix(acts2[0].ID, "act-") {
		t.Fatalf("expected distinct non-'act-' UUID outbox IDs, got s1=%q s2=%q", acts1[0].ID, acts2[0].ID)
	}

	// Fail action on s1 so it enters retry backoff in memory.Store, then simulate restart.
	s1.SubmitActionResults([]domain.NotificationResult{{
		RequestID: acts1[0].ID, Kind: acts1[0].Kind, HostName: acts1[0].HostName,
		Success: false, Error: "smtp timeout",
	}})
	// Deliver s2's action cleanly.
	s2.SubmitActionResults([]domain.NotificationResult{{
		RequestID: acts2[0].ID, Kind: acts2[0].Kind, HostName: acts2[0].HostName,
		Success: true, Output: "sent",
	}})

	// Confirm the failed entry is pending in store and survives restart of sched-1.
	pending, err := st.LoadPendingOutboxForHosts(ctx, []string{"ob-host-1"}, 10)
	if err != nil || len(pending) != 1 {
		// Retry entry may have NextAttemptAt slightly in the future; make it due via MarkOutboxRetry.
		if err := st.MarkOutboxRetry(ctx, acts1[0].ID, "smtp timeout", time.Now().UTC().Add(-time.Second), false); err != nil {
			t.Fatalf("MarkOutboxRetry: %v (initial load err=%v len=%d)", err, err, len(pending))
		}
		pending, err = st.LoadPendingOutboxForHosts(ctx, []string{"ob-host-1"}, 10)
		if err != nil || len(pending) != 1 {
			t.Fatalf("expected 1 pending outbox retry for ob-host-1, got len=%d err=%v", len(pending), err)
		}
	}
	// Release claim so restarted sched-1 can claim it immediately.
	if err := st.MarkOutboxRetry(ctx, pending[0].ID, "smtp timeout", time.Now().UTC().Add(-time.Second), false); err != nil {
		t.Fatalf("release claim: %v", err)
	}

	s1Restarted, err := scheduler.New(scheduler.Options{Name: "sched-1", Outbox: adapter, Logger: discard})
	if err != nil {
		t.Fatalf("s1Restarted New: %v", err)
	}
	if err := s1Restarted.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "ob-1", Active: true, LeaderEpoch: 1, SchedulerEpoch: 2, Slice: buildSlice("ob-host-1")}); err != nil {
		t.Fatalf("s1Restarted ApplyConfig: %v", err)
	}

	reclaimed := s1Restarted.LeaseActions("react-1", 10)
	if len(reclaimed) != 1 || reclaimed[0].ID != pending[0].ID {
		t.Fatalf("expected restarted sched-1 to recover pending retry %q with zero orphan, got %+v", pending[0].ID, reclaimed)
	}
}

func TestHAChaos_StageB_ArbiterTwoPhaseFailoverUnderLoad(t *testing.T) {
	st := memory.New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgDir := writeChaosArbiterConfigDir(t)

	sched1, err := scheduler.New(scheduler.Options{Name: "sched-1", Logger: discard})
	if err != nil {
		t.Fatalf("sched1.New: %v", err)
	}
	sched2, err := scheduler.New(scheduler.Options{Name: "sched-2", Logger: discard})
	if err != nil {
		t.Fatalf("sched2.New: %v", err)
	}
	brk, err := broker.New(broker.Options{Name: "broker-1", Store: st, Logger: discard})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	var (
		s1FailPing atomic.Bool
		sawDrain   atomic.Bool
		sawDemote  atomic.Bool
	)
	decodePushConfig := func(r *http.Request, raw []byte) (rpc.PushConfigRequest, error) {
		var req rpc.PushConfigRequest
		var reader io.Reader = bytes.NewReader(raw)
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
			gr, err := gzip.NewReader(reader)
			if err != nil {
				return req, err
			}
			defer gr.Close()
			reader = gr
		}
		err := json.NewDecoder(reader).Decode(&req)
		return req, err
	}
	s1Inner := sched1.Handler()
	s1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/ping" && s1FailPing.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s1Inner.ServeHTTP(w, r)
	}))
	defer s1Srv.Close()
	s2Inner := sched2.Handler()
	s2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/config" {
			raw, _ := io.ReadAll(r.Body)
			if req, err := decodePushConfig(r, raw); err == nil {
				if !req.Active && req.Drain {
					sawDrain.Store(true)
				}
				if !req.Active && !req.Drain && sawDrain.Load() {
					sawDemote.Store(true)
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		s2Inner.ServeHTTP(w, r)
	}))
	defer s2Srv.Close()
	bSrv := httptest.NewServer(brk.Handler())
	defer bSrv.Close()

	s1h, s1p := hostPortFromURL(t, s1Srv.URL)
	s2h, s2p := hostPortFromURL(t, s2Srv.URL)
	bh, bp := hostPortFromURL(t, bSrv.URL)

	arb, err := arbiter.New(arbiter.Options{
		Name:               "arbiter-1",
		ConfigDir:          cfgDir,
		Store:              st,
		MaxMissed:          1,
		FailoverDrainDelay: 400 * time.Millisecond,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: s1h, Port: s1p, Spare: false},
			{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: s2h, Port: s2p, Spare: true},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp, Spare: false},
		},
		Logger: discard,
	})
	if err != nil {
		t.Fatalf("arb.New: %v", err)
	}

	brkDone := make(chan struct{})
	go func() {
		defer close(brkDone)
		_ = brk.Run(ctx)
	}()
	defer func() {
		cancel()
		<-brkDone
	}()

	arb.Reconcile(ctx)
	if !sched1.Active() || sched2.Active() {
		t.Fatalf("expected sched-1 active, sched-2 standby; got s1=%v s2=%v", sched1.Active(), sched2.Active())
	}

	// 1. Fail primary sched-1 -> Arbiter fails over to spare sched-2.
	// Note: sched-1's /rpc/ping returned 503 so Arbiter treats it as unreachable and
	// does not push Active=false to it until it recovers.
	s1FailPing.Store(true)
	arb.Reconcile(ctx)
	failoverEpoch := arb.SchedulerEpoch()
	if !sched2.Active() {
		t.Fatalf("expected sched-2 active after failover, got s1=%v s2=%v", sched1.Active(), sched2.Active())
	}

	// 2. Simulate load on healthy active sched-2 right before controlled failback to sched-1.
	for i := 0; i < 5; i++ {
		if err := sched2.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost,
			HostName: "seed-host-1", ExitCode: i % 2, Output: "load-state-final",
		}); err != nil {
			t.Fatalf("load passive %d: %v", i, err)
		}
	}

	// 3. Recover sched-1: failback hysteresis requires 2 consecutive healthy pings,
	// then Arbiter executes Phase 1 Drain -> waitDrainBarrier -> Phase 2a/2b demote on sched-2.
	s1FailPing.Store(false)
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)

	if !sawDrain.Load() || !sawDemote.Load() {
		t.Fatalf("expected Arbiter.Reconcile to execute 2-phase drain->demote on healthy sched-2, got drain=%v demote=%v",
			sawDrain.Load(), sawDemote.Load())
	}
	if !sched1.Active() || sched2.Active() {
		t.Fatalf("expected sched-1 promoted active and sched-2 demoted, got s1=%v s2=%v", sched1.Active(), sched2.Active())
	}
	if arb.SchedulerEpoch() <= failoverEpoch {
		t.Fatalf("expected SchedulerEpoch bumped above %d, got %d", failoverEpoch, arb.SchedulerEpoch())
	}

	// Verify Broker persisted the final pre-failover state cleanly.
	deadline := time.Now().Add(3 * time.Second)
	var persisted bool
	for time.Now().Before(deadline) {
		h, hErr := st.GetHost(ctx, "seed-host-1")
		if hErr == nil && h != nil && strings.Contains(h.Output, "load-state-final") {
			persisted = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !persisted {
		h, hErr := st.GetHost(ctx, "seed-host-1")
		t.Fatalf("expected final pre-failover state drained into store, got host=%+v err=%v", h, hErr)
	}
}

func TestHAChaos_StageB_ReceiverStandbyAndContactDowntimeUUID(t *testing.T) {
	const tok = "chaos-recv-tok"
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		mu   sync.Mutex
		reqs []rpc.CommandRequest
	)
	makeSched := func() *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpc.CommandRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})))
	}
	sA := makeSched()
	defer sA.Close()
	sB := makeSched()
	defer sB.Close()

	recv, err := receiver.New(receiver.Options{Name: "recv-ha", Token: tok, Logger: discard})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(recv.Handler())
	defer recvSrv.Close()

	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	ah, ap := hostPortFromURL(t, sA.URL)
	bh, bp := hostPortFromURL(t, sB.URL)

	// Standby receiver returns HTTP 503.
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "r-1",
		Active:      false,
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true, SchedulerEpoch: 1},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true, SchedulerEpoch: 1},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig standby: %v", err)
	}
	brkCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleBroker)})
	if err := brkCli.SubmitPassive(context.Background(), recvSrv.URL, rpc.PassiveCheckRequest{HostName: "h1", ExitCode: 0}); !rpc.IsHTTPStatus(err, http.StatusServiceUnavailable) {
		t.Fatalf("expected 503 from standby receiver /rpc/passive, got %v", err)
	}

	// Promote active and broadcast CmdScheduleContactDowntime -> shared UUID TargetID.
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "r-2",
		Active:      true,
		LeaderEpoch: 2,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true, SchedulerEpoch: 3},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true, SchedulerEpoch: 4},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig active: %v", err)
	}
	if err := recv.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind: domain.CmdScheduleContactDowntime, ContactName: "oncall", Author: "ops",
	}); err != nil {
		t.Fatalf("ForwardCommand contact downtime: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 2 || reqs[0].TargetID == "" || reqs[0].TargetID != reqs[1].TargetID {
		t.Fatalf("expected shared non-empty TargetID across both schedulers, got %+v", reqs)
	}
}
