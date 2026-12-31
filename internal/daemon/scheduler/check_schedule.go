// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	// defaultSkippedCheckDelay is when a check that could not be run is tried again, for an
	// object without check_interval.
	defaultSkippedCheckDelay = time.Minute
	// onDemandCheckMinGap keeps an object from being checked in a loop when no
	// cached_host_check_horizon or cached_service_check_horizon is set.
	onDemandCheckMinGap = 5 * time.Second
	// unservedAfter is how late a tagged check must be before saying that nobody takes it.
	unservedAfter = 5 * time.Minute
	// unservedReminder is the time between two warnings about the same tag.
	unservedReminder = time.Hour
)

// scheduleLocked plans the check of an object and records when it is due.
func (d *Daemon) scheduleLocked(key checkKey, route workRoute, due time.Time, forced bool) {
	d.noteNextCheckLocked(key, d.scheduleItemLocked(key, route, due, forced))
}

// rescheduleLocked plans the check of an object at due, even if it was planned earlier.
func (d *Daemon) rescheduleLocked(key checkKey, route workRoute, due time.Time) {
	d.rescheduleItemLocked(key, route, due)
	d.noteNextCheckLocked(key, due)
}

func (d *Daemon) noteNextCheckLocked(key checkKey, due time.Time) {
	if st, ok := d.statusLocked(key); ok {
		*st.nextCheck = &due
	}
}

// executesChecksLocked reports whether active checks of that kind of object are on for the
// whole installation.
func (d *Daemon) executesChecksLocked(obj domain.ObjectType) bool {
	if obj == domain.ObjectHost {
		return d.program.ExecuteHostChecks
	}
	return d.program.ExecuteServiceChecks
}

// checkIntervalLocked returns the time until the next regular check of an object in its present
// state, following the check modulation in force.
func (d *Daemon) checkIntervalLocked(cfg *objectConfig, st *liveStatus, now time.Time) time.Duration {
	interval, retry := cfg.interval, cfg.retryInterval
	if cm, ok := d.activeCheckModulationLocked(cfg.checkModulations, now); ok {
		interval, retry = cmp.Or(cm.CheckInterval, interval), cmp.Or(cm.RetryInterval, retry)
	}
	if st.problem && st.soft && retry > 0 {
		return retry
	}
	return interval
}

// postponeLocked plans the next try of a check that was not run.
func (d *Daemon) postponeLocked(key checkKey, cfg *objectConfig, now time.Time) {
	d.scheduleLocked(key, cfg.route, now.Add(cmp.Or(max(cfg.interval, 0), defaultSkippedCheckDelay)), false)
}

// checkRelatedLocked has the objects checked whose state explains the result just taken for key,
// or follows from it. wasProblem is what its state was before.
func (d *Daemon) checkRelatedLocked(key checkKey, cfg *objectConfig, st *liveStatus, wasProblem bool, now time.Time) {
	if !key.isHost() {
		if st.problem && !cfg.businessRule {
			d.scheduleOnDemandLocked(hostCheckKey(key.hostName), now)
		}
	} else if st.problem != wasProblem {
		d.checkNeighboursLocked(key.hostName, st.problem, now)
	}
	// Notifications come with the next attempt: the dependencies must be known by then.
	if !st.problem || !st.soft || st.attempt != cfg.maxAttempts-1 {
		return
	}
	if key.isHost() {
		if isOff(d.globalSettings.PredictiveHostDependencyChecks) {
			return
		}
		for i := range d.hostDepsByDep[key.hostName] {
			d.scheduleOnDemandLocked(hostCheckKey(d.hostDepsByDep[key.hostName][i].HostName), now)
		}
		return
	}
	if isOff(d.globalSettings.PredictiveServiceDependencyChecks) {
		return
	}
	for _, dep := range d.svcDepsByDep[key.service()] {
		d.scheduleOnDemandLocked(checkKey{domain.ObjectService, dep.HostName, dep.ServiceDescription}, now)
	}
}

// checkNeighboursLocked has the parents and the children of a host checked when it goes down or
// comes back, to tell the hosts that are down from those that cannot be reached.
func (d *Daemon) checkNeighboursLocked(hostName string, down bool, now time.Time) {
	for _, parent := range d.hostCfg[hostName].Parents {
		if st, ok := d.hosts[parent]; ok && st.State.IsProblem() != down {
			d.scheduleOnDemandLocked(hostCheckKey(parent), now)
		}
	}
	for _, child := range d.hostChildren[hostName] {
		st, ok := d.hosts[child]
		if ok && ((down && st.State != domain.HostUnreachable) || (!down && st.State.IsProblem())) {
			d.scheduleOnDemandLocked(hostCheckKey(child), now)
		}
	}
}

// scheduleOnDemandLocked has an object checked now, unless its state is known since less than
// cached_host_check_horizon, or cached_service_check_horizon.
func (d *Daemon) scheduleOnDemandLocked(key checkKey, now time.Time) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS || !*st.activeChecks || cfg.command == "" || !d.executesChecksLocked(key.objectType) {
		return
	}
	horizon := d.globalSettings.CachedHostCheckHorizon
	if !key.isHost() {
		horizon = d.globalSettings.CachedServiceCheckHorizon
	}
	if horizon = cmp.Or(horizon, onDemandCheckMinGap); st.lastCheck != nil && now.Sub(*st.lastCheck) < horizon {
		return
	}
	if q := d.queuedKeys[key]; (q != nil && !q.dueAt.After(now)) || d.leased[key] > 0 {
		return
	}
	d.scheduleLocked(key, cfg.route, now, false)
	d.notifyCheckWaitersLocked()
}

// unservedTag describes tagged checks that no Poller comes for.
type unservedTag struct {
	route  workRoute
	checks int
	since  time.Time
}

// findUnservedTagsLocked returns the tags whose checks are very late, each one once per
// unservedReminder. Without it, a typo in poller_tag would silently stop the checks.
func (d *Daemon) findUnservedTagsLocked(now time.Time) []unservedTag {
	var unserved []unservedTag
	for route, h := range d.heaps {
		if route.tag == "" || now.Sub((*h)[0].dueAt) < unservedAfter || now.Sub(d.unservedWarnedAt[route]) < unservedReminder {
			continue
		}
		if d.unservedWarnedAt == nil {
			d.unservedWarnedAt = make(map[workRoute]time.Time)
		}
		d.unservedWarnedAt[route] = now
		unserved = append(unserved, unservedTag{route: route, checks: h.Len(), since: (*h)[0].dueAt})
	}
	return unserved
}

func (d *Daemon) logUnservedTags(tags []unservedTag) {
	for _, t := range tags {
		d.logger.Warn("no poller takes the checks carrying this poller_tag",
			"poller_tag", t.route.tag, "realm", t.route.realm, "checks", t.checks, "late_since", t.since)
	}
}
