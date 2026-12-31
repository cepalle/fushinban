// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

func TestResolveWindow_RollingAndCalendar(t *testing.T) {
	now := time.Date(2027, 5, 20, 14, 30, 0, 0, time.UTC)

	p30, err := ResolveWindow("30d", now)
	if err != nil || p30.To != now || p30.To.Sub(p30.From) != 30*24*time.Hour {
		t.Fatalf("30d window: %+v err=%v", p30, err)
	}
	pm, err := ResolveWindow("month", now)
	if err != nil || pm.From != time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("month window: %+v err=%v", pm, err)
	}
	pq, err := ResolveWindow("quarter", now)
	if err != nil || pq.From != time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("quarter window: %+v err=%v", pq, err)
	}
	py, err := ResolveWindow("year", now)
	if err != nil || py.From != time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("year window: %+v err=%v", py, err)
	}
	if err := ValidateWindow("not-a-window"); err == nil {
		t.Fatal("expected error for invalid sla_window")
	}
}

func TestBusinessHoursSLAAndAnnualRollupMerge(t *testing.T) {
	// Business hours: Monday 09:00-17:00 UTC. An outage at 02:00-06:00 must NOT breach business-hours SLA.
	tp := domain.TimePeriod{
		Name: "workhours",
		Weekdays: map[time.Weekday][]domain.TimeRange{
			time.Monday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
		},
	}
	eval := timeperiod.NewEvaluator([]domain.TimePeriod{tp})
	day := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC) // Monday
	p := Period{From: day, To: day.Add(24 * time.Hour)}
	parts := Parts(eval, "workhours", p)
	if len(parts) != 1 {
		t.Fatalf("expected 1 workhours part on Monday, got %d", len(parts))
	}

	m := NewMeter(p, false)
	m.Within(parts)
	obj := Object{Type: domain.ObjectService, HostName: "erp-01", ServiceDesc: "HTTP"}
	start := day.Add(-time.Hour)
	m.Track(obj, "OK", &start, nil)
	m.Observe(&domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: "erp-01", ServiceDesc: "HTTP", State: "OK", StateType: domain.StateHard, OccurredAt: day})
	m.Observe(&domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: "erp-01", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateHard, OccurredAt: day.Add(2 * time.Hour)})
	m.Observe(&domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: "erp-01", ServiceDesc: "HTTP", State: "OK", StateType: domain.StateHard, OccurredAt: day.Add(6 * time.Hour)})

	rep := m.Report()
	if len(rep) != 1 || rep[0].AvailabilityPct != 100 {
		t.Fatalf("night outage outside workhours should yield 100%% business-hours SLA, got %+v", rep)
	}

	// Annual rollup merge: 300 days rolled up (1 day completely down -> 99.67%) + 1 live day OK.
	var rollups []DailyRollup
	for i := range 300 {
		d := day.AddDate(0, 0, -300+i)
		avail := 86400.0
		unplanned := 0.0
		if i == 10 {
			avail = 0
			unplanned = 86400
		}
		rollups = append(rollups, DailyRollup{
			Day: d, ObjectType: domain.ObjectService, HostName: "erp-01", ServiceDesc: "HTTP",
			TotalSeconds: 86400, AvailableSeconds: avail, UnplannedDowntimeSeconds: unplanned,
		})
	}
	live := Availability{
		ObjectType: domain.ObjectService, HostName: "erp-01", ServiceDesc: "HTTP",
		TotalSeconds: 86400, StateSeconds: map[string]float64{"OK": 86400}, AvailabilityPct: 100,
	}
	merged := MergeRollupsAndLive(obj, rollups, &live)
	if merged.AvailabilityPct < 99.6 || merged.AvailabilityPct > 99.7 {
		t.Fatalf("expected ~99.67%% merged annual availability, got %.2f%%", merged.AvailabilityPct)
	}
}
