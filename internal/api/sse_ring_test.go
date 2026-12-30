// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestSSERing_CapacityWrapAroundAndReplay(t *testing.T) {
	r := newSSERing(4, 1<<20)

	var recs []*sseRecord
	for i := range 7 {
		rec := &sseRecord{
			Type: "host_status",
			Raw:  []byte(fmt.Sprintf(`{"n":%d}`, i+1)),
		}
		id := r.record(rec)
		if id != uint64(i+1) {
			t.Fatalf("record %d: got ID %d, want %d", i+1, id, i+1)
		}
		recs = append(recs, rec)
	}

	if r.ringCount != 4 || r.latestID() != 7 {
		t.Fatalf("expected count=4 latest=7, got count=%d latest=%d", r.ringCount, r.latestID())
	}

	// Records 1..3 must be marked evicted with accountedBytes zeroed; records 4..7 remain in ring.
	for i := range 3 {
		if recs[i].inRing || recs[i].accountedBytes != 0 {
			t.Fatalf("record %d should be evicted: inRing=%v accountedBytes=%d", i+1, recs[i].inRing, recs[i].accountedBytes)
		}
	}
	for i := 3; i < 7; i++ {
		if !recs[i].inRing || recs[i].accountedBytes != len(recs[i].Raw) {
			t.Fatalf("record %d should remain retained: inRing=%v accountedBytes=%d", i+1, recs[i].inRing, recs[i].accountedBytes)
		}
	}

	// Replay below oldest-1 (2 < 3) triggers buffer_overflow.
	items, needResync, reason, oldest, latest := r.replayAfter(2)
	if !needResync || reason != "buffer_overflow" || oldest != 4 || latest != 7 || len(items) != 0 {
		t.Fatalf("replayAfter(2) = (%d items, %v, %q, %d, %d), want buffer_overflow oldest=4 latest=7",
			len(items), needResync, reason, oldest, latest)
	}

	// Replay right at floor oldest-1 (3) returns all 4 retained records in order across wrap-around.
	items, needResync, reason, oldest, latest = r.replayAfter(3)
	if needResync || reason != "" || oldest != 4 || latest != 7 || len(items) != 4 {
		t.Fatalf("replayAfter(3) = (%d items, %v, %q, %d, %d), want 4 items without resync",
			len(items), needResync, reason, oldest, latest)
	}
	for i, wantID := range []uint64{4, 5, 6, 7} {
		if items[i].ID != wantID {
			t.Fatalf("replayed[%d].ID = %d, want %d", i, items[i].ID, wantID)
		}
	}

	// Replay from middle returns strictly greater IDs.
	items, needResync, reason, _, _ = r.replayAfter(5)
	if needResync || reason != "" || len(items) != 2 || items[0].ID != 6 || items[1].ID != 7 {
		t.Fatalf("replayAfter(5) got len=%d need=%v reason=%q", len(items), needResync, reason)
	}

	// Replay at latest returns empty without resync.
	items, needResync, reason, _, _ = r.replayAfter(7)
	if needResync || reason != "" || len(items) != 0 {
		t.Fatalf("replayAfter(7) got len=%d need=%v reason=%q, want caught-up empty", len(items), needResync, reason)
	}

	// Replay ahead of latest returns sequence_reset.
	items, needResync, reason, oldest, latest = r.replayAfter(8)
	if !needResync || reason != "sequence_reset" || oldest != 4 || latest != 7 || len(items) != 0 {
		t.Fatalf("replayAfter(8) = (%d items, %v, %q, %d, %d), want sequence_reset",
			len(items), needResync, reason, oldest, latest)
	}
}

func TestSSERing_ByteBudgetAndOversizedEviction(t *testing.T) {
	r := newSSERing(16, 100)

	var recs []*sseRecord
	for range 5 {
		rec := &sseRecord{Type: "host_status", Raw: []byte(strings.Repeat("x", 40))}
		r.record(rec)
		recs = append(recs, rec)
	}

	// Budget 100 fits at most two 40-byte records (80 bytes).
	if r.ringCount != 2 || r.ringBytes != 80 {
		t.Fatalf("expected count=2 bytes=80, got count=%d bytes=%d", r.ringCount, r.ringBytes)
	}
	for i := range 3 {
		if recs[i].inRing || recs[i].accountedBytes != 0 {
			t.Fatalf("record %d expected evicted", i+1)
		}
		if r.ring[i] != nil {
			t.Fatalf("evicted slot %d was not nilled for GC", i)
		}
	}

	// A single record larger than maxRingBytes evicts everything (including itself) cleanly.
	huge := &sseRecord{Type: "host_status", Raw: []byte(strings.Repeat("z", 120))}
	hugeID := r.record(huge)
	if hugeID != 6 || r.ringCount != 0 || r.ringBytes != 0 || huge.inRing || huge.accountedBytes != 0 {
		t.Fatalf("expected oversized record to leave ring empty: id=%d count=%d bytes=%d inRing=%v",
			hugeID, r.ringCount, r.ringBytes, huge.inRing)
	}
	for idx, slot := range r.ring {
		if slot != nil {
			t.Fatalf("expected all slots nil after total eviction, slot %d non-nil", idx)
		}
	}

	// Empty ring with latestID=6: lastID=5 -> buffer_overflow, lastID=6 -> caught up, lastID=7 -> sequence_reset.
	if _, need, reason, _, latest := r.replayAfter(5); !need || reason != "buffer_overflow" || latest != 6 {
		t.Fatalf("replayAfter(5) on emptied ring: need=%v reason=%q latest=%d", need, reason, latest)
	}
	if items, need, reason, _, latest := r.replayAfter(6); need || reason != "" || len(items) != 0 || latest != 6 {
		t.Fatalf("replayAfter(6) on emptied ring: len=%d need=%v reason=%q latest=%d", len(items), need, reason, latest)
	}
	if _, need, reason, _, latest := r.replayAfter(7); !need || reason != "sequence_reset" || latest != 6 {
		t.Fatalf("replayAfter(7) on emptied ring: need=%v reason=%q latest=%d", need, reason, latest)
	}
}

func TestSSERing_AccountExtraBytesEviction(t *testing.T) {
	r := newSSERing(8, 120)

	r1 := &sseRecord{Type: "host_status", Raw: []byte(strings.Repeat("a", 30))}
	r2 := &sseRecord{Type: "host_status", Raw: []byte(strings.Repeat("b", 30))}
	r3 := &sseRecord{Type: "host_status", Raw: []byte(strings.Repeat("c", 30))}
	r.record(r1)
	r.record(r2)
	r.record(r3)
	if r.ringCount != 3 || r.ringBytes != 90 {
		t.Fatalf("initial state: count=%d bytes=%d, want 3/90", r.ringCount, r.ringBytes)
	}

	// Non-positive delta or nil record is a no-op.
	r.accountExtraBytes(nil, 50)
	r.accountExtraBytes(r3, 0)
	r.accountExtraBytes(r3, -10)
	if r.ringCount != 3 || r.ringBytes != 90 {
		t.Fatalf("expected no-op accounting, got count=%d bytes=%d", r.ringCount, r.ringBytes)
	}

	// Adding 40 bytes of cached redaction on r3 pushes total to 130 > 120 -> evicts r1 (down to 100).
	r.accountExtraBytes(r3, 40)
	if r.ringCount != 2 || r.ringBytes != 100 || r1.inRing || r1.accountedBytes != 0 || r.ring[0] != nil {
		t.Fatalf("after r3 extra bytes: count=%d bytes=%d r1.inRing=%v slot0=%v",
			r.ringCount, r.ringBytes, r1.inRing, r.ring[0])
	}
	if r3.accountedBytes != 70 {
		t.Fatalf("r3.accountedBytes = %d, want 70", r3.accountedBytes)
	}

	// Accounting extra bytes for an already-evicted record must be ignored completely.
	r.accountExtraBytes(r1, 500)
	if r.ringCount != 2 || r.ringBytes != 100 || r1.accountedBytes != 0 {
		t.Fatalf("evicted record accounting leaked into ring: count=%d bytes=%d r1.bytes=%d",
			r.ringCount, r.ringBytes, r1.accountedBytes)
	}

	// Second redaction tier (operator) on r3 adds 30 more bytes -> 130 > 120 -> evicts r2 (down to 100).
	r.accountExtraBytes(r3, 30)
	if r.ringCount != 1 || r.ringBytes != 100 || r2.inRing || r.ring[1] != nil {
		t.Fatalf("after second redaction tier: count=%d bytes=%d r2.inRing=%v", r.ringCount, r.ringBytes, r2.inRing)
	}
}

func TestSSERing_GapDetection(t *testing.T) {
	r := newSSERing(8, 1<<20)

	// Gap on empty ring at seq 0 forces subscription_gap for lastID=0.
	r.markGap()
	if !r.hasGap || r.gapEpoch != 1 || r.gapSeq != 0 {
		t.Fatalf("unexpected gap state: hasGap=%v epoch=%d seq=%d", r.hasGap, r.gapEpoch, r.gapSeq)
	}
	if _, need, reason, _, latest := r.replayAfter(0); !need || reason != "subscription_gap" || latest != 0 {
		t.Fatalf("replayAfter(0) on empty gapped ring: need=%v reason=%q latest=%d", need, reason, latest)
	}

	// Record events 1, 2, then mark a second gap at seq 2, then record 3, 4.
	for range 2 {
		r.record(&sseRecord{Type: "host_status", Raw: []byte(`{"k":1}`)})
	}
	r.markGap()
	if r.gapEpoch != 2 || r.gapSeq != 2 {
		t.Fatalf("expected gapEpoch=2 gapSeq=2, got epoch=%d seq=%d", r.gapEpoch, r.gapSeq)
	}
	for range 2 {
		r.record(&sseRecord{Type: "host_status", Raw: []byte(`{"k":2}`)})
	}

	// Clients at or before gapSeq (0, 1, 2) must resync with subscription_gap.
	for _, id := range []uint64{0, 1, 2} {
		_, need, reason, oldest, latest := r.replayAfter(id)
		if !need || reason != "subscription_gap" || oldest != 1 || latest != 4 {
			t.Fatalf("replayAfter(%d): need=%v reason=%q oldest=%d latest=%d, want subscription_gap",
				id, need, reason, oldest, latest)
		}
	}

	// Clients strictly after gapSeq (3) replay cleanly without resync.
	items, need, reason, oldest, latest := r.replayAfter(3)
	if need || reason != "" || oldest != 1 || latest != 4 || len(items) != 1 || items[0].ID != 4 {
		t.Fatalf("replayAfter(3): len=%d need=%v reason=%q oldest=%d latest=%d",
			len(items), need, reason, oldest, latest)
	}
}

func TestSSERing_EventIDParsingAndHelpers(t *testing.T) {
	idStr := formatSSEEventID("inst42", 99)
	if idStr != "inst42:99" {
		t.Fatalf("formatSSEEventID = %q, want inst42:99", idStr)
	}

	cases := []struct {
		raw      string
		wantInst string
		wantSeq  uint64
		wantOK   bool
	}{
		{raw: "inst42:99", wantInst: "inst42", wantSeq: 99, wantOK: true},
		{raw: "  abc:0  ", wantInst: "abc", wantSeq: 0, wantOK: true},
		{raw: "99", wantOK: false},
		{raw: ":99", wantOK: false},
		{raw: "inst:", wantOK: false},
		{raw: "inst:-1", wantOK: false},
		{raw: "inst:notanumber", wantOK: false},
		{raw: "", wantOK: false},
	}
	for _, tc := range cases {
		inst, seq, ok := parseSSEEventID(tc.raw)
		if ok != tc.wantOK || inst != tc.wantInst || seq != tc.wantSeq {
			t.Fatalf("parseSSEEventID(%q) = (%q, %d, %v), want (%q, %d, %v)",
				tc.raw, inst, seq, ok, tc.wantInst, tc.wantSeq, tc.wantOK)
		}
	}

	for _, tc := range []struct {
		evType string
		want   bool
	}{
		{"perfdata", true},
		{"  PERFDATA ", true},
		{"perfdata_host", true},
		{"perfdata.service", true},
		{"host_status", false},
		{"my_perfdata", false},
	} {
		if got := isPerfdataEvent(tc.evType); got != tc.want {
			t.Fatalf("isPerfdataEvent(%q) = %v, want %v", tc.evType, got, tc.want)
		}
	}

	// truncateUTF8Bytes must never split a multi-byte UTF-8 rune ("é" is 2 bytes).
	if got := truncateUTF8Bytes("aéb", 2); got != "a" {
		t.Fatalf("truncateUTF8Bytes(\"aéb\", 2) = %q, want \"a\"", got)
	}
	if got := truncateUTF8Bytes("aéb", 3); got != "aé" {
		t.Fatalf("truncateUTF8Bytes(\"aéb\", 3) = %q, want \"aé\"", got)
	}

	// extraRedactedBytes ignores empty, raw-aliased, and shared redactedStreamEnvelope slices.
	raw := []byte(`{"ok":true}`)
	if n := extraRedactedBytes(raw, nil); n != 0 {
		t.Fatalf("nil redacted bytes = %d, want 0", n)
	}
	if n := extraRedactedBytes(raw, raw); n != 0 {
		t.Fatalf("raw-aliased redacted bytes = %d, want 0", n)
	}
	if n := extraRedactedBytes(raw, redactedStreamEnvelope); n != 0 {
		t.Fatalf("envelope-aliased redacted bytes = %d, want 0", n)
	}
	copied := append([]byte(nil), raw...)
	if n := extraRedactedBytes(raw, copied); n != len(copied) {
		t.Fatalf("distinct redacted bytes = %d, want %d", n, len(copied))
	}

	// marshalBoundedSSEEvent compacts initial_sync and oversized events.
	ev, b, err := marshalBoundedSSEEvent(domain.StreamEvent{
		Type:      string(domain.BrokInitialSync),
		Source:    "sched",
		Timestamp: time.Unix(1700000000, 0).UTC(),
		Data:      json.RawMessage(`{"huge":"` + strings.Repeat("x", 1024) + `"}`),
	})
	if err != nil || ev.Type != string(domain.BrokInitialSync) || !strings.Contains(string(b), `"initial_sync"`) {
		t.Fatalf("marshalBoundedSSEEvent initial_sync: ev=%+v raw=%s err=%v", ev, string(b), err)
	}
}
