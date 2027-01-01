// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import "time"

// Pure functional eviction planner for the Reactionner alert dedup ledger.
// Contains zero I/O, zero locks, zero clock calls, zero randomness, and zero logging.

type ledgerEntryMeta struct {
	id string
	at time.Time
}

type ledgerEvictWarning struct {
	soft      bool
	hard      bool
	finished  int
	softLimit int
	hardLimit int
}

type ledgerEvictPlan struct {
	evictIDs       []string
	nextWarnedSoft bool
	nextWarnedHard bool
	warning        ledgerEvictWarning
}

// planLedgerEviction computes the exact 3-tier eviction plan for finished ledger entries
// given in oldest-first order without mutating the input slice:
//  1. Purge oldest entries whose age >= ttl (even below softLimit, stopping at the first
//     non-expired entry).
//  2. If remaining > softLimit, evict oldest entries whose age >= minRetention down to
//     softLimit.
//  3. Protect remaining entries younger than minRetention up to hardLimit (emitting soft
//     cap warning once) and evict oldest entries above hardLimit (emitting hard cap warning
//     once). Warning latch flags reset to false whenever remaining <= softLimit.
func planLedgerEviction(
	oldestFirst []ledgerEntryMeta,
	now time.Time,
	ttl, minRetention time.Duration,
	softLimit, hardLimit int,
	warnedSoft, warnedHard bool,
) ledgerEvictPlan {
	if softLimit < 0 {
		softLimit = 0
	}
	if hardLimit < softLimit {
		hardLimit = softLimit
	}
	if len(oldestFirst) <= softLimit {
		return ledgerEvictPlan{
			nextWarnedSoft: false,
			nextWarnedHard: false,
		}
	}

	idx := 0
	// 1. Purge expired entries (>= ttl) first.
	for idx < len(oldestFirst) && now.Sub(oldestFirst[idx].at) >= ttl {
		idx++
	}
	remaining := len(oldestFirst) - idx
	if remaining <= softLimit {
		return ledgerEvictPlan{
			evictIDs:       collectLedgerIDs(oldestFirst[:idx]),
			nextWarnedSoft: false,
			nextWarnedHard: false,
		}
	}

	// 2. Evict entries older than minRetention down to softLimit.
	for idx < len(oldestFirst) && len(oldestFirst)-idx > softLimit && now.Sub(oldestFirst[idx].at) >= minRetention {
		idx++
	}
	remaining = len(oldestFirst) - idx
	if remaining <= softLimit {
		return ledgerEvictPlan{
			evictIDs:       collectLedgerIDs(oldestFirst[:idx]),
			nextWarnedSoft: false,
			nextWarnedHard: false,
		}
	}

	// 3. Remaining entries above softLimit are younger than minRetention: retain them up to
	// hardLimit so scheduler re-offers inside maxAlertWait cannot duplicate-send.
	plan := ledgerEvictPlan{
		nextWarnedSoft: warnedSoft,
		nextWarnedHard: warnedHard,
	}
	if !plan.nextWarnedSoft {
		plan.nextWarnedSoft = true
		plan.warning.soft = true
		plan.warning.finished = remaining
		plan.warning.softLimit = softLimit
		plan.warning.hardLimit = hardLimit
	}
	if remaining > hardLimit {
		idx += remaining - hardLimit
		remaining = hardLimit
		if !plan.nextWarnedHard {
			plan.nextWarnedHard = true
			plan.warning.hard = true
			plan.warning.finished = remaining
			plan.warning.softLimit = softLimit
			plan.warning.hardLimit = hardLimit
		}
	}
	plan.evictIDs = collectLedgerIDs(oldestFirst[:idx])
	return plan
}

func collectLedgerIDs(entries []ledgerEntryMeta) []string {
	if len(entries) == 0 {
		return nil
	}
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.id
	}
	return ids
}
