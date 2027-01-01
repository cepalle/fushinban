// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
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

func TestTimeperiod_InvalidDatesEmptyRangeExcludeJumpAndDST(t *testing.T) {
	// 1. Invalid calendar dates rejected.
	for _, bad := range []string{"february 30", "february 31", "april 31", "june 31"} {
		if _, err := ParseException(bad, "00:00-24:00"); err == nil {
			t.Errorf("expected error for invalid date %q", bad)
		}
	}

	// 2. Empty/disabled range 00:00-00:00 accepted and disables the day.
	emptyRanges, err := ParseRanges("00:00-00:00")
	if err != nil {
		t.Fatalf("ParseRanges(00:00-00:00) unexpected error: %v", err)
	}
	if len(emptyRanges) != 0 {
		t.Fatalf("expected 0 ranges for 00:00-00:00, got %+v", emptyRanges)
	}
	excEmpty, err := ParseException("2026-05-04", "00:00-00:00")
	if err != nil {
		t.Fatalf("ParseException with 00:00-00:00 failed: %v", err)
	}
	rWork, _ := ParseRanges("09:00-17:00")
	evEmpty := NewEvaluator([]domain.TimePeriod{{
		Name:       "work",
		Weekdays:   map[time.Weekday][]domain.TimeRange{time.Monday: rWork},
		Exceptions: []domain.DateException{excEmpty},
	}})
	if evEmpty.IsActive("work", time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)) {
		t.Fatal("expected 00:00-00:00 exception to disable Monday")
	}

	// 3. Full-year excluded interval jumps directly and returns false promptly.
	r24, _ := ParseRanges("00:00-24:00")
	allWeek := map[time.Weekday][]domain.TimeRange{
		time.Sunday: r24, time.Monday: r24, time.Tuesday: r24,
		time.Wednesday: r24, time.Thursday: r24, time.Friday: r24, time.Saturday: r24,
	}
	evExcl := NewEvaluator([]domain.TimePeriod{
		{Name: "always", Weekdays: allWeek},
		{Name: "blocked", Weekdays: allWeek, Exclude: []string{"always"}},
	})
	if _, ok := evExcl.NextValidTime("blocked", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); ok {
		t.Fatal("expected blocked period to have no valid time")
	}

	// 3b. 3-level nested exclusion chain (base -> ex1 -> ex2 -> ex3) jumps to exact transition time.
	rBase, _ := ParseRanges("08:00-18:00")
	rEx1, _ := ParseRanges("08:00-16:00")
	rEx2, _ := ParseRanges("08:00-14:00")
	rEx3, _ := ParseRanges("10:00-12:00")
	evNested := NewEvaluator([]domain.TimePeriod{
		{Name: "base", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rBase}, Exclude: []string{"ex1"}},
		{Name: "ex1", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rEx1}, Exclude: []string{"ex2"}},
		{Name: "ex2", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rEx2}, Exclude: []string{"ex3"}},
		{Name: "ex3", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rEx3}},
	})
	// At Monday 10:00: ex3 active -> ex2 inactive -> ex1 active -> base blocked until ex3 ends at 12:00.
	nestedStart := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	if evNested.IsActive("base", nestedStart) {
		t.Fatal("expected base blocked at 10:00 via 3-level exclusion chain")
	}
	wantNested := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	if got := evNested.activeBlockEnd(evNested.compiled["ex1"], nestedStart, []string{"base"}); !got.Equal(wantNested) {
		t.Fatalf("activeBlockEnd(ex1, 10:00) = %v, want %v", got, wantNested)
	}
	if got, ok := evNested.NextValidTime("base", nestedStart); !ok || !got.Equal(wantNested) {
		t.Fatalf("3-level nested NextValidTime = (%v, %v), want (%v, true)", got, ok, wantNested)
	}
	// Verify cycle inside 3-level exclusion chain terminates cleanly and hits exact end time.
	evNestedCycle := NewEvaluator([]domain.TimePeriod{
		{Name: "base", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rBase}, Exclude: []string{"ex1"}},
		{Name: "ex1", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rEx1}, Exclude: []string{"ex2"}},
		{Name: "ex2", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rEx2}, Exclude: []string{"ex3"}},
		{Name: "ex3", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rEx3}, Exclude: []string{"ex1"}},
	})
	if got, ok := evNestedCycle.NextValidTime("base", nestedStart); !ok || !got.Equal(wantNested) {
		t.Fatalf("3-level cyclic NextValidTime = (%v, %v), want (%v, true)", got, ok, wantNested)
	}

	// 4. DST spring-forward and fall-back preserve exact wall-clock start hour.
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("America/New_York timezone unavailable on host: %v", err)
	}
	evDST := NewEvaluator([]domain.TimePeriod{{
		Name: "biz",
		Weekdays: map[time.Weekday][]domain.TimeRange{
			time.Sunday: rWork,
		},
	}})
	springNext, ok := evDST.NextValidTime("biz", time.Date(2026, 3, 8, 0, 0, 0, 0, loc))
	if !ok || springNext.Hour() != 9 || springNext.Minute() != 0 {
		t.Fatalf("spring-forward NextValidTime = (%v, %v), want 09:00 local", springNext, ok)
	}
	fallNext, ok := evDST.NextValidTime("biz", time.Date(2026, 11, 1, 0, 0, 0, 0, loc))
	if !ok || fallNext.Hour() != 9 || fallNext.Minute() != 0 {
		t.Fatalf("fall-back NextValidTime = (%v, %v), want 09:00 local", fallNext, ok)
	}
}

func TestNagios34DateExceptions(t *testing.T) {
	mustExc := func(key, val string) domain.DateException {
		t.Helper()
		exc, err := ParseException(key, val)
		if err != nil {
			t.Fatalf("ParseException(%q, %q) failed: %v", key, val, err)
		}
		return exc
	}

	// Calendar date range
	dr := mustExc("2026-07-01 - 2026-07-15", "00:00-24:00")
	if dr.Kind != domain.DateExceptionDateRange || dr.Year != 2026 || dr.EndYear != 2026 || dr.EndMonth != time.July || dr.EndDay != 15 {
		t.Fatalf("unexpected date_range: %+v", dr)
	}
	// Month-day range & year wrap-around
	mdr := mustExc("july 10 - july 15", "00:00-24:00")
	wrap := mustExc("december 24 - january 2", "00:00-24:00")
	if mdr.Kind != domain.DateExceptionMonthDayRange || wrap.Kind != domain.DateExceptionMonthDayRange {
		t.Fatalf("unexpected month_day_range kinds: %+v, %+v", mdr, wrap)
	}
	// Same-month year wrap-around (july 20 - july 5)
	sameMonWrap := mustExc("july 20 - july 5", "00:00-24:00")
	// Negative month day (leap years)
	febLast := mustExc("february -1", "00:00-24:00")
	// Generic day of month & ranges
	day1 := mustExc("day 1", "00:00-24:00")
	dayLast := mustExc("day -1", "00:00-24:00")
	dayRange := mustExc("day 1 - day 5", "00:00-24:00")
	dayWrap := mustExc("day 28 - day 3", "00:00-24:00")
	// Monthless nth weekday
	firstMon := mustExc("monday 1", "00:00-24:00")
	lastFri := mustExc("friday -1", "00:00-24:00")
	// Skip intervals
	every7 := mustExc("2026-01-01 / 7", "00:00-24:00")
	julySkip2 := mustExc("2026-07-01 - 2026-07-31 / 2", "00:00-24:00")
	daySkip2 := mustExc("day 1 / 2", "00:00-24:00")
	wrapSkip2 := mustExc("december 24 - january 2 / 2", "00:00-24:00")

	ev := NewEvaluator([]domain.TimePeriod{
		{Name: "dr", Exceptions: []domain.DateException{dr}},
		{Name: "mdr", Exceptions: []domain.DateException{mdr}},
		{Name: "wrap", Exceptions: []domain.DateException{wrap}},
		{Name: "same_mon_wrap", Exceptions: []domain.DateException{sameMonWrap}},
		{Name: "feb_last", Exceptions: []domain.DateException{febLast}},
		{Name: "day1", Exceptions: []domain.DateException{day1}},
		{Name: "day_last", Exceptions: []domain.DateException{dayLast}},
		{Name: "day_range", Exceptions: []domain.DateException{dayRange}},
		{Name: "day_wrap", Exceptions: []domain.DateException{dayWrap}},
		{Name: "first_mon", Exceptions: []domain.DateException{firstMon}},
		{Name: "last_fri", Exceptions: []domain.DateException{lastFri}},
		{Name: "every7", Exceptions: []domain.DateException{every7}},
		{Name: "july_skip2", Exceptions: []domain.DateException{julySkip2}},
		{Name: "day_skip2", Exceptions: []domain.DateException{daySkip2}},
		{Name: "wrap_skip2", Exceptions: []domain.DateException{wrapSkip2}},
	})

	dt := func(y int, m time.Month, d int) time.Time {
		return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	}
	cases := []struct {
		name   string
		period string
		ts     time.Time
		want   bool
	}{
		{"dr before", "dr", dt(2026, time.June, 30), false},
		{"dr start", "dr", dt(2026, time.July, 1), true},
		{"dr end", "dr", dt(2026, time.July, 15), true},
		{"dr after", "dr", dt(2026, time.July, 16), false},
		{"dr other year", "dr", dt(2027, time.July, 5), false},

		{"mdr before", "mdr", dt(2026, time.July, 9), false},
		{"mdr inside", "mdr", dt(2028, time.July, 12), true},
		{"mdr after", "mdr", dt(2028, time.July, 16), false},

		{"wrap dec 23", "wrap", dt(2026, time.December, 23), false},
		{"wrap dec 24", "wrap", dt(2026, time.December, 24), true},
		{"wrap dec 31", "wrap", dt(2026, time.December, 31), true},
		{"wrap jan 1", "wrap", dt(2026, time.January, 1), true},
		{"wrap jan 2", "wrap", dt(2026, time.January, 2), true},
		{"wrap jan 3", "wrap", dt(2026, time.January, 3), false},

		{"same month wrap july 20", "same_mon_wrap", dt(2026, time.July, 20), true},
		{"same month wrap aug 1", "same_mon_wrap", dt(2026, time.August, 1), true},
		{"same month wrap july 5", "same_mon_wrap", dt(2026, time.July, 5), true},
		{"same month wrap july 10", "same_mon_wrap", dt(2026, time.July, 10), false},

		{"feb -1 non-leap 2026-02-27", "feb_last", dt(2026, time.February, 27), false},
		{"feb -1 non-leap 2026-02-28", "feb_last", dt(2026, time.February, 28), true},
		{"feb -1 leap 2028-02-28", "feb_last", dt(2028, time.February, 28), false},
		{"feb -1 leap 2028-02-29", "feb_last", dt(2028, time.February, 29), true},

		{"day 1 jan", "day1", dt(2026, time.January, 1), true},
		{"day 1 feb", "day1", dt(2026, time.February, 1), true},
		{"day 1 feb 2", "day1", dt(2026, time.February, 2), false},

		{"day -1 feb non-leap", "day_last", dt(2026, time.February, 28), true},
		{"day -1 feb leap", "day_last", dt(2028, time.February, 29), true},
		{"day -1 feb leap 28", "day_last", dt(2028, time.February, 28), false},
		{"day -1 april 30", "day_last", dt(2026, time.April, 30), true},
		{"day -1 may 31", "day_last", dt(2026, time.May, 31), true},

		{"day range 1", "day_range", dt(2026, time.March, 1), true},
		{"day range 5", "day_range", dt(2026, time.March, 5), true},
		{"day range 6", "day_range", dt(2026, time.March, 6), false},

		{"day wrap 28", "day_wrap", dt(2026, time.March, 28), true},
		{"day wrap 3", "day_wrap", dt(2026, time.April, 3), true},
		{"day wrap 4", "day_wrap", dt(2026, time.April, 4), false},

		{"monday 1 may 4 2026", "first_mon", dt(2026, time.May, 4), true},
		{"monday 1 may 11 2026", "first_mon", dt(2026, time.May, 11), false},
		{"monday 1 jun 1 2026", "first_mon", dt(2026, time.June, 1), true},

		{"friday -1 may 29 2026", "last_fri", dt(2026, time.May, 29), true},
		{"friday -1 may 22 2026", "last_fri", dt(2026, time.May, 22), false},

		{"every7 before start", "every7", dt(2025, time.December, 25), false},
		{"every7 start", "every7", dt(2026, time.January, 1), true},
		{"every7 +6", "every7", dt(2026, time.January, 7), false},
		{"every7 +7", "every7", dt(2026, time.January, 8), true},
		{"every7 across DST", "every7", dt(2026, time.March, 12), true},

		{"july skip2 1", "july_skip2", dt(2026, time.July, 1), true},
		{"july skip2 2", "july_skip2", dt(2026, time.July, 2), false},
		{"july skip2 3", "july_skip2", dt(2026, time.July, 3), true},
		{"july skip2 31", "july_skip2", dt(2026, time.July, 31), true},
		{"july skip2 aug 2", "july_skip2", dt(2026, time.August, 2), false},

		{"day skip2 1", "day_skip2", dt(2026, time.April, 1), true},
		{"day skip2 2", "day_skip2", dt(2026, time.April, 2), false},
		{"day skip2 3", "day_skip2", dt(2026, time.April, 3), true},

		{"wrap skip2 dec 24", "wrap_skip2", dt(2025, time.December, 24), true},
		{"wrap skip2 dec 25", "wrap_skip2", dt(2025, time.December, 25), false},
		{"wrap skip2 jan 1", "wrap_skip2", dt(2026, time.January, 1), true},
		{"wrap skip2 jan 2", "wrap_skip2", dt(2026, time.January, 2), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ev.IsActive(tc.period, tc.ts); got != tc.want {
				t.Fatalf("IsActive(%q, %v) = %v, want %v", tc.period, tc.ts, got, tc.want)
			}
		})
	}

	// Specificity ordering: exact_date > date_range > month_day > month_day_range > nth_weekday > nth_weekday_any_month > day_of_month > day_range
	evSpec := NewEvaluator([]domain.TimePeriod{{
		Name: "spec",
		Exceptions: []domain.DateException{
			mustExc("day 1 - day 15", "01:00-02:00"),
			mustExc("day 4", "02:00-03:00"),
			mustExc("monday 1", "03:00-04:00"),
			mustExc("monday 1 july", "04:00-05:00"),
			mustExc("july 1 - july 15", "05:00-06:00"),
			mustExc("july 4", "06:00-07:00"),
			mustExc("2026-07-01 - 2026-07-15", "07:00-08:00"),
			mustExc("2026-07-04", "08:00-09:00"),
		},
	}})
	// 2026-07-04 matches exact_date (08:00-09:00) over everything else.
	if !evSpec.IsActive("spec", time.Date(2026, time.July, 4, 8, 30, 0, 0, time.UTC)) {
		t.Fatal("expected exact_date 08:30 to win specificity")
	}
	if evSpec.IsActive("spec", time.Date(2026, time.July, 4, 7, 30, 0, 0, time.UTC)) {
		t.Fatal("expected date_range 07:30 to be overridden by exact_date")
	}
	// 2026-07-06 matches date_range (07:00-08:00) over july 1 - july 15 and monday 1 july.
	if !evSpec.IsActive("spec", time.Date(2026, time.July, 6, 7, 30, 0, 0, time.UTC)) || evSpec.IsActive("spec", time.Date(2026, time.July, 6, 4, 30, 0, 0, time.UTC)) {
		t.Fatal("expected date_range to beat month_day_range and nth_weekday")
	}
	// 2027-07-04 matches month_day (06:00-07:00) over month_day_range (05:00-06:00).
	if !evSpec.IsActive("spec", time.Date(2027, time.July, 4, 6, 30, 0, 0, time.UTC)) || evSpec.IsActive("spec", time.Date(2027, time.July, 4, 5, 30, 0, 0, time.UTC)) {
		t.Fatal("expected month_day to beat month_day_range")
	}
	// 2027-07-05 (1st Monday in July) matches month_day_range (05:00-06:00) over nth_weekday (04:00-05:00).
	if !evSpec.IsActive("spec", time.Date(2027, time.July, 5, 5, 30, 0, 0, time.UTC)) || evSpec.IsActive("spec", time.Date(2027, time.July, 5, 4, 30, 0, 0, time.UTC)) {
		t.Fatal("expected month_day_range to beat nth_weekday")
	}
	// 2026-06-01 (1st Monday in June) matches nth_weekday_any_month (03:00-04:00) over day 1 - day 15 (01:00-02:00).
	if !evSpec.IsActive("spec", time.Date(2026, time.June, 1, 3, 30, 0, 0, time.UTC)) || evSpec.IsActive("spec", time.Date(2026, time.June, 1, 1, 30, 0, 0, time.UTC)) {
		t.Fatal("expected nth_weekday_any_month to beat day_range")
	}
	// 2026-06-04 matches day_of_month (02:00-03:00) over day_range (01:00-02:00).
	if !evSpec.IsActive("spec", time.Date(2026, time.June, 4, 2, 30, 0, 0, time.UTC)) || evSpec.IsActive("spec", time.Date(2026, time.June, 4, 1, 30, 0, 0, time.UTC)) {
		t.Fatal("expected day_of_month to beat day_range")
	}

	// DST-safe skip-interval NextValidTime across US spring-forward (2026-03-08).
	loc, err := time.LoadLocation("America/New_York")
	if err == nil {
		evSkipDST := NewEvaluator([]domain.TimePeriod{{
			Name:       "biweekly",
			Exceptions: []domain.DateException{mustExc("2026-03-01 / 7", "09:00-10:00")},
		}})
		got, ok := evSkipDST.NextValidTime("biweekly", time.Date(2026, time.March, 2, 0, 0, 0, 0, loc))
		want := time.Date(2026, time.March, 8, 9, 0, 0, 0, loc)
		if !ok || !got.Equal(want) {
			t.Fatalf("DST skip NextValidTime = (%v, %v), want (%v, true)", got, ok, want)
		}
		got2, ok := evSkipDST.NextValidTime("biweekly", time.Date(2026, time.March, 9, 0, 0, 0, 0, loc))
		want2 := time.Date(2026, time.March, 15, 9, 0, 0, 0, loc)
		if !ok || !got2.Equal(want2) {
			t.Fatalf("DST skip +2w NextValidTime = (%v, %v), want (%v, true)", got2, ok, want2)
		}
	}

	// Invalid inputs rejected.
	for _, bad := range []string{
		"2026-07-15 - 2026-07-01",
		"2026-01-01 / 0",
		"2026-01-01 / -3",
		"2026-01-01 / abc",
		"2026-01-01 / 2 / 3",
		"day 0",
		"day 32",
		"day -32",
		"february 0",
		"february -30",
		"monday 0",
		"monday 6",
		"2026-07-01 -",
		"- 2026-07-01",
	} {
		if _, err := ParseException(bad, "00:00-24:00"); err == nil {
			t.Errorf("expected error for invalid exception %q", bad)
		}
	}
}

func TestTimeperiod_DiamondMemoDaysBetweenAndWrappedError(t *testing.T) {
	// 1. ParseException wraps invalid month day error via %w.
	if _, err := ParseException("february 31", "00:00-24:00"); err == nil || errors.Unwrap(err) == nil {
		t.Fatalf("expected wrapped error for february 31, got %v", err)
	}

	// 2. daysBetweenUTC handles spans > 292 years without time.Duration saturation.
	if got := daysBetweenUTC(dateUTC(1700, time.January, 1), dateUTC(2100, time.January, 1)); got != 146097 {
		t.Fatalf("daysBetweenUTC(1700-01-01, 2100-01-01) = %d, want 146097", got)
	}

	// 3. Diamond exclusion DAG (depth 24, 2^24 naive paths) resolves instantaneously via memoization.
	rAll, _ := ParseRanges("00:00-24:00")
	allDay := map[time.Weekday][]domain.TimeRange{time.Monday: rAll}
	periods := make([]domain.TimePeriod, 0, 50)
	const layers = 24
	for i := range layers {
		nextA := fmt.Sprintf("L%dA", i+1)
		nextB := fmt.Sprintf("L%dB", i+1)
		periods = append(periods,
			domain.TimePeriod{Name: fmt.Sprintf("L%dA", i), Weekdays: allDay, Exclude: []string{nextA, nextB}},
			domain.TimePeriod{Name: fmt.Sprintf("L%dB", i), Weekdays: allDay, Exclude: []string{nextA, nextB}},
		)
	}
	periods = append(periods,
		domain.TimePeriod{Name: fmt.Sprintf("L%dA", layers)},
		domain.TimePeriod{Name: fmt.Sprintf("L%dB", layers)},
	)
	ev := NewEvaluator(periods)
	ts := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC) // Monday
	// Even number of active exclusion layers above inactive leaves -> L0A is false.
	if ev.IsActive("L0A", ts) {
		t.Fatal("expected L0A inactive for even 24-layer alternating diamond DAG")
	}
	if !ev.IsActive("L1A", ts) {
		t.Fatal("expected L1A active for odd 23-layer alternating diamond DAG")
	}
}

func TestNextValidTime_MissingExcludedPeriodShortCircuits(t *testing.T) {
	ev := NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Monday: {{StartMin: 0, EndMin: 1440}},
			},
			Exclude: []string{"nonexistent-holiday"},
		},
	})
	ts := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	if next, ok := ev.NextValidTime("workhours", ts); ok || !next.IsZero() {
		t.Fatalf("expected (zero, false) for permanently blocked missing exclusion, got (%v, %v)", next, ok)
	}
}

func TestEvaluator_HistoricalQueriesDoNotThrashLiveCaches(t *testing.T) {
	rWork, err := ParseRanges("09:00-17:00")
	if err != nil {
		t.Fatal(err)
	}
	ev := NewEvaluator([]domain.TimePeriod{{
		Name: "workhours",
		Weekdays: map[time.Weekday][]domain.TimeRange{
			time.Monday: rWork, time.Tuesday: rWork, time.Wednesday: rWork,
			time.Thursday: rWork, time.Friday: rWork,
		},
	}})

	liveActiveTS := time.Date(2026, time.May, 4, 10, 0, 0, 0, time.UTC) // Monday 10:00 (active)
	liveNextTS := time.Date(2026, time.May, 4, 18, 0, 0, 0, time.UTC)   // Monday 18:00 (next Tue 09:00)
	histTS := time.Date(2026, time.April, 1, 12, 0, 0, 0, time.UTC)     // Earlier historical query
	histOffTS := time.Date(2026, time.April, 4, 12, 0, 0, 0, time.UTC)  // Earlier Saturday (inactive)

	if !ev.IsActive("workhours", liveActiveTS) {
		t.Fatal("expected liveActiveTS active")
	}
	wantNext, ok := ev.NextValidTime("workhours", liveNextTS)
	if !ok {
		t.Fatal("expected NextValidTime for liveNextTS")
	}

	cp := ev.compiled["workhours"]
	liveActiveMin := liveActiveTS.Unix() / 60
	liveNextMin := liveNextTS.Unix() / 60

	// Run historical IsActive, NextValidTime, and ActiveUntil queries (as SLA Parts() does).
	if !ev.IsActive("workhours", histTS) {
		t.Fatal("expected histTS active")
	}
	if ev.IsActive("workhours", histOffTS) {
		t.Fatal("expected histOffTS inactive")
	}
	if _, ok := ev.NextValidTime("workhours", histOffTS); !ok {
		t.Fatal("expected NextValidTime for histOffTS")
	}
	until := ev.ActiveUntil("workhours", histTS, 24*time.Hour)
	if !until.Equal(time.Date(2026, time.April, 1, 17, 0, 0, 0, time.UTC)) {
		t.Fatalf("ActiveUntil(histTS) = %v, want 2026-04-01 17:00 UTC", until)
	}

	// Live caches must still hold the latest timestamps rather than being overwritten by historical ones.
	gotActive := cp.lastActive.Load()
	if gotActive == nil || gotActive.unixMin != liveActiveMin || !gotActive.active {
		t.Fatalf("lastActive cache was thrashed by historical query: %+v (want unixMin=%d)", gotActive, liveActiveMin)
	}
	gotNext := cp.lastNext.Load()
	if gotNext == nil || gotNext.unixMin != liveNextMin || !gotNext.next.Equal(wantNext) {
		t.Fatalf("lastNext cache was thrashed by historical query: %+v (want unixMin=%d next=%v)", gotNext, liveNextMin, wantNext)
	}
}

func TestEvaluator_ActiveBlockEndMemoWithCompiledExceptions(t *testing.T) {
	rAll, _ := ParseRanges("00:00-24:00")
	exact, err := ParseException("2026-05-04", "10:00-14:00")
	if err != nil {
		t.Fatal(err)
	}
	subExc, err := ParseException("2026-05-04", "11:30-12:30")
	if err != nil {
		t.Fatal(err)
	}
	ev := NewEvaluator([]domain.TimePeriod{
		{
			Name:     "base",
			Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: rAll},
			Exclude:  []string{"maint"},
		},
		{
			Name:       "maint",
			Exceptions: []domain.DateException{exact},
			Exclude:    []string{"maint_override"},
		},
		{
			Name:       "maint_override",
			Exceptions: []domain.DateException{subExc},
		},
	})
	// At 10:00, maint is active (blocking base) until maint_override starts at 11:30.
	start := time.Date(2026, time.May, 4, 10, 0, 0, 0, time.UTC)
	want := time.Date(2026, time.May, 4, 11, 30, 0, 0, time.UTC)
	got, ok := ev.NextValidTime("base", start)
	if !ok || !got.Equal(want) {
		t.Fatalf("NextValidTime(base, 10:00) = (%v, %v), want (%v, true)", got, ok, want)
	}
	// ActiveUntil from 11:30 should stop at 12:30 when maint_override ends and maint resumes.
	until := ev.ActiveUntil("base", want, 12*time.Hour)
	wantEnd := time.Date(2026, time.May, 4, 12, 30, 0, 0, time.UTC)
	if !until.Equal(wantEnd) {
		t.Fatalf("ActiveUntil(base, 11:30) = %v, want %v", until, wantEnd)
	}
}

func TestInMonthlyRange_WrapAroundAndShortMonths(t *testing.T) {
	mustExc := func(key string) domain.DateException {
		t.Helper()
		e, err := ParseException(key, "00:00-24:00")
		if err != nil {
			t.Fatalf("ParseException(%q): %v", key, err)
		}
		return e
	}
	ev := NewEvaluator([]domain.TimePeriod{
		{Name: "d31_to_d5", Exceptions: []domain.DateException{mustExc("day 31 - day 5")}},
		{Name: "d25_to_d5", Exceptions: []domain.DateException{mustExc("day 25 - day 5")}},
		{Name: "d28_to_d3_skip2", Exceptions: []domain.DateException{mustExc("day 28 - day 3 / 2")}},
	})
	dt := func(y int, m time.Month, d int) time.Time {
		return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	}
	cases := []struct {
		name   string
		period string
		ts     time.Time
		want   bool
	}{
		// day 31 - day 5: January has a 31st, so Jan 31..Feb 5 is active.
		{"d31_to_d5 jan 31", "d31_to_d5", dt(2026, time.January, 31), true},
		{"d31_to_d5 feb 3", "d31_to_d5", dt(2026, time.February, 3), true},
		{"d31_to_d5 feb 5", "d31_to_d5", dt(2026, time.February, 5), true},
		{"d31_to_d5 feb 6", "d31_to_d5", dt(2026, time.February, 6), false},
		// February has no day 31, so Mar 1..Mar 5 must NOT match.
		{"d31_to_d5 mar 3", "d31_to_d5", dt(2026, time.March, 3), false},
		// March has day 31, so Apr 2 matches.
		{"d31_to_d5 apr 2", "d31_to_d5", dt(2026, time.April, 2), true},
		// Year boundary Dec 25 -> Jan 5.
		{"d25_to_d5 dec 25", "d25_to_d5", dt(2025, time.December, 25), true},
		{"d25_to_d5 jan 2", "d25_to_d5", dt(2026, time.January, 2), true},
		{"d25_to_d5 jan 6", "d25_to_d5", dt(2026, time.January, 6), false},
		// Skip interval across Feb 28 -> Mar 3 (non-leap 2026: Feb 28=day0, Mar 1=day1, Mar 2=day2, Mar 3=day3).
		{"d28_to_d3_skip2 feb 28", "d28_to_d3_skip2", dt(2026, time.February, 28), true},
		{"d28_to_d3_skip2 mar 1", "d28_to_d3_skip2", dt(2026, time.March, 1), false},
		{"d28_to_d3_skip2 mar 2", "d28_to_d3_skip2", dt(2026, time.March, 2), true},
		{"d28_to_d3_skip2 mar 3", "d28_to_d3_skip2", dt(2026, time.March, 3), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ev.IsActive(tc.period, tc.ts); got != tc.want {
				t.Fatalf("IsActive(%q, %v) = %v, want %v", tc.period, tc.ts, got, tc.want)
			}
		})
	}
}
