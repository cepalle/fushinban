// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"bytes"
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

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

func TestArbiter_NeedsConfigBackoffAndReset(t *testing.T) {
	base := 3 * time.Second
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	sats := map[string]satState{
		"sched-1": {
			cfg:           domain.SatelliteConfig{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: "10.0.0.1", Port: 7768},
			healthy:       true,
			active:        true,
			epoch:         1,
			schedEpoch:    1,
			configHash:    "cfg-v1",
			needsConfig:   true,
			bootID:        "boot-1",
			healthyStreak: 3,
		},
	}

	// First assignment pushes immediately (epoch increments to 2) and sets streak=1, cooldown=6s (base<<1).
	assign1 := assignSchedulerEpochsAt(sats, 1, failoverTransition{}, now, base)
	sat := assign1.satellites["sched-1"]
	if assign1.updated["sched-1"] != 2 {
		t.Fatalf("expected 1st NeedsConfig tick to bump epoch to 2, got %+v", assign1.updated)
	}
	if sat.needsConfigStreak != 1 || !sat.needsConfigRetryAt.Equal(now.Add(6*time.Second)) {
		t.Fatalf("after 1st push: streak=%d retryAt=%v, want 1 and %v", sat.needsConfigStreak, sat.needsConfigRetryAt, now.Add(6*time.Second))
	}

	// Tick 2s later: Scheduler still reports NeedsConfig=true, cooldown has not expired -> no epoch bump.
	sat.needsConfig = true
	sats["sched-1"] = sat
	assign2 := assignSchedulerEpochsAt(sats, assign1.schedulerEpoch, failoverTransition{}, now.Add(2*time.Second), base)
	if len(assign2.updated) != 0 {
		t.Fatalf("expected NeedsConfig push suppressed during cooldown, got updated=%+v", assign2.updated)
	}

	// Tick at +6s: cooldown expired -> pushes again and doubles cooldown to 12s (base<<2).
	assign3 := assignSchedulerEpochsAt(sats, assign2.schedulerEpoch, failoverTransition{}, now.Add(6*time.Second), base)
	sat = assign3.satellites["sched-1"]
	if assign3.updated["sched-1"] != 3 {
		t.Fatalf("expected NeedsConfig push once cooldown elapsed, got updated=%+v", assign3.updated)
	}
	if sat.needsConfigStreak != 2 || !sat.needsConfigRetryAt.Equal(now.Add(18*time.Second)) {
		t.Fatalf("after 2nd push: streak=%d retryAt=%v, want 2 and %v", sat.needsConfigStreak, sat.needsConfigRetryAt, now.Add(18*time.Second))
	}

	// Very high streak is capped at maxNeedsConfigBackoff (60s).
	if got := needsConfigBackoff(20, base); got != maxNeedsConfigBackoff {
		t.Fatalf("needsConfigBackoff(20, 3s) = %v, want %v", got, maxNeedsConfigBackoff)
	}

	// Ping outcome reporting NeedsConfig=false resets streak and cooldown immediately.
	resOK := applySatellitePingOutcome(sat, pingOutcome{
		name: "sched-1",
		resp: rpc.PingResponse{
			Info:        domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Active: true, Healthy: true},
			BootID:      "boot-1",
			ConfigHash:  "cfg-v1",
			NeedsConfig: false,
		},
	}, 3, now.Add(20*time.Second))
	if resOK.state.needsConfigStreak != 0 || !resOK.state.needsConfigRetryAt.IsZero() {
		t.Fatalf("expected NeedsConfig=false to reset backoff, got streak=%d retryAt=%v", resOK.state.needsConfigStreak, resOK.state.needsConfigRetryAt)
	}

	// Restart (new BootID) also clears cooldown so freshly restarted Scheduler gets config immediately.
	sat.needsConfigStreak = 4
	sat.needsConfigRetryAt = now.Add(time.Minute)
	resRestart := applySatellitePingOutcome(sat, pingOutcome{
		name: "sched-1",
		resp: rpc.PingResponse{
			Info:        domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Active: false, Healthy: true},
			BootID:      "boot-2",
			NeedsConfig: true,
		},
	}, 3, now.Add(21*time.Second))
	if resRestart.state.needsConfigStreak != 0 || !resRestart.state.needsConfigRetryAt.IsZero() {
		t.Fatalf("expected restart to reset NeedsConfig backoff, got streak=%d retryAt=%v", resRestart.state.needsConfigStreak, resRestart.state.needsConfigRetryAt)
	}
}

func TestArbiter_LeaseTTLValidation(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	if _, err := New(Options{
		Name:              "arb-bad-ttl",
		ConfigDir:         dir,
		HeartbeatInterval: 3 * time.Second,
		LeaseTTL:          6 * time.Second, // < 3x HeartbeatInterval (9s)
		Logger:            logger,
	}); err == nil || !strings.Contains(err.Error(), "at least 3x heartbeat_interval") {
		t.Fatalf("expected LeaseTTL validation error, got %v", err)
	}

	if _, err := New(Options{
		Name:              "arb-ok-ttl",
		ConfigDir:         dir,
		HeartbeatInterval: 3 * time.Second,
		LeaseTTL:          9 * time.Second,
		Logger:            logger,
	}); err != nil {
		t.Fatalf("expected LeaseTTL == 3*HeartbeatInterval to succeed, got %v", err)
	}
}

type slowLeaseCanonicalStore struct {
	*haMemoryStore
	putDelay    time.Duration
	listDelay   time.Duration
	renewCalls  atomic.Int32
	stealOnPut  bool
	stealOnList bool
	stealOnce   sync.Once
}

func (s *slowLeaseCanonicalStore) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	s.renewCalls.Add(1)
	return s.haMemoryStore.AcquireOrRenewLease(ctx, key, holder, ttl)
}

func (s *slowLeaseCanonicalStore) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, expectedEpoch int64) (*store.CanonicalConfigFile, error) {
	if s.stealOnPut {
		s.stealOnce.Do(func() {
			s.haMu.Lock()
			s.lastEpoch[arbiterLeaderLeaseKey]++
			s.leases[arbiterLeaderLeaseKey] = store.Lease{
				Key:       arbiterLeaderLeaseKey,
				Holder:    "other-arbiter",
				Epoch:     s.lastEpoch[arbiterLeaderLeaseKey],
				ExpiresAt: time.Now().UTC().Add(30 * time.Second),
			}
			s.haMu.Unlock()
		})
	}
	if s.putDelay > 0 {
		select {
		case <-time.After(s.putDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.haMemoryStore.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, leaseKey, expectedEpoch)
}

func (s *slowLeaseCanonicalStore) ListCanonicalConfigFiles(ctx context.Context) ([]store.CanonicalConfigFile, error) {
	if s.stealOnList {
		s.stealOnce.Do(func() {
			s.haMu.Lock()
			s.lastEpoch[arbiterLeaderLeaseKey]++
			s.leases[arbiterLeaderLeaseKey] = store.Lease{
				Key:       arbiterLeaderLeaseKey,
				Holder:    "other-arbiter",
				Epoch:     s.lastEpoch[arbiterLeaderLeaseKey],
				ExpiresAt: time.Now().UTC().Add(30 * time.Second),
			}
			s.haMu.Unlock()
		})
	}
	if s.listDelay > 0 {
		select {
		case <-time.After(s.listDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.haMemoryStore.ListCanonicalConfigFiles(ctx)
}

func TestArbiter_LeaseRenewerKeepsLeaseAliveDuringSlowConfigCommitAndReload(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	st := &slowLeaseCanonicalStore{
		haMemoryStore: newHAMemoryStore(),
		putDelay:      240 * time.Millisecond,
		listDelay:     240 * time.Millisecond,
	}

	d, err := New(Options{
		Name:              "arb-renew-mut",
		ConfigDir:         dir,
		Store:             st,
		HeartbeatInterval: 30 * time.Millisecond,
		LeaseTTL:          100 * time.Millisecond, // putDelay & listDelay are > 2x LeaseTTL
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Acquire initial leader lease so SaveConfigFile and Reload run as leader.
	lease, ok, err := st.AcquireOrRenewLease(context.Background(), arbiterLeaderLeaseKey, d.leaseHolder(), d.opts.LeaseTTL)
	if err != nil || !ok {
		t.Fatalf("acquire initial lease: ok=%v err=%v", ok, err)
	}
	d.mu.Lock()
	d.setActiveLocked(true)
	d.heldLease.Store(true)
	d.leaderEpoch.Store(lease.Epoch)
	d.mu.Unlock()

	// 1. Slow SaveConfigFile (> 2x LeaseTTL): startLeaseRenewer must keep renewing lease so save succeeds.
	beforePut := st.renewCalls.Load()
	saveResp, err := d.SaveConfigFile(context.Background(), rpc.SaveConfigFileRequest{
		Path:    "extra.cfg",
		Content: "define host {\n\thost_name extra-1\n\taddress 10.0.0.99\n\tcheck_command check_ok\n}\n",
		Author:  "ops",
	})
	if err != nil || !saveResp.OK {
		t.Fatalf("slow SaveConfigFile failed despite lease renewer: resp=%+v err=%v", saveResp, err)
	}
	if renewals := st.renewCalls.Load() - beforePut; renewals < 2 {
		t.Fatalf("expected >= 2 background lease renewals during slow SaveConfigFile, got %d", renewals)
	}

	// 2. Slow Reload (> 2x LeaseTTL): startLeaseRenewer must keep renewing lease so reload succeeds.
	beforeReload := st.renewCalls.Load()
	reloadResp, err := d.Reload(context.Background())
	if err != nil || !reloadResp.OK {
		t.Fatalf("slow Reload failed despite lease renewer: resp=%+v err=%v", reloadResp, err)
	}
	if renewals := st.renewCalls.Load() - beforeReload; renewals < 2 {
		t.Fatalf("expected >= 2 background lease renewals during slow Reload, got %d", renewals)
	}

	// 3. Lease stolen mid-SaveConfigFile -> must abort and NOT report success.
	st.stealOnPut = true
	st.putDelay = 160 * time.Millisecond
	if _, err := d.SaveConfigFile(context.Background(), rpc.SaveConfigFileRequest{
		Path:    "stolen.cfg",
		Content: "define host {\n\thost_name stolen-1\n\taddress 10.0.0.100\n\tcheck_command check_ok\n}\n",
		Author:  "ops",
	}); err == nil {
		t.Fatal("expected SaveConfigFile to abort when arbiter:leader lease is stolen mid-operation")
	}
}

func TestArbiter_HandleSatelliteCheckin_Hardening(t *testing.T) {
	dir := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name check_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 10.0.0.1
	check_command check_ok
}
define scheduler {
	scheduler_name sched-passive
	address 10.0.0.10
	port 7768
	realm All
	passive 1
}
define poller {
	poller_name poller-active
	address 10.0.0.11
	port 7771
	realm All
	passive 0
}
define poller {
	poller_name poller-dmz
	address 10.0.0.12
	port 7771
	realm All
	passive 1
	spare 0
}
`
	if err := os.WriteFile(filepath.Join(dir, "cluster.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d, err := New(Options{
		Name:      "arb-checkin",
		ConfigDir: dir,
		Clock:     clock.NewFake(now),
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	postCheckin := func(req rpc.SatelliteCheckinRequest) *httptest.ResponseRecorder {
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/rpc/satellite/checkin", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		d.handleSatelliteCheckin(rec, r)
		return rec
	}

	// 1. Reject non-passive satellite with 403.
	rec := postCheckin(rpc.SatelliteCheckinRequest{
		Info: domain.DaemonInfo{Name: "poller-active", Role: domain.RolePoller, Healthy: true},
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-passive satellite: got HTTP %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// 2. Reject passive non-(poller|reactionner) role (scheduler) with 403.
	rec = postCheckin(rpc.SatelliteCheckinRequest{
		Info: domain.DaemonInfo{Name: "sched-passive", Role: domain.RoleScheduler, Healthy: true},
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("passive scheduler: got HTTP %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// 3. Reject empty or mismatched Info.Role with 400.
	rec = postCheckin(rpc.SatelliteCheckinRequest{
		Info: domain.DaemonInfo{Name: "poller-dmz", Role: "", Healthy: true},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty role: got HTTP %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	rec = postCheckin(rpc.SatelliteCheckinRequest{
		Info: domain.DaemonInfo{Name: "poller-dmz", Role: domain.RoleReactionner, Healthy: true},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched role: got HTTP %d, want 400 (%s)", rec.Code, rec.Body.String())
	}

	// 4. Hysteresis + authoritative sat.cfg preservation:
	// Simulate primary recovering from unhealthy/inactive state (healthyStreak=0, active=false).
	d.mu.Lock()
	dmz := d.satellites["poller-dmz"]
	dmz.healthy = false
	dmz.active = false
	dmz.healthyStreak = 0
	d.mu.Unlock()

	// 1st check-in with spoofed Realm/Address/Port/Spare must NOT activate yet (primaryFailbackHysteresis=2)
	// and must preserve authoritative sat.cfg fields!
	rec1 := postCheckin(rpc.SatelliteCheckinRequest{
		Info: domain.DaemonInfo{
			Name:    "poller-dmz",
			Role:    domain.RolePoller,
			Realm:   "SPOOFED-REALM",
			Address: "192.0.2.99",
			Port:    9999,
			Spare:   true,
			Healthy: true,
		},
	})
	if rec1.Code != http.StatusOK {
		t.Fatalf("1st check-in: got HTTP %d: %s", rec1.Code, rec1.Body.String())
	}
	var resp1 rpc.SatelliteCheckinResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Active || resp1.Config == nil || resp1.Config.Active {
		t.Fatalf("expected 1st check-in after failover to respect primaryFailbackHysteresis (Active=false), got %+v", resp1)
	}

	d.mu.Lock()
	infoAfter1 := dmz.info
	d.mu.Unlock()
	if infoAfter1.Realm != "All" || infoAfter1.Address != "10.0.0.12" || infoAfter1.Port != 7771 || infoAfter1.Spare {
		t.Fatalf("spoofed req.Info overwrote authoritative sat.cfg fields: %+v", infoAfter1)
	}

	// 2nd check-in reaches primaryFailbackHysteresis (2) -> flips Active=true!
	rec2 := postCheckin(rpc.SatelliteCheckinRequest{
		Info: domain.DaemonInfo{
			Name:    "poller-dmz",
			Role:    domain.RolePoller,
			Healthy: true,
		},
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("2nd check-in: got HTTP %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 rpc.SatelliteCheckinResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if !resp2.Active || resp2.Config == nil || !resp2.Config.Active {
		t.Fatalf("expected 2nd check-in to pass hysteresis and activate (Active=true), got %+v", resp2)
	}
}

type batchCountingCanonicalStore struct {
	*haMemoryStore
	batchCalls atomic.Int32
	putCalls   atomic.Int32
	failBatch  error
}

func (s *batchCountingCanonicalStore) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaseEpoch int64) (*store.CanonicalConfigFile, error) {
	s.putCalls.Add(1)
	return s.haMemoryStore.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, leaseKey, leaseEpoch)
}

func (s *batchCountingCanonicalStore) ApplyCanonicalConfigBatchFenced(ctx context.Context, leaseKey string, leaseEpoch int64, puts []domain.ConfigFileEntry, deletes []string) error {
	s.batchCalls.Add(1)
	if s.failBatch != nil {
		return s.failBatch
	}
	for _, p := range puts {
		if _, err := s.haMemoryStore.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
			Path:      p.Path,
			Content:   p.Content,
			SHA256:    p.SHA256,
			UpdatedAt: p.UpdatedAt,
		}, "", leaseKey, leaseEpoch); err != nil {
			return err
		}
	}
	for _, del := range deletes {
		if err := s.DeleteCanonicalConfigFileFenced(ctx, del, "", leaseKey, leaseEpoch); err != nil {
			return err
		}
	}
	return nil
}

func TestArbiter_SaveConfigFiles_UsesAtomicBatchStore(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	st := &batchCountingCanonicalStore{haMemoryStore: newHAMemoryStore()}

	d, err := New(Options{
		Name:              "arb-batch",
		ConfigDir:         dir,
		Store:             st,
		HeartbeatInterval: 30 * time.Millisecond,
		LeaseTTL:          300 * time.Millisecond,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	lease, ok, err := st.AcquireOrRenewLease(context.Background(), arbiterLeaderLeaseKey, d.leaseHolder(), d.opts.LeaseTTL)
	if err != nil || !ok {
		t.Fatalf("acquire lease: ok=%v err=%v", ok, err)
	}
	d.mu.Lock()
	d.setActiveLocked(true)
	d.heldLease.Store(true)
	d.leaderEpoch.Store(lease.Epoch)
	d.mu.Unlock()

	resp, err := d.SaveConfigFiles(context.Background(), rpc.SaveConfigFilesRequest{
		Author: "ops",
		Changes: []rpc.ConfigFileChange{
			{Path: "hosts-a.cfg", Content: "define host {\n\thost_name batch-a\n\taddress 10.0.0.10\n\tcheck_command check_ok\n}\n"},
			{Path: "hosts-b.cfg", Content: "define host {\n\thost_name batch-b\n\taddress 10.0.0.11\n\tcheck_command check_ok\n}\n"},
		},
	})
	if err != nil || len(resp.Files) != 2 {
		t.Fatalf("SaveConfigFiles failed: resp=%+v err=%v", resp, err)
	}
	if got := st.batchCalls.Load(); got != 1 {
		t.Fatalf("expected multi-file SaveConfigFiles to invoke ApplyCanonicalConfigBatchFenced once, got %d", got)
	}
	if got := st.putCalls.Load(); got != 0 {
		t.Fatalf("expected zero per-file PutCanonicalConfigFileFenced calls on multi-file batch, got %d", got)
	}

	// Lease loss error from batch store must fail closed and step down leader.
	st.failBatch = store.ErrLeaseNotHeld
	if _, err := d.SaveConfigFiles(context.Background(), rpc.SaveConfigFilesRequest{
		Author: "ops",
		Changes: []rpc.ConfigFileChange{
			{Path: "hosts-c.cfg", Content: "define host {\n\thost_name batch-c\n\taddress 10.0.0.12\n\tcheck_command check_ok\n}\n"},
			{Path: "hosts-d.cfg", Content: "define host {\n\thost_name batch-d\n\taddress 10.0.0.13\n\tcheck_command check_ok\n}\n"},
		},
	}); err == nil {
		t.Fatal("expected error when ApplyCanonicalConfigBatchFenced returns ErrLeaseNotHeld")
	}
	if d.Active() {
		t.Fatal("expected arbiter to step down after ErrLeaseNotHeld during atomic batch write")
	}
}

func TestArbiter_SameNameInstancesDoNotShareLeaseEpoch(t *testing.T) {
	st := newHAMemoryStore()
	dir1 := writeMinimalCfgDir(t)
	dir2 := writeMinimalCfgDir(t)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	arb1, err := New(Options{
		Name:              "arbiter-same",
		ConfigDir:         dir1,
		Store:             st,
		HeartbeatInterval: 30 * time.Millisecond,
		LeaseTTL:          200 * time.Millisecond,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("New arb1: %v", err)
	}
	arb2, err := New(Options{
		Name:              "arbiter-same",
		ConfigDir:         dir2,
		Store:             st,
		HeartbeatInterval: 30 * time.Millisecond,
		LeaseTTL:          200 * time.Millisecond,
		Logger:            discard,
	})
	if err != nil {
		t.Fatalf("New arb2: %v", err)
	}
	if arb1.instanceID == "" || arb2.instanceID == "" || arb1.instanceID == arb2.instanceID {
		t.Fatalf("expected distinct non-empty instanceIDs, got %q and %q", arb1.instanceID, arb2.instanceID)
	}

	ctx := context.Background()
	arb1.Reconcile(ctx)
	if !arb1.Active() || arb1.LeaderEpoch() != 1 {
		t.Fatalf("expected arb1 active at epoch 1, got active=%v epoch=%d", arb1.Active(), arb1.LeaderEpoch())
	}

	// Second process with identical --name MUST NOT renew arb1's lease or share epoch 1.
	arb2.Reconcile(ctx)
	if arb2.Active() {
		t.Fatalf("expected arb2 with same --name NOT to acquire/renew arb1's active lease (epoch=%d)", arb2.LeaderEpoch())
	}

	// After arb1 releases the lease, arb2 acquires it under a strictly higher epoch (2).
	arb1.releaseLeaderLease(ctx)
	arb2.Reconcile(ctx)
	if !arb2.Active() || arb2.LeaderEpoch() <= arb1.LeaderEpoch() {
		t.Fatalf("expected arb2 active at epoch > %d after release, got active=%v epoch=%d",
			arb1.LeaderEpoch(), arb2.Active(), arb2.LeaderEpoch())
	}
}

func TestArbiter_ProtectNagiosCfgAndBulkGetFiles(t *testing.T) {
	dir := t.TempDir()
	nagiosContent := "cfg_file=objects.cfg\n"
	objContent := `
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
	command_name check_ok
	command_line builtin://check_dummy -s 0
}
define host {
	host_name h1
	address 127.0.0.1
	check_command check_ok
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(dir, "nagios.cfg"), []byte(nagiosContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "objects.cfg"), []byte(objContent), 0o600); err != nil {
		t.Fatal(err)
	}

	arb, err := New(Options{
		Name:      "arb-nagios",
		ConfigDir: dir,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. DeleteConfigFileWithRequest must reject nagios.cfg deletion.
	if _, err := arb.DeleteConfigFileWithRequest(context.Background(), rpc.DeleteConfigFileRequest{Path: "nagios.cfg"}); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected errInvalidConfigPath deleting nagios.cfg, got %v", err)
	}

	// 2. SaveConfigFiles batch must reject nagios.cfg deletion.
	if _, err := arb.SaveConfigFiles(context.Background(), rpc.SaveConfigFilesRequest{
		Changes: []rpc.ConfigFileChange{{Path: "nagios.cfg", Delete: true}},
	}); !errors.Is(err, errInvalidConfigPath) {
		t.Fatalf("expected errInvalidConfigPath batch-deleting nagios.cfg, got %v", err)
	}

	// 3. GET /rpc/files without include_content omits Content; with include_content=true returns full contents.
	reqMeta := httptest.NewRequest(http.MethodGet, "/rpc/files", nil)
	reqMeta.RemoteAddr = "127.0.0.1:1234"
	recMeta := httptest.NewRecorder()
	arb.Handler().ServeHTTP(recMeta, reqMeta)
	if recMeta.Code != http.StatusOK {
		t.Fatalf("GET /rpc/files: status=%d body=%s", recMeta.Code, recMeta.Body.String())
	}
	var metaResp rpc.ConfigFilesResponse
	if err := json.Unmarshal(recMeta.Body.Bytes(), &metaResp); err != nil {
		t.Fatal(err)
	}
	if len(metaResp.Files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(metaResp.Files))
	}
	for _, f := range metaResp.Files {
		if f.Content != "" {
			t.Fatalf("expected empty content without include_content, got %q for %s", f.Content, f.Path)
		}
	}

	reqBulk := httptest.NewRequest(http.MethodGet, "/rpc/files?include_content=true", nil)
	reqBulk.RemoteAddr = "127.0.0.1:1234"
	recBulk := httptest.NewRecorder()
	arb.Handler().ServeHTTP(recBulk, reqBulk)
	if recBulk.Code != http.StatusOK {
		t.Fatalf("GET /rpc/files?include_content=true: status=%d body=%s", recBulk.Code, recBulk.Body.String())
	}
	var bulkResp rpc.ConfigFilesResponse
	if err := json.Unmarshal(recBulk.Body.Bytes(), &bulkResp); err != nil {
		t.Fatal(err)
	}
	if len(bulkResp.Files) != 2 {
		t.Fatalf("expected 2 files with content, got %d", len(bulkResp.Files))
	}
	byPath := map[string]string{}
	for _, f := range bulkResp.Files {
		byPath[f.Path] = f.Content
	}
	if byPath["nagios.cfg"] != nagiosContent || !strings.Contains(byPath["objects.cfg"], "host_name h1") {
		t.Fatalf("unexpected bulk contents: %+v", byPath)
	}
}
