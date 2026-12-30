// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"slices"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// endedDowntimeMemory is how long a downtime that is over stays in memory.
const endedDowntimeMemory = time.Hour

func downtimeKey(dt *domain.Downtime) checkKey {
	return makeCheckKey(dt.ObjectType, dt.HostName, dt.ServiceDesc)
}

// waitsForProblem reports whether only a problem of its object can start the downtime.
func waitsForProblem(dt *domain.Downtime) bool {
	return !dt.Cancelled && dt.StartedAt == nil && dt.TriggeredBy == "" && dt.Flexible()
}

// advanceDowntimes returns the downtimes that start or end at now, in their new status. A fixed
// downtime starts with its window, a flexible one with the first problem seen in its window, and
// one triggered by another starts with it.
func advanceDowntimes(downtimes map[string]domain.Downtime, now time.Time, hasProblem func(checkKey) bool) []domain.Downtime {
	var changed []domain.Downtime
	started := make(map[string]bool)
	isActive := func(id string) bool { return started[id] || downtimes[id].Active }
	start := func(dt domain.Downtime) {
		since := now
		dt.StartedAt, dt.Active = &since, true
		started[dt.ID] = true
		changed = append(changed, dt)
	}

	var triggered []domain.Downtime
	for _, dt := range downtimes {
		inWindow := !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		switch {
		case dt.Cancelled:
		case dt.StartedAt != nil:
			// Once over, a downtime does not come back.
			if dt.Active && !now.Before(dt.ExpiresAt()) {
				dt.Active = false
				changed = append(changed, dt)
			}
		case dt.Active && !inWindow:
			dt.Active = false
			changed = append(changed, dt)
		case !inWindow:
		case dt.TriggeredBy != "":
			triggered = append(triggered, dt)
		case !dt.Flexible() || hasProblem(downtimeKey(&dt)):
			start(dt)
		}
	}
	// A downtime started here may trigger another one in turn.
	for before := -1; len(triggered) != before; {
		before = len(triggered)
		triggered = slices.DeleteFunc(triggered, func(dt domain.Downtime) bool {
			if !isActive(dt.TriggeredBy) {
				return false
			}
			start(dt)
			return true
		})
	}
	slices.SortFunc(changed, func(a, b domain.Downtime) int { return cmp.Compare(a.ID, b.ID) })
	return changed
}

// triggeredWith returns ids and the downtimes they trigger, directly or not.
func triggeredWith(downtimes map[string]domain.Downtime, ids []string) []string {
	children := make(map[string][]string)
	for id, dt := range downtimes {
		if dt.TriggeredBy != "" {
			children[dt.TriggeredBy] = append(children[dt.TriggeredBy], id)
		}
	}
	seen := make(map[string]bool)
	var all []string
	for next := ids; len(next) > 0; {
		var further []string
		for _, id := range next {
			if !seen[id] {
				seen[id] = true
				all = append(all, id)
				further = append(further, children[id]...)
			}
		}
		slices.Sort(further)
		next = further
	}
	return all
}
