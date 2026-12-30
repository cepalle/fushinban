// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestMemoryStore_OutboxOrderCapShrinkAndSparseMapShrink(t *testing.T) {
	ctx := context.Background()
	st := NewWithOptions(Options{DisableOutputCodec: true})
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	oldTime := now.Add(-40 * 24 * time.Hour)
	owner := domain.AlertOwner{ID: "sched/1", LeaderEpoch: 1, SchedulerEpoch: 1}
	if _, err := st.TakeOverAlerts(ctx, owner, map[string]int64{"shrink-h": 0}); err != nil {
		t.Fatal(err)
	}

	const oldCount = 200
	for i := range oldCount {
		id := fmt.Sprintf("old-%03d", i)
		entry := store.OutboxEntry{
			ID:             id,
			IdempotencyKey: "ik-" + id,
			SchedulerName:  "sched",
			MaxAttempts:    2,
			CreatedAt:      oldTime.Add(time.Duration(i) * time.Second),
			UpdatedAt:      oldTime.Add(time.Duration(i) * time.Second),
			Request: domain.NotificationRequest{
				ID: id, ObjectType: domain.ObjectHost, HostName: "shrink-h",
				NotificationType: domain.NotificationProblem, State: "DOWN", ContactName: "ops",
			},
		}
		if err := st.EnqueueOutbox(ctx, owner.ID, entry); err != nil {
			t.Fatalf("EnqueueOutbox %s: %v", id, err)
		}
		if err := st.MarkOutboxDelivered(ctx, id); err != nil {
			t.Fatalf("MarkOutboxDelivered %s: %v", id, err)
		}
	}
	// Backdate UpdatedAt on closed entries so pruneOutboxLocked drops them.
	st.outboxMu.Lock()
	for id, e := range st.outbox {
		e.UpdatedAt = oldTime
		st.outbox[id] = e
	}
	st.outboxMu.Unlock()

	// Keep 2 recent open alerts so outboxOrder shrinks to length 2 (not nil).
	for i := range 2 {
		id := fmt.Sprintf("keep-%d", i)
		if err := st.EnqueueOutbox(ctx, owner.ID, store.OutboxEntry{
			ID:             id,
			IdempotencyKey: "ik-" + id,
			SchedulerName:  "sched",
			MaxAttempts:    2,
			CreatedAt:      now.Add(time.Duration(i) * time.Second),
			Request: domain.NotificationRequest{
				ID: id, ObjectType: domain.ObjectHost, HostName: "shrink-h",
				NotificationType: domain.NotificationProblem, State: "DOWN", ContactName: "ops",
			},
		}); err != nil {
			t.Fatalf("EnqueueOutbox %s: %v", id, err)
		}
	}

	st.outboxMu.RLock()
	capBefore := cap(st.outboxOrder)
	st.outboxMu.RUnlock()
	if capBefore < oldCount {
		t.Fatalf("expected cap(outboxOrder) >= %d before maintenance, got %d", oldCount, capBefore)
	}

	pol := store.DefaultRetentionPolicy()
	pol.NotificationDays = 30
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}

	st.outboxMu.RLock()
	lenAfter := len(st.outboxOrder)
	capAfter := cap(st.outboxOrder)
	peakAfter := st.peakOutbox
	st.outboxMu.RUnlock()
	if lenAfter != 2 {
		t.Fatalf("expected len(outboxOrder)=2 after prune, got %d", lenAfter)
	}
	if capAfter >= capBefore/2 {
		t.Fatalf("expected cap(outboxOrder) to shrink significantly: before=%d after=%d", capBefore, capAfter)
	}
	if peakAfter != 2 {
		t.Fatalf("expected shrinkMapIfSparse to reallocate st.outbox and reset peakOutbox to 2, got %d", peakAfter)
	}
}
