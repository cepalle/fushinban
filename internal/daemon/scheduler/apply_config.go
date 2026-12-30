// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
	"github.com/cepalle/shinken-go/internal/trigger"
)

// ApplyConfig loads a RealmConfigSlice while preserving existing runtime state across reloads.
// Serialized via configMu with monotonic LeaderEpoch/SchedulerEpoch fencing, 2-phase ordered drain,
// and fail-closed multi-Broker retention hydration for cold starts, failovers, and rebalances.
func (d *Daemon) ApplyConfig(req rpc.PushConfigRequest) error {
	return d.applyConfig(d.baseContext(), req)
}

func (d *Daemon) applyConfig(ctx context.Context, req rpc.PushConfigRequest) error {
	d.configMu.Lock()
	defer d.configMu.Unlock()

	curLeader := d.leaderEpoch.Load()
	curSched := d.schedulerEpoch.Load()
	if req.LeaderEpoch < curLeader || req.SchedulerEpoch < curSched {
		return fmt.Errorf("%w: received leader=%d scheduler=%d, current leader=%d scheduler=%d",
			ErrStaleEpoch, req.LeaderEpoch, req.SchedulerEpoch, curLeader, curSched)
	}

	if req.LeaderEpoch > 0 {
		d.watchdogArmed.Store(true)
	}
	d.touchArbiterContact()

	// Demotion path (Phase 1 drain keeps GET /rpc/broks serving remaining buffered broks;
	// Phase 2 clears draining and completes demotion).
	if !req.Active {
		d.mu.Lock()
		d.applyDemotionLocked(req, curLeader, curSched)
		d.mu.Unlock()
		if d.register != nil {
			// The successor reads the register next: have it find the alerts still to be sent.
			fctx, cancel := context.WithTimeout(ctx, registerStopTimeout)
			d.register.flush(fctx)
			cancel()
		}
		return nil
	}

	// Inspect current ownership under d.mu to determine which hosts need retention hydration.
	// Surviving active schedulers NEVER overwrite live state on already-owned hosts during peer failover.
	d.mu.Lock()
	wasActive := d.active
	fullHydrate, allSliceHosts, hostsToHydrate, newlyAcquiredHosts := d.planHydrationHostsLocked(req)
	d.mu.Unlock()

	// Fetch retention OUTSIDE d.mu across ALL configured Brokers; FAIL CLOSED if all fail.
	hydrated, err := d.fetchRetentionFromBrokers(ctx, req, fullHydrate, hostsToHydrate)
	if err != nil {
		return err
	}

	taken, err := d.takeOverAlerts(ctx, req, allSliceHosts, hostsToHydrate)
	if err != nil {
		return err
	}
	if len(taken.regained) > 0 {
		d.logger.Info("another scheduler handled some hosts in the meantime, reloading their state", "hosts", len(taken.regained))
		hostsToHydrate = append(hostsToHydrate, taken.regained...)
		for _, h := range taken.regained {
			newlyAcquiredHosts[h] = true
		}
		if hydrated, err = d.fetchRetentionFromBrokers(ctx, req, fullHydrate, hostsToHydrate); err != nil {
			return err
		}
	}
	compiledTrigs := d.compileSliceTriggers(req.Slice)
	brokerURLs := collectBrokerURLs(req.Peers)
	d.setBrokerURLs(brokerURLs)
	d.prefetchRetentionDicts(ctx, brokerURLs, hydrated)
	retHostPre, retSvcPre, takenHostPre, takenSvcPre := d.precomputeRetentionOutputs(hydrated, &taken)

	var commit brokCommit
	d.mu.Lock()
	d.brokerURLs = brokerURLs

	if req.HeartbeatLeaseTTL > 0 {
		d.heartbeatLeaseTTLNano.Store(int64(req.HeartbeatLeaseTTL))
		d.watchdogArmed.Store(true)
	}
	if req.LeaderEpoch > curLeader {
		d.leaderEpoch.Store(req.LeaderEpoch)
	}
	if req.SchedulerEpoch > curSched {
		d.schedulerEpoch.Store(req.SchedulerEpoch)
	}
	d.draining.Store(false)
	d.alone = req.SoleScheduler
	if !wasActive {
		d.activeGen.Add(1)
	}
	d.active = true
	d.activeAtomic.Store(true)
	d.touchArbiterContact()

	if req.Slice == nil {
		if req.ConfigHash != "" {
			d.configHash = req.ConfigHash
			d.configHashVal.Store(req.ConfigHash)
		}
		d.mu.Unlock()
		if len(brokerURLs) > 0 {
			d.triggerDictSync()
		}
		return nil
	}

	slice := req.Slice
	now := d.clk.Now()
	if !wasActive || d.activatedAt.IsZero() {
		d.activatedAt = now
	}

	d.owned = taken.ownership
	d.disowned = false
	d.forgetHostsLocked(taken.regained)
	retainedHosts, retainedSvcs := indexRetainedStatuses(hydrated)

	d.configHash = req.ConfigHash
	d.configHashVal.Store(req.ConfigHash)
	d.applySliceMetadataLocked(slice, compiledTrigs)

	newHostCfg, newHosts, newSvcCfg, newSvcs, newBPs := d.applySliceHostsAndServicesLocked(slice, fullHydrate, retainedHosts, retainedSvcs, &taken, retHostPre, retSvcPre, takenHostPre, takenSvcPre, now)

	// Always prune dropped hosts' downtimes/acks/comments and compacted outputs on reload.
	d.pruneCompactedOutputsLocked(newHostCfg, newSvcCfg)
	if !fullHydrate {
		d.pruneDroppedObjectsLocked(newHostCfg)
	}
	if hydrated != nil {
		d.applyHydratedRetentionLocked(hydrated, fullHydrate, newlyAcquiredHosts, newHostCfg, newHosts, newSvcs, now)
	}

	d.hostCfg = newHostCfg
	d.hosts = newHosts
	d.svcCfg = newSvcCfg
	d.svcs = newSvcs
	d.bpASTs = newBPs
	d.syncOutputMetaLocked(newHostCfg, newSvcCfg)

	d.rebuildFreshnessIndexLocked(newHostCfg, newSvcCfg)
	d.rebuildActiveDowntimeIndexLocked()
	d.rebuildGraphLocked()
	if hydrated != nil {
		graph.AnalyzeAt(d.depGraph, d.hosts, d.svcs, d.periods, now)
	}

	d.reconcileCheckScheduleLocked(slice, fullHydrate, now)

	d.alerts.retainHosts(func(host string) bool { _, ok := newHostCfg[host]; return ok })
	d.queueRecordedAlertsLocked(taken.pending, nil)

	d.statHostCount.Store(int64(len(d.hosts)))
	d.statServiceCount.Store(int64(len(d.svcs)))
	d.syncQueueStatsLocked()

	pending := []pendingBrok{{
		typ:      domain.BrokInitialSync,
		ts:       now,
		initSync: d.buildInitialSyncSnapshotLocked(),
	}}
	for i := range d.recovered {
		d.reportUnconfirmedLocked(&d.recovered[i], store.OutboxOwnerLostReason, now, &pending)
	}
	d.recovered = nil
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	if len(brokerURLs) > 0 {
		d.triggerDictSync()
	}
	return nil
}

func (d *Daemon) applyDemotionLocked(req rpc.PushConfigRequest, curLeader, curSched int64) {
	if req.HeartbeatLeaseTTL > 0 {
		d.heartbeatLeaseTTLNano.Store(int64(req.HeartbeatLeaseTTL))
		d.watchdogArmed.Store(true)
	}
	if req.LeaderEpoch > curLeader {
		d.leaderEpoch.Store(req.LeaderEpoch)
	}
	if req.SchedulerEpoch > curSched {
		d.schedulerEpoch.Store(req.SchedulerEpoch)
	}
	if req.ConfigHash != "" {
		d.configHash = req.ConfigHash
		d.configHashVal.Store(req.ConfigHash)
	}
	d.draining.Store(req.Drain)
	d.demoteLocked()
}

func (d *Daemon) planHydrationHostsLocked(req rpc.PushConfigRequest) (fullHydrate bool, allSliceHosts, hostsToHydrate []string, newlyAcquiredHosts map[string]bool) {
	fullHydrate = !d.active || len(d.hosts) == 0
	newlyAcquiredHosts = make(map[string]bool)
	if req.Slice == nil {
		return fullHydrate, nil, nil, newlyAcquiredHosts
	}
	allSliceHosts = make([]string, len(req.Slice.Hosts))
	for i, h := range req.Slice.Hosts {
		allSliceHosts[i] = h.Name
	}
	if fullHydrate {
		hostsToHydrate = make([]string, len(req.Slice.Hosts))
		for i, h := range req.Slice.Hosts {
			hostsToHydrate[i] = h.Name
			newlyAcquiredHosts[h.Name] = true
		}
		return fullHydrate, allSliceHosts, hostsToHydrate, newlyAcquiredHosts
	}
	for _, h := range req.Slice.Hosts {
		if _, existed := d.hosts[h.Name]; !existed {
			hostsToHydrate = append(hostsToHydrate, h.Name)
			newlyAcquiredHosts[h.Name] = true
		}
	}
	return fullHydrate, allSliceHosts, hostsToHydrate, newlyAcquiredHosts
}

func (d *Daemon) compileSliceTriggers(slice *domain.RealmConfigSlice) map[string]*trigger.CompiledTrigger {
	if slice == nil {
		return nil
	}
	compiledTrigs := make(map[string]*trigger.CompiledTrigger, len(slice.Triggers))
	for _, tr := range slice.Triggers {
		ct, err := trigger.Compile(tr)
		if err != nil {
			d.logger.Warn("ignoring invalid trigger", "trigger", tr.Name, "err", err)
			continue
		}
		compiledTrigs[tr.Name] = ct
	}
	return compiledTrigs
}

func indexRetainedStatuses(hydrated *domain.RetentionSnapshot) (map[string]*domain.HostStatus, map[domain.ServiceKey]*domain.ServiceStatus) {
	if hydrated == nil {
		return nil, nil
	}
	retainedHosts := make(map[string]*domain.HostStatus, len(hydrated.Hosts))
	for i := range hydrated.Hosts {
		h := hydrated.Hosts[i].Clone()
		retainedHosts[h.Name] = h
	}
	retainedSvcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(hydrated.Services))
	for i := range hydrated.Services {
		s := hydrated.Services[i].Clone()
		retainedSvcs[s.Key()] = s
	}
	return retainedHosts, retainedSvcs
}

func (d *Daemon) applySliceMetadataLocked(slice *domain.RealmConfigSlice, compiledTrigs map[string]*trigger.CompiledTrigger) {
	d.userMacros = domain.CloneStringMap(slice.UserMacros)
	d.commands = make(map[string]domain.Command, len(slice.Commands))
	d.compiledCmds = make(map[string]*macro.CompiledCommand, len(slice.Commands))
	for _, c := range slice.Commands {
		d.commands[c.Name] = c
		if cc, err := macro.CompileCommand(c.CommandLine); err == nil {
			d.compiledCmds[c.Name] = cc
		}
	}
	d.contacts = make(map[string]domain.Contact, len(slice.Contacts))
	for _, c := range slice.Contacts {
		d.contacts[c.Name] = c.Clone()
	}
	d.contactGrps = make(map[string]domain.ContactGroup, len(slice.ContactGroups))
	d.contactGrpPtrs = make(map[string]*domain.ContactGroup, len(slice.ContactGroups))
	for _, cg := range slice.ContactGroups {
		cloned := cg.Clone()
		d.contactGrps[cloned.Name] = cloned
		cgCopy := cloned
		d.contactGrpPtrs[cloned.Name] = &cgCopy
	}
	d.notificationWays = make(map[string]domain.NotificationWay, len(slice.NotificationWays))
	for _, nw := range slice.NotificationWays {
		d.notificationWays[nw.Name] = nw.Clone()
	}
	d.triggers = make(map[string]domain.Trigger, len(slice.Triggers))
	for _, tr := range slice.Triggers {
		d.triggers[tr.Name] = tr
	}
	d.compiledTriggers = compiledTrigs
	d.periods = timeperiod.NewEvaluator(slice.TimePeriods)

	d.hostDeps = make([]domain.HostDependency, len(slice.HostDependencies))
	d.hostDepsByDep = make(map[string][]domain.HostDependency, len(slice.HostDependencies))
	for i, dep := range slice.HostDependencies {
		cp := dep.Clone()
		d.hostDeps[i] = cp
		d.hostDepsByDep[cp.DependentHostName] = append(d.hostDepsByDep[cp.DependentHostName], cp)
	}
	d.svcDeps = make([]domain.ServiceDependency, len(slice.ServiceDependencies))
	d.svcDepsByDep = make(map[domain.ServiceKey][]domain.ServiceDependency, len(slice.ServiceDependencies))
	for i, dep := range slice.ServiceDependencies {
		cp := dep.Clone()
		d.svcDeps[i] = cp
		k := domain.ServiceKey{HostName: cp.DependentHostName, Description: cp.DependentServiceDescription}
		d.svcDepsByDep[k] = append(d.svcDepsByDep[k], cp)
	}

	d.hostEscs = make(map[string][]domain.HostEscalation)
	for _, he := range slice.HostEscalations {
		d.hostEscs[he.HostName] = append(d.hostEscs[he.HostName], he.Clone())
	}
	d.svcEscs = make(map[domain.ServiceKey][]domain.ServiceEscalation)
	for _, se := range slice.ServiceEscalations {
		k := domain.ServiceKey{HostName: se.HostName, Description: se.ServiceDescription}
		d.svcEscs[k] = append(d.svcEscs[k], se.Clone())
	}

	d.checkMods = make(map[string]domain.CheckModulation, len(slice.CheckModulations))
	for _, m := range slice.CheckModulations {
		d.checkMods[m.Name] = m
	}
	d.resultMods = make(map[string]domain.ResultModulation, len(slice.ResultModulations))
	for _, m := range slice.ResultModulations {
		d.resultMods[m.Name] = m.Clone()
	}
	d.biMods = make(map[string]domain.BusinessImpactModulation, len(slice.BIModulations))
	for _, m := range slice.BIModulations {
		d.biMods[m.Name] = m
	}
	d.macroMods = make(map[string]domain.MacroModulation, len(slice.MacroModulations))
	for _, m := range slice.MacroModulations {
		d.macroMods[m.Name] = m.Clone()
	}
}

func (d *Daemon) applySliceHostsAndServicesLocked(
	slice *domain.RealmConfigSlice,
	fullHydrate bool,
	retainedHosts map[string]*domain.HostStatus,
	retainedSvcs map[domain.ServiceKey]*domain.ServiceStatus,
	recorded *takeover,
	retHostPre map[string]precomputedResult,
	retSvcPre map[domain.ServiceKey]precomputedResult,
	takenHostPre map[string]precomputedResult,
	takenSvcPre map[domain.ServiceKey]precomputedResult,
	now time.Time,
) (
	map[string]domain.Host,
	map[string]*domain.HostStatus,
	map[domain.ServiceKey]domain.Service,
	map[domain.ServiceKey]*domain.ServiceStatus,
	map[domain.ServiceKey]bprule.Node,
) {
	newHostCfg := make(map[string]domain.Host, len(slice.Hosts))
	newHosts := make(map[string]*domain.HostStatus, len(slice.Hosts))
	for _, rawH := range slice.Hosts {
		h := rawH.Clone()
		newHostCfg[h.Name] = h
		if existing, ok := d.hosts[h.Name]; ok {
			existing.Alias = h.Alias
			existing.Address = h.Address
			existing.Realm = h.Realm
			existing.HostGroups = domain.CloneStrings(h.HostGroups)
			existing.Parents = domain.CloneStrings(h.Parents)
			existing.MaxAttempts = h.MaxCheckAttempts
			existing.BusinessImpact = h.BusinessImpact
			existing.CheckCommand = h.CheckCommand
			existing.EventHandler = h.EventHandler
			existing.EventHandlerEnabled = h.EventHandlerEnabled
			existing.Notes = h.Notes
			existing.NotesURL = h.NotesURL
			existing.ActionURL = h.ActionURL
			existing.IconImage = h.IconImage
			existing.IconImageAlt = h.IconImageAlt
			existing.Coords2D = h.Coords2D
			existing.CustomVars = domain.CloneStringMap(h.CustomVars)
			existing.SchedulerName = d.opts.Name
			restored := existing.UpdatedAt
			existing.UpdatedAt = now
			if fullHydrate {
				if rh, okR := retainedHosts[h.Name]; okR {
					applyRetainedHostFields(existing, rh)
					if pre, okP := retHostPre[h.Name]; okP {
						d.storeHostOutputsLocked(h.Name, existing, &pre, false)
					} else {
						d.clearHostOutputsLocked(h.Name)
					}
					restored = rh.UpdatedAt
				}
			}
			if snap := recorded.hosts[h.Name]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedHostFields(existing, snap)
				if pre, okP := takenHostPre[h.Name]; okP {
					d.storeHostOutputsLocked(h.Name, existing, &pre, false)
				} else {
					d.clearHostOutputsLocked(h.Name)
				}
			}
			newHosts[h.Name] = existing
		} else {
			st := &domain.HostStatus{
				Name:                    h.Name,
				Alias:                   h.Alias,
				Address:                 h.Address,
				Realm:                   h.Realm,
				HostGroups:              domain.CloneStrings(h.HostGroups),
				Parents:                 domain.CloneStrings(h.Parents),
				State:                   domain.HostPending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.HostPending,
				MaxAttempts:             h.MaxCheckAttempts,
				Output:                  "PENDING - waiting for initial check",
				ActiveChecksEnabled:     h.ActiveChecksEnabled,
				PassiveChecksEnabled:    h.PassiveChecksEnabled,
				NotificationsEnabled:    h.NotificationsEnabled,
				BusinessImpact:          h.BusinessImpact,
				EffectiveBusinessImpact: h.BusinessImpact,
				CheckCommand:            h.CheckCommand,
				EventHandler:            h.EventHandler,
				EventHandlerEnabled:     h.EventHandlerEnabled,
				Notes:                   h.Notes,
				NotesURL:                h.NotesURL,
				ActionURL:               h.ActionURL,
				IconImage:               h.IconImage,
				IconImageAlt:            h.IconImageAlt,
				Coords2D:                h.Coords2D,
				SchedulerName:           d.opts.Name,
				CustomVars:              domain.CloneStringMap(h.CustomVars),
				UpdatedAt:               now,
			}
			fsm.ApplyInitialHostState(st, h)
			d.clearHostOutputsLocked(h.Name)
			var restored time.Time
			if rh, okR := retainedHosts[h.Name]; okR {
				applyRetainedHostFields(st, rh)
				if pre, okP := retHostPre[h.Name]; okP {
					d.storeHostOutputsLocked(h.Name, st, &pre, false)
				}
				restored = rh.UpdatedAt
			}
			if snap := recorded.hosts[h.Name]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedHostFields(st, snap)
				if pre, okP := takenHostPre[h.Name]; okP {
					d.storeHostOutputsLocked(h.Name, st, &pre, false)
				} else {
					d.clearHostOutputsLocked(h.Name)
				}
			}
			newHosts[h.Name] = st
		}
	}

	newSvcCfg := make(map[domain.ServiceKey]domain.Service, len(slice.Services))
	newSvcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(slice.Services))
	newBPs := make(map[domain.ServiceKey]bprule.Node)
	for _, rawS := range slice.Services {
		s := rawS.Clone()
		k := s.Key()
		newSvcCfg[k] = s
		if s.BPRule != "" {
			if ast, err := bprule.Parse(s.BPRule); err == nil {
				newBPs[k] = ast
			}
		}
		if existing, ok := d.svcs[k]; ok {
			existing.DisplayName = s.DisplayName
			existing.Realm = s.Realm
			existing.ServiceGroups = domain.CloneStrings(s.ServiceGroups)
			existing.MaxAttempts = s.MaxCheckAttempts
			existing.BusinessImpact = s.BusinessImpact
			existing.BPRule = s.BPRule
			existing.CheckCommand = s.CheckCommand
			existing.EventHandler = s.EventHandler
			existing.EventHandlerEnabled = s.EventHandlerEnabled
			existing.Notes = s.Notes
			existing.NotesURL = s.NotesURL
			existing.ActionURL = s.ActionURL
			existing.IconImage = s.IconImage
			existing.IconImageAlt = s.IconImageAlt
			existing.Coords2D = s.Coords2D
			existing.CustomVars = domain.CloneStringMap(s.CustomVars)
			existing.SchedulerName = d.opts.Name
			restored := existing.UpdatedAt
			existing.UpdatedAt = now
			if fullHydrate {
				if rs, okR := retainedSvcs[k]; okR {
					applyRetainedServiceFields(existing, rs)
					if pre, okP := retSvcPre[k]; okP {
						d.storeSvcOutputsLocked(k, existing, &pre, false)
					} else {
						d.clearSvcOutputsLocked(k)
					}
					restored = rs.UpdatedAt
				}
			}
			if snap := recorded.services[k]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedServiceFields(existing, snap)
				if pre, okP := takenSvcPre[k]; okP {
					d.storeSvcOutputsLocked(k, existing, &pre, false)
				} else {
					d.clearSvcOutputsLocked(k)
				}
			}
			newSvcs[k] = existing
		} else {
			st := &domain.ServiceStatus{
				HostName:                s.HostName,
				Description:             s.Description,
				DisplayName:             s.DisplayName,
				Realm:                   s.Realm,
				ServiceGroups:           domain.CloneStrings(s.ServiceGroups),
				State:                   domain.ServicePending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.ServicePending,
				MaxAttempts:             s.MaxCheckAttempts,
				Output:                  "PENDING - waiting for initial check",
				ActiveChecksEnabled:     s.ActiveChecksEnabled,
				PassiveChecksEnabled:    s.PassiveChecksEnabled,
				NotificationsEnabled:    s.NotificationsEnabled,
				BusinessImpact:          s.BusinessImpact,
				EffectiveBusinessImpact: s.BusinessImpact,
				BPRule:                  s.BPRule,
				CheckCommand:            s.CheckCommand,
				EventHandler:            s.EventHandler,
				EventHandlerEnabled:     s.EventHandlerEnabled,
				Notes:                   s.Notes,
				NotesURL:                s.NotesURL,
				ActionURL:               s.ActionURL,
				IconImage:               s.IconImage,
				IconImageAlt:            s.IconImageAlt,
				Coords2D:                s.Coords2D,
				SchedulerName:           d.opts.Name,
				CustomVars:              domain.CloneStringMap(s.CustomVars),
				UpdatedAt:               now,
			}
			fsm.ApplyInitialServiceState(st, s)
			d.clearSvcOutputsLocked(k)
			var restored time.Time
			if rs, okR := retainedSvcs[k]; okR {
				applyRetainedServiceFields(st, rs)
				if pre, okP := retSvcPre[k]; okP {
					d.storeSvcOutputsLocked(k, st, &pre, false)
				}
				restored = rs.UpdatedAt
			}
			if snap := recorded.services[k]; snap != nil && newerSnapshot(snap.UpdatedAt, restored) {
				applyRetainedServiceFields(st, snap)
				if pre, okP := takenSvcPre[k]; okP {
					d.storeSvcOutputsLocked(k, st, &pre, false)
				} else {
					d.clearSvcOutputsLocked(k)
				}
			}
			newSvcs[k] = st
		}
	}
	return newHostCfg, newHosts, newSvcCfg, newSvcs, newBPs
}

// forgetHostsLocked drops what is known about hosts, as if they had never been assigned.
func (d *Daemon) forgetHostsLocked(hosts []string) {
	if len(hosts) == 0 {
		return
	}
	forget := stringSet(hosts)
	kept := make(map[string]domain.Host, len(d.hosts))
	for name := range d.hosts {
		if forget[name] {
			delete(d.hosts, name)
			continue
		}
		kept[name] = domain.Host{}
	}
	for k := range d.svcs {
		if forget[k.HostName] {
			delete(d.svcs, k)
		}
	}
	d.forgetHostOutputsLocked(forget)
	d.pruneDroppedObjectsLocked(kept)
	d.alerts.retainHosts(func(host string) bool { return !forget[host] })
}

func (d *Daemon) pruneDroppedObjectsLocked(newHostCfg map[string]domain.Host) {
	for id, dt := range d.downtimes {
		if _, ok := newHostCfg[dt.HostName]; !ok {
			delete(d.downtimes, id)
		}
	}
	for id, ack := range d.acks {
		if _, ok := newHostCfg[ack.HostName]; !ok {
			d.deleteAckLocked(id)
		}
	}
	for id, c := range d.comments {
		if _, ok := newHostCfg[c.HostName]; !ok {
			delete(d.comments, id)
		}
	}
}

func (d *Daemon) applyHydratedRetentionLocked(
	hydrated *domain.RetentionSnapshot,
	fullHydrate bool,
	newlyAcquiredHosts map[string]bool,
	newHostCfg map[string]domain.Host,
	newHosts map[string]*domain.HostStatus,
	newSvcs map[domain.ServiceKey]*domain.ServiceStatus,
	now time.Time,
) {
	if fullHydrate {
		d.downtimes = make(map[string]domain.Downtime, len(hydrated.Downtimes))
		d.acks = make(map[string]domain.Acknowledgement, len(hydrated.Acknowledgements))
		d.acksByObj = make(map[checkKey]map[string]struct{}, len(hydrated.Acknowledgements))
		d.comments = make(map[string]domain.Comment, len(hydrated.Comments))
		d.contactDowntimes = make(map[string]domain.ContactDowntime, len(hydrated.ContactDowntimes))
	}

	hostDTDepth := make(map[string]int)
	svcDTDepth := make(map[domain.ServiceKey]int)
	for _, dt := range hydrated.Downtimes {
		if dt.Cancelled {
			continue
		}
		if _, ok := newHostCfg[dt.HostName]; !ok {
			continue
		}
		if !fullHydrate && !newlyAcquiredHosts[dt.HostName] {
			continue
		}
		// Compute active window strictly from now instead of trusting stale dt.Active.
		dt.Active = !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		d.downtimes[dt.ID] = dt
		if dt.Active {
			if dt.ObjectType == domain.ObjectHost {
				hostDTDepth[dt.HostName]++
			} else {
				svcDTDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
			}
		}
	}
	for name, depth := range hostDTDepth {
		if st, ok := newHosts[name]; ok && depth > st.DowntimeDepth {
			st.DowntimeDepth = depth
			st.InDowntime = true
		}
	}
	for k, depth := range svcDTDepth {
		if st, ok := newSvcs[k]; ok && depth > st.DowntimeDepth {
			st.DowntimeDepth = depth
			st.InDowntime = true
		}
	}
	for _, ack := range hydrated.Acknowledgements {
		if !ack.Active {
			continue
		}
		if _, ok := newHostCfg[ack.HostName]; !ok {
			continue
		}
		if !fullHydrate && !newlyAcquiredHosts[ack.HostName] {
			continue
		}
		d.putAckLocked(ack)
		if ack.ObjectType == domain.ObjectHost {
			if st, ok := newHosts[ack.HostName]; ok {
				st.Acknowledged = true
			}
		} else {
			if st, ok := newSvcs[domain.ServiceKey{HostName: ack.HostName, Description: ack.ServiceDesc}]; ok {
				st.Acknowledged = true
			}
		}
	}
	for _, c := range hydrated.Comments {
		if _, ok := newHostCfg[c.HostName]; !ok {
			continue
		}
		if !fullHydrate && !newlyAcquiredHosts[c.HostName] {
			continue
		}
		d.comments[c.ID] = c
	}
	for _, cd := range hydrated.ContactDowntimes {
		if cd.Cancelled {
			continue
		}
		cd.Active = !now.Before(cd.StartTime) && now.Before(cd.EndTime)
		d.contactDowntimes[cd.ID] = cd
	}
}

func (d *Daemon) rebuildFreshnessIndexLocked(newHostCfg map[string]domain.Host, newSvcCfg map[domain.ServiceKey]domain.Service) {
	var freshHosts []string
	var freshSvcs []domain.ServiceKey
	activeFreshKeys := make(map[checkKey]struct{})
	for name, h := range newHostCfg {
		if h.CheckFreshness && h.FreshnessThreshold > 0 && h.CheckCommand != "" {
			freshHosts = append(freshHosts, name)
			activeFreshKeys[makeCheckKey(domain.ObjectHost, name, "")] = struct{}{}
		}
	}
	sort.Strings(freshHosts)
	for k, s := range newSvcCfg {
		if s.CheckFreshness && s.FreshnessThreshold > 0 && s.CheckCommand != "" && s.BPRule == "" {
			freshSvcs = append(freshSvcs, k)
			activeFreshKeys[makeCheckKey(domain.ObjectService, k.HostName, k.Description)] = struct{}{}
		}
	}
	sort.Slice(freshSvcs, func(i, j int) bool {
		if freshSvcs[i].HostName != freshSvcs[j].HostName {
			return freshSvcs[i].HostName < freshSvcs[j].HostName
		}
		return freshSvcs[i].Description < freshSvcs[j].Description
	})
	d.freshHosts = freshHosts
	d.freshSvcs = freshSvcs
	for key := range d.lastFreshnessTrigger {
		if _, ok := activeFreshKeys[key]; !ok {
			delete(d.lastFreshnessTrigger, key)
		}
	}
}

func (d *Daemon) reconcileCheckScheduleLocked(slice *domain.RealmConfigSlice, fullHydrate bool, now time.Time) {
	if fullHydrate {
		d.checkQueue = newCheckQueue()

		idx := 0
		total := len(slice.Hosts) + len(slice.Services)
		spread := func(i int) time.Duration {
			if total <= 1 {
				return 0
			}
			return time.Duration(i) * defaultStartupSpread / time.Duration(total)
		}
		for _, h := range slice.Hosts {
			st := d.hosts[h.Name]
			if st.ActiveChecksEnabled && h.CheckCommand != "" {
				due := now.Add(spread(idx))
				idx++
				d.scheduleItemLocked(domain.ObjectHost, h.Name, "", h.Realm, due, false)
				st.NextCheck = &due
			}
		}
		for _, s := range slice.Services {
			if s.BPRule != "" {
				continue
			}
			st := d.svcs[s.Key()]
			if st.ActiveChecksEnabled && s.CheckCommand != "" {
				due := now.Add(spread(idx))
				idx++
				d.scheduleItemLocked(domain.ObjectService, s.HostName, s.Description, s.Realm, due, false)
				st.NextCheck = &due
			}
		}
		return
	}

	// Reload/rebalance while active: preserve existing NextCheck and keep in-flight checks intact.
	inflightKeys := make(map[checkKey]struct{}, len(d.inflight))
	for _, lease := range d.inflight {
		inflightKeys[makeCheckKey(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc)] = struct{}{}
	}

	for key, item := range d.queuedKeys {
		keep := false
		if item.objectType == domain.ObjectHost {
			if cfg, ok := d.hostCfg[item.hostName]; ok {
				if st, okS := d.hosts[item.hostName]; okS && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
					keep = true
				}
			}
		} else {
			sk := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
			if cfg, ok := d.svcCfg[sk]; ok && cfg.BPRule == "" {
				if st, okS := d.svcs[sk]; okS && st.ActiveChecksEnabled && cfg.CheckCommand != "" {
					keep = true
				}
			}
		}
		if !keep {
			d.removeScheduledItemLocked(key)
		}
	}

	var needSchedule []scheduledItem
	for _, h := range slice.Hosts {
		st := d.hosts[h.Name]
		if !st.ActiveChecksEnabled || h.CheckCommand == "" {
			continue
		}
		key := makeCheckKey(domain.ObjectHost, h.Name, "")
		if existing, ok := d.queuedKeys[key]; ok {
			d.updateItemRealmLocked(existing, h.Realm)
			continue
		}
		if _, flying := inflightKeys[key]; flying {
			continue
		}
		if st.NextCheck != nil && !st.NextCheck.IsZero() {
			due := *st.NextCheck
			d.scheduleItemLocked(domain.ObjectHost, h.Name, "", h.Realm, due, false)
			continue
		}
		needSchedule = append(needSchedule, scheduledItem{objectType: domain.ObjectHost, hostName: h.Name, realm: h.Realm})
	}
	for _, s := range slice.Services {
		if s.BPRule != "" {
			continue
		}
		st := d.svcs[s.Key()]
		if !st.ActiveChecksEnabled || s.CheckCommand == "" {
			continue
		}
		key := makeCheckKey(domain.ObjectService, s.HostName, s.Description)
		if existing, ok := d.queuedKeys[key]; ok {
			d.updateItemRealmLocked(existing, s.Realm)
			continue
		}
		if _, flying := inflightKeys[key]; flying {
			continue
		}
		if st.NextCheck != nil && !st.NextCheck.IsZero() {
			due := *st.NextCheck
			d.scheduleItemLocked(domain.ObjectService, s.HostName, s.Description, s.Realm, due, false)
			continue
		}
		needSchedule = append(needSchedule, scheduledItem{objectType: domain.ObjectService, hostName: s.HostName, svcDesc: s.Description, realm: s.Realm})
	}

	totalNew := len(needSchedule)
	for i, it := range needSchedule {
		var offset time.Duration
		if totalNew > 1 {
			offset = time.Duration(i) * defaultStartupSpread / time.Duration(totalNew)
		}
		due := now.Add(offset)
		d.scheduleItemLocked(it.objectType, it.hostName, it.svcDesc, it.realm, due, false)
		if it.objectType == domain.ObjectHost {
			if st, ok := d.hosts[it.hostName]; ok {
				st.NextCheck = &due
			}
		} else {
			if st, ok := d.svcs[domain.ServiceKey{HostName: it.hostName, Description: it.svcDesc}]; ok {
				st.NextCheck = &due
			}
		}
	}
}

func (d *Daemon) rebuildActiveDowntimeIndexLocked() {
	d.activeHostDowntimes = make(map[string]int)
	d.activeSvcDowntimes = make(map[domain.ServiceKey]int)
	for name, h := range d.hosts {
		if h.InDowntime || h.DowntimeDepth > 0 {
			d.activeHostDowntimes[name] = h.DowntimeDepth
		}
	}
	for k, s := range d.svcs {
		if s.InDowntime || s.DowntimeDepth > 0 {
			d.activeSvcDowntimes[k] = s.DowntimeDepth
		}
	}
	for _, dt := range d.downtimes {
		if dt.Cancelled {
			continue
		}
		if dt.ObjectType == domain.ObjectHost {
			if _, ok := d.activeHostDowntimes[dt.HostName]; !ok && dt.Active {
				d.activeHostDowntimes[dt.HostName] = 1
			}
		} else {
			k := domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}
			if _, ok := d.activeSvcDowntimes[k]; !ok && dt.Active {
				d.activeSvcDowntimes[k] = 1
			}
		}
	}
	d.hasActiveDowntime = len(d.activeHostDowntimes) > 0 || len(d.activeSvcDowntimes) > 0 || len(d.downtimes) > 0
}

func (d *Daemon) rebuildGraphLocked() {
	hosts := make([]domain.Host, 0, len(d.hostCfg))
	sortedHosts := make([]string, 0, len(d.hostCfg))
	for name, h := range d.hostCfg {
		hosts = append(hosts, h)
		sortedHosts = append(sortedHosts, name)
	}
	sort.Strings(sortedHosts)
	d.sortedHosts = sortedHosts

	svcs := make([]domain.Service, 0, len(d.svcCfg))
	hostServices := make(map[string][]string, len(d.hostCfg))
	for _, s := range d.svcCfg {
		svcs = append(svcs, s)
		hostServices[s.HostName] = append(hostServices[s.HostName], s.Description)
	}
	for h := range hostServices {
		sort.Strings(hostServices[h])
	}
	d.hostServices = hostServices

	lookup := d.stateLookupLocked()
	bpDeps := make(map[domain.ServiceKey][]bprule.NodeID, len(d.bpASTs))
	bpCompiled := make(map[domain.ServiceKey]*bprule.CompiledRule, len(d.bpASTs))
	bpByDep := make(map[bprule.NodeID][]domain.ServiceKey, len(d.bpASTs)*2)

	for k, ast := range d.bpASTs {
		compiled := bprule.Compile(ast, lookup)
		bpCompiled[k] = compiled
		bpDeps[k] = compiled.Dependencies
		for _, dep := range compiled.Dependencies {
			bpByDep[dep] = append(bpByDep[dep], k)
		}
	}
	order, err := bprule.TopologicalOrderCompiled(bpCompiled)
	if err != nil {
		d.bpOrder = nil
		d.bpCyclic = true
		d.logger.Warn("bp_rule dependency cycle detected; falling back to bounded iterative evaluation", "err", err)
	} else {
		d.bpOrder = order
		d.bpCyclic = false
	}
	d.bpCompiled = bpCompiled
	d.bpByDep = bpByDep
	d.depGraph = graph.New(hosts, svcs, d.hostDeps, d.svcDeps, bpDeps)
	d.dirtyGraphHosts = make(map[string]struct{})
	d.dirtyGraphSvcs = make(map[domain.ServiceKey]struct{})
	for name, h := range d.hosts {
		d.updateDirtyGraphHostLocked(name, h)
	}
	for k, s := range d.svcs {
		d.updateDirtyGraphSvcLocked(k, s)
	}
}

type schedLookup struct {
	hosts        map[string]*domain.HostStatus
	svcs         map[domain.ServiceKey]*domain.ServiceStatus
	sortedHosts  []string
	hostServices map[string][]string
}

func (l schedLookup) Hosts() []string                   { return l.sortedHosts }
func (l schedLookup) Services(hostName string) []string { return l.hostServices[hostName] }

func (l schedLookup) HostState(hostName string) (domain.HostState, bool) {
	h, ok := l.hosts[hostName]
	if !ok {
		return domain.HostPending, false
	}
	return h.State, true
}

func (l schedLookup) ServiceState(hostName, serviceDesc string) (domain.ServiceState, bool) {
	s, ok := l.svcs[domain.ServiceKey{HostName: hostName, Description: serviceDesc}]
	if !ok {
		return domain.ServicePending, false
	}
	return s.State, true
}

func (d *Daemon) stateLookupLocked() bprule.StateLookup {
	return schedLookup{
		hosts:        d.hosts,
		svcs:         d.svcs,
		sortedHosts:  d.sortedHosts,
		hostServices: d.hostServices,
	}
}

func (d *Daemon) buildFSMEvalContextLocked(now time.Time, resultMods []domain.ResultModulation, biMods []domain.BusinessImpactModulation) fsm.EvalContext {
	return fsm.EvalContext{
		Now:                  now,
		Periods:              d.periods,
		SuppressImpactAlerts: d.opts.SuppressImpactAlerts,
		ResultModulations:    resultMods,
		BIModulations:        biMods,
		ContactGroups:        d.contactGrpPtrs,
		HostDependencies:     d.hostDeps,
		ServiceDependencies:  d.svcDeps,
		HostDepsByDependent:  d.hostDepsByDep,
		SvcDepsByDependent:   d.svcDepsByDep,
		HostStates:           d.hosts,
		ServiceStates:        d.svcs,
	}
}
