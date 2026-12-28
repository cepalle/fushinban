// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestEvaluator_WeekdaysAndExceptions(t *testing.T) {
	r24, err := ParseRanges("00:00-24:00")
	if err != nil {
		t.Fatalf("ParseRanges: %v", err)
	}
	rWork, err := ParseRanges("09:00-12:00,13:00-17:30")
	if err != nil {
		t.Fatalf("ParseRanges work: %v", err)
	}
	jan1, err := ParseException("january 1", "00:00-24:00")
	if err != nil {
		t.Fatalf("ParseException jan1: %v", err)
	}
	laborDay, err := ParseException("monday 1 september", "00:00-24:00")
	if err != nil {
		t.Fatalf("ParseException labor: %v", err)
	}
	memorialDay, err := ParseException("monday -1 may", "00:00-24:00")
	if err != nil {
		t.Fatalf("ParseException memorial: %v", err)
	}
	exact, err := ParseException("2026-12-25", "10:00-12:00")
	if err != nil {
		t.Fatalf("ParseException exact: %v", err)
	}

	ev := NewEvaluator([]domain.TimePeriod{
		{
			Name: "24x7",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Sunday: r24, time.Monday: r24, time.Tuesday: r24,
				time.Wednesday: r24, time.Thursday: r24, time.Friday: r24, time.Saturday: r24,
			},
		},
		{
			Name:       "holidays",
			Exceptions: []domain.DateException{jan1, laborDay, memorialDay},
		},
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Monday: rWork, time.Tuesday: rWork, time.Wednesday: rWork,
				time.Thursday: rWork, time.Friday: rWork,
			},
			Exceptions: []domain.DateException{exact},
			Exclude:    []string{"holidays"},
		},
	})

	cases := []struct {
		name   string
		period string
		ts     time.Time
		want   bool
	}{
		{"24x7 midnight", "24x7", time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC), true},
		{"24x7 end of day", "24x7", time.Date(2026, 5, 3, 23, 59, 0, 0, time.UTC), true},
		{"workhours active morning", "workhours", time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC), true},
		{"workhours lunch break", "workhours", time.Date(2026, 5, 4, 12, 30, 0, 0, time.UTC), false},
		{"workhours afternoon", "workhours", time.Date(2026, 5, 4, 17, 29, 0, 0, time.UTC), true},
		{"workhours closed exact boundary", "workhours", time.Date(2026, 5, 4, 17, 30, 0, 0, time.UTC), false},
		{"workhours weekend", "workhours", time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC), false},
		{"workhours excluded jan 1", "workhours", time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), false},
		{"workhours excluded 1st mon sep", "workhours", time.Date(2026, 9, 7, 10, 0, 0, 0, time.UTC), false},
		{"workhours not 2nd mon sep", "workhours", time.Date(2026, 9, 14, 10, 0, 0, 0, time.UTC), true},
		{"workhours excluded last mon may", "workhours", time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC), false},
		{"workhours exact date override open", "workhours", time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC), true},
		{"workhours exact date override closed", "workhours", time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ev.IsActive(tc.period, tc.ts); got != tc.want {
				t.Fatalf("IsActive(%q, %v) = %v, want %v", tc.period, tc.ts, got, tc.want)
			}
		})
	}

	next, ok := ev.NextValidTime("workhours", time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC))
	wantNext := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	if !ok || !next.Equal(wantNext) {
		t.Fatalf("NextValidTime = (%v, %v), want (%v, true)", next, ok, wantNext)
	}
}

func TestEvaluator_ExcludeCycleProtection(t *testing.T) {
	ev := NewEvaluator([]domain.TimePeriod{
		{Name: "a", Exclude: []string{"b"}},
		{Name: "b", Exclude: []string{"a"}},
	})
	if ev.IsActive("a", time.Now().UTC()) {
		t.Fatal("expected empty cycling period to return false without infinite recursion")
	}
}
