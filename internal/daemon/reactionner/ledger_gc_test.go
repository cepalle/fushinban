// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
)

func TestLedger_PeriodicSweepHardCapAndShrink(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	l := newLedger(clk)

	// 1. Periodic sweep() drops expired finished entries without needing new receive() calls,
	// while keeping in-progress entries intact.
	l.receive("fin-1")
	l.finish("fin-1", domain.NotificationResult{Success: true})
	l.receive("in-progress")

	clk.Advance(ledgerTTL + time.Second)
	l.sweep()

	l.mu.Lock()
	_, hasFin := l.entries["fin-1"]
	_, hasProg := l.entries["in-progress"]
	l.mu.Unlock()
	if hasFin || !hasProg {
		t.Fatalf("expected expired finished dropped and in-progress kept: fin=%v prog=%v", hasFin, hasProg)
	}

	// Clean up in-progress entry via NotSent.
	l.finish("in-progress", domain.NotificationResult{NotSent: true})

	// 2. Soft cap retains finished entries younger than ledgerMinRetention (maxAlertWait)
	// so re-offered alerts inside maxAlertWait cannot duplicate-send, then evicts aged entries
	// down to maxFinished and enforces hardMaxFinished as an upper memory ceiling.
	l.mu.Lock()
	l.maxFinished = 32
	l.hardMaxFinished = 64
	l.mu.Unlock()

	l.receive("still-running")
	for i := range 50 {
		id := fmt.Sprintf("a-%03d", i)
		l.receive(id)
		l.finish(id, domain.NotificationResult{Success: true})
		clk.Advance(time.Millisecond)
	}

	l.mu.Lock()
	gotFinishedYoung := l.finished
	gotTotalYoung := len(l.entries)
	_, hasOldestYoung := l.entries["a-000"]
	l.mu.Unlock()
	if gotFinishedYoung != 50 || gotTotalYoung != 51 || !hasOldestYoung {
		t.Fatalf("expected all 50 young finished entries retained inside ledgerMinRetention, got finished=%d total=%d oldest=%v",
			gotFinishedYoung, gotTotalYoung, hasOldestYoung)
	}

	// Age the first 19 entries past ledgerMinRetention (15m) while keeping newer ones young:
	// finishing one more entry triggers eviction of entries >= 15m down to maxFinished=32.
	clk.Advance(ledgerMinRetention)
	l.receive("a-050")
	l.finish("a-050", domain.NotificationResult{Success: true})

	l.mu.Lock()
	gotFinished := l.finished
	gotTotal := len(l.entries)
	_, hasOldest := l.entries["a-000"]
	_, hasEvictedBoundary := l.entries["a-018"]
	_, hasKeptBoundary := l.entries["a-019"]
	_, hasNewest := l.entries["a-050"]
	_, hasRunning := l.entries["still-running"]
	l.mu.Unlock()

	if gotFinished != 32 || gotTotal != 33 {
		t.Fatalf("expected 32 finished + 1 in-progress = 33 entries after aging past min retention, got finished=%d total=%d", gotFinished, gotTotal)
	}
	if hasOldest || hasEvictedBoundary || !hasKeptBoundary || !hasNewest || !hasRunning {
		t.Fatalf("unexpected eviction window: oldest=%v e18=%v k19=%v newest=%v running=%v",
			hasOldest, hasEvictedBoundary, hasKeptBoundary, hasNewest, hasRunning)
	}

	// Burst exceeding hardMaxFinished inside ledgerMinRetention must still cap at hardMaxFinished.
	for i := range 80 {
		id := fmt.Sprintf("burst-%03d", i)
		l.receive(id)
		l.finish(id, domain.NotificationResult{Success: true})
		clk.Advance(time.Millisecond)
	}
	l.mu.Lock()
	gotHardFin := l.finished
	_, hasRunningAfterBurst := l.entries["still-running"]
	l.mu.Unlock()
	if gotHardFin != 64 || !hasRunningAfterBurst {
		t.Fatalf("expected hard cap 64 finished + in-progress kept, got finished=%d running=%v", gotHardFin, hasRunningAfterBurst)
	}

	// 3. Peak above 4096 followed by full expiration and sweep() recreates l.entries and resets peak.
	l2 := newLedger(clk)
	for i := range ledgerShrinkThreshold + 100 {
		id := fmt.Sprintf("storm-%05d", i)
		l2.receive(id)
		l2.finish(id, domain.NotificationResult{Success: true})
	}
	l2.mu.Lock()
	peakBefore := l2.peak
	l2.mu.Unlock()
	if peakBefore <= ledgerShrinkThreshold {
		t.Fatalf("expected peak > %d, got %d", ledgerShrinkThreshold, peakBefore)
	}

	clk.Advance(ledgerTTL + time.Second)
	l2.maybeSweep()

	l2.mu.Lock()
	lenAfter := len(l2.entries)
	peakAfter := l2.peak
	finAfter := l2.finished
	l2.mu.Unlock()
	if lenAfter != 0 || peakAfter != 0 || finAfter != 0 {
		t.Fatalf("expected shrunk empty ledger after maybeSweep, got len=%d peak=%d finished=%d", lenAfter, peakAfter, finAfter)
	}
}
