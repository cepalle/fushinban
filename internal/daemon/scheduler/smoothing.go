// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"container/heap"
	"slices"
	"time"
)

// smoothScheduleLocked spreads evenly the checks due soon when some of them come too close
// together, for auto_reschedule_checks.
func (d *Daemon) smoothScheduleLocked(now time.Time) {
	every, window := d.globalSettings.AutoRescheduleInterval, d.globalSettings.AutoRescheduleWindow
	if every <= 0 || window <= 0 || now.Sub(d.lastSmoothing) < every {
		return
	}
	d.lastSmoothing = now
	end := now.Add(window)
	var soon []*scheduledItem
	for _, h := range d.heaps {
		for _, it := range *h {
			if !it.forced && !it.dueAt.Before(now) && !it.dueAt.After(end) {
				soon = append(soon, it)
			}
		}
	}
	if len(soon) < 2 {
		return
	}
	slices.SortFunc(soon, func(a, b *scheduledItem) int {
		return cmp.Or(a.dueAt.Compare(b.dueAt), cmp.Compare(a.key.hostName, b.key.hostName), cmp.Compare(a.key.svcDesc, b.key.svcDesc))
	})
	gap := window / time.Duration(len(soon))
	crowded := false
	for i := 1; i < len(soon) && !crowded; i++ {
		crowded = soon[i].dueAt.Sub(soon[i-1].dueAt) < gap/4
	}
	if !crowded {
		return
	}
	for i, it := range soon {
		due := now.Add(gap/2 + gap*time.Duration(i))
		if cfg, _ := d.configLocked(it.key); d.periods.IsActive(cfg.checkPeriod, due) {
			it.dueAt = due
			d.noteNextCheckLocked(it.key, due)
		}
	}
	for _, h := range d.heaps {
		heap.Init(h)
	}
	d.notifyCheckWaitersLocked()
}
