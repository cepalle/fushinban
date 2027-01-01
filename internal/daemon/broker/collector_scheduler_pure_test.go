// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestSelectDueCollectorSources(t *testing.T) {
	now := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name          string
		sources       []domain.CollectorSource
		lastCompleted map[string]time.Time
		wantNames     []string
	}{
		{
			name: "disabled_skipped_and_never_run_due",
			sources: []domain.CollectorSource{
				{Name: "disabled", Enabled: false, Interval: time.Minute},
				{Name: "never-run", Enabled: true, Interval: 15 * time.Minute},
				{Name: "zero-time", Enabled: true, Interval: 15 * time.Minute},
			},
			lastCompleted: map[string]time.Time{
				"zero-time": {},
			},
			wantNames: []string{"never-run", "zero-time"},
		},
		{
			name: "interval_boundary_exact_vs_just_before",
			sources: []domain.CollectorSource{
				{Name: "not-yet", Enabled: true, Interval: 15 * time.Minute},
				{Name: "exact-boundary", Enabled: true, Interval: 15 * time.Minute},
				{Name: "overdue", Enabled: true, Interval: 15 * time.Minute},
			},
			lastCompleted: map[string]time.Time{
				"not-yet":        now.Add(-15*time.Minute + time.Nanosecond),
				"exact-boundary": now.Add(-15 * time.Minute),
				"overdue":        now.Add(-30 * time.Minute),
			},
			wantNames: []string{"exact-boundary", "overdue"},
		},
		{
			name: "sub_minute_interval_defaults_to_one_hour",
			sources: []domain.CollectorSource{
				{Name: "zero-recent", Enabled: true, Interval: 0},
				{Name: "zero-due", Enabled: true, Interval: 0},
				{Name: "short-recent", Enabled: true, Interval: 30 * time.Second},
				{Name: "short-due", Enabled: true, Interval: 30 * time.Second},
				{Name: "min-exact", Enabled: true, Interval: time.Minute},
			},
			lastCompleted: map[string]time.Time{
				"zero-recent":  now.Add(-59 * time.Minute),
				"zero-due":     now.Add(-time.Hour),
				"short-recent": now.Add(-30 * time.Minute),
				"short-due":    now.Add(-61 * time.Minute),
				"min-exact":    now.Add(-time.Minute),
			},
			wantNames: []string{"zero-due", "short-due", "min-exact"},
		},
		{
			name:          "empty_sources",
			sources:       nil,
			lastCompleted: nil,
			wantNames:     nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := selectDueCollectorSources(tc.sources, tc.lastCompleted, now)
			var gotNames []string
			for _, s := range got {
				gotNames = append(gotNames, s.Name)
			}
			if !slices.Equal(gotNames, tc.wantNames) {
				t.Fatalf("selectDueCollectorSources = %v, want %v", gotNames, tc.wantNames)
			}
		})
	}
}
