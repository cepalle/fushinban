// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// AlertCount tells how often an object failed.
type AlertCount struct {
	ObjectType  domain.ObjectType `json:"object_type"`
	HostName    string            `json:"host_name"`
	ServiceDesc string            `json:"service_desc,omitempty"`
	TotalAlerts int               `json:"total_alerts"`
	HardAlerts  int               `json:"hard_alerts"`
	SoftAlerts  int               `json:"soft_alerts"`
	Counts      map[string]int    `json:"counts"`
	LastAlertAt *time.Time        `json:"last_alert_at,omitempty"`
}

// Alerts counts the alerts of each object.
type Alerts struct {
	total   int
	objects map[Object]*AlertCount
}

// NewAlerts returns an empty count.
func NewAlerts() *Alerts { return &Alerts{objects: make(map[Object]*AlertCount)} }

// Observe counts a state change, unless it is a recovery.
func (a *Alerts) Observe(e *domain.StateHistoryEntry) {
	state := normalizeState(e.State)
	if state == "" || state == "OK" || state == "UP" {
		return
	}
	o := objectOf(e)
	c := a.objects[o]
	if c == nil {
		c = &AlertCount{ObjectType: o.Type, HostName: o.HostName, ServiceDesc: o.ServiceDesc, Counts: make(map[string]int)}
		a.objects[o] = c
	}
	a.total++
	c.TotalAlerts++
	c.Counts[state]++
	if e.StateType == domain.StateHard {
		c.HardAlerts++
	} else {
		c.SoftAlerts++
	}
	if at := e.OccurredAt.UTC(); c.LastAlertAt == nil || at.After(*c.LastAlertAt) {
		c.LastAlertAt = &at
	}
}

// Total returns the number of alerts of all objects.
func (a *Alerts) Total() int { return a.total }

// Top returns the objects with the most alerts.
func (a *Alerts) Top(limit int) []AlertCount {
	out := make([]AlertCount, 0, len(a.objects))
	for _, c := range a.objects {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(x, y AlertCount) int {
		return cmp.Or(
			cmp.Compare(y.TotalAlerts, x.TotalAlerts),
			cmp.Compare(x.HostName, y.HostName),
			cmp.Compare(x.ServiceDesc, y.ServiceDesc),
		)
	})
	return out[:min(limit, len(out))]
}

// Bucket counts the state changes of an hour or of a day.
type Bucket struct {
	Timestamp time.Time      `json:"timestamp"`
	Label     string         `json:"label"`
	Total     int            `json:"total"`
	Counts    map[string]int `json:"counts"`
}

// Histogram spreads the state changes of a period over buckets, in UTC.
type Histogram struct {
	start   time.Time
	step    time.Duration
	total   int
	buckets []Bucket
}

// maxBuckets allows the hours of a month and the days of a year.
const maxBuckets = 31*24 + 1

// ErrTooManyBuckets reports a period too long for the size of the buckets.
var ErrTooManyBuckets = errors.New("the period is too long to count by hour: count by day")

// NewHistogram returns a histogram of one bucket per step, an hour or a day, all empty.
func NewHistogram(p Period, step time.Duration, labelLayout string) (*Histogram, error) {
	h := &Histogram{start: p.From.UTC().Truncate(step), step: step}
	if p.To.Sub(h.start) > maxBuckets*step {
		return nil, ErrTooManyBuckets
	}
	for at := h.start; !at.After(p.To); at = at.Add(step) {
		h.buckets = append(h.buckets, Bucket{Timestamp: at, Label: at.Format(labelLayout), Counts: make(map[string]int)})
	}
	return h, nil
}

// Observe counts a state change, recoveries included.
func (h *Histogram) Observe(e *domain.StateHistoryEntry) {
	state := normalizeState(e.State)
	i := int(e.OccurredAt.Sub(h.start) / h.step)
	if state == "" || e.OccurredAt.Before(h.start) || i >= len(h.buckets) {
		return
	}
	h.buckets[i].Counts[state]++
	h.buckets[i].Total++
	h.total++
}

// Total returns the number of state changes counted.
func (h *Histogram) Total() int { return h.total }

// Buckets returns every bucket, oldest first.
func (h *Histogram) Buckets() []Bucket { return h.buckets }
