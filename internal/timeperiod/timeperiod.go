// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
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
	sawEmpty := false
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
		// Nagios uses 00:00-00:00 to denote an explicitly disabled/empty range.
		if start == 0 && end == 0 {
			sawEmpty = true
			continue
		}
		if end <= start {
			return nil, fmt.Errorf("invalid time range %q: end must be after start", p)
		}
		ranges = append(ranges, domain.TimeRange{StartMin: start, EndMin: end})
	}
	if len(ranges) == 0 && !sawEmpty {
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
//   - YYYY-MM-DD [/ N] HH:MM-HH:MM
//   - YYYY-MM-DD - YYYY-MM-DD [/ N] HH:MM-HH:MM
//   - <month> <day|-day> [/ N] HH:MM-HH:MM
//   - <month> <day|-day> - <month> <day|-day> [/ N] HH:MM-HH:MM
//   - day <n|-n> [/ N] HH:MM-HH:MM
//   - day <n|-n> - day <n|-n> [/ N] HH:MM-HH:MM
//   - <weekday> <nth|-nth> <month> [/ N] HH:MM-HH:MM
//   - <weekday> <nth|-nth> <month> - <weekday> <nth|-nth> <month> [/ N] HH:MM-HH:MM
//   - <weekday> <nth|-nth> [/ N] HH:MM-HH:MM
//   - <weekday> <nth|-nth> - <weekday> <nth|-nth> [/ N] HH:MM-HH:MM
//
// The end of a range may be shortened to its number: "july 10 - 15", "monday 1 - 3".
func ParseException(key, value string) (domain.DateException, error) {
	key = strings.TrimSpace(key)
	ranges, err := ParseRanges(value)
	if err != nil {
		return domain.DateException{}, err
	}
	raw := key + " " + strings.TrimSpace(value)

	datePart := key
	skipInterval := 0
	if slashIdx := strings.LastIndexByte(key, '/'); slashIdx >= 0 {
		left := strings.TrimSpace(key[:slashIdx])
		skipStr := strings.TrimSpace(key[slashIdx+1:])
		if strings.ContainsRune(left, '/') {
			return domain.DateException{}, fmt.Errorf("invalid skip interval syntax in %q", key)
		}
		n, err := strconv.Atoi(skipStr)
		if err != nil || n < 1 {
			return domain.DateException{}, fmt.Errorf("invalid skip interval %q in %q (must be integer >= 1)", skipStr, key)
		}
		datePart = left
		skipInterval = n
	}

	fields := strings.Fields(strings.ToLower(datePart))
	if len(fields) == 0 {
		return domain.DateException{}, fmt.Errorf("unsupported timeperiod directive %q", key)
	}

	// Check for range separator token "-" (distinct from YYYY-MM-DD and negative ordinals like -1).
	dashIdx := -1
	for i, f := range fields {
		if f == "-" {
			if dashIdx >= 0 {
				return domain.DateException{}, fmt.Errorf("multiple range separators in %q", key)
			}
			dashIdx = i
		}
	}

	if dashIdx >= 0 {
		if dashIdx == 0 || dashIdx == len(fields)-1 {
			return domain.DateException{}, fmt.Errorf("invalid date range %q", key)
		}
		startToks := fields[:dashIdx]
		endToks := fields[dashIdx+1:]

		if len(startToks) == 1 && len(endToks) == 1 && looksLikeExactDate(startToks[0]) && looksLikeExactDate(endToks[0]) {
			start, err := time.Parse("2006-01-02", startToks[0])
			if err != nil {
				return domain.DateException{}, fmt.Errorf("invalid exact start date %q: %w", startToks[0], err)
			}
			end, err := time.Parse("2006-01-02", endToks[0])
			if err != nil {
				return domain.DateException{}, fmt.Errorf("invalid exact end date %q: %w", endToks[0], err)
			}
			if end.Before(start) {
				return domain.DateException{}, fmt.Errorf("invalid date range %q: end date before start date", key)
			}
			return domain.DateException{
				Kind:         domain.DateExceptionDateRange,
				Year:         start.Year(),
				Month:        start.Month(),
				Day:          start.Day(),
				EndYear:      end.Year(),
				EndMonth:     end.Month(),
				EndDay:       end.Day(),
				SkipInterval: skipInterval,
				Ranges:       ranges,
				Raw:          raw,
			}, nil
		}

		if len(startToks) == 2 && len(endToks) == 1 {
			endToks = []string{startToks[0], endToks[0]}
		}
		if len(startToks) == len(endToks) {
			start, startMonth, okS := parseNthWeekday(startToks)
			end, endMonth, okE := parseNthWeekday(endToks)
			if okS && okE {
				kind := domain.DateExceptionNthWeekdayRange
				if startMonth == 0 {
					kind = domain.DateExceptionNthWeekdayRangeAnyMonth
				}
				return domain.DateException{
					Kind:         kind,
					Weekday:      start.weekday,
					Nth:          start.nth,
					Month:        startMonth,
					EndWeekday:   end.weekday,
					EndNth:       end.nth,
					EndMonth:     endMonth,
					SkipInterval: skipInterval,
					Ranges:       ranges,
					Raw:          raw,
				}, nil
			}
		}

		if len(startToks) == 2 && len(endToks) == 2 {
			if startToks[0] == "day" && endToks[0] == "day" {
				sDay, err := parseGenericDay(startToks[1])
				if err != nil {
					return domain.DateException{}, fmt.Errorf("invalid start day in %q: %w", key, err)
				}
				eDay, err := parseGenericDay(endToks[1])
				if err != nil {
					return domain.DateException{}, fmt.Errorf("invalid end day in %q: %w", key, err)
				}
				return domain.DateException{
					Kind:         domain.DateExceptionDayRange,
					Day:          sDay,
					EndDay:       eDay,
					SkipInterval: skipInterval,
					Ranges:       ranges,
					Raw:          raw,
				}, nil
			}
			sMon, okS := monthMap[startToks[0]]
			eMon, okE := monthMap[endToks[0]]
			if okS && okE {
				sDay, err := parseMonthDay(sMon, startToks[1])
				if err != nil {
					return domain.DateException{}, fmt.Errorf("invalid start month day in %q: %w", key, err)
				}
				eDay, err := parseMonthDay(eMon, endToks[1])
				if err != nil {
					return domain.DateException{}, fmt.Errorf("invalid end month day in %q: %w", key, err)
				}
				return domain.DateException{
					Kind:         domain.DateExceptionMonthDayRange,
					Month:        sMon,
					Day:          sDay,
					EndMonth:     eMon,
					EndDay:       eDay,
					SkipInterval: skipInterval,
					Ranges:       ranges,
					Raw:          raw,
				}, nil
			}
		}

		return domain.DateException{}, fmt.Errorf("unsupported timeperiod directive %q", key)
	}

	if len(fields) == 1 && looksLikeExactDate(fields[0]) {
		dt, err := time.Parse("2006-01-02", fields[0])
		if err != nil {
			return domain.DateException{}, fmt.Errorf("invalid exact date %q: %w", fields[0], err)
		}
		return domain.DateException{
			Kind:         domain.DateExceptionExactDate,
			Year:         dt.Year(),
			Month:        dt.Month(),
			Day:          dt.Day(),
			SkipInterval: skipInterval,
			Ranges:       ranges,
			Raw:          raw,
		}, nil
	}

	if len(fields) == 2 {
		if fields[0] == "day" {
			day, err := parseGenericDay(fields[1])
			if err != nil {
				return domain.DateException{}, fmt.Errorf("invalid day of month in %q: %w", key, err)
			}
			return domain.DateException{
				Kind:         domain.DateExceptionDayOfMonth,
				Day:          day,
				SkipInterval: skipInterval,
				Ranges:       ranges,
				Raw:          raw,
			}, nil
		}
		if mon, ok := monthMap[fields[0]]; ok {
			day, err := parseMonthDay(mon, fields[1])
			if err != nil {
				return domain.DateException{}, fmt.Errorf("invalid month day in %q: %w", key, err)
			}
			return domain.DateException{
				Kind:         domain.DateExceptionMonthDay,
				Month:        mon,
				Day:          day,
				SkipInterval: skipInterval,
				Ranges:       ranges,
				Raw:          raw,
			}, nil
		}
	}

	if day, month, ok := parseNthWeekday(fields); ok {
		kind := domain.DateExceptionNthWeekday
		if month == 0 {
			kind = domain.DateExceptionNthWeekdayAnyMonth
		}
		return domain.DateException{
			Kind:         kind,
			Weekday:      day.weekday,
			Nth:          day.nth,
			Month:        month,
			SkipInterval: skipInterval,
			Ranges:       ranges,
			Raw:          raw,
		}, nil
	}

	return domain.DateException{}, fmt.Errorf("unsupported timeperiod directive %q", key)
}

// nthWeekday is a day of a month such as its second Tuesday, or its last Friday when nth is -1.
type nthWeekday struct {
	weekday time.Weekday
	nth     int
}

// parseNthWeekday reads "<weekday> <nth>", then a month if there are three fields. The month is
// 0 when there is none.
func parseNthWeekday(fields []string) (day nthWeekday, month time.Month, ok bool) {
	if len(fields) != 2 && len(fields) != 3 {
		return day, 0, false
	}
	weekday, known := weekdayMap[fields[0]]
	nth, err := strconv.Atoi(fields[1])
	if !known || err != nil || nth == 0 || nth < -5 || nth > 5 {
		return day, 0, false
	}
	if len(fields) == 3 {
		if month, known = monthMap[fields[2]]; !known {
			return day, 0, false
		}
	}
	return nthWeekday{weekday, nth}, month, true
}

func looksLikeExactDate(s string) bool {
	return len(s) == 10 && s[4] == '-' && s[7] == '-'
}

func parseMonthDay(mon time.Month, tok string) (int, error) {
	day, err := strconv.Atoi(tok)
	if err != nil || day == 0 {
		return 0, fmt.Errorf("invalid day %q", tok)
	}
	maxD := maxDaysInMonth(mon)
	if day < -maxD || day > maxD {
		return 0, fmt.Errorf("day %d out of range for %s", day, mon)
	}
	return day, nil
}

func parseGenericDay(tok string) (int, error) {
	day, err := strconv.Atoi(tok)
	if err != nil || day == 0 || day < -31 || day > 31 {
		return 0, fmt.Errorf("invalid day %q", tok)
	}
	return day, nil
}

type civilDate struct {
	year  int
	month time.Month
	day   int
}

type excBucket struct {
	kind domain.DateExceptionKind
	excs []domain.DateException
}

type activeMinuteCache struct {
	unixMin int64
	loc     *time.Location
	active  bool
}

type nextValidCache struct {
	unixMin int64
	loc     *time.Location
	next    time.Time
	ok      bool
}

type compiledPeriod struct {
	tp             domain.TimePeriod
	weekdays       [7][]domain.TimeRange
	alwaysActive   bool
	missingExclude bool
	exactDateMap   map[civilDate][]domain.TimeRange
	excBuckets     []excBucket
	hasOtherExc    bool
	exclude        []*compiledPeriod
	lastActive     atomic.Pointer[activeMinuteCache]
	lastNext       atomic.Pointer[nextValidCache]
}

func floorDiv60(sec int64) int64 {
	if sec >= 0 {
		return sec / 60
	}
	return (sec - 59) / 60
}

func coversFullDay(ranges []domain.TimeRange) bool {
	if len(ranges) == 0 {
		return false
	}
	covered := 0
	for {
		progressed := false
		for _, r := range ranges {
			if r.StartMin <= covered && r.EndMin > covered {
				covered = r.EndMin
				progressed = true
				if covered >= 24*60 {
					return true
				}
			}
		}
		if !progressed {
			return false
		}
	}
}

// Evaluator evaluates compiled timeperiods with exclusion cycle protection.
type Evaluator struct {
	periods  map[string]domain.TimePeriod
	compiled map[string]*compiledPeriod
	// loc is the timezone the ranges are written in. When nil, they are read in the location of
	// the times given to the methods.
	loc *time.Location
}

// NewEvaluatorIn is NewEvaluator for ranges written in the timezone loc, whatever the location
// of the times given to the methods.
func NewEvaluatorIn(periods []domain.TimePeriod, loc *time.Location) *Evaluator {
	e := NewEvaluator(periods)
	e.loc = loc
	return e
}

// Has reports whether the timeperiod exists.
func (e *Evaluator) Has(periodName string) bool {
	if e == nil {
		return false
	}
	_, ok := e.compiled[periodName]
	return ok
}

// NewEvaluator builds an Evaluator from a slice of TimePeriods.
func NewEvaluator(periods []domain.TimePeriod) *Evaluator {
	m := make(map[string]domain.TimePeriod, len(periods))
	cm := make(map[string]*compiledPeriod, len(periods))
	for _, tp := range periods {
		m[tp.Name] = tp
		cp := &compiledPeriod{
			tp: tp,
		}
		allFull := len(tp.Exclude) == 0 && len(tp.Exceptions) == 0
		for wd := range 7 {
			ranges := tp.Weekdays[time.Weekday(wd)]
			cp.weekdays[wd] = ranges
			if allFull && !coversFullDay(ranges) {
				allFull = false
			}
		}
		cp.alwaysActive = allFull
		if len(tp.Exceptions) > 0 {
			for _, kind := range exceptionSpecificity {
				var bucket []domain.DateException
				for _, exc := range tp.Exceptions {
					if exc.Kind != kind {
						continue
					}
					if kind == domain.DateExceptionExactDate && exc.SkipInterval == 0 {
						if cp.exactDateMap == nil {
							cp.exactDateMap = make(map[civilDate][]domain.TimeRange)
						}
						key := civilDate{year: exc.Year, month: exc.Month, day: exc.Day}
						cp.exactDateMap[key] = append(cp.exactDateMap[key], exc.Ranges...)
						continue
					}
					bucket = append(bucket, exc)
				}
				if len(bucket) > 0 {
					cp.excBuckets = append(cp.excBuckets, excBucket{kind: kind, excs: bucket})
					cp.hasOtherExc = true
				}
			}
		}
		cm[tp.Name] = cp
	}
	for _, cp := range cm {
		if len(cp.tp.Exclude) > 0 {
			cp.exclude = make([]*compiledPeriod, 0, len(cp.tp.Exclude))
			for _, ex := range cp.tp.Exclude {
				sub, ok := cm[ex]
				if !ok {
					cp.missingExclude = true
					break
				}
				cp.exclude = append(cp.exclude, sub)
			}
		}
	}
	return &Evaluator{periods: m, compiled: cm}
}

// shouldStoreMinuteCache decides whether a cache miss at (unixMin, loc) should
// overwrite the single-entry live minute cache. Historical range queries (such as
// SLA Parts()) evaluate timestamps strictly older than the cached live minute and
// must not thrash or evict the live minute cache.
func shouldStoreMinuteCache(unixMin int64, loc *time.Location, prevMin int64, prevLoc *time.Location, hasPrev bool) bool {
	if !hasPrev {
		return true
	}
	if unixMin > prevMin {
		return true
	}
	if unixMin == prevMin {
		return prevLoc != loc
	}
	// If a speculative far-future query populated prevMin, allow a current live query to reclaim it.
	nowMin := floorDiv60(time.Now().Unix())
	return prevMin > nowMin+2 && unixMin >= nowMin-2 && unixMin <= nowMin+2
}

// IsActive reports whether periodName covers timestamp t using a lock-free minute cache,
// zero-alloc stack cycle guard for shallow lookups, and lazy per-call memoization for
// nested/diamond exclusion DAGs.
func (e *Evaluator) IsActive(periodName string, t time.Time) bool {
	if periodName == "" || e == nil {
		return true
	}
	if e.loc != nil {
		t = t.In(e.loc)
	}
	cp, ok := e.compiled[periodName]
	if !ok {
		return true
	}
	if cp.alwaysActive {
		return true
	}
	if cp.missingExclude {
		return false
	}
	unixMin := floorDiv60(t.Unix())
	loc := t.Location()
	prev := cp.lastActive.Load()
	if prev != nil && prev.unixMin == unixMin && prev.loc == loc {
		return prev.active
	}
	var stackBuf [8]string
	var memo map[string]bool
	var hitCycle bool
	res := e.isActiveCompiled(cp, t, stackBuf[:0], &memo, &hitCycle)
	if !hitCycle {
		var prevMin int64
		var prevLoc *time.Location
		if prev != nil {
			prevMin, prevLoc = prev.unixMin, prev.loc
		}
		if shouldStoreMinuteCache(unixMin, loc, prevMin, prevLoc, prev != nil) {
			cp.lastActive.Store(&activeMinuteCache{unixMin: unixMin, loc: loc, active: res})
		}
	}
	return res
}

func (e *Evaluator) isActive(periodName string, t time.Time, visited []string, memo *map[string]bool, hitCycle *bool) bool {
	cp, ok := e.compiled[periodName]
	if !ok {
		return true
	}
	return e.isActiveCompiled(cp, t, visited, memo, hitCycle)
}

func (e *Evaluator) isActiveCompiled(cp *compiledPeriod, t time.Time, visited []string, memo *map[string]bool, hitCycle *bool) bool {
	if cp.alwaysActive {
		return true
	}
	periodName := cp.tp.Name
	if slices.Contains(visited, periodName) {
		*hitCycle = true
		return false
	}
	if cp.missingExclude {
		return false
	}
	if memo != nil && *memo != nil {
		if res, ok := (*memo)[periodName]; ok {
			return res
		}
	}
	visited = append(visited, periodName)

	// Lazily allocate memo map only for nested exclusions to keep flat checks zero-alloc.
	if memo != nil && *memo == nil && len(cp.exclude) > 0 && len(visited) >= 2 {
		*memo = make(map[string]bool, len(e.compiled))
	}

	subCycle := false
	// Excluded timeperiods take precedence.
	for _, ex := range cp.exclude {
		if e.isActiveCompiled(ex, t, visited, memo, &subCycle) {
			if !subCycle && memo != nil && *memo != nil {
				(*memo)[periodName] = false
			}
			if subCycle {
				*hitCycle = true
			}
			return false
		}
	}

	h, m, _ := t.Clock()
	minOfDay := h*60 + m
	ranges := dayRangesForCompiled(cp, t)
	res := inRanges(minOfDay, ranges)
	if !subCycle && memo != nil && *memo != nil {
		(*memo)[periodName] = res
	}
	if subCycle {
		*hitCycle = true
	}
	return res
}

// exceptionSpecificity orders the exceptions: the first kind with a match decides.
var exceptionSpecificity = [...]domain.DateExceptionKind{
	domain.DateExceptionExactDate,
	domain.DateExceptionDateRange,
	domain.DateExceptionMonthDay,
	domain.DateExceptionMonthDayRange,
	domain.DateExceptionNthWeekday,
	domain.DateExceptionNthWeekdayRange,
	domain.DateExceptionNthWeekdayAnyMonth,
	domain.DateExceptionNthWeekdayRangeAnyMonth,
	domain.DateExceptionDayOfMonth,
	domain.DateExceptionDayRange,
}

func dayRangesForCompiled(cp *compiledPeriod, t time.Time) []domain.TimeRange {
	if cp.exactDateMap != nil {
		y, mon, d := t.Date()
		if ranges, ok := cp.exactDateMap[civilDate{year: y, month: mon, day: d}]; ok {
			return ranges
		}
	}
	if cp.hasOtherExc {
		for i := range cp.excBuckets {
			b := &cp.excBuckets[i]
			var matched []domain.TimeRange
			found := false
			for _, exc := range b.excs {
				if !matchesException(exc, t) {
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
	return cp.weekdays[t.Weekday()]
}

func dayRangesFor(tp domain.TimePeriod, t time.Time) []domain.TimeRange {
	if len(tp.Exceptions) > 0 {
		for _, kind := range exceptionSpecificity {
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
	if e != nil && e.loc != nil {
		after = after.In(e.loc)
	}
	t := after.Truncate(time.Minute)
	if t.Before(after) {
		t = t.Add(time.Minute)
	}
	if periodName == "" || e == nil {
		return t, true
	}
	cp, ok := e.compiled[periodName]
	if !ok {
		return t, true
	}
	if cp.alwaysActive {
		return t, true
	}
	if cp.missingExclude {
		return time.Time{}, false
	}
	unixMin := floorDiv60(t.Unix())
	loc := t.Location()
	prev := cp.lastNext.Load()
	if prev != nil && prev.unixMin == unixMin && prev.loc == loc {
		return prev.next, prev.ok
	}
	storeNext := func(next time.Time, found bool) {
		var prevMin int64
		var prevLoc *time.Location
		if prev != nil {
			prevMin, prevLoc = prev.unixMin, prev.loc
		}
		if shouldStoreMinuteCache(unixMin, loc, prevMin, prevLoc, prev != nil) {
			cp.lastNext.Store(&nextValidCache{unixMin: unixMin, loc: loc, next: next, ok: found})
		}
	}
	{
		var stackBuf [8]string
		var memo map[string]bool
		var hitCycle bool
		if e.isActiveCompiled(cp, t, stackBuf[:0], &memo, &hitCycle) {
			storeNext(t, true)
			return t, true
		}
	}
	limit := t.Add(366 * 24 * time.Hour)
	cur := t.Add(time.Minute)
	for cur.Before(limit) {
		ranges := dayRangesForCompiled(cp, cur)
		h, m, _ := cur.Clock()
		minOfDay := h*60 + m

		// Find the earliest minute >= minOfDay covered by today's ranges.
		bestStart := 24 * 60
		for _, r := range ranges {
			if r.EndMin <= minOfDay {
				continue
			}
			cand := max(r.StartMin, minOfDay)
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
			// Construct wall-clock target time directly to preserve DST semantics.
			cand := time.Date(cur.Year(), cur.Month(), cur.Day(), bestStart/60, bestStart%60, 0, 0, cur.Location())
			if !cand.After(cur) {
				cand = cur.Add(time.Minute)
			}
			cur = cand
			if !cur.Before(limit) {
				break
			}
		}

		var stackBuf [8]string
		var activeMemo map[string]bool
		var hitCycle bool
		if e.isActiveCompiled(cp, cur, stackBuf[:0], &activeMemo, &hitCycle) {
			storeNext(cur, true)
			return cur, true
		}

		// cur is within a range of tp but blocked by an excluded period; jump past the exclusion directly.
		var endMemo map[string]time.Time
		activeMemo = nil
		hitCycle = false
		next, permanent := e.nextAfterExclusion(cp, cur, stackBuf[:0], &activeMemo, &endMemo, &hitCycle)
		if permanent {
			storeNext(time.Time{}, false)
			return time.Time{}, false
		}
		if !next.After(cur) {
			next = cur.Add(time.Minute)
		}
		cur = next
	}
	storeNext(time.Time{}, false)
	return time.Time{}, false
}

// ResolveTimezone resolves a Nagios use_timezone string into a *time.Location.
// Empty string defaults to time.UTC; "local" resolves to time.Local.
func ResolveTimezone(tz string) (*time.Location, error) {
	s := strings.TrimPrefix(strings.TrimSpace(tz), ":") // as the TZ variable may start
	if s == "" {
		return time.UTC, nil
	}
	if strings.EqualFold(s, "local") {
		return time.Local, nil
	}
	return time.LoadLocation(s)
}

// IsActiveInLocation evaluates periodName at timestamp t converted into loc
// (when loc is non-nil). Keeps IsActive(periodName, t) unchanged.
func (e *Evaluator) IsActiveInLocation(periodName string, t time.Time, loc *time.Location) bool {
	if loc != nil {
		t = t.In(loc)
	}
	return e.IsActive(periodName, t)
}

// NextValidTimeInLocation returns the earliest minute >= after where periodName
// is active in loc (bounded to 366 days ahead). Keeps NextValidTime(periodName, after)
// unchanged for backwards compatibility with existing callers.
func (e *Evaluator) NextValidTimeInLocation(periodName string, after time.Time, loc *time.Location) (time.Time, bool) {
	if loc != nil {
		after = after.In(loc)
	}
	return e.NextValidTime(periodName, after)
}

// nextAfterExclusion computes the earliest time > cur when an active exclusion
// blocking cp could end, avoiding 1-minute stepping over long excluded intervals.
// Returns permanent=true when a missing excluded period permanently blocks cp.
func (e *Evaluator) nextAfterExclusion(
	cp *compiledPeriod,
	cur time.Time,
	visited []string,
	activeMemo *map[string]bool,
	endMemo *map[string]time.Time,
	hitCycle *bool,
) (time.Time, bool) {
	if cp.missingExclude {
		return time.Time{}, true
	}
	visited = append(visited, cp.tp.Name)
	var jump time.Time
	for _, exCP := range cp.exclude {
		if !e.isActiveCompiled(exCP, cur, visited, activeMemo, hitCycle) {
			continue
		}
		end := e.activeBlockEndMemo(exCP, cur, visited, activeMemo, endMemo, hitCycle)
		if end.After(cur) && (jump.IsZero() || end.After(jump)) {
			jump = end
		}
	}
	if jump.IsZero() {
		return cur.Add(time.Minute), false
	}
	return jump, false
}

// ActiveUntil returns when a period that is active at t ends, t+limit if it is not before.
func (e *Evaluator) ActiveUntil(periodName string, t time.Time, limit time.Duration) time.Time {
	last := t.Add(limit)
	if e == nil {
		return last
	}
	cp, ok := e.compiled[periodName]
	if !ok {
		return last
	}
	if cp.alwaysActive {
		return last
	}
	cur := t
	if e.loc != nil {
		cur = cur.In(e.loc)
	}
	cur = cur.Truncate(time.Minute)
	var stackBuf [8]string
	for cur.Before(last) {
		var memo map[string]bool
		var hitCycle bool
		if !e.isActiveCompiled(cp, cur, stackBuf[:0], &memo, &hitCycle) {
			break
		}
		cur = e.activeBlockEnd(cp, cur, nil)
	}
	if cur.After(last) {
		return last
	}
	return cur.In(t.Location())
}

// activeBlockEnd returns the earliest time > cur where cp (known active at cur)
// might become inactive due to its own range ending or a sub-exclusion starting.
func (e *Evaluator) activeBlockEnd(cp *compiledPeriod, cur time.Time, visited []string) time.Time {
	var activeMemo map[string]bool
	var endMemo map[string]time.Time
	var hitCycle bool
	return e.activeBlockEndMemo(cp, cur, visited, &activeMemo, &endMemo, &hitCycle)
}

func (e *Evaluator) activeBlockEndMemo(
	cp *compiledPeriod,
	cur time.Time,
	visited []string,
	activeMemo *map[string]bool,
	endMemo *map[string]time.Time,
	hitCycle *bool,
) time.Time {
	periodName := cp.tp.Name
	if endMemo != nil && *endMemo != nil {
		if cached, ok := (*endMemo)[periodName]; ok {
			return cached
		}
	}
	minOfDay := cur.Hour()*60 + cur.Minute()
	ranges := dayRangesForCompiled(cp, cur)
	endMin := -1
	for _, r := range ranges {
		if minOfDay >= r.StartMin && minOfDay < r.EndMin {
			if r.EndMin > endMin {
				endMin = r.EndMin
			}
		}
	}
	if endMin < 0 {
		return cur.Add(time.Minute)
	}
	var end time.Time
	if endMin >= 24*60 {
		end = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, cur.Location())
	} else {
		end = time.Date(cur.Year(), cur.Month(), cur.Day(), endMin/60, endMin%60, 0, 0, cur.Location())
	}
	if !end.After(cur) {
		end = cur.Add(time.Minute)
	}

	// Clamp to the earliest time any sub-exclusion could become active today:
	// either the next start of an out-of-range sub-exclusion, or (for an
	// in-range sub-exclusion currently suppressed by deeper exclusions) the
	// earliest time its own active blocker ends.
	visited = append(visited, periodName)
	if endMemo != nil && *endMemo == nil && len(cp.exclude) > 0 {
		*endMemo = make(map[string]time.Time, len(e.compiled))
	}
	subCycle := false
	for _, subCP := range cp.exclude {
		if slices.Contains(visited, subCP.tp.Name) {
			subCycle = true
			continue
		}
		subRanges := dayRangesForCompiled(subCP, cur)
		if inRanges(minOfDay, subRanges) {
			cand, permanent := e.nextAfterExclusion(subCP, cur, visited, activeMemo, endMemo, &subCycle)
			if !permanent && cand.After(cur) && cand.Before(end) {
				end = cand
			}
			continue
		}
		for _, r := range subRanges {
			if r.StartMin > minOfDay {
				cand := time.Date(cur.Year(), cur.Month(), cur.Day(), r.StartMin/60, r.StartMin%60, 0, 0, cur.Location())
				if cand.After(cur) && cand.Before(end) {
					end = cand
				}
			}
		}
	}
	if !subCycle && endMemo != nil && *endMemo != nil {
		(*endMemo)[periodName] = end
	}
	if subCycle {
		*hitCycle = true
	}
	return end
}

func maxDaysInMonth(m time.Month) int {
	switch m {
	case time.February:
		return 29
	case time.April, time.June, time.September, time.November:
		return 30
	default:
		return 31
	}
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
	case domain.DateExceptionExactDate:
		if exc.SkipInterval > 0 {
			start := dateUTC(exc.Year, exc.Month, exc.Day)
			cur := dateUTC(t.Year(), t.Month(), t.Day())
			delta := daysBetweenUTC(start, cur)
			return delta >= 0 && delta%exc.SkipInterval == 0
		}
		return t.Year() == exc.Year && t.Month() == exc.Month && t.Day() == exc.Day

	case domain.DateExceptionDateRange:
		start := dateUTC(exc.Year, exc.Month, exc.Day)
		end := dateUTC(exc.EndYear, exc.EndMonth, exc.EndDay)
		cur := dateUTC(t.Year(), t.Month(), t.Day())
		if cur.Before(start) || cur.After(end) {
			return false
		}
		if exc.SkipInterval > 0 {
			return daysBetweenUTC(start, cur)%exc.SkipInterval == 0
		}
		return true

	case domain.DateExceptionMonthDay:
		if t.Month() != exc.Month {
			return false
		}
		d, ok := resolveMonthDay(t.Year(), exc.Month, exc.Day)
		if !ok {
			return false
		}
		if exc.SkipInterval > 0 {
			return t.Day() >= d && (t.Day()-d)%exc.SkipInterval == 0
		}
		return t.Day() == d

	case domain.DateExceptionMonthDayRange:
		return inYearlyRange(t, exc.SkipInterval, func(year int) (int, bool) {
			return resolveMonthDay(year, exc.Month, exc.Day)
		}, func(year int) (int, bool) {
			return monthDayOrLast(year, exc.EndMonth, exc.EndDay)
		}, exc.Month, exc.EndMonth)

	case domain.DateExceptionDayOfMonth:
		d, ok := resolveMonthDay(t.Year(), t.Month(), exc.Day)
		if !ok {
			return false
		}
		if exc.SkipInterval > 0 {
			return t.Day() >= d && (t.Day()-d)%exc.SkipInterval == 0
		}
		return t.Day() == d

	case domain.DateExceptionDayRange:
		return inMonthlyRange(t, exc.SkipInterval, func(year int, month time.Month) (int, bool) {
			return resolveMonthDay(year, month, exc.Day)
		}, func(year int, month time.Month) (int, bool) {
			return monthDayOrLast(year, month, exc.EndDay)
		})

	case domain.DateExceptionNthWeekdayRange:
		return inYearlyRange(t, exc.SkipInterval, func(year int) (int, bool) {
			return resolveNthWeekdayDay(year, exc.Month, exc.Weekday, exc.Nth)
		}, func(year int) (int, bool) {
			return nthWeekdayOrLast(year, exc.EndMonth, exc.EndWeekday, exc.EndNth)
		}, exc.Month, exc.EndMonth)

	case domain.DateExceptionNthWeekdayRangeAnyMonth:
		return inMonthlyRange(t, exc.SkipInterval, func(year int, month time.Month) (int, bool) {
			return resolveNthWeekdayDay(year, month, exc.Weekday, exc.Nth)
		}, func(year int, month time.Month) (int, bool) {
			return nthWeekdayOrLast(year, month, exc.EndWeekday, exc.EndNth)
		})

	case domain.DateExceptionNthWeekday:
		if t.Month() != exc.Month {
			return false
		}
		if exc.SkipInterval > 0 {
			anchor, ok := resolveNthWeekdayDay(t.Year(), t.Month(), exc.Weekday, exc.Nth)
			if !ok {
				return false
			}
			return t.Day() >= anchor && (t.Day()-anchor)%exc.SkipInterval == 0
		}
		if t.Weekday() != exc.Weekday {
			return false
		}
		return matchesNthWeekday(t, exc.Nth)

	case domain.DateExceptionNthWeekdayAnyMonth:
		if exc.SkipInterval > 0 {
			anchor, ok := resolveNthWeekdayDay(t.Year(), t.Month(), exc.Weekday, exc.Nth)
			if !ok {
				return false
			}
			return t.Day() >= anchor && (t.Day()-anchor)%exc.SkipInterval == 0
		}
		if t.Weekday() != exc.Weekday {
			return false
		}
		return matchesNthWeekday(t, exc.Nth)

	default:
		return false
	}
}

// inYearlyRange reports whether t is in a range that comes back every year, from a day of one
// month to a day of another. start and end resolve those days for a year.
func inYearlyRange(t time.Time, skip int, start, end func(year int) (int, bool), startMonth, endMonth time.Month) bool {
	today := dateUTC(t.Year(), t.Month(), t.Day())
	for _, year := range [2]int{t.Year(), t.Year() - 1} {
		day, ok := start(year)
		if !ok {
			continue
		}
		first := dateUTC(year, startMonth, day)
		day, ok = end(year)
		last := dateUTC(year, endMonth, day)
		if ok && last.Before(first) {
			day, ok = end(year + 1)
			last = dateUTC(year+1, endMonth, day)
		}
		if ok && !today.Before(first) && !today.After(last) {
			return skip <= 1 || daysBetweenUTC(first, today)%skip == 0
		}
	}
	return false
}

// inMonthlyRange reports whether t is in a range that comes back every month. A range that ends
// before it starts continues into the next month. Checks both the current month and the previous
// month as candidate start months so short months (e.g. Feb with "day 31 - day 5") wrap accurately.
func inMonthlyRange(t time.Time, skip int, start, end func(year int, month time.Month) (int, bool)) bool {
	year, month, day := t.Date()
	today := dateUTC(year, month, day)
	prev := dateUTC(year, month, 0) // last day of previous month
	candidates := [2]struct {
		y int
		m time.Month
	}{
		{year, month},
		{prev.Year(), prev.Month()},
	}
	for _, c := range candidates {
		sDay, ok := start(c.y, c.m)
		if !ok {
			continue
		}
		first := dateUTC(c.y, c.m, sDay)
		eDay, okE := end(c.y, c.m)
		if !okE {
			continue
		}
		last := dateUTC(c.y, c.m, eDay)
		if last.Before(first) {
			next := dateUTC(c.y, c.m+1, 1)
			eDay, okE = end(next.Year(), next.Month())
			if !okE {
				continue
			}
			last = dateUTC(next.Year(), next.Month(), eDay)
		}
		if !today.Before(first) && !today.After(last) {
			return skip <= 1 || daysBetweenUTC(first, today)%skip == 0
		}
	}
	return false
}

func dateUTC(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func daysFromCivil(y int, m time.Month, d int) int64 {
	yr := int64(y)
	mo := int64(m)
	if mo <= 2 {
		yr--
	}
	era := yr / 400
	if yr < 0 {
		era = (yr - 399) / 400
	}
	yoe := yr - era*400
	mAdj := mo - 3
	if mo <= 2 {
		mAdj = mo + 9
	}
	doy := (153*mAdj+2)/5 + int64(d) - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

func daysBetweenUTC(start, end time.Time) int {
	return int(daysFromCivil(end.Year(), end.Month(), end.Day()) - daysFromCivil(start.Year(), start.Month(), start.Day()))
}

func lastDayOfMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func resolveMonthDay(year int, month time.Month, day int) (int, bool) {
	last := lastDayOfMonth(year, month)
	if day > 0 {
		if day > last {
			return 0, false
		}
		return day, true
	}
	if day < 0 {
		resolved := last + 1 + day
		if resolved < 1 {
			return 0, false
		}
		return resolved, true
	}
	return 0, false
}

// monthDayOrLast is resolveMonthDay for the end of a range: the last day of a month that is too
// short.
func monthDayOrLast(year int, month time.Month, day int) (int, bool) {
	if last := lastDayOfMonth(year, month); day > last {
		return last, true
	}
	return resolveMonthDay(year, month, day)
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

func resolveNthWeekdayDay(year int, month time.Month, wd time.Weekday, nth int) (int, bool) {
	lastDay := lastDayOfMonth(year, month)
	if nth > 0 {
		firstWD := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC).Weekday()
		offset := (int(wd) - int(firstWD) + 7) % 7
		day := 1 + offset + (nth-1)*7
		if day > lastDay {
			return 0, false
		}
		return day, true
	}
	if nth < 0 {
		lastWD := time.Date(year, month, lastDay, 0, 0, 0, 0, time.UTC).Weekday()
		offset := (int(lastWD) - int(wd) + 7) % 7
		day := lastDay - offset + (nth+1)*7
		if day < 1 {
			return 0, false
		}
		return day, true
	}
	return 0, false
}

// nthWeekdayOrLast is resolveNthWeekdayDay for the end of a range: the last day of a month
// without that many weekdays.
func nthWeekdayOrLast(year int, month time.Month, wd time.Weekday, nth int) (int, bool) {
	day, ok := resolveNthWeekdayDay(year, month, wd, nth)
	if !ok && nth > 0 {
		return lastDayOfMonth(year, month), true
	}
	return day, ok
}
