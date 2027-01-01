// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestCompactRegisterOps(t *testing.T) {
	entryA := &domain.OutboxEntry{ID: "a"}
	entryB := &domain.OutboxEntry{ID: "b"}
	entryC := &domain.OutboxEntry{ID: "c"}
	entryD := &domain.OutboxEntry{ID: "d"}
	entryE := &domain.OutboxEntry{ID: "e"}

	type opSummary struct {
		kind       registerOpKind
		id         string
		attempt    int
		deadLetter bool
	}
	summarize := func(ops []registerOp) []opSummary {
		out := make([]opSummary, len(ops))
		for i, op := range ops {
			out[i] = opSummary{kind: op.kind, id: op.id, attempt: op.attempt, deadLetter: op.deadLetter}
		}
		return out
	}

	tests := []struct {
		name           string
		ops            []registerOp
		limit          int
		journalSafe    bool
		want           []opSummary
		wantDropped    int64
		wantHitHardCap bool
	}{
		{
			name: "under limit is no-op without coalescing",
			ops: []registerOp{
				{kind: opEnqueue, id: "a", entry: entryA},
				{kind: opDispatched, id: "a", entry: entryA},
			},
			limit:       5,
			journalSafe: false,
			want: []opSummary{
				{kind: opEnqueue, id: "a"},
				{kind: opDispatched, id: "a"},
			},
			wantDropped:    0,
			wantHitHardCap: false,
		},
		{
			name: "exact limit is no-op",
			ops: []registerOp{
				{kind: opDispatched, id: "a", entry: entryA},
				{kind: opDelivered, id: "b", attempt: 1},
			},
			limit:       2,
			journalSafe: true,
			want: []opSummary{
				{kind: opDispatched, id: "a"},
				{kind: opDelivered, id: "b", attempt: 1},
			},
			wantDropped:    0,
			wantHitHardCap: false,
		},
		{
			name: "pass 1 coalesces superseded opEnqueue and older opRetry with zero drops",
			ops: []registerOp{
				{kind: opEnqueue, id: "a", entry: entryA},
				{kind: opEnqueue, id: "b", entry: entryB},
				{kind: opRetry, id: "c", attempt: 1},
				{kind: opDispatched, id: "a", entry: entryA},
				{kind: opReplaced, id: "b", entry: entryB},
				{kind: opRetry, id: "c", attempt: 2},
				{kind: opRetry, id: "c", attempt: 3, deadLetter: true},
			},
			limit:       3,
			journalSafe: false,
			want: []opSummary{
				{kind: opDispatched, id: "a"},
				{kind: opReplaced, id: "b"},
				{kind: opRetry, id: "c", attempt: 3, deadLetter: true},
			},
			wantDropped:    0,
			wantHitHardCap: false,
		},
		{
			name: "pass 1 does not coalesce opEnqueue when only opDelivered or different ID present",
			ops: []registerOp{
				{kind: opEnqueue, id: "a", entry: entryA},
				{kind: opDelivered, id: "a", attempt: 1},
				{kind: opDispatched, id: "b", entry: entryB},
			},
			limit:       2,
			journalSafe: false,
			// Pass 1 keeps all 3, then Pass 2 drops the single opEnqueue("a").
			want: []opSummary{
				{kind: opDelivered, id: "a", attempt: 1},
				{kind: opDispatched, id: "b"},
			},
			wantDropped:    1,
			wantHitHardCap: false,
		},
		{
			name: "pass 2 drops oldest opEnqueue only up to excess",
			ops: []registerOp{
				{kind: opEnqueue, id: "a", entry: entryA},
				{kind: opDispatched, id: "b", entry: entryB},
				{kind: opEnqueue, id: "c", entry: entryC},
				{kind: opEnqueue, id: "d", entry: entryD},
			},
			limit:       3,
			journalSafe: false,
			want: []opSummary{
				{kind: opDispatched, id: "b"},
				{kind: opEnqueue, id: "c"},
				{kind: opEnqueue, id: "d"},
			},
			wantDropped:    1,
			wantHitHardCap: false,
		},
		{
			name: "pass 3 drops oldest journaled terminal ops when journalSafe and preserves non-terminal ops",
			ops: []registerOp{
				{kind: opDelivered, id: "a", attempt: 1, entry: entryA, onJournal: true},
				{kind: opDispatched, id: "b", entry: entryB},
				{kind: opUnconfirmed, id: "c", attempt: 1, entry: entryC, onJournal: true},
				{kind: opRetry, id: "d", attempt: 1, deadLetter: false},
				{kind: opRetry, id: "e", attempt: 3, deadLetter: true, onJournal: true},
				{kind: opReplaced, id: "f", entry: entryD},
			},
			limit:       3,
			journalSafe: true,
			// Drops a(opDelivered), c(opUnconfirmed), e(opRetry deadLetter); keeps b(opDispatched), d(opRetry non-deadLetter), f(opReplaced).
			want: []opSummary{
				{kind: opDispatched, id: "b"},
				{kind: opRetry, id: "d", attempt: 1, deadLetter: false},
				{kind: opReplaced, id: "f"},
			},
			wantDropped:    3,
			wantHitHardCap: false,
		},
		{
			name: "pass 3 does not drop pre-outage unjournaled terminal ops even when journalSafe",
			ops: []registerOp{
				{kind: opDelivered, id: "pre-outage", attempt: 1, entry: entryA, onJournal: false},
				{kind: opDelivered, id: "journaled", attempt: 1, entry: entryB, onJournal: true},
				{kind: opDispatched, id: "c", entry: entryC},
			},
			limit:       2,
			journalSafe: true,
			want: []opSummary{
				{kind: opDelivered, id: "pre-outage", attempt: 1},
				{kind: opDispatched, id: "c"},
			},
			wantDropped:    1,
			wantHitHardCap: false,
		},
		{
			name: "pass 3 skipped when journalSafe is false so pass 4 hard-trims oldest",
			ops: []registerOp{
				{kind: opDelivered, id: "a", attempt: 1, entry: entryA},
				{kind: opDispatched, id: "b", entry: entryB},
				{kind: opUnconfirmed, id: "c", attempt: 1, entry: entryC},
				{kind: opDispatched, id: "d", entry: entryD},
			},
			limit:       2,
			journalSafe: false,
			want: []opSummary{
				{kind: opUnconfirmed, id: "c", attempt: 1},
				{kind: opDispatched, id: "d"},
			},
			wantDropped:    2,
			wantHitHardCap: true,
		},
		{
			name: "pass 4 hard cap trims oldest non-terminal ops even when journalSafe is true",
			ops: []registerOp{
				{kind: opDispatched, id: "a", entry: entryA},
				{kind: opRetry, id: "b", attempt: 1, deadLetter: false},
				{kind: opDispatched, id: "c", entry: entryC},
				{kind: opDispatched, id: "d", entry: entryD},
			},
			limit:       2,
			journalSafe: true,
			want: []opSummary{
				{kind: opDispatched, id: "c"},
				{kind: opDispatched, id: "d"},
			},
			wantDropped:    2,
			wantHitHardCap: true,
		},
		{
			name: "multi-pass cascade through all 4 passes",
			ops: []registerOp{
				{kind: opEnqueue, id: "coal", entry: entryA},                 // Pass 1 coalesced (0 drop)
				{kind: opRetry, id: "r1", attempt: 1},                        // Pass 1 coalesced (0 drop)
				{kind: opEnqueue, id: "enq", entry: entryB},                  // Pass 2 dropped (+1)
				{kind: opDelivered, id: "term", attempt: 1, onJournal: true}, // Pass 3 dropped (+1)
				{kind: opDispatched, id: "coal", entry: entryA},              // Pass 4 trimmed (+1)
				{kind: opRetry, id: "r1", attempt: 2},                        // kept
				{kind: opDispatched, id: "keep", entry: entryE},              // kept
			},
			limit:       2,
			journalSafe: true,
			want: []opSummary{
				{kind: opRetry, id: "r1", attempt: 2},
				{kind: opDispatched, id: "keep"},
			},
			wantDropped:    3,
			wantHitHardCap: true,
		},
		{
			name: "zero and negative limit clamp safely to zero",
			ops: []registerOp{
				{kind: opDispatched, id: "a", entry: entryA},
				{kind: opDispatched, id: "b", entry: entryB},
			},
			limit:          -5,
			journalSafe:    false,
			want:           []opSummary{},
			wantDropped:    2,
			wantHitHardCap: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := append([]registerOp(nil), tc.ops...)
			origCap := cap(buf)
			got, dropped, hitHardCap := compactRegisterOps(buf, tc.limit, tc.journalSafe)

			if dropped != tc.wantDropped {
				t.Fatalf("dropped = %d, want %d", dropped, tc.wantDropped)
			}
			if hitHardCap != tc.wantHitHardCap {
				t.Fatalf("hitHardCap = %v, want %v", hitHardCap, tc.wantHitHardCap)
			}
			if gotSum := summarize(got); !slices.Equal(gotSum, tc.want) {
				t.Fatalf("compacted = %+v, want %+v", gotSum, tc.want)
			}

			// Verify every dropped tail slot in the backing array is zeroed for GC.
			full := got[:origCap]
			for i := len(got); i < origCap; i++ {
				if full[i].entry != nil || full[i].id != "" || full[i].reason != "" || full[i].attempt != 0 {
					t.Fatalf("tail slot %d was not cleared: %+v", i, full[i])
				}
			}
		})
	}
}

type lockProbeHandler struct {
	mu        *sync.Mutex
	lockHeld  bool
	warnCount int
	probeMu   sync.Mutex
}

func (h *lockProbeHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *lockProbeHandler) Handle(_ context.Context, rec slog.Record) error {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	if rec.Level == slog.LevelWarn {
		h.warnCount++
		if h.mu.TryLock() {
			h.mu.Unlock()
		} else {
			h.lockHeld = true
		}
	}
	return nil
}

func (h *lockProbeHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *lockProbeHandler) WithGroup(string) slog.Handler      { return h }

func TestAlertRegister_AddLogsHardCapOutsideMutex(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	probe := &lockProbeHandler{}
	reg := newAlertRegister(memory.New(), "sched/boot", clk, slog.New(probe))
	probe.mu = &reg.mu
	reg.maxOps = 2

	reg.add(
		registerOp{kind: opDispatched, id: "1", entry: &domain.OutboxEntry{ID: "1"}},
		registerOp{kind: opDispatched, id: "2", entry: &domain.OutboxEntry{ID: "2"}},
		registerOp{kind: opDispatched, id: "3", entry: &domain.OutboxEntry{ID: "3"}},
		registerOp{kind: opDispatched, id: "4", entry: &domain.OutboxEntry{ID: "4"}},
	)

	if probe.lockHeld {
		t.Fatal("warnHardCap logged while alertRegister.mu was still held")
	}
	if probe.warnCount != 1 {
		t.Fatalf("expected exactly 1 hard-cap warning, got %d", probe.warnCount)
	}
	if got := reg.opsDropped.Load(); got != 2 {
		t.Fatalf("opsDropped = %d, want 2", got)
	}
}

func TestEvaluateFreshnessCandidates(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) *time.Time {
		v := base.Add(d)
		return &v
	}
	zeroTime := time.Time{}

	tests := []struct {
		name string
		in   *freshnessEvalInput
		want []freshnessCandidate
	}{
		{
			name: "nil input returns nil",
			in:   nil,
			want: nil,
		},
		{
			name: "empty fresh indexes returns nil",
			in:   &freshnessEvalInput{now: base.Add(time.Hour), activatedAt: base},
			want: nil,
		},
		{
			name: "exact threshold boundary is not stale while +1ns is stale",
			in: &freshnessEvalInput{
				now:         base.Add(60 * time.Second),
				activatedAt: base,
				freshHosts:  []string{"exact-host", "stale-host"},
				hostCfg: map[string]domain.Host{
					"exact-host": {Name: "exact-host", CheckFreshness: true, FreshnessThreshold: 60 * time.Second, CheckCommand: "chk", Realm: "All"},
					"stale-host": {Name: "stale-host", CheckFreshness: true, FreshnessThreshold: 60*time.Second - time.Nanosecond, CheckCommand: "chk", Realm: "EU"},
				},
				hosts: map[string]*domain.HostStatus{
					"exact-host": {Name: "exact-host"},
					"stale-host": {Name: "stale-host"},
				},
			},
			want: []freshnessCandidate{
				{key: makeCheckKey(domain.ObjectHost, "stale-host", ""), realm: "EU"},
			},
		},
		{
			name: "falls back from activatedAt to startedAt and respects non-zero LastCheck",
			in: &freshnessEvalInput{
				now:         base.Add(90 * time.Second),
				activatedAt: time.Time{},
				startedAt:   base,
				freshHosts:  []string{"zero-last", "recent-last", "old-last"},
				hostCfg: map[string]domain.Host{
					"zero-last":   {Name: "zero-last", CheckFreshness: true, FreshnessThreshold: 60 * time.Second, CheckCommand: "chk", Realm: "R1"},
					"recent-last": {Name: "recent-last", CheckFreshness: true, FreshnessThreshold: 60 * time.Second, CheckCommand: "chk", Realm: "R1"},
					"old-last":    {Name: "old-last", CheckFreshness: true, FreshnessThreshold: 60 * time.Second, CheckCommand: "chk", Realm: "R2"},
				},
				hosts: map[string]*domain.HostStatus{
					"zero-last":   {Name: "zero-last", LastCheck: &zeroTime},
					"recent-last": {Name: "recent-last", LastCheck: ts(45 * time.Second)},
					"old-last":    {Name: "old-last", LastCheck: ts(10 * time.Second)},
				},
			},
			want: []freshnessCandidate{
				{key: makeCheckKey(domain.ObjectHost, "zero-last", ""), realm: "R1"},
				{key: makeCheckKey(domain.ObjectHost, "old-last", ""), realm: "R2"},
			},
		},
		{
			name: "respects config guards including BPRule, disabled freshness, zero threshold, empty command, missing status",
			in: &freshnessEvalInput{
				now:         base.Add(10 * time.Minute),
				activatedAt: base,
				freshHosts:  []string{"no-cfg", "no-status", "nil-status", "disabled", "zero-thr", "no-cmd", "ok-host"},
				freshSvcs: []domain.ServiceKey{
					{HostName: "h1", Description: "bp-svc"},
					{HostName: "h1", Description: "no-cmd"},
					{HostName: "h1", Description: "nil-status"},
					{HostName: "h1", Description: "ok-svc"},
				},
				hostCfg: map[string]domain.Host{
					"no-status":  {Name: "no-status", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
					"nil-status": {Name: "nil-status", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
					"disabled":   {Name: "disabled", CheckFreshness: false, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
					"zero-thr":   {Name: "zero-thr", CheckFreshness: true, FreshnessThreshold: 0, CheckCommand: "chk"},
					"no-cmd":     {Name: "no-cmd", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: ""},
					"ok-host":    {Name: "ok-host", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
				},
				hosts: map[string]*domain.HostStatus{
					"nil-status": nil,
					"disabled":   {Name: "disabled"},
					"zero-thr":   {Name: "zero-thr"},
					"no-cmd":     {Name: "no-cmd"},
					"ok-host":    {Name: "ok-host"},
				},
				svcCfg: map[domain.ServiceKey]domain.Service{
					{HostName: "h1", Description: "bp-svc"}:     {HostName: "h1", Description: "bp-svc", BPRule: "h1,ok-svc", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
					{HostName: "h1", Description: "no-cmd"}:     {HostName: "h1", Description: "no-cmd", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: ""},
					{HostName: "h1", Description: "nil-status"}: {HostName: "h1", Description: "nil-status", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
					{HostName: "h1", Description: "ok-svc"}:     {HostName: "h1", Description: "ok-svc", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "US"},
				},
				svcs: map[domain.ServiceKey]*domain.ServiceStatus{
					{HostName: "h1", Description: "bp-svc"}:     {HostName: "h1", Description: "bp-svc"},
					{HostName: "h1", Description: "no-cmd"}:     {HostName: "h1", Description: "no-cmd"},
					{HostName: "h1", Description: "nil-status"}: nil,
					{HostName: "h1", Description: "ok-svc"}:     {HostName: "h1", Description: "ok-svc"},
				},
			},
			want: []freshnessCandidate{
				{key: makeCheckKey(domain.ObjectHost, "ok-host", ""), realm: "All"},
				{key: makeCheckKey(domain.ObjectService, "h1", "ok-svc"), realm: "US"},
			},
		},
		{
			name: "respects lastFreshnessTrigger throttle, queued due time, and in-flight checks",
			in: &freshnessEvalInput{
				now:         base.Add(5 * time.Minute),
				activatedAt: base,
				freshHosts:  []string{"throttled", "throttle-expired", "queued-due-now", "queued-overdue", "queued-future", "inflight-host"},
				freshSvcs: []domain.ServiceKey{
					{HostName: "h1", Description: "inflight-svc"},
					{HostName: "h1", Description: "ready-svc"},
				},
				hostCfg: map[string]domain.Host{
					"throttled":        {Name: "throttled", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
					"throttle-expired": {Name: "throttle-expired", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
					"queued-due-now":   {Name: "queued-due-now", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
					"queued-overdue":   {Name: "queued-overdue", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
					"queued-future":    {Name: "queued-future", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
					"inflight-host":    {Name: "inflight-host", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
				},
				hosts: map[string]*domain.HostStatus{
					"throttled":        {Name: "throttled"},
					"throttle-expired": {Name: "throttle-expired"},
					"queued-due-now":   {Name: "queued-due-now"},
					"queued-overdue":   {Name: "queued-overdue"},
					"queued-future":    {Name: "queued-future"},
					"inflight-host":    {Name: "inflight-host"},
				},
				svcCfg: map[domain.ServiceKey]domain.Service{
					{HostName: "h1", Description: "inflight-svc"}: {HostName: "h1", Description: "inflight-svc", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "All"},
					{HostName: "h1", Description: "ready-svc"}:    {HostName: "h1", Description: "ready-svc", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk", Realm: "APAC"},
				},
				svcs: map[domain.ServiceKey]*domain.ServiceStatus{
					{HostName: "h1", Description: "inflight-svc"}: {HostName: "h1", Description: "inflight-svc"},
					{HostName: "h1", Description: "ready-svc"}:    {HostName: "h1", Description: "ready-svc"},
				},
				lastFreshnessTrigger: map[checkKey]time.Time{
					makeCheckKey(domain.ObjectHost, "throttled", ""):        base.Add(4*time.Minute + time.Second),
					makeCheckKey(domain.ObjectHost, "throttle-expired", ""): base.Add(4 * time.Minute), // exactly threshold elapsed -> allowed
				},
				queuedKeys: map[checkKey]*scheduledItem{
					makeCheckKey(domain.ObjectHost, "queued-due-now", ""): {dueAt: base.Add(5 * time.Minute)},
					makeCheckKey(domain.ObjectHost, "queued-overdue", ""): {dueAt: base.Add(4 * time.Minute)},
					makeCheckKey(domain.ObjectHost, "queued-future", ""):  {dueAt: base.Add(6 * time.Minute)},
				},
				inflight: map[string]*inflightLease{
					"nil-lease": nil,
					"l1":        {req: domain.CheckRequest{ObjectType: domain.ObjectHost, HostName: "inflight-host"}},
					"l2":        {req: domain.CheckRequest{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "inflight-svc"}},
				},
			},
			want: []freshnessCandidate{
				{key: makeCheckKey(domain.ObjectHost, "throttle-expired", ""), realm: "All"},
				{key: makeCheckKey(domain.ObjectHost, "queued-future", ""), realm: "All"},
				{key: makeCheckKey(domain.ObjectService, "h1", "ready-svc"), realm: "APAC"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := evaluateFreshnessCandidates(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("candidates = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestEvaluateFreshnessCandidates_ZeroAllocsWhenNothingStale(t *testing.T) {
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	recent := base.Add(30 * time.Second)
	sk := domain.ServiceKey{HostName: "h1", Description: "HTTP"}
	in := freshnessEvalInput{
		now:         base.Add(50 * time.Second),
		activatedAt: base,
		freshHosts:  []string{"h1", "h2"},
		freshSvcs:   []domain.ServiceKey{sk},
		hostCfg: map[string]domain.Host{
			"h1": {Name: "h1", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
			"h2": {Name: "h2", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
		},
		hosts: map[string]*domain.HostStatus{
			"h1": {Name: "h1", LastCheck: &recent},
			"h2": {Name: "h2"},
		},
		svcCfg: map[domain.ServiceKey]domain.Service{
			sk: {HostName: "h1", Description: "HTTP", CheckFreshness: true, FreshnessThreshold: time.Minute, CheckCommand: "chk"},
		},
		svcs: map[domain.ServiceKey]*domain.ServiceStatus{
			sk: {HostName: "h1", Description: "HTTP", LastCheck: &recent},
		},
		inflight: map[string]*inflightLease{
			"lease-1": {req: domain.CheckRequest{ObjectType: domain.ObjectHost, HostName: "h1"}},
		},
	}

	allocs := testing.AllocsPerRun(100, func() {
		if got := evaluateFreshnessCandidates(&in); len(got) != 0 {
			t.Fatalf("expected no stale candidates, got %+v", got)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs when nothing is stale, got %v", allocs)
	}
}

func TestPlanClaimOutcomes(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mkAlert := func(id, host string, term int64, attempts int) *queuedAlert {
		return &queuedAlert{
			entry: domain.OutboxEntry{
				ID:       id,
				HostTerm: term,
				Attempts: attempts,
				Request:  domain.NotificationRequest{ID: id, HostName: host},
			},
		}
	}
	alertIDs := func(as []*queuedAlert) []string {
		out := make([]string, len(as))
		for i, a := range as {
			out[i] = a.id()
		}
		return out
	}
	requeueIDs := func(rqs []claimRequeue) []string {
		out := make([]string, len(rqs))
		for i, rq := range rqs {
			out[i] = rq.alert.id()
		}
		return out
	}

	tests := []struct {
		name               string
		in                 *claimReconcileInput
		wantHandOver       []string
		wantRequeue        []string
		wantDelayedIDs     map[string]time.Time
		wantAlreadyHandled []string
		wantRegisterOps    []registerOp
		wantMarkDisowned   bool
		wantRecordClaimErr bool
	}{
		{
			name: "nil input returns empty plan",
			in:   nil,
		},
		{
			name: "register unavailable while active requeues batch without recording error",
			in: &claimReconcileInput{
				batch:       []*queuedAlert{mkAlert("a1", "h1", 1, 1), mkAlert("a2", "h2", 2, 1)},
				claimErr:    fmt.Errorf("wrapped: %w", errRegisterUnavailable),
				steppedDown: false,
				now:         now,
			},
			wantRequeue:        []string{"a1", "a2"},
			wantRecordClaimErr: false,
		},
		{
			name: "unexpected claim error while active records error and requeues batch",
			in: &claimReconcileInput{
				batch:       []*queuedAlert{mkAlert("a1", "h1", 1, 1)},
				claimErr:    errors.New("db timeout"),
				steppedDown: false,
				now:         now,
			},
			wantRequeue:        []string{"a1"},
			wantRecordClaimErr: true,
		},
		{
			name: "claim error after step-down records error and drops batch",
			in: &claimReconcileInput{
				batch:       []*queuedAlert{mkAlert("a1", "h1", 1, 1)},
				claimErr:    store.ErrStaleEpoch,
				steppedDown: true,
				now:         now,
			},
			wantRecordClaimErr: true,
		},
		{
			name: "register unavailable after step-down drops batch without recording error",
			in: &claimReconcileInput{
				batch:       []*queuedAlert{mkAlert("a1", "h1", 1, 1)},
				claimErr:    errRegisterUnavailable,
				steppedDown: true,
				now:         now,
			},
			wantRecordClaimErr: false,
		},
		{
			name: "granted alerts hand over when active and context live",
			in: &claimReconcileInput{
				batch:  []*queuedAlert{mkAlert("a1", "h1", 3, 1), mkAlert("a2", "h2", 4, 2)},
				claims: domain.OutboxClaims{Granted: []string{"a1", "a2"}},
				now:    now,
			},
			wantHandOver: []string{"a1", "a2"},
		},
		{
			name: "granted alert on step-down emits opRetry and beats ctxCanceled",
			in: &claimReconcileInput{
				batch: []*queuedAlert{
					mkAlert("g1", "h1", 1, 2),
					mkAlert("no1", "h1", 1, 1),
					mkAlert("seen", "h2", 2, 1),
				},
				claims: domain.OutboxClaims{
					Granted:  []string{"g1"},
					NotOwned: []string{"no1"},
				},
				steppedDown: true,
				ctxCanceled: true,
				now:         now,
				ownedTerms:  map[string]int64{"h1": 1, "h2": 2},
			},
			wantAlreadyHandled: []string{"no1", "seen"},
			wantRegisterOps: []registerOp{{
				kind:        opRetry,
				id:          "g1",
				attempt:     2,
				reason:      "scheduler stepped down",
				nextAttempt: now,
			}},
			wantMarkDisowned: false,
		},
		{
			name: "granted alert with canceled context requeues immediately while notOwned gets delay",
			in: &claimReconcileInput{
				batch: []*queuedAlert{
					mkAlert("g1", "h1", 1, 1),
					mkAlert("no1", "h2", 5, 1),
				},
				claims: domain.OutboxClaims{
					Granted:  []string{"g1"},
					NotOwned: []string{"no1"},
				},
				ctxCanceled: true,
				now:         now,
				ownedTerms:  map[string]int64{"h1": 1, "h2": 5},
			},
			wantRequeue:      []string{"g1", "no1"},
			wantDelayedIDs:   map[string]time.Time{"no1": now.Add(notOwnedRetryDelay)},
			wantMarkDisowned: true,
		},
		{
			name: "mixed active batch partitions handover, disowned delay, stale-term drop, and already-handled",
			in: &claimReconcileInput{
				batch: []*queuedAlert{
					mkAlert("granted-ok", "h1", 2, 1),
					mkAlert("not-owned-same-term", "h2", 3, 1),
					mkAlert("not-owned-unknown-term", "h-unknown", -1, 1),
					mkAlert("not-owned-old-term", "h2", 2, 1),
					mkAlert("already-done", "h1", 2, 1),
					mkAlert("both-granted-wins", "h1", 2, 1),
				},
				claims: domain.OutboxClaims{
					Granted:  []string{"granted-ok", "both-granted-wins"},
					NotOwned: []string{"not-owned-same-term", "not-owned-unknown-term", "not-owned-old-term", "both-granted-wins"},
				},
				now:        now,
				ownedTerms: map[string]int64{"h1": 2, "h2": 3},
			},
			wantHandOver: []string{"granted-ok", "both-granted-wins"},
			wantRequeue:  []string{"not-owned-same-term", "not-owned-unknown-term"},
			wantDelayedIDs: map[string]time.Time{
				"not-owned-same-term":    now.Add(notOwnedRetryDelay),
				"not-owned-unknown-term": now.Add(notOwnedRetryDelay),
			},
			wantAlreadyHandled: []string{"not-owned-old-term", "already-done"},
			wantMarkDisowned:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan := planClaimOutcomes(tc.in)

			if plan.recordClaimErr != tc.wantRecordClaimErr {
				t.Fatalf("recordClaimErr = %v, want %v", plan.recordClaimErr, tc.wantRecordClaimErr)
			}
			if plan.markDisowned != tc.wantMarkDisowned {
				t.Fatalf("markDisowned = %v, want %v", plan.markDisowned, tc.wantMarkDisowned)
			}
			if got := alertIDs(plan.handOver); !slices.Equal(got, tc.wantHandOver) {
				t.Fatalf("handOver = %v, want %v", got, tc.wantHandOver)
			}
			if got := requeueIDs(plan.requeue); !slices.Equal(got, tc.wantRequeue) {
				t.Fatalf("requeue = %v, want %v", got, tc.wantRequeue)
			}
			if got := alertIDs(plan.alreadyHandled); !slices.Equal(got, tc.wantAlreadyHandled) {
				t.Fatalf("alreadyHandled = %v, want %v", got, tc.wantAlreadyHandled)
			}
			if !slices.Equal(plan.registerOps, tc.wantRegisterOps) {
				t.Fatalf("registerOps = %+v, want %+v", plan.registerOps, tc.wantRegisterOps)
			}
			for _, rq := range plan.requeue {
				// Pure planner must not mutate queuedAlert.notBefore directly.
				if !rq.alert.notBefore.IsZero() {
					t.Fatalf("planClaimOutcomes mutated alert %q notBefore=%v", rq.alert.id(), rq.alert.notBefore)
				}
				wantDelay, expectDelay := tc.wantDelayedIDs[rq.alert.id()]
				if rq.hasNotBefore != expectDelay {
					t.Fatalf("alert %q hasNotBefore=%v, want %v", rq.alert.id(), rq.hasNotBefore, expectDelay)
				}
				if expectDelay && !rq.notBefore.Equal(wantDelay) {
					t.Fatalf("alert %q notBefore=%v, want %v", rq.alert.id(), rq.notBefore, wantDelay)
				}
			}
		})
	}
}

func TestPartitionReplayedResults(t *testing.T) {
	leasedAt := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	skew := 5 * time.Second

	inflight := map[string]*inflightLease{
		"req-svc": {
			req:      domain.CheckRequest{ID: "req-svc", ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP"},
			leasedAt: leasedAt,
		},
		"req-host": {
			req:      domain.CheckRequest{ID: "req-host", ObjectType: domain.ObjectHost, HostName: "h1"},
			leasedAt: leasedAt,
		},
		"req-nil": nil,
	}

	reqIDs := func(rs []domain.CheckResult) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = r.RequestID
		}
		return out
	}

	tests := []struct {
		name       string
		results    []domain.CheckResult
		wantOnTime []string
		wantLate   []string
	}{
		{
			name:       "empty results returns nil slices",
			results:    nil,
			wantOnTime: nil,
			wantLate:   nil,
		},
		{
			name: "passive check without lease is always onTime and normalizes empty ObjectType to service",
			results: []domain.CheckResult{
				{RequestID: "passive-1", HostName: "h1", ServiceDesc: "HTTP", Passive: true, CheckTime: leasedAt.Add(-time.Hour)},
			},
			wantOnTime: []string{"passive-1"},
			wantLate:   nil,
		},
		{
			name: "matching active host and service leases including exact skew boundary are onTime",
			results: []domain.CheckResult{
				{RequestID: "req-host", ObjectType: domain.ObjectHost, HostName: "h1", CheckTime: leasedAt},
				{RequestID: "req-svc", ObjectType: "", HostName: "h1", ServiceDesc: "HTTP", CheckTime: leasedAt.Add(-skew)},
			},
			wantOnTime: []string{"req-host", "req-svc"},
			wantLate:   nil,
		},
		{
			name: "check time older than leasedAt minus clockSkew is late",
			results: []domain.CheckResult{
				{RequestID: "req-svc", ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP", CheckTime: leasedAt.Add(-skew - time.Nanosecond)},
			},
			wantOnTime: nil,
			wantLate:   []string{"req-svc"},
		},
		{
			name: "request ID reuse mismatch on ObjectType, HostName, ServiceDesc, missing or nil lease is late",
			results: []domain.CheckResult{
				{RequestID: "req-host", ObjectType: domain.ObjectService, HostName: "h1", CheckTime: leasedAt},
				{RequestID: "req-svc", ObjectType: domain.ObjectService, HostName: "h2", ServiceDesc: "HTTP", CheckTime: leasedAt},
				{RequestID: "req-svc", ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "SSH", CheckTime: leasedAt},
				{RequestID: "req-missing", ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP", CheckTime: leasedAt},
				{RequestID: "req-nil", ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP", CheckTime: leasedAt},
			},
			wantOnTime: nil,
			wantLate:   []string{"req-host", "req-svc", "req-svc", "req-missing", "req-nil"},
		},
		{
			name: "mixed batch preserves relative order in both partitions",
			results: []domain.CheckResult{
				{RequestID: "late-1", HostName: "h1", ServiceDesc: "HTTP", CheckTime: leasedAt},
				{RequestID: "req-svc", HostName: "h1", ServiceDesc: "HTTP", CheckTime: leasedAt},
				{RequestID: "late-2", ObjectType: domain.ObjectHost, HostName: "h1", CheckTime: leasedAt},
				{RequestID: "req-host", ObjectType: domain.ObjectHost, HostName: "h1", CheckTime: leasedAt.Add(time.Second)},
			},
			wantOnTime: []string{"req-svc", "req-host"},
			wantLate:   []string{"late-1", "late-2"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.results)
			onTime, late := partitionReplayedResults(tc.results, inflight, skew)
			if !slices.Equal(reqIDs(onTime), tc.wantOnTime) {
				t.Fatalf("onTime = %v, want %v", reqIDs(onTime), tc.wantOnTime)
			}
			if !slices.Equal(reqIDs(late), tc.wantLate) {
				t.Fatalf("late = %v, want %v", reqIDs(late), tc.wantLate)
			}
			// Input slice elements must not be mutated (e.g. ObjectType normalization stays in outputs).
			for i := range orig {
				if tc.results[i].ObjectType != orig[i].ObjectType {
					t.Fatalf("input results[%d].ObjectType mutated: got %q, want %q", i, tc.results[i].ObjectType, orig[i].ObjectType)
				}
			}
			for _, r := range onTime {
				if r.ObjectType != domain.ObjectHost && r.ObjectType != domain.ObjectService {
					t.Fatalf("unnormalized ObjectType in onTime: %q", r.ObjectType)
				}
			}
			for _, r := range late {
				if r.ObjectType != domain.ObjectHost && r.ObjectType != domain.ObjectService {
					t.Fatalf("unnormalized ObjectType in late: %q", r.ObjectType)
				}
			}
		})
	}
}

func TestComputeHostTopoDepthAndSortUnplannedChecks(t *testing.T) {
	hostCfg := map[string]domain.Host{
		"core":    {Name: "core"},
		"edge-a":  {Name: "edge-a", Parents: []string{"core"}},
		"edge-b":  {Name: "edge-b", Parents: []string{"core"}},
		"app-01":  {Name: "app-01", Parents: []string{"edge-a", "edge-b"}},
		"worker":  {Name: "worker", Parents: []string{"app-01"}},
		"cyc-a":   {Name: "cyc-a", Parents: []string{"cyc-b"}},
		"cyc-b":   {Name: "cyc-b", Parents: []string{"cyc-a"}},
		"ext-par": {Name: "ext-par", Parents: []string{"outside-slice"}},
	}
	sorted := []string{"app-01", "core", "cyc-a", "cyc-b", "edge-a", "edge-b", "ext-par", "worker"}
	depth := computeHostTopoDepth(sorted, hostCfg)

	if depth["core"] != 0 || depth["ext-par"] != 0 {
		t.Fatalf("expected root depth 0, got core=%d ext-par=%d", depth["core"], depth["ext-par"])
	}
	if depth["edge-a"] != 1 || depth["edge-b"] != 1 {
		t.Fatalf("expected depth 1 for edges, got %v", depth)
	}
	if depth["app-01"] != 2 || depth["worker"] != 3 {
		t.Fatalf("expected app-01=2 worker=3, got %v", depth)
	}

	unplanned := []checkKey{
		makeCheckKey(domain.ObjectService, "core", "Ping"),
		hostCheckKey("worker"),
		hostCheckKey("app-01"),
		makeCheckKey(domain.ObjectService, "worker", "Queue"),
		hostCheckKey("edge-b"),
		hostCheckKey("core"),
		hostCheckKey("edge-a"),
	}
	sortUnplannedChecks(unplanned, depth)

	want := []checkKey{
		hostCheckKey("core"),
		hostCheckKey("edge-a"),
		hostCheckKey("edge-b"),
		hostCheckKey("app-01"),
		hostCheckKey("worker"),
		makeCheckKey(domain.ObjectService, "core", "Ping"),
		makeCheckKey(domain.ObjectService, "worker", "Queue"),
	}
	if !slices.Equal(unplanned, want) {
		t.Fatalf("sortUnplannedChecks =\n%v\nwant\n%v", unplanned, want)
	}
}

func TestHasPendingActiveParent(t *testing.T) {
	hostCfg := map[string]domain.Host{
		"gw":      {Name: "gw", CheckCommand: "chk", CheckPeriod: "24x7"},
		"gw2":     {Name: "gw2", CheckCommand: "chk", CheckPeriod: "24x7"},
		"passive": {Name: "passive", CheckCommand: ""},
		"child":   {Name: "child", Parents: []string{"gw"}},
		"dual":    {Name: "dual", Parents: []string{"gw", "gw2"}},
		"pchild":  {Name: "pchild", Parents: []string{"passive"}},
	}
	alwaysActive := func(string) bool { return true }
	neverActive := func(string) bool { return false }

	t.Run("single active pending parent returns true", func(t *testing.T) {
		hosts := map[string]*domain.HostStatus{
			"gw":    {Name: "gw", State: domain.HostPending, ActiveChecksEnabled: true},
			"child": {Name: "child", State: domain.HostDown},
		}
		if !hasPendingActiveParent("child", hostCfg, hosts, alwaysActive) {
			t.Fatal("expected hold while sole active parent is PENDING")
		}
		if hasPendingActiveParent("child", hostCfg, hosts, neverActive) {
			t.Fatal("must not hold when parent check period is inactive")
		}
	})

	t.Run("dual parent with one UP returns false", func(t *testing.T) {
		hosts := map[string]*domain.HostStatus{
			"gw":   {Name: "gw", State: domain.HostUp, ActiveChecksEnabled: true},
			"gw2":  {Name: "gw2", State: domain.HostPending, ActiveChecksEnabled: true},
			"dual": {Name: "dual", State: domain.HostDown},
		}
		if hasPendingActiveParent("dual", hostCfg, hosts, alwaysActive) {
			t.Fatal("must not hold when another parent is already UP")
		}
	})

	t.Run("dual parent with one DOWN and one PENDING returns true", func(t *testing.T) {
		hosts := map[string]*domain.HostStatus{
			"gw":   {Name: "gw", State: domain.HostDown, ActiveChecksEnabled: true},
			"gw2":  {Name: "gw2", State: domain.HostPending, ActiveChecksEnabled: true},
			"dual": {Name: "dual", State: domain.HostDown},
		}
		if !hasPendingActiveParent("dual", hostCfg, hosts, alwaysActive) {
			t.Fatal("expected hold when one parent is DOWN and the other is PENDING")
		}
	})

	t.Run("passive-only pending parent returns false", func(t *testing.T) {
		hosts := map[string]*domain.HostStatus{
			"passive": {Name: "passive", State: domain.HostPending, ActiveChecksEnabled: false},
			"pchild":  {Name: "pchild", State: domain.HostDown},
		}
		if hasPendingActiveParent("pchild", hostCfg, hosts, alwaysActive) {
			t.Fatal("must not hold for passive-only parent")
		}
	})
}
