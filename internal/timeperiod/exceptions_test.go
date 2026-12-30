// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestDateRanges(t *testing.T) {
	date := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 12, 0, 0, 0, time.UTC)
	}
	for _, tc := range []struct {
		key     string
		in, out []time.Time
	}{
		{"july 10 - 15 / 2",
			[]time.Time{date(2026, 7, 10), date(2026, 7, 12), date(2026, 7, 14)},
			[]time.Time{date(2026, 7, 9), date(2026, 7, 11), date(2026, 7, 15), date(2026, 8, 12)}},
		{"day 1 - 15",
			[]time.Time{date(2026, 7, 1), date(2026, 8, 15)}, []time.Time{date(2026, 7, 16)}},
		{"day 25 - 5 / 3",
			[]time.Time{date(2026, 7, 25), date(2026, 7, 31), date(2026, 8, 3)},
			[]time.Time{date(2026, 7, 26), date(2026, 8, 2), date(2026, 8, 6)}},
		{"february 10 - 29", // a month too short ends the range
			[]time.Time{date(2027, 2, 10), date(2027, 2, 28), date(2028, 2, 29)}, []time.Time{date(2027, 3, 1)}},
		{"december 20 - january 5",
			[]time.Time{date(2026, 12, 20), date(2027, 1, 5)}, []time.Time{date(2026, 12, 19), date(2027, 1, 6)}},
		{"monday 1 - 3", // from the first Monday to the third
			[]time.Time{date(2026, 7, 6), date(2026, 7, 10), date(2026, 7, 20)}, []time.Time{date(2026, 7, 5), date(2026, 7, 21)}},
		{"monday 1 - friday 2 / 2",
			[]time.Time{date(2026, 7, 6), date(2026, 7, 8), date(2026, 7, 10)}, []time.Time{date(2026, 7, 7), date(2026, 7, 12)}},
		{"friday -1 - monday 1", // goes on into the next month
			[]time.Time{date(2026, 7, 31), date(2026, 8, 3), date(2026, 8, 28)}, []time.Time{date(2026, 7, 30), date(2026, 8, 4)}},
		{"monday 4 - monday 5", // July 2026 has four Mondays
			[]time.Time{date(2026, 7, 27), date(2026, 7, 31)}, []time.Time{date(2026, 7, 26)}},
		{"tuesday 1 april - friday 2 may",
			[]time.Time{date(2026, 4, 7), date(2026, 4, 30), date(2026, 5, 8)}, []time.Time{date(2026, 4, 6), date(2026, 5, 9), date(2026, 3, 10)}},
		{"thursday 2 august - monday 3 february / 7",
			[]time.Time{date(2026, 8, 13), date(2026, 12, 31), date(2027, 2, 11)}, []time.Time{date(2026, 8, 14), date(2027, 2, 18), date(2026, 7, 2)}},
	} {
		e, err := ParseException(tc.key, "00:00-24:00")
		if err != nil {
			t.Errorf("%s: %v", tc.key, err)
			continue
		}
		ev := NewEvaluator([]domain.TimePeriod{{Name: "p", Exceptions: []domain.DateException{e}}})
		for _, at := range tc.in {
			if !ev.IsActive("p", at) {
				t.Errorf("%s: %s is out", tc.key, at.Format(time.DateOnly))
			}
		}
		for _, at := range tc.out {
			if ev.IsActive("p", at) {
				t.Errorf("%s: %s is in", tc.key, at.Format(time.DateOnly))
			}
		}
	}
	for _, key := range []string{"monday 1 - friday 2 may", "monday 1 may - 3", "monday 0 - 2", "monday 1 - 6", "monday 1 - july 3", "2026-01-01 - 5"} {
		if e, err := ParseException(key, "00:00-24:00"); err == nil {
			t.Errorf("%q was read as %+v", key, e)
		}
	}
}

func TestNthWeekdaySkipInterval(t *testing.T) {
	exc1, err := ParseException("monday 1 september / 2", "09:00-17:00")
	if err != nil {
		t.Fatalf("ParseException(monday 1 september / 2): %v", err)
	}
	if exc1.SkipInterval != 2 {
		t.Fatalf("SkipInterval = %d, want 2", exc1.SkipInterval)
	}
	tp := domain.TimePeriod{Name: "tp1", Exceptions: []domain.DateException{exc1}}
	ev := NewEvaluator([]domain.TimePeriod{tp})
	// 2026-09-07 is the 1st Monday of September 2026.
	if !ev.IsActive("tp1", time.Date(2026, time.September, 7, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-09-07 10:00 active")
	}
	if ev.IsActive("tp1", time.Date(2026, time.September, 8, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-09-08 10:00 inactive (skip=2)")
	}
	if !ev.IsActive("tp1", time.Date(2026, time.September, 9, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-09-09 10:00 active (skip=2)")
	}

	exc2, err := ParseException("monday 1 / 2", "09:00-17:00")
	if err != nil {
		t.Fatalf("ParseException(monday 1 / 2): %v", err)
	}
	tp2 := domain.TimePeriod{Name: "tp2", Exceptions: []domain.DateException{exc2}}
	ev2 := NewEvaluator([]domain.TimePeriod{tp2})
	// 2026-10-05 is the 1st Monday of October 2026.
	if !ev2.IsActive("tp2", time.Date(2026, time.October, 5, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-10-05 10:00 active")
	}
	if ev2.IsActive("tp2", time.Date(2026, time.October, 6, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-10-06 10:00 inactive (skip=2)")
	}
	if !ev2.IsActive("tp2", time.Date(2026, time.October, 7, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-10-07 10:00 active (skip=2)")
	}
}
