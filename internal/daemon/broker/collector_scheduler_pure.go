// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// selectDueCollectorSources filters enabled collector sources whose effective
// interval has elapsed since their last completed run at now (preserving input
// order). Sources with an interval below 1 minute default to 1 hour. Sources
// with no recorded completion timestamp (or a zero timestamp) are always due.
func selectDueCollectorSources(sources []domain.CollectorSource, lastCompleted map[string]time.Time, now time.Time) []domain.CollectorSource {
	var due []domain.CollectorSource
	for _, src := range sources {
		if !src.Enabled {
			continue
		}
		interval := src.Interval
		if interval < time.Minute {
			interval = time.Hour
		}
		if last, ok := lastCompleted[src.Name]; ok && !last.IsZero() && now.Sub(last) < interval {
			continue
		}
		due = append(due, src)
	}
	return due
}
