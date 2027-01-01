// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
)

func (d *Daemon) nextReqID(prefix string) string {
	return prefix + strconv.FormatUint(d.reqSeq.Add(1), 10)
}

func computeLeaseDeadline(now time.Time, timeout time.Duration) time.Time {
	ttl := max(timeout+10*time.Second, defaultLeaseTimeout)
	return now.Add(ttl)
}

// LeaseChecks pops up to max due checks across all realms and returns them to a Poller.
func (d *Daemon) LeaseChecks(pollerName string, max int) []domain.CheckRequest {
	return d.LeaseChecksForRealm(pollerName, "", max)
}

// LeaseChecksForRealm pops up to max due checks matching realm and returns them to a Poller.
func (d *Daemon) LeaseChecksForRealm(pollerName, realm string, max int) []domain.CheckRequest {
	return d.LeaseChecksForRealmAndTags(pollerName, realm, nil, max)
}

// LeaseChecksForRealmAndTags pops up to max due checks matching realm and worker tags.
func (d *Daemon) LeaseChecksForRealmAndTags(pollerName, realm string, tags []string, max int) []domain.CheckRequest {
	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return nil
	}
	if max <= 0 {
		max = 16
	}
	fx := &effects{now: d.clk.Now()}
	d.requeueExpiredCheckLeasesLocked(fx.now)
	realmKey := normalizeRealmKey(realm)
	out := make([]domain.CheckRequest, 0, max)
	out = append(out, d.leaseMaintenanceChecksLocked(pollerName, realmKey, tags, max, fx)...)
	for len(out) < max {
		item := d.popDueItemLocked(realmKey, tags, fx.now)
		if item == nil {
			break
		}
		req, activeMods, ok := d.buildCheckRequestLocked(item, fx)
		if !ok {
			continue
		}
		d.addLeaseLocked(&inflightLease{
			req:        req,
			route:      item.route,
			leasedAt:   fx.now,
			deadline:   computeLeaseDeadline(fx.now, req.Timeout),
			poller:     pollerName,
			activeMods: activeMods,
			heapIdx:    -1,
		})
		out = append(out, req)
	}
	if fx.empty() {
		d.syncQueueStatsLocked()
		d.mu.Unlock()
		return out
	}
	d.concludeAndUnlock(fx)
	return out
}

// nextCheckDueLocked returns when a Poller of realm key realm carrying tags next has a check to run.
func (d *Daemon) nextCheckDueLocked(realm string, tags []string) (time.Time, bool) {
	next, own := d.nextItemLocked(realm, tags), d.maintenanceChecks.nextItemLocked(realm, tags)
	switch {
	case next == nil && own == nil:
		return time.Time{}, false
	case next == nil, own != nil && own.dueAt.Before(next.dueAt):
		return own.dueAt, true
	default:
		return next.dueAt, true
	}
}

// buildCheckRequestLocked prepares the check of an object that is due. When the check cannot run
// now, it plans the next try and returns false.
func (d *Daemon) buildCheckRequestLocked(item *scheduledItem, fx *effects) (domain.CheckRequest, []string, bool) {
	key := item.key
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS || cfg.command == "" || (!item.forced && !*st.activeChecks) {
		return domain.CheckRequest{}, nil, false
	}
	if !item.forced && !d.checkAllowedLocked(key, &cfg, fx) {
		return domain.CheckRequest{}, nil, false
	}

	command := cfg.command
	var activeMods []string
	if cm, ok := d.activeCheckModulationLocked(cfg.checkModulations, fx.now); ok {
		command = cmp.Or(cm.CheckCommand, command)
		activeMods = appendUniqueString(activeMods, cm.Name)
	}
	subject := d.commandSubjectLocked(key, fx.now)
	activeMods = mergeUniqueStrings(activeMods, subject.modulations)
	resolved, found, err := d.resolveCommandLocked(command, &subject, nil, &message{}, fx.now)
	if err != nil {
		fx.warn("cannot resolve the arguments of a check command, trying again later", "object", key.String(), "command", command, "err", err)
	}
	if !found || err != nil {
		if *st.activeChecks {
			wait := cmp.Or(max(d.checkIntervalLocked(&cfg, &st, fx.now), 0), defaultSkippedCheckDelay)
			d.scheduleLocked(key, cfg.route, fx.now.Add(wait), false)
		}
		return domain.CheckRequest{}, nil, false
	}
	timeout := d.globalSettings.ServiceCheckTimeout
	if key.isHost() {
		timeout = d.globalSettings.HostCheckTimeout
	}
	return domain.CheckRequest{
		ID:          d.nextReqID("chk-"),
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		CommandLine: resolved.line,
		CommandArgs: resolved.args,
		Env:         resolved.env,
		Timeout:     cmp.Or(max(cfg.checkTimeout, 0), max(timeout, 0)),
		ScheduledAt: item.dueAt,
		Realm:       cfg.realm,
		Scheduler:   d.opts.Name,
	}, activeMods, true
}

// checkAllowedLocked reports whether the check of an object may run now. If not, it plans the
// next try and gives the object the state configured for skipped checks, if there is one.
func (d *Daemon) checkAllowedLocked(key checkKey, cfg *objectConfig, fx *effects) bool {
	if !d.executesChecksLocked(key.objectType) {
		d.postponeLocked(key, cfg, fx.now)
		return false
	}
	if !d.periods.IsActive(cfg.checkPeriod, fx.now) {
		if next, ok := d.periods.NextValidTime(cfg.checkPeriod, fx.now.Add(time.Minute)); ok {
			d.scheduleLocked(key, cfg.route, next, false)
		}
		return false
	}
	reason, state := d.skipReasonLocked(key, fx.now)
	if reason == "" {
		return true
	}
	d.imposeStateLocked(key, *cfg, state, "Check skipped: "+reason, fx)
	d.postponeLocked(key, cfg, fx.now)
	return false
}

// skipReasonLocked tells what makes the check of an object pointless, "" when nothing does, and
// the state that the configuration gives to the object in this case, nil for none.
func (d *Daemon) skipReasonLocked(key checkKey, now time.Time) (reason string, state *int) {
	gs := &d.globalSettings
	ctx := d.buildFSMEvalContextLocked(now, nil, nil)
	if key.isHost() {
		if ctx.IsExecutionSuppressed(domain.ObjectHost, key.hostName, "", now) {
			return "a host it depends on has a problem", gs.HostSkipCheckDependencyStatus
		}
		return "", nil
	}
	host := d.hosts[key.hostName]
	switch {
	case gs.HostDownDisableServiceChecks != nil && *gs.HostDownDisableServiceChecks && host != nil && host.State.IsProblem():
		return "the host is " + host.State.String(), gs.ServiceSkipCheckHostDownStatus
	case ctx.IsServiceParentSuppressed(key.hostName, key.svcDesc):
		return "every parent service has a problem", gs.ServiceSkipCheckParentStatus
	case ctx.IsExecutionSuppressed(domain.ObjectService, key.hostName, key.svcDesc, now):
		return "a service it depends on has a problem", gs.ServiceSkipCheckDependencyStatus
	default:
		return "", nil
	}
}

// imposeStateLocked gives an object a state that does not come from a check: the time and the
// duration of the last check stay what they were.
func (d *Daemon) imposeStateLocked(key checkKey, cfg objectConfig, state *int, output string, fx *effects) {
	if state == nil || *state < 0 || *state > int(domain.ServiceUnknown) {
		return
	}
	wanted := int(domain.ServiceStateFromExitCode(*state))
	if key.isHost() {
		wanted = int(domain.HostStateFromExitCode(*state))
	}
	st, ok := d.statusLocked(key)
	if !ok || st.code == wanted {
		return
	}
	if h := st.host; h != nil {
		lastCheck, execution, latency := h.LastCheck, h.ExecutionTimeMs, h.LatencyMs
		defer func() { h.LastCheck, h.ExecutionTimeMs, h.LatencyMs = lastCheck, execution, latency }()
	} else if s := st.svc; s != nil {
		lastCheck, execution, latency := s.LastCheck, s.ExecutionTimeMs, s.LatencyMs
		defer func() { s.LastCheck, s.ExecutionTimeMs, s.LatencyMs = lastCheck, execution, latency }()
	}
	cfg.maxAttempts, cfg.resultModulations = 1, nil
	d.evaluateResultLocked(key, &cfg, &domain.CheckResult{
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		ExitCode:    *state,
		Output:      output,
		CheckTime:   fx.now,
	}, nil, fx)
}

// SubmitReplayedResults takes results that a Poller kept while it could not reach the Scheduler. A
// result whose lease still runs counts as any other. The lease of the others has ended, and their
// check was given again: their state is out of date and could raise an alert for a problem that is
// over, so only their performance data is kept, at the time of the check.
func (d *Daemon) SubmitReplayedResults(results []domain.CheckResult) {
	if !d.activeAtomic.Load() {
		return
	}
	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	fx := &effects{now: d.clk.Now()}
	var onTime []domain.CheckResult
	var late int64
	for _, res := range results {
		if res.ObjectType != domain.ObjectHost {
			res.ObjectType = domain.ObjectService
		}
		if res.Passive || d.leasedLocked(&res) {
			onTime = append(onTime, res)
			continue
		}
		late++
		d.keepLatePerfdataLocked(&res, fx)
	}
	d.statStaleResults.Add(late)
	d.concludeAndUnlock(fx)
	if len(onTime) > 0 {
		d.SubmitResults(onTime)
	}
}

// leasedLocked reports whether res answers a lease that still runs. A Scheduler numbers its requests
// from 1 each time it starts, so the same number may belong to another check.
func (d *Daemon) leasedLocked(res *domain.CheckResult) bool {
	lease := d.inflight[res.RequestID]
	return lease != nil && lease.req.ObjectType == res.ObjectType && lease.req.HostName == res.HostName &&
		lease.req.ServiceDesc == res.ServiceDesc && !res.CheckTime.Before(lease.leasedAt.Add(-leaseClockSkew))
}

// leaseClockSkew is how far the clock of a Poller may be behind the one of the Scheduler.
const leaseClockSkew = 5 * time.Second

func (d *Daemon) keepLatePerfdataLocked(res *domain.CheckResult, fx *effects) {
	key := makeCheckKey(res.ObjectType, res.HostName, res.ServiceDesc)
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS || res.CheckTime.IsZero() || !d.program.PerformanceData ||
		(cfg.processPerfdata != nil && !*cfg.processPerfdata) {
		return
	}
	if last := st.lastCheck; last != nil && last.Equal(res.CheckTime) {
		return // the Scheduler had taken it, and its answer was lost
	}
	metrics := res.Perfdata
	if len(metrics) == 0 && strings.TrimSpace(res.PerfdataRaw) != "" {
		if parsed, err := perfdata.Parse(res.PerfdataRaw); err == nil {
			metrics = parsed
		}
	}
	if len(metrics) > 0 {
		appendPerfdataPending(&fx.pending, key.hostName, key.svcDesc, metrics, res.CheckTime)
	}
}

// SubmitResults processes check results from Pollers (or passive checks).
// Active check results must match a live lease in d.inflight; stale or unleased active results
// are rejected and counted without mutating state.
func (d *Daemon) SubmitResults(results []domain.CheckResult) {
	if !d.activeAtomic.Load() {
		return
	}
	precomp := d.precomputeCheckResults(results)

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	fx := &effects{now: d.clk.Now()}
	var executed, refused int64
	for i := range results {
		res := results[i]
		if res.ObjectType != domain.ObjectHost {
			res.ObjectType = domain.ObjectService
		}
		var activeMods []string
		if res.Passive {
			key := makeCheckKey(res.ObjectType, res.HostName, res.ServiceDesc)
			if st, ok := d.statusLocked(key); ok && d.refusesPassiveLocked(key, &st) {
				refused++
				continue
			}
		} else {
			lease := d.endLeaseLocked(res.RequestID)
			if lease == nil && d.maintenanceChecks.endLeaseLocked(res.RequestID) != nil {
				d.applyMaintenanceCheckLocked(&res, fx)
				executed++
				continue
			}
			if lease == nil {
				refused++
				continue
			}
			activeMods = lease.activeMods
		}
		if res.CheckTime.IsZero() {
			res.CheckTime = fx.now
		}
		var pre *precomputedResult
		if i < len(precomp) {
			pre = &precomp[i]
		}
		if d.applyCheckResultLocked(res, pre, activeMods, fx) {
			executed++
		}
	}
	d.statStaleResults.Add(refused)
	d.statChecksExecuted.Add(executed)
	d.concludeAndUnlock(fx)
}
