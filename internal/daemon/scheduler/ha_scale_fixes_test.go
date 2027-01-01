// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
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
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

func schedHostPortOf(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func TestHydration_NotClampedTo4Seconds(t *testing.T) {
	t.Parallel()
	if defaultHydrationTimeout < 30*time.Second {
		t.Fatalf("expected defaultHydrationTimeout >= 30s, got %v", defaultHydrationTimeout)
	}

	// Prove that BOTH single-broker and multi-broker hedged hydration succeed when a broker
	// takes > 4s (the old hardcoded perBrokerHydrationTimeout clamp) under a larger HydrationTimeout.
	const (
		slowDelay        = 4200 * time.Millisecond
		hydrationTimeout = 7 * time.Second
	)

	makeSlowBroker := func(t *testing.T) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(slowDelay):
			case <-r.Context().Done():
				return
			}
			rpc.WriteJSON(w, http.StatusOK, domain.RetentionSnapshot{
				Hosts: []domain.HostStatus{{Name: "h1", State: domain.HostUp}},
			})
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("single_broker_exceeds_4s", func(t *testing.T) {
		t.Parallel()
		b1 := makeSlowBroker(t)
		d, err := New(Options{
			Name:             "sched-hyd-single",
			HydrationTimeout: hydrationTimeout,
			Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()

		snap, err := d.fetchRetentionFromBrokers(context.Background(), rpc.PushConfigRequest{
			ConfigHash:     "c1",
			LeaderEpoch:    1,
			SchedulerEpoch: 1,
			Slice:          &domain.RealmConfigSlice{Hosts: []domain.Host{{Name: "h1"}}},
			Peers:          rpc.PeerDirectory{BrokerURL: b1.URL},
		}, true, []string{"h1"})
		if err != nil || snap == nil || len(snap.Hosts) != 1 || snap.Hosts[0].Name != "h1" {
			t.Fatalf("single-broker >4s hydration failed (old 4s clamp regression?): snap=%+v err=%v", snap, err)
		}
	})

	t.Run("hedged_brokers_primary_exceeds_4s_when_secondary_fails", func(t *testing.T) {
		t.Parallel()
		b1 := makeSlowBroker(t)
		var b2Hits atomic.Int32
		b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b2Hits.Add(1)
			rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "broker2 down"})
		}))
		defer b2.Close()

		b1Host, b1Port := schedHostPortOf(t, b1)
		b2Host, b2Port := schedHostPortOf(t, b2)

		d, err := New(Options{
			Name:             "sched-hyd-hedged",
			HydrationTimeout: hydrationTimeout,
			Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()

		snap, err := d.fetchRetentionFromBrokers(context.Background(), rpc.PushConfigRequest{
			ConfigHash:     "c1",
			LeaderEpoch:    1,
			SchedulerEpoch: 1,
			Slice:          &domain.RealmConfigSlice{Hosts: []domain.Host{{Name: "h1"}}},
			Peers: rpc.PeerDirectory{
				BrokerURL: b1.URL,
				Brokers: []rpc.PeerEndpoint{
					{Name: "b1", Role: domain.RoleBroker, Address: b1Host, Port: b1Port, Active: true},
					{Name: "b2", Role: domain.RoleBroker, Address: b2Host, Port: b2Port, Active: true},
				},
			},
		}, true, []string{"h1"})
		if err != nil || snap == nil || len(snap.Hosts) != 1 || snap.Hosts[0].Name != "h1" {
			t.Fatalf("hedged >4s hydration failed (old 4s clamp regression?): snap=%+v err=%v", snap, err)
		}
		if b2Hits.Load() == 0 {
			t.Fatal("expected hedge timer at 250ms to probe secondary broker while primary was slow")
		}
	})
}

func TestAlertRegister_OverflowReplaysJournalBeforeClearJournal(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	flaky := newFlakyRegister()
	stateDir := t.TempDir()

	j, left, err := openAlertJournal(stateDir, "sched-overflow")
	if err != nil || len(left) != 0 {
		t.Fatalf("openAlertJournal: err=%v left=%d", err, len(left))
	}
	defer j.close()

	reg := newAlertRegister(flaky, "sched-overflow/boot1", clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg.journal = j
	reg.maxOps = 4 // force compaction overflow well before 10 alerts finish

	// Acquire host ownership in DB while DB is healthy.
	to, err := flaky.TakeOverAlerts(context.Background(), domain.AlertOwner{
		ID:             "sched-overflow/boot1",
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
	}, map[string]int64{"h1": 0})
	if err != nil {
		t.Fatal(err)
	}
	hostTerm := to.Terms["h1"]

	// Cut DB so all alerts must be journaled on disk and buffered in r.ops.
	flaky.down()

	const totalAlerts = 10
	for i := range totalAlerts {
		id := fmt.Sprintf("ovf-%02d", i)
		entry := domain.OutboxEntry{
			ID:             id,
			IdempotencyKey: id,
			SchedulerName:  "sched-overflow",
			HostTerm:       hostTerm,
			Attempts:       1,
			MaxAttempts:    3,
			CreatedAt:      now.Add(time.Duration(i) * time.Second),
			Request: domain.NotificationRequest{
				ID:          id,
				HostName:    "h1",
				ContactName: "alice",
				CommandLine: "builtin://notify_log",
			},
		}
		if _, err := reg.claim(context.Background(), []domain.OutboxEntry{entry}, true); err != nil {
			t.Fatalf("claim %s during outage: %v", id, err)
		}
		reg.record([]registerOp{{kind: opDelivered, id: id, attempt: 1}})
	}

	if !reg.journalOverflow.Load() {
		t.Fatal("expected journalOverflow=true after compactOpsLocked dropped journaled terminal ops")
	}
	infoBefore, err := os.Stat(j.path)
	if err != nil || infoBefore.Size() == 0 {
		t.Fatalf("expected non-empty journal before recovery, size=%d err=%v", infoBefore.Size(), err)
	}

	// Simulate partial DB failure during replay (mark fails): journal MUST NOT be truncated!
	flaky.set(func(op string) (bool, bool) {
		return op == "mark", false
	})
	clk.Advance(registerRetryDelay + time.Second)
	reg.flush(context.Background())

	infoMid, err := os.Stat(j.path)
	if err != nil || infoMid.Size() == 0 {
		t.Fatalf("journal was truncated despite failed replay! size=%d err=%v", infoMid.Size(), err)
	}
	if !reg.journalOverflow.Load() {
		t.Fatal("expected journalOverflow to remain true when replay failed midway")
	}

	// Restore DB completely, advance past registerRetryDelay, and flush:
	// all 10 alerts must be replayed as Delivered BEFORE clearJournal!
	flaky.up()
	clk.Advance(registerRetryDelay + time.Second)
	reg.flush(context.Background())

	if reg.journalOverflow.Load() {
		t.Fatal("expected journalOverflow=false after clean journal replay")
	}
	infoAfter, err := os.Stat(j.path)
	if err != nil || infoAfter.Size() != 0 {
		t.Fatalf("expected journal truncated after successful full replay, size=%d err=%v", infoAfter.Size(), err)
	}

	statuses := flaky.statuses("h1")
	if statuses[domain.OutboxDelivered] != totalAlerts {
		t.Fatalf("expected all %d overflowed alerts replayed as OutboxDelivered in DB, got %v", totalAlerts, statuses)
	}
}

func TestAlertRegister_LiveOpDispatchedPreservesHostTerm(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	flaky := newFlakyRegister()

	// Scheduler 1 acquires h1 at term 1.
	to1, err := flaky.TakeOverAlerts(context.Background(), domain.AlertOwner{
		ID: "sched-1/b1", LeaderEpoch: 1, SchedulerEpoch: 1,
	}, map[string]int64{"h1": 0})
	if err != nil {
		t.Fatal(err)
	}
	// Scheduler 2 takes over h1 at term 2.
	if _, err := flaky.TakeOverAlerts(context.Background(), domain.AlertOwner{
		ID: "sched-2/b1", LeaderEpoch: 1, SchedulerEpoch: 2,
	}, map[string]int64{"h1": 0}); err != nil {
		t.Fatal(err)
	}

	reg1 := newAlertRegister(flaky, "sched-1/b1", clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	err = reg1.write(context.Background(), registerOp{
		kind: opDispatched,
		id:   "stale-term-alert",
		entry: &domain.OutboxEntry{
			ID:             "stale-term-alert",
			IdempotencyKey: "stale-term-alert",
			SchedulerName:  "sched-1",
			HostTerm:       to1.Terms["h1"], // stale term 1
			Attempts:       1,
			MaxAttempts:    3,
			Request: domain.NotificationRequest{
				ID:          "stale-term-alert",
				HostName:    "h1",
				CommandLine: "builtin://notify_log",
			},
		},
	})
	if !errors.Is(err, store.ErrNotOwner) {
		t.Fatalf("expected live opDispatched with stale HostTerm to fail with store.ErrNotOwner, got %v", err)
	}
}

func TestBroks_LaggingBrokerPagingDoesNotResetHealthyBroker(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d, _ := newLoadedScheduler(t, now, oneOfEach(domain.GlobalSettings{}), nil)

	// Emit 40 broks.
	var lastSeq uint64
	for i := range 40 {
		lastSeq = d.emitDirectBrok(domain.BrokHostStatus, now.Add(time.Duration(i)*time.Second), map[string]int{"i": i})
	}

	// Healthy broker catches up to lastSeq - 5.
	healthyCursor := lastSeq - 5
	hBatch0 := d.FetchBroks(healthyCursor, 10)
	if hBatch0.Reset || len(hBatch0.Broks) != 5 {
		t.Fatalf("healthy broker baseline: reset=%v len=%d", hBatch0.Reset, len(hBatch0.Broks))
	}
	healthyCursor = hBatch0.Broks[len(hBatch0.Broks)-1].Seq

	// Emit 3 more incremental broks for the healthy broker.
	for i := range 3 {
		d.emitDirectBrok(domain.BrokHostStatus, now.Add(time.Minute+time.Duration(i)*time.Second), map[string]int{"extra": i})
	}

	// Lagging broker starts from after=0 with a tiny limit (triggers initial sync + paged resync).
	// Previously, appendOnlyLocked mutated shared d.syncResetSeq, which forced healthy brokers to reset!
	lagPage1 := d.FetchBroks(0, 2)
	if !lagPage1.Reset {
		t.Fatal("expected lagging broker at after=0 to receive Reset=true")
	}

	// Healthy broker fetching from healthyCursor MUST still get incremental broks (Reset == false)!
	hBatch1 := d.FetchBroks(healthyCursor, 10)
	if hBatch1.Reset {
		t.Fatalf("lagging broker paging forced healthy broker into full BrokInitialSync reset! batch=%+v", hBatch1)
	}
	if len(hBatch1.Broks) != 3 {
		t.Fatalf("expected healthy broker to receive 3 incremental broks, got %d", len(hBatch1.Broks))
	}
}

func TestHandleFetchBroks_StreamsInitialSyncAndLegacyFallback(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d, _ := newLoadedScheduler(t, now, oneOfEach(domain.GlobalSettings{}), nil)

	for _, tc := range []struct {
		name    string
		url     string
		capsHdr string
	}{
		{"modern_sidecar", "/rpc/broks?after=0&limit=100", rpc.CapabilityOutputSidecar},
		{"legacy_no_sidecar", "/rpc/broks?after=0&limit=100", ""},
		{"cold_start", "/rpc/broks?after=0&limit=100&cold_start=1", rpc.CapabilityOutputSidecar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			if tc.capsHdr != "" {
				req.Header.Set(rpc.CapabilitiesHeader, tc.capsHdr)
			}
			rec := httptest.NewRecorder()
			d.handleFetchBroks(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
			}
			var batch rpc.BrokBatchResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil {
				t.Fatalf("unmarshal streamed BrokBatchResponse: %v", err)
			}
			if !batch.Reset || len(batch.Broks) == 0 || batch.Broks[0].Type != domain.BrokInitialSync {
				t.Fatalf("expected streamed BrokInitialSync batch, got reset=%v len=%d", batch.Reset, len(batch.Broks))
			}
			var snap domain.InitialSyncPayload
			if err := json.Unmarshal(batch.Broks[0].Payload, &snap); err != nil {
				t.Fatalf("unmarshal BrokInitialSync payload: %v", err)
			}
			if len(snap.Hosts) == 0 {
				t.Fatal("expected hosts in streamed BrokInitialSync payload")
			}
		})
	}
}

func TestDowntimes_RefreshSkipsRebuildWhenUnchanged(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d, clk := newLoadedScheduler(t, now, oneOfEach(domain.GlobalSettings{}), nil)
	end := now.Add(time.Hour)
	mustExecute(t, d, domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "h",
		Author: "ops", Comment: "maint", StartTime: &now, EndTime: &end,
	})

	d.mu.Lock()
	fx := effects{now: now}
	d.refreshDowntimesLocked(&fx, false)
	if d.downtimeDepth[hostH] != 1 {
		d.mu.Unlock()
		t.Fatalf("expected downtimeDepth=1, got %d", d.downtimeDepth[hostH])
	}
	if d.downtimesDirty {
		d.mu.Unlock()
		t.Fatal("expected downtimesDirty=false after refresh")
	}
	// Advance 10 minutes (still inside downtime): zero changes, zero map rebuilds.
	clk.Advance(10 * time.Minute)
	allocs := testing.AllocsPerRun(50, func() {
		tickFx := effects{now: clk.Now()}
		d.refreshDowntimesLocked(&tickFx, false)
	})
	d.mu.Unlock()
	if allocs != 0 {
		t.Fatalf("expected 0 allocs on unchanged refreshDowntimesLocked tick, got %v", allocs)
	}

	// Advance past EndTime: downtime ends and depth drops to 0.
	clk.Advance(55 * time.Minute)
	d.mu.Lock()
	endFx := effects{now: clk.Now()}
	d.refreshDowntimesLocked(&endFx, false)
	depthAfter := d.downtimeDepth[hostH]
	d.mu.Unlock()
	if depthAfter != 0 {
		t.Fatalf("expected downtimeDepth=0 after EndTime, got %d", depthAfter)
	}
}

func TestFreshness_UsesLeasedMapZeroAllocs(t *testing.T) {
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	in := freshnessEvalInput{
		now:         base.Add(5 * time.Minute),
		activatedAt: base,
		freshHosts:  []string{"h-leased", "h-stale"},
		hostCfg: map[string]domain.Host{
			"h-leased": {Name: "h-leased", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
			"h-stale":  {Name: "h-stale", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
		},
		hosts: map[string]*domain.HostStatus{
			"h-leased": {Name: "h-leased"},
			"h-stale":  {Name: "h-stale"},
		},
		leased: map[checkKey]int{
			hostCheckKey("h-leased"): 1,
		},
	}

	got := evaluateFreshnessCandidates(&in)
	if len(got) != 1 || got[0].key != hostCheckKey("h-stale") {
		t.Fatalf("expected only h-stale returned when h-leased is in leased map, got %+v", got)
	}

	// When all stale hosts are leased, evaluation must allocate 0 bytes.
	in.leased[hostCheckKey("h-stale")] = 1
	allocs := testing.AllocsPerRun(100, func() {
		if c := evaluateFreshnessCandidates(&in); len(c) != 0 {
			t.Fatalf("expected 0 candidates, got %+v", c)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs with leased map, got %v", allocs)
	}
}

func TestExpireAcksLocked_ManyAcks(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d, _ := newLoadedScheduler(t, now, oneOfEach(domain.GlobalSettings{}), nil)

	d.mu.Lock()
	const total = 400
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	for i := range total {
		id := fmt.Sprintf("ack-%03d", i)
		hName := fmt.Sprintf("h-%03d", i)
		exp := &future
		if i%2 == 0 {
			exp = &past
		}
		ack := domain.Acknowledgement{
			ID:         id,
			ObjectType: domain.ObjectHost,
			HostName:   hName,
			Author:     "ops",
			ExpiresAt:  exp,
		}
		d.acks[id] = ack
		d.acksByObj[hostCheckKey(hName)] = map[string]struct{}{id: {}}
	}
	fx := effects{now: now}
	d.expireAcksLocked(&fx)
	remAcks := len(d.acks)
	remByObj := len(d.acksByObj)
	d.mu.Unlock()

	if remAcks != total/2 || remByObj != total/2 {
		t.Fatalf("expected %d remaining acks & index entries, got acks=%d byObj=%d", total/2, remAcks, remByObj)
	}
}

func TestIncrementalSuppressedNodes_RootCausePromotion(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	slice := &domain.RealmConfigSlice{
		Realm:       "All",
		TimePeriods: []domain.TimePeriod{{Name: "24x7"}},
		Commands:    []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		Hosts: []domain.Host{
			{Name: "parent", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
			{Name: "child", Address: "10.0.0.2", Parents: []string{"parent"}, CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
		},
	}
	d, err := New(Options{
		Name:                 "sched-supp",
		Clock:                clk,
		SuppressImpactAlerts: true,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "c1", Active: true, LeaderEpoch: 1, SchedulerEpoch: 1, Slice: slice,
	}); err != nil {
		t.Fatal(err)
	}

	// Both parent and child go DOWN -> child is an impact suppressed by parent.
	clk.Advance(5 * time.Second)
	checks := d.LeaseChecks("poller-1", 10)
	if len(checks) != 2 {
		t.Fatalf("expected 2 leased checks, got %d", len(checks))
	}
	var downResults []domain.CheckResult
	for _, c := range checks {
		downResults = append(downResults, domain.CheckResult{
			RequestID: c.ID, ObjectType: c.ObjectType, HostName: c.HostName,
			ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(),
		})
	}
	d.SubmitResults(downResults)
	d.mu.Lock()
	_, childSuppressed := d.suppressedNodes[hostCheckKey("child")]
	childIsImpact := d.hosts["child"].IsImpact
	d.mu.Unlock()
	if !childSuppressed || !childIsImpact {
		t.Fatalf("expected child in incremental suppressedNodes and IsImpact=true, got suppressed=%v isImpact=%v", childSuppressed, childIsImpact)
	}

	// Parent recovers while child stays DOWN -> child promoted to root problem and removed from suppressedNodes!
	clk.Advance(time.Minute + time.Second)
	checks2 := d.LeaseChecks("poller-1", 10)
	var recResults []domain.CheckResult
	for _, c := range checks2 {
		exitCode := 2
		out := "DOWN"
		if c.HostName == "parent" {
			exitCode = 0
			out = "UP"
		}
		recResults = append(recResults, domain.CheckResult{
			RequestID: c.ID, ObjectType: c.ObjectType, HostName: c.HostName,
			ExitCode: exitCode, Output: out, CheckTime: clk.Now(),
		})
	}
	d.SubmitResults(recResults)
	d.mu.Lock()
	_, childStillSuppressed := d.suppressedNodes[hostCheckKey("child")]
	childStillImpact := d.hosts["child"].IsImpact
	d.mu.Unlock()
	if childStillSuppressed || childStillImpact {
		t.Fatalf("expected child promoted out of suppressedNodes, got suppressed=%v isImpact=%v", childStillSuppressed, childStillImpact)
	}
}

func TestOverrides_RejectsUserAndCrossHostOnDemandMacros(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)

	forbidden := []string{
		"$USER1$",
		"check_http!$user12$",
		"check_http!$HOSTADDRESS:other-host$",
		"check_http!$_HOSTSECRET:other-host$",
		"check_http!$SERVICESTATE:h2:HTTP$",
	}
	for _, val := range forbidden {
		if err := d.ExecuteCommand(change(hostH, domain.CustomVarAttribute("arg"), val)); err == nil {
			t.Errorf("expected custom var override %q to be rejected, got nil", val)
		}
		if err := d.ExecuteCommand(change(hostH, domain.AttrCheckCommand, "chk!"+val)); err == nil {
			t.Errorf("expected check_command override %q to be rejected, got nil", val)
		}
	}

	// Escaped literal $$USER1$ and same-object macros ($HOSTADDRESS$) remain allowed.
	for _, okVal := range []string{"$$USER1$", "safe-$HOSTADDRESS$-value", "plain-value"} {
		if err := d.ExecuteCommand(change(hostH, domain.CustomVarAttribute("safe"), okVal)); err != nil {
			t.Errorf("expected safe override %q to be accepted, got %v", okVal, err)
		}
	}
}
