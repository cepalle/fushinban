// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sla measures, from the state history, how long hosts and services spent in each state
// and how often they failed.
package sla

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

// Period is the time a report covers.
type Period struct {
	From, To time.Time
}

// Object is a host, or a service when ServiceDesc is set.
type Object struct {
	Type        domain.ObjectType
	HostName    string
	ServiceDesc string
}

func (o Object) compare(other Object) int {
	return cmp.Or(
		cmp.Compare(o.Type, other.Type),
		cmp.Compare(o.HostName, other.HostName),
		cmp.Compare(o.ServiceDesc, other.ServiceDesc),
	)
}

func objectOf(e *domain.StateHistoryEntry) Object {
	return Object{Type: e.ObjectType, HostName: e.HostName, ServiceDesc: e.ServiceDesc}
}

// Availability tells how long an object spent in each state. The time in downtime is counted
// apart from the states, and as time the object was available.
type Availability struct {
	ObjectType            domain.ObjectType  `json:"object_type"`
	HostName              string             `json:"host_name"`
	ServiceDesc           string             `json:"service_desc,omitempty"`
	TotalSeconds          float64            `json:"total_seconds"`
	StateSeconds          map[string]float64 `json:"state_seconds"`
	StatePercent          map[string]float64 `json:"state_percent"`
	PlannedSeconds        map[string]float64 `json:"-"` // the time in downtime by state
	ScheduledDowntimeSecs float64            `json:"scheduled_downtime_seconds"`
	ScheduledDowntimePct  float64            `json:"scheduled_downtime_percent"`
	// Indeterminate is the time for which no state is known.
	IndeterminateSecs float64 `json:"indeterminate_seconds"`
	IndeterminatePct  float64 `json:"indeterminate_percent"`
	// AvailabilityPct is relative to the time for which a state is known.
	AvailabilityPct float64 `json:"availability_percent"`
	Transitions     int     `json:"transitions"`
}

// Meter measures the availability of objects over a period. Track the objects first, then
// Observe their state changes, oldest first.
type Meter struct {
	period      Period
	includeSoft bool
	objects     map[Object]*timeline
	assumed     map[domain.ObjectType]string
	within      []interval // nil for the whole period, else sorted and disjoint
}

// AssumeCurrent is for Assume: the state that each object reports now.
const AssumeCurrent = "CURRENT"

// Assume gives the state that objects are taken to be in for as long as nothing is known of them.
// It comes before Track.
func (m *Meter) Assume(t domain.ObjectType, state string) {
	if m.assumed == nil {
		m.assumed = make(map[domain.ObjectType]string)
	}
	m.assumed[t] = normalizeState(state)
}

// Within only counts some parts of the period, those of a time period for instance.
func (m *Meter) Within(parts []Period) {
	m.within = []interval{}
	for _, p := range parts {
		if iv, ok := (interval{p.From, p.To}).clip(m.period); ok {
			m.within = append(m.within, iv)
		}
	}
	m.within = append([]interval{}, mergeIntervals(m.within)...) // never nil, which stands for everything
}

// Parts returns the parts of a period that a time period covers.
func Parts(e *timeperiod.Evaluator, timePeriod string, p Period) []Period {
	var out []Period
	for at := p.From; at.Before(p.To); {
		if !e.IsActive(timePeriod, at) {
			next, found := e.NextValidTime(timePeriod, at)
			if !found || !next.After(at) {
				break
			}
			at = next
			continue
		}
		end := e.ActiveUntil(timePeriod, at, p.To.Sub(at))
		if !end.After(at) {
			break
		}
		out = append(out, Period{From: at, To: end})
		at = end
	}
	return out
}

// NewMeter returns a Meter for a period. Without soft states, an object remains in its last hard
// state until the next one.
func NewMeter(period Period, includeSoft bool) *Meter {
	return &Meter{period: period, includeSoft: includeSoft, objects: make(map[Object]*timeline)}
}

type timeline struct {
	state       string // "" while unknown
	assumed     string // what counts for it then
	within      []interval
	since       time.Time
	observed    bool
	present     string // what the object reports now, for when its history is empty
	presentFrom time.Time

	downtimes   []interval         // sorted and disjoint
	seconds     map[string]float64 // out of downtime
	planned     map[string]float64 // in downtime
	unknown     float64
	transitions int
}

// Track adds an object to the report, with its downtimes. state is the one it reports at present
// and since when it does: it is all there is to say about an object whose history is empty.
func (m *Meter) Track(o Object, state string, since *time.Time, downtimes []domain.Downtime) {
	t := &timeline{since: m.period.From, within: m.within, assumed: m.assumed[o.Type], seconds: make(map[string]float64), planned: make(map[string]float64)}
	for _, name := range stateNames(o.Type) {
		t.seconds[name], t.planned[name] = 0, 0
	}
	if since != nil {
		t.present, t.presentFrom = normalizeState(state), *since
	}
	if t.assumed == AssumeCurrent {
		t.assumed = normalizeState(state)
	}
	for i := range downtimes {
		if iv, ok := inEffect(&downtimes[i]).clip(m.period); ok {
			t.downtimes = append(t.downtimes, iv)
		}
	}
	t.downtimes = mergeIntervals(t.downtimes)
	m.objects[o] = t
}

// Observe takes a state change into account. Those before the period give the state objects
// were in when it starts.
func (m *Meter) Observe(e *domain.StateHistoryEntry) {
	t := m.objects[objectOf(e)]
	if t == nil || !e.OccurredAt.Before(m.period.To) || (e.StateType != domain.StateHard && !m.includeSoft) {
		return
	}
	state := normalizeState(e.State)
	t.observed = true
	if !e.OccurredAt.After(m.period.From) {
		t.state = state
		return
	}
	t.advance(e.OccurredAt)
	if t.state != "" && state != t.state {
		t.transitions++
	}
	t.state = state
}

// Report returns the availability of every object tracked, sorted by type and name.
func (m *Meter) Report() []Availability {
	names := make([]Object, 0, len(m.objects))
	for o := range m.objects {
		names = append(names, o)
	}
	slices.SortFunc(names, Object.compare)
	out := make([]Availability, 0, len(names))
	for _, o := range names {
		t := m.objects[o]
		if !t.observed && t.presentFrom.Before(m.period.To) && t.present != "" {
			t.advance(t.presentFrom)
			t.state = t.present
		}
		t.advance(m.period.To)
		out = append(out, t.availability(o, m.period))
	}
	return out
}

// advance counts the time the current state lasted until at.
func (t *timeline) advance(at time.Time) {
	if !at.After(t.since) {
		return
	}
	segment := interval{t.since, at}
	t.since = at
	if t.within == nil {
		t.count(segment)
		return
	}
	first, _ := slices.BinarySearchFunc(t.within, segment.start, func(iv interval, start time.Time) int { return iv.end.Compare(start) })
	for _, part := range t.within[first:] {
		if !part.start.Before(segment.end) {
			break
		}
		if common, ok := part.clip(Period{segment.start, segment.end}); ok {
			t.count(common)
		}
	}
}

func (t *timeline) count(segment interval) {
	duration := segment.end.Sub(segment.start).Seconds()
	state := cmp.Or(t.state, t.assumed)
	if state == "" {
		t.unknown += duration
		return
	}
	covered := segment.overlap(t.downtimes)
	t.planned[state] += covered
	t.seconds[state] += duration - covered
}

func (t *timeline) availability(o Object, p Period) Availability {
	total := p.To.Sub(p.From).Seconds()
	if t.within != nil {
		total = interval{p.From, p.To}.overlap(t.within)
	}
	var inDowntime float64
	for _, seconds := range t.planned {
		inDowntime += seconds
	}
	a := Availability{
		ObjectType: o.Type, HostName: o.HostName, ServiceDesc: o.ServiceDesc,
		TotalSeconds:          round(total),
		StateSeconds:          make(map[string]float64, len(t.seconds)),
		StatePercent:          make(map[string]float64, len(t.seconds)),
		PlannedSeconds:        t.planned,
		ScheduledDowntimeSecs: round(inDowntime),
		ScheduledDowntimePct:  percent(inDowntime, total),
		IndeterminateSecs:     round(t.unknown),
		IndeterminatePct:      percent(t.unknown, total),
		AvailabilityPct:       percent(t.seconds[stateNames(o.Type)[0]]+inDowntime, total-t.unknown),
		Transitions:           t.transitions,
	}
	for state, seconds := range t.seconds {
		a.StateSeconds[state] = round(seconds)
		a.StatePercent[state] = percent(seconds, total)
	}
	return a
}

// stateNames lists the states of an object, starting with the one in which it is available.
func stateNames(t domain.ObjectType) []string {
	if t == domain.ObjectHost {
		return []string{"UP", "DOWN", "UNREACHABLE"}
	}
	return []string{"OK", "WARNING", "CRITICAL", "UNKNOWN"}
}

// normalizeState returns "" for an object that was never checked.
func normalizeState(state string) string {
	state = strings.ToUpper(strings.TrimSpace(state))
	if state == "PENDING" {
		return ""
	}
	return state
}

func percent(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return round(min(part/whole, 1) * 100)
}

func round(v float64) float64 { return math.Round(v*100) / 100 }

type interval struct {
	start, end time.Time
}

// inEffect returns when a downtime applies: a flexible one lasts its duration from the problem
// that started it, and not at all without one. A cancelled one does not count.
func inEffect(d *domain.Downtime) interval {
	switch {
	case d.Cancelled, d.Flexible() && d.StartedAt == nil:
		return interval{}
	case d.StartedAt != nil:
		return interval{*d.StartedAt, d.ExpiresAt()}
	default:
		return interval{d.StartTime, d.ExpiresAt()}
	}
}

// InEffect returns when a downtime applies during a period, ok being false when it does not.
func InEffect(d *domain.Downtime, p Period) (from, to time.Time, ok bool) {
	iv, ok := inEffect(d).clip(p)
	return iv.start, iv.end, ok
}

func (iv interval) clip(p Period) (interval, bool) {
	if iv.start.Before(p.From) {
		iv.start = p.From
	}
	if iv.end.After(p.To) {
		iv.end = p.To
	}
	return iv, iv.end.After(iv.start)
}

// overlap returns the seconds of the interval covered by sorted and disjoint ones.
func (iv interval) overlap(others []interval) float64 {
	var total float64
	for _, other := range others {
		if !other.start.Before(iv.end) {
			break
		}
		if common, ok := other.clip(Period{iv.start, iv.end}); ok {
			total += common.end.Sub(common.start).Seconds()
		}
	}
	return total
}

func mergeIntervals(in []interval) []interval {
	slices.SortFunc(in, func(a, b interval) int { return a.start.Compare(b.start) })
	var out []interval
	for _, iv := range in {
		if last := len(out) - 1; last >= 0 && !iv.start.After(out[last].end) {
			if iv.end.After(out[last].end) {
				out[last].end = iv.end
			}
			continue
		}
		out = append(out, iv)
	}
	return out
}
