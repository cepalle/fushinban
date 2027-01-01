// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func TestEventCursorCodec(t *testing.T) {
	tests := []struct {
		name    string
		cur     eventConsoleCursor
		wantEmp bool
	}{
		{name: "empty both cursors encodes empty", cur: eventConsoleCursor{Page: 2}, wantEmp: true},
		{name: "hist only", cur: eventConsoleCursor{HistCursor: "h1", Page: 1}},
		{name: "notif only", cur: eventConsoleCursor{NotifCursor: "n1", Page: 1}},
		{name: "both cursors", cur: eventConsoleCursor{HistCursor: "h2", NotifCursor: "n2", Page: 3}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enc := encodeEventCursor(tc.cur)
			if tc.wantEmp {
				if enc != "" {
					t.Fatalf("expected empty cursor, got %q", enc)
				}
				return
			}
			got, err := decodeEventCursor("  " + enc + "  ")
			if err != nil {
				t.Fatalf("decodeEventCursor failed: %v", err)
			}
			if got != tc.cur {
				t.Fatalf("round-trip mismatch: got %+v, want %+v", got, tc.cur)
			}
		})
	}

	if got, err := decodeEventCursor("   "); err != nil || got != (eventConsoleCursor{}) {
		t.Fatalf("blank cursor should decode to zero value, got %+v err=%v", got, err)
	}
	for _, bad := range []string{"!!!not-base64!!!", "bm90LWpzb24"} {
		if _, err := decodeEventCursor(bad); err == nil {
			t.Errorf("expected error for malformed cursor %q", bad)
		}
	}
}

func TestEventMatchesFilter(t *testing.T) {
	ev := ConsoleEvent{
		HostName:    "Web-01",
		ServiceDesc: "HTTPS",
		State:       "CRITICAL",
		Realm:       "EU-West",
		Message:     "TLS certificate expires in 2d",
	}
	tests := []struct {
		name  string
		state string
		q     string
		want  bool
	}{
		{"empty filters match", "", "", true},
		{"matching state case-insensitive", "critical", "", true},
		{"non-matching state", "WARNING", "", false},
		{"query matches host", "", "web-01", true},
		{"query matches service", "", "https", true},
		{"query matches message", "", "certificate", true},
		{"query matches state", "", "crit", true},
		{"query matches realm", "", "eu-west", true},
		{"query miss", "", "postgres", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := eventMatchesFilter(ev, tc.state, tc.q); got != tc.want {
				t.Errorf("eventMatchesFilter(state=%q, q=%q) = %v, want %v", tc.state, tc.q, got, tc.want)
			}
		})
	}
}

func TestCutCursor(t *testing.T) {
	ts1 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	ts2 := time.Date(2027, 1, 1, 9, 59, 0, 0, time.UTC)
	left := []consoleHistoryEvent{
		{ConsoleEvent: ConsoleEvent{Kind: "notification", ID: "notif:40"}, pos: store.HistoryCursor{OccurredAt: ts1, ID: 40}},
		{ConsoleEvent: ConsoleEvent{Kind: "state_change", ID: "hist:12"}, pos: store.HistoryCursor{OccurredAt: ts2, ID: 12}},
		{ConsoleEvent: ConsoleEvent{Kind: "state_change", ID: "hist:11"}, pos: store.HistoryCursor{OccurredAt: ts2, ID: 11}},
	}

	histCur := "orig-hist"
	notifCur := "orig-notif"
	otherCur := "unchanged"

	cutCursor(left, "state_change", &histCur)
	cutCursor(left, "notification", &notifCur)
	cutCursor(left, "problem", &otherCur)

	gotHist, err := store.DecodeHistoryCursor(histCur)
	if err != nil {
		t.Fatalf("decode hist cursor: %v", err)
	}
	if !gotHist.OccurredAt.Equal(ts2) || gotHist.ID != 13 {
		t.Fatalf("hist cursor cutback = %+v, want {ts2, ID:13}", gotHist)
	}
	gotNotif, err := store.DecodeHistoryCursor(notifCur)
	if err != nil {
		t.Fatalf("decode notif cursor: %v", err)
	}
	if !gotNotif.OccurredAt.Equal(ts1) || gotNotif.ID != 41 {
		t.Fatalf("notif cursor cutback = %+v, want {ts1, ID:41}", gotNotif)
	}
	if otherCur != "unchanged" {
		t.Fatalf("non-matching kind should leave cursor unchanged, got %q", otherCur)
	}
}

func TestBuildProblemConsoleEvents(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	started := now.Add(-2 * time.Hour)
	checked := now.Add(-5 * time.Minute)

	problems := []store.ProblemSummary{
		{
			ObjectType: domain.ObjectHost, HostName: "db-01", State: "down", StateType: domain.StateHard,
			Realm: "prod", Output: "CRITICAL password=TopSecretDB", EffectiveBusinessImpact: 5,
			ProblemStartedAt: &started, LastCheck: &checked,
		},
		{
			ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", State: "critical", StateType: domain.StateHard,
			Realm: "prod", Output: "502 bad gateway", EffectiveBusinessImpact: 5,
			LastCheck: &checked, Acknowledged: true,
		},
		{
			ObjectType: domain.ObjectService, HostName: "cache-01", ServiceDesc: "Redis", State: "warning", StateType: domain.StateHard,
			Realm: "staging", Output: "high memory", EffectiveBusinessImpact: 2,
			InDowntime: true,
		},
	}

	// Default admin order: impact 5 first, newest occurredAt first (web-01 checked > db-01 started), then impact 2 (now fallback).
	all := buildProblemConsoleEvents(problems, EventConsoleFilter{}, "admin", now)
	if len(all) != 3 {
		t.Fatalf("got %d events, want 3", len(all))
	}
	if all[0].HostName != "web-01" || !all[0].OccurredAt.Equal(checked) {
		t.Errorf("all[0] = %+v, want web-01 at %v", all[0], checked)
	}
	if all[1].HostName != "db-01" || !all[1].OccurredAt.Equal(started) || !strings.Contains(all[1].Message, "TopSecretDB") {
		t.Errorf("all[1] = %+v, want db-01 at %v with raw message", all[1], started)
	}
	if all[2].HostName != "cache-01" || !all[2].OccurredAt.Equal(now) {
		t.Errorf("all[2] = %+v, want cache-01 falling back to now %v", all[2], now)
	}

	// UnhandledOnly excludes acknowledged & in-downtime problems.
	unhandled := buildProblemConsoleEvents(problems, EventConsoleFilter{UnhandledOnly: true}, "admin", now)
	if len(unhandled) != 1 || unhandled[0].HostName != "db-01" {
		t.Fatalf("unhandledOnly expected only db-01, got %+v", unhandled)
	}

	// Realm + state filter.
	staging := buildProblemConsoleEvents(problems, EventConsoleFilter{Realm: "STAGING", State: "WARNING"}, "admin", now)
	if len(staging) != 1 || staging[0].HostName != "cache-01" {
		t.Fatalf("staging filter expected only cache-01, got %+v", staging)
	}

	// Viewer redaction prevents blind secret oracle via ?q=TopSecretDB.
	viewerOracle := buildProblemConsoleEvents(problems, EventConsoleFilter{Query: "TopSecretDB"}, "viewer", now)
	if len(viewerOracle) != 0 {
		t.Fatalf("viewer secret query must return 0 events, got %+v", viewerOracle)
	}
	adminSearch := buildProblemConsoleEvents(problems, EventConsoleFilter{Query: "TopSecretDB"}, "admin", now)
	if len(adminSearch) != 1 || adminSearch[0].HostName != "db-01" {
		t.Fatalf("admin search should match db-01, got %+v", adminSearch)
	}
}

func TestMergeConsoleHistoryPage(t *testing.T) {
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("dual-stream merge stability and keyset cursor cutback", func(t *testing.T) {
		hist := []domain.StateHistoryEntry{
			{ID: 100, ObjectType: domain.ObjectHost, HostName: "h1", State: "down", StateType: domain.StateHard, Output: "out1", OccurredAt: base.Add(-1 * time.Second)},
			{ID: 99, ObjectType: domain.ObjectHost, HostName: "h1", State: "up", StateType: domain.StateHard, Output: "out2", OccurredAt: base.Add(-3 * time.Second)},
			{ID: 98, ObjectType: domain.ObjectHost, HostName: "h1", State: "down", StateType: domain.StateHard, Output: "out3", OccurredAt: base.Add(-3 * time.Second)},
		}
		notifs := []store.NotificationLogEntry{
			{ID: 50, ObjectType: domain.ObjectHost, HostName: "h1", State: "down", NotificationType: "PROBLEM", ContactName: "alice", Output: "alert", OccurredAt: base.Add(-2 * time.Second)},
			{ID: 49, ObjectType: domain.ObjectHost, HostName: "h1", State: "up", NotificationType: "RECOVERY", ContactName: "alice", Output: "ok", OccurredAt: base.Add(-4 * time.Second)},
		}

		events, nextCur := mergeConsoleHistoryPage(
			hist, notifs,
			eventConsoleCursor{HistCursor: "db-hist-next", NotifCursor: "db-notif-next", Page: 1},
			true,
			"admin",
			EventConsoleFilter{Limit: 3},
		)
		wantIDs := []string{"hist:100", "notif:50", "hist:99"}
		if len(events) != len(wantIDs) {
			t.Fatalf("got %d events, want %d: %+v", len(events), len(wantIDs), events)
		}
		for i, id := range wantIDs {
			if events[i].ID != id {
				t.Errorf("events[%d].ID = %q, want %q", i, events[i].ID, id)
			}
		}

		// Omitted events were hist:98 (ID 98 -> cursor ID 99) and notif:49 (ID 49 -> cursor ID 50).
		hc, err := store.DecodeHistoryCursor(nextCur.HistCursor)
		if err != nil || hc.ID != 99 || !hc.OccurredAt.Equal(base.Add(-3*time.Second)) {
			t.Fatalf("unexpected cut hist cursor: %+v err=%v", hc, err)
		}
		nc, err := store.DecodeHistoryCursor(nextCur.NotifCursor)
		if err != nil || nc.ID != 50 || !nc.OccurredAt.Equal(base.Add(-4*time.Second)) {
			t.Fatalf("unexpected cut notif cursor: %+v err=%v", nc, err)
		}
	})

	t.Run("non-keyset store preserves cursors on truncation", func(t *testing.T) {
		hist := []domain.StateHistoryEntry{
			{ID: 10, ObjectType: domain.ObjectHost, HostName: "h1", State: "down", OccurredAt: base},
			{ID: 9, ObjectType: domain.ObjectHost, HostName: "h1", State: "up", OccurredAt: base.Add(-time.Second)},
		}
		events, nextCur := mergeConsoleHistoryPage(
			hist, nil,
			eventConsoleCursor{Page: 1},
			false,
			"admin",
			EventConsoleFilter{Limit: 1},
		)
		if len(events) != 1 || nextCur.HistCursor != "" || nextCur.NotifCursor != "" {
			t.Fatalf("expected non-keyset truncation to leave cursors empty, got len=%d cur=%+v", len(events), nextCur)
		}
	})

	t.Run("viewer redaction blocks secret query oracle in history and notifications", func(t *testing.T) {
		// Simulate rows returned by DB matching Query="SuperSecret" prior to role redaction.
		hist := []domain.StateHistoryEntry{
			{ID: 1, ObjectType: domain.ObjectHost, HostName: "db-01", State: "DOWN", Output: "fail password=SuperSecretHist", OccurredAt: base},
		}
		notifs := []store.NotificationLogEntry{
			{ID: 1, ObjectType: domain.ObjectHost, HostName: "db-01", State: "DOWN", NotificationType: "PROBLEM", ContactName: "oncall", Output: "token=SuperSecretNotif", OccurredAt: base.Add(-2 * time.Second)},
		}

		viewerSecret, _ := mergeConsoleHistoryPage(hist, notifs, eventConsoleCursor{Page: 1}, false, "viewer", EventConsoleFilter{Query: "SuperSecret", Limit: 10})
		if len(viewerSecret) != 0 {
			t.Fatalf("viewer secret search must return 0 events, got %+v", viewerSecret)
		}
		viewerVisible, _ := mergeConsoleHistoryPage(hist, notifs, eventConsoleCursor{Page: 1}, false, "viewer", EventConsoleFilter{Query: "db-01", Limit: 10})
		if len(viewerVisible) != 2 {
			t.Fatalf("viewer visible host search expected 2 redacted events, got %+v", viewerVisible)
		}
		for _, ev := range viewerVisible {
			if strings.Contains(ev.Message, "SuperSecret") {
				t.Fatalf("viewer event leaked secret: %+v", ev)
			}
		}
		adminSecret, _ := mergeConsoleHistoryPage(hist, notifs, eventConsoleCursor{Page: 1}, false, "admin", EventConsoleFilter{Query: "SuperSecret", Limit: 10})
		if len(adminSecret) != 2 {
			t.Fatalf("admin search expected 2 unredacted events, got %+v", adminSecret)
		}
		if !strings.Contains(adminSecret[0].Message, "SuperSecretHist") || !strings.Contains(adminSecret[1].Message, "SuperSecretNotif") {
			t.Fatalf("admin events should remain unredacted: %+v", adminSecret)
		}
	})
}
