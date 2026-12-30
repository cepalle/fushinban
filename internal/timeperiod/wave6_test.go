// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave6_TimezoneAwareEvaluation(t *testing.T) {
	loc, err := ResolveTimezone("America/New_York")
	if err != nil {
		t.Fatalf("ResolveTimezone(America/New_York): %v", err)
	}
	utcLoc, err := ResolveTimezone("")
	if err != nil || utcLoc != time.UTC {
		t.Fatalf("ResolveTimezone('') = (%v, %v), want UTC", utcLoc, err)
	}

	r, err := ParseRanges("09:00-17:00")
	if err != nil {
		t.Fatalf("ParseRanges: %v", err)
	}
	tp := domain.TimePeriod{
		Name: "ny-work",
		Weekdays: map[time.Weekday][]domain.TimeRange{
			time.Monday: r,
		},
	}
	ev := NewEvaluator([]domain.TimePeriod{tp})

	// 2026-07-06 (Monday) 14:00 UTC = 10:00 EDT (active in NY).
	t1 := time.Date(2026, time.July, 6, 14, 0, 0, 0, time.UTC)
	if !ev.IsActiveInLocation("ny-work", t1, loc) {
		t.Errorf("expected active at %s in NY", t1)
	}
	// 2026-07-06 12:00 UTC = 08:00 EDT (inactive in NY, next valid = 13:00 UTC = 09:00 EDT).
	t2 := time.Date(2026, time.July, 6, 12, 0, 0, 0, time.UTC)
	if ev.IsActiveInLocation("ny-work", t2, loc) {
		t.Errorf("expected inactive at %s in NY", t2)
	}
	next, ok := ev.NextValidTimeInLocation("ny-work", t2, loc)
	if !ok {
		t.Fatalf("expected NextValidTimeInLocation ok")
	}
	want := time.Date(2026, time.July, 6, 13, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Errorf("NextValidTimeInLocation = %s, want %s", next, want)
	}
}
