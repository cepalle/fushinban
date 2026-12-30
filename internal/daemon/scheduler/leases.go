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
	now := d.clk.Now()
	d.requeueExpiredCheckLeasesLocked(now)

	reqRK := normalizeRealmKey(realm)
	out := make([]domain.CheckRequest, 0, max)
	var skipPending []pendingBrok

	tagOf := func(item *scheduledItem) string {
		if item.objectType == domain.ObjectHost {
			return d.hostCfg[item.hostName].PollerTag
		}
		return d.svcCfg[domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}].PollerTag
	}
	for len(out) < max {
		item := d.popNextDueItemForRealmAndTagsLocked(reqRK, tags, tagOf, now)
		if item == nil {
			break
		}
		delete(d.queuedKeys, item.key)

		req, activeMods, ok := d.buildCheckRequestLocked(item, now, &skipPending)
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
		if n := len(d.inflight); n > d.inflightPeak {
			d.inflightPeak = n
		}
		heap.Push(&d.inflightHeap, lease)
		out = append(out, req)
	}
	d.syncQueueStatsLocked()
	commit := d.beginBrokCommitLocked(skipPending)
	d.mu.Unlock()
	d.finishBrokCommit(commit)
	return out
}

func (d *Daemon) buildCheckRequestLocked(item *scheduledItem, now time.Time, skipPending *[]pendingBrok) (domain.CheckRequest, []string, bool) {
	ps := d.programStatusLocked()
	var localSkip []pendingBrok
	if skipPending == nil {
		skipPending = &localSkip
	}
	if item.objectType == domain.ObjectHost {
		cfg, ok := d.hostCfg[item.hostName]
		st, okS := d.hosts[item.hostName]
		if !ok || !okS || (!item.forced && (!st.ActiveChecksEnabled || !ps.ExecuteHostChecks)) {
			return domain.CheckRequest{}, nil, false
		}
		if d.opts.MaxCheckAge > 0 && !item.forced && !item.dueAt.IsZero() && now.Sub(item.dueAt) > d.opts.MaxCheckAge {
			interval := cfg.CheckInterval
			if interval <= 0 {
				interval = time.Minute
			}
			next := now.Add(interval)
			st.NextCheck = &next
			d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
			d.statStaleResults.Add(1)
			d.logger.Warn("skipping expired queued host check older than max_check_age",
				"host", cfg.Name, "age", now.Sub(item.dueAt), "max_check_age", d.opts.MaxCheckAge)
			return domain.CheckRequest{}, nil, false
		}
		if !item.forced {
			evalCtx := d.buildFSMEvalContextLocked(now, nil, nil)
			if evalCtx.IsExecutionSuppressed(domain.ObjectHost, cfg.Name, "", now) {
				d.applySkipStatusLocked(domain.ObjectHost, cfg.Name, "", d.globalSettings.HostSkipCheckDependencyStatus, now, skipPending)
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
		if cm, okM := d.activeCheckModulationLocked(cfg.CheckModulations, now); okM {
			if cm.CheckCommand != "" {
				cmdSpec = cm.CheckCommand
			}
			if cm.Name != "" {
				activeMods = appendUniqueString(activeMods, cm.Name)
			}
		}
		hostCopy := cfg
		if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
			hostCopy.CustomVars = mergedVars
			activeMods = mergeUniqueStrings(activeMods, modNames)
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
			Env:         d.buildSafeEnvMacrosLocked(&hostCopy, st, nil, nil, nil, "", "", "", now),
			Timeout:     d.effectiveHostCheckTimeoutLocked(cfg),
			ScheduledAt: item.dueAt,
			Realm:       cfg.Realm,
			Scheduler:   d.opts.Name,
		}, activeMods, true
	}

	sKey := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
	cfg, ok := d.svcCfg[sKey]
	st, okS := d.svcs[sKey]
	if !ok || !okS || (!item.forced && (!st.ActiveChecksEnabled || !ps.ExecuteServiceChecks)) {
		return domain.CheckRequest{}, nil, false
	}
	if d.opts.MaxCheckAge > 0 && !item.forced && !item.dueAt.IsZero() && now.Sub(item.dueAt) > d.opts.MaxCheckAge {
		interval := cfg.CheckInterval
		if interval <= 0 {
			interval = time.Minute
		}
		next := now.Add(interval)
		st.NextCheck = &next
		d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
		d.statStaleResults.Add(1)
		d.logger.Warn("skipping expired queued service check older than max_check_age",
			"host", cfg.HostName, "service", cfg.Description, "age", now.Sub(item.dueAt), "max_check_age", d.opts.MaxCheckAge)
		return domain.CheckRequest{}, nil, false
	}
	if !item.forced {
		if d.globalSettings.HostDownDisableServiceChecks != nil && *d.globalSettings.HostDownDisableServiceChecks {
			if hs := d.hosts[cfg.HostName]; hs != nil && hs.State.IsProblem() {
				d.applySkipStatusLocked(domain.ObjectService, cfg.HostName, cfg.Description, d.globalSettings.ServiceSkipCheckHostDownStatus, now, skipPending)
				interval := cfg.CheckInterval
				if interval <= 0 {
					interval = time.Minute
				}
				next := now.Add(interval)
				st.NextCheck = &next
				d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
				return domain.CheckRequest{}, nil, false
			}
		}
		evalCtx := d.buildFSMEvalContextLocked(now, nil, nil)
		if evalCtx.IsServiceParentSuppressed(cfg.HostName, cfg.Description) {
			d.applySkipStatusLocked(domain.ObjectService, cfg.HostName, cfg.Description, d.globalSettings.ServiceSkipCheckParentStatus, now, skipPending)
			interval := cfg.CheckInterval
			if interval <= 0 {
				interval = time.Minute
			}
			next := now.Add(interval)
			st.NextCheck = &next
			d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
			return domain.CheckRequest{}, nil, false
		}
		if evalCtx.IsExecutionSuppressed(domain.ObjectService, cfg.HostName, cfg.Description, now) {
			d.applySkipStatusLocked(domain.ObjectService, cfg.HostName, cfg.Description, d.globalSettings.ServiceSkipCheckDependencyStatus, now, skipPending)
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
	if cm, okM := d.activeCheckModulationLocked(cfg.CheckModulations, now); okM {
		if cm.CheckCommand != "" {
			cmdSpec = cm.CheckCommand
		}
		if cm.Name != "" {
			activeMods = appendUniqueString(activeMods, cm.Name)
		}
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
		Env:         d.buildSafeEnvMacrosLocked(&hCfgCopy, hSt, &svcCopy, st, nil, "", "", "", now),
		Timeout:     d.effectiveSvcCheckTimeoutLocked(cfg),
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
		} else {
			ps := d.programStatusLocked()
			if res.ObjectType == domain.ObjectHost {
				if st := d.hosts[res.HostName]; !ps.AcceptPassiveHostChecks || (st != nil && !st.PassiveChecksEnabled) {
					d.statStaleResults.Add(1)
					continue
				}
			} else {
				key := domain.ServiceKey{HostName: res.HostName, Description: res.ServiceDesc}
				if st := d.svcs[key]; !ps.AcceptPassiveServiceChecks || (st != nil && !st.PassiveChecksEnabled) {
					d.statStaleResults.Add(1)
					continue
				}
			}
		}
		if res.CheckTime.IsZero() {
			res.CheckTime = now
		} else if d.opts.MaxCheckAge > 0 && !res.Passive && now.Sub(res.CheckTime) > d.opts.MaxCheckAge {
			d.statStaleResults.Add(1)
			if res.ObjectType == domain.ObjectHost {
				if cfg, ok := d.hostCfg[res.HostName]; ok {
					if st := d.hosts[res.HostName]; st != nil && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
						interval := cfg.CheckInterval
						if interval <= 0 {
							interval = time.Minute
						}
						next := now.Add(interval)
						st.NextCheck = &next
						d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
					}
				}
			} else {
				sk := domain.ServiceKey{HostName: res.HostName, Description: res.ServiceDesc}
				if cfg, ok := d.svcCfg[sk]; ok && cfg.BPRule == "" {
					if st := d.svcs[sk]; st != nil && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
						interval := cfg.CheckInterval
						if interval <= 0 {
							interval = time.Minute
						}
						next := now.Add(interval)
						st.NextCheck = &next
						d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
					}
				}
			}
			d.logger.Warn("dropping stale check result older than max_check_age",
				"host", res.HostName, "service", res.ServiceDesc, "age", now.Sub(res.CheckTime), "max_check_age", d.opts.MaxCheckAge)
			continue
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
	shedLogs := d.collectShedAlertLogsLocked(raised)
	d.recordRaisedLocked(raised)
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.logShedAlerts(shedLogs)
	d.finishBrokCommit(commit)
	d.writeRegister()
}
