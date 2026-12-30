// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestPreparePublishEvent(t *testing.T) {
	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

	tests := []struct {
		name           string
		ev             StreamEvent
		origin         string
		wantOK         bool
		wantLocalType  string
		wantBusType    string
		wantCompacted  bool
		wantSameAsOrig bool
	}{
		{
			name: "perfdata omitted from local and bus",
			ev: StreamEvent{
				Type:      string(domain.BrokPerfdata),
				Source:    "sched-1",
				Timestamp: ts,
				Data:      json.RawMessage(`{"points":[1,2,3]}`),
			},
			origin: "broker-a",
			wantOK: false,
		},
		{
			name: "initial_sync compacted locally and rewritten to resync_object on bus",
			ev: StreamEvent{
				Type:      string(domain.BrokInitialSync),
				Source:    "sched-1",
				Timestamp: ts,
				Data:      json.RawMessage(`{"hosts":"` + strings.Repeat("x", 5000) + `"}`),
			},
			origin:        "broker-a",
			wantOK:        true,
			wantLocalType: string(domain.BrokInitialSync),
			wantBusType:   "resync_object",
			wantCompacted: true,
		},
		{
			name: "normal host_status event passes through unchanged",
			ev: StreamEvent{
				Type:              string(domain.BrokHostStatus),
				Source:            "sched-1",
				Timestamp:         ts,
				Data:              json.RawMessage(`{"name":"web-01"}`),
				LongOutputSHA256:  "deadbeef",
				LongOutputChanged: true,
			},
			origin:         "broker-a",
			wantOK:         true,
			wantLocalType:  string(domain.BrokHostStatus),
			wantBusType:    string(domain.BrokHostStatus),
			wantSameAsOrig: true,
		},
		{
			name: "service_status event passes through unchanged",
			ev: StreamEvent{
				Type:      string(domain.BrokServiceStatus),
				Source:    "sched-2",
				Timestamp: ts,
				Data:      json.RawMessage(`{"host":"web-01","desc":"HTTP"}`),
			},
			origin:         "broker-b",
			wantOK:         true,
			wantLocalType:  string(domain.BrokServiceStatus),
			wantBusType:    string(domain.BrokServiceStatus),
			wantSameAsOrig: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			localEv, busEv, ok := preparePublishEvent(tc.ev, tc.origin)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if localEv.Type != tc.wantLocalType || busEv.Type != tc.wantBusType {
				t.Fatalf("types = (%q, %q), want (%q, %q)", localEv.Type, busEv.Type, tc.wantLocalType, tc.wantBusType)
			}
			if localEv.Source != tc.ev.Source || busEv.Source != tc.ev.Source || !localEv.Timestamp.Equal(ts) || !busEv.Timestamp.Equal(ts) {
				t.Fatalf("metadata mismatch: local=%+v bus=%+v", localEv, busEv)
			}
			if tc.wantCompacted {
				if len(localEv.Data) >= 256 || string(localEv.Data) != string(busEv.Data) {
					t.Fatalf("expected identical compact marker (<256B), local=%s bus=%s", localEv.Data, busEv.Data)
				}
				var marker map[string]any
				if err := json.Unmarshal(localEv.Data, &marker); err != nil {
					t.Fatalf("unmarshal marker: %v", err)
				}
				if marker["origin"] != tc.origin || marker["reason"] != "initial_sync" {
					t.Fatalf("unexpected marker: %+v", marker)
				}
			}
			if tc.wantSameAsOrig {
				if string(localEv.Data) != string(tc.ev.Data) || string(busEv.Data) != string(tc.ev.Data) ||
					localEv.LongOutputSHA256 != tc.ev.LongOutputSHA256 || localEv.LongOutputChanged != tc.ev.LongOutputChanged ||
					busEv.LongOutputSHA256 != tc.ev.LongOutputSHA256 || busEv.LongOutputChanged != tc.ev.LongOutputChanged {
					t.Fatalf("expected untouched event, local=%+v bus=%+v orig=%+v", localEv, busEv, tc.ev)
				}
			}
		})
	}
}

func TestDecodeBusIncomingEvents(t *testing.T) {
	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

	mustMarshal := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	tests := []struct {
		name       string
		payload    []byte
		selfOrigin string
		wantTypes  []string
	}{
		{
			name:       "malformed JSON ignored",
			payload:    []byte(`{not-json`),
			selfOrigin: "broker-1",
			wantTypes:  nil,
		},
		{
			name:       "empty origin ignored",
			payload:    mustMarshal(busBatchEnvelope{Origin: "", Events: []StreamEvent{{Type: "host_status"}}}),
			selfOrigin: "broker-1",
			wantTypes:  nil,
		},
		{
			name:       "self origin echo ignored",
			payload:    mustMarshal(busBatchEnvelope{Origin: "broker-1", Events: []StreamEvent{{Type: "host_status"}}}),
			selfOrigin: "broker-1",
			wantTypes:  nil,
		},
		{
			name:       "self origin legacy event ignored",
			payload:    mustMarshal(busEventEnvelope{Origin: "broker-1", Event: StreamEvent{Type: "comment"}}),
			selfOrigin: "broker-1",
			wantTypes:  nil,
		},
		{
			name:       "empty peer batch returns nil",
			payload:    mustMarshal(busBatchEnvelope{Origin: "broker-2", Events: nil}),
			selfOrigin: "broker-1",
			wantTypes:  nil,
		},
		{
			name: "legacy single event envelope decoded",
			payload: mustMarshal(busEventEnvelope{
				Origin: "broker-2",
				Event:  StreamEvent{Type: "comment", Source: "sched-1", Timestamp: ts},
			}),
			selfOrigin: "broker-1",
			wantTypes:  []string{"comment"},
		},
		{
			name: "coalesced batch envelope decoded in order",
			payload: mustMarshal(busBatchEnvelope{
				Origin: "broker-2",
				Events: []StreamEvent{
					{Type: "host_status", Source: "sched-1", Timestamp: ts},
					{Type: "service_status", Source: "sched-1", Timestamp: ts},
					{Type: "resync_object", Source: "broker-2", Timestamp: ts},
				},
			}),
			selfOrigin: "broker-1",
			wantTypes:  []string{"host_status", "service_status", "resync_object"},
		},
		{
			name: "mixed legacy event and batch events decoded in order",
			payload: mustMarshal(busIncomingEnvelope{
				Origin: "broker-2",
				Event:  &StreamEvent{Type: "comment"},
				Events: []StreamEvent{{Type: "downtime"}, {Type: "host_status"}},
			}),
			selfOrigin: "broker-1",
			wantTypes:  []string{"comment", "downtime", "host_status"},
		},
		{
			name:       "synthetic local_reconnect origin accepted",
			payload:    []byte(`{"origin":"local_reconnect","events":[{"type":"resync_object","source":"local_reconnect"}]}`),
			selfOrigin: "broker-1",
			wantTypes:  []string{"resync_object"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeBusIncomingEvents(tc.payload, tc.selfOrigin)
			if len(got) != len(tc.wantTypes) {
				t.Fatalf("len(events) = %d (%+v), want %d (%v)", len(got), got, len(tc.wantTypes), tc.wantTypes)
			}
			for i, want := range tc.wantTypes {
				if got[i].Type != want {
					t.Fatalf("event[%d].Type = %q, want %q", i, got[i].Type, want)
				}
			}
		})
	}
}

func makeSizedEventJSON(t *testing.T, exactLen int) []byte {
	t.Helper()
	const prefix = `{"type":"e","data":"`
	const suffix = `"}`
	if exactLen < len(prefix)+len(suffix) {
		t.Fatalf("exactLen %d too small (min %d)", exactLen, len(prefix)+len(suffix))
	}
	raw := []byte(prefix + strings.Repeat("a", exactLen-len(prefix)-len(suffix)) + suffix)
	if len(raw) != exactLen {
		t.Fatalf("generated len %d != %d", len(raw), exactLen)
	}
	if !json.Valid(raw) {
		t.Fatalf("invalid JSON: %s", raw)
	}
	return raw
}

func TestBusBatcher_ExactByteBoundariesAndCommaAccounting(t *testing.T) {
	originJSON, err := json.Marshal("broker-1")
	if err != nil {
		t.Fatal(err)
	}

	// Probe baseSize for originJSON = `"broker-1"`.
	probe := newBusBatcher(originJSON, 200, 128)
	base := probe.baseSize

	tests := []struct {
		name           string
		maxBytes       int
		maxEvents      int
		evLens         []int
		wantOversized  []bool
		wantFlushedCnt int
		wantFinalLens  []int // number of events in each emitted payload (flushed + final drain)
	}{
		{
			name:          "single event at exact maxBytes-1 fits",
			maxBytes:      base + 40,
			maxEvents:     128,
			evLens:        []int{39},
			wantOversized: []bool{false},
			wantFinalLens: []int{1},
		},
		{
			name:          "single event at exact maxBytes is oversized",
			maxBytes:      base + 40,
			maxEvents:     128,
			evLens:        []int{40},
			wantOversized: []bool{true},
			wantFinalLens: nil,
		},
		{
			name:          "two events fitting at exact maxBytes-1 with comma stay in one batch",
			maxBytes:      base + 30 + 1 + 30 + 1, // base + 30 + ',' + 30 == maxBytes - 1
			maxEvents:     128,
			evLens:        []int{30, 30},
			wantOversized: []bool{false, false},
			wantFinalLens: []int{2},
		},
		{
			name:           "comma pushes second event to exact maxBytes and triggers split",
			maxBytes:       base + 30 + 1 + 30, // base + 30 + ',' + 30 == maxBytes -> must split!
			maxEvents:      128,
			evLens:         []int{30, 30},
			wantOversized:  []bool{false, false},
			wantFlushedCnt: 1,
			wantFinalLens:  []int{1, 1},
		},
		{
			name:          "oversized event leaves pending batch intact",
			maxBytes:      base + 50,
			maxEvents:     128,
			evLens:        []int{25, 50, 23}, // 25 + ',' + 23 = 49 < 50 -> both valid events stay coalesced
			wantOversized: []bool{false, true, false},
			wantFinalLens: []int{2},
		},
		{
			name:          "maxEvents triggers full flag and subsequent event splits",
			maxBytes:      maxBusNotifyBytes,
			maxEvents:     3,
			evLens:        []int{25, 25, 25, 25},
			wantOversized: []bool{false, false, false, false},
			// Event 4 splits the first 3 because caller didn't drain manually between adds.
			wantFlushedCnt: 1,
			wantFinalLens:  []int{3, 1},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := newBusBatcher(originJSON, tc.maxBytes, tc.maxEvents)
			var payloads [][]byte
			flushedCount := 0
			for i, l := range tc.evLens {
				ev := makeSizedEventJSON(t, l)
				flushed, oversized, full := b.addEncoded(ev)
				if oversized != tc.wantOversized[i] {
					t.Fatalf("event %d: oversized=%v, want %v", i, oversized, tc.wantOversized[i])
				}
				if flushed != nil {
					flushedCount++
					payloads = append(payloads, flushed)
				}
				wantFull := !oversized && tc.maxEvents > 0 && b.len() >= tc.maxEvents
				if full != wantFull {
					t.Fatalf("event %d: full=%v, want %v (len=%d)", i, full, wantFull, b.len())
				}
			}
			if p := b.drain(); p != nil {
				payloads = append(payloads, p)
			}
			if b.len() != 0 || b.batchSize != b.baseSize {
				t.Fatalf("batcher not reset after drain: len=%d size=%d base=%d", b.len(), b.batchSize, b.baseSize)
			}
			if flushedCount != tc.wantFlushedCnt {
				t.Fatalf("flushedCount = %d, want %d", flushedCount, tc.wantFlushedCnt)
			}
			if len(payloads) != len(tc.wantFinalLens) {
				t.Fatalf("got %d payloads, want %d", len(payloads), len(tc.wantFinalLens))
			}
			for i, raw := range payloads {
				if len(raw) >= tc.maxBytes {
					t.Fatalf("payload %d len=%d reached/exceeded maxBytes=%d", i, len(raw), tc.maxBytes)
				}
				var env busBatchEnvelope
				if err := json.Unmarshal(raw, &env); err != nil {
					t.Fatalf("payload %d invalid JSON: %v (%s)", i, err, raw)
				}
				if env.Origin != "broker-1" {
					t.Fatalf("payload %d origin=%q, want broker-1", i, env.Origin)
				}
				if len(env.Events) != tc.wantFinalLens[i] {
					t.Fatalf("payload %d events=%d, want %d", i, len(env.Events), tc.wantFinalLens[i])
				}
			}
		})
	}
}

func TestBusBatcher_MaxBatchEvents128AndProd7KBLimit(t *testing.T) {
	originJSON, err := json.Marshal("broker-prod-uuid-1234")
	if err != nil {
		t.Fatal(err)
	}
	b := newBusBatcher(originJSON, maxBusNotifyBytes, eventBusMaxBatchEvents)
	ev := makeSizedEventJSON(t, 32)

	var payloads [][]byte
	for i := range eventBusMaxBatchEvents + 5 {
		flushed, oversized, full := b.addEncoded(ev)
		if oversized {
			t.Fatalf("event %d unexpectedly oversized", i)
		}
		if flushed != nil {
			payloads = append(payloads, flushed)
		}
		if full {
			payloads = append(payloads, b.drain())
		}
	}
	if p := b.drain(); p != nil {
		payloads = append(payloads, p)
	}
	if len(payloads) != 2 {
		t.Fatalf("expected 2 payloads (128 + 5), got %d", len(payloads))
	}
	var env0, env1 busBatchEnvelope
	if err := json.Unmarshal(payloads[0], &env0); err != nil || len(env0.Events) != eventBusMaxBatchEvents {
		t.Fatalf("batch 0: len=%d err=%v", len(env0.Events), err)
	}
	if err := json.Unmarshal(payloads[1], &env1); err != nil || len(env1.Events) != 5 {
		t.Fatalf("batch 1: len=%d err=%v", len(env1.Events), err)
	}
	for i, raw := range payloads {
		if len(raw) >= maxBusNotifyBytes {
			t.Fatalf("payload %d len=%d >= %d", i, len(raw), maxBusNotifyBytes)
		}
	}
}

func TestBusBatcher_FlushWithResync(t *testing.T) {
	originJSON, err := json.Marshal("broker-1")
	if err != nil {
		t.Fatal(err)
	}
	base := newBusBatcher(originJSON, 200, 128).baseSize

	tests := []struct {
		name          string
		maxBytes      int
		maxEvents     int
		pendingLens   []int
		resyncLen     int // 0 simulates empty/unmarshalable resyncBytes
		wantPayloads  []int
		wantOversized bool
	}{
		{
			name:         "empty batch emits single resync payload",
			maxBytes:     base + 60,
			maxEvents:    128,
			pendingLens:  nil,
			resyncLen:    40,
			wantPayloads: []int{1},
		},
		{
			name:         "pending batch + resync fit at exact maxBytes-1 in single payload",
			maxBytes:     base + 30 + 1 + 40 + 1,
			maxEvents:    128,
			pendingLens:  []int{30},
			resyncLen:    40,
			wantPayloads: []int{2},
		},
		{
			name:         "pending batch + comma + resync hitting maxBytes splits into 2 payloads",
			maxBytes:     base + 30 + 1 + 40,
			maxEvents:    128,
			pendingLens:  []int{30},
			resyncLen:    40,
			wantPayloads: []int{1, 1},
		},
		{
			name:         "pending batch already at maxEvents splits resync into second payload",
			maxBytes:     maxBusNotifyBytes,
			maxEvents:    2,
			pendingLens:  []int{25, 25},
			resyncLen:    40,
			wantPayloads: []int{2, 1},
		},
		{
			name:          "oversized resync still drains pending batch and reports resyncOversized",
			maxBytes:      base + 40,
			maxEvents:     128,
			pendingLens:   []int{25},
			resyncLen:     40,
			wantPayloads:  []int{1},
			wantOversized: true,
		},
		{
			name:          "oversized resync on empty batch returns nil payloads and resyncOversized",
			maxBytes:      base + 40,
			maxEvents:     128,
			pendingLens:   nil,
			resyncLen:     40,
			wantPayloads:  nil,
			wantOversized: true,
		},
		{
			name:          "empty resyncBytes still drains pending batch and reports resyncOversized",
			maxBytes:      base + 100,
			maxEvents:     128,
			pendingLens:   []int{25},
			resyncLen:     0,
			wantPayloads:  []int{1},
			wantOversized: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := newBusBatcher(originJSON, tc.maxBytes, tc.maxEvents)
			for _, l := range tc.pendingLens {
				flushed, oversized, _ := b.addEncoded(makeSizedEventJSON(t, l))
				if flushed != nil || oversized {
					t.Fatalf("unexpected pre-flush (%v) or oversized (%v) during setup", flushed != nil, oversized)
				}
			}
			var resyncBytes []byte
			if tc.resyncLen > 0 {
				const prefix = `{"type":"resync_object","data":"`
				const suffix = `"}`
				pad := tc.resyncLen - len(prefix) - len(suffix)
				if pad < 0 {
					t.Fatalf("resyncLen %d too small", tc.resyncLen)
				}
				resyncBytes = []byte(prefix + strings.Repeat("r", pad) + suffix)
				if len(resyncBytes) != tc.resyncLen {
					t.Fatalf("resyncBytes len=%d != %d", len(resyncBytes), tc.resyncLen)
				}
			}
			payloads, resyncOversized := b.flushWithResync(resyncBytes)
			if resyncOversized != tc.wantOversized {
				t.Fatalf("resyncOversized = %v, want %v", resyncOversized, tc.wantOversized)
			}
			if b.len() != 0 || b.batchSize != b.baseSize {
				t.Fatalf("batcher not empty after flushWithResync: len=%d size=%d base=%d", b.len(), b.batchSize, b.baseSize)
			}
			if len(payloads) != len(tc.wantPayloads) {
				t.Fatalf("len(payloads) = %d, want %d", len(payloads), len(tc.wantPayloads))
			}
			for i, raw := range payloads {
				if len(raw) >= tc.maxBytes {
					t.Fatalf("payload %d len=%d >= maxBytes=%d", i, len(raw), tc.maxBytes)
				}
				var env busBatchEnvelope
				if err := json.Unmarshal(raw, &env); err != nil {
					t.Fatalf("payload %d invalid JSON: %v", i, err)
				}
				if len(env.Events) != tc.wantPayloads[i] {
					t.Fatalf("payload %d events=%d, want %d", i, len(env.Events), tc.wantPayloads[i])
				}
				if !tc.wantOversized && i == len(payloads)-1 {
					last := env.Events[len(env.Events)-1]
					if last.Type != "resync_object" {
						t.Fatalf("expected final event to be resync_object, got %+v", last)
					}
				}
			}
		})
	}

	// Verify drain on empty batcher returns nil and clears backing-array pointers after flush.
	b := newBusBatcher(originJSON, maxBusNotifyBytes, eventBusMaxBatchEvents)
	if got := b.drain(); got != nil {
		t.Fatalf("expected nil from empty drain, got %q", got)
	}
	_, _, _ = b.addEncoded(makeSizedEventJSON(t, 40))
	if got := b.drain(); got == nil {
		t.Fatal("expected non-nil payload from non-empty drain")
	}
	backing := b.batch[:cap(b.batch)]
	for i, slot := range backing {
		if slot != nil {
			t.Fatalf("expected backing slot %d cleared after drain, got %q", i, slot)
		}
	}
}
