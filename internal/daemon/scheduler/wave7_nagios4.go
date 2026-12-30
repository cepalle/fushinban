// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

// Nagios 4.x modified attribute bit flags (subset aligned with Nagios Core common.h).
const (
	modAttrNotificationsEnabled uint64 = 1 << 0
	modAttrActiveChecksEnabled  uint64 = 1 << 1
	modAttrPassiveChecksEnabled uint64 = 1 << 2
	modAttrEventHandlerEnabled  uint64 = 1 << 3
	modAttrFlapDetectionEnabled uint64 = 1 << 4
	modAttrNormalCheckInterval  uint64 = 1 << 6
	modAttrRetryCheckInterval   uint64 = 1 << 7
	modAttrEventHandlerCommand  uint64 = 1 << 8
	modAttrCheckCommand         uint64 = 1 << 9
	modAttrMaxCheckAttempts     uint64 = 1 << 10
	modAttrCheckTimeperiod      uint64 = 1 << 11
	modAttrCustomVariable       uint64 = 1 << 12
	modAttrNotificationTimeper  uint64 = 1 << 13
	modAttrNotificationOptions  uint64 = 1 << 14
)

// Nagios 4.x retained attribute mask bits (used when Retained*AttributeMask != 0).
const (
	retainMaskNotificationsEnabled = 1 << 0
	retainMaskActiveChecksEnabled  = 1 << 1
	retainMaskPassiveChecksEnabled = 1 << 2
	retainMaskEventHandlerEnabled  = 1 << 3
	retainMaskFlapDetectionEnabled = 1 << 4
)

func parseServiceParentKey(defaultHost, raw string) domain.ServiceKey {
	if h, d, ok := strings.Cut(raw, "/"); ok && strings.TrimSpace(h) != "" && strings.TrimSpace(d) != "" {
		return domain.ServiceKey{HostName: strings.TrimSpace(h), Description: strings.TrimSpace(d)}
	}
	return domain.ServiceKey{HostName: defaultHost, Description: strings.TrimSpace(raw)}
}

func buildServiceParentsIndex(svcs map[domain.ServiceKey]domain.Service) map[domain.ServiceKey][]domain.ServiceKey {
	var out map[domain.ServiceKey][]domain.ServiceKey
	for k, s := range svcs {
		if len(s.Parents) == 0 {
			continue
		}
		if out == nil {
			out = make(map[domain.ServiceKey][]domain.ServiceKey)
		}
		parents := make([]domain.ServiceKey, 0, len(s.Parents))
		for _, p := range s.Parents {
			pk := parseServiceParentKey(s.HostName, p)
			if pk != k {
				parents = append(parents, pk)
			}
		}
		if len(parents) > 0 {
			out[k] = parents
		}
	}
	return out
}

func (d *Daemon) resolveTimezoneLocationLocked() *time.Location {
	if d.globalSettings.UseTimezone == "" {
		return time.UTC
	}
	loc, err := timeperiod.ResolveTimezone(d.globalSettings.UseTimezone)
	if err != nil || loc == nil {
		return time.UTC
	}
	return loc
}

// updateHostEventAndProblemIDsLocked maintains Nagios 4.x LastState, EventID,
// LastEventID, ProblemID, LastProblemID, and EventStartTime on host checks.
func (d *Daemon) updateHostEventAndProblemIDsLocked(st *domain.HostStatus, prevState domain.HostState, passive bool, now time.Time) {
	if passive {
		st.CheckType = 1
	} else {
		st.CheckType = 0
	}
	if st.State == prevState {
		return
	}
	st.LastState = prevState
	d.eventStartTime = now
	if st.EventID > 0 {
		st.LastEventID = st.EventID
	}
	st.EventID = d.nextEventID.Add(1)
	if st.State.IsProblem() {
		if st.ProblemID == 0 {
			st.ProblemID = d.nextProblemID.Add(1)
		}
	} else if st.State == domain.HostUp {
		if st.ProblemID > 0 {
			st.LastProblemID = st.ProblemID
		}
		st.ProblemID = 0
	}
}

// updateSvcEventAndProblemIDsLocked maintains Nagios 4.x LastState, EventID,
// LastEventID, ProblemID, LastProblemID, and EventStartTime on service checks.
func (d *Daemon) updateSvcEventAndProblemIDsLocked(st *domain.ServiceStatus, prevState domain.ServiceState, passive bool, now time.Time) {
	if passive {
		st.CheckType = 1
	} else {
		st.CheckType = 0
	}
	if st.State == prevState {
		return
	}
	st.LastState = prevState
	d.eventStartTime = now
	if st.EventID > 0 {
		st.LastEventID = st.EventID
	}
	st.EventID = d.nextEventID.Add(1)
	if st.State.IsProblem() {
		if st.ProblemID == 0 {
			st.ProblemID = d.nextProblemID.Add(1)
		}
	} else if st.State == domain.ServiceOK {
		if st.ProblemID > 0 {
			st.LastProblemID = st.ProblemID
		}
		st.ProblemID = 0
	}
}

func (d *Daemon) applyServiceCheckTimeoutStateLocked(res *domain.CheckResult) {
	if res == nil || res.ObjectType != domain.ObjectService {
		return
	}
	stateStr := strings.ToLower(strings.TrimSpace(d.globalSettings.ServiceCheckTimeoutState))
	if stateStr == "" {
		return
	}
	if !strings.Contains(strings.ToLower(res.Output), "timed out") && !strings.Contains(strings.ToLower(res.Error), "deadline") {
		return
	}
	switch stateStr {
	case "o", "ok", "0":
		res.ExitCode = int(domain.ServiceOK)
	case "w", "warning", "1":
		res.ExitCode = int(domain.ServiceWarning)
	case "c", "critical", "2":
		res.ExitCode = int(domain.ServiceCritical)
	case "u", "unknown", "3":
		res.ExitCode = int(domain.ServiceUnknown)
	}
}

// applySkipStatusLocked forces a Nagios 4.4/4.5 skip-check status (-1 means no change)
// when a check is skipped due to dependency, service parent, or host-down suppression.
func (d *Daemon) applySkipStatusLocked(
	objType domain.ObjectType,
	hostName, svcDesc string,
	statusCode *int,
	now time.Time,
	pending *[]pendingBrok,
) {
	if statusCode == nil || *statusCode < 0 || *statusCode > 3 {
		return
	}
	if objType == domain.ObjectHost {
		st := d.hosts[hostName]
		if st == nil {
			return
		}
		desired := domain.HostStateFromExitCode(*statusCode)
		if st.State == desired {
			return
		}
		prev := st.State
		st.State = desired
		st.LastHardState = desired
		st.StateType = domain.StateHard
		st.Output = fmt.Sprintf("Skipped check status override (%s)", desired.String())
		ts := now
		st.LastStateChange = &ts
		st.LastHardStateChange = &ts
		st.UpdatedAt = now
		d.updateHostEventAndProblemIDsLocked(st, prev, false, now)
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return
	}
	sk := domain.ServiceKey{HostName: hostName, Description: svcDesc}
	st := d.svcs[sk]
	if st == nil {
		return
	}
	desired := domain.ServiceStateFromExitCode(*statusCode)
	if st.State == desired {
		return
	}
	prev := st.State
	st.State = desired
	st.LastHardState = desired
	st.StateType = domain.StateHard
	st.Output = fmt.Sprintf("Skipped check status override (%s)", desired.String())
	ts := now
	st.LastStateChange = &ts
	st.LastHardStateChange = &ts
	st.UpdatedAt = now
	d.updateSvcEventAndProblemIDsLocked(st, prev, false, now)
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
}

func (d *Daemon) emitStalkingNotificationHistoryLocked(
	objType domain.ObjectType,
	hostName, svcDesc string,
	stalkingOpts []string,
	stateStr string,
	stateType domain.StateType,
	attempt int,
	output string,
	now time.Time,
) {
	if !domain.StalkingOptionAllowed(stalkingOpts, "N") {
		return
	}
	entry := domain.StateHistoryEntry{
		ObjectType:  objType,
		HostName:    hostName,
		ServiceDesc: svcDesc,
		State:       stateStr,
		StateType:   stateType,
		Attempt:     attempt,
		Output:      output,
		OccurredAt:  now,
	}
	d.pendingNotifStalk = append(d.pendingNotifStalk, pendingBrok{
		typ:     domain.BrokStateHistory,
		ts:      now,
		payload: entry,
	})
}

func (d *Daemon) expandContactGroupMembersLocked(groupName string) []string {
	cg, ok := d.contactGrps[groupName]
	if !ok {
		return nil
	}
	out := append([]string(nil), cg.Members...)
	sort.Strings(out)
	return out
}

func splitOptionTokens(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// dispatchNagios4CommandLocked handles the 32 Nagios 4.5 external commands added in Wave 6/7.
func (d *Daemon) dispatchNagios4CommandLocked(
	cmd domain.ExternalCommand,
	now time.Time,
	pending *[]pendingBrok,
	raised *[]*queuedAlert,
) (handled bool, err error) {
	switch cmd.Kind {
	// Contact / ContactGroup notification toggles
	case domain.CmdEnableContactHostNotifications, domain.CmdDisableContactHostNotifications:
		c, ok := d.contacts[cmd.ContactName]
		if !ok {
			return true, fmt.Errorf("%w: unknown contact %q", ErrNotFound, cmd.ContactName)
		}
		c.HostNotificationsEnabled = cmd.Kind == domain.CmdEnableContactHostNotifications
		d.contacts[cmd.ContactName] = c
		return true, nil
	case domain.CmdEnableContactSvcNotifications, domain.CmdDisableContactSvcNotifications:
		c, ok := d.contacts[cmd.ContactName]
		if !ok {
			return true, fmt.Errorf("%w: unknown contact %q", ErrNotFound, cmd.ContactName)
		}
		c.ServiceNotificationsEnabled = cmd.Kind == domain.CmdEnableContactSvcNotifications
		d.contacts[cmd.ContactName] = c
		return true, nil
	case domain.CmdEnableContactGroupHostNotifications, domain.CmdDisableContactGroupHostNotifications:
		enabled := cmd.Kind == domain.CmdEnableContactGroupHostNotifications
		members := d.expandContactGroupMembersLocked(cmd.ContactGroup)
		if len(members) == 0 {
			if _, ok := d.contactGrps[cmd.ContactGroup]; !ok {
				return true, fmt.Errorf("%w: unknown contactgroup %q", ErrNotFound, cmd.ContactGroup)
			}
		}
		for _, m := range members {
			if c, ok := d.contacts[m]; ok {
				c.HostNotificationsEnabled = enabled
				d.contacts[m] = c
			}
		}
		return true, nil
	case domain.CmdEnableContactGroupSvcNotifications, domain.CmdDisableContactGroupSvcNotifications:
		enabled := cmd.Kind == domain.CmdEnableContactGroupSvcNotifications
		members := d.expandContactGroupMembersLocked(cmd.ContactGroup)
		if len(members) == 0 {
			if _, ok := d.contactGrps[cmd.ContactGroup]; !ok {
				return true, fmt.Errorf("%w: unknown contactgroup %q", ErrNotFound, cmd.ContactGroup)
			}
		}
		for _, m := range members {
			if c, ok := d.contacts[m]; ok {
				c.ServiceNotificationsEnabled = enabled
				d.contacts[m] = c
			}
		}
		return true, nil

	// Host + child notifications (BFS over parents)
	case domain.CmdEnableHostAndChildNotifications, domain.CmdDisableHostAndChildNotifications:
		if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
			return true, err
		}
		enabled := cmd.Kind == domain.CmdEnableHostAndChildNotifications
		targets := append([]string{cmd.HostName}, d.childHostsLocked(cmd.HostName)...)
		for _, hName := range targets {
			if st := d.hosts[hName]; st != nil {
				st.NotificationsEnabled = enabled
				st.ModifiedAttributes |= modAttrNotificationsEnabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
		return true, nil
	case domain.CmdEnableAllNotificationsBeyondHost, domain.CmdDisableAllNotificationsBeyondHost:
		if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
			return true, err
		}
		enabled := cmd.Kind == domain.CmdEnableAllNotificationsBeyondHost
		for _, hName := range d.childHostsLocked(cmd.HostName) {
			if st := d.hosts[hName]; st != nil {
				st.NotificationsEnabled = enabled
				st.ModifiedAttributes |= modAttrNotificationsEnabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
			for _, svcDesc := range d.hostServices[hName] {
				if st := d.svcs[domain.ServiceKey{HostName: hName, Description: svcDesc}]; st != nil {
					st.NotificationsEnabled = enabled
					st.ModifiedAttributes |= modAttrNotificationsEnabled
					st.UpdatedAt = now
					*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
				}
			}
		}
		return true, nil

	// Group passive checks & servicegroup host commands
	case domain.CmdEnableHostgroupPassiveChecks, domain.CmdDisableHostgroupPassiveChecks:
		enabled := cmd.Kind == domain.CmdEnableHostgroupPassiveChecks
		for _, hName := range d.hostsInGroupLocked(cmd.HostGroup) {
			if cmd.IncludeServices || cmd.ObjectType == domain.ObjectService {
				for _, desc := range d.hostServices[hName] {
					if st := d.svcs[domain.ServiceKey{HostName: hName, Description: desc}]; st != nil {
						st.PassiveChecksEnabled = enabled
						st.ModifiedAttributes |= modAttrPassiveChecksEnabled
						st.UpdatedAt = now
						*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
					}
				}
			} else if st := d.hosts[hName]; st != nil {
				st.PassiveChecksEnabled = enabled
				st.ModifiedAttributes |= modAttrPassiveChecksEnabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
		return true, nil
	case domain.CmdEnableServicegroupPassiveChecks, domain.CmdDisableServicegroupPassiveChecks:
		enabled := cmd.Kind == domain.CmdEnableServicegroupPassiveChecks
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			if st := d.svcs[k]; st != nil {
				st.PassiveChecksEnabled = enabled
				st.ModifiedAttributes |= modAttrPassiveChecksEnabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
			}
		}
		return true, nil
	case domain.CmdEnableServicegroupHostChecks, domain.CmdDisableServicegroupHostChecks:
		enabled := cmd.Kind == domain.CmdEnableServicegroupHostChecks
		seen := make(map[string]bool)
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			if seen[k.HostName] {
				continue
			}
			seen[k.HostName] = true
			if st := d.hosts[k.HostName]; st != nil {
				st.ActiveChecksEnabled = enabled
				st.ModifiedAttributes |= modAttrActiveChecksEnabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
		return true, nil
	case domain.CmdEnableServicegroupHostNotifications, domain.CmdDisableServicegroupHostNotifications:
		enabled := cmd.Kind == domain.CmdEnableServicegroupHostNotifications
		seen := make(map[string]bool)
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			if seen[k.HostName] {
				continue
			}
			seen[k.HostName] = true
			if st := d.hosts[k.HostName]; st != nil {
				st.NotificationsEnabled = enabled
				st.ModifiedAttributes |= modAttrNotificationsEnabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
		return true, nil

	// Adaptive Nagios 4 attribute changes
	case domain.CmdChangeCheckCommand:
		cfg, err := d.requireOwnedHostLocked(cmd.HostName)
		if err != nil {
			return true, err
		}
		newCmd := strings.TrimSpace(cmd.CommandName)
		if newCmd == "" {
			return true, fmt.Errorf("command_name is required")
		}
		if cmd.ObjectType == domain.ObjectHost {
			cfg.CheckCommand = newCmd
			d.hostCfg[cmd.HostName] = cfg
			st := d.hosts[cmd.HostName]
			st.CheckCommand = newCmd
			st.ModifiedAttributes |= modAttrCheckCommand
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			return true, nil
		}
		sk := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		svcCfg, ok := d.svcCfg[sk]
		st, okS := d.svcs[sk]
		if !ok || !okS {
			return true, fmt.Errorf("%w: unknown service %s", ErrNotFound, sk.String())
		}
		svcCfg.CheckCommand = newCmd
		d.svcCfg[sk] = svcCfg
		st.CheckCommand = newCmd
		st.ModifiedAttributes |= modAttrCheckCommand
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		return true, nil

	case domain.CmdChangeCheckTimeperiod:
		cfg, err := d.requireOwnedHostLocked(cmd.HostName)
		if err != nil {
			return true, err
		}
		tp := strings.TrimSpace(cmd.TimePeriodName)
		if cmd.ObjectType == domain.ObjectHost {
			cfg.CheckPeriod = tp
			d.hostCfg[cmd.HostName] = cfg
			st := d.hosts[cmd.HostName]
			st.ModifiedAttributes |= modAttrCheckTimeperiod
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			return true, nil
		}
		sk := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		svcCfg, ok := d.svcCfg[sk]
		st, okS := d.svcs[sk]
		if !ok || !okS {
			return true, fmt.Errorf("%w: unknown service %s", ErrNotFound, sk.String())
		}
		svcCfg.CheckPeriod = tp
		d.svcCfg[sk] = svcCfg
		st.ModifiedAttributes |= modAttrCheckTimeperiod
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		return true, nil

	case domain.CmdChangeNotificationTimeperiod:
		cfg, err := d.requireOwnedHostLocked(cmd.HostName)
		if err != nil {
			return true, err
		}
		tp := strings.TrimSpace(cmd.TimePeriodName)
		if cmd.ObjectType == domain.ObjectHost {
			cfg.NotificationPeriod = tp
			d.hostCfg[cmd.HostName] = cfg
			st := d.hosts[cmd.HostName]
			st.ModifiedAttributes |= modAttrNotificationTimeper
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			return true, nil
		}
		sk := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		svcCfg, ok := d.svcCfg[sk]
		st, okS := d.svcs[sk]
		if !ok || !okS {
			return true, fmt.Errorf("%w: unknown service %s", ErrNotFound, sk.String())
		}
		svcCfg.NotificationPeriod = tp
		d.svcCfg[sk] = svcCfg
		st.ModifiedAttributes |= modAttrNotificationTimeper
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		return true, nil

	case domain.CmdChangeContactNotificationTimeperiod:
		c, ok := d.contacts[cmd.ContactName]
		if !ok {
			return true, fmt.Errorf("%w: unknown contact %q", ErrNotFound, cmd.ContactName)
		}
		tp := strings.TrimSpace(cmd.TimePeriodName)
		if cmd.ObjectType == domain.ObjectService {
			c.ServiceNotificationPeriod = tp
		} else {
			c.HostNotificationPeriod = tp
		}
		d.contacts[cmd.ContactName] = c
		return true, nil

	case domain.CmdChangeCustomContactVar:
		c, ok := d.contacts[cmd.ContactName]
		if !ok {
			return true, fmt.Errorf("%w: unknown contact %q", ErrNotFound, cmd.ContactName)
		}
		vn := strings.TrimSpace(cmd.VarName)
		if vn == "" {
			return true, fmt.Errorf("var_name is required")
		}
		if !strings.HasPrefix(vn, "_") {
			vn = "_" + vn
		}
		if c.CustomVars == nil {
			c.CustomVars = make(map[string]string)
		}
		c.CustomVars[vn] = cmd.VarValue
		d.contacts[cmd.ContactName] = c
		return true, nil

	case domain.CmdChangeModAttr:
		if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
			return true, err
		}
		if cmd.ObjectType == domain.ObjectHost {
			st := d.hosts[cmd.HostName]
			st.ModifiedAttributes = cmd.ModAttr
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			return true, nil
		}
		sk := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		st, ok := d.svcs[sk]
		if !ok {
			return true, fmt.Errorf("%w: unknown service %s", ErrNotFound, sk.String())
		}
		st.ModifiedAttributes = cmd.ModAttr
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		return true, nil

	case domain.CmdChangeContactModAttr:
		if _, ok := d.contacts[cmd.ContactName]; !ok {
			return true, fmt.Errorf("%w: unknown contact %q", ErrNotFound, cmd.ContactName)
		}
		d.logger.Debug("contact modified attributes updated", "contact", cmd.ContactName, "target", cmd.ModAttrTarget, "mod_attr", cmd.ModAttr)
		return true, nil

	case domain.CmdChangeNotificationOptions:
		cfg, err := d.requireOwnedHostLocked(cmd.HostName)
		if err != nil {
			return true, err
		}
		opts := splitOptionTokens(cmd.Options)
		if cmd.ObjectType == domain.ObjectHost {
			cfg.NotificationOptions = opts
			d.hostCfg[cmd.HostName] = cfg
			st := d.hosts[cmd.HostName]
			st.ModifiedAttributes |= modAttrNotificationOptions
			st.UpdatedAt = now
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			return true, nil
		}
		sk := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
		svcCfg, ok := d.svcCfg[sk]
		st, okS := d.svcs[sk]
		if !ok || !okS {
			return true, fmt.Errorf("%w: unknown service %s", ErrNotFound, sk.String())
		}
		svcCfg.NotificationOptions = opts
		d.svcCfg[sk] = svcCfg
		st.ModifiedAttributes |= modAttrNotificationOptions
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		return true, nil

	// Lifecycle / file / retention hooks (safe logged no-ops without external callback)
	case domain.CmdProcessFile, domain.CmdSaveStateInformation, domain.CmdReadStateInformation, domain.CmdLogRotation:
		d.logger.Info("accepted Nagios 4 control command", "kind", cmd.Kind, "file_path", cmd.FilePath)
		return true, nil
	}
	_ = raised
	_ = fsm.NotificationEvent{}
	return false, nil
}
