// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func TestFoldJournalLines(t *testing.T) {
	mustEncode := func(recs ...journalRecord) []byte {
		b, err := encodeJournalRecords(recs)
		if err != nil {
			t.Fatalf("encodeJournalRecords: %v", err)
		}
		return b
	}

	hostSt := &domain.HostStatus{Name: "h1", State: domain.HostDown}
	svcSt := &domain.ServiceStatus{HostName: "h1", Description: "HTTP", State: domain.ServiceCritical}

	tests := []struct {
		name        string
		data        []byte
		wantIDs     []string
		wantStatus  map[string]string
		wantError   map[string]string
		wantAttempt map[string]int
		wantTorn    bool
		wantCorrupt int
		check       func(t *testing.T, recs []journalRecord)
	}{
		{
			name: "empty input",
			data: nil,
		},
		{
			name: "blank lines only",
			data: []byte("\n   \n\t\n"),
		},
		{
			name: "dispatch and outcome folding preserves first-dispatch order and ignores stale attempts",
			data: mustEncode(
				journalRecord{Dispatch: &domain.OutboxEntry{ID: "a1", Attempts: 1}},
				journalRecord{Dispatch: &domain.OutboxEntry{ID: "a2", Attempts: 2}},
				journalRecord{ID: "a2", Status: domain.OutboxDelivered, Attempt: 1}, // stale attempt < 2 -> ignored
				journalRecord{ID: "a1", Status: domain.OutboxDelivered, Attempt: 1},
				journalRecord{ID: "unknown", Status: domain.OutboxDelivered, Attempt: 1}, // no prior dispatch -> ignored
				journalRecord{ID: "a2", Status: domain.OutboxPending, Attempt: 2, Error: "smtp 421"},
			),
			wantIDs:     []string{"a1", "a2"},
			wantStatus:  map[string]string{"a1": domain.OutboxDelivered, "a2": domain.OutboxPending},
			wantError:   map[string]string{"a1": "", "a2": "smtp 421"},
			wantAttempt: map[string]int{"a1": 1, "a2": 2},
		},
		{
			name: "attempt 0 outcome always applies regardless of current attempt",
			data: mustEncode(
				journalRecord{Dispatch: &domain.OutboxEntry{ID: "a1", Attempts: 3}},
				journalRecord{ID: "a1", Status: domain.OutboxUnconfirmed, Attempt: 0, Error: "lost"},
			),
			wantIDs:     []string{"a1"},
			wantStatus:  map[string]string{"a1": domain.OutboxUnconfirmed},
			wantError:   map[string]string{"a1": "lost"},
			wantAttempt: map[string]int{"a1": 3},
		},
		{
			name: "re-dispatch preserves prior HostStatus and ServiceStatus snapshots when omitted",
			data: mustEncode(
				journalRecord{Dispatch: &domain.OutboxEntry{ID: "a1", Attempts: 1, HostStatus: hostSt, ServiceStatus: svcSt}},
				journalRecord{ID: "a1", Status: domain.OutboxPending, Attempt: 1, Error: "retry"},
				journalRecord{Dispatch: &domain.OutboxEntry{ID: "a1", Attempts: 2}},
			),
			wantIDs:     []string{"a1"},
			wantStatus:  map[string]string{"a1": domain.OutboxDispatched},
			wantAttempt: map[string]int{"a1": 2},
			check: func(t *testing.T, recs []journalRecord) {
				t.Helper()
				if recs[0].Dispatch.HostStatus == nil || recs[0].Dispatch.HostStatus.Name != "h1" {
					t.Fatalf("expected HostStatus preserved across re-dispatch, got %+v", recs[0].Dispatch.HostStatus)
				}
				if recs[0].Dispatch.ServiceStatus == nil || recs[0].Dispatch.ServiceStatus.Description != "HTTP" {
					t.Fatalf("expected ServiceStatus preserved across re-dispatch, got %+v", recs[0].Dispatch.ServiceStatus)
				}
			},
		},
		{
			name: "corrupt complete lines counted and skipped while torn trailing bytes set torn without corrupt count",
			data: append(append(
				mustEncode(journalRecord{Dispatch: &domain.OutboxEntry{ID: "ok-1", Attempts: 1}}),
				[]byte("{bad json line\nanother bad line\n")...),
				[]byte(`{"dispatch":{"id":"truncated`)...,
			),
			wantIDs:     []string{"ok-1"},
			wantStatus:  map[string]string{"ok-1": domain.OutboxDispatched},
			wantAttempt: map[string]int{"ok-1": 1},
			wantTorn:    true,
			wantCorrupt: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			recs, torn, corrupt := foldJournalLines(tc.data)
			if torn != tc.wantTorn {
				t.Fatalf("torn = %v, want %v", torn, tc.wantTorn)
			}
			if corrupt != tc.wantCorrupt {
				t.Fatalf("corruptLines = %d, want %d", corrupt, tc.wantCorrupt)
			}
			ids := make([]string, len(recs))
			for i, r := range recs {
				ids[i] = r.Dispatch.ID
				if wantSt, ok := tc.wantStatus[ids[i]]; ok && r.Status != wantSt {
					t.Errorf("%s status = %q, want %q", ids[i], r.Status, wantSt)
				}
				if wantErr, ok := tc.wantError[ids[i]]; ok && r.Error != wantErr {
					t.Errorf("%s error = %q, want %q", ids[i], r.Error, wantErr)
				}
				if wantAtt, ok := tc.wantAttempt[ids[i]]; ok && r.Attempt != wantAtt {
					t.Errorf("%s attempt = %d, want %d", ids[i], r.Attempt, wantAtt)
				}
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Fatalf("ids = %v, want %v", ids, tc.wantIDs)
			}
			if tc.check != nil {
				tc.check(t, recs)
			}
		})
	}
}

func TestCompactFoldedJournal(t *testing.T) {
	mkRec := func(id, status, pad string) journalRecord {
		return journalRecord{
			Dispatch: &domain.OutboxEntry{
				ID:       id,
				Attempts: 1,
				Request:  domain.NotificationRequest{ID: id, Output: pad},
			},
			Status:  status,
			Attempt: 1,
		}
	}
	encodedLen := func(rec journalRecord) int64 {
		b, err := encodeFoldedJournalRecord(rec)
		if err != nil {
			t.Fatalf("encodeFoldedJournalRecord: %v", err)
		}
		return int64(len(b))
	}

	term1 := mkRec("term-1", domain.OutboxDelivered, strings.Repeat("a", 80))
	term2 := mkRec("term-2", domain.OutboxDeadLetter, strings.Repeat("b", 80))
	live1 := mkRec("live-1", domain.OutboxDispatched, strings.Repeat("c", 80))
	live2 := mkRec("live-2", domain.OutboxUnconfirmed, strings.Repeat("d", 80))

	tests := []struct {
		name           string
		folded         []journalRecord
		maxBytes       int64
		wantIDs        []string
		enforceMaxSize bool
	}{
		{
			name:     "maxBytes <= 0 keeps all non-nil records in original order",
			folded:   []journalRecord{{ID: "skip-nil-dispatch"}, term1, live1, term2},
			maxBytes: 0,
			wantIDs:  []string{"term-1", "live-1", "term-2"},
		},
		{
			name:           "fits under maxBytes keeps everything untouched",
			folded:         []journalRecord{term1, live1, term2},
			maxBytes:       encodedLen(term1) + encodedLen(live1) + encodedLen(term2),
			wantIDs:        []string{"term-1", "live-1", "term-2"},
			enforceMaxSize: true,
		},
		{
			name:           "over maxBytes drops oldest terminal first while keeping newest terminal that fits plus all live",
			folded:         []journalRecord{term1, term2, live1},
			maxBytes:       encodedLen(live1) + encodedLen(term2),
			wantIDs:        []string{"term-2", "live-1"},
			enforceMaxSize: true,
		},
		{
			name:           "over maxBytes drops all terminal records when only live records fit",
			folded:         []journalRecord{term1, term2, live1, live2},
			maxBytes:       encodedLen(live1) + encodedLen(live2),
			wantIDs:        []string{"live-1", "live-2"},
			enforceMaxSize: true,
		},
		{
			name:           "hard bound trims oldest non-terminal records when non-terminal alone exceeds maxBytes",
			folded:         []journalRecord{term1, live1, live2},
			maxBytes:       encodedLen(live2),
			wantIDs:        []string{"live-2"},
			enforceMaxSize: true,
		},
		{
			name:           "hard bound always preserves at least the single newest non-terminal record",
			folded:         []journalRecord{live1, live2},
			maxBytes:       10,
			wantIDs:        []string{"live-2"},
			enforceMaxSize: false, // single record exceeds tiny 10-byte cap
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := compactFoldedJournal(tc.folded, tc.maxBytes)
			if err != nil {
				t.Fatalf("compactFoldedJournal: %v", err)
			}
			if tc.enforceMaxSize && int64(len(out)) > tc.maxBytes {
				t.Fatalf("compacted size %d exceeds maxBytes %d", len(out), tc.maxBytes)
			}
			gotRecs, torn, corrupt := foldJournalLines(out)
			if torn || corrupt != 0 {
				t.Fatalf("compacted output invalid: torn=%v corrupt=%d", torn, corrupt)
			}
			gotIDs := make([]string, len(gotRecs))
			for i, r := range gotRecs {
				gotIDs[i] = r.Dispatch.ID
			}
			if !slices.Equal(gotIDs, tc.wantIDs) {
				t.Fatalf("compacted IDs = %v, want %v", gotIDs, tc.wantIDs)
			}
		})
	}
}

func TestCompactRegisterOpsTracked_DroppedJournaled(t *testing.T) {
	tests := []struct {
		name                 string
		ops                  []registerOp
		limit                int
		journalSafe          bool
		wantDropped          int64
		wantDroppedJournaled bool
		wantHitHardCap       bool
	}{
		{
			name: "pass 2 dropping only unjournaled opEnqueue reports droppedJournaled=false",
			ops: []registerOp{
				{kind: opEnqueue, id: "e1", onJournal: false},
				{kind: opDispatched, id: "d1", onJournal: true},
				{kind: opDispatched, id: "d2", onJournal: true},
			},
			limit:                2,
			journalSafe:          true,
			wantDropped:          1,
			wantDroppedJournaled: false,
			wantHitHardCap:       false,
		},
		{
			name: "pass 3 dropping journaled terminal op sets droppedJournaled=true without hard cap",
			ops: []registerOp{
				{kind: opDelivered, id: "t1", onJournal: true},
				{kind: opDispatched, id: "d1", onJournal: true},
				{kind: opDispatched, id: "d2", onJournal: true},
			},
			limit:                2,
			journalSafe:          true,
			wantDropped:          1,
			wantDroppedJournaled: true,
			wantHitHardCap:       false,
		},
		{
			name: "pass 4 hard trim of unjournaled ops keeps droppedJournaled=false",
			ops: []registerOp{
				{kind: opDispatched, id: "u1", onJournal: false},
				{kind: opDispatched, id: "u2", onJournal: false},
				{kind: opDispatched, id: "j3", onJournal: true},
			},
			limit:                2,
			journalSafe:          false,
			wantDropped:          1,
			wantDroppedJournaled: false,
			wantHitHardCap:       true,
		},
		{
			name: "pass 4 hard trim hitting a journaled op sets droppedJournaled=true",
			ops: []registerOp{
				{kind: opDispatched, id: "j1", onJournal: true},
				{kind: opDispatched, id: "d2", onJournal: false},
				{kind: opDispatched, id: "d3", onJournal: false},
			},
			limit:                2,
			journalSafe:          true,
			wantDropped:          1,
			wantDroppedJournaled: true,
			wantHitHardCap:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := slices.Clone(tc.ops)
			_, dropped, droppedJournaled, hitHardCap := compactRegisterOpsTracked(buf, tc.limit, tc.journalSafe)
			if dropped != tc.wantDropped || droppedJournaled != tc.wantDroppedJournaled || hitHardCap != tc.wantHitHardCap {
				t.Fatalf("got (dropped=%d, droppedJournaled=%v, hitHardCap=%v), want (%d, %v, %v)",
					dropped, droppedJournaled, hitHardCap, tc.wantDropped, tc.wantDroppedJournaled, tc.wantHitHardCap)
			}
		})
	}
}

func TestJournalRecordToRegisterOps(t *testing.T) {
	entry := &domain.OutboxEntry{
		ID:       "alert-1",
		Attempts: 2,
		HostTerm: 5,
		Request:  domain.NotificationRequest{ID: "alert-1", HostName: "web-1"},
	}

	tests := []struct {
		name            string
		rec             journalRecord
		bypassHostTerm  bool
		closeInFlight   bool
		wantOps         []registerOp
		wantUnconfirmed bool
	}{
		{
			name:            "nil Dispatch returns nil ops and nil unconfirmed",
			rec:             journalRecord{ID: "orphan", Status: domain.OutboxDelivered},
			bypassHostTerm:  true,
			closeInFlight:   true,
			wantOps:         nil,
			wantUnconfirmed: false,
		},
		{
			name:           "delivered record emits opDispatched then opDelivered",
			rec:            journalRecord{Dispatch: entry, Status: domain.OutboxDelivered, Attempt: 2, Error: ""},
			bypassHostTerm: false,
			closeInFlight:  false,
			wantOps: []registerOp{
				{kind: opDispatched, id: "alert-1", entry: entry, onJournal: true, bypassHostTerm: false},
				{kind: opDelivered, id: "alert-1", attempt: 2, onJournal: true},
			},
		},
		{
			name:           "pending record emits opDispatched then non-deadLetter opRetry",
			rec:            journalRecord{Dispatch: entry, Status: domain.OutboxPending, Attempt: 2, Error: "temp fail"},
			bypassHostTerm: true,
			closeInFlight:  true,
			wantOps: []registerOp{
				{kind: opDispatched, id: "alert-1", entry: entry, onJournal: true, bypassHostTerm: true},
				{kind: opRetry, id: "alert-1", attempt: 2, reason: "temp fail", deadLetter: false, onJournal: true},
			},
		},
		{
			name:           "dead-letter record emits opDispatched then deadLetter opRetry",
			rec:            journalRecord{Dispatch: entry, Status: domain.OutboxDeadLetter, Attempt: 3, Error: "perm fail"},
			bypassHostTerm: false,
			closeInFlight:  true,
			wantOps: []registerOp{
				{kind: opDispatched, id: "alert-1", entry: entry, onJournal: true, bypassHostTerm: false},
				{kind: opRetry, id: "alert-1", attempt: 3, reason: "perm fail", deadLetter: true, onJournal: true},
			},
		},
		{
			name:           "explicit unconfirmed record preserves original reason without returning new unconfirmed entry",
			rec:            journalRecord{Dispatch: entry, Status: domain.OutboxUnconfirmed, Attempt: 2, Error: "smtp reset"},
			bypassHostTerm: true,
			closeInFlight:  true,
			wantOps: []registerOp{
				{kind: opDispatched, id: "alert-1", entry: entry, onJournal: true, bypassHostTerm: true},
				{kind: opUnconfirmed, id: "alert-1", attempt: 2, reason: "smtp reset", onJournal: true},
			},
			wantUnconfirmed: false,
		},
		{
			name:           "in-flight dispatch during live replay (closeInFlight=false) emits only opDispatched",
			rec:            journalRecord{Dispatch: entry, Status: domain.OutboxDispatched, Attempt: 2},
			bypassHostTerm: false,
			closeInFlight:  false,
			wantOps: []registerOp{
				{kind: opDispatched, id: "alert-1", entry: entry, onJournal: true, bypassHostTerm: false},
			},
			wantUnconfirmed: false,
		},
		{
			name:           "in-flight dispatch during crash recovery (closeInFlight=true) emits opUnconfirmed with owner-lost reason and returns entry copy",
			rec:            journalRecord{Dispatch: entry, Status: domain.OutboxDispatched, Attempt: 2},
			bypassHostTerm: true,
			closeInFlight:  true,
			wantOps: []registerOp{
				{kind: opDispatched, id: "alert-1", entry: entry, onJournal: true, bypassHostTerm: true},
				{kind: opUnconfirmed, id: "alert-1", attempt: 2, reason: store.OutboxOwnerLostReason, onJournal: true},
			},
			wantUnconfirmed: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ops, unc := journalRecordToRegisterOps(tc.rec, tc.bypassHostTerm, tc.closeInFlight)
			if !slices.Equal(ops, tc.wantOps) {
				t.Fatalf("ops = %+v, want %+v", ops, tc.wantOps)
			}
			if (unc != nil) != tc.wantUnconfirmed {
				t.Fatalf("unconfirmed = %+v, wantUnconfirmed=%v", unc, tc.wantUnconfirmed)
			}
			if unc != nil {
				if unc == tc.rec.Dispatch {
					t.Fatalf("expected unconfirmed to be a value copy, not aliased pointer")
				}
				if unc.ID != tc.rec.Dispatch.ID || unc.Request.HostName != tc.rec.Dispatch.Request.HostName {
					t.Fatalf("unexpected unconfirmed entry: %+v", unc)
				}
			}
		})
	}
}
