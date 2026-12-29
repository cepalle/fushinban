// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"strconv"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func (d *Daemon) nextReqID(prefix string) string {
	return prefix + strconv.FormatUint(d.reqSeq.Add(1), 10)
}

func computeLeaseDeadline(now time.Time, timeout time.Duration) time.Time {
	ttl := timeout + 10*time.Second
	if ttl < defaultLeaseTimeout {
		ttl = defaultLeaseTimeout
	}
	return now.Add(ttl)
}

// LeaseChecks pops up to max due checks across all realms and returns them to a Poller.
func (d *Daemon) LeaseChecks(pollerName string, max int) []domain.CheckRequest {
	return d.LeaseChecksForRealm(pollerName, "", max)
}

// LeaseChecksForRealm pops up to max due checks matching realm and returns them to a Poller.
func (d *Daemon) LeaseChecksForRealm(pollerName, realm string, max int) []domain.CheckRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return nil
	}
	if max <= 0 {
		max = 16
	}
	now := d.clk.Now()
	d.requeueExpiredCheckLeasesLocked(now)

	reqRK := normalizeRealmKey(realm)
	out := make([]domain.CheckRequest, 0, max)

	for len(out) < max {
		item := d.popNextDueItemForRealmLocked(reqRK, now)
		if item == nil {
			break
		}
		delete(d.queuedKeys, item.key)

		req, activeMods, ok := d.buildCheckRequestLocked(item, now)
		if !ok {
			continue
		}
		lease := &inflightLease{
			req:        req,
			leasedAt:   now,
			deadline:   computeLeaseDeadline(now, req.Timeout),
			poller:     pollerName,
			activeMods: activeMods,
			heapIdx:    -1,
		}
		d.inflight[req.ID] = lease
		heap.Push(&d.inflightHeap, lease)
		out = append(out, req)
	}
	d.syncQueueStatsLocked()
	return out
}

func (d *Daemon) buildCheckRequestLocked(item *scheduledItem, now time.Time) (domain.CheckRequest, []string, bool) {
	if item.objectType == domain.ObjectHost {
		cfg, ok := d.hostCfg[item.hostName]
		st, okS := d.hosts[item.hostName]
		if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
			return domain.CheckRequest{}, nil, false
		}
		if !item.forced {
			evalCtx := d.buildFSMEvalContextLocked(now, nil, nil)
			if evalCtx.IsExecutionSuppressed(domain.ObjectHost, cfg.Name, "", now) {
				interval := cfg.CheckInterval
				if interval <= 0 {
					interval = time.Minute
				}
				next := now.Add(interval)
				st.NextCheck = &next
				d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
				return domain.CheckRequest{}, nil, false
			}
			if d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
				next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
				if found {
					d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
				}
				return domain.CheckRequest{}, nil, false
			}
		}

		cmdSpec := cfg.CheckCommand
		var activeMods []string
		if overridden, modName := d.applyCheckModulationsLocked(cfg.CheckModulations, now); modName != "" {
			cmdSpec = overridden
			activeMods = appendUniqueString(activeMods, modName)
		}
		hostCopy := cfg
		if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
			hostCopy.CustomVars = mergedVars
			activeMods = mergeUniqueStrings(activeMods, modNames)
		}
		if len(activeMods) > 0 {
			d.checkActiveMods[item.key] = activeMods
		} else {
			delete(d.checkActiveMods, item.key)
		}

		cmdLine, cmdArgs, okCmd := d.resolveCommandLocked(cmdSpec, &hostCopy, st, nil, nil, "", "", "", "", now)
		if !okCmd {
			if st.ActiveChecksEnabled {
				interval := cfg.RetryInterval
				if interval <= 0 || st.StateType == domain.StateHard {
					interval = cfg.CheckInterval
				}
				if interval <= 0 {
					interval = time.Minute
				}
				next := now.Add(interval)
				st.NextCheck = &next
				d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
			}
			return domain.CheckRequest{}, nil, false
		}
		return domain.CheckRequest{
			ID:          d.nextReqID("chk-"),
			ObjectType:  domain.ObjectHost,
			HostName:    cfg.Name,
			CommandLine: cmdLine,
			CommandArgs: cmdArgs,
			Timeout:     cfg.CheckTimeout,
			ScheduledAt: item.dueAt,
			Realm:       cfg.Realm,
			Scheduler:   d.opts.Name,
		}, activeMods, true
	}

	sKey := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
	cfg, ok := d.svcCfg[sKey]
	st, okS := d.svcs[sKey]
	if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
		return domain.CheckRequest{}, nil, false
	}
	if !item.forced {
		evalCtx := d.buildFSMEvalContextLocked(now, nil, nil)
		if evalCtx.IsExecutionSuppressed(domain.ObjectService, cfg.HostName, cfg.Description, now) {
			interval := cfg.CheckInterval
			if interval <= 0 {
				interval = time.Minute
			}
			next := now.Add(interval)
			st.NextCheck = &next
			d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
			return domain.CheckRequest{}, nil, false
		}
		if d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
			next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
			if found {
				d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
			}
			return domain.CheckRequest{}, nil, false
		}
	}

	cmdSpec := cfg.CheckCommand
	var activeMods []string
	if overridden, modName := d.applyCheckModulationsLocked(cfg.CheckModulations, now); modName != "" {
		cmdSpec = overridden
		activeMods = appendUniqueString(activeMods, modName)
	}

	hCfgCopy := d.hostCfg[cfg.HostName]
	if mergedHostVars, modNames := d.applyMacroModulationsLocked(hCfgCopy.CustomVars, hCfgCopy.MacroModulations, now); len(modNames) > 0 {
		hCfgCopy.CustomVars = mergedHostVars
	}
	svcCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		svcCopy.CustomVars = mergedVars
		activeMods = mergeUniqueStrings(activeMods, modNames)
	}
	if len(activeMods) > 0 {
		d.checkActiveMods[item.key] = activeMods
	} else {
		delete(d.checkActiveMods, item.key)
	}

	hSt := d.hosts[cfg.HostName]
	cmdLine, cmdArgs, okCmd := d.resolveCommandLocked(cmdSpec, &hCfgCopy, hSt, &svcCopy, st, "", "", "", "", now)
	if !okCmd {
		if st.ActiveChecksEnabled && cfg.BPRule == "" {
			interval := cfg.RetryInterval
			if interval <= 0 || st.StateType == domain.StateHard {
				interval = cfg.CheckInterval
			}
			if interval <= 0 {
				interval = time.Minute
			}
			next := now.Add(interval)
			st.NextCheck = &next
			d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
		}
		return domain.CheckRequest{}, nil, false
	}
	return domain.CheckRequest{
		ID:          d.nextReqID("chk-"),
		ObjectType:  domain.ObjectService,
		HostName:    cfg.HostName,
		ServiceDesc: cfg.Description,
		CommandLine: cmdLine,
		CommandArgs: cmdArgs,
		Timeout:     cfg.CheckTimeout,
		ScheduledAt: item.dueAt,
		Realm:       cfg.Realm,
		Scheduler:   d.opts.Name,
	}, activeMods, true
}

// SubmitResults processes check results from Pollers (or passive checks).
// Active check results must match a live lease in d.inflight; stale or unleased active results
// are rejected and counted without mutating state.
func (d *Daemon) SubmitResults(results []domain.CheckResult) {
	if !d.activeAtomic.Load() {
		return
	}
	precomp := d.precomputeCheckResults(results)

	var (
		pending  []pendingBrok
		raised   []*queuedAlert
		outcomes []pendingOutcome
		commit   brokCommit
	)

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	now := d.clk.Now()
	anyStateChanged := false
	var dirtyBPs map[domain.ServiceKey]struct{}
	var executed int64

	for i, res := range results {
		var checkMods []string
		if !res.Passive {
			if res.RequestID == "" {
				d.statStaleResults.Add(1)
				continue
			}
			lease, ok := d.inflight[res.RequestID]
			if !ok {
				d.statStaleResults.Add(1)
				continue
			}
			delete(d.inflight, res.RequestID)
			if lease.heapIdx >= 0 {
				heap.Remove(&d.inflightHeap, lease.heapIdx)
			}
			checkMods = lease.activeMods
		}
		if res.CheckTime.IsZero() {
			res.CheckTime = now
		}
		var pre *precomputedResult
		if i < len(precomp) {
			pre = &precomp[i]
		}
		if applied, stateChanged := d.applyCheckResultLocked(res, pre, checkMods, now, &pending, &raised, &outcomes); applied {
			executed++
			if stateChanged {
				anyStateChanged = true
				d.markDirtyBPsLocked(&dirtyBPs, res.ObjectType, res.HostName, res.ServiceDesc)
			}
		}
	}
	if len(dirtyBPs) > 0 {
		if d.evaluateDirtyBPRulesLocked(dirtyBPs, now, &pending, &raised, &outcomes) {
			anyStateChanged = true
		}
	}
	d.finalizeCheckPipelineLocked(anyStateChanged, outcomes, now, &pending, &raised)
	if executed > 0 {
		d.statChecksExecuted.Add(executed)
	}
	d.syncQueueStatsLocked()
	d.recordRaisedLocked(raised)
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.writeRegister()
}
