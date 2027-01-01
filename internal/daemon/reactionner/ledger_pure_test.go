// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"slices"
	"testing"
	"time"
)

func TestPlanLedgerEviction(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	const (
		ttl          = time.Hour
		minRetention = 15 * time.Minute
	)
	entry := func(id string, age time.Duration) ledgerEntryMeta {
		return ledgerEntryMeta{id: id, at: now.Add(-age)}
	}

	tests := []struct {
		name           string
		oldestFirst    []ledgerEntryMeta
		softLimit      int
		hardLimit      int
		warnedSoft     bool
		warnedHard     bool
		wantEvict      []string
		wantWarnSoft   bool
		wantWarnHard   bool
		wantNextSoft   bool
		wantNextHard   bool
		wantWarnFinish int
	}{
		{
			name:         "at or below softLimit evicts nothing and resets warning latches",
			oldestFirst:  []ledgerEntryMeta{entry("a", 2*time.Hour), entry("b", time.Minute)},
			softLimit:    2,
			hardLimit:    4,
			warnedSoft:   true,
			warnedHard:   true,
			wantEvict:    nil,
			wantNextSoft: false,
			wantNextHard: false,
		},
		{
			name: "tier 1 purges all leading expired entries (>= ttl) even below softLimit and resets warnings",
			oldestFirst: []ledgerEntryMeta{
				entry("exp-1", time.Hour+time.Minute),
				entry("exp-2", time.Hour), // exact ttl boundary -> expired
				entry("exp-3", time.Hour), // still purged because stopAt=0
				entry("fresh", time.Minute),
			},
			softLimit:    2,
			hardLimit:    4,
			warnedSoft:   true,
			warnedHard:   true,
			wantEvict:    []string{"exp-1", "exp-2", "exp-3"},
			wantNextSoft: false,
			wantNextHard: false,
		},
		{
			name: "tier 1 stops at first non-expired entry then tier 2 evicts >= minRetention down to softLimit",
			oldestFirst: []ledgerEntryMeta{
				entry("exp-1", time.Hour+time.Second),
				entry("aged-1", 30*time.Minute),
				entry("aged-2", 15*time.Minute), // exact minRetention boundary -> evicted to reach softLimit=2
				entry("aged-3", 15*time.Minute), // kept because remaining==softLimit=2
				entry("young-1", 5*time.Minute),
			},
			softLimit:    2,
			hardLimit:    4,
			warnedSoft:   true,
			warnedHard:   false,
			wantEvict:    []string{"exp-1", "aged-1", "aged-2"},
			wantNextSoft: false,
			wantNextHard: false,
		},
		{
			name: "tier 3 protects young entries (< minRetention) above softLimit up to hardLimit and emits soft warning once",
			oldestFirst: []ledgerEntryMeta{
				entry("aged-1", 20*time.Minute),
				entry("young-1", 15*time.Minute-time.Nanosecond), // just under minRetention -> protected!
				entry("young-2", 10*time.Minute),
				entry("young-3", 5*time.Minute),
			},
			softLimit:      2,
			hardLimit:      4,
			warnedSoft:     false,
			warnedHard:     false,
			wantEvict:      []string{"aged-1"},
			wantWarnSoft:   true,
			wantWarnHard:   false,
			wantNextSoft:   true,
			wantNextHard:   false,
			wantWarnFinish: 3,
		},
		{
			name: "tier 3 suppresses duplicate soft warning when already warned",
			oldestFirst: []ledgerEntryMeta{
				entry("y1", 5*time.Minute),
				entry("y2", 4*time.Minute),
				entry("y3", 3*time.Minute),
			},
			softLimit:    2,
			hardLimit:    4,
			warnedSoft:   true,
			warnedHard:   false,
			wantEvict:    nil,
			wantWarnSoft: false,
			wantWarnHard: false,
			wantNextSoft: true,
			wantNextHard: false,
		},
		{
			name: "tier 3 enforces hardLimit by evicting oldest young entries and emits hard warning",
			oldestFirst: []ledgerEntryMeta{
				entry("y1", 10*time.Minute),
				entry("y2", 9*time.Minute),
				entry("y3", 8*time.Minute),
				entry("y4", 7*time.Minute),
				entry("y5", 6*time.Minute),
				entry("y6", 5*time.Minute),
			},
			softLimit:      2,
			hardLimit:      4,
			warnedSoft:     false,
			warnedHard:     false,
			wantEvict:      []string{"y1", "y2"},
			wantWarnSoft:   true,
			wantWarnHard:   true,
			wantNextSoft:   true,
			wantNextHard:   true,
			wantWarnFinish: 4,
		},
		{
			name: "tier 3 hardLimit already warned emits no duplicate warnings while still evicting",
			oldestFirst: []ledgerEntryMeta{
				entry("y1", 10*time.Minute),
				entry("y2", 9*time.Minute),
				entry("y3", 8*time.Minute),
				entry("y4", 7*time.Minute),
				entry("y5", 6*time.Minute),
			},
			softLimit:    2,
			hardLimit:    4,
			warnedSoft:   true,
			warnedHard:   true,
			wantEvict:    []string{"y1"},
			wantWarnSoft: false,
			wantWarnHard: false,
			wantNextSoft: true,
			wantNextHard: true,
		},
		{
			name: "combined tier 1 + tier 2 + tier 3 hardLimit eviction in one call",
			oldestFirst: []ledgerEntryMeta{
				entry("exp", 2*time.Hour),
				entry("aged", 20*time.Minute),
				entry("y1", 5*time.Minute),
				entry("y2", 4*time.Minute),
				entry("y3", 3*time.Minute),
				entry("y4", 2*time.Minute),
			},
			softLimit:      2,
			hardLimit:      3,
			warnedSoft:     true,
			warnedHard:     false,
			wantEvict:      []string{"exp", "aged", "y1"},
			wantWarnSoft:   false,
			wantWarnHard:   true,
			wantNextSoft:   true,
			wantNextHard:   true,
			wantWarnFinish: 3,
		},
		{
			name: "hardLimit below softLimit clamps to softLimit",
			oldestFirst: []ledgerEntryMeta{
				entry("y1", 5*time.Minute),
				entry("y2", 4*time.Minute),
				entry("y3", 3*time.Minute),
			},
			softLimit:      2,
			hardLimit:      1,
			warnedSoft:     false,
			warnedHard:     false,
			wantEvict:      []string{"y1"},
			wantWarnSoft:   true,
			wantWarnHard:   true,
			wantNextSoft:   true,
			wantNextHard:   true,
			wantWarnFinish: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.oldestFirst)
			plan := planLedgerEviction(tc.oldestFirst, now, ttl, minRetention, tc.softLimit, tc.hardLimit, tc.warnedSoft, tc.warnedHard)
			if !slices.Equal(tc.oldestFirst, orig) {
				t.Fatalf("input oldestFirst slice mutated")
			}
			if !slices.Equal(plan.evictIDs, tc.wantEvict) {
				t.Fatalf("evictIDs = %v, want %v", plan.evictIDs, tc.wantEvict)
			}
			if plan.nextWarnedSoft != tc.wantNextSoft || plan.nextWarnedHard != tc.wantNextHard {
				t.Fatalf("nextWarned = (%v,%v), want (%v,%v)",
					plan.nextWarnedSoft, plan.nextWarnedHard, tc.wantNextSoft, tc.wantNextHard)
			}
			if plan.warning.soft != tc.wantWarnSoft || plan.warning.hard != tc.wantWarnHard {
				t.Fatalf("warning = %+v, want soft=%v hard=%v", plan.warning, tc.wantWarnSoft, tc.wantWarnHard)
			}
			if (tc.wantWarnSoft || tc.wantWarnHard) && plan.warning.finished != tc.wantWarnFinish {
				t.Fatalf("warning.finished = %d, want %d", plan.warning.finished, tc.wantWarnFinish)
			}
		})
	}
}
