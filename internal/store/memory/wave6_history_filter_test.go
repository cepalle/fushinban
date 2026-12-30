// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestWave6HistoryFilterBoundsStateAndType(t *testing.T) {
	ctx := context.Background()
	st := New()
	defer st.Close()

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	entries := []domain.StateHistoryEntry{
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "WARNING", StateType: domain.StateSoft, Attempt: 1, Output: "slow", OccurredAt: base},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateSoft, Attempt: 2, Output: "timeout", OccurredAt: base.Add(5 * time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateHard, Attempt: 3, Output: "down", OccurredAt: base.Add(10 * time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "OK", StateType: domain.StateHard, Attempt: 1, Output: "recovered", OccurredAt: base.Add(15 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "db-1", State: "DOWN", StateType: domain.StateHard, Attempt: 3, Output: "unreachable", OccurredAt: base.Add(20 * time.Minute)},
	}
	for _, e := range entries {
		if err := st.AppendStateHistory(ctx, e); err != nil {
			t.Fatalf("AppendStateHistory: %v", err)
		}
	}

	// Inclusive From / To bounds (including non-UTC location).
	cet := time.FixedZone("CET", 3600)
	from := base.Add(5 * time.Minute).In(cet)
	to := base.Add(15 * time.Minute)
	got, err := st.ListStateHistory(ctx, store.HistoryFilter{From: &from, To: &to})
	if err != nil {
		t.Fatalf("ListStateHistory window: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 rows in [5m,15m], got %d: %+v", len(got), got)
	}
	if got[0].Output != "recovered" || got[1].Output != "down" || got[2].Output != "timeout" {
		t.Fatalf("unexpected window ordering: %+v", got)
	}

	// Zero time pointers are ignored.
	zero := time.Time{}
	all, err := st.ListStateHistory(ctx, store.HistoryFilter{From: &zero, To: &zero})
	if err != nil || len(all) != 5 {
		t.Fatalf("expected 5 rows with zero bounds, got %d err=%v", len(all), err)
	}

	// Case-insensitive State filter.
	crits, err := st.ListStateHistory(ctx, store.HistoryFilter{State: "  critical  "})
	if err != nil || len(crits) != 2 {
		t.Fatalf("expected 2 CRITICAL rows, got %d err=%v", len(crits), err)
	}

	// Case-insensitive StateType filter.
	softs, err := st.ListStateHistory(ctx, store.HistoryFilter{StateType: "SoFt"})
	if err != nil || len(softs) != 2 {
		t.Fatalf("expected 2 SOFT rows, got %d err=%v", len(softs), err)
	}
	hards, err := st.ListStateHistory(ctx, store.HistoryFilter{StateType: "HARD", State: "critical"})
	if err != nil || len(hards) != 1 || hards[0].Output != "down" {
		t.Fatalf("expected 1 HARD CRITICAL row (down), got %+v err=%v", hards, err)
	}

	// Invalid StateType returns no rows.
	bogus, err := st.ListStateHistory(ctx, store.HistoryFilter{StateType: "invalid"})
	if err != nil || len(bogus) != 0 {
		t.Fatalf("expected 0 rows for invalid StateType, got %d err=%v", len(bogus), err)
	}

	// Keyset pagination preserves filters across pages.
	p1, cur1, err := st.ListStateHistoryKeyset(ctx, store.HistoryFilter{
		HostName: "web-1",
		From:     &from,
		To:       &to,
		Limit:    2,
	})
	if err != nil || len(p1) != 2 || cur1 == "" {
		t.Fatalf("keyset page1 mismatch: len=%d cur=%q err=%v", len(p1), cur1, err)
	}
	p2, cur2, err := st.ListStateHistoryKeyset(ctx, store.HistoryFilter{
		HostName: "web-1",
		From:     &from,
		To:       &to,
		Cursor:   cur1,
		Limit:    2,
	})
	if err != nil || len(p2) != 1 || cur2 != "" || p2[0].Output != "timeout" {
		t.Fatalf("keyset page2 mismatch: %+v cur=%q err=%v", p2, cur2, err)
	}
}

func TestWave6NotificationAndAuditFilters(t *testing.T) {
	ctx := context.Background()
	st := New()
	defer st.Close()

	base := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	notifs := []store.NotificationLogEntry{
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", NotificationType: "PROBLEM", State: "WARNING", ContactName: "alice", Output: "slow", OccurredAt: base},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", NotificationType: "PROBLEM", State: "CRITICAL", ContactName: "alice", Output: "down", OccurredAt: base.Add(10 * time.Minute)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", NotificationType: "RECOVERY", State: "OK", ContactName: "bob", Output: "ok", OccurredAt: base.Add(20 * time.Minute)},
	}
	for _, n := range notifs {
		if err := st.AppendNotification(ctx, n); err != nil {
			t.Fatalf("AppendNotification: %v", err)
		}
	}

	from := base.Add(5 * time.Minute)
	to := base.Add(20 * time.Minute)
	got, err := st.ListNotifications(ctx, store.HistoryFilter{From: &from, To: &to, State: "critical"})
	if err != nil || len(got) != 1 || got[0].Output != "down" {
		t.Fatalf("expected 1 CRITICAL notification in window, got %+v err=%v", got, err)
	}

	p1, cur, err := st.ListNotificationsKeyset(ctx, store.HistoryFilter{From: &from, To: &to, Limit: 1})
	if err != nil || len(p1) != 1 || cur == "" || p1[0].Output != "ok" {
		t.Fatalf("notif keyset page1 mismatch: %+v cur=%q err=%v", p1, cur, err)
	}
	p2, cur2, err := st.ListNotificationsKeyset(ctx, store.HistoryFilter{From: &from, To: &to, Cursor: cur, Limit: 1})
	if err != nil || len(p2) != 1 || cur2 != "" || p2[0].Output != "down" {
		t.Fatalf("notif keyset page2 mismatch: %+v cur=%q err=%v", p2, cur2, err)
	}

	// Audit From/To bounds.
	before := time.Now().UTC().Add(-time.Second)
	if err := st.AppendAudit(ctx, "alice", "ack", "web-1", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	after := time.Now().UTC().Add(time.Second)
	inRange, err := st.ListAudit(ctx, store.HistoryFilter{From: &before, To: &after})
	if err != nil || len(inRange) != 1 {
		t.Fatalf("expected 1 audit row in range, got %d err=%v", len(inRange), err)
	}
	future := after.Add(time.Minute)
	none, err := st.ListAudit(ctx, store.HistoryFilter{From: &future})
	if err != nil || len(none) != 0 {
		t.Fatalf("expected 0 audit rows in future, got %d err=%v", len(none), err)
	}
}
