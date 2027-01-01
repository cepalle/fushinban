// SPDX-License-Identifier: AGPL-3.0-or-later

package memory_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
	"github.com/cepalle/fushinban/internal/store/storetest"
)

func TestMemoryStore_ContractSuite(t *testing.T) {
	storetest.RunContractSuite(t, func(t *testing.T) storetest.FullStore {
		t.Helper()
		st := memory.New()
		t.Cleanup(st.Close)
		return st
	})
}

func TestMemoryStore_SortStateSeverityAndKeyset(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC()

	for _, h := range []domain.HostStatus{
		{Name: "h-pending", State: domain.HostPending, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{Name: "h-up", State: domain.HostUp, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{Name: "h-unreach", State: domain.HostUnreachable, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
		{Name: "h-down", State: domain.HostDown, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
	} {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	p1, cur, total, err := st.ListHostsKeyset(ctx, store.HostFilter{Sort: "state", Limit: 2})
	if err != nil || total != 4 || cur == "" || len(p1) != 2 {
		t.Fatalf("hosts keyset p1 mismatch: len=%d total=%d cur=%q err=%v", len(p1), total, cur, err)
	}
	p2, cur2, _, err := st.ListHostsKeyset(ctx, store.HostFilter{Sort: "state", Cursor: cur, Limit: 2})
	if err != nil || cur2 != "" || len(p2) != 2 {
		t.Fatalf("hosts keyset p2 mismatch: len=%d cur=%q err=%v", len(p2), cur2, err)
	}
	gotHosts := []string{p1[0].Name, p1[1].Name, p2[0].Name, p2[1].Name}
	wantHosts := []string{"h-down", "h-unreach", "h-up", "h-pending"}
	for i := range wantHosts {
		if gotHosts[i] != wantHosts[i] {
			t.Fatalf("host sort=state order = %v, want %v", gotHosts, wantHosts)
		}
	}

	for _, svc := range []domain.ServiceStatus{
		{HostName: "h-up", Description: "pending", State: domain.ServicePending, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{HostName: "h-up", Description: "ok", State: domain.ServiceOK, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{HostName: "h-up", Description: "unknown", State: domain.ServiceUnknown, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
		{HostName: "h-up", Description: "warning", State: domain.ServiceWarning, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
		{HostName: "h-up", Description: "critical", State: domain.ServiceCritical, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
	} {
		if err := st.UpsertServiceStatus(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	sp1, scur, stot, err := st.ListServicesKeyset(ctx, store.ServiceFilter{Sort: "state", Limit: 3})
	if err != nil || stot != 5 || scur == "" || len(sp1) != 3 {
		t.Fatalf("svcs keyset p1 mismatch: len=%d total=%d cur=%q err=%v", len(sp1), stot, scur, err)
	}
	sp2, scur2, _, err := st.ListServicesKeyset(ctx, store.ServiceFilter{Sort: "state", Cursor: scur, Limit: 3})
	if err != nil || scur2 != "" || len(sp2) != 2 {
		t.Fatalf("svcs keyset p2 mismatch: len=%d cur=%q err=%v", len(sp2), scur2, err)
	}
	gotSvcs := []string{sp1[0].Description, sp1[1].Description, sp1[2].Description, sp2[0].Description, sp2[1].Description}
	wantSvcs := []string{"critical", "warning", "unknown", "ok", "pending"}
	for i := range wantSvcs {
		if gotSvcs[i] != wantSvcs[i] {
			t.Fatalf("service sort=state order = %v, want %v", gotSvcs, wantSvcs)
		}
	}
}

func TestMemoryStore_DownsampleUsesActualValuesNotBounds(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	from := now.Add(-10 * time.Minute)
	boundMin, boundMax := 0.0, 100.0
	pts := make([]domain.PerfdataPoint, 20)
	for i := range pts {
		pts[i] = domain.PerfdataPoint{
			Time:        from.Add(time.Duration(i) * 30 * time.Second),
			HostName:    "h1",
			ServiceDesc: "CPU",
			Metric:      "usage",
			Value:       40.0 + float64(i), // 40..59
			Min:         &boundMin,
			Max:         &boundMax,
		}
	}
	if err := st.InsertPerfdata(ctx, pts); err != nil {
		t.Fatal(err)
	}
	ds, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "h1", ServiceDesc: "CPU", Metric: "usage", From: from, To: now, MaxPoints: 2,
	})
	if err != nil || len(ds) != 2 {
		t.Fatalf("QueryPerfdata len=%d err=%v", len(ds), err)
	}
	if ds[0].Min == nil || *ds[0].Min < 40.0 || ds[0].Max == nil || *ds[0].Max > 59.0 {
		t.Fatalf("downsample used Nagios bounds instead of actual values: min=%v max=%v", *ds[0].Min, *ds[0].Max)
	}
}

func TestMemoryStore_ReviewHardening(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)

	// SSETicket SessionExp round-trip.
	sessExp := now.Add(2 * time.Hour)
	if err := st.SaveSSETicket(ctx, "tk-1", store.SSETicket{
		UserID: 42, Username: "alice", Role: "admin", TokenVersion: 3,
		ExpiresAt: now.Add(time.Minute), SessionExp: sessExp,
	}); err != nil {
		t.Fatal(err)
	}
	tk, ok, err := st.ConsumeSSETicket(ctx, "tk-1")
	if err != nil || !ok || !tk.SessionExp.Equal(sessExp) {
		t.Fatalf("ConsumeSSETicket SessionExp mismatch: %+v ok=%v err=%v", tk, ok, err)
	}

	// Canonical config leader_epoch fencing.
	lease1, _, err := st.AcquireOrRenewLease(ctx, "arbiter:leader", "a1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseLease(ctx, "arbiter:leader", "a1"); err != nil {
		t.Fatal(err)
	}
	lease2, _, err := st.AcquireOrRenewLease(ctx, "arbiter:leader", "a2", 5*time.Second)
	if err != nil || lease2.Epoch <= lease1.Epoch {
		t.Fatalf("expected lease2 epoch > lease1 epoch: %+v vs %+v err=%v", lease2, lease1, err)
	}
	saved, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/f.cfg", Content: "v2", UpdatedBy: "a2",
	}, "", "arbiter:leader", lease2.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/f.cfg", Content: "stale", UpdatedBy: "a1",
	}, saved.SHA256, "", lease1.Epoch); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("stale PutCanonicalConfigFileFenced expected ErrStaleEpoch, got %v", err)
	}
	if err := st.DeleteCanonicalConfigFileFenced(ctx, "hosts/f.cfg", saved.SHA256, "", lease1.Epoch); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("stale DeleteCanonicalConfigFileFenced expected ErrStaleEpoch, got %v", err)
	}

	// Atomic rollback when a second InitialSync in a batch has a stale epoch.
	if err := st.SyncSchedulerStateFenced(ctx, "sched-new", 5, []domain.HostStatus{{Name: "keep", UpdatedAt: now}}, nil); err != nil {
		t.Fatal(err)
	}
	hRaw, _ := json.Marshal(domain.HostStatus{Name: "should-not-exist", UpdatedAt: now})
	syncRaw, _ := json.Marshal(domain.InitialSyncPayload{SchedulerName: "sched-new"})
	err = st.ApplyBroksBatchWithCursor(ctx, "sched-other", 2, []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Source: "sched-other", Timestamp: now, Payload: hRaw},
		{Seq: 2, Type: domain.BrokInitialSync, Source: "sched-other", Timestamp: now, Payload: syncRaw},
	}, 2)
	if !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("expected ErrStaleEpoch on mixed batch, got %v", err)
	}
	if _, err := st.GetHost(ctx, "should-not-exist"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("batch was not atomic; should-not-exist was persisted: err=%v", err)
	}

	// Reject zero-timestamp perfdata points cleanly (no default partition), while accepting
	// explicit Unix epoch timestamps and deduplicating them idempotently.
	zeroPerf, _ := json.Marshal(domain.PerfdataBatchPayload{
		Points: []domain.PerfdataPoint{{HostName: "z", Metric: "m", Value: 1}},
	})
	if err := st.ApplyBroksBatch(ctx, []domain.Brok{{Seq: 7, Type: domain.BrokPerfdata, Source: "s-zero", Payload: zeroPerf}}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for zero-timestamp BrokPerfdata, got %v", err)
	}
	epochPerf, _ := json.Marshal(domain.PerfdataBatchPayload{
		Points: []domain.PerfdataPoint{{Time: time.Unix(0, 0).UTC(), HostName: "z", Metric: "m", Value: 1}},
	})
	dupBatch := []domain.Brok{{Seq: 7, Type: domain.BrokPerfdata, Source: "s-zero", Payload: epochPerf}}
	if err := st.ApplyBroksBatch(ctx, dupBatch); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBroksBatch(ctx, dupBatch); err != nil {
		t.Fatal(err)
	}
	zPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "z", Metric: "m", From: time.Unix(-10, 0).UTC(), To: time.Unix(10, 0).UTC(),
	})
	if err != nil || len(zPts) != 1 {
		t.Fatalf("expected 1 deduplicated Unix-epoch perfdata point, got %d err=%v", len(zPts), err)
	}

	// Reject non-finite perfdata values atomically with store.ErrValidation.
	for _, badVal := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
			{Time: now, HostName: "nonfinite", Metric: "ok_before_bad", Value: 1.0},
			{Time: now, HostName: "nonfinite", Metric: "bad", Value: badVal},
		})
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("InsertPerfdata(%v) expected ErrValidation, got %v", badVal, err)
		}
	}
	if nfPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "nonfinite", Metric: "ok_before_bad", From: now.Add(-time.Minute), To: now.Add(time.Minute),
	}); err != nil || len(nfPts) != 0 {
		t.Fatalf("expected atomic rejection of non-finite perfdata batch, got %d pts err=%v", len(nfPts), err)
	}

	// Verify oidcStates / sseTickets evict expired entries and oldest ~10% batch at cap.
	if err := st.SaveOIDCState(ctx, "s-expired", store.OIDCState{ExpiresAt: now.Add(-time.Second)}); err != nil {
		t.Fatalf("SaveOIDCState expired: %v", err)
	}
	if err := st.SaveSSETicket(ctx, "t-expired", store.SSETicket{Username: "u", ExpiresAt: now.Add(-time.Second)}); err != nil {
		t.Fatalf("SaveSSETicket expired: %v", err)
	}
	for i := range 10005 {
		exp := now.Add(time.Minute + time.Duration(i)*time.Millisecond)
		if err := st.SaveOIDCState(ctx, fmt.Sprintf("s-%d", i), store.OIDCState{ExpiresAt: exp}); err != nil {
			t.Fatalf("SaveOIDCState s-%d: %v", i, err)
		}
		if err := st.SaveSSETicket(ctx, fmt.Sprintf("t-%d", i), store.SSETicket{Username: "u", ExpiresAt: exp}); err != nil {
			t.Fatalf("SaveSSETicket t-%d: %v", i, err)
		}
	}
	for _, evicted := range []string{"s-expired", "s-0", "s-999"} {
		if _, ok, err := st.ConsumeOIDCState(ctx, evicted); err != nil || ok {
			t.Fatalf("expected OIDC state %s evicted, got ok=%v err=%v", evicted, ok, err)
		}
	}
	for _, kept := range []string{"s-1000", "s-10004"} {
		if _, ok, err := st.ConsumeOIDCState(ctx, kept); err != nil || !ok {
			t.Fatalf("expected OIDC state %s retained, got ok=%v err=%v", kept, ok, err)
		}
	}
	for _, evicted := range []string{"t-expired", "t-0", "t-999"} {
		if _, ok, err := st.ConsumeSSETicket(ctx, evicted); err != nil || ok {
			t.Fatalf("expected SSE ticket %s evicted, got ok=%v err=%v", evicted, ok, err)
		}
	}
	for _, kept := range []string{"t-1000", "t-10004"} {
		if _, ok, err := st.ConsumeSSETicket(ctx, kept); err != nil || !ok {
			t.Fatalf("expected SSE ticket %s retained, got ok=%v err=%v", kept, ok, err)
		}
	}
}

func TestMemoryStore_OutputMutualizationContract(t *testing.T) {
	storetest.TestOutputMutualizationContract(t, func() (store.Store, func()) {
		st := memory.New()
		return st, st.Close
	})
}

func TestMemoryStore_CompactedOutputPrivateBytesAndPruning(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	now := time.Now().UTC()

	const hostCount = 100
	hosts := make([]domain.HostStatus, hostCount)
	rawTotal := 0
	for i := range hostCount {
		name := fmt.Sprintf("fleet-node-%03d", i)
		var b strings.Builder
		ts := fmt.Sprintf("2026-12-29T12:%02d:%02dZ", i%60, (i*13)%60)
		ip := fmt.Sprintf("10.42.%d.%d", i/200+1, i%200+1)
		fmt.Fprintf(&b, "NVMe Health Diagnostic Report for host=%s ip=%s captured=%s\n", name, ip, ts)
		for line := range 70 {
			fmt.Fprintf(&b,
				"[%s] subsystem=kernel.storage host=%s ip=%s pid=%d iops=%d latency_ms=%d.%02d queue=%d status=healthy\n",
				ts, name, ip, 1000+i*11+line, 9000+i*7+line, 10+(i+line)%40, (i*5+line)%100, 1+(i+line)%8,
			)
			b.WriteString("  controller_state=ready media_errors=0 wear_level_policy=standard firmware_branch=production-lts scrub_schedule=weekly verification=passed notes=periodic_nvme_health_snapshot_no_action_required\n")
		}
		longOut := b.String()
		if len(longOut) < 18000 {
			t.Fatalf("expected ~20 KiB sample, got %d bytes", len(longOut))
		}
		rawTotal += len(longOut) + len("OK")
		hosts[i] = domain.HostStatus{
			Name:          name,
			Realm:         "All",
			State:         domain.HostUp,
			Output:        "OK",
			LongOutput:    longOut,
			SchedulerName: "sched-fleet",
			UpdatedAt:     now,
		}
	}

	if err := st.SyncSchedulerState(ctx, "sched-fleet", hosts, nil); err != nil {
		t.Fatalf("SyncSchedulerState initial: %v", err)
	}
	privateBytes := st.CompactedOutputPrivateBytes()
	t.Logf("100 hosts raw=%d B private=%d B ratio=%.3f", rawTotal, privateBytes, float64(privateBytes)/float64(rawTotal))
	if privateBytes*4 >= rawTotal {
		t.Fatalf("expected >4x private byte reduction: private=%d raw=%d", privateBytes, rawTotal)
	}

	// Verify lossless readback of a sampled host.
	got, err := st.GetHost(ctx, hosts[42].Name)
	if err != nil || got.LongOutput != hosts[42].LongOutput {
		t.Fatalf("GetHost sampled mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(hosts[42].LongOutput))
	}

	// Prune down to 5 hosts and confirm private bytes drop sharply.
	if err := st.SyncSchedulerState(ctx, "sched-fleet", hosts[:5], nil); err != nil {
		t.Fatalf("SyncSchedulerState prune: %v", err)
	}
	afterPrune := st.CompactedOutputPrivateBytes()
	t.Logf("after prune to 5 hosts private=%d B (was %d B)", afterPrune, privateBytes)
	if afterPrune*5 >= privateBytes {
		t.Fatalf("expected pruned private bytes to drop sharply: after=%d before=%d", afterPrune, privateBytes)
	}
}

func TestMemoryStore_CapEnforcement(t *testing.T) {
	ctx := context.Background()
	st := memory.NewWithOptions(memory.Options{
		DisableOutputCodec:  true,
		MaxPerfdataPoints:   10,
		MaxHistoryRows:      10,
		MaxNotificationRows: 8,
		MaxAuditRows:        6,
		MaxOutboxRows:       5,
		MaxSnapshots:        3,
		MaxConfigRevisions:  4,
		MaxDiscoveryRuns:    3,
	})
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)

	// 1. MaxPerfdataPoints evicts oldest points across metrics.
	pts := make([]domain.PerfdataPoint, 18)
	for i := range pts {
		metric := "m1"
		if i%2 == 1 {
			metric = "m2"
		}
		pts[i] = domain.PerfdataPoint{
			Time:        now.Add(time.Duration(i) * time.Second),
			HostName:    "cap-h",
			ServiceDesc: "CPU",
			Metric:      metric,
			Value:       float64(i),
		}
	}
	if err := st.InsertPerfdata(ctx, pts); err != nil {
		t.Fatalf("InsertPerfdata: %v", err)
	}
	stats, err := st.GetRetentionStats(ctx)
	if err != nil || stats.PerfdataRows != 10 {
		t.Fatalf("expected PerfdataRows=10 after cap enforcement, got %+v err=%v", stats, err)
	}
	m1Pts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "cap-h", ServiceDesc: "CPU", Metric: "m1",
		From: now.Add(-time.Minute), To: now.Add(time.Minute),
	})
	if err != nil || len(m1Pts) != 5 || m1Pts[0].Value != 8 {
		t.Fatalf("expected newest 5 m1 points starting at val=8, got %+v err=%v", m1Pts, err)
	}

	// 2. MaxHistoryRows, MaxNotificationRows, MaxAuditRows.
	for i := range 16 {
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: "cap-h", State: "DOWN",
			Output: fmt.Sprintf("hist-%02d", i), OccurredAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("AppendStateHistory %d: %v", i, err)
		}
		if err := st.AppendNotification(ctx, store.NotificationLogEntry{
			ObjectType: domain.ObjectHost, HostName: "cap-h", ContactName: "ops",
			Output: fmt.Sprintf("notif-%02d", i), OccurredAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("AppendNotification %d: %v", i, err)
		}
		if err := st.AppendAudit(ctx, "admin", "ACT", fmt.Sprintf("t-%02d", i), json.RawMessage(`{"k":1}`)); err != nil {
			t.Fatalf("AppendAudit %d: %v", i, err)
		}
	}
	stats, err = st.GetRetentionStats(ctx)
	if err != nil || stats.HistoryRows != 10 || stats.NotificationRows != 8 || stats.AuditRows != 6 {
		t.Fatalf("row caps mismatch: %+v err=%v", stats, err)
	}
	histPage, err := st.ListStateHistory(ctx, store.HistoryFilter{Limit: 3})
	if err != nil || len(histPage) != 3 || cap(histPage) != 3 || histPage[0].Output != "hist-15" {
		t.Fatalf("ListStateHistory page/cap mismatch: len=%d cap=%d first=%+v err=%v", len(histPage), cap(histPage), histPage, err)
	}

	// 3. MaxSnapshots, MaxConfigRevisions, MaxDiscoveryRuns.
	for i := range 6 {
		if err := st.SaveConfigSnapshot(ctx, domain.ConfigSnapshot{
			Hash: fmt.Sprintf("snap-%d", i), LoadedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
			Path: "hosts/a.cfg", Content: fmt.Sprintf("v%d", i), CreatedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveDiscoveryRun(ctx, domain.DiscoveryRun{
			ID: fmt.Sprintf("run-%d", i), StartedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if revs, err := st.ListConfigRevisions(ctx, "hosts/a.cfg", 50); err != nil || len(revs) != 4 || revs[0].Content != "v5" {
		t.Fatalf("expected 4 newest config revisions, got len=%d err=%v", len(revs), err)
	}
	if runs, err := st.ListDiscoveryRuns(ctx, 50); err != nil || len(runs) != 3 || runs[0].ID != "run-5" {
		t.Fatalf("expected 3 newest discovery runs, got %+v err=%v", runs, err)
	}

	// 4. MaxOutboxRows evicts oldest closed/terminal rows first, then oldest open rows if needed.
	owner := domain.AlertOwner{ID: "sched/1", LeaderEpoch: 1, SchedulerEpoch: 1}
	if _, err := st.TakeOverAlerts(ctx, owner, map[string]int64{"cap-h": 0}); err != nil {
		t.Fatal(err)
	}
	mkAlert := func(id string, offsetSec int) store.OutboxEntry {
		return store.OutboxEntry{
			ID:             id,
			IdempotencyKey: "ik-" + id,
			SchedulerName:  "sched",
			MaxAttempts:    3,
			CreatedAt:      now.Add(time.Duration(offsetSec) * time.Second),
			Request: domain.NotificationRequest{
				ID: id, ObjectType: domain.ObjectHost, HostName: "cap-h",
				NotificationType: domain.NotificationProblem, State: "DOWN", ContactName: "ops",
			},
		}
	}
	for i := range 5 {
		if err := st.EnqueueOutbox(ctx, owner.ID, mkAlert(fmt.Sprintf("ob-%d", i), i)); err != nil {
			t.Fatalf("EnqueueOutbox ob-%d: %v", i, err)
		}
	}
	// Mark ob-0 and ob-1 as delivered (closed), leaving ob-2..ob-4 open.
	if err := st.MarkOutboxDelivered(ctx, "ob-0"); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkOutboxDelivered(ctx, "ob-1"); err != nil {
		t.Fatal(err)
	}
	// Enqueue ob-5 and ob-6 -> closed ob-0 and ob-1 must be evicted first, keeping all 5 open entries!
	for _, i := range []int{5, 6} {
		if err := st.EnqueueOutbox(ctx, owner.ID, mkAlert(fmt.Sprintf("ob-%d", i), i)); err != nil {
			t.Fatalf("EnqueueOutbox ob-%d: %v", i, err)
		}
	}
	entries := st.OutboxEntries()
	if len(entries) != 5 {
		t.Fatalf("expected 5 outbox entries at cap, got %d", len(entries))
	}
	for idx, wantID := range []string{"ob-2", "ob-3", "ob-4", "ob-5", "ob-6"} {
		if entries[idx].ID != wantID {
			t.Fatalf("outbox[%d] = %s, want %s (closed rows must be evicted before open rows)", idx, entries[idx].ID, wantID)
		}
	}
	// Enqueue ob-7 when all 5 are open -> oldest open (ob-2) evicted.
	if err := st.EnqueueOutbox(ctx, owner.ID, mkAlert("ob-7", 7)); err != nil {
		t.Fatal(err)
	}
	entries = st.OutboxEntries()
	if len(entries) != 5 || entries[0].ID != "ob-3" || entries[4].ID != "ob-7" {
		t.Fatalf("expected oldest open ob-2 evicted when all open exceed cap, got %+v", entries)
	}
}

func TestMemoryStore_StoredPerfPointRoundTripFidelity(t *testing.T) {
	ctx := context.Background()
	st := memory.NewWithOptions(memory.Options{DisableOutputCodec: true})
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	zero := 0.0
	neg := -5.5
	pos := 100.0

	in := []domain.PerfdataPoint{
		{
			Time: now.Add(-3 * time.Minute), HostName: "pf-fid", ServiceDesc: "SVC", Metric: "m",
			Value: 1.5, UOM: "ms", Warn: nil, Crit: nil, Min: nil, Max: nil,
		},
		{
			Time: now.Add(-2 * time.Minute), HostName: "pf-fid", ServiceDesc: "SVC", Metric: "m",
			Value: 2.5, UOM: "ms", Warn: &zero, Crit: &zero, Min: &zero, Max: &zero,
		},
		{
			Time: now.Add(-1 * time.Minute), HostName: "pf-fid", ServiceDesc: "SVC", Metric: "m",
			Value: 3.5, UOM: "ms", Warn: &zero, Crit: nil, Min: &neg, Max: &pos,
		},
	}
	if err := st.InsertPerfdata(ctx, in); err != nil {
		t.Fatalf("InsertPerfdata: %v", err)
	}

	got, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "pf-fid", ServiceDesc: "SVC", Metric: "m",
		From: now.Add(-5 * time.Minute), To: now,
	})
	if err != nil || len(got) != 3 {
		t.Fatalf("QueryPerfdata len=%d err=%v", len(got), err)
	}
	// Point 0: all thresholds strictly nil.
	if got[0].Warn != nil || got[0].Crit != nil || got[0].Min != nil || got[0].Max != nil {
		t.Fatalf("point 0 expected all nil thresholds, got %+v", got[0])
	}
	// Point 1: all thresholds non-nil and equal to 0.0.
	if got[1].Warn == nil || *got[1].Warn != 0.0 ||
		got[1].Crit == nil || *got[1].Crit != 0.0 ||
		got[1].Min == nil || *got[1].Min != 0.0 ||
		got[1].Max == nil || *got[1].Max != 0.0 {
		t.Fatalf("point 1 expected non-nil 0.0 thresholds, got %+v", got[1])
	}
	// Point 2: mixed nil vs 0.0 vs non-zero.
	if got[2].Warn == nil || *got[2].Warn != 0.0 ||
		got[2].Crit != nil ||
		got[2].Min == nil || *got[2].Min != -5.5 ||
		got[2].Max == nil || *got[2].Max != 100.0 {
		t.Fatalf("point 2 mixed thresholds mismatch: %+v", got[2])
	}

	// Verify downsampling path also preserves non-nil 0.0 Warn/Crit without cloning all raw points.
	ds, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "pf-fid", ServiceDesc: "SVC", Metric: "m",
		From: now.Add(-4 * time.Minute), To: now, MaxPoints: 1,
	})
	if err != nil || len(ds) != 1 {
		t.Fatalf("downsampled QueryPerfdata len=%d err=%v", len(ds), err)
	}
	if ds[0].Warn == nil || *ds[0].Warn != 0.0 || ds[0].Crit == nil || *ds[0].Crit != 0.0 {
		t.Fatalf("downsampled point lost 0.0 warn/crit: %+v", ds[0])
	}
	if ds[0].Min == nil || *ds[0].Min != 1.5 || ds[0].Max == nil || *ds[0].Max != 3.5 {
		t.Fatalf("downsampled actual min/max mismatch: %+v", ds[0])
	}
}

func TestMemoryStore_PrunesExpiredActiveDowntimesAndExpiringAcks(t *testing.T) {
	ctx := context.Background()
	st := memory.NewWithOptions(memory.Options{DisableOutputCodec: true})
	defer st.Close()

	// Verify DefaultMemoryRetentionPolicy tight defaults.
	memPol := store.DefaultMemoryRetentionPolicy()
	if memPol.PerfdataDays != 1 || memPol.HourlyRollupDays != 7 || memPol.HistoryDays != 7 ||
		memPol.NotificationDays != 7 || memPol.AuditDays != 30 || memPol.CommentsDays != 7 ||
		memPol.OutputDictDays != store.MinOutputDictDays {
		t.Fatalf("unexpected DefaultMemoryRetentionPolicy: %+v", memPol)
	}

	now := time.Now().UTC().Truncate(time.Second)
	oldStart := now.Add(-20 * 24 * time.Hour)
	oldEnd := now.Add(-15 * 24 * time.Hour)
	oldExp := now.Add(-10 * 24 * time.Hour)

	// Stale Active=true expired downtime & contact downtime + expired Active=true ack.
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-stale-active", ObjectType: domain.ObjectHost, HostName: "h-exp", Author: "ops",
		StartTime: oldStart, EndTime: oldEnd, Active: true, Cancelled: false, CreatedAt: oldStart,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-future", ObjectType: domain.ObjectHost, HostName: "h-exp", Author: "ops",
		StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Active: true, Cancelled: false, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: "cd-stale-active", ContactName: "bob", Author: "ops",
		StartTime: oldStart, EndTime: oldEnd, Active: true, Cancelled: false, CreatedAt: oldStart,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-expired-active", ObjectType: domain.ObjectHost, HostName: "h-exp", Author: "ops",
		Active: true, CreatedAt: oldStart, ExpiresAt: &oldExp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-no-expiry", ObjectType: domain.ObjectHost, HostName: "h-exp", Author: "ops",
		Active: true, CreatedAt: oldStart, ExpiresAt: nil,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := st.RunRetentionMaintenance(ctx, memPol); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}

	dts, err := st.ListDowntimes(ctx, "h-exp", "", false)
	if err != nil || len(dts) != 1 || dts[0].ID != "dt-future" {
		t.Fatalf("expected stale active expired downtime pruned and future kept, got %+v err=%v", dts, err)
	}
	cds, err := st.ListContactDowntimes(ctx, "bob", false)
	if err != nil || len(cds) != 0 {
		t.Fatalf("expected stale active expired contact downtime pruned, got %+v err=%v", cds, err)
	}
	acks, err := st.ListAcknowledgements(ctx, "h-exp", "", false)
	if err != nil || len(acks) != 1 || acks[0].ID != "ack-no-expiry" {
		t.Fatalf("expected expired active ack pruned and non-expiring active ack kept, got %+v err=%v", acks, err)
	}
}

func TestMemoryStore_WithDefaultsForMemoryLimit(t *testing.T) {
	// At 1 GiB, or when the limit is unknown, defaults remain unscaled.
	for _, limit := range []int64{0, -1, 1 << 30, math.MaxInt64} {
		opts, scaled := (memory.Options{}).WithDefaultsForMemoryLimit(limit)
		if scaled {
			t.Fatalf("limit=%d: expected scaled=false, got true (%+v)", limit, opts)
		}
		if opts.MaxPerfdataPoints != memory.DefaultMaxPerfdataPoints ||
			opts.MaxHourlyBuckets != memory.DefaultMaxHourlyBuckets ||
			opts.MaxHistoryRows != memory.DefaultMaxHistoryRows ||
			opts.MaxOutboxRows != memory.DefaultMaxOutboxRows {
			t.Fatalf("limit=%d: unexpected unscaled defaults: %+v", limit, opts)
		}
	}

	// Above, what fills up with the number of services grows, and the rest stays.
	opts4G, scaled := (memory.Options{}).WithDefaultsForMemoryLimit(4 << 30)
	if !scaled || opts4G.MaxPerfdataPoints != 4*memory.DefaultMaxPerfdataPoints || opts4G.MaxOutboxRows != 4*memory.DefaultMaxOutboxRows ||
		opts4G.MaxSnapshots != memory.DefaultMaxSnapshots || opts4G.MaxConfigRevisions != memory.DefaultMaxConfigRevisions {
		t.Fatalf("unexpected 4 GiB defaults: scaled=%v %+v", scaled, opts4G)
	}

	// At 256 MiB (1/4 of 1 GiB), unset defaults scale proportionally to ~25%.
	opts256, scaled := (memory.Options{}).WithDefaultsForMemoryLimit(256 << 20)
	if !scaled {
		t.Fatal("expected scaled=true at 256 MiB")
	}
	if opts256.MaxPerfdataPoints != 125_000 || opts256.MaxHourlyBuckets != 62_500 ||
		opts256.MaxHistoryRows != 12_500 || opts256.MaxNotificationRows != 12_500 ||
		opts256.MaxAuditRows != 12_500 || opts256.MaxOutboxRows != 5_000 ||
		opts256.MaxSnapshots != 8 || opts256.MaxConfigRevisions != 50 || opts256.MaxDiscoveryRuns != 13 {
		t.Fatalf("unexpected 256 MiB scaled defaults: %+v", opts256)
	}

	// Tiny limits enforce non-zero safe floors.
	optsTiny, scaled := (memory.Options{}).WithDefaultsForMemoryLimit(1 << 20)
	if !scaled {
		t.Fatal("expected scaled=true at 1 MiB")
	}
	if optsTiny.MaxPerfdataPoints <= 0 || optsTiny.MaxHourlyBuckets <= 0 ||
		optsTiny.MaxHistoryRows <= 0 || optsTiny.MaxOutboxRows <= 0 ||
		optsTiny.MaxSnapshots <= 0 || optsTiny.MaxConfigRevisions <= 0 || optsTiny.MaxDiscoveryRuns <= 0 {
		t.Fatalf("expected positive floor caps at tiny limit, got %+v", optsTiny)
	}

	// Explicit positive and unlimited (-1) overrides are preserved untouched while unset fields scale.
	custom := memory.Options{
		MaxPerfdataPoints: 42_000,
		MaxHistoryRows:    -1,
	}
	resolved, scaled := custom.WithDefaultsForMemoryLimit(256 << 20)
	if !scaled {
		t.Fatal("expected scaled=true when some fields remain unset")
	}
	if resolved.MaxPerfdataPoints != 42_000 || resolved.MaxHistoryRows != -1 {
		t.Fatalf("explicit overrides were mutated: %+v", resolved)
	}
	if resolved.MaxHourlyBuckets != 62_500 || resolved.MaxOutboxRows != 5_000 {
		t.Fatalf("expected unset fields to scale at 256 MiB, got %+v", resolved)
	}

	// When all caps are explicitly set, scaled reports false.
	allExplicit := memory.Options{
		MaxPerfdataPoints:   100,
		MaxHourlyBuckets:    100,
		MaxHistoryRows:      100,
		MaxNotificationRows: 100,
		MaxAuditRows:        100,
		MaxOutboxRows:       100,
		MaxSnapshots:        10,
		MaxConfigRevisions:  10,
		MaxDiscoveryRuns:    10,
	}
	_, scaled = allExplicit.WithDefaultsForMemoryLimit(256 << 20)
	if scaled {
		t.Fatal("expected scaled=false when every cap is explicitly set")
	}
}

func TestMemoryStore_MetricCatalogPrunedOnCapEviction(t *testing.T) {
	ctx := context.Background()
	st := memory.NewWithOptions(memory.Options{
		DisableOutputCodec: true,
		MaxPerfdataPoints:  5,
		MaxHourlyBuckets:   2,
	})
	defer st.Close()

	// Insert a closed-hour metric that gets rolled up into perfdataHourly.
	closedHour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: closedHour.Add(time.Minute), HostName: "h1", ServiceDesc: "S", Metric: "rolled_a", Value: 1},
		{Time: closedHour.Add(2 * time.Minute), HostName: "h1", ServiceDesc: "S", Metric: "rolled_b", Value: 2},
		{Time: closedHour.Add(time.Hour + time.Minute), HostName: "h1", ServiceDesc: "S", Metric: "rolled_c", Value: 3},
	}); err != nil {
		t.Fatalf("InsertPerfdata rolled: %v", err)
	}

	// Run retention to roll up closed hours; MaxHourlyBuckets=2 keeps the 2 newest buckets (rolled_b, rolled_c)
	// and drops rolled_a's hourly bucket (while raw points still exist in perfSeries).
	pol := store.DefaultMemoryRetentionPolicy()
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}

	// Now flood distinct high-cardinality metrics in the current hour to evict all older raw points.
	now := time.Now().UTC()
	flood := make([]domain.PerfdataPoint, 20)
	for i := range flood {
		flood[i] = domain.PerfdataPoint{
			Time:        now.Add(time.Duration(i) * time.Millisecond),
			HostName:    "h1",
			ServiceDesc: "S",
			Metric:      fmt.Sprintf("ephem_%02d", i),
			Value:       float64(i),
		}
	}
	if err := st.InsertPerfdata(ctx, flood); err != nil {
		t.Fatalf("InsertPerfdata flood: %v", err)
	}

	metrics, err := st.ListPerfdataMetrics(ctx, "h1", "S")
	if err != nil {
		t.Fatalf("ListPerfdataMetrics: %v", err)
	}
	// Surviving metrics: 5 newest ephem_15..ephem_19 (from perfSeries) + 2 retained hourly metrics (rolled_b, rolled_c).
	// Evicted ephem_00..ephem_14 and rolled_a (evicted from both raw and hourly) must be absent.
	got := make(map[string]bool, len(metrics))
	for _, m := range metrics {
		got[m] = true
	}
	if len(metrics) != 7 {
		t.Fatalf("expected 7 surviving metrics (5 raw + 2 hourly), got %d: %v", len(metrics), metrics)
	}
	for _, want := range []string{"ephem_15", "ephem_16", "ephem_17", "ephem_18", "ephem_19", "rolled_b", "rolled_c"} {
		if !got[want] {
			t.Fatalf("expected metric %q in catalog, got %v", want, metrics)
		}
	}
	if got["ephem_00"] || got["rolled_a"] {
		t.Fatalf("evicted metrics leaked in catalog: %v", metrics)
	}
}

func TestMemoryStore_ExportImportOverrideO1(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	defer src.Close()
	now := time.Now().UTC().Truncate(time.Second)

	ov1 := domain.RuntimeOverride{
		Scope: domain.ScopeObject, HostName: "web-01", ServiceDesc: "HTTP",
		Attribute: domain.AttrNotifications, Value: "0", Author: "alice", UpdatedAt: now,
	}
	ov2 := domain.RuntimeOverride{
		Scope:     domain.ScopeProgram,
		Attribute: domain.AttrExecuteHostChecks, Value: "1", Author: "bob", UpdatedAt: now,
	}
	if err := src.UpsertRuntimeOverride(ctx, ov1); err != nil {
		t.Fatal(err)
	}
	if err := src.UpsertRuntimeOverride(ctx, ov2); err != nil {
		t.Fatal(err)
	}

	key1 := strings.Join([]string{string(ov1.Scope), ov1.HostName, ov1.ServiceDesc, ov1.ContactName, string(ov1.Attribute)}, "\x00")
	raw1, ok, err := src.ExportRecord(memory.KindOverride, key1)
	if err != nil || !ok || len(raw1) == 0 {
		t.Fatalf("ExportRecord(KindOverride, key1): ok=%v len=%d err=%v", ok, len(raw1), err)
	}
	if _, okMissing, err := src.ExportRecord(memory.KindOverride, "object\x00missing\x00HTTP\x00\x00notifications"); err != nil || okMissing {
		t.Fatalf("ExportRecord missing override expected ok=false, got ok=%v err=%v", okMissing, err)
	}
	if _, okMalformed, err := src.ExportRecord(memory.KindOverride, "not-a-5-part-key"); err == nil || okMalformed {
		t.Fatalf("ExportRecord malformed override key expected error and ok=false, got ok=%v err=%v", okMalformed, err)
	}

	dst := memory.New()
	defer dst.Close()
	if err := dst.ImportRecord(memory.KindOverride, key1, raw1); err != nil {
		t.Fatalf("ImportRecord(KindOverride): %v", err)
	}
	got, err := dst.ListObjectOverrides(ctx, []string{"web-01"})
	if err != nil || len(got) != 1 || got[0].HostName != "web-01" || got[0].ServiceDesc != "HTTP" || got[0].Value != "0" {
		t.Fatalf("imported override mismatch: %+v err=%v", got, err)
	}
}

func TestMemoryStore_PerfdataLargeCapEvictionAndIndexedQueries(t *testing.T) {
	ctx := context.Background()
	st := memory.NewWithOptions(memory.Options{
		DisableOutputCodec: true,
		MaxPerfdataPoints:  2000,
		MaxHourlyBuckets:   1000,
	})
	defer st.Close()

	// Insert 6,000 points (>4096 sampling threshold) across 10 services spanning 48 hours.
	now := time.Now().UTC().Truncate(time.Hour)
	pts := make([]domain.PerfdataPoint, 0, 6000)
	for i := range 6000 {
		svcIdx := i % 10
		ts := now.Add(-48*time.Hour + time.Duration(i)*25*time.Second)
		pts = append(pts, domain.PerfdataPoint{
			Time:        ts,
			HostName:    fmt.Sprintf("h-%02d", svcIdx),
			ServiceDesc: "CPU",
			Metric:      fmt.Sprintf("m_%d", i%3),
			Value:       float64(i),
			UOM:         "%",
		})
	}
	if err := st.InsertPerfdata(ctx, pts); err != nil {
		t.Fatalf("InsertPerfdata 6000 pts: %v", err)
	}
	stats, err := st.GetRetentionStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.PerfdataRows > 2000 || stats.PerfdataRows < 1000 {
		t.Fatalf("expected PerfdataRows trimmed to <= 2000 (around cap), got %d", stats.PerfdataRows)
	}

	// Verify ServiceKey-indexed ListPerfdataMetrics only returns metrics for the queried service.
	metrics, err := st.ListPerfdataMetrics(ctx, "h-03", "CPU")
	if err != nil || len(metrics) != 3 {
		t.Fatalf("ListPerfdataMetrics(h-03, CPU) = %v err=%v", metrics, err)
	}
	if none, err := st.ListPerfdataMetrics(ctx, "h-99", "CPU"); err != nil || len(none) != 0 {
		t.Fatalf("ListPerfdataMetrics missing service expected empty, got %v err=%v", none, err)
	}

	// Verify ServiceKey-indexed hourly rollup queries (>24h).
	pol := store.DefaultRetentionPolicy()
	pol.PerfdataDays = 30
	pol.HourlyRollupDays = 90
	pol.BackfillRollups = true
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}
	hourly, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "h-03", ServiceDesc: "CPU", Metric: "m_0",
		From: now.Add(-50 * time.Hour), To: now.Add(time.Hour),
	})
	if err != nil || len(hourly) == 0 {
		t.Fatalf("QueryPerfdata >24h hourly for h-03/CPU/m_0 returned len=%d err=%v", len(hourly), err)
	}
}
