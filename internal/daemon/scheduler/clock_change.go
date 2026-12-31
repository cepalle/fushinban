// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"container/heap"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// defaultTimeChangeThreshold is that of Nagios.
const defaultTimeChangeThreshold = 900 * time.Second

// clockChange is a jump of the clock of this computer.
type clockChange struct {
	now time.Time
	by  time.Duration
}

// shift returns the time a moment has with the new clock. The moments read from this clock while
// the process runs know how long ago they were; the others, which were saved, do not.
func (c clockChange) shift(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	if t != t.Round(0) { //nolint:revive // the very fields: does it hold a monotonic reading?
		return c.now.Add(t.Sub(c.now))
	}
	return t.Add(c.by)
}

func (c clockChange) shiftPtr(p **time.Time) {
	if *p != nil {
		t := c.shift(**p)
		*p = &t
	}
}

// noteClockLocked compares the time of day with the time elapsed since the last call, and moves
// what was dated and planned when the clock was changed by more than time_change_threshold.
// Otherwise contacts would be told again about old problems, or no more about them.
func (d *Daemon) noteClockLocked(fx *effects) {
	last := d.lastTick
	d.lastTick = fx.now
	if last.IsZero() {
		return
	}
	by := fx.now.Round(0).Sub(last.Round(0)) - fx.now.Sub(last)
	if by.Abs() < cmp.Or(d.globalSettings.TimeChangeThreshold, defaultTimeChangeThreshold) {
		return
	}
	fx.warn("the clock of this computer was changed: moving what is planned accordingly", "by", by.Round(time.Second))
	d.followClockLocked(clockChange{now: fx.now, by: by})
}

func (d *Daemon) followClockLocked(c clockChange) {
	for _, q := range []*checkQueue{&d.checkQueue, &d.maintenanceChecks} {
		for _, h := range q.heaps {
			for _, it := range *h {
				it.dueAt = c.shift(it.dueAt)
			}
			heap.Init(h)
		}
	}
	for _, h := range d.hosts {
		c.shiftStatus(&h.LastCheck, &h.NextCheck, &h.LastStateChange, &h.LastHardStateChange, &h.LastNotification, &h.ProblemStartedAt)
		c.shiftStateTimes(&h.StateTimes)
	}
	for _, s := range d.svcs {
		c.shiftStatus(&s.LastCheck, &s.NextCheck, &s.LastStateChange, &s.LastHardStateChange, &s.LastNotification, &s.ProblemStartedAt)
		c.shiftStateTimes(&s.StateTimes)
	}
}

func (c clockChange) shiftStatus(times ...**time.Time) {
	for _, t := range times {
		c.shiftPtr(t)
	}
}

func (c clockChange) shiftStateTimes(times *domain.StateTimes) {
	for i, t := range times {
		if t > 0 {
			times[i] = max(t+int64(c.by/time.Second), 0)
		}
	}
}
