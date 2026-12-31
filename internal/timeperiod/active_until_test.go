// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestActiveUntil(t *testing.T) {
	const day = 24 * 60
	monday := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	always := make(map[time.Weekday][]domain.TimeRange)
	for d := time.Sunday; d <= time.Saturday; d++ {
		always[d] = []domain.TimeRange{{StartMin: 0, EndMin: day}}
	}
	e := NewEvaluator([]domain.TimePeriod{
		{Name: "night", Weekdays: map[time.Weekday][]domain.TimeRange{
			time.Monday: {{StartMin: 22 * 60, EndMin: day}}, time.Tuesday: {{StartMin: 0, EndMin: 2 * 60}},
		}},
		{Name: "lunch", Weekdays: map[time.Weekday][]domain.TimeRange{time.Tuesday: {{StartMin: 12 * 60, EndMin: 13 * 60}}}},
		{Name: "always", Weekdays: always},
		{Name: "but-lunch", Weekdays: always, Exclude: []string{"lunch"}},
	})
	for _, tc := range []struct {
		period   string
		from, to time.Duration
	}{
		{"night", 23*time.Hour + 30*time.Second, 26 * time.Hour},
		{"but-lunch", 0, 36 * time.Hour},
		{"always", 5 * time.Hour, 77 * time.Hour},
	} {
		if got, want := e.ActiveUntil(tc.period, monday.Add(tc.from), 72*time.Hour), monday.Add(tc.to); !got.Equal(want) {
			t.Errorf("%s: got %v, want %v", tc.period, got, want)
		}
	}
}
