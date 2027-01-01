// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
)

// defaultSchedulingHorizon is the retention_scheduling_horizon of Nagios.
const defaultSchedulingHorizon = 900 * time.Second

// savedStatus is the status of an object as another process knew it.
type savedStatus struct {
	liveStatus
	updatedAt time.Time
	outputs   *precomputedResult // nil when outputs are not compacted
}

// loading is what the statuses are made of when a configuration is applied. The indexes are
// built outside Daemon.mu.
type loading struct {
	retained map[checkKey]savedStatus // saved by the Brokers
	recorded map[checkKey]savedStatus // recorded with the last alert of each object

	// full is set when every host was asked for, and not only those that are new here.
	full bool
	// catchingUp is set when checks were already running, but without what the Brokers saved.
	catchingUp bool
	// degraded is set when the Brokers could not be reached.
	degraded bool
	newHosts map[string]bool
	// lastSaved is when the last status known to the Brokers was saved.
	lastSaved time.Time

	previousHosts map[string]domain.Host
	previousSvcs  map[domain.ServiceKey]domain.Service

	replays []replay
}

// replay is the last result of an object that was checked before its past could be read.
type replay struct {
	key  checkKey
	res  domain.CheckResult
	hard bool
}

func (d *Daemon) newLoading(hydrated *domain.RetentionSnapshot, taken *takeover) *loading {
	ld := &loading{retained: make(map[checkKey]savedStatus), recorded: make(map[checkKey]savedStatus)}
	retHosts, retSvcs, takenHosts, takenSvcs := d.precomputeRetentionOutputs(hydrated, taken)
	if hydrated != nil {
		for i := range hydrated.Hosts {
			h := &hydrated.Hosts[i]
			ld.retained[hostCheckKey(h.Name)] = savedHost(h, retHosts)
			ld.lastSaved = laterOf(ld.lastSaved, h.UpdatedAt)
		}
		for i := range hydrated.Services {
			s := &hydrated.Services[i]
			ld.retained[serviceCheckKey(s.Key())] = savedService(s, retSvcs)
			ld.lastSaved = laterOf(ld.lastSaved, s.UpdatedAt)
		}
	}
	for name, h := range taken.hosts {
		if h != nil {
			ld.recorded[hostCheckKey(name)] = savedHost(h, takenHosts)
		}
	}
	for k, s := range taken.services {
		if s != nil {
			ld.recorded[serviceCheckKey(k)] = savedService(s, takenSvcs)
		}
	}
	return ld
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func savedHost(h *domain.HostStatus, outputs map[string]precomputedResult) savedStatus {
	saved := savedStatus{liveStatus: hostLiveStatus(h), updatedAt: h.UpdatedAt}
	if pre, ok := outputs[h.Name]; ok {
		saved.outputs = &pre
	}
	return saved
}

func savedService(s *domain.ServiceStatus, outputs map[domain.ServiceKey]precomputedResult) savedStatus {
	saved := savedStatus{liveStatus: serviceLiveStatus(s), updatedAt: s.UpdatedAt}
	if pre, ok := outputs[s.Key()]; ok {
		saved.outputs = &pre
	}
	return saved
}

// loadStatusesLocked replaces the statuses by those of the objects of the configuration just
// swapped in: what is known of them here, completed by what was saved.
func (d *Daemon) loadStatusesLocked(slice *domain.RealmConfigSlice, ld *loading, now time.Time) {
	hosts := make(map[string]*domain.HostStatus, len(d.hostCfg))
	for i := range slice.Hosts {
		cfg, key := d.hostCfg[slice.Hosts[i].Name], hostCheckKey(slice.Hosts[i].Name)
		st, known := d.hosts[cfg.Name]
		if !known {
			st = &domain.HostStatus{
				Name:                    cfg.Name,
				State:                   domain.HostPending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.HostPending,
				Output:                  pendingOutput,
				EffectiveBusinessImpact: cfg.BusinessImpact,
			}
			fsm.ApplyInitialHostState(st, cfg)
			d.clearHostOutputsLocked(cfg.Name)
		}
		d.describeHost(st, &cfg)
		since := st.UpdatedAt
		st.UpdatedAt = now
		live := hostLiveStatus(st)
		previous, had := ld.previousHosts[cfg.Name]
		setConfiguredFlags(&live, [4]bool{cfg.NotificationsEnabled, cfg.ActiveChecksEnabled, cfg.PassiveChecksEnabled, cfg.EventHandlerEnabled},
			known && had, [4]bool{previous.NotificationsEnabled, previous.ActiveChecksEnabled, previous.PassiveChecksEnabled, previous.EventHandlerEnabled})
		d.restoreLocked(key, &live, known, since, ld)
		hosts[cfg.Name] = st
	}

	svcs := make(map[domain.ServiceKey]*domain.ServiceStatus, len(d.svcCfg))
	for i := range slice.Services {
		k := slice.Services[i].Key()
		cfg := d.svcCfg[k]
		st, known := d.svcs[k]
		if !known {
			st = &domain.ServiceStatus{
				HostName:                cfg.HostName,
				Description:             cfg.Description,
				State:                   domain.ServicePending,
				StateType:               domain.StateSoft,
				LastHardState:           domain.ServicePending,
				Output:                  pendingOutput,
				EffectiveBusinessImpact: cfg.BusinessImpact,
			}
			fsm.ApplyInitialServiceState(st, cfg)
			d.clearSvcOutputsLocked(k)
		}
		d.describeService(st, &cfg)
		since := st.UpdatedAt
		st.UpdatedAt = now
		live := serviceLiveStatus(st)
		previous, had := ld.previousSvcs[k]
		setConfiguredFlags(&live, [4]bool{cfg.NotificationsEnabled, cfg.ActiveChecksEnabled, cfg.PassiveChecksEnabled, cfg.EventHandlerEnabled},
			known && had, [4]bool{previous.NotificationsEnabled, previous.ActiveChecksEnabled, previous.PassiveChecksEnabled, previous.EventHandlerEnabled})
		d.restoreLocked(serviceCheckKey(k), &live, known, since, ld)
		svcs[k] = st
	}
	d.hosts, d.svcs = hosts, svcs
	if !ld.degraded {
		clear(d.blind)
	}
}

const pendingOutput = "PENDING - waiting for initial check"

// describeHost copies to the status what it repeats of the configuration.
func (d *Daemon) describeHost(st *domain.HostStatus, cfg *domain.Host) {
	st.DisplayName = cfg.DisplayName
	st.Alias = cfg.Alias
	st.Address = cfg.Address
	st.Realm = cfg.Realm
	st.HostGroups = cfg.HostGroups
	st.Parents = cfg.Parents
	st.BusinessImpact = cfg.BusinessImpact
	st.Notes = cfg.Notes
	st.NotesURL = cfg.NotesURL
	st.ActionURL = cfg.ActionURL
	st.IconImage = cfg.IconImage
	st.IconImageAlt = cfg.IconImageAlt
	st.Coords2D = cfg.Coords2D
	st.SchedulerName = d.opts.Name
	mirrorHostSettings(st, *cfg)
}

func (d *Daemon) describeService(st *domain.ServiceStatus, cfg *domain.Service) {
	st.DisplayName = cfg.DisplayName
	st.Realm = cfg.Realm
	st.ServiceGroups = cfg.ServiceGroups
	st.BusinessImpact = cfg.BusinessImpact
	st.BPRule = cfg.BPRule
	st.Notes = cfg.Notes
	st.NotesURL = cfg.NotesURL
	st.ActionURL = cfg.ActionURL
	st.IconImage = cfg.IconImage
	st.IconImageAlt = cfg.IconImageAlt
	st.Coords2D = cfg.Coords2D
	st.SchedulerName = d.opts.Name
	mirrorServiceSettings(st, *cfg)
}

// setConfiguredFlags gives the flags of a status the configured values. Those of an object
// already known stay as operators left them, unless the configuration changed.
func setConfiguredFlags(live *liveStatus, configured [4]bool, known bool, previous [4]bool) {
	for i, flag := range live.flags() {
		if !known || configured[i] != previous[i] {
			*flag = configured[i]
		}
	}
}

// restoreLocked completes the status of an object with what was saved of it. since is when the
// status held here is from.
func (d *Daemon) restoreLocked(key checkKey, live *liveStatus, known bool, since time.Time, ld *loading) {
	cfg, _ := d.configLocked(key)
	keepsStatus, keptFlags := d.retentionLocked(key)
	blind := d.blind[key]
	if !known || blind {
		since = time.Time{}
	}
	var past *savedStatus
	if saved, ok := ld.retained[key]; ok && (ld.full || !known) {
		checkedSince := known && !blind && ld.catchingUp && !live.pending && live.lastCheck != nil && !saved.updatedAt.After(*live.lastCheck)
		if keepsStatus && !checkedSince {
			past, since = &saved, saved.updatedAt
		}
		if d.keepsScheduleLocked() && d.clk.Now().Sub(ld.lastSaved) < cmp.Or(d.globalSettings.RetentionSchedulingHorizon, defaultSchedulingHorizon) {
			*live.nextCheck = domain.CloneTimePtr(*saved.nextCheck)
		}
		savedFlags := saved.flags()
		for i, f := range objectFlags(&cfg, live) {
			// A flag changed here while the Brokers were away is more recent.
			if keptFlags&f.bit != 0 && (!ld.catchingUp || !known || *f.live == f.configured) {
				*f.live = *savedFlags[i]
			}
		}
	}
	// What contacts were told counts whatever the object retains: they must not be told twice.
	if saved, ok := ld.recorded[key]; ok && newerSnapshot(saved.updatedAt, since) {
		past = &saved
		savedFlags := saved.flags()
		for i, f := range objectFlags(&cfg, live) {
			if keptFlags&f.bit != 0 {
				*f.live = *savedFlags[i]
			}
		}
	}
	if past != nil {
		if blind && !live.pending && live.lastCheck != nil && live.lastCheck.After(past.updatedAt) {
			ld.replays = append(ld.replays, replay{key: key, res: d.lastResultLocked(key, live), hard: !live.soft})
		}
		d.copyStateLocked(key, live, past)
	}
	if past != nil || !ld.degraded {
		delete(d.blind, key)
	} else if !known {
		d.blind[key] = true
	}
}

// lastResultLocked returns the check result that led to the status of an object.
func (d *Daemon) lastResultLocked(key checkKey, live *liveStatus) domain.CheckResult {
	res := domain.CheckResult{ObjectType: key.objectType, HostName: key.hostName, ServiceDesc: key.svcDesc, CheckTime: *live.lastCheck, Passive: *live.checkType == 1}
	if live.host != nil {
		h := d.materializedHostCopyLocked(live.host, true, true)
		if h.State.IsProblem() {
			res.ExitCode = int(domain.HostDown)
		}
		res.Output, res.LongOutput, res.Perfdata, res.PerfdataRaw = h.Output, h.LongOutput, h.Perfdata, h.PerfdataRaw
		res.ExecutionTimeMs, res.LatencyMs = h.ExecutionTimeMs, h.LatencyMs
		return res
	}
	s := d.materializedSvcCopyLocked(live.svc, true, true)
	res.ExitCode = int(s.State)
	res.Output, res.LongOutput, res.Perfdata, res.PerfdataRaw = s.Output, s.LongOutput, s.Perfdata, s.PerfdataRaw
	res.ExecutionTimeMs, res.LatencyMs = s.ExecutionTimeMs, s.LatencyMs
	return res
}

// replayLocked applies again, now that the past of the objects is known, the results received
// before. What was going to be said without knowing it is forgotten: contacts are told about a
// problem they did not hear of yet, or about the end of one they know, but nothing twice.
func (d *Daemon) replayLocked(replays []replay, fx *effects) {
	if len(replays) == 0 {
		return
	}
	concerned := make(map[checkKey]bool, len(replays))
	for i := range replays {
		concerned[replays[i].key] = true
	}
	d.forgetSupersededLocked(d.alerts.drop(func(a *queuedAlert) bool {
		req := &a.entry.Request
		fromState := !a.isNotification() || a.isProblem() || a.isRecovery()
		return fromState && !a.entry.CreatedAt.Before(d.activatedAt) && concerned[makeCheckKey(req.ObjectType, req.HostName, req.ServiceDesc)]
	})...)
	for i := range replays {
		cfg, _ := d.configLocked(replays[i].key)
		cfg.resultModulations = nil // applied the first time
		if replays[i].hard {
			cfg.maxAttempts = 1
		}
		d.evaluateResultLocked(replays[i].key, &cfg, &replays[i].res, nil, fx)
	}
}

// retentionLocked tells what an object keeps across restarts: its status or not, and the bits
// of the flags that operators changed.
func (d *Daemon) retentionLocked(key checkKey) (status bool, flags uint64) {
	var keepStatus, keepRest *bool
	var mask int
	if key.isHost() {
		h := d.hostCfg[key.hostName]
		keepStatus, keepRest, mask = h.RetainStatusInformation, h.RetainNonStatusInformation, d.globalSettings.RetainedHostAttributeMask
	} else {
		s := d.svcCfg[key.service()]
		keepStatus, keepRest, mask = s.RetainStatusInformation, s.RetainNonStatusInformation, d.globalSettings.RetainedServiceAttributeMask
	}
	if keepRest == nil || *keepRest {
		flags = ^uint64(max(mask, 0))
	}
	return keepStatus == nil || *keepStatus, flags
}

// keepsScheduleLocked reports whether checks keep their planned time across restarts.
func (d *Daemon) keepsScheduleLocked() bool {
	keep := d.globalSettings.UseRetainedSchedulingInfo
	return keep != nil && *keep
}

func (d *Daemon) copyStateLocked(key checkKey, dst *liveStatus, saved *savedStatus) {
	if key.isHost() {
		copyHostState(dst.host, saved.host)
		if saved.outputs != nil {
			d.storeHostOutputsLocked(key.hostName, dst.host, saved.outputs, false)
		} else {
			d.clearHostOutputsLocked(key.hostName)
		}
		return
	}
	copyServiceState(dst.svc, saved.svc)
	if saved.outputs != nil {
		d.storeSvcOutputsLocked(key.service(), dst.svc, saved.outputs, false)
	} else {
		d.clearSvcOutputsLocked(key.service())
	}
}

// copyHostState copies what checks and operators made of a host, but not its on/off flags.
func copyHostState(dst, src *domain.HostStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = domain.CloneTimePtr(src.LastCheck)
	dst.CheckType = src.CheckType
	dst.LastState = src.LastState
	dst.LastStateChange = domain.CloneTimePtr(src.LastStateChange)
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = domain.CloneTimePtr(src.LastHardStateChange)
	dst.EventID, dst.LastEventID = src.EventID, src.LastEventID
	dst.StateTimes, dst.CheckSource = src.StateTimes, src.CheckSource
	dst.ProblemID, dst.LastProblemID = src.ProblemID, src.LastProblemID
	dst.LastNotification = domain.CloneTimePtr(src.LastNotification)
	dst.NotificationNumber, dst.NotificationID = src.NotificationNumber, src.NotificationID
	dst.ProblemStartedAt = domain.CloneTimePtr(src.ProblemStartedAt)
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = domain.CloneInts(src.StateHistory)
	dst.Acknowledged = src.Acknowledged
	dst.AckType, dst.AckAuthor, dst.AckComment = src.AckType, src.AckAuthor, src.AckComment
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = domain.ClonePerfMetrics(src.Perfdata)
	dst.PerfdataRaw = src.PerfdataRaw
}

func copyServiceState(dst, src *domain.ServiceStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = domain.CloneTimePtr(src.LastCheck)
	dst.CheckType = src.CheckType
	dst.LastState = src.LastState
	dst.LastStateChange = domain.CloneTimePtr(src.LastStateChange)
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = domain.CloneTimePtr(src.LastHardStateChange)
	dst.EventID, dst.LastEventID = src.EventID, src.LastEventID
	dst.StateTimes, dst.CheckSource = src.StateTimes, src.CheckSource
	dst.ProblemID, dst.LastProblemID = src.ProblemID, src.LastProblemID
	dst.LastNotification = domain.CloneTimePtr(src.LastNotification)
	dst.NotificationNumber, dst.NotificationID = src.NotificationNumber, src.NotificationID
	dst.ProblemStartedAt = domain.CloneTimePtr(src.ProblemStartedAt)
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = domain.CloneInts(src.StateHistory)
	dst.Acknowledged = src.Acknowledged
	dst.AckType, dst.AckAuthor, dst.AckComment = src.AckType, src.AckAuthor, src.AckComment
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = domain.ClonePerfMetrics(src.Perfdata)
	dst.PerfdataRaw = src.PerfdataRaw
}

// adoptAnnotationsLocked takes the downtimes, acknowledgements and comments that were saved.
// They complete the statuses loaded just before.
func (d *Daemon) adoptAnnotationsLocked(saved *domain.RetentionSnapshot, ld *loading, fx *effects) {
	if ld.full && !ld.catchingUp {
		d.downtimeBook = newDowntimeBook()
		d.ackBook = newAckBook()
		d.comments = make(map[string]domain.Comment, len(saved.Comments))
	}
	concerned := func(host string) bool {
		_, ok := d.hostCfg[host]
		return ok && (ld.full || ld.newHosts[host])
	}
	for _, dt := range saved.Downtimes {
		if _, held := d.downtimes[dt.ID]; !held && !dt.Cancelled && concerned(dt.HostName) {
			d.putDowntimeLocked(dt)
		}
	}
	for _, cd := range saved.ContactDowntimes {
		if _, held := d.contactDowntimes[cd.ID]; !held && !cd.Cancelled {
			d.putContactDowntimeLocked(cd)
		}
	}
	for _, c := range saved.Comments {
		if _, held := d.comments[c.ID]; !held && concerned(c.HostName) {
			d.comments[c.ID] = c
		}
	}
	for _, ack := range saved.Acknowledgements {
		if !ack.Active || !concerned(ack.HostName) {
			continue
		}
		key := ackKey(&ack)
		st, ok := d.statusLocked(key)
		keepsStatus, _ := d.retentionLocked(key)
		if !ok || !keepsStatus || (ld.catchingUp && !st.problem) {
			ack.Active = false
			fx.publish(domain.BrokAcknowledgement, ack)
			continue
		}
		d.putAckLocked(ack)
		setAckFields(st, &ack)
	}
}

// pruneAnnotationsLocked forgets what was said about the objects that keep does not keep.
func (d *Daemon) pruneAnnotationsLocked(keep func(checkKey) bool) {
	for id, dt := range d.downtimes {
		if !keep(downtimeKey(&dt)) {
			delete(d.downtimes, id)
			d.downtimesDirty = true
		}
	}
	for id, ack := range d.acks {
		if !keep(ackKey(&ack)) {
			d.deleteAckLocked(id)
		}
	}
	for id, c := range d.comments {
		if !keep(makeCheckKey(c.ObjectType, c.HostName, c.ServiceDesc)) {
			delete(d.comments, id)
		}
	}
}

// forgetHostsLocked drops what is known about hosts, as if they had never been assigned.
func (d *Daemon) forgetHostsLocked(hosts []string) {
	if len(hosts) == 0 {
		return
	}
	forget := stringSet(hosts)
	for _, name := range hosts {
		delete(d.hosts, name)
	}
	for k := range d.svcs {
		if forget[k.HostName] {
			delete(d.svcs, k)
		}
	}
	for owner := range d.overrides {
		if owner.scope == domain.ScopeObject && forget[owner.host] {
			delete(d.overrides, owner)
		}
	}
	d.forgetHostOutputsLocked(forget)
	d.pruneAnnotationsLocked(func(key checkKey) bool { return !forget[key.hostName] })
	d.alerts.retainHosts(func(host string) bool { return !forget[host] })
}

// settleStatusesLocked brings the statuses just loaded in line with the settings in force.
func (d *Daemon) settleStatusesLocked(ld *loading, fx *effects) {
	if !ld.degraded {
		d.adoptDowntimesLocked(fx)
	}
	for _, key := range d.objectsLocked() {
		cfg, _ := d.configLocked(key)
		st, _ := d.statusLocked(key)
		if !cfg.flapDetection || !d.program.FlapDetection {
			d.forgetFlappingLocked(key, fx)
		}
		*st.modifiedAttributes = d.modifiedAttributesLocked(key, &cfg, &st)
	}
}

// startupDelay spreads the first checks of a configuration, and with them all those that follow:
// 2,000 a second on a large site, which would otherwise repeat the same burst at each interval.
// No check waits for longer than its own interval.
func startupDelay(i, count int, interval time.Duration) time.Duration {
	spread := max(defaultStartupSpread, time.Duration(count)*time.Second/startupChecksPerSecond)
	delay := time.Duration(int64(spread) / int64(count) * int64(i))
	if interval > 0 && spread > interval {
		delay %= interval
	}
	return delay
}

// reconcileCheckScheduleLocked plans the checks of the configuration just loaded. Those already
// planned or running stay as they are, unless fresh, which starts from an empty queue.
func (d *Daemon) reconcileCheckScheduleLocked(slice *domain.RealmConfigSlice, fresh bool, now time.Time) {
	if fresh {
		d.checkQueue, d.maintenanceChecks = newCheckQueue(), newCheckQueue()
	}
	keys := make([]checkKey, 0, len(slice.Hosts)+len(slice.Services))
	for i := range slice.Hosts {
		keys = append(keys, hostCheckKey(slice.Hosts[i].Name))
	}
	for i := range slice.Services {
		keys = append(keys, serviceCheckKey(slice.Services[i].Key()))
	}

	planned := make(map[checkKey]bool, len(keys))
	var unplanned []checkKey
	for _, key := range keys {
		cfg, _ := d.configLocked(key)
		st, ok := d.statusLocked(key)
		item := d.queuedKeys[key]
		if !ok || cfg.command == "" || (!*st.activeChecks && (item == nil || !item.forced)) {
			continue
		}
		planned[key] = true
		if item != nil {
			d.moveItemLocked(item, cfg.route, item.dueAt)
			continue
		}
		if d.leased[key] > 0 {
			continue
		}
		due := *st.nextCheck
		usable := due != nil && !due.IsZero()
		if usable && fresh {
			usable = d.keepsScheduleLocked() && due.After(now) && !due.After(now.Add(cmp.Or(cfg.interval, defaultSkippedCheckDelay)))
		}
		if usable {
			d.scheduleItemLocked(key, cfg.route, *due, false)
		} else {
			unplanned = append(unplanned, key)
		}
	}
	for key := range d.queuedKeys {
		if !planned[key] {
			d.removeScheduledItemLocked(key)
		}
	}
	sortUnplannedChecks(unplanned, d.hostDepth)
	for i, key := range unplanned {
		cfg, _ := d.configLocked(key)
		d.scheduleLocked(key, cfg.route, now.Add(startupDelay(i, len(unplanned), cfg.interval)), false)
	}
	for _, lease := range d.inflight {
		if cfg, ok := d.configLocked(lease.key()); ok {
			lease.route = cfg.route
		}
	}
	d.shrinkLocked()
	d.reconcileMaintenanceChecksLocked(now)
}
