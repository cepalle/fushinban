// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"container/heap"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/timeperiod"
)

const (
	// maxSmoothCandidatesPerTick bounds how many queued checks auto_reschedule_checks
	// snapshots, sorts, and smooths per interval so 250k-service clusters stay O(1) bounded.
	maxSmoothCandidatesPerTick = 4096
	// maxSmoothHeapVisits bounds binary min-heap node visits under Daemon.mu during a
	// single smoothing pass even if a large backlog of overdue checks sits at the top.
	maxSmoothHeapVisits = 16384
)

type smoothCandidate struct {
	key         checkKey
	origDue     time.Time
	checkPeriod string
}

type smoothUpdate struct {
	key     checkKey
	origDue time.Time
	newDue  time.Time
}

// planScheduleSmoothing computes evenly spaced target due times for crowded checks
// purely off-lock (no Daemon.mu held).
func planScheduleSmoothing(
	now time.Time,
	window time.Duration,
	candidates []smoothCandidate,
	periods *timeperiod.Evaluator,
) []smoothUpdate {
	if len(candidates) < 2 || window <= 0 {
		return nil
	}
	slices.SortFunc(candidates, func(a, b smoothCandidate) int {
		return cmp.Or(
			a.origDue.Compare(b.origDue),
			cmp.Compare(a.key.hostName, b.key.hostName),
			cmp.Compare(a.key.svcDesc, b.key.svcDesc),
		)
	})
	gap := window / time.Duration(len(candidates))
	crowded := false
	for i := 1; i < len(candidates) && !crowded; i++ {
		crowded = candidates[i].origDue.Sub(candidates[i-1].origDue) < gap/4
	}
	if !crowded {
		return nil
	}
	updates := make([]smoothUpdate, 0, len(candidates))
	for i, c := range candidates {
		due := now.Add(gap/2 + gap*time.Duration(i))
		if periods == nil || periods.IsActive(c.checkPeriod, due) {
			updates = append(updates, smoothUpdate{
				key:     c.key,
				origDue: c.origDue,
				newDue:  due,
			})
		}
	}
	return updates
}

// smoothSchedule spreads evenly a bounded batch of checks due soon when some of them
// come too close together (for auto_reschedule_checks), following the 3-phase lock-free
// pattern: snapshot under lock -> sort & evaluate timeperiods off-lock -> apply via heap.Fix under lock.
func (d *Daemon) smoothSchedule(now time.Time) {
	// Phase 1: snapshot a bounded batch of candidates in [now, now+window] under d.mu.
	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	every, window := d.globalSettings.AutoRescheduleInterval, d.globalSettings.AutoRescheduleWindow
	if every <= 0 || window <= 0 || now.Sub(d.lastSmoothing) < every {
		d.mu.Unlock()
		return
	}
	d.lastSmoothing = now
	end := now.Add(window)
	periods := d.periods

	candidates := make([]smoothCandidate, 0, 64)
	visited := 0
	var stack []int
	for _, h := range d.heaps {
		if len(*h) == 0 || len(candidates) >= maxSmoothCandidatesPerTick || visited >= maxSmoothHeapVisits {
			continue
		}
		items := *h
		stack = append(stack[:0], 0)
		for len(stack) > 0 && len(candidates) < maxSmoothCandidatesPerTick && visited < maxSmoothHeapVisits {
			idx := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			visited++

			it := items[idx]
			if it.dueAt.After(end) {
				// Min-heap invariant: all descendants also have dueAt > end.
				continue
			}
			if left := 2*idx + 1; left < len(items) {
				stack = append(stack, left)
			}
			if right := 2*idx + 2; right < len(items) {
				stack = append(stack, right)
			}
			if !it.forced && !it.dueAt.Before(now) {
				cfg, _ := d.configLocked(it.key)
				candidates = append(candidates, smoothCandidate{
					key:         it.key,
					origDue:     it.dueAt,
					checkPeriod: cfg.checkPeriod,
				})
			}
		}
	}
	d.mu.Unlock()

	// Phase 2: pure off-lock sorting and timeperiod evaluation.
	updates := planScheduleSmoothing(now, window, candidates, periods)
	if len(updates) == 0 {
		return
	}

	// Phase 3: apply updates via O(log N) heap.Fix only if each item is still present and unchanged.
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return
	}
	moved := false
	for _, u := range updates {
		it := d.queuedKeys[u.key]
		if it == nil || it.forced || !it.dueAt.Equal(u.origDue) {
			continue
		}
		h := d.heaps[it.route]
		if h == nil || it.index < 0 || it.index >= len(*h) || (*h)[it.index] != it {
			continue
		}
		it.dueAt = u.newDue
		heap.Fix(h, it.index)
		d.noteNextCheckLocked(it.key, u.newDue)
		moved = true
	}
	if moved {
		d.notifyCheckWaitersLocked()
	}
}
