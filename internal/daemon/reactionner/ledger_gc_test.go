// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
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

	// 2. Hard cap evicts oldest finished entries while retaining newest ones and in-progress entries.
	l.mu.Lock()
	l.maxFinished = 32
	l.mu.Unlock()

	l.receive("still-running")
	for i := range 50 {
		id := fmt.Sprintf("a-%03d", i)
		l.receive(id)
		l.finish(id, domain.NotificationResult{Success: true})
		clk.Advance(time.Millisecond)
	}

	l.mu.Lock()
	gotFinished := l.finished
	gotTotal := len(l.entries)
	_, hasOldest := l.entries["a-000"]
	_, hasEvictedBoundary := l.entries["a-017"]
	_, hasKeptBoundary := l.entries["a-018"]
	_, hasNewest := l.entries["a-049"]
	_, hasRunning := l.entries["still-running"]
	l.mu.Unlock()

	if gotFinished != 32 || gotTotal != 33 {
		t.Fatalf("expected 32 finished + 1 in-progress = 33 entries, got finished=%d total=%d", gotFinished, gotTotal)
	}
	if hasOldest || hasEvictedBoundary || !hasKeptBoundary || !hasNewest || !hasRunning {
		t.Fatalf("unexpected eviction window: oldest=%v e17=%v k18=%v newest=%v running=%v",
			hasOldest, hasEvictedBoundary, hasKeptBoundary, hasNewest, hasRunning)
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
