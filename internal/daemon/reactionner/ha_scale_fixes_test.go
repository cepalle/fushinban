// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
)

func TestLedger_NeverEvictsInsideMaxAlertWaitPreventingDuplicateSend(t *testing.T) {
	clk := clock.NewFake(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	l := newLedger(clk)
	l.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	l.mu.Lock()
	l.maxFinished = 8
	l.hardMaxFinished = 64
	l.mu.Unlock()

	// Finish 20 alerts within 1 minute (well inside maxAlertWait = 15m).
	for i := range 20 {
		id := fmt.Sprintf("alert-%03d", i)
		isNew, prev := l.receive(id)
		if !isNew || prev != nil {
			t.Fatalf("expected %s to be new, got isNew=%v prev=%v", id, isNew, prev)
		}
		l.finish(id, domain.NotificationResult{RequestID: id, Success: true})
		clk.Advance(time.Second)
	}

	// 5 minutes later (still inside maxAlertWait = 15m), Scheduler re-offers alert-000.
	// Ledger MUST still remember alert-000 so Reactionner returns the previous result
	// instead of sending a duplicate notification.
	clk.Advance(5 * time.Minute)
	isNew, prev := l.receive("alert-000")
	if isNew || prev == nil || !prev.Success {
		t.Fatalf("expected alert-000 to be deduplicated inside maxAlertWait, got isNew=%v prev=%+v", isNew, prev)
	}

	// Once aged past ledgerMinRetention (15m), finishing a new alert evicts entries >= 15m
	// down to maxFinished=8 while preserving the newest entries.
	clk.Advance(11 * time.Minute) // total elapsed > 16m for alert-000..alert-019
	l.receive("alert-fresh")
	l.finish("alert-fresh", domain.NotificationResult{RequestID: "alert-fresh", Success: true})

	l.mu.Lock()
	gotFinished := l.finished
	_, hasOldest := l.entries["alert-000"]
	_, hasFresh := l.entries["alert-fresh"]
	l.mu.Unlock()
	if gotFinished != 8 {
		t.Fatalf("expected eviction down to maxFinished=8 after aging >= 15m, got %d", gotFinished)
	}
	if hasOldest || !hasFresh {
		t.Fatalf("expected alert-000 evicted and alert-fresh retained, got oldest=%v fresh=%v", hasOldest, hasFresh)
	}
}
