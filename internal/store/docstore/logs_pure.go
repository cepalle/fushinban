// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"time"

	"github.com/cepalle/fushinban/internal/store"
)

const (
	// defaultLastStateChangesLookback bounds reverse state_history scans when
	// HistoryFilter.From is unset so healthy objects with no transitions before
	// `before` never trigger a reverse scan back to epoch 0.
	defaultLastStateChangesLookback = 366 * 24 * time.Hour
	// maxLastStateChangesTableScanRows caps the fast table-wide reverse pass when
	// LastStateChanges spans more than maxHostScans hosts; any hosts still
	// unresolved after hitting this budget fall back to targeted per-host group scans.
	maxLastStateChangesTableScanRows = 50_000
	// maxLastStateChangesHostScanRows caps matching rows scanned per host group in
	// LastStateChanges; hitting this cap while objects remain unresolved returns an
	// explicit truncation error instead of silently dropping prior state.
	maxLastStateChangesHostScanRows = 10_000
)

type lastStateChangesScanPlan struct {
	rng         Range
	tableWide   bool
	maxRows     int
	maxHostRows int
	empty       bool
}

func safeSubLookback(t time.Time, lookback time.Duration) time.Time {
	if lookback <= 0 {
		return minKeyTime
	}
	if t.Before(minKeyTime.Add(lookback)) {
		return minKeyTime
	}
	return t.Add(-lookback)
}

// planLastStateChangesScan derives the bounded reverse key range and row budgets
// for docstore.LastStateChanges.
func planLastStateChangesScan(
	f store.HistoryFilter,
	before time.Time,
	hostCount int,
	lookback time.Duration,
	maxTableRows, maxHostRows int,
) lastStateChangesScanPlan {
	if hostCount <= 0 {
		return lastStateChangesScanPlan{empty: true}
	}
	beforeUTC := before.UTC()
	rng := span(f)
	rng.Reverse = true
	rng.To = min(rng.To, logKey(store.HistoryCursor{OccurredAt: beforeUTC}))
	if (f.From == nil || f.From.IsZero()) && lookback > 0 {
		floor := logKey(store.HistoryCursor{OccurredAt: safeSubLookback(beforeUTC, lookback)})
		if floor > rng.From {
			rng.From = floor
		}
	}
	if rng.From >= rng.To {
		return lastStateChangesScanPlan{empty: true}
	}
	if hostCount > maxHostScans {
		return lastStateChangesScanPlan{
			rng:         rng,
			tableWide:   true,
			maxRows:     maxTableRows,
			maxHostRows: maxHostRows,
		}
	}
	return lastStateChangesScanPlan{
		rng:         rng,
		tableWide:   false,
		maxRows:     maxHostRows,
		maxHostRows: maxHostRows,
	}
}
