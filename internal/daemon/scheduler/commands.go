// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/outputcodec"
)

// ExecuteCommand executes an operator external command atomically.
func (d *Daemon) ExecuteCommand(cmd domain.ExternalCommand) error {
	var pre *precomputedResult
	if cmd.Kind == domain.CmdPassiveCheckResult {
		if len(cmd.LongOutput) > outputcodec.MaxDecompressedBytes {
			return fmt.Errorf("%w: long_output exceeds %d bytes", domain.ErrValidation, outputcodec.MaxDecompressedBytes)
		}
		objType := cmd.ObjectType
		if objType == "" {
			if cmd.ServiceDesc != "" {
				objType = domain.ObjectService
			} else {
				objType = domain.ObjectHost
			}
		}
		var m outputMeta
		d.outputMetaMu.RLock()
		if objType == domain.ObjectHost {
			m = d.hostOutMeta[cmd.HostName]
		} else {
			m = d.svcOutMeta[domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}]
		}
		d.outputMetaMu.RUnlock()
		p := d.precomputeOutputs(cmd.HostName, string(objType), m.realm, m.checkCommand, cmd.ServiceDesc, m.sha256, m.dictID, cmd.Output, cmd.LongOutput)
		pre = &p
	}

	var (
		pending  []pendingBrok
		raised   []*queuedAlert
		outcomes []pendingOutcome
		commit   brokCommit
	)

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return ErrInactive
	}
	now := d.clk.Now()
	if !cmd.Timestamp.IsZero() {
		now = cmd.Timestamp
	}

	execErr := d.dispatchCommandLocked(cmd, pre, now, &pending, &raised, &outcomes)
	if len(d.pendingNotifStalk) > 0 {
		pending = append(pending, d.pendingNotifStalk...)
		d.pendingNotifStalk = nil
	}
	shedLogs := d.collectShedAlertLogsLocked(raised)
	d.syncQueueStatsLocked()
	var restartHook, shutdownHook func()
	if execErr == nil {
		d.recordRaisedLocked(raised)
		commit = d.beginBrokCommitLocked(pending)
		if cmd.Kind == domain.CmdRestartProgram {
			restartHook = d.opts.OnRestart
		} else if cmd.Kind == domain.CmdShutdownProgram {
			shutdownHook = d.opts.OnShutdown
		}
	}
	d.mu.Unlock()

	d.logShedAlerts(shedLogs)
	if execErr != nil {
		return execErr
	}
	d.finishBrokCommit(commit)
	d.writeRegister()
	if restartHook != nil {
		restartHook()
	}
	if shutdownHook != nil {
		shutdownHook()
	}
	return nil
}

func (d *Daemon) dispatchCommandLocked(cmd domain.ExternalCommand, pre *precomputedResult, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) error {
	switch cmd.Kind {
	case domain.CmdForceCheck:
		return d.cmdForceCheckLocked(cmd, now, pending, raised, outcomes)
	case domain.CmdScheduleCheck:
		return d.cmdScheduleCheckLocked(cmd, now, pending, raised, outcomes)
	case domain.CmdScheduleHostSvcChecks:
		return d.cmdScheduleHostSvcChecksLocked(cmd, now, pending, raised, outcomes)
	case domain.CmdAcknowledge:
		return d.cmdAcknowledgeLocked(cmd, now, pending, raised)
	case domain.CmdRemoveAck:
		return d.cmdRemoveAckLocked(cmd, now, pending)
	case domain.CmdScheduleDowntime:
		return d.cmdScheduleDowntimeWithAlertsLocked(cmd, now, pending, raised)
	case domain.CmdScheduleHostSvcDowntime:
		return d.cmdScheduleHostSvcDowntimeWithAlertsLocked(cmd, now, pending, raised)
	case domain.CmdScheduleHostgroupDowntime:
		return d.cmdScheduleHostgroupDowntimeWithAlertsLocked(cmd, now, pending, raised)
	case domain.CmdCancelDowntime:
		return d.cmdCancelDowntimeWithAlertsLocked(cmd, now, pending, raised)
	case domain.CmdScheduleContactDowntime:
		return d.cmdScheduleContactDowntimeLocked(cmd, now, pending)
	case domain.CmdCancelContactDowntime:
		return d.cmdCancelContactDowntimeLocked(cmd, now, pending)
	case domain.CmdAddComment:
		return d.cmdAddCommentLocked(cmd, now, pending)
	case domain.CmdDeleteComment:
		if strings.TrimSpace(cmd.TargetID) == "" {
			return fmt.Errorf("comment id is required")
		}
		if cmd.HostName != "" {
			if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
				return err
			}
		}
		c, exists := d.comments[cmd.TargetID]
		if !exists {
			return fmt.Errorf("%w: unknown comment %q", ErrNotFound, cmd.TargetID)
		}
		if cmd.ObjectType != "" && c.ObjectType != cmd.ObjectType {
			return fmt.Errorf("%w: comment %q does not match object type %q", ErrNotFound, cmd.TargetID, cmd.ObjectType)
		}
		if cmd.HostName != "" && c.HostName != cmd.HostName {
			return fmt.Errorf("%w: comment %q does not belong to host %q", ErrNotFound, cmd.TargetID, cmd.HostName)
		}
		delete(d.comments, cmd.TargetID)
		*pending = append(*pending, pendingBrok{typ: domain.BrokCommentDelete, ts: now, payload: map[string]string{"id": cmd.TargetID}})
		return nil
	case domain.CmdDeleteAllComments:
		return d.cmdDeleteAllCommentsLocked(cmd, now, pending)
	case domain.CmdEnableChecks, domain.CmdDisableChecks:
		return d.cmdSetChecksEnabledLocked(cmd, cmd.Kind == domain.CmdEnableChecks, now, pending)
	case domain.CmdEnableNotifications, domain.CmdDisableNotifications:
		return d.cmdSetBoolFlagLocked(cmd, now, pending, func(st *domain.HostStatus) { st.NotificationsEnabled = cmd.Kind == domain.CmdEnableNotifications }, func(st *domain.ServiceStatus) { st.NotificationsEnabled = cmd.Kind == domain.CmdEnableNotifications })
	case domain.CmdEnablePassiveChecks, domain.CmdDisablePassiveChecks:
		return d.cmdSetBoolFlagLocked(cmd, now, pending, func(st *domain.HostStatus) { st.PassiveChecksEnabled = cmd.Kind == domain.CmdEnablePassiveChecks }, func(st *domain.ServiceStatus) { st.PassiveChecksEnabled = cmd.Kind == domain.CmdEnablePassiveChecks })
	case domain.CmdEnableEventHandler, domain.CmdDisableEventHandler:
		return d.cmdSetBoolFlagLocked(cmd, now, pending, func(st *domain.HostStatus) { st.EventHandlerEnabled = cmd.Kind == domain.CmdEnableEventHandler }, func(st *domain.ServiceStatus) { st.EventHandlerEnabled = cmd.Kind == domain.CmdEnableEventHandler })
	case domain.CmdEnableFlapDetection, domain.CmdDisableFlapDetection:
		return d.cmdSetFlapDetectionWithAlertsLocked(cmd, cmd.Kind == domain.CmdEnableFlapDetection, now, pending, raised)
	case domain.CmdSendCustomNotification:
		return d.cmdSendCustomNotificationLocked(cmd, now, raised)
	case domain.CmdChangeCheckInterval:
		return d.cmdChangeCheckIntervalLocked(cmd, now, pending)
	case domain.CmdPassiveCheckResult:
		return d.cmdPassiveCheckResultLocked(cmd, pre, now, pending, raised, outcomes)
	default:
		if handled, err := d.dispatchExtendedCommandLocked(cmd, now, pending, raised, outcomes); handled {
			return err
		}
		if handled, err := d.dispatchNagios4CommandLocked(cmd, now, pending, raised); handled {
			return err
		}
		return fmt.Errorf("unsupported command %q", cmd.Kind)
	}
}

func (d *Daemon) requireOwnedHostLocked(hostName string) (domain.Host, error) {
	cfg, ok := d.hostCfg[hostName]
	if !ok {
		return domain.Host{}, fmt.Errorf("%w: %q", ErrHostNotOwned, hostName)
	}
	return cfg, nil
}

func (d *Daemon) cmdForceCheckLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectHost {
		d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", cfg.Realm, now, true)
		d.notifyCheckWaitersLocked()
		d.hosts[cmd.HostName].NextCheck = &now
		*pending = append(*pending, d.prepareHostBrokLocked(d.hosts[cmd.HostName], now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	if !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	if svcCfg.BPRule != "" {
		changed := d.evaluateBPRulesLocked(now, pending, raised, outcomes)
		d.finalizeCheckPipelineLocked(changed, *outcomes, now, pending, raised)
		*outcomes = nil
		return nil
	}
	d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, svcCfg.Realm, now, true)
	d.notifyCheckWaitersLocked()
	d.svcs[key].NextCheck = &now
	*pending = append(*pending, d.prepareServiceBrokLocked(d.svcs[key], now))
	return nil
}

func (d *Daemon) cmdScheduleCheckLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	due := now
	if cmd.StartTime != nil && !cmd.StartTime.IsZero() {
		due = cmd.StartTime.UTC()
	}
	if cmd.ObjectType == domain.ObjectHost {
		st := d.hosts[cmd.HostName]
		d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", cfg.Realm, due, cmd.Forced)
		d.notifyCheckWaitersLocked()
		actualDue := due
		if q, ok := d.queuedKeys[makeCheckKey(domain.ObjectHost, cmd.HostName, "")]; ok {
			actualDue = q.dueAt
		}
		st.NextCheck = &actualDue
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	if !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	if svcCfg.BPRule != "" {
		if cmd.Forced || !due.After(now) {
			changed := d.evaluateBPRulesLocked(now, pending, raised, outcomes)
			d.finalizeCheckPipelineLocked(changed, *outcomes, now, pending, raised)
			*outcomes = nil
		}
		return nil
	}
	st := d.svcs[key]
	d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, svcCfg.Realm, due, cmd.Forced)
	d.notifyCheckWaitersLocked()
	actualDue := due
	if q, ok := d.queuedKeys[makeCheckKey(domain.ObjectService, cmd.HostName, cmd.ServiceDesc)]; ok {
		actualDue = q.dueAt
	}
	st.NextCheck = &actualDue
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdScheduleHostSvcChecksLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	due := now
	if cmd.StartTime != nil && !cmd.StartTime.IsZero() {
		due = cmd.StartTime.UTC()
	}
	evalBP := false
	for _, svcDesc := range d.hostServices[cmd.HostName] {
		key := domain.ServiceKey{HostName: cmd.HostName, Description: svcDesc}
		cfg, ok := d.svcCfg[key]
		st, okS := d.svcs[key]
		if !ok || !okS {
			continue
		}
		if cfg.BPRule != "" {
			if cmd.Forced || !due.After(now) {
				evalBP = true
			}
			continue
		}
		d.scheduleItemLocked(domain.ObjectService, cmd.HostName, svcDesc, cfg.Realm, due, cmd.Forced)
		actualDue := due
		if q, ok := d.queuedKeys[makeCheckKey(domain.ObjectService, cmd.HostName, svcDesc)]; ok {
			actualDue = q.dueAt
		}
		st.NextCheck = &actualDue
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	}
	if evalBP {
		changed := d.evaluateBPRulesLocked(now, pending, raised, outcomes)
		d.finalizeCheckPipelineLocked(changed, *outcomes, now, pending, raised)
		*outcomes = nil
	}
	return nil
}

func (d *Daemon) cmdAcknowledgeLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	var expiresAt *time.Time
	if cmd.ExpiresAt != nil && !cmd.ExpiresAt.IsZero() {
		exp := cmd.ExpiresAt.UTC()
		expiresAt = &exp
	}
	ack := domain.Acknowledgement{
		ID:          uuid.NewString(),
		ObjectType:  cmd.ObjectType,
		HostName:    cmd.HostName,
		ServiceDesc: cmd.ServiceDesc,
		Author:      cmd.Author,
		Comment:     cmd.Comment,
		Sticky:      cmd.Sticky,
		Persistent:  cmd.Persistent,
		Notify:      cmd.Notify,
		Active:      true,
		CreatedAt:   now,
		ExpiresAt:   expiresAt,
	}
	ackType := 1
	if cmd.Sticky {
		ackType = 2
	}
	if cmd.ObjectType == domain.ObjectHost {
		st := d.hosts[cmd.HostName]
		st.Acknowledged = true
		st.AckType = ackType
		st.AckAuthor = cmd.Author
		st.AckComment = cmd.Comment
		st.UpdatedAt = now
		d.putAckLocked(ack)
		*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: ack})
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		if cmd.Notify {
			d.enqueueHostNotificationsLocked(cfg, st, fsm.NotificationEvent{
				Type: domain.NotificationAcknowledgement, State: st.State.String(), Output: d.hostOutputLocked(cmd.HostName, st),
			}, cmd.Author, cmd.Comment, now, raised)
		}
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	st, ok := d.svcs[key]
	if !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	st.Acknowledged = true
	st.AckType = ackType
	st.AckAuthor = cmd.Author
	st.AckComment = cmd.Comment
	st.UpdatedAt = now
	d.putAckLocked(ack)
	*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: ack})
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	if cmd.Notify {
		d.enqueueServiceNotificationsLocked(d.svcCfg[key], st, fsm.NotificationEvent{
			Type: domain.NotificationAcknowledgement, State: st.State.String(), Output: d.svcOutputLocked(key, st),
		}, cmd.Author, cmd.Comment, now, raised)
	}
	return nil
}

func (d *Daemon) putAckLocked(ack domain.Acknowledgement) {
	if d.acks == nil {
		d.acks = make(map[string]domain.Acknowledgement)
	}
	if d.acksByObj == nil {
		d.acksByObj = make(map[checkKey]map[string]struct{})
	}
	if prev, ok := d.acks[ack.ID]; ok {
		prevKey := makeCheckKey(prev.ObjectType, prev.HostName, prev.ServiceDesc)
		if m := d.acksByObj[prevKey]; m != nil {
			delete(m, ack.ID)
			if len(m) == 0 {
				delete(d.acksByObj, prevKey)
			}
		}
	}
	d.acks[ack.ID] = ack
	k := makeCheckKey(ack.ObjectType, ack.HostName, ack.ServiceDesc)
	m := d.acksByObj[k]
	if m == nil {
		m = make(map[string]struct{}, 1)
		d.acksByObj[k] = m
	}
	m[ack.ID] = struct{}{}
}

func (d *Daemon) deleteAckLocked(id string) {
	a, ok := d.acks[id]
	if !ok {
		return
	}
	delete(d.acks, id)
	k := makeCheckKey(a.ObjectType, a.HostName, a.ServiceDesc)
	if m := d.acksByObj[k]; m != nil {
		delete(m, id)
		if len(m) == 0 {
			delete(d.acksByObj, k)
		}
	}
}

func (d *Daemon) cmdRemoveAckLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	k := makeCheckKey(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc)
	for id := range d.acksByObj[k] {
		if a, ok := d.acks[id]; ok && a.Active {
			a.Active = false
			*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
		}
		d.deleteAckLocked(id)
	}
	if cmd.ObjectType == domain.ObjectHost {
		if st, ok := d.hosts[cmd.HostName]; ok {
			st.Acknowledged = false
			st.AckType = 0
			st.AckAuthor = ""
			st.AckComment = ""
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		}
	} else {
		key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		st, ok := d.svcs[key]
		if !ok {
			return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
		}
		st.Acknowledged = false
		st.AckType = 0
		st.AckAuthor = ""
		st.AckComment = ""
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	}
	return nil
}

func (d *Daemon) cmdScheduleDowntimeWithAlertsLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectService {
		key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		if _, ok := d.svcCfg[key]; !ok {
			return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
		}
	}
	start, end, winErr := downtimeWindow(cmd, now)
	if winErr != nil {
		return winErr
	}
	fixed := true
	if cmd.Fixed != nil {
		fixed = *cmd.Fixed
	}
	dur := cmd.Duration
	if !fixed && dur <= 0 {
		dur = end.Sub(start)
	}
	triggeredBy := strings.TrimSpace(cmd.TriggerID)
	active := fixed && triggeredBy == "" && !now.Before(start) && now.Before(end)
	if !fixed && triggeredBy == "" && !now.Before(start) && now.Before(end) {
		// Flexible downtime activates immediately if the object is already in a problem state.
		if cmd.ObjectType == domain.ObjectHost {
			if st := d.hosts[cmd.HostName]; st != nil && st.State.IsProblem() {
				active = true
			}
		} else if st := d.svcs[domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}]; st != nil && st.State.IsProblem() {
			active = true
		}
	}
	id := strings.TrimSpace(cmd.TargetID)
	if id == "" {
		id = uuid.NewString()
	}
	dt := domain.Downtime{
		ID:          id,
		ObjectType:  cmd.ObjectType,
		HostName:    cmd.HostName,
		ServiceDesc: cmd.ServiceDesc,
		Author:      cmd.Author,
		Comment:     cmd.Comment,
		StartTime:   start,
		EndTime:     end,
		Fixed:       fixed,
		Duration:    dur,
		TriggerID:   d.downtimeTriggerSeq.Add(1),
		TriggeredBy: triggeredBy,
		Active:      active,
		CreatedAt:   now,
	}
	if active {
		ts := now
		dt.StartedAt = &ts
	}
	d.putDowntimeLocked(dt)
	d.hasActiveDowntime = true
	*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
	if active {
		d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeStart, now, raised)
	}
	d.refreshDowntimesWithAlertsLocked(now, pending, raised)
	return nil
}

func (d *Daemon) cmdScheduleHostSvcDowntimeWithAlertsLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	start, end, winErr := downtimeWindow(cmd, now)
	if winErr != nil {
		return winErr
	}
	active := !now.Before(start) && now.Before(end)
	baseID := strings.TrimSpace(cmd.TargetID)
	if baseID == "" {
		baseID = uuid.NewString()
	}
	d.addHostAndSvcDowntimesLocked(baseID, cmd.HostName, cmd.Author, cmd.Comment, start, end, active, true, true, now, pending)
	d.hasActiveDowntime = true
	d.refreshDowntimesWithAlertsLocked(now, pending, raised)
	return nil
}

func (d *Daemon) cmdScheduleHostgroupDowntimeWithAlertsLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	hg := strings.TrimSpace(cmd.HostGroup)
	if hg == "" {
		return fmt.Errorf("host_group is required")
	}
	start, end, winErr := downtimeWindow(cmd, now)
	if winErr != nil {
		return winErr
	}
	active := !now.Before(start) && now.Before(end)
	baseID := strings.TrimSpace(cmd.TargetID)
	if baseID == "" {
		baseID = uuid.NewString()
	}
	includeHost := cmd.ObjectType != domain.ObjectService
	includeSvcs := cmd.IncludeServices || cmd.ObjectType == domain.ObjectService
	created := false
	for _, hostName := range d.sortedHosts {
		cfg, ok := d.hostCfg[hostName]
		if !ok || !slices.Contains(cfg.HostGroups, hg) {
			continue
		}
		if d.addHostAndSvcDowntimesLocked(baseID, hostName, cmd.Author, cmd.Comment, start, end, active, includeHost, includeSvcs, now, pending) {
			created = true
		}
	}
	if created {
		d.hasActiveDowntime = true
		d.refreshDowntimesWithAlertsLocked(now, pending, raised)
	}
	return nil
}

func (d *Daemon) addHostAndSvcDowntimesLocked(baseID, hostName, author, comment string, start, end time.Time, active, includeHost, includeSvcs bool, now time.Time, pending *[]pendingBrok) bool {
	created := false
	if includeHost {
		hostDT := domain.Downtime{
			ID:         baseID + ":host:" + hostName,
			ObjectType: domain.ObjectHost,
			HostName:   hostName,
			Author:     author,
			Comment:    comment,
			StartTime:  start,
			EndTime:    end,
			Active:     active,
			CreatedAt:  now,
		}
		d.downtimes[hostDT.ID] = hostDT
		d.noteDowntimesPeakLocked()
		*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: hostDT})
		created = true
	}
	if includeSvcs {
		for _, svcDesc := range d.hostServices[hostName] {
			svcDT := domain.Downtime{
				ID:          baseID + ":svc:" + hostName + ":" + svcDesc,
				ObjectType:  domain.ObjectService,
				HostName:    hostName,
				ServiceDesc: svcDesc,
				Author:      author,
				Comment:     comment,
				StartTime:   start,
				EndTime:     end,
				Active:      active,
				CreatedAt:   now,
			}
			d.downtimes[svcDT.ID] = svcDT
			d.noteDowntimesPeakLocked()
			*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: svcDT})
			created = true
		}
	}
	return created
}

func (d *Daemon) cmdCancelDowntimeWithAlertsLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	dt, ok := d.downtimes[cmd.TargetID]
	if !ok {
		return fmt.Errorf("%w: unknown downtime %q", ErrNotFound, cmd.TargetID)
	}
	if cmd.ObjectType != "" && dt.ObjectType != cmd.ObjectType {
		return fmt.Errorf("%w: downtime %q does not match object type %q", ErrNotFound, cmd.TargetID, cmd.ObjectType)
	}
	wasActive := dt.Active
	dt.Cancelled = true
	dt.Active = false
	d.downtimes[dt.ID] = dt
	*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
	if wasActive {
		d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeCancelled, now, raised)
	}
	d.refreshDowntimesWithAlertsLocked(now, pending, raised)
	return nil
}

func (d *Daemon) putContactDowntimeLocked(cd domain.ContactDowntime) {
	if d.contactDowntimes == nil {
		d.contactDowntimes = make(map[string]domain.ContactDowntime)
	}
	if d.contactDowntimesByContact == nil {
		d.contactDowntimesByContact = make(map[string]map[string]struct{})
	}
	if prev, ok := d.contactDowntimes[cd.ID]; ok && prev.ContactName != cd.ContactName {
		if m := d.contactDowntimesByContact[prev.ContactName]; m != nil {
			delete(m, cd.ID)
			if len(m) == 0 {
				delete(d.contactDowntimesByContact, prev.ContactName)
			}
		}
	}
	d.contactDowntimes[cd.ID] = cd
	m := d.contactDowntimesByContact[cd.ContactName]
	if m == nil {
		m = make(map[string]struct{}, 1)
		d.contactDowntimesByContact[cd.ContactName] = m
	}
	m[cd.ID] = struct{}{}
}

func (d *Daemon) deleteContactDowntimeLocked(id string) {
	cd, ok := d.contactDowntimes[id]
	if !ok {
		return
	}
	delete(d.contactDowntimes, id)
	if m := d.contactDowntimesByContact[cd.ContactName]; m != nil {
		delete(m, id)
		if len(m) == 0 {
			delete(d.contactDowntimesByContact, cd.ContactName)
		}
	}
}

func (d *Daemon) cmdScheduleContactDowntimeLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	contactName := strings.TrimSpace(cmd.ContactName)
	if contactName == "" {
		return fmt.Errorf("contact_name is required")
	}
	start := now
	if cmd.StartTime != nil {
		start = cmd.StartTime.UTC()
	}
	end := start.Add(2 * time.Hour)
	if cmd.EndTime != nil {
		end = cmd.EndTime.UTC()
	}
	if !end.After(start) {
		return fmt.Errorf("contact downtime end_time must be after start_time")
	}
	id := strings.TrimSpace(cmd.TargetID)
	if id == "" {
		id = uuid.NewString()
	}
	cd := domain.ContactDowntime{
		ID:          id,
		ContactName: contactName,
		Author:      cmd.Author,
		Comment:     cmd.Comment,
		StartTime:   start,
		EndTime:     end,
		Active:      !now.Before(start) && now.Before(end),
		CreatedAt:   now,
	}
	d.putContactDowntimeLocked(cd)
	*pending = append(*pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})
	return nil
}

func (d *Daemon) cmdCancelContactDowntimeLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	cd, ok := d.contactDowntimes[cmd.TargetID]
	if !ok {
		return fmt.Errorf("%w: unknown contact downtime %q", ErrNotFound, cmd.TargetID)
	}
	cd.Cancelled = true
	cd.Active = false
	d.putContactDowntimeLocked(cd)
	*pending = append(*pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})
	return nil
}

func (d *Daemon) cmdAddCommentLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectService {
		key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		if _, ok := d.svcCfg[key]; !ok {
			return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
		}
	}
	c := domain.Comment{
		ID:          uuid.NewString(),
		ObjectType:  cmd.ObjectType,
		HostName:    cmd.HostName,
		ServiceDesc: cmd.ServiceDesc,
		Author:      cmd.Author,
		Content:     cmd.Comment,
		Persistent:  cmd.Persistent,
		CreatedAt:   now,
	}
	d.comments[c.ID] = c
	*pending = append(*pending, pendingBrok{typ: domain.BrokComment, ts: now, payload: c})
	return nil
}

func (d *Daemon) cmdDeleteAllCommentsLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectService {
		key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		if _, ok := d.svcCfg[key]; !ok {
			return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
		}
	}
	var deleted []string
	for id, c := range d.comments {
		if cmd.ObjectType == domain.ObjectHost {
			if c.ObjectType == domain.ObjectHost && c.HostName == cmd.HostName {
				deleted = append(deleted, id)
			}
		} else if c.ObjectType == domain.ObjectService && c.HostName == cmd.HostName && c.ServiceDesc == cmd.ServiceDesc {
			deleted = append(deleted, id)
		}
	}
	sort.Strings(deleted)
	for _, id := range deleted {
		delete(d.comments, id)
		*pending = append(*pending, pendingBrok{typ: domain.BrokCommentDelete, ts: now, payload: map[string]string{"id": id}})
	}
	return nil
}

func (d *Daemon) cmdSetChecksEnabledLocked(cmd domain.ExternalCommand, enabled bool, now time.Time, pending *[]pendingBrok) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	if cmd.IncludeServices && cmd.ServiceDesc == "" {
		for _, svcDesc := range d.hostServices[cmd.HostName] {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: svcDesc}
			st, ok := d.svcs[key]
			if !ok {
				continue
			}
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled && d.svcCfg[key].CheckCommand != "" && d.svcCfg[key].BPRule == "" {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, svcDesc, d.svcCfg[key].Realm, now, false)
			}
			*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		}
		if enabled {
			d.notifyCheckWaitersLocked()
		}
		return nil
	}
	if cmd.ObjectType == domain.ObjectHost {
		st := d.hosts[cmd.HostName]
		st.ActiveChecksEnabled = enabled
		st.UpdatedAt = now
		if enabled && cfg.CheckCommand != "" {
			d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", cfg.Realm, now, false)
			d.notifyCheckWaitersLocked()
		}
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	st, ok := d.svcs[key]
	if !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	st.ActiveChecksEnabled = enabled
	st.UpdatedAt = now
	if enabled && d.svcCfg[key].CheckCommand != "" && d.svcCfg[key].BPRule == "" {
		d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, d.svcCfg[key].Realm, now, false)
		d.notifyCheckWaitersLocked()
	}
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdSetBoolFlagLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, setHost func(*domain.HostStatus), setSvc func(*domain.ServiceStatus)) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	if cmd.IncludeServices && cmd.ServiceDesc == "" {
		for _, svcDesc := range d.hostServices[cmd.HostName] {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: svcDesc}
			st, ok := d.svcs[key]
			if !ok {
				continue
			}
			setSvc(st)
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		}
		return nil
	}
	if cmd.ObjectType == domain.ObjectHost {
		st := d.hosts[cmd.HostName]
		setHost(st)
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	st, ok := d.svcs[key]
	if !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	setSvc(st)
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdSetFlapDetectionWithAlertsLocked(cmd domain.ExternalCommand, enabled bool, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectHost {
		cfg.FlapDetectionEnabled = enabled
		d.hostCfg[cmd.HostName] = cfg
		st := d.hosts[cmd.HostName]
		wasFlapping := st.Flapping
		if !enabled {
			st.Flapping = false
			st.PercentStateChange = 0
		}
		st.ModifiedAttributes |= modAttrFlapDetectionEnabled
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		if !enabled && wasFlapping && raised != nil && st.NotificationsEnabled && !st.InDowntime &&
			(cfg.NotificationPeriod == "" || d.periods == nil || d.periods.IsActive(cfg.NotificationPeriod, now)) &&
			fsm.OptionAllowed(cfg.NotificationOptions, "f") {
			d.enqueueHostNotificationsLocked(cfg, st, fsm.NotificationEvent{
				Type: domain.NotificationFlappingDisabled, State: st.State.String(), Output: "Flap detection disabled",
			}, "", "", now, raised)
		}
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	svcCfg.FlapDetectionEnabled = enabled
	d.svcCfg[key] = svcCfg
	wasFlapping := st.Flapping
	if !enabled {
		st.Flapping = false
		st.PercentStateChange = 0
	}
	st.ModifiedAttributes |= modAttrFlapDetectionEnabled
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	if !enabled && wasFlapping && raised != nil && st.NotificationsEnabled && !st.InDowntime &&
		(svcCfg.NotificationPeriod == "" || d.periods == nil || d.periods.IsActive(svcCfg.NotificationPeriod, now)) &&
		fsm.OptionAllowed(svcCfg.NotificationOptions, "f") {
		d.enqueueServiceNotificationsLocked(svcCfg, st, fsm.NotificationEvent{
			Type: domain.NotificationFlappingDisabled, State: st.State.String(), Output: "Flap detection disabled",
		}, "", "", now, raised)
	}
	return nil
}

func (d *Daemon) cmdSendCustomNotificationLocked(cmd domain.ExternalCommand, now time.Time, raised *[]*queuedAlert) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectHost {
		d.enqueueHostCustomNotificationLocked(cfg, d.hosts[cmd.HostName], cmd.Author, cmd.Comment, cmd.Forced, cmd.Broadcast, now, raised)
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	d.enqueueServiceCustomNotificationLocked(svcCfg, st, cmd.Author, cmd.Comment, cmd.Forced, cmd.Broadcast, now, raised)
	return nil
}

const maxCheckIntervalSec = 365 * 24 * 3600 // 1 year cap

func (d *Daemon) cmdChangeCheckIntervalLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	intervalSec := cmd.IntervalSec
	if cmd.IntervalUnits > 0 {
		il := d.intervalLength
		if il <= 0 {
			il = 1
		}
		intervalSec = cmd.IntervalUnits * float64(il)
	}
	if math.IsNaN(intervalSec) || math.IsInf(intervalSec, 0) || intervalSec <= 0 || intervalSec > maxCheckIntervalSec {
		return fmt.Errorf("interval_sec must be between > 0 and %d seconds", maxCheckIntervalSec)
	}
	newInterval := time.Duration(intervalSec * float64(time.Second))
	if newInterval <= 0 {
		return fmt.Errorf("interval_sec must be > 0")
	}
	if cmd.ObjectType == domain.ObjectHost {
		cfg.CheckInterval = newInterval
		d.hostCfg[cmd.HostName] = cfg
		st := d.hosts[cmd.HostName]
		if st.ActiveChecksEnabled && cfg.CheckCommand != "" {
			due := now.Add(newInterval)
			d.rescheduleCheckDueLocked(domain.ObjectHost, cmd.HostName, "", cfg.Realm, due)
			st.NextCheck = &due
		}
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	svcCfg.CheckInterval = newInterval
	d.svcCfg[key] = svcCfg
	if st.ActiveChecksEnabled && svcCfg.CheckCommand != "" && svcCfg.BPRule == "" {
		due := now.Add(newInterval)
		d.rescheduleCheckDueLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, svcCfg.Realm, due)
		st.NextCheck = &due
	}
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdPassiveCheckResultLocked(cmd domain.ExternalCommand, pre *precomputedResult, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	ps := d.programStatusLocked()
	objType := domain.ObjectHost
	if cmd.ServiceDesc != "" {
		objType = domain.ObjectService
		key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		st, ok := d.svcs[key]
		if !ok {
			return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
		}
		if !ps.AcceptPassiveServiceChecks || !st.PassiveChecksEnabled {
			return fmt.Errorf("passive checks are disabled for service %s", key.String())
		}
	} else {
		st := d.hosts[cmd.HostName]
		if !ps.AcceptPassiveHostChecks || (st != nil && !st.PassiveChecksEnabled) {
			return fmt.Errorf("passive checks are disabled for host %q", cmd.HostName)
		}
	}
	res := domain.CheckResult{
		ObjectType:  objType,
		HostName:    cmd.HostName,
		ServiceDesc: cmd.ServiceDesc,
		ExitCode:    cmd.ExitCode,
		Output:      cmd.Output,
		LongOutput:  cmd.LongOutput,
		PerfdataRaw: cmd.PerfdataRaw,
		CheckTime:   now,
		Passive:     true,
	}
	var dirtyBPs map[domain.ServiceKey]struct{}
	_, stateChanged := d.applyCheckResultLocked(res, pre, nil, now, pending, raised, outcomes)
	if stateChanged {
		d.markDirtyBPsLocked(&dirtyBPs, objType, cmd.HostName, cmd.ServiceDesc)
		if len(dirtyBPs) > 0 {
			if d.evaluateDirtyBPRulesLocked(dirtyBPs, now, pending, raised, outcomes) {
				stateChanged = true
			}
		}
	}
	d.finalizeCheckPipelineLocked(stateChanged, *outcomes, now, pending, raised)
	return nil
}

func downtimeWindow(cmd domain.ExternalCommand, now time.Time) (start, end time.Time, err error) {
	start = now
	if cmd.StartTime != nil {
		start = cmd.StartTime.UTC()
	}
	end = start.Add(2 * time.Hour)
	if cmd.EndTime != nil {
		end = cmd.EndTime.UTC()
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, fmt.Errorf("downtime end_time must be after start_time")
	}
	return start, end, nil
}

func (d *Daemon) refreshExpiredAcksLocked(now time.Time, pending *[]pendingBrok) {
	if len(d.acks) == 0 {
		return
	}
	var (
		expiredHosts []string
		expiredSvcs  []domain.ServiceKey
	)
	for id, a := range d.acks {
		if !a.Active || a.ExpiresAt == nil || now.Before(*a.ExpiresAt) {
			continue
		}
		a.Active = false
		*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
		d.deleteAckLocked(id)
		if a.ObjectType == domain.ObjectHost {
			expiredHosts = appendUniqueString(expiredHosts, a.HostName)
		} else {
			key := domain.ServiceKey{HostName: a.HostName, Description: a.ServiceDesc}
			if !slices.Contains(expiredSvcs, key) {
				expiredSvcs = append(expiredSvcs, key)
			}
		}
	}
	if len(expiredHosts) == 0 && len(expiredSvcs) == 0 {
		return
	}
	for _, hName := range expiredHosts {
		hasActive := false
		for id := range d.acksByObj[makeCheckKey(domain.ObjectHost, hName, "")] {
			if a, ok := d.acks[id]; ok && a.Active {
				hasActive = true
				break
			}
		}
		if !hasActive {
			if st, ok := d.hosts[hName]; ok && st.Acknowledged {
				st.Acknowledged = false
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
	}
	for _, sk := range expiredSvcs {
		hasActive := false
		for id := range d.acksByObj[makeCheckKey(domain.ObjectService, sk.HostName, sk.Description)] {
			if a, ok := d.acks[id]; ok && a.Active {
				hasActive = true
				break
			}
		}
		if !hasActive {
			if st, ok := d.svcs[sk]; ok && st.Acknowledged {
				st.Acknowledged = false
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
			}
		}
	}
}

func (d *Daemon) clearNonStickyAcksLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time, pending *[]pendingBrok) {
	for id := range d.acksByObj[makeCheckKey(obj, hostName, svcDesc)] {
		if a, ok := d.acks[id]; ok && a.Active && !a.Sticky {
			a.Active = false
			*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
			d.deleteAckLocked(id)
		}
	}
}

func (d *Daemon) clearNonPersistentAcksLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time, pending *[]pendingBrok) {
	for id := range d.acksByObj[makeCheckKey(obj, hostName, svcDesc)] {
		if a, ok := d.acks[id]; ok && a.Active && !a.Persistent {
			a.Active = false
			*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
			d.deleteAckLocked(id)
		}
	}
}

func (d *Daemon) refreshDowntimesLocked(now time.Time, pending *[]pendingBrok) {
	d.refreshDowntimesWithAlertsLocked(now, pending, nil)
}

// refreshDowntimesWithAlertsLocked reconciles fixed, flexible, and triggered downtime windows
// in O(active_downtimes) and emits DOWNTIME_START / DOWNTIME_END notifications.
func (d *Daemon) refreshDowntimesWithAlertsLocked(now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) {
	if len(d.downtimes) == 0 && len(d.contactDowntimes) == 0 && !d.hasActiveDowntime &&
		len(d.activeHostDowntimes) == 0 && len(d.activeSvcDowntimes) == 0 {
		return
	}

	nextHostDepth := make(map[string]int)
	nextSvcDepth := make(map[domain.ServiceKey]int)
	pruneCutoff := now.Add(-1 * time.Hour)

	// Pass 1: evaluate fixed and flexible downtimes directly from window/state.
	for id, dt := range d.downtimes {
		prevActive := dt.Active
		var active bool
		if dt.Cancelled {
			active = false
		} else if dt.Fixed || dt.Duration <= 0 {
			if dt.TriggeredBy == "" {
				active = !now.Before(dt.StartTime) && now.Before(dt.EndTime)
			} else {
				active = prevActive && now.Before(dt.EndTime)
			}
		} else {
			// Flexible downtime: starts when object is in problem state within [StartTime, EndTime]
			// (or triggered by parent downtime in Pass 2) and lasts for dt.Duration.
			if dt.StartedAt != nil && !dt.StartedAt.IsZero() {
				active = now.Before(dt.StartedAt.Add(dt.Duration))
			} else if dt.TriggeredBy == "" && !now.Before(dt.StartTime) && now.Before(dt.EndTime) {
				isProb := false
				if dt.ObjectType == domain.ObjectHost {
					if st := d.hosts[dt.HostName]; st != nil && st.State.IsProblem() {
						isProb = true
					}
				} else if st := d.svcs[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]; st != nil && st.State.IsProblem() {
					isProb = true
				}
				if isProb {
					ts := now
					dt.StartedAt = &ts
					active = true
				}
			}
		}
		if active != prevActive || (active && dt.StartedAt == nil) {
			if active && dt.StartedAt == nil {
				ts := now
				dt.StartedAt = &ts
			}
			dt.Active = active
			d.downtimes[id] = dt
			*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
			if raised != nil {
				if active && !prevActive {
					d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeStart, now, raised)
				} else if !active && prevActive && !dt.Cancelled {
					d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeEnd, now, raised)
				}
			}
		}
	}

	// Pass 2: activate triggered downtimes whose parent downtime is active.
	for id, dt := range d.downtimes {
		if dt.Cancelled || dt.Active || dt.TriggeredBy == "" {
			continue
		}
		parentID := dt.TriggeredBy
		if _, ok := d.downtimes[parentID]; !ok {
			// Also allow referencing parent by numeric trigger_id string.
			var numID int64
			if _, err := fmt.Sscanf(parentID, "%d", &numID); err == nil {
				if mapped, okM := d.downtimeByTriggerID[numID]; okM {
					parentID = mapped
				}
			}
		}
		parent, ok := d.downtimes[parentID]
		if !ok || !parent.Active {
			continue
		}
		if now.Before(dt.StartTime) || !now.Before(dt.EndTime) {
			continue
		}
		ts := now
		dt.StartedAt = &ts
		dt.Active = true
		d.downtimes[id] = dt
		*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		if raised != nil {
			d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeStart, now, raised)
		}
	}

	for id, dt := range d.downtimes {
		if dt.Active {
			if dt.ObjectType == domain.ObjectHost {
				nextHostDepth[dt.HostName]++
			} else {
				nextSvcDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
			}
		} else if dt.Cancelled || dt.EndTime.Before(pruneCutoff) {
			if dt.TriggerID > 0 {
				delete(d.downtimeByTriggerID, dt.TriggerID)
			}
			delete(d.downtimes, id)
		}
	}

	for name, depth := range nextHostDepth {
		if h, ok := d.hosts[name]; ok && (depth != h.DowntimeDepth || !h.InDowntime) {
			h.DowntimeDepth = depth
			h.InDowntime = depth > 0
			h.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(h, now))
		}
	}
	for name := range d.activeHostDowntimes {
		if _, stillActive := nextHostDepth[name]; stillActive {
			continue
		}
		if h, ok := d.hosts[name]; ok && (h.DowntimeDepth != 0 || h.InDowntime) {
			h.DowntimeDepth = 0
			h.InDowntime = false
			h.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(h, now))
		}
	}

	for key, depth := range nextSvcDepth {
		if s, ok := d.svcs[key]; ok && (depth != s.DowntimeDepth || !s.InDowntime) {
			s.DowntimeDepth = depth
			s.InDowntime = depth > 0
			s.UpdatedAt = now
			*pending = append(*pending, d.prepareServiceBrokLocked(s, now))
		}
	}
	for key := range d.activeSvcDowntimes {
		if _, stillActive := nextSvcDepth[key]; stillActive {
			continue
		}
		if s, ok := d.svcs[key]; ok && (s.DowntimeDepth != 0 || s.InDowntime) {
			s.DowntimeDepth = 0
			s.InDowntime = false
			s.UpdatedAt = now
			*pending = append(*pending, d.prepareServiceBrokLocked(s, now))
		}
	}

	d.activeHostDowntimes = nextHostDepth
	d.activeSvcDowntimes = nextSvcDepth
	d.hasActiveDowntime = len(nextHostDepth) > 0 || len(nextSvcDepth) > 0

	for id, cd := range d.contactDowntimes {
		active := !cd.Cancelled && !now.Before(cd.StartTime) && now.Before(cd.EndTime)
		if active != cd.Active {
			cd.Active = active
			d.putContactDowntimeLocked(cd)
			*pending = append(*pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})
		}
		if !active && (cd.Cancelled || cd.EndTime.Before(pruneCutoff)) {
			d.deleteContactDowntimeLocked(id)
		}
	}
}
