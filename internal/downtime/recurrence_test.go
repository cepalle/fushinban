// SPDX-License-Identifier: AGPL-3.0-or-later

package downtime

import (
	"errors"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func baseSchedule() domain.RecurringDowntime {
	return domain.RecurringDowntime{
		ID:              "rec-1",
		Name:            "Nightly Patching",
		TargetType:      domain.RecurringTargetHost,
		HostName:        "web-01",
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       2,
		StartMinute:     0,
		DurationMinutes: 120,
		Timezone:        "UTC",
		Fixed:           true,
		Comment:         "Nightly maintenance",
		Author:          "ops",
		Enabled:         true,
	}
}

func TestValidateRecurringDowntime(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*domain.RecurringDowntime)
		wantErr bool
	}{
		{name: "valid host daily", mutate: func(_ *domain.RecurringDowntime) {}, wantErr: false},
		{name: "valid service weekly", mutate: func(r *domain.RecurringDowntime) {
			r.TargetType = domain.RecurringTargetService
			r.ServiceDesc = "HTTP"
			r.ScheduleKind = domain.ScheduleKindWeekly
			r.Weekdays = []int{6, 0, 6}
			r.Timezone = "Europe/Paris"
		}, wantErr: false},
		{name: "valid hostgroup monthly", mutate: func(r *domain.RecurringDowntime) {
			r.TargetType = domain.RecurringTargetHostgroup
			r.HostName = ""
			r.TargetName = "prod-web"
			r.IncludeServices = true
			r.ScheduleKind = domain.ScheduleKindMonthly
			r.DayOfMonth = 31
			r.Timezone = "America/New_York"
		}, wantErr: false},
		{name: "valid servicegroup", mutate: func(r *domain.RecurringDowntime) {
			r.TargetType = domain.RecurringTargetServicegroup
			r.HostName = ""
			r.TargetName = "db-checks"
		}, wantErr: false},
		{name: "valid realm", mutate: func(r *domain.RecurringDowntime) {
			r.TargetType = domain.RecurringTargetRealm
			r.HostName = ""
			r.TargetName = "eu-west"
		}, wantErr: false},
		{name: "empty name", mutate: func(r *domain.RecurringDowntime) { r.Name = "   " }, wantErr: true},
		{name: "invalid target_type", mutate: func(r *domain.RecurringDowntime) { r.TargetType = "cluster" }, wantErr: true},
		{name: "host missing host_name", mutate: func(r *domain.RecurringDowntime) { r.HostName = "" }, wantErr: true},
		{name: "host with service_desc", mutate: func(r *domain.RecurringDowntime) { r.ServiceDesc = "HTTP" }, wantErr: true},
		{name: "service missing service_desc", mutate: func(r *domain.RecurringDowntime) {
			r.TargetType = domain.RecurringTargetService
			r.ServiceDesc = ""
		}, wantErr: true},
		{name: "hostgroup missing target_name", mutate: func(r *domain.RecurringDowntime) {
			r.TargetType = domain.RecurringTargetHostgroup
			r.HostName = ""
			r.TargetName = ""
		}, wantErr: true},
		{name: "invalid schedule_kind", mutate: func(r *domain.RecurringDowntime) { r.ScheduleKind = "hourly" }, wantErr: true},
		{name: "weekly missing weekdays", mutate: func(r *domain.RecurringDowntime) {
			r.ScheduleKind = domain.ScheduleKindWeekly
			r.Weekdays = nil
		}, wantErr: true},
		{name: "weekly weekday out of range", mutate: func(r *domain.RecurringDowntime) {
			r.ScheduleKind = domain.ScheduleKindWeekly
			r.Weekdays = []int{7}
		}, wantErr: true},
		{name: "monthly day 0", mutate: func(r *domain.RecurringDowntime) {
			r.ScheduleKind = domain.ScheduleKindMonthly
			r.DayOfMonth = 0
		}, wantErr: true},
		{name: "monthly day 32", mutate: func(r *domain.RecurringDowntime) {
			r.ScheduleKind = domain.ScheduleKindMonthly
			r.DayOfMonth = 32
		}, wantErr: true},
		{name: "start_hour 24", mutate: func(r *domain.RecurringDowntime) { r.StartHour = 24 }, wantErr: true},
		{name: "start_hour negative", mutate: func(r *domain.RecurringDowntime) { r.StartHour = -1 }, wantErr: true},
		{name: "start_minute 60", mutate: func(r *domain.RecurringDowntime) { r.StartMinute = 60 }, wantErr: true},
		{name: "duration 0", mutate: func(r *domain.RecurringDowntime) { r.DurationMinutes = 0 }, wantErr: true},
		{name: "duration over max", mutate: func(r *domain.RecurringDowntime) { r.DurationMinutes = MaxDurationMinutes + 1 }, wantErr: true},
		{name: "empty timezone", mutate: func(r *domain.RecurringDowntime) { r.Timezone = "" }, wantErr: true},
		{name: "Local timezone rejected", mutate: func(r *domain.RecurringDowntime) { r.Timezone = "Local" }, wantErr: true},
		{name: "invalid timezone", mutate: func(r *domain.RecurringDowntime) { r.Timezone = "Mars/Olympus" }, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := baseSchedule()
			tc.mutate(&r)
			err := ValidateRecurringDowntime(r)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected validation error, got nil")
				}
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("expected domain.ErrValidation, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNextOccurrences_DailyWeeklyMonthlyClamping(t *testing.T) {
	t.Run("daily exact and after boundary", func(t *testing.T) {
		r := baseSchedule()
		from := time.Date(2027, 1, 10, 2, 0, 0, 0, time.UTC)
		got, err := NextOccurrences(r, from, 3)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		want := []time.Time{
			time.Date(2027, 1, 10, 2, 0, 0, 0, time.UTC),
			time.Date(2027, 1, 11, 2, 0, 0, 0, time.UTC),
			time.Date(2027, 1, 12, 2, 0, 0, 0, time.UTC),
		}
		assertTimesEqual(t, got, want)

		// One second past 02:00 skips today.
		gotAfter, err := NextOccurrences(r, from.Add(time.Second), 2)
		if err != nil {
			t.Fatalf("NextOccurrences after: %v", err)
		}
		assertTimesEqual(t, gotAfter, want[1:])
	})

	t.Run("weekly multi-day unsorted deduplicated", func(t *testing.T) {
		r := baseSchedule()
		r.ScheduleKind = domain.ScheduleKindWeekly
		r.Weekdays = []int{5, 1, 5} // Mon (1) & Fri (5)
		r.StartHour = 22
		r.StartMinute = 30
		// 2027-01-11 is Monday.
		from := time.Date(2027, 1, 11, 12, 0, 0, 0, time.UTC)
		got, err := NextOccurrences(r, from, 4)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		want := []time.Time{
			time.Date(2027, 1, 11, 22, 30, 0, 0, time.UTC), // Mon
			time.Date(2027, 1, 15, 22, 30, 0, 0, time.UTC), // Fri
			time.Date(2027, 1, 18, 22, 30, 0, 0, time.UTC), // Mon
			time.Date(2027, 1, 22, 22, 30, 0, 0, time.UTC), // Fri
		}
		assertTimesEqual(t, got, want)
	})

	t.Run("monthly day 31 clamps Feb 28 non-leap, Apr 30, and Feb 29 leap year", func(t *testing.T) {
		r := baseSchedule()
		r.ScheduleKind = domain.ScheduleKindMonthly
		r.DayOfMonth = 31
		r.StartHour = 3
		r.StartMinute = 15
		from := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		got, err := NextOccurrences(r, from, 14)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		// Spot-check Jan 31 2027, Feb 28 2027 (non-leap), Mar 31, Apr 30, ..., Feb 29 2028 (leap!).
		checks := map[int]time.Time{
			0:  time.Date(2027, 1, 31, 3, 15, 0, 0, time.UTC),
			1:  time.Date(2027, 2, 28, 3, 15, 0, 0, time.UTC),
			2:  time.Date(2027, 3, 31, 3, 15, 0, 0, time.UTC),
			3:  time.Date(2027, 4, 30, 3, 15, 0, 0, time.UTC),
			12: time.Date(2028, 1, 31, 3, 15, 0, 0, time.UTC),
			13: time.Date(2028, 2, 29, 3, 15, 0, 0, time.UTC),
		}
		for idx, want := range checks {
			if !got[idx].Equal(want) {
				t.Errorf("occurrence[%d] = %s, want %s", idx, got[idx], want)
			}
		}
	})
}

func TestNextOccurrences_DSTTransitions(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation NY: %v", err)
	}
	parisLoc, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatalf("LoadLocation Paris: %v", err)
	}

	t.Run("America/New_York spring forward preserves wall clock 03:00", func(t *testing.T) {
		// 2027-03-14 02:00 EST -> 03:00 EDT.
		r := baseSchedule()
		r.Timezone = "America/New_York"
		r.StartHour = 3
		r.StartMinute = 0
		from := time.Date(2027, 3, 13, 0, 0, 0, 0, nyLoc)
		got, err := NextOccurrences(r, from, 3)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		want := []time.Time{
			time.Date(2027, 3, 13, 8, 0, 0, 0, time.UTC), // 03:00 EST (-05:00)
			time.Date(2027, 3, 14, 7, 0, 0, 0, time.UTC), // 03:00 EDT (-04:00) — 23h after previous!
			time.Date(2027, 3, 15, 7, 0, 0, 0, time.UTC), // 03:00 EDT (-04:00)
		}
		assertTimesEqual(t, got, want)
		for i, ts := range got {
			local := ts.In(nyLoc)
			if local.Hour() != 3 || local.Minute() != 0 {
				t.Errorf("occ[%d] local = %s, want 03:00 local", i, local)
			}
		}
	})

	t.Run("America/New_York spring forward gap 02:30 advances strictly past gap to 03:00 EDT", func(t *testing.T) {
		r := baseSchedule()
		r.Timezone = "America/New_York"
		r.StartHour = 2
		r.StartMinute = 30
		from := time.Date(2027, 3, 13, 0, 0, 0, 0, nyLoc)
		got, err := NextOccurrences(r, from, 3)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("expected 3 occurrences, got %d", len(got))
		}
		wantRFC3339 := []string{
			"2027-03-13T02:30:00-05:00", // Sat 02:30 EST (07:30Z)
			"2027-03-14T03:00:00-04:00", // Sun 02:30 gap -> first valid instant AFTER gap: 03:00 EDT (07:00Z), NEVER 01:30 EST!
			"2027-03-15T02:30:00-04:00", // Mon 02:30 EDT (06:30Z)
		}
		for i, wantStr := range wantRFC3339 {
			if gotStr := got[i].In(nyLoc).Format(time.RFC3339); gotStr != wantStr {
				t.Errorf("occ[%d] local = %s, want %s (utc=%s)", i, gotStr, wantStr, got[i].Format(time.RFC3339))
			}
		}
		for i := 1; i < len(got); i++ {
			if !got[i].After(got[i-1]) {
				t.Fatalf("occurrences not strictly increasing: %v", got)
			}
		}
	})

	t.Run("America/Santiago midnight spring forward gap 00:30 advances strictly past gap to 01:00 -03:00 (not Saturday!)", func(t *testing.T) {
		santiagoLoc, err := time.LoadLocation("America/Santiago")
		if err != nil {
			t.Fatalf("LoadLocation Santiago: %v", err)
		}
		// 2027-09-05 00:00 -04:00 jumps directly to 2027-09-05 01:00 -03:00.
		r := baseSchedule()
		r.Timezone = "America/Santiago"
		r.StartHour = 0
		r.StartMinute = 30
		from := time.Date(2027, 9, 4, 0, 0, 0, 0, santiagoLoc)
		got, err := NextOccurrences(r, from, 3)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		wantRFC3339 := []string{
			"2027-09-04T00:30:00-04:00", // Sat 00:30 -04:00
			"2027-09-05T01:00:00-03:00", // Sun 00:30 gap -> first valid instant AFTER gap: 01:00 -03:00 (NEVER Sat 23:30 -04:00!)
			"2027-09-06T00:30:00-03:00", // Mon 00:30 -03:00
		}
		if len(got) != len(wantRFC3339) {
			t.Fatalf("expected %d occurrences, got %d: %v", len(wantRFC3339), len(got), got)
		}
		for i, wantStr := range wantRFC3339 {
			if gotStr := got[i].In(santiagoLoc).Format(time.RFC3339); gotStr != wantStr {
				t.Errorf("occ[%d] local = %s, want %s (utc=%s)", i, gotStr, wantStr, got[i].Format(time.RFC3339))
			}
		}
	})

	t.Run("America/New_York fall back ambiguous 01:30 fires ONCE per calendar day (first/EDT instant)", func(t *testing.T) {
		// 2027-11-07 02:00 EDT -> 01:00 EST: 01:30 occurs twice (05:30Z EDT and 06:30Z EST).
		r := baseSchedule()
		r.Timezone = "America/New_York"
		r.StartHour = 1
		r.StartMinute = 30
		from := time.Date(2027, 11, 6, 0, 0, 0, 0, nyLoc)
		got, err := NextOccurrences(r, from, 3)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		want := []time.Time{
			time.Date(2027, 11, 6, 5, 30, 0, 0, time.UTC), // Nov 6 01:30 EDT
			time.Date(2027, 11, 7, 5, 30, 0, 0, time.UTC), // Nov 7 01:30 EDT (first occurrence, once only!)
			time.Date(2027, 11, 8, 6, 30, 0, 0, time.UTC), // Nov 8 01:30 EST (25h later)
		}
		assertTimesEqual(t, got, want)
		wantRFC3339 := []string{
			"2027-11-06T01:30:00-04:00",
			"2027-11-07T01:30:00-04:00",
			"2027-11-08T01:30:00-05:00",
		}
		for i, wantStr := range wantRFC3339 {
			if gotStr := got[i].In(nyLoc).Format(time.RFC3339); gotStr != wantStr {
				t.Errorf("occ[%d] local = %s, want %s", i, gotStr, wantStr)
			}
		}
	})

	t.Run("Europe/Paris fall back 02:30 fires ONCE on Oct 31", func(t *testing.T) {
		// 2027-10-31 03:00 CEST (+02:00) -> 02:00 CET (+01:00).
		r := baseSchedule()
		r.Timezone = "Europe/Paris"
		r.StartHour = 2
		r.StartMinute = 30
		from := time.Date(2027, 10, 30, 0, 0, 0, 0, parisLoc)
		got, err := NextOccurrences(r, from, 3)
		if err != nil {
			t.Fatalf("NextOccurrences: %v", err)
		}
		want := []time.Time{
			time.Date(2027, 10, 30, 0, 30, 0, 0, time.UTC), // Oct 30 02:30 CEST
			time.Date(2027, 10, 31, 0, 30, 0, 0, time.UTC), // Oct 31 02:30 CEST (first occurrence)
			time.Date(2027, 11, 1, 1, 30, 0, 0, time.UTC),  // Nov 1 02:30 CET
		}
		assertTimesEqual(t, got, want)
	})
}

func TestMaterializeWindow_DeterministicIDsAndHorizon(t *testing.T) {
	r := baseSchedule()
	r.ID = "sched-42"
	r.DurationMinutes = 90
	now := time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC)

	windows, err := MaterializeWindow(r, now, DefaultMaterializeHorizon)
	if err != nil {
		t.Fatalf("MaterializeWindow: %v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("expected 2 occurrences in 48h horizon, got %d: %+v", len(windows), windows)
	}
	s1 := time.Date(2027, 5, 1, 2, 0, 0, 0, time.UTC)
	s2 := time.Date(2027, 5, 2, 2, 0, 0, 0, time.UTC)
	if windows[0].ID != OccurrenceID("sched-42", s1) || !windows[0].StartTime.Equal(s1) || !windows[0].EndTime.Equal(s1.Add(90*time.Minute)) {
		t.Fatalf("unexpected window[0]: %+v", windows[0])
	}
	if windows[1].ID != OccurrenceID("sched-42", s2) || !windows[1].StartTime.Equal(s2) || !windows[1].EndTime.Equal(s2.Add(90*time.Minute)) {
		t.Fatalf("unexpected window[1]: %+v", windows[1])
	}

	// Deterministic across repeated calls (simulated restarts).
	again, err := MaterializeWindow(r, now, DefaultMaterializeHorizon)
	if err != nil {
		t.Fatalf("MaterializeWindow second call: %v", err)
	}
	if again[0].ID != windows[0].ID || again[1].ID != windows[1].ID {
		t.Fatalf("IDs not deterministic: %+v vs %+v", again, windows)
	}

	// Disabled schedule materializes nothing.
	r.Enabled = false
	disabled, err := MaterializeWindow(r, now, DefaultMaterializeHorizon)
	if err != nil || len(disabled) != 0 {
		t.Fatalf("expected 0 windows for disabled schedule, got %d err=%v", len(disabled), err)
	}

	// ObjectOccurrenceID formats host and service suffixes cleanly.
	if got := ObjectOccurrenceID("rec:abc:123", domain.ObjectHost, "web-1", ""); got != "rec:abc:123:host:web-1" {
		t.Fatalf("ObjectOccurrenceID host = %q", got)
	}
	if got := ObjectOccurrenceID("rec:abc:123", domain.ObjectService, "web-1", "HTTP"); got != "rec:abc:123:svc:web-1:HTTP" {
		t.Fatalf("ObjectOccurrenceID svc = %q", got)
	}
	if got := ScheduleIDPrefix("sched-42"); got != "rec:sched-42:" {
		t.Fatalf("ScheduleIDPrefix = %q", got)
	}
}

func TestMaterializeWindow_IncludesAlreadyActiveWindow(t *testing.T) {
	t.Run("daily schedule created mid-window includes active occurrence", func(t *testing.T) {
		r := baseSchedule()
		r.ID = "sched-active"
		r.StartHour = 2
		r.StartMinute = 0
		r.DurationMinutes = 120 // 02:00..04:00 UTC

		// Created at 02:45 UTC — already 45 minutes into today's window!
		now := time.Date(2027, 5, 1, 2, 45, 0, 0, time.UTC)
		windows, err := MaterializeWindow(r, now, DefaultMaterializeHorizon)
		if err != nil {
			t.Fatalf("MaterializeWindow: %v", err)
		}
		// Should include today's active 02:00..04:00 window AND the next two days inside [now, now+48h)
		// (May 2 02:00 and May 3 02:00 are both < May 3 02:45).
		if len(windows) != 3 {
			t.Fatalf("expected 3 windows (1 active + 2 upcoming), got %d: %+v", len(windows), windows)
		}
		wantStart := time.Date(2027, 5, 1, 2, 0, 0, 0, time.UTC)
		wantEnd := time.Date(2027, 5, 1, 4, 0, 0, 0, time.UTC)
		if !windows[0].StartTime.Equal(wantStart) || !windows[0].EndTime.Equal(wantEnd) || windows[0].ID != OccurrenceID("sched-active", wantStart) {
			t.Fatalf("unexpected active window[0]: %+v", windows[0])
		}

		// Exactly at window end (04:00 UTC), the ended window must NOT be included.
		atEnd, err := MaterializeWindow(r, wantEnd, DefaultMaterializeHorizon)
		if err != nil {
			t.Fatalf("MaterializeWindow at end: %v", err)
		}
		if len(atEnd) != 2 || !atEnd[0].StartTime.Equal(time.Date(2027, 5, 2, 2, 0, 0, 0, time.UTC)) {
			t.Fatalf("expected ended window to be excluded at exact end time, got %+v", atEnd)
		}
	})

	t.Run("multi-day weekly schedule created on day 2 of 3-day window still includes it", func(t *testing.T) {
		r := baseSchedule()
		r.ID = "sched-multiday"
		r.ScheduleKind = domain.ScheduleKindWeekly
		r.Weekdays = []int{5} // Friday
		r.StartHour = 20
		r.StartMinute = 0
		r.DurationMinutes = 3 * 24 * 60 // 72h: Fri 20:00 -> Mon 20:00

		// 2027-05-07 is Friday; now is Sunday 2027-05-09 12:00 UTC (inside Fri..Mon window).
		now := time.Date(2027, 5, 9, 12, 0, 0, 0, time.UTC)
		windows, err := MaterializeWindow(r, now, DefaultMaterializeHorizon)
		if err != nil {
			t.Fatalf("MaterializeWindow multi-day: %v", err)
		}
		wantStart := time.Date(2027, 5, 7, 20, 0, 0, 0, time.UTC)
		if len(windows) != 1 || !windows[0].StartTime.Equal(wantStart) || !windows[0].EndTime.Equal(wantStart.Add(72*time.Hour)) {
			t.Fatalf("expected active 72h weekend window, got %+v", windows)
		}
	})
}

func assertTimesEqual(t *testing.T, got, want []time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("len(got)=%d want %d\n got=%v\nwant=%v", len(got), len(want), got, want)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Errorf("[%d] got %s, want %s", i, got[i], want[i])
		}
	}
}
