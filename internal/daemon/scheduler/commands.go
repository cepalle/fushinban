// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
)

// ExecuteCommand executes an operator external command atomically.
func (d *Daemon) ExecuteCommand(cmd domain.ExternalCommand) error {
	var (
		pending   []pendingBrok
		outboxOps []outboxOp
		deferred  []deferredNotification
		commit    brokCommit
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

	var execErr error
	switch cmd.Kind {
	case domain.CmdForceCheck:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		if cmd.ObjectType == domain.ObjectHost {
			cfg := d.hostCfg[cmd.HostName]
			d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", cfg.Realm, now, true)
			d.hosts[cmd.HostName].NextCheck = &now
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: d.hosts[cmd.HostName].Clone()})
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			cfg, ok := d.svcCfg[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			if cfg.BPRule != "" {
				d.evaluateBPRulesLocked(now, &pending, &outboxOps, &deferred)
				d.recomputeImpactGraphLocked(now, &pending)
				d.flushDeferredNotificationsLocked(deferred, now, &outboxOps)
				deferred = nil
			} else {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, cfg.Realm, now, true)
				d.svcs[key].NextCheck = &now
				pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: d.svcs[key].Clone()})
			}
		}

	case domain.CmdAcknowledge:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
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
		}
		if cmd.ObjectType == domain.ObjectHost {
			st := d.hosts[cmd.HostName]
			st.Acknowledged = true
			st.UpdatedAt = now
			d.acks[ack.ID] = ack
			pending = append(pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: ack})
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
			if cmd.Notify {
				d.enqueueHostNotificationsLocked(d.hostCfg[cmd.HostName], st, fsm.NotificationEvent{
					Type: domain.NotificationAcknowledgement, State: st.State.String(), Output: st.Output,
				}, cmd.Author, cmd.Comment, now, &outboxOps)
			}
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			st.Acknowledged = true
			st.UpdatedAt = now
			d.acks[ack.ID] = ack
			pending = append(pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: ack})
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
			if cmd.Notify {
				d.enqueueServiceNotificationsLocked(d.svcCfg[key], st, fsm.NotificationEvent{
					Type: domain.NotificationAcknowledgement, State: st.State.String(), Output: st.Output,
				}, cmd.Author, cmd.Comment, now, &outboxOps)
			}
		}

	case domain.CmdRemoveAck:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		for id, a := range d.acks {
			if a.Active && a.ObjectType == cmd.ObjectType && a.HostName == cmd.HostName && a.ServiceDesc == cmd.ServiceDesc {
				a.Active = false
				d.acks[id] = a
				pending = append(pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
			}
		}
		if cmd.ObjectType == domain.ObjectHost {
			if st, ok := d.hosts[cmd.HostName]; ok {
				st.Acknowledged = false
				st.UpdatedAt = now
				pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
			}
		} else if st, ok := d.svcs[domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}]; ok {
			st.Acknowledged = false
			st.UpdatedAt = now
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
		}

	case domain.CmdScheduleDowntime:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		if cmd.ObjectType == domain.ObjectService {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			if _, ok := d.svcCfg[key]; !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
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
			execErr = fmt.Errorf("downtime end_time must be after start_time")
			break
		}
		dt := domain.Downtime{
			ID:          uuid.NewString(),
			ObjectType:  cmd.ObjectType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			Author:      cmd.Author,
			Comment:     cmd.Comment,
			StartTime:   start,
			EndTime:     end,
			Active:      !now.Before(start) && now.Before(end),
			CreatedAt:   now,
		}
		d.downtimes[dt.ID] = dt
		d.hasActiveDowntime = true
		pending = append(pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		d.refreshDowntimesLocked(now, &pending)

	case domain.CmdCancelDowntime:
		dt, ok := d.downtimes[cmd.TargetID]
		if !ok {
			execErr = fmt.Errorf("unknown downtime %q", cmd.TargetID)
			break
		}
		dt.Cancelled = true
		dt.Active = false
		d.downtimes[dt.ID] = dt
		pending = append(pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		d.refreshDowntimesLocked(now, &pending)

	case domain.CmdScheduleContactDowntime:
		contactName := strings.TrimSpace(cmd.ContactName)
		if contactName == "" {
			execErr = fmt.Errorf("contact_name is required")
			break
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
			execErr = fmt.Errorf("contact downtime end_time must be after start_time")
			break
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
		d.contactDowntimes[cd.ID] = cd
		pending = append(pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})

	case domain.CmdCancelContactDowntime:
		cd, ok := d.contactDowntimes[cmd.TargetID]
		if !ok {
			execErr = fmt.Errorf("unknown contact downtime %q", cmd.TargetID)
			break
		}
		cd.Cancelled = true
		cd.Active = false
		d.contactDowntimes[cd.ID] = cd
		pending = append(pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})

	case domain.CmdAddComment:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		if cmd.ObjectType == domain.ObjectService {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			if _, ok := d.svcCfg[key]; !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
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
		pending = append(pending, pendingBrok{typ: domain.BrokComment, ts: now, payload: c})

	case domain.CmdDeleteComment:
		delete(d.comments, cmd.TargetID)
		pending = append(pending, pendingBrok{typ: domain.BrokCommentDelete, ts: now, payload: map[string]string{"id": cmd.TargetID}})

	case domain.CmdEnableChecks, domain.CmdDisableChecks:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		enabled := cmd.Kind == domain.CmdEnableChecks
		if cmd.ObjectType == domain.ObjectHost {
			st := d.hosts[cmd.HostName]
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled {
				d.scheduleItemLocked(domain.ObjectHost, cmd.HostName, "", d.hostCfg[cmd.HostName].Realm, now, false)
			}
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			st.ActiveChecksEnabled = enabled
			st.UpdatedAt = now
			if enabled && d.svcCfg[key].BPRule == "" {
				d.scheduleItemLocked(domain.ObjectService, cmd.HostName, cmd.ServiceDesc, d.svcCfg[key].Realm, now, false)
			}
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
		}

	case domain.CmdEnableNotifications, domain.CmdDisableNotifications:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		enabled := cmd.Kind == domain.CmdEnableNotifications
		if cmd.ObjectType == domain.ObjectHost {
			st := d.hosts[cmd.HostName]
			st.NotificationsEnabled = enabled
			st.UpdatedAt = now
			pending = append(pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: st.Clone()})
		} else {
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			st, ok := d.svcs[key]
			if !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
			st.NotificationsEnabled = enabled
			st.UpdatedAt = now
			pending = append(pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: st.Clone()})
		}

	case domain.CmdPassiveCheckResult:
		if _, ok := d.hostCfg[cmd.HostName]; !ok {
			execErr = fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
			break
		}
		objType := domain.ObjectHost
		if cmd.ServiceDesc != "" {
			objType = domain.ObjectService
			key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
			if _, ok := d.svcCfg[key]; !ok {
				execErr = fmt.Errorf("unknown service %s", key.String())
				break
			}
		}
		res := domain.CheckResult{
			ObjectType:  objType,
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			ExitCode:    cmd.ExitCode,
			Output:      cmd.Output,
			PerfdataRaw: cmd.PerfdataRaw,
			CheckTime:   now,
			Passive:     true,
		}
		var dirtyBPs map[domain.ServiceKey]struct{}
		stateChanged := d.applyCheckResultLocked(res, nil, now, &pending, &outboxOps, &deferred)
		if stateChanged {
			d.markDirtyBPsLocked(&dirtyBPs, objType, cmd.HostName, cmd.ServiceDesc)
			if len(dirtyBPs) > 0 {
				d.evaluateDirtyBPRulesLocked(dirtyBPs, now, &pending, &outboxOps, &deferred)
			}
			d.recomputeImpactGraphLocked(now, &pending)
		}
		d.flushDeferredNotificationsLocked(deferred, now, &outboxOps)

	default:
		execErr = fmt.Errorf("unsupported command %q", cmd.Kind)
	}

	d.syncQueueStatsLocked()
	if execErr == nil {
		commit = d.beginBrokCommitLocked(pending)
	}
	d.mu.Unlock()

	if execErr != nil {
		return execErr
	}
	d.finishBrokCommit(commit)
	d.runOutboxOps(outboxOps)
	return nil
}

func (d *Daemon) clearNonPersistentAcksLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time, pending *[]pendingBrok) {
	for id, a := range d.acks {
		if a.Active && !a.Persistent && a.ObjectType == obj && a.HostName == hostName && a.ServiceDesc == svcDesc {
			a.Active = false
			*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
			delete(d.acks, id)
		}
	}
}

// refreshDowntimesLocked reconciles downtime windows in O(active_downtimes) using indexed maps
// instead of scanning all hosts and services every second.
func (d *Daemon) refreshDowntimesLocked(now time.Time, pending *[]pendingBrok) {
	if len(d.downtimes) == 0 && len(d.contactDowntimes) == 0 && !d.hasActiveDowntime &&
		len(d.activeHostDowntimes) == 0 && len(d.activeSvcDowntimes) == 0 {
		return
	}

	nextHostDepth := make(map[string]int)
	nextSvcDepth := make(map[domain.ServiceKey]int)
	pruneCutoff := now.Add(-1 * time.Hour)

	for id, dt := range d.downtimes {
		active := !dt.Cancelled && !now.Before(dt.StartTime) && now.Before(dt.EndTime)
		if active != dt.Active {
			dt.Active = active
			d.downtimes[id] = dt
			*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		}
		if active {
			if dt.ObjectType == domain.ObjectHost {
				nextHostDepth[dt.HostName]++
			} else {
				nextSvcDepth[domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}]++
			}
		} else if dt.Cancelled || dt.EndTime.Before(pruneCutoff) {
			delete(d.downtimes, id)
		}
	}

	for name, depth := range nextHostDepth {
		if h, ok := d.hosts[name]; ok && (depth != h.DowntimeDepth || !h.InDowntime) {
			h.DowntimeDepth = depth
			h.InDowntime = depth > 0
			h.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: h.Clone()})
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
			*pending = append(*pending, pendingBrok{typ: domain.BrokHostStatus, ts: now, payload: h.Clone()})
		}
	}

	for key, depth := range nextSvcDepth {
		if s, ok := d.svcs[key]; ok && (depth != s.DowntimeDepth || !s.InDowntime) {
			s.DowntimeDepth = depth
			s.InDowntime = depth > 0
			s.UpdatedAt = now
			*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: s.Clone()})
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
			*pending = append(*pending, pendingBrok{typ: domain.BrokServiceStatus, ts: now, payload: s.Clone()})
		}
	}

	d.activeHostDowntimes = nextHostDepth
	d.activeSvcDowntimes = nextSvcDepth
	d.hasActiveDowntime = len(nextHostDepth) > 0 || len(nextSvcDepth) > 0

	for id, cd := range d.contactDowntimes {
		active := !cd.Cancelled && !now.Before(cd.StartTime) && now.Before(cd.EndTime)
		if active != cd.Active {
			cd.Active = active
			d.contactDowntimes[id] = cd
			*pending = append(*pending, pendingBrok{typ: domain.BrokContactDowntime, ts: now, payload: cd})
		}
		if !active && (cd.Cancelled || cd.EndTime.Before(pruneCutoff)) {
			delete(d.contactDowntimes, id)
		}
	}
}
