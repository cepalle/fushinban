// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestBuildUnconfirmedBrok(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	req := &domain.NotificationRequest{
		ObjectType:       domain.ObjectService,
		HostName:         "web-01",
		ServiceDesc:      "HTTP",
		NotificationType: domain.NotificationProblem,
		State:            "CRITICAL",
		ContactName:      "oncall",
		CommandName:      "notify_email",
	}
	brok := buildUnconfirmedBrok(req, "owner lost", now)
	if brok.typ != domain.BrokNotification || !brok.ts.Equal(now) {
		t.Fatalf("unexpected brok header: typ=%q ts=%v", brok.typ, brok.ts)
	}
	entry, ok := brok.payload.(domain.NotificationLogEntry)
	if !ok {
		t.Fatalf("unexpected payload type %T", brok.payload)
	}
	want := domain.NotificationLogEntry{
		ObjectType:       domain.ObjectService,
		HostName:         "web-01",
		ServiceDesc:      "HTTP",
		NotificationType: domain.NotificationProblem,
		State:            "CRITICAL",
		ContactName:      "oncall",
		CommandName:      "notify_email",
		Output:           "unconfirmed: owner lost",
		OccurredAt:       now,
	}
	if entry != want {
		t.Fatalf("payload = %+v, want %+v", entry, want)
	}
}

func TestPlanHandedAlertExpirations(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mkInflight := func(id, host, instance string, attempts int, handedAt, deadline time.Time) *inflightAlert {
		return &inflightAlert{
			queuedAlert: &queuedAlert{
				entry: domain.OutboxEntry{
					ID:       id,
					Attempts: attempts,
					Request: domain.NotificationRequest{
						ID:               id,
						ObjectType:       domain.ObjectHost,
						HostName:         host,
						ContactName:      "oncall",
						CommandName:      "notify",
						NotificationType: domain.NotificationProblem,
						State:            "DOWN",
					},
				},
			},
			handedAt: handedAt,
			deadline: deadline,
			instance: instance,
		}
	}

	tests := []struct {
		name           string
		handed         map[string]*inflightAlert
		instances      map[string]time.Time
		wantExpiredIDs []string
		wantPrune      []string
	}{
		{
			name: "empty maps produce empty plan",
		},
		{
			name: "not past deadline stays handed even when reactionner silent",
			handed: map[string]*inflightAlert{
				"a1": mkInflight("a1", "h1", "r-dead", 1, now.Add(-20*time.Minute), now.Add(time.Nanosecond)),
			},
			instances: map[string]time.Time{
				"r-dead": now.Add(-5 * time.Minute),
			},
		},
		{
			name: "past deadline with alive reactionner below maxAlertWait stays handed",
			handed: map[string]*inflightAlert{
				"a1": mkInflight("a1", "h1", "r-live", 1, now.Add(-maxAlertWait+time.Nanosecond), now),
			},
			instances: map[string]time.Time{
				"r-live": now.Add(-reactionnerSilence + time.Nanosecond),
			},
		},
		{
			name: "past deadline with alive reactionner at exact maxAlertWait expires",
			handed: map[string]*inflightAlert{
				"a1": mkInflight("a1", "h1", "r-live", 2, now.Add(-maxAlertWait), now),
			},
			instances: map[string]time.Time{
				"r-live": now.Add(-5 * time.Second),
			},
			wantExpiredIDs: []string{"a1"},
		},
		{
			name: "past deadline at exact reactionnerSilence boundary expires",
			handed: map[string]*inflightAlert{
				"a1": mkInflight("a1", "h1", "r-silent", 1, now.Add(-time.Minute), now),
			},
			instances: map[string]time.Time{
				"r-silent": now.Add(-reactionnerSilence),
			},
			wantExpiredIDs: []string{"a1"},
		},
		{
			name: "past deadline with empty instance or unknown instance expires immediately",
			handed: map[string]*inflightAlert{
				"anon":    mkInflight("anon", "h1", "", 1, now.Add(-time.Second), now),
				"unknown": mkInflight("unknown", "h2", "r-missing", 3, now.Add(-time.Second), now),
				"nil-val": nil,
			},
			instances:      map[string]time.Time{},
			wantExpiredIDs: []string{"anon", "unknown"},
		},
		{
			name: "prunes instances at exact instanceMemory boundary and keeps newer ones",
			instances: map[string]time.Time{
				"keep":   now.Add(-instanceMemory + time.Nanosecond),
				"prune1": now.Add(-instanceMemory),
				"prune2": now.Add(-2 * time.Hour),
			},
			wantPrune: []string{"prune1", "prune2"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan := planHandedAlertExpirations(tc.handed, tc.instances, now)
			if !slices.Equal(plan.expiredIDs, tc.wantExpiredIDs) {
				t.Fatalf("expiredIDs = %v, want %v", plan.expiredIDs, tc.wantExpiredIDs)
			}
			if !slices.Equal(plan.pruneInstances, tc.wantPrune) {
				t.Fatalf("pruneInstances = %v, want %v", plan.pruneInstances, tc.wantPrune)
			}
			if len(plan.ops) != len(tc.wantExpiredIDs) || len(plan.broks) != len(tc.wantExpiredIDs) || len(plan.logs) != len(tc.wantExpiredIDs) {
				t.Fatalf("mismatched plan lengths: ops=%d broks=%d logs=%d want=%d", len(plan.ops), len(plan.broks), len(plan.logs), len(tc.wantExpiredIDs))
			}
			for i, id := range tc.wantExpiredIDs {
				f := tc.handed[id]
				if plan.ops[i].kind != opUnconfirmed || plan.ops[i].id != id || plan.ops[i].attempt != f.entry.Attempts || plan.ops[i].reason != unconfirmedLostReason {
					t.Fatalf("ops[%d] = %+v", i, plan.ops[i])
				}
				if plan.logs[i].id != id || plan.logs[i].host != f.entry.Request.HostName || plan.logs[i].reason != unconfirmedLostReason {
					t.Fatalf("logs[%d] = %+v", i, plan.logs[i])
				}
				entry := plan.broks[i].payload.(domain.NotificationLogEntry)
				if entry.Output != "unconfirmed: "+unconfirmedLostReason {
					t.Fatalf("broks[%d].Output = %q", i, entry.Output)
				}
			}
		})
	}
}

func TestPlanHandedAlertExpirations_ZeroAllocsWhenNothingExpired(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	handed := map[string]*inflightAlert{
		"a1": {
			queuedAlert: &queuedAlert{entry: domain.OutboxEntry{ID: "a1"}},
			handedAt:    now.Add(-5 * time.Second),
			deadline:    now.Add(25 * time.Second),
			instance:    "r1",
		},
	}
	instances := map[string]time.Time{"r1": now.Add(-2 * time.Second)}
	allocs := testing.AllocsPerRun(100, func() {
		plan := planHandedAlertExpirations(handed, instances, now)
		if len(plan.expiredIDs) != 0 || len(plan.pruneInstances) != 0 {
			t.Fatalf("unexpected expiration plan: %+v", plan)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs when nothing expires, got %v", allocs)
	}
}

func TestRetryAlertBackoff(t *testing.T) {
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{0, 1 * time.Second},
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{3, 8 * time.Second},
		{4, 16 * time.Second},
		{5, 32 * time.Second},
		{6, time.Minute},
		{7, time.Minute},
		{50, time.Minute},
	}
	for _, tc := range tests {
		if got := retryAlertBackoff(tc.failures); got != tc.want {
			t.Errorf("retryAlertBackoff(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
}

func TestPlanAlertRetry(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mkAlert := func(failures, maxAttempts, attempts int) *queuedAlert {
		return &queuedAlert{
			failures: failures,
			entry: domain.OutboxEntry{
				ID:          "alert-1",
				Attempts:    attempts,
				MaxAttempts: maxAttempts,
				Request: domain.NotificationRequest{
					ID:          "alert-1",
					HostName:    "h1",
					ServiceDesc: "HTTP",
					ContactName: "oncall",
				},
			},
		}
	}

	tests := []struct {
		name           string
		in             *alertRetryInput
		wantDeadLetter bool
		wantRequeue    bool
		wantDelay      time.Duration
		wantFailures   int
		wantHostTerm   int64
	}{
		{
			name: "first failure active with register and valid host term requeues with 2s backoff",
			in: &alertRetryInput{
				alert: mkAlert(0, 5, 1), reason: "dial refused", now: now,
				active: true, hasRegister: true, hostTerm: 7,
			},
			wantRequeue:  true,
			wantDelay:    2 * time.Second,
			wantFailures: 1,
			wantHostTerm: 7,
		},
		{
			name: "active without register requeues even with hostTerm -1",
			in: &alertRetryInput{
				alert: mkAlert(2, 5, 3), reason: "temp", now: now,
				active: true, hasRegister: false, hostTerm: -1,
			},
			wantRequeue:  true,
			wantDelay:    8 * time.Second,
			wantFailures: 3,
			wantHostTerm: -1,
		},
		{
			name: "active with register and unowned hostTerm -1 does not requeue locally",
			in: &alertRetryInput{
				alert: mkAlert(1, 5, 2), reason: "temp", now: now,
				active: true, hasRegister: true, hostTerm: -1,
			},
			wantRequeue:  false,
			wantDelay:    4 * time.Second,
			wantFailures: 2,
			wantHostTerm: -1,
		},
		{
			name: "inactive scheduler does not requeue locally",
			in: &alertRetryInput{
				alert: mkAlert(0, 5, 1), reason: "temp", now: now,
				active: false, hasRegister: true, hostTerm: 3,
			},
			wantRequeue:  false,
			wantDelay:    2 * time.Second,
			wantFailures: 1,
			wantHostTerm: 3,
		},
		{
			name: "6th failure caps backoff at 1 minute",
			in: &alertRetryInput{
				alert: mkAlert(5, 10, 6), reason: "temp", now: now,
				active: true, hasRegister: true, hostTerm: 1,
			},
			wantRequeue:  true,
			wantDelay:    time.Minute,
			wantFailures: 6,
			wantHostTerm: 1,
		},
		{
			name: "reaching MaxAttempts dead-letters and populates deadLog",
			in: &alertRetryInput{
				alert: mkAlert(4, 5, 5), reason: "smtp 550", now: now,
				active: true, hasRegister: true, hostTerm: 2,
			},
			wantDeadLetter: true,
			wantRequeue:    false,
			wantDelay:      0,
			wantFailures:   5,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			origFailures := tc.in.alert.failures
			got := planAlertRetry(tc.in)
			if tc.in.alert.failures != origFailures {
				t.Fatalf("planAlertRetry mutated alert.failures: got %d want %d", tc.in.alert.failures, origFailures)
			}
			if got.deadLetter != tc.wantDeadLetter || got.op.deadLetter != tc.wantDeadLetter {
				t.Fatalf("deadLetter = %v (op=%v), want %v", got.deadLetter, got.op.deadLetter, tc.wantDeadLetter)
			}
			if got.requeue != tc.wantRequeue {
				t.Fatalf("requeue = %v, want %v", got.requeue, tc.wantRequeue)
			}
			if got.newFailures != tc.wantFailures {
				t.Fatalf("newFailures = %d, want %d", got.newFailures, tc.wantFailures)
			}
			wantNext := now.Add(tc.wantDelay)
			if !got.nextAttempt.Equal(wantNext) || !got.op.nextAttempt.Equal(wantNext) {
				t.Fatalf("nextAttempt = %v (op=%v), want %v", got.nextAttempt, got.op.nextAttempt, wantNext)
			}
			if tc.wantDeadLetter {
				if got.deadLog == nil || got.deadLog.id != "alert-1" || got.deadLog.attempts != tc.wantFailures || got.deadLog.err != tc.in.reason {
					t.Fatalf("unexpected deadLog: %+v", got.deadLog)
				}
			} else {
				if got.deadLog != nil {
					t.Fatalf("expected nil deadLog, got %+v", got.deadLog)
				}
				if got.newHostTerm != tc.wantHostTerm {
					t.Fatalf("newHostTerm = %d, want %d", got.newHostTerm, tc.wantHostTerm)
				}
			}
		})
	}
}

func TestPlanActionResults(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	sentAt := now.Add(-2 * time.Second)
	mkHanded := func(id, host string, attempts, failures, maxAttempts int) *inflightAlert {
		return &inflightAlert{
			queuedAlert: &queuedAlert{
				failures: failures,
				entry: domain.OutboxEntry{
					ID:          id,
					Attempts:    attempts,
					MaxAttempts: maxAttempts,
					Request: domain.NotificationRequest{
						ID:          id,
						HostName:    host,
						ContactName: "oncall",
					},
				},
			},
		}
	}

	t.Run("nil and empty inputs", func(t *testing.T) {
		if p := planActionResults(nil); len(p.ops) != 0 || p.stats != (actionResultsStats{}) {
			t.Fatalf("unexpected nil plan: %+v", p)
		}
		if p := planActionResults(&actionResultsInput{now: now}); len(p.ops) != 0 || p.stats != (actionResultsStats{}) {
			t.Fatalf("unexpected empty plan: %+v", p)
		}
	})

	t.Run("mixed batch covers delivered, retry, dead-letter, unconfirmed, stale mismatch, late success, and duplicate id", func(t *testing.T) {
		handed := map[string]*inflightAlert{
			"ok":     mkHanded("ok", "h1", 2, 0, 5),
			"retry":  mkHanded("retry", "h1", 1, 0, 5),
			"dead":   mkHanded("dead", "h1", 3, 2, 3),
			"unconf": mkHanded("unconf", "h1", 1, 0, 5),
			"wrong":  mkHanded("wrong", "h1", 2, 0, 5),
			"zeroAt": mkHanded("zeroAt", "h1", 2, 0, 5),
		}
		in := &actionResultsInput{
			results: []domain.NotificationResult{
				// Delivered with explicit SentAt.
				{RequestID: "ok", Attempt: 2, HostName: "h1", Success: true, Output: "sent", SentAt: sentAt},
				// Duplicate of "ok" in same batch must be treated as stale + late Success opDelivered.
				{RequestID: "ok", Attempt: 2, HostName: "h1", Success: true, Output: "sent"},
				// Attempt 0 accepted against handed attempt 2.
				{RequestID: "zeroAt", Attempt: 0, HostName: "h1", Success: true, Output: "ok"},
				// Attempt mismatch on still-handed alert: stale, NO opDelivered.
				{RequestID: "wrong", Attempt: 1, HostName: "h1", Success: true},
				// Unknown ID with Success=true: stale + late opDelivered.
				{RequestID: "late-ok", Attempt: 4, Success: true},
				// Unknown ID with empty RequestID: stale, NO opDelivered.
				{RequestID: "", Attempt: 1, Success: true},
				// Unknown ID with Success=false: stale, NO opDelivered.
				{RequestID: "late-fail", Attempt: 1, NotSent: true, Error: "err"},
				// Retryable NotSent.
				{RequestID: "retry", Attempt: 1, HostName: "h1", NotSent: true, Error: "conn refused"},
				// Dead-letter NotSent (using Output fallback when Error is empty).
				{RequestID: "dead", Attempt: 3, HostName: "h1", NotSent: true, Output: "permanent failure"},
				// Ambiguous failure -> unconfirmed with Error.
				{RequestID: "unconf", Attempt: 1, HostName: "h1", Error: "502 bad gateway"},
			},
			handed:      handed,
			now:         now,
			active:      true,
			hasRegister: true,
			ownedTerms:  map[string]int64{"h1": 9},
		}

		plan := planActionResults(in)

		wantStats := actionResultsStats{
			stale:       5, // duplicate ok, wrong attempt, late-ok, empty id, late-fail
			sent:        5, // ok, zeroAt, retry, dead, unconf
			unconfirmed: 1,
			deadLetter:  1,
			errors:      2, // dead + unconf
		}
		if plan.stats != wantStats {
			t.Fatalf("stats = %+v, want %+v", plan.stats, wantStats)
		}
		if wantRemove := []string{"ok", "zeroAt", "retry", "dead", "unconf"}; !slices.Equal(plan.removeHanded, wantRemove) {
			t.Fatalf("removeHanded = %v, want %v", plan.removeHanded, wantRemove)
		}
		if len(plan.retries) != 1 || plan.retries[0].alert.id() != "retry" || !plan.retries[0].requeue || plan.retries[0].hostTerm != 9 || !plan.retries[0].notBefore.Equal(now.Add(2*time.Second)) {
			t.Fatalf("unexpected retries: %+v", plan.retries)
		}
		if len(plan.deadLetterLogs) != 1 || plan.deadLetterLogs[0].id != "dead" || plan.deadLetterLogs[0].attempts != 3 || plan.deadLetterLogs[0].err != "permanent failure" {
			t.Fatalf("unexpected deadLetterLogs: %+v", plan.deadLetterLogs)
		}
		wantOps := []registerOp{
			{kind: opDelivered, id: "ok", attempt: 2},
			{kind: opDelivered, id: "ok", attempt: 2},
			{kind: opDelivered, id: "zeroAt", attempt: 2},
			{kind: opDelivered, id: "late-ok", attempt: 4},
			{kind: opRetry, id: "retry", attempt: 1, reason: "conn refused", nextAttempt: now.Add(2 * time.Second)},
			{kind: opRetry, id: "dead", attempt: 3, reason: "permanent failure", nextAttempt: now, deadLetter: true},
			{kind: opUnconfirmed, id: "unconf", attempt: 1, reason: "502 bad gateway"},
		}
		if !slices.Equal(plan.ops, wantOps) {
			t.Fatalf("ops = %+v, want %+v", plan.ops, wantOps)
		}
		if len(plan.broks) != 5 {
			t.Fatalf("broks len = %d, want 5", len(plan.broks))
		}
		okEntry := plan.broks[0].payload.(domain.NotificationLogEntry)
		if !okEntry.OccurredAt.Equal(sentAt) || !okEntry.Success {
			t.Fatalf("ok brok = %+v, want OccurredAt=%v Success=true", okEntry, sentAt)
		}
		zeroAtEntry := plan.broks[1].payload.(domain.NotificationLogEntry)
		if !zeroAtEntry.OccurredAt.Equal(now) {
			t.Fatalf("zeroAt brok OccurredAt = %v, want %v", zeroAtEntry.OccurredAt, now)
		}
		unconfEntry := plan.broks[4].payload.(domain.NotificationLogEntry)
		if unconfEntry.Output != "unconfirmed: 502 bad gateway" {
			t.Fatalf("unconf brok Output = %q", unconfEntry.Output)
		}
		// Ensure input map and alert structs were not mutated.
		if len(handed) != 6 || handed["retry"].failures != 0 || !handed["retry"].notBefore.IsZero() {
			t.Fatalf("planActionResults mutated inputs: len=%d failures=%d notBefore=%v", len(handed), handed["retry"].failures, handed["retry"].notBefore)
		}
	})
}

type daemonLockProbeHandler struct {
	mu       *sync.Mutex
	probeMu  sync.Mutex
	lockHeld bool
	heldMsgs []string
	seenMsgs []string
}

func (h *daemonLockProbeHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *daemonLockProbeHandler) Handle(_ context.Context, rec slog.Record) error {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	if rec.Level >= slog.LevelWarn {
		h.seenMsgs = append(h.seenMsgs, rec.Message)
		if h.mu != nil {
			if h.mu.TryLock() {
				h.mu.Unlock()
			} else {
				h.lockHeld = true
				h.heldMsgs = append(h.heldMsgs, rec.Message)
			}
		}
	}
	return nil
}

func (h *daemonLockProbeHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *daemonLockProbeHandler) WithGroup(string) slog.Handler      { return h }

func TestAlerts_LoggingOccursStrictlyOutsideDaemonMutex(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	probe := &daemonLockProbeHandler{}
	d, err := New(Options{
		Name:                    "sched-log-lock",
		Clock:                   clk,
		Outbox:                  memory.New(),
		MaxActionQueue:          1,
		MaxNotificationAttempts: 1,
		Logger:                  slog.New(probe),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	probe.mu = &d.mu

	activate(t, d, 1, false, "h1", "h2")

	// 1. Trigger dead-letter error log in SubmitActionResults.
	report(d, clk, "h1", 2, "DOWN")
	leased := wantAlerts(t, ask(d, "r1"), 1, "dead-letter lease")
	d.SubmitActionResults([]domain.NotificationResult{{
		RequestID: leased[0].ID, Attempt: leased[0].Attempt, HostName: "h1", NotSent: true, Error: "refused",
	}})

	// 2. Trigger unconfirmed expiration warning (and arbiter silence warning) in tick().
	report(d, clk, "h2", 2, "DOWN")
	_ = wantAlerts(t, ask(d, "r1"), 1, "expire lease")
	clk.Advance(2 * time.Minute)
	d.tick()

	// 3. Trigger action-queue capacity shedding warning in SubmitResults.
	report(d, clk, "h1", 0, "UP")
	report(d, clk, "h2", 0, "UP")

	// 4. Trigger ApplyConfig recovered-unconfirmed warning.
	d.mu.Lock()
	d.recovered = []domain.OutboxEntry{{
		ID: "rec-1",
		Request: domain.NotificationRequest{
			ID: "rec-1", HostName: "h1", ContactName: "oncall", NotificationType: domain.NotificationProblem,
		},
	}}
	d.mu.Unlock()
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "c2", Active: true, Slice: alertSlice("h1", "h2"), LeaderEpoch: 1, SchedulerEpoch: 2,
	}); err != nil {
		t.Fatal(err)
	}

	probe.probeMu.Lock()
	held := probe.lockHeld
	heldMsgs := append([]string(nil), probe.heldMsgs...)
	seenMsgs := append([]string(nil), probe.seenMsgs...)
	probe.probeMu.Unlock()
	if held {
		t.Fatalf("alert logger emitted while Daemon.mu was still held: %v", heldMsgs)
	}
	for _, wantMsg := range []string{
		"alert could not be sent, giving up",
		"alert outcome unknown, not sending it again",
		"action queue at capacity; shedding notification",
	} {
		if !slices.Contains(seenMsgs, wantMsg) {
			t.Fatalf("expected log message %q in %v", wantMsg, seenMsgs)
		}
	}
}
