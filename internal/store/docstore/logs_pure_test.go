// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/store"
)

func TestPlanLastStateChangesScan_BoundedLookbackAndRowBudget(t *testing.T) {
	before := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)

	if p := planLastStateChangesScan(store.HistoryFilter{}, before, 0, defaultLastStateChangesLookback, 50_000, 10_000); !p.empty {
		t.Fatalf("expected empty plan when hostCount == 0, got %+v", p)
	}

	// Default lookback clamps rng.From strictly above minKeyTime (never epoch 0).
	p := planLastStateChangesScan(store.HistoryFilter{}, before, 5, defaultLastStateChangesLookback, 50_000, 10_000)
	if p.empty || p.tableWide || p.maxRows != 10_000 || p.maxHostRows != 10_000 {
		t.Fatalf("unexpected per-host scan plan: %+v", p)
	}
	wantFloor := logKey(store.HistoryCursor{OccurredAt: before.Add(-defaultLastStateChangesLookback)})
	if p.rng.From != wantFloor {
		t.Errorf("expected bounded lookback floor %x, got %x", wantFloor, p.rng.From)
	}
	if !p.rng.Reverse {
		t.Error("expected reverse range")
	}

	// Explicit From older than lookback is respected by callers that ask for it.
	oldFrom := before.Add(-500 * 24 * time.Hour)
	pExplicit := planLastStateChangesScan(store.HistoryFilter{From: &oldFrom}, before, 5, defaultLastStateChangesLookback, 50_000, 10_000)
	if pExplicit.empty {
		t.Fatal("expected non-empty plan for explicit From")
	}
	if want := logKey(store.HistoryCursor{OccurredAt: oldFrom}); pExplicit.rng.From != want {
		t.Errorf("expected explicit From preserved, got %x want %x", pExplicit.rng.From, want)
	}

	// Explicit From >= before short-circuits cleanly.
	afterBefore := before.Add(time.Minute)
	if pEmpty := planLastStateChangesScan(store.HistoryFilter{From: &afterBefore}, before, 5, defaultLastStateChangesLookback, 50_000, 10_000); !pEmpty.empty {
		t.Fatalf("expected empty plan when From >= before, got %+v", pEmpty)
	}

	// More than maxHostScans switches to table-wide bounded scan budget while keeping per-host fallback cap.
	pWide := planLastStateChangesScan(store.HistoryFilter{}, before, maxHostScans+1, defaultLastStateChangesLookback, 50_000, 10_000)
	if pWide.empty || !pWide.tableWide || pWide.maxRows != 50_000 || pWide.maxHostRows != 10_000 {
		t.Fatalf("unexpected table-wide scan plan: %+v", pWide)
	}

	// Near-minKeyTime does not underflow.
	if got := safeSubLookback(minKeyTime.Add(time.Hour), defaultLastStateChangesLookback); !got.Equal(minKeyTime) {
		t.Errorf("expected safeSubLookback clamp to minKeyTime, got %v", got)
	}
}
