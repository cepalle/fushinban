// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// DailyRollup aliases domain.SLADailyRollup so SLA, store, broker, and API layers
// share a single canonical struct without conversion boilerplate.
type DailyRollup = domain.SLADailyRollup

// SLAServiceDescription returns the synthetic passive service name used to emit
// SLA breach/warning alerts through the Scheduler's normal notification pipeline.
func SLAServiceDescription(serviceDesc string) string {
	serviceDesc = strings.TrimSpace(serviceDesc)
	if serviceDesc == "" {
		return "SLA"
	}
	return "SLA: " + serviceDesc
}

// ValidateWindow checks whether raw is empty or a valid rolling duration
// (e.g. "24h", "7d", "30d", "90d", "365d") or calendar period
// ("day", "week", "month", "quarter", "year").
func ValidateWindow(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	_, err := ResolveWindow(raw, time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC))
	return err
}

// ResolveWindow turns an fushinban_sla_window specification into a [From, To] Period ending at now.
// Empty defaults to a rolling 30-day window.
func ResolveWindow(raw string, now time.Time) (Period, error) {
	now = now.UTC()
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return Period{From: now.Add(-30 * 24 * time.Hour), To: now}, nil
	}
	switch s {
	case "day", "today":
		y, m, d := now.Date()
		return Period{From: time.Date(y, m, d, 0, 0, 0, 0, time.UTC), To: now}, nil
	case "week":
		y, m, d := now.Date()
		offset := (int(now.Weekday()) + 6) % 7 // Monday = 0
		return Period{From: time.Date(y, m, d-offset, 0, 0, 0, 0, time.UTC), To: now}, nil
	case "month":
		y, m, _ := now.Date()
		return Period{From: time.Date(y, m, 1, 0, 0, 0, 0, time.UTC), To: now}, nil
	case "quarter":
		y, m, _ := now.Date()
		qStart := time.Month(((int(m)-1)/3)*3 + 1)
		return Period{From: time.Date(y, qStart, 1, 0, 0, 0, 0, time.UTC), To: now}, nil
	case "year":
		return Period{From: time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, time.UTC), To: now}, nil
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n < 1 || n > 366 {
			return Period{}, fmt.Errorf("invalid fushinban_sla_window %q: days must be between 1d and 366d", raw)
		}
		return Period{From: now.Add(-time.Duration(n) * 24 * time.Hour), To: now}, nil
	}
	if strings.HasSuffix(s, "h") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "h"))
		if err != nil || n < 1 || n > 366*24 {
			return Period{}, fmt.Errorf("invalid fushinban_sla_window %q: hours must be between 1h and 8784h", raw)
		}
		return Period{From: now.Add(-time.Duration(n) * time.Hour), To: now}, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d >= time.Minute && d <= 366*24*time.Hour {
		return Period{From: now.Add(-d), To: now}, nil
	}
	return Period{}, fmt.Errorf("invalid fushinban_sla_window %q: use rolling (e.g. 24h, 7d, 30d, 365d) or calendar (day, week, month, quarter, year)", raw)
}

// RollupFromAvailability converts a single UTC day's Availability into a DailyRollup.
func RollupFromAvailability(day time.Time, timePeriod string, a Availability) DailyRollup {
	okState := stateNames(a.ObjectType)[0]
	known := max(0, a.TotalSeconds-a.IndeterminateSecs)
	avail := min(known, a.StateSeconds[okState]+a.ScheduledDowntimeSecs)
	unplanned := max(0, known-avail)
	return DailyRollup{
		Day:                      day.UTC().Truncate(24 * time.Hour),
		ObjectType:               a.ObjectType,
		HostName:                 a.HostName,
		ServiceDesc:              a.ServiceDesc,
		TimePeriod:               timePeriod,
		TotalSeconds:             round(a.TotalSeconds),
		AvailableSeconds:         round(avail),
		UnplannedDowntimeSeconds: round(unplanned),
		ScheduledDowntimeSeconds: round(a.ScheduledDowntimeSecs),
		IndeterminateSeconds:     round(a.IndeterminateSecs),
		Transitions:              a.Transitions,
	}
}

// MergeRollupsAndLive combines persisted historical DailyRollups with live availability
// for the trailing partial period into a single Availability summary.
func MergeRollupsAndLive(o Object, rollups []DailyRollup, live *Availability) Availability {
	okState := stateNames(o.Type)[0]
	failState := "CRITICAL"
	if o.Type == domain.ObjectHost {
		failState = "DOWN"
	}
	var total, avail, unplanned, planned, indet float64
	var transitions int
	for _, r := range rollups {
		total += r.TotalSeconds
		avail += r.AvailableSeconds
		unplanned += r.UnplannedDowntimeSeconds
		planned += r.ScheduledDowntimeSeconds
		indet += r.IndeterminateSeconds
		transitions += r.Transitions
	}
	if live != nil {
		known := max(0, live.TotalSeconds-live.IndeterminateSecs)
		liveAvail := min(known, live.StateSeconds[okState]+live.ScheduledDowntimeSecs)
		total += live.TotalSeconds
		avail += liveAvail
		unplanned += max(0, known-liveAvail)
		planned += live.ScheduledDowntimeSecs
		indet += live.IndeterminateSecs
		transitions += live.Transitions
	}
	known := max(0, total-indet)
	okNonDowntime := max(0, avail-planned)
	return Availability{
		ObjectType:            o.Type,
		HostName:              o.HostName,
		ServiceDesc:           o.ServiceDesc,
		TotalSeconds:          round(total),
		StateSeconds:          map[string]float64{okState: round(okNonDowntime), failState: round(unplanned)},
		StatePercent:          map[string]float64{okState: percent(okNonDowntime, total), failState: percent(unplanned, total)},
		ScheduledDowntimeSecs: round(planned),
		ScheduledDowntimePct:  percent(planned, total),
		IndeterminateSecs:     round(indet),
		IndeterminatePct:      percent(indet, total),
		AvailabilityPct:       percent(avail, known),
		Transitions:           transitions,
	}
}
