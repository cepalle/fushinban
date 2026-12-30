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

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/storetest"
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
