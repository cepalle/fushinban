// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"cmp"
	"slices"
	"time"
)

const fullDay = 24 * time.Hour

// WindowPlan partitions a target SLA window [win.From, win.To) into persisted
// daily rollups plus disjoint raw-history segments (leading partial/uncovered
// prefix, interior missing-day gaps, and trailing live segment) and, when
// includeBackfill is true, the completed UTC days that still lack persisted
// daily rollups.
type WindowPlan struct {
	// RollupQueryFrom and RollupQueryTo are the inclusive UTC day bounds for
	// querying stored daily rollups before calling PlanWindowRollups.
	RollupQueryFrom time.Time
	RollupQueryTo   time.Time

	// WindowFullStart and WindowFullEnd bound the half-open UTC full-day range
	// [WindowFullStart, WindowFullEnd) completely contained in win and strictly
	// before today (UTC midnight of now).
	WindowFullStart time.Time
	WindowFullEnd   time.Time

	// MissingRollupDays lists completed UTC days (00:00:00 UTC) lacking a stored
	// rollup that should be computed and persisted when includeBackfill is true.
	// Sorted chronologically; nil when includeBackfill is false.
	MissingRollupDays []time.Time

	// LeadSegment is the uncovered prefix of win before the first covered or
	// backfilled rollup day (nil if empty or subsumed by LiveSegment).
	LeadSegment *Period

	// CoveredRollups are matching stored rollups inside [WindowFullStart, WindowFullEnd),
	// deduplicated by UTC day and sorted chronologically.
	CoveredRollups []DailyRollup

	// GapSegments lists interior uncovered periods between covered rollups
	// (coalesced across contiguous missing days) when includeBackfill is false.
	// Sorted chronologically; nil when includeBackfill is true because interior
	// missing days are backfilled via MissingRollupDays instead.
	GapSegments []Period

	// LiveSegment is the uncovered trailing segment of win (such as today's
	// partial day, trailing unrolled days, or the entire window when no stored
	// rollups cover any full day and includeBackfill is false).
	LiveSegment *Period
}

// RollupQueryRange returns the inclusive UTC day bounds [from, to] to fetch from
// the rollup store for win at now. ok is false when no rollup lookup is needed.
func RollupQueryRange(win Period, now time.Time, includeBackfill bool) (from, to time.Time, ok bool) {
	today := now.UTC().Truncate(fullDay)
	yesterday := today.Add(-fullDay)
	winFrom := win.From.UTC()
	winTo := win.To.UTC()

	firstFullDay := winFrom.Truncate(fullDay)
	if firstFullDay.Before(winFrom) {
		firstFullDay = firstFullDay.Add(fullDay)
	}
	endFullDay := winTo.Truncate(fullDay)
	if today.Before(endFullDay) {
		endFullDay = today
	}

	if includeBackfill {
		from = firstFullDay
		if yesterday.Before(from) {
			from = yesterday
		}
		return from, yesterday, true
	}

	if !firstFullDay.Before(endFullDay) {
		return time.Time{}, time.Time{}, false
	}
	return firstFullDay, endFullDay.Add(-fullDay), true
}

// PlanWindowRollups computes a deterministic, gap-safe execution plan for
// measuring obj over win at now given stored daily rollups.
//
// Stored rollups may arrive in any order, may include duplicates or unrelated
// objects/timeperiods, and may have interior missing-day gaps. The resulting
// plan never drops interior missing days and never double-counts any sub-range:
//   - With includeBackfill == false (API reporting): LeadSegment, CoveredRollups,
//     GapSegments, and LiveSegment form an exact disjoint partition of win.
//   - With includeBackfill == true (Broker evaluator): MissingRollupDays enumerates
//     completed days from min(earliest matching rollup, yesterday) through yesterday
//     that lack a rollup; LeadSegment, CoveredRollups + in-window backfilled
//     MissingRollupDays, and LiveSegment form an exact disjoint partition of win.
func PlanWindowRollups(
	win Period,
	now time.Time,
	stored []DailyRollup,
	obj Object,
	timePeriod string,
	includeBackfill bool,
) WindowPlan {
	winFrom := win.From.UTC()
	winTo := win.To.UTC()
	today := now.UTC().Truncate(fullDay)
	yesterday := today.Add(-fullDay)

	firstFullDay := winFrom.Truncate(fullDay)
	if firstFullDay.Before(winFrom) {
		firstFullDay = firstFullDay.Add(fullDay)
	}
	endFullDay := winTo.Truncate(fullDay)
	if today.Before(endFullDay) {
		endFullDay = today
	}

	queryFrom, queryTo, hasQuery := RollupQueryRange(win, now, includeBackfill)
	plan := WindowPlan{
		RollupQueryFrom: queryFrom,
		RollupQueryTo:   queryTo,
		WindowFullStart: firstFullDay,
		WindowFullEnd:   endFullDay,
	}

	if !winTo.After(winFrom) {
		return plan
	}

	// Filter stored rollups to matching object & timeperiod within the relevant day bounds,
	// deduplicating by UTC calendar day and sorting chronologically.
	byDay := make(map[int64]DailyRollup, len(stored))
	for _, r := range stored {
		if r.ObjectType != obj.Type || r.HostName != obj.HostName || r.ServiceDesc != obj.ServiceDesc || r.TimePeriod != timePeriod {
			continue
		}
		day := r.Day.UTC().Truncate(fullDay)
		if !hasQuery || day.Before(queryFrom) || day.After(queryTo) {
			continue
		}
		if !day.Before(today) {
			continue
		}
		r.Day = day
		byDay[day.Unix()] = r
	}

	if includeBackfill {
		firstRolled := yesterday
		for _, r := range byDay {
			if r.Day.Before(firstRolled) {
				firstRolled = r.Day
			}
		}

		for at := firstRolled; at.Before(today); at = at.Add(fullDay) {
			if _, ok := byDay[at.Unix()]; !ok {
				plan.MissingRollupDays = append(plan.MissingRollupDays, at)
			}
		}

		rolledFrom := firstRolled
		if firstFullDay.After(rolledFrom) {
			rolledFrom = firstFullDay
		}
		leadTo := rolledFrom
		if endFullDay.Before(leadTo) {
			leadTo = endFullDay
		}
		if winFrom.Before(leadTo) {
			seg := Period{From: winFrom, To: leadTo}
			plan.LeadSegment = &seg
		}

		for at := rolledFrom; at.Before(endFullDay); at = at.Add(fullDay) {
			if r, ok := byDay[at.Unix()]; ok {
				plan.CoveredRollups = append(plan.CoveredRollups, r)
			}
		}

		liveFrom := endFullDay
		if winFrom.After(liveFrom) {
			liveFrom = winFrom
		}
		if winTo.After(liveFrom) {
			seg := Period{From: liveFrom, To: winTo}
			plan.LiveSegment = &seg
		}
		return plan
	}

	// API / read-only mode (includeBackfill == false):
	// Collect stored rollups inside [firstFullDay, endFullDay), sorted chronologically.
	if firstFullDay.Before(endFullDay) && len(byDay) > 0 {
		covered := make([]DailyRollup, 0, len(byDay))
		for _, r := range byDay {
			if !r.Day.Before(firstFullDay) && r.Day.Before(endFullDay) {
				covered = append(covered, r)
			}
		}
		slices.SortFunc(covered, func(a, b DailyRollup) int {
			return a.Day.Compare(b.Day)
		})
		plan.CoveredRollups = covered
	}

	// No stored rollups cover any full day of win -> measure the whole window live.
	if len(plan.CoveredRollups) == 0 {
		seg := Period{From: winFrom, To: winTo}
		plan.LiveSegment = &seg
		return plan
	}

	firstCov := plan.CoveredRollups[0].Day
	if winFrom.Before(firstCov) {
		seg := Period{From: winFrom, To: firstCov}
		plan.LeadSegment = &seg
	}

	// Detect interior missing-day gaps between consecutive covered rollups,
	// coalescing contiguous missing days into single Period segments.
	for i := 0; i+1 < len(plan.CoveredRollups); i++ {
		expectedNext := plan.CoveredRollups[i].Day.Add(fullDay)
		actualNext := plan.CoveredRollups[i+1].Day
		if actualNext.After(expectedNext) {
			plan.GapSegments = append(plan.GapSegments, Period{
				From: expectedNext,
				To:   actualNext,
			})
		}
	}

	tailFrom := plan.CoveredRollups[len(plan.CoveredRollups)-1].Day.Add(fullDay)
	if tailFrom.Before(winFrom) {
		tailFrom = winFrom
	}
	if winTo.After(tailFrom) {
		seg := Period{From: tailFrom, To: winTo}
		plan.LiveSegment = &seg
	}
	return plan
}

// ExecuteRollupPlan evaluates a precomputed WindowPlan by invoking measureSegment on
// each missing backfill day, lead prefix, interior gap, and trailing live segment,
// returning the merged Availability plus any newly computed backfill daily rollups.
// If measureSegment returns (nil, nil) for any planned segment (meaning the object
// has no state or the segment was not measured), ExecuteRollupPlan stops early with
// (nil, backfilled, nil) so partial windows never produce skewed SLA percentages.
func ExecuteRollupPlan(
	obj Object,
	timePeriod string,
	plan WindowPlan,
	measureSegment func(Period) (*Availability, error),
) (*Availability, []DailyRollup, error) {
	var backfilled []DailyRollup
	days := make([]DailyRollup, 0, len(plan.MissingRollupDays)+len(plan.CoveredRollups)+len(plan.GapSegments)+1)

	for _, day := range plan.MissingRollupDays {
		a, err := measureSegment(Period{From: day, To: day.Add(fullDay)})
		if err != nil {
			return nil, backfilled, err
		}
		if a == nil {
			return nil, backfilled, nil
		}
		r := RollupFromAvailability(day, timePeriod, *a)
		backfilled = append(backfilled, r)
		if !day.Before(plan.WindowFullStart) && day.Before(plan.WindowFullEnd) {
			days = append(days, r)
		}
	}

	if plan.LeadSegment != nil {
		lead, err := measureSegment(*plan.LeadSegment)
		if err != nil {
			return nil, backfilled, err
		}
		if lead == nil {
			return nil, backfilled, nil
		}
		days = append(days, RollupFromAvailability(plan.LeadSegment.From, timePeriod, *lead))
	}

	days = append(days, plan.CoveredRollups...)

	for _, gap := range plan.GapSegments {
		g, err := measureSegment(gap)
		if err != nil {
			return nil, backfilled, err
		}
		if g == nil {
			return nil, backfilled, nil
		}
		days = append(days, RollupFromAvailability(gap.From, timePeriod, *g))
	}

	var live *Availability
	if plan.LiveSegment != nil {
		var err error
		live, err = measureSegment(*plan.LiveSegment)
		if err != nil {
			return nil, backfilled, err
		}
		if live == nil {
			return nil, backfilled, nil
		}
	}

	if len(days) == 0 && live == nil {
		return nil, backfilled, nil
	}
	merged := MergeRollupsAndLive(obj, days, live)
	return &merged, backfilled, nil
}

// MergeComplianceResults merges multiple per-target ComplianceResult slices into
// a single ComplianceResult spanning [from, to], recomputing summary totals and
// sorting items and alerts deterministically with breaches first, then warnings,
// then lowest margin, then object name.
func MergeComplianceResults(from, to time.Time, parts []ComplianceResult) ComplianceResult {
	var totalItems, totalAlerts int
	for _, p := range parts {
		totalItems += len(p.Items)
		totalAlerts += len(p.Alerts)
	}

	res := ComplianceResult{
		From:   from,
		To:     to,
		Items:  make([]Compliance, 0, totalItems),
		Alerts: make([]ComplianceAlert, 0, totalAlerts),
	}

	for _, p := range parts {
		res.Items = append(res.Items, p.Items...)
		res.Alerts = append(res.Alerts, p.Alerts...)
	}

	for _, item := range res.Items {
		res.Summary.Total++
		switch item.Status {
		case ComplianceMet:
			res.Summary.Met++
		case ComplianceWarning:
			res.Summary.Warning++
		case ComplianceBreached:
			res.Summary.Breached++
		}
	}

	statusRank := func(s ComplianceStatus) int {
		switch s {
		case ComplianceBreached:
			return 0
		case ComplianceWarning:
			return 1
		default:
			return 2
		}
	}
	severityRank := func(sev string) int {
		switch sev {
		case "critical":
			return 0
		case "warning":
			return 1
		default:
			return 2
		}
	}

	slices.SortFunc(res.Items, func(x, y Compliance) int {
		return cmp.Or(
			cmp.Compare(statusRank(x.Status), statusRank(y.Status)),
			cmp.Compare(x.MarginPct, y.MarginPct),
			cmp.Compare(x.HostName, y.HostName),
			cmp.Compare(x.ServiceDesc, y.ServiceDesc),
			cmp.Compare(x.ObjectType, y.ObjectType),
		)
	})
	slices.SortFunc(res.Alerts, func(x, y ComplianceAlert) int {
		return cmp.Or(
			cmp.Compare(severityRank(x.Severity), severityRank(y.Severity)),
			cmp.Compare(x.MarginPct, y.MarginPct),
			cmp.Compare(x.HostName, y.HostName),
			cmp.Compare(x.ServiceDesc, y.ServiceDesc),
			cmp.Compare(x.ObjectType, y.ObjectType),
		)
	})

	return res
}
