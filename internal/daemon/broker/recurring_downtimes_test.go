// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestReconcileRecurringDowntimes_IdempotentAcrossRestartsAndCancelledStaysCancelled(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC)
	sched := domain.RecurringDowntime{
		ID:              "rd-nightly",
		Name:            "Nightly Web Maintenance",
		TargetType:      domain.RecurringTargetHost,
		HostName:        "web-01",
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       2,
		StartMinute:     0,
		DurationMinutes: 120,
		Timezone:        "UTC",
		Fixed:           true,
		Comment:         "Nightly deploy window",
		Author:          "ops",
		Enabled:         true,
	}
	if err := st.UpsertRecurringDowntime(ctx, sched); err != nil {
		t.Fatalf("UpsertRecurringDowntime: %v", err)
	}

	b1, err := New(Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatalf("broker.New(b1): %v", err)
	}

	var sent []domain.ExternalCommand
	sendStub := func(_ context.Context, cmd domain.ExternalCommand) error {
		sent = append(sent, cmd)
		return nil
	}

	// First reconciliation materializes 2 windows in the 48h horizon.
	n, err := b1.ReconcileRecurringDowntimesOnce(ctx, now, sendStub)
	if err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	if n != 2 || len(sent) != 2 {
		t.Fatalf("expected 2 materialized windows, got n=%d sent=%d", n, len(sent))
	}
	id1 := downtime.OccurrenceID("rd-nightly", time.Date(2027, 7, 1, 2, 0, 0, 0, time.UTC))
	id2 := downtime.OccurrenceID("rd-nightly", time.Date(2027, 7, 2, 2, 0, 0, 0, time.UTC))
	if sent[0].TargetID != id1 || sent[1].TargetID != id2 {
		t.Fatalf("unexpected deterministic IDs: got [%s, %s], want [%s, %s]", sent[0].TargetID, sent[1].TargetID, id1, id2)
	}

	// Second run on the same broker produces 0 duplicates.
	n2, err := b1.ReconcileRecurringDowntimesOnce(ctx, now, sendStub)
	if err != nil || n2 != 0 || len(sent) != 2 {
		t.Fatalf("expected 0 duplicates on second run, got n=%d sent=%d err=%v", n2, len(sent), err)
	}

	// Cancel occurrence 1 in the store, then simulate a full broker restart (new Broker instance after lease expires/releases).
	_ = st.ReleaseLease(ctx, recurringDowntimeLeaseKey, b1.instanceID)
	dts, err := st.ListDowntimes(ctx, "web-01", "", false)
	if err != nil || len(dts) != 2 {
		t.Fatalf("expected 2 stored downtimes, got %d err=%v", len(dts), err)
	}
	for _, dt := range dts {
		if dt.ID == id1 {
			dt.Cancelled = true
			dt.Active = false
			if err := st.UpsertDowntime(ctx, dt); err != nil {
				t.Fatalf("cancel dt1: %v", err)
			}
		}
	}

	b2, err := New(Options{Name: "broker-2", Store: st})
	if err != nil {
		t.Fatalf("broker.New(b2): %v", err)
	}
	n3, err := b2.ReconcileRecurringDowntimesOnce(ctx, now, sendStub)
	if err != nil {
		t.Fatalf("restart reconcile: %v", err)
	}
	if n3 != 0 || len(sent) != 2 {
		t.Fatalf("expected 0 new commands after restart with cancelled occurrence, got n=%d sent=%d", n3, len(sent))
	}

	// Verify cancelled occurrence stayed cancelled!
	dtsAfter, err := st.ListDowntimes(ctx, "web-01", "", false)
	if err != nil {
		t.Fatalf("ListDowntimes after restart: %v", err)
	}
	foundCancelled := false
	for _, dt := range dtsAfter {
		if dt.ID == id1 {
			if !dt.Cancelled {
				t.Fatalf("cancelled occurrence %s was resurrected!", id1)
			}
			foundCancelled = true
		}
	}
	if !foundCancelled {
		t.Fatalf("cancelled occurrence %s missing from store", id1)
	}

	// Advance clock by 24h: occurrence 3 enters the 48h horizon and is materialized cleanly;
	// occurrences 1 (cancelled) and 2 (existing) are NOT duplicated.
	n4, err := b2.ReconcileRecurringDowntimesOnce(ctx, now.Add(24*time.Hour), sendStub)
	if err != nil {
		t.Fatalf("next day reconcile: %v", err)
	}
	id3 := downtime.OccurrenceID("rd-nightly", time.Date(2027, 7, 3, 2, 0, 0, 0, time.UTC))
	if n4 != 1 || len(sent) != 3 || sent[2].TargetID != id3 {
		t.Fatalf("expected 1 new occurrence (%s), got n=%d sent=%+v", id3, n4, sent)
	}
}

func TestReconcileRecurringDowntimes_LeaseContentionAndHostgroup(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "app-1", HostGroups: []string{"app"}, Realm: "eu", UpdatedAt: now})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "app-2", HostGroups: []string{"app"}, Realm: "eu", UpdatedAt: now})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "app-1", Description: "HTTP", Realm: "eu", UpdatedAt: now})
	_ = st.UpsertRecurringDowntime(ctx, domain.RecurringDowntime{
		ID:              "rd-app",
		Name:            "App Group Weekly",
		TargetType:      domain.RecurringTargetHostgroup,
		TargetName:      "app",
		IncludeServices: true,
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       4,
		StartMinute:     0,
		DurationMinutes: 60,
		Timezone:        "UTC",
		Fixed:           true,
		Comment:         "App maintenance",
		Author:          "admin",
		Enabled:         true,
	})

	b1, err := New(Options{Name: "broker-1", Store: st})
	if err != nil {
		t.Fatal(err)
	}
	b2, err := New(Options{Name: "broker-2", Store: st})
	if err != nil {
		t.Fatal(err)
	}

	// Hold lease on another broker -> b2 skips cleanly with 0 commands.
	if _, ok, err := st.AcquireOrRenewLease(ctx, recurringDowntimeLeaseKey, b1.instanceID, time.Minute); err != nil || !ok {
		t.Fatalf("acquire lease for b1: ok=%v err=%v", ok, err)
	}
	var b2Sent []domain.ExternalCommand
	n, err := b2.ReconcileRecurringDowntimesOnce(ctx, now, func(_ context.Context, cmd domain.ExternalCommand) error {
		b2Sent = append(b2Sent, cmd)
		return nil
	})
	if err != nil || n != 0 || len(b2Sent) != 0 {
		t.Fatalf("expected b2 to skip when b1 holds lease, got n=%d sent=%d err=%v", n, len(b2Sent), err)
	}

	// b1 runs and materializes 3 targets (app-1, app-2, app-1/HTTP) x 2 days = 6 downtimes.
	var b1Sent []domain.ExternalCommand
	n, err = b1.ReconcileRecurringDowntimesOnce(ctx, now, func(_ context.Context, cmd domain.ExternalCommand) error {
		b1Sent = append(b1Sent, cmd)
		return nil
	})
	if err != nil || n != 6 || len(b1Sent) != 6 {
		t.Fatalf("expected 6 materialized group downtimes, got n=%d sent=%d err=%v", n, len(b1Sent), err)
	}
}

// B1 regression: with >5,000 stored downtimes (exceeding DefaultMaxOperationalListRows),
// cancelled rec: rows MUST stay cancelled and MUST NOT be resurrected or re-sent across ticks or restarts.
func TestReconcileRecurringDowntimes_Over5000DowntimesNeverResurrectsCancelled(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC)
	sched := domain.RecurringDowntime{
		ID:              "rd-b1",
		Name:            "Nightly Patch",
		TargetType:      domain.RecurringTargetHost,
		HostName:        "web-01",
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       2,
		StartMinute:     0,
		DurationMinutes: 60,
		Timezone:        "UTC",
		Fixed:           true,
		Comment:         "Nightly patch",
		Author:          "ops",
		Enabled:         true,
	}
	if err := st.UpsertRecurringDowntime(ctx, sched); err != nil {
		t.Fatalf("UpsertRecurringDowntime: %v", err)
	}

	// Seed 5,200 far-future downtimes (> DefaultMaxOperationalListRows = 5,000) so any
	// capped ListDowntimes query would drop older/cancelled rows.
	for i := range 5200 {
		start := now.Add(time.Duration(72+i) * time.Hour)
		if err := st.UpsertDowntime(ctx, domain.Downtime{
			ID:         fmt.Sprintf("filler-dt-%05d", i),
			ObjectType: domain.ObjectHost,
			HostName:   fmt.Sprintf("filler-%05d", i),
			Author:     "ops",
			Comment:    "filler",
			StartTime:  start,
			EndTime:    start.Add(time.Hour),
			Fixed:      true,
			CreatedAt:  now,
		}); err != nil {
			t.Fatalf("seed filler downtime %d: %v", i, err)
		}
	}

	// Pre-store occurrence 1 as CANCELLED and occurrence 2 as ACTIVE.
	occ1Start := time.Date(2027, 7, 1, 2, 0, 0, 0, time.UTC)
	occ2Start := time.Date(2027, 7, 2, 2, 0, 0, 0, time.UTC)
	id1 := downtime.OccurrenceID("rd-b1", occ1Start)
	id2 := downtime.OccurrenceID("rd-b1", occ2Start)
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: id1, ObjectType: domain.ObjectHost, HostName: "web-01", Author: "ops",
		Comment: "cancelled by operator", StartTime: occ1Start, EndTime: occ1Start.Add(time.Hour),
		Fixed: true, Active: false, Cancelled: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("seed cancelled rec downtime: %v", err)
	}

	b, err := New(Options{Name: "broker-b1", Store: st})
	if err != nil {
		t.Fatal(err)
	}
	var sent []domain.ExternalCommand
	n, err := b.ReconcileRecurringDowntimesOnce(ctx, now, func(_ context.Context, cmd domain.ExternalCommand) error {
		sent = append(sent, cmd)
		return nil
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Only occ2 should be materialized; cancelled occ1 MUST NOT be re-sent!
	if n != 1 || len(sent) != 1 || sent[0].TargetID != id2 {
		t.Fatalf("expected only occ2 (%s) materialized, got n=%d sent=%+v", id2, n, sent)
	}

	// Simulate fresh Broker restart and re-run: 0 commands sent, occ1 remains Cancelled=true!
	_ = st.ReleaseLease(ctx, recurringDowntimeLeaseKey, b.instanceID)
	b2, err := New(Options{Name: "broker-b1-restart", Store: st})
	if err != nil {
		t.Fatal(err)
	}
	n2, err := b2.ReconcileRecurringDowntimesOnce(ctx, now, func(_ context.Context, cmd domain.ExternalCommand) error {
		sent = append(sent, cmd)
		return nil
	})
	if err != nil || n2 != 0 || len(sent) != 1 {
		t.Fatalf("expected 0 re-sent commands after restart with >5000 downtimes, got n=%d sent=%d err=%v", n2, len(sent), err)
	}

	got, err := st.GetDowntimesByIDs(ctx, []string{id1, id2})
	if err != nil {
		t.Fatalf("GetDowntimesByIDs: %v", err)
	}
	if !got[id1].Cancelled {
		t.Fatalf("cancelled recurring downtime %s was resurrected with >5000 stored downtimes!", id1)
	}
	if got[id2].Cancelled {
		t.Fatalf("active recurring downtime %s unexpectedly cancelled", id2)
	}
}

type inventoryCountingStore struct {
	store.Store
	listHosts    atomic.Int64
	listServices atomic.Int64
}

func (c *inventoryCountingStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	c.listHosts.Add(1)
	return c.Store.ListHosts(ctx, f)
}

func (c *inventoryCountingStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	c.listServices.Add(1)
	return c.Store.ListServices(ctx, f)
}

// M4 regression: 60s reconciler ticks MUST NOT load full host/service inventory when
// no group/realm window is due or when due windows are already settled.
func TestReconcileRecurringDowntimes_SkipsInventoryWhenNoDueUnsettledGroupWindow(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()
	st := &inventoryCountingStore{Store: base}

	// 2027-07-06 is Tuesday. Schedule is weekly Sunday (weekday 0) 02:00 UTC -> 5 days away (outside 48h horizon).
	tuesday := time.Date(2027, 7, 6, 10, 0, 0, 0, time.UTC)
	_ = base.UpsertHostStatus(ctx, domain.HostStatus{Name: "app-1", HostGroups: []string{"app"}, UpdatedAt: tuesday})
	_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "app-1", Description: "HTTP", UpdatedAt: tuesday})
	_ = base.UpsertRecurringDowntime(ctx, domain.RecurringDowntime{
		ID:              "rd-sunday",
		Name:            "Sunday Group Window",
		TargetType:      domain.RecurringTargetHostgroup,
		TargetName:      "app",
		IncludeServices: true,
		ScheduleKind:    domain.ScheduleKindWeekly,
		Weekdays:        []int{0}, // Sunday only
		StartHour:       2,
		StartMinute:     0,
		DurationMinutes: 60,
		Timezone:        "UTC",
		Fixed:           true,
		Enabled:         true,
	})

	b, err := New(Options{Name: "broker-m4", Store: st})
	if err != nil {
		t.Fatal(err)
	}
	var sent []domain.ExternalCommand
	sendStub := func(_ context.Context, cmd domain.ExternalCommand) error {
		sent = append(sent, cmd)
		return nil
	}

	// Tick on Tuesday: zero due windows -> MUST NOT call ListHosts or ListServices!
	if n, err := b.ReconcileRecurringDowntimesOnce(ctx, tuesday, sendStub); err != nil || n != 0 {
		t.Fatalf("tuesday reconcile: n=%d err=%v", n, err)
	}
	if st.listHosts.Load() != 0 || st.listServices.Load() != 0 {
		t.Fatalf("expected 0 inventory loads when no window is due, got hosts=%d svcs=%d", st.listHosts.Load(), st.listServices.Load())
	}

	// Advance to Saturday 2027-07-10 10:00 UTC -> Sunday 02:00 is 16h away (due!).
	saturday := time.Date(2027, 7, 10, 10, 0, 0, 0, time.UTC)
	if n, err := b.ReconcileRecurringDowntimesOnce(ctx, saturday, sendStub); err != nil || n != 2 {
		t.Fatalf("saturday first reconcile: n=%d err=%v (want 2)", n, err)
	}
	if st.listHosts.Load() != 1 || st.listServices.Load() != 1 {
		t.Fatalf("expected exactly 1 inventory load on first due tick, got hosts=%d svcs=%d", st.listHosts.Load(), st.listServices.Load())
	}

	// Subsequent 60s tick (Saturday 10:01 UTC): Sunday window already settled -> ZERO extra inventory loads!
	if n, err := b.ReconcileRecurringDowntimesOnce(ctx, saturday.Add(time.Minute), sendStub); err != nil || n != 0 {
		t.Fatalf("saturday second reconcile: n=%d err=%v", n, err)
	}
	if st.listHosts.Load() != 1 || st.listServices.Load() != 1 {
		t.Fatalf("expected 0 extra inventory loads on settled tick, got hosts=%d svcs=%d", st.listHosts.Load(), st.listServices.Load())
	}
}

// H4 + M1 regression: materializer logs exact total vs cap when a group grows past 5,000 targets,
// and TriggerRecurringDowntimeAsync never blocks even while recurringMu is held.
func TestReconcileRecurringDowntimes_TruncationWarningAndAsyncNonBlocking(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxRecurringMaterializeTargets + 3 {
		_ = st.UpsertHostStatus(ctx, domain.HostStatus{
			Name:       fmt.Sprintf("huge-host-%05d", i),
			HostGroups: []string{"oversized"},
			UpdatedAt:  now,
		})
	}
	_ = st.UpsertRecurringDowntime(ctx, domain.RecurringDowntime{
		ID:              "rd-oversized",
		Name:            "Oversized Group",
		TargetType:      domain.RecurringTargetHostgroup,
		TargetName:      "oversized",
		ScheduleKind:    domain.ScheduleKindWeekly,
		Weekdays:        []int{4}, // 2027-07-01 is Thursday -> 1 window in 48h
		StartHour:       2,
		StartMinute:     0,
		DurationMinutes: 60,
		Timezone:        "UTC",
		Fixed:           true,
		Enabled:         true,
	})

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	b, err := New(Options{Name: "broker-h4", Store: st, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}

	// Verify TriggerRecurringDowntimeAsync does not block even when recurringMu is held.
	b.recurringMu.Lock()
	done := make(chan struct{})
	go func() {
		b.TriggerRecurringDowntimeAsync()
		b.TriggerRecurringDowntimeAsync() // second call while buffered channel is full must also not block
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		b.recurringMu.Unlock()
		t.Fatal("TriggerRecurringDowntimeAsync blocked while recurringMu was held")
	}
	b.recurringMu.Unlock()

	var sentCount int
	n, err := b.ReconcileRecurringDowntimesOnce(ctx, now, func(_ context.Context, _ domain.ExternalCommand) error {
		sentCount++
		return nil
	})
	if err != nil {
		t.Fatalf("reconcile oversized: %v", err)
	}
	if n != maxRecurringMaterializeTargets || sentCount != maxRecurringMaterializeTargets {
		t.Fatalf("expected %d capped commands, got n=%d sent=%d", maxRecurringMaterializeTargets, n, sentCount)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "total_targets=5003") || !strings.Contains(logs, "cap=5000") {
		t.Fatalf("expected warning log with exact total_targets=5003 and cap=5000, got: %s", logs)
	}
}
