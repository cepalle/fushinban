// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

var weekdayMap = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

var monthMap = map[string]time.Month{
	"january":   time.January,
	"february":  time.February,
	"march":     time.March,
	"april":     time.April,
	"may":       time.May,
	"june":      time.June,
	"july":      time.July,
	"august":    time.August,
	"september": time.September,
	"october":   time.October,
	"november":  time.November,
	"december":  time.December,
}

// IsWeekdayDirective reports whether key is a weekday name.
func IsWeekdayDirective(key string) (time.Weekday, bool) {
	wd, ok := weekdayMap[strings.ToLower(strings.TrimSpace(key))]
	return wd, ok
}

// ParseRanges parses comma-separated HH:MM-HH:MM windows (supporting 24:00 as end).
func ParseRanges(raw string) ([]domain.TimeRange, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("empty time range")
	}
	parts := strings.Split(raw, ",")
	ranges := make([]domain.TimeRange, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		halves := strings.SplitN(p, "-", 2)
		if len(halves) != 2 {
			return nil, fmt.Errorf("invalid time range %q: expected HH:MM-HH:MM", p)
		}
		start, err := parseClockMin(halves[0], false)
		if err != nil {
			return nil, fmt.Errorf("invalid range start %q: %w", p, err)
		}
		end, err := parseClockMin(halves[1], true)
		if err != nil {
			return nil, fmt.Errorf("invalid range end %q: %w", p, err)
		}
		if end <= start {
			return nil, fmt.Errorf("invalid time range %q: end must be after start", p)
		}
		ranges = append(ranges, domain.TimeRange{StartMin: start, EndMin: end})
	}
	if len(ranges) == 0 {
		return nil, fmt.Errorf("no valid time ranges in %q", raw)
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].StartMin < ranges[j].StartMin })
	return ranges, nil
}

func parseClockMin(s string, allow24 bool) (int, error) {
	s = strings.TrimSpace(s)
	fields := strings.SplitN(s, ":", 2)
	if len(fields) != 2 {
		return 0, fmt.Errorf("expected HH:MM")
	}
	hh, err := strconv.Atoi(fields[0])
	if err != nil || hh < 0 {
		return 0, fmt.Errorf("invalid hour %q", fields[0])
	}
	mm, err := strconv.Atoi(fields[1])
	if err != nil || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("invalid minute %q", fields[1])
	}
	if hh == 24 && mm == 0 && allow24 {
		return 1440, nil
	}
	if hh > 23 {
		return 0, fmt.Errorf("hour %d out of range", hh)
	}
	return hh*60 + mm, nil
}

// ParseException parses a Nagios/Shinken date exception line:
//   - YYYY-MM-DD HH:MM-HH:MM
//   - january 1 00:00-24:00
//   - monday 1 september 00:00-24:00
//   - monday -1 may 00:00-24:00
func ParseException(key, value string) (domain.DateException, error) {
	key = strings.TrimSpace(key)
	ranges, err := ParseRanges(value)
	if err != nil {
		return domain.DateException{}, err
	}
	raw := key + " " + strings.TrimSpace(value)

	if len(key) == 10 && key[4] == '-' && key[7] == '-' {
		dt, err := time.Parse("2006-01-02", key)
		if err != nil {
			return domain.DateException{}, fmt.Errorf("invalid exact date %q: %w", key, err)
		}
		return domain.DateException{
			Kind:   "exact_date",
			Year:   dt.Year(),
			Month:  dt.Month(),
			Day:    dt.Day(),
			Ranges: ranges,
			Raw:    raw,
		}, nil
	}

	fields := strings.Fields(strings.ToLower(key))
	if len(fields) == 2 {
		mon, ok := monthMap[fields[0]]
		if ok {
			day, err := strconv.Atoi(fields[1])
			if err != nil || day < 1 || day > 31 {
				return domain.DateException{}, fmt.Errorf("invalid month day in %q", key)
			}
			return domain.DateException{
				Kind:   "month_day",
				Month:  mon,
				Day:    day,
				Ranges: ranges,
				Raw:    raw,
			}, nil
		}
	}

	if len(fields) == 3 {
		wd, okW := weekdayMap[fields[0]]
		nth, errN := strconv.Atoi(fields[1])
		mon, okM := monthMap[fields[2]]
		if okW && errN == nil && nth != 0 && nth >= -5 && nth <= 5 && okM {
			return domain.DateException{
				Kind:    "nth_weekday",
				Weekday: wd,
				Nth:     nth,
				Month:   mon,
				Ranges:  ranges,
				Raw:     raw,
			}, nil
		}
	}

	return domain.DateException{}, fmt.Errorf("unsupported timeperiod directive %q", key)
}

// Evaluator evaluates compiled timeperiods with exclusion cycle protection.
type Evaluator struct {
	periods map[string]domain.TimePeriod
}

// NewEvaluator builds an Evaluator from a slice of TimePeriods.
func NewEvaluator(periods []domain.TimePeriod) *Evaluator {
	m := make(map[string]domain.TimePeriod, len(periods))
	for _, tp := range periods {
		m[tp.Name] = tp
	}
	return &Evaluator{periods: m}
}

// IsActive reports whether periodName covers timestamp t using a zero-alloc
// stack cycle guard instead of allocating a visited map on every check.
func (e *Evaluator) IsActive(periodName string, t time.Time) bool {
	if periodName == "" || e == nil {
		return true
	}
	var stackBuf [8]string
	return e.isActive(periodName, t, stackBuf[:0])
}

func (e *Evaluator) isActive(periodName string, t time.Time, visited []string) bool {
	for _, v := range visited {
		if v == periodName {
			return false
		}
	}
	tp, ok := e.periods[periodName]
	if !ok {
		return true
	}
	visited = append(visited, periodName)

	// Excluded timeperiods take precedence.
	for _, ex := range tp.Exclude {
		if e.isActive(ex, t, visited) {
			return false
		}
	}

	minOfDay := t.Hour()*60 + t.Minute()
	ranges := dayRangesFor(tp, t)
	return inRanges(minOfDay, ranges)
}

func dayRangesFor(tp domain.TimePeriod, t time.Time) []domain.TimeRange {
	if len(tp.Exceptions) > 0 {
		// Date exceptions override weekday definitions when matching the calendar date
		// (most specific kind first: exact_date > month_day > nth_weekday).
		for _, kind := range [3]string{"exact_date", "month_day", "nth_weekday"} {
			var matched []domain.TimeRange
			found := false
			for _, exc := range tp.Exceptions {
				if exc.Kind != kind || !matchesException(exc, t) {
					continue
				}
				found = true
				matched = append(matched, exc.Ranges...)
			}
			if found {
				return matched
			}
		}
	}
	return tp.Weekdays[t.Weekday()]
}

// NextValidTime returns the earliest minute >= after where periodName is active,
// searching up to 366 days ahead by jumping directly across inactive time ranges
// and full inactive days (O(days_skipped) instead of up to 527,040 minute iterations).
func (e *Evaluator) NextValidTime(periodName string, after time.Time) (time.Time, bool) {
	t := after.Truncate(time.Minute)
	if t.Before(after) {
		t = t.Add(time.Minute)
	}
	if e.IsActive(periodName, t) {
		return t, true
	}
	tp, ok := e.periods[periodName]
	if !ok {
		return t, true
	}
	limit := t.Add(366 * 24 * time.Hour)
	cur := t.Add(time.Minute)
	for cur.Before(limit) {
		ranges := dayRangesFor(tp, cur)
		minOfDay := cur.Hour()*60 + cur.Minute()

		// Find the earliest minute >= minOfDay covered by today's ranges.
		bestStart := 24 * 60
		for _, r := range ranges {
			if r.EndMin <= minOfDay {
				continue
			}
			cand := r.StartMin
			if cand < minOfDay {
				cand = minOfDay
			}
			if cand < bestStart {
				bestStart = cand
			}
		}

		if bestStart >= 24*60 {
			// No active ranges remain today; jump directly to 00:00 of the next day.
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, cur.Location())
			continue
		}

		if bestStart > minOfDay {
			cur = cur.Add(time.Duration(bestStart-minOfDay) * time.Minute)
			if !cur.Before(limit) {
				break
			}
		}

		if e.IsActive(periodName, cur) {
			return cur, true
		}

		// cur is within a range of tp but blocked by an excluded period; step forward.
		cur = cur.Add(time.Minute)
	}
	return time.Time{}, false
}

func inRanges(minOfDay int, ranges []domain.TimeRange) bool {
	for _, r := range ranges {
		if minOfDay >= r.StartMin && minOfDay < r.EndMin {
			return true
		}
	}
	return false
}

func matchesException(exc domain.DateException, t time.Time) bool {
	switch exc.Kind {
	case "exact_date":
		return t.Year() == exc.Year && t.Month() == exc.Month && t.Day() == exc.Day
	case "month_day":
		return t.Month() == exc.Month && t.Day() == exc.Day
	case "nth_weekday":
		if t.Month() != exc.Month || t.Weekday() != exc.Weekday {
			return false
		}
		return matchesNthWeekday(t, exc.Nth)
	default:
		return false
	}
}

func matchesNthWeekday(t time.Time, nth int) bool {
	if nth > 0 {
		occurrence := (t.Day()-1)/7 + 1
		return occurrence == nth
	}
	// Negative: -1 is the last occurrence of that weekday in the month.
	lastDay := time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, t.Location()).Day()
	remaining := lastDay - t.Day()
	fromEnd := remaining/7 + 1
	return -fromEnd == nth
}
