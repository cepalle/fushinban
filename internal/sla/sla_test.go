// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

var (
	start  = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	period = Period{From: start, To: start.Add(10 * time.Hour)}
	http   = Object{Type: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP"}
)

func hour(h float64) time.Time { return start.Add(time.Duration(h * float64(time.Hour))) }

func ptr(t time.Time) *time.Time { return &t }

func change(o Object, at float64, state string, stateType domain.StateType) domain.StateHistoryEntry {
	return domain.StateHistoryEntry{
		ObjectType: o.Type, HostName: o.HostName, ServiceDesc: o.ServiceDesc,
		State: state, StateType: stateType, OccurredAt: hour(at),
	}
}

func hard(at float64, state string) domain.StateHistoryEntry {
	return change(http, at, state, domain.StateHard)
}

func soft(at float64, state string) domain.StateHistoryEntry {
	return change(http, at, state, domain.StateSoft)
}

func TestAvailability(t *testing.T) {
	for _, tc := range []struct {
		name      string
		soft      bool
		present   string
		since     *time.Time
		downtimes []domain.Downtime
		changes   []domain.StateHistoryEntry

		hours       map[string]float64
		downtime    float64
		unknown     float64
		available   float64
		transitions int
	}{
		{
			name:    "the state before the period lasts until the first change",
			changes: []domain.StateHistoryEntry{hard(-50, "CRITICAL"), hard(-2, "OK"), hard(4, "CRITICAL"), hard(5, "OK")},
			hours:   map[string]float64{"OK": 9, "CRITICAL": 1}, available: 90, transitions: 2,
		},
		{
			name:    "nothing is assumed about the time before the history starts",
			present: "OK", since: ptr(hour(6)),
			changes: []domain.StateHistoryEntry{hard(5, "WARNING"), hard(6, "OK")},
			hours:   map[string]float64{"OK": 4, "WARNING": 1}, unknown: 5, available: 80, transitions: 1,
		},
		{
			name:    "without history, the present state counts from the day it began",
			present: "CRITICAL", since: ptr(hour(8)),
			hours: map[string]float64{"CRITICAL": 2}, unknown: 8, available: 0,
		},
		{
			name:    "without history, the present state of an old check covers everything",
			present: "OK", since: ptr(hour(-500)),
			hours: map[string]float64{"OK": 10}, available: 100,
		},
		{
			name:    "a state reached after the period says nothing about it",
			present: "CRITICAL", since: ptr(hour(11)),
			unknown: 10,
		},
		{name: "never checked", present: "PENDING", since: ptr(hour(-1)), unknown: 10},
		{
			name:    "changes after the period are ignored",
			changes: []domain.StateHistoryEntry{hard(0, "OK"), hard(10, "CRITICAL"), hard(12, "OK")},
			hours:   map[string]float64{"OK": 10}, available: 100,
		},
		{
			name:    "soft states are left out",
			changes: []domain.StateHistoryEntry{hard(0, "OK"), soft(2, "CRITICAL"), soft(3, "OK"), soft(5, "CRITICAL"), hard(6, "CRITICAL")},
			hours:   map[string]float64{"OK": 6, "CRITICAL": 4}, available: 60, transitions: 1,
		},
		{
			name: "soft states are counted on demand", soft: true,
			changes: []domain.StateHistoryEntry{hard(0, "OK"), soft(2, "CRITICAL"), soft(3, "OK"), soft(5, "CRITICAL"), hard(6, "CRITICAL")},
			hours:   map[string]float64{"OK": 4, "CRITICAL": 6}, available: 40, transitions: 3,
		},
		{
			name:    "overlapping downtimes count once, and as available",
			changes: []domain.StateHistoryEntry{hard(0, "OK"), hard(2, "CRITICAL"), hard(8, "OK")},
			downtimes: []domain.Downtime{
				{Fixed: true, StartTime: hour(3), EndTime: hour(5)},
				{Fixed: true, StartTime: hour(4), EndTime: hour(6)},
				{Fixed: true, StartTime: hour(-3), EndTime: hour(1)},
				{Fixed: true, StartTime: hour(7), EndTime: hour(8), Cancelled: true},
			},
			hours: map[string]float64{"OK": 3, "CRITICAL": 3}, downtime: 4, available: 70, transitions: 2,
		},
		{
			name:    "a flexible downtime counts from the problem that started it",
			changes: []domain.StateHistoryEntry{hard(0, "OK"), hard(2, "CRITICAL"), hard(8, "OK")},
			downtimes: []domain.Downtime{
				{Duration: time.Hour, StartTime: hour(0), EndTime: hour(10), StartedAt: ptr(hour(2))},
				{Duration: 5 * time.Hour, StartTime: hour(0), EndTime: hour(10)}, // never started
			},
			hours: map[string]float64{"OK": 4, "CRITICAL": 5}, downtime: 1, available: 50, transitions: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMeter(period, tc.soft)
			m.Track(http, tc.present, tc.since, tc.downtimes)
			for i := range tc.changes {
				m.Observe(&tc.changes[i])
			}
			report := m.Report()
			if len(report) != 1 {
				t.Fatalf("got %d lines, want 1", len(report))
			}
			got := report[0]
			for state, seconds := range got.StateSeconds {
				if want := tc.hours[state] * 3600; seconds != want {
					t.Errorf("%s: got %v s, want %v", state, seconds, want)
				}
			}
			if got.ScheduledDowntimeSecs != tc.downtime*3600 || got.IndeterminateSecs != tc.unknown*3600 {
				t.Errorf("downtime %v s, unknown %v s; want %v h and %v h", got.ScheduledDowntimeSecs, got.IndeterminateSecs, tc.downtime, tc.unknown)
			}
			if got.AvailabilityPct != tc.available || got.Transitions != tc.transitions {
				t.Errorf("available %v%%, %d transitions; want %v%% and %d", got.AvailabilityPct, got.Transitions, tc.available, tc.transitions)
			}
		})
	}
}

func TestReportIsSortedAndLimitedToTrackedObjects(t *testing.T) {
	m := NewMeter(period, false)
	web, db := Object{Type: domain.ObjectHost, HostName: "web-1"}, Object{Type: domain.ObjectHost, HostName: "db-1"}
	for _, o := range []Object{http, web, db} {
		m.Track(o, "", nil, nil)
	}
	stray := change(Object{Type: domain.ObjectHost, HostName: "gone"}, 1, "DOWN", domain.StateHard)
	m.Observe(&stray)
	var got []Object
	for _, a := range m.Report() {
		got = append(got, Object{a.ObjectType, a.HostName, a.ServiceDesc})
	}
	if want := []Object{db, web, http}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestAlerts(t *testing.T) {
	a := NewAlerts()
	host := Object{Type: domain.ObjectHost, HostName: "db-1"}
	for _, e := range []domain.StateHistoryEntry{
		soft(1, "CRITICAL"), hard(2, "critical"), hard(3, "OK"), hard(4, "PENDING"),
		change(host, 5, "DOWN", domain.StateHard), change(host, 6, "UP", domain.StateHard),
	} {
		a.Observe(&e)
	}
	want := []AlertCount{
		{
			ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP",
			TotalAlerts: 2, HardAlerts: 1, SoftAlerts: 1, Counts: map[string]int{"CRITICAL": 2}, LastAlertAt: ptr(hour(2)),
		},
		{
			ObjectType: domain.ObjectHost, HostName: "db-1",
			TotalAlerts: 1, HardAlerts: 1, Counts: map[string]int{"DOWN": 1}, LastAlertAt: ptr(hour(5)),
		},
	}
	if got := a.Top(10); !reflect.DeepEqual(got, want) || a.Total() != 3 {
		t.Errorf("got %d alerts, %+v; want 3, %+v", a.Total(), got, want)
	}
	if got := a.Top(1); len(got) != 1 {
		t.Errorf("the limit is not applied: %+v", got)
	}
}

func TestHistogram(t *testing.T) {
	h, err := NewHistogram(Period{From: hour(0.5), To: hour(3)}, time.Hour, "15h")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []domain.StateHistoryEntry{hard(0.6, "CRITICAL"), soft(0.9, "CRITICAL"), hard(1, "OK"), hard(3, "WARNING"), hard(9, "OK"), hard(-1, "OK")} {
		h.Observe(&e)
	}
	var labels []string
	var totals []int
	for _, b := range h.Buckets() {
		labels, totals = append(labels, b.Label), append(totals, b.Total)
	}
	if !reflect.DeepEqual(labels, []string{"00h", "01h", "02h", "03h"}) || !reflect.DeepEqual(totals, []int{2, 1, 0, 1}) || h.Total() != 4 {
		t.Errorf("got %v, %v, total %d", labels, totals, h.Total())
	}

	year := Period{From: start, To: start.AddDate(1, 0, 1)}
	if _, err := NewHistogram(year, time.Hour, ""); !errors.Is(err, ErrTooManyBuckets) {
		t.Errorf("a year by hour: got %v", err)
	}
	if days, err := NewHistogram(year, 24*time.Hour, "2006-01-02"); err != nil || len(days.Buckets()) != 367 {
		t.Errorf("a year by day: %v", err)
	}
	if month, err := NewHistogram(Period{From: hour(0.5), To: hour(0.5 + 31*24)}, time.Hour, ""); err != nil || len(month.Buckets()) != 745 {
		t.Errorf("a month by hour: %v", err)
	}
}
