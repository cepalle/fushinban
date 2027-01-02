// SPDX-License-Identifier: AGPL-3.0-or-later

// Package downtime implements the pure recurrence and materialization engine for
// first-class recurring maintenance schedules. All functions are deterministic,
// side-effect free, and DST-safe.
package downtime

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // embed IANA zoneinfo so time.LoadLocation is identical on all OSes

	"github.com/cepalle/fushinban/internal/domain"
)

const (
	// MinDurationMinutes is the shortest allowed recurring maintenance window (1 minute).
	MinDurationMinutes = 1
	// MaxDurationMinutes is the longest allowed recurring maintenance window (30 days).
	MaxDurationMinutes = 43200
	// DefaultMaterializeHorizon is how far ahead recurring schedules are materialized.
	DefaultMaterializeHorizon = 48 * time.Hour
	// DefaultPreviewCount is the default number of upcoming occurrences returned for preview/listing.
	DefaultPreviewCount = 5
	// MaxPreviewCount caps the number of occurrences requested in a single preview call.
	MaxPreviewCount = 20
	// RecurringIDPrefix prefixes every deterministic materialized downtime ID.
	RecurringIDPrefix = "rec:"
)

// MaterializedWindow represents one upcoming concrete maintenance window with a
// deterministic idempotency identifier.
type MaterializedWindow struct {
	ID        string    `json:"id"`
	StartTime time.Time `json:"start_time"`
	EndTime   time.Time `json:"end_time"`
}

// ScheduleSpec holds the pure timing/recurrence parameters of a recurring schedule.
type ScheduleSpec struct {
	ScheduleKind    string
	Weekdays        []int
	DayOfMonth      int
	StartHour       int
	StartMinute     int
	DurationMinutes int
	Timezone        string
}

// ScheduleIDPrefix returns the canonical prefix shared by every materialized
// downtime ID belonging to scheduleID ("rec:<scheduleID>:").
func ScheduleIDPrefix(scheduleID string) string {
	return RecurringIDPrefix + strings.TrimSpace(scheduleID) + ":"
}

// OccurrenceID builds the canonical deterministic idempotency identifier for a
// recurring downtime occurrence starting at start.
func OccurrenceID(scheduleID string, start time.Time) string {
	return ScheduleIDPrefix(scheduleID) + strconv.FormatInt(start.UTC().Unix(), 10)
}

// ObjectOccurrenceID appends a canonical object suffix to a base occurrence ID
// when one recurring schedule materializes across multiple hosts or services.
func ObjectOccurrenceID(baseID string, objType domain.ObjectType, hostName, serviceDesc string) string {
	if objType == domain.ObjectService || serviceDesc != "" {
		return baseID + ":svc:" + hostName + ":" + serviceDesc
	}
	return baseID + ":host:" + hostName
}

// NormalizeScheduleSpec validates and canonicalizes recurrence timing fields.
func NormalizeScheduleSpec(spec ScheduleSpec) (ScheduleSpec, *time.Location, error) {
	spec.ScheduleKind = strings.ToLower(strings.TrimSpace(spec.ScheduleKind))
	spec.Timezone = strings.TrimSpace(spec.Timezone)

	switch spec.ScheduleKind {
	case domain.ScheduleKindDaily:
		spec.Weekdays = nil
		spec.DayOfMonth = 0
	case domain.ScheduleKindWeekly:
		if len(spec.Weekdays) == 0 {
			return ScheduleSpec{}, nil, fmt.Errorf("%w: weekly schedule requires at least one weekday (0=Sun..6=Sat)", domain.ErrValidation)
		}
		var seen [7]bool
		norm := make([]int, 0, len(spec.Weekdays))
		for _, wd := range spec.Weekdays {
			if wd < 0 || wd > 6 {
				return ScheduleSpec{}, nil, fmt.Errorf("%w: weekday %d out of range [0..6]", domain.ErrValidation, wd)
			}
			if !seen[wd] {
				seen[wd] = true
				norm = append(norm, wd)
			}
		}
		slices.Sort(norm)
		spec.Weekdays = norm
		spec.DayOfMonth = 0
	case domain.ScheduleKindMonthly:
		if spec.DayOfMonth < 1 || spec.DayOfMonth > 31 {
			return ScheduleSpec{}, nil, fmt.Errorf("%w: day_of_month must be between 1 and 31", domain.ErrValidation)
		}
		spec.Weekdays = nil
	default:
		return ScheduleSpec{}, nil, fmt.Errorf("%w: schedule_kind must be daily, weekly, or monthly", domain.ErrValidation)
	}

	if spec.StartHour < 0 || spec.StartHour > 23 {
		return ScheduleSpec{}, nil, fmt.Errorf("%w: start_hour must be between 0 and 23", domain.ErrValidation)
	}
	if spec.StartMinute < 0 || spec.StartMinute > 59 {
		return ScheduleSpec{}, nil, fmt.Errorf("%w: start_minute must be between 0 and 59", domain.ErrValidation)
	}
	if spec.DurationMinutes < MinDurationMinutes || spec.DurationMinutes > MaxDurationMinutes {
		return ScheduleSpec{}, nil, fmt.Errorf("%w: duration_minutes must be between %d and %d", domain.ErrValidation, MinDurationMinutes, MaxDurationMinutes)
	}

	loc, err := loadIANALocation(spec.Timezone)
	if err != nil {
		return ScheduleSpec{}, nil, err
	}
	return spec, loc, nil
}

// loadIANALocation validates and loads an explicit IANA timezone name, rejecting
// empty names and the host-dependent "Local" pseudo-zone.
func loadIANALocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil, fmt.Errorf("%w: timezone is required", domain.ErrValidation)
	}
	if strings.EqualFold(tz, "local") {
		return nil, fmt.Errorf("%w: timezone %q is not a portable IANA timezone", domain.ErrValidation, tz)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid timezone %q: %w", domain.ErrValidation, tz, err)
	}
	return loc, nil
}

// NormalizeRecurringDowntime validates and returns a normalized copy of r.
func NormalizeRecurringDowntime(r domain.RecurringDowntime) (domain.RecurringDowntime, error) {
	r.ID = strings.TrimSpace(r.ID)
	r.Name = strings.TrimSpace(r.Name)
	r.TargetType = strings.ToLower(strings.TrimSpace(r.TargetType))
	r.HostName = strings.TrimSpace(r.HostName)
	r.ServiceDesc = strings.TrimSpace(r.ServiceDesc)
	r.TargetName = strings.TrimSpace(r.TargetName)
	r.Comment = strings.TrimSpace(r.Comment)
	r.Author = strings.TrimSpace(r.Author)

	if r.Name == "" {
		return domain.RecurringDowntime{}, fmt.Errorf("%w: name is required", domain.ErrValidation)
	}
	if len(r.Name) > 200 {
		return domain.RecurringDowntime{}, fmt.Errorf("%w: name must not exceed 200 characters", domain.ErrValidation)
	}

	switch r.TargetType {
	case domain.RecurringTargetHost:
		if r.HostName == "" {
			return domain.RecurringDowntime{}, fmt.Errorf("%w: host_name is required for target_type 'host'", domain.ErrValidation)
		}
		if r.ServiceDesc != "" {
			return domain.RecurringDowntime{}, fmt.Errorf("%w: service_desc must be empty for target_type 'host'", domain.ErrValidation)
		}
		r.TargetName = ""
	case domain.RecurringTargetService:
		if r.HostName == "" || r.ServiceDesc == "" {
			return domain.RecurringDowntime{}, fmt.Errorf("%w: host_name and service_desc are required for target_type 'service'", domain.ErrValidation)
		}
		r.TargetName = ""
		r.IncludeServices = false
	case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
		if r.TargetName == "" {
			return domain.RecurringDowntime{}, fmt.Errorf("%w: target_name is required for target_type %q", domain.ErrValidation, r.TargetType)
		}
		r.HostName = ""
		r.ServiceDesc = ""
	case domain.RecurringTargetServicegroup:
		if r.TargetName == "" {
			return domain.RecurringDowntime{}, fmt.Errorf("%w: target_name is required for target_type 'servicegroup'", domain.ErrValidation)
		}
		r.HostName = ""
		r.ServiceDesc = ""
		r.IncludeServices = false
	default:
		return domain.RecurringDowntime{}, fmt.Errorf("%w: target_type must be host, service, hostgroup, servicegroup, or realm", domain.ErrValidation)
	}

	spec, _, err := NormalizeScheduleSpec(ScheduleSpec{
		ScheduleKind:    r.ScheduleKind,
		Weekdays:        r.Weekdays,
		DayOfMonth:      r.DayOfMonth,
		StartHour:       r.StartHour,
		StartMinute:     r.StartMinute,
		DurationMinutes: r.DurationMinutes,
		Timezone:        r.Timezone,
	})
	if err != nil {
		return domain.RecurringDowntime{}, err
	}
	r.ScheduleKind = spec.ScheduleKind
	r.Weekdays = spec.Weekdays
	r.DayOfMonth = spec.DayOfMonth
	r.StartHour = spec.StartHour
	r.StartMinute = spec.StartMinute
	r.DurationMinutes = spec.DurationMinutes
	r.Timezone = spec.Timezone
	return r, nil
}

// ValidateRecurringDowntime validates all fields of a recurring maintenance schedule.
func ValidateRecurringDowntime(r domain.RecurringDowntime) error {
	_, err := NormalizeRecurringDowntime(r)
	return err
}

// NextOccurrencesForSpec computes the next count start timestamps (in UTC) at or
// after from for a validated ScheduleSpec, handling DST transitions and monthly
// day clamping (Feb 28/29, 30-day months) without drifting wall-clock times.
func NextOccurrencesForSpec(spec ScheduleSpec, from time.Time, count int) ([]time.Time, error) {
	if count <= 0 {
		return []time.Time{}, nil
	}
	norm, loc, err := NormalizeScheduleSpec(spec)
	if err != nil {
		return nil, err
	}
	fromUTC := from.UTC()
	fromLoc := fromUTC.In(loc)

	out := make([]time.Time, 0, count)
	switch norm.ScheduleKind {
	case domain.ScheduleKindDaily:
		y, m, d := fromLoc.Date()
		// Start one calendar day before fromLoc to never miss a day around DST shifts.
		for offset := -1; len(out) < count; offset++ {
			cand := localWallTime(y, m, d+offset, norm.StartHour, norm.StartMinute, loc).UTC()
			if !cand.Before(fromUTC) {
				out = append(out, cand)
			}
		}
	case domain.ScheduleKindWeekly:
		var allowed [7]bool
		for _, wd := range norm.Weekdays {
			allowed[wd] = true
		}
		y, m, d := fromLoc.Date()
		for offset := -1; len(out) < count; offset++ {
			dayDate := time.Date(y, m, d+offset, 12, 0, 0, 0, loc)
			if !allowed[int(dayDate.Weekday())] {
				continue
			}
			cand := localWallTime(dayDate.Year(), dayDate.Month(), dayDate.Day(), norm.StartHour, norm.StartMinute, loc).UTC()
			if !cand.Before(fromUTC) {
				out = append(out, cand)
			}
		}
	case domain.ScheduleKindMonthly:
		y, m, _ := fromLoc.Date()
		// Start one calendar month before fromLoc to guard against TZ/DST edges.
		for offset := -1; len(out) < count; offset++ {
			// Normalize (y, m+offset) via day 1 of that month.
			first := time.Date(y, m+time.Month(offset), 1, 12, 0, 0, 0, loc)
			clampedDay := min(norm.DayOfMonth, daysInMonth(first.Year(), first.Month()))
			cand := localWallTime(first.Year(), first.Month(), clampedDay, norm.StartHour, norm.StartMinute, loc).UTC()
			if !cand.Before(fromUTC) {
				out = append(out, cand)
			}
		}
	}
	return out, nil
}

// NextOccurrences computes the next count start times (in UTC) at or after from
// for r, preserving local wall-clock time across DST transitions and clamping
// monthly days (e.g. day 31 -> Feb 28 / Feb 29 in leap years).
func NextOccurrences(r domain.RecurringDowntime, from time.Time, count int) ([]time.Time, error) {
	norm, err := NormalizeRecurringDowntime(r)
	if err != nil {
		return nil, err
	}
	return NextOccurrencesForSpec(ScheduleSpec{
		ScheduleKind:    norm.ScheduleKind,
		Weekdays:        norm.Weekdays,
		DayOfMonth:      norm.DayOfMonth,
		StartHour:       norm.StartHour,
		StartMinute:     norm.StartMinute,
		DurationMinutes: norm.DurationMinutes,
		Timezone:        norm.Timezone,
	}, from, count)
}

// MaterializeWindow produces every active or upcoming maintenance window for an
// enabled recurring schedule whose window overlaps [now, now+horizon) — i.e.,
// start < now+horizon and end > now (including a window already in progress when
// start <= now < end) — assigning each occurrence its deterministic idempotency
// ID ("rec:<id>:<startUnix>").
func MaterializeWindow(r domain.RecurringDowntime, now time.Time, horizon time.Duration) ([]MaterializedWindow, error) {
	if !r.Enabled || horizon <= 0 {
		return []MaterializedWindow{}, nil
	}
	norm, err := NormalizeRecurringDowntime(r)
	if err != nil {
		return nil, err
	}
	if norm.ID == "" {
		return nil, fmt.Errorf("%w: recurring downtime id is required for materialization", domain.ErrValidation)
	}
	loc, err := loadIANALocation(norm.Timezone)
	if err != nil {
		return nil, err
	}

	nowUTC := now.UTC()
	cutoffUTC := nowUTC.Add(horizon)
	dur := time.Duration(norm.DurationMinutes) * time.Minute
	fromLoc := nowUTC.In(loc)
	// Look back far enough to capture any already-active occurrence (start <= now < end),
	// including multi-day windows up to MaxDurationMinutes (30 days) plus DST margin.
	lookbackDays := int(dur/(24*time.Hour)) + 2
	lookbackMonths := int(dur/(28*24*time.Hour)) + 2

	var out []MaterializedWindow
	appendIfInHorizon := func(candUTC time.Time) (done bool) {
		if !candUTC.Before(cutoffUTC) {
			return true
		}
		endUTC := candUTC.Add(dur)
		if endUTC.After(nowUTC) {
			out = append(out, MaterializedWindow{
				ID:        OccurrenceID(norm.ID, candUTC),
				StartTime: candUTC,
				EndTime:   endUTC,
			})
		}
		return false
	}

	switch norm.ScheduleKind {
	case domain.ScheduleKindDaily:
		y, m, d := fromLoc.Date()
		for offset := -lookbackDays; ; offset++ {
			cand := localWallTime(y, m, d+offset, norm.StartHour, norm.StartMinute, loc).UTC()
			if appendIfInHorizon(cand) {
				break
			}
		}
	case domain.ScheduleKindWeekly:
		var allowed [7]bool
		for _, wd := range norm.Weekdays {
			allowed[wd] = true
		}
		y, m, d := fromLoc.Date()
		for offset := -lookbackDays; ; offset++ {
			dayDate := time.Date(y, m, d+offset, 12, 0, 0, 0, loc)
			cand := localWallTime(dayDate.Year(), dayDate.Month(), dayDate.Day(), norm.StartHour, norm.StartMinute, loc).UTC()
			if !cand.Before(cutoffUTC) {
				break
			}
			if !allowed[int(dayDate.Weekday())] {
				continue
			}
			appendIfInHorizon(cand)
		}
	case domain.ScheduleKindMonthly:
		y, m, _ := fromLoc.Date()
		for offset := -lookbackMonths; ; offset++ {
			first := time.Date(y, m+time.Month(offset), 1, 12, 0, 0, 0, loc)
			clampedDay := min(norm.DayOfMonth, daysInMonth(first.Year(), first.Month()))
			cand := localWallTime(first.Year(), first.Month(), clampedDay, norm.StartHour, norm.StartMinute, loc).UTC()
			if appendIfInHorizon(cand) {
				break
			}
		}
	}
	if out == nil {
		return []MaterializedWindow{}, nil
	}
	return out, nil
}

// wallClockCompare compares the local wall-clock (year, month, day, hour, minute)
// of t against the target civil wall-clock tuple, returning -1, 0, or +1.
func wallClockCompare(t time.Time, year int, month time.Month, day, hour, minute int) int {
	if t.Year() != year {
		if t.Year() < year {
			return -1
		}
		return 1
	}
	if t.Month() != month {
		if t.Month() < month {
			return -1
		}
		return 1
	}
	if t.Day() != day {
		if t.Day() < day {
			return -1
		}
		return 1
	}
	if t.Hour() != hour {
		if t.Hour() < hour {
			return -1
		}
		return 1
	}
	if t.Minute() != minute {
		if t.Minute() < minute {
			return -1
		}
		return 1
	}
	return 0
}

// localWallTime resolves a local (year, month, day, hour, minute) wall-clock
// time in loc with deterministic DST handling:
//   - Normal days: exact wall-clock instant in loc.
//   - Fall-back overlap (ambiguous hour): picks the first (earlier, DST) instant
//     so a schedule fires once rather than twice.
//   - Spring-forward gap (non-existent wall time): steps forward to the first
//     valid instant strictly after the DST gap (e.g., 02:30 in America/New_York
//     resolves to 03:00 EDT; 00:30 in America/Santiago resolves to 01:00 -03:00)
//     instead of running 1 hour early in the pre-transition offset.
func localWallTime(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	// Normalize civil date (year, month, day) so callers passing d+offset compare
	// accurately against the actual Gregorian calendar day.
	normDate := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	y, m, d := normDate.Date()

	t := time.Date(y, m, d, hour, minute, 0, 0, loc)
	cmpWall := wallClockCompare(t, y, m, d, hour, minute)
	if cmpWall < 0 {
		// Spring-forward gap: Go's time.Date shifted backward into the pre-transition
		// zone (e.g., 02:30 -> 01:30 EST or 00:30 Sun -> 23:30 Sat). Advance to the
		// exact start of the post-gap zone via ZoneBounds.
		cur := t
		for range 4 {
			_, end := cur.ZoneBounds()
			if end.IsZero() {
				break
			}
			cur = end.In(loc)
			if wallClockCompare(cur, y, m, d, hour, minute) >= 0 {
				return cur
			}
		}
		return cur
	}
	if cmpWall > 0 {
		// Defensive: if a zone rule ever normalized a gap forward past the first valid
		// post-gap instant, snap to the start of that post-gap zone if still >= target.
		if start, _ := t.ZoneBounds(); !start.IsZero() {
			post := start.In(loc)
			if wallClockCompare(post, y, m, d, hour, minute) >= 0 {
				return post
			}
		}
		return t
	}

	// Exact wall-clock match: check for fall-back overlap (ambiguous hour/half-hour).
	// Prefer the first (earlier, pre-fallback) instant so schedules never fire twice.
	if start, _ := t.ZoneBounds(); !start.IsZero() {
		_, curOff := t.Zone()
		_, prevOff := start.Add(-time.Second).In(loc).Zone()
		if prevOff > curOff {
			delta := time.Duration(prevOff-curOff) * time.Second
			earlier := t.Add(-delta).In(loc)
			if wallClockCompare(earlier, y, m, d, hour, minute) == 0 {
				return earlier
			}
		}
	}
	return t
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
