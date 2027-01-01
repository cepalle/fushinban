// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
)

// ExecuteCommand carries out an operator command, entirely or not at all.
func (d *Daemon) ExecuteCommand(cmd domain.ExternalCommand) error {
	cmd = cmd.Normalize()
	var pre *precomputedResult
	if cmd.Kind == domain.CmdPassiveCheckResult {
		if len(cmd.LongOutput) > outputcodec.MaxDecompressedBytes {
			return fmt.Errorf("%w: long_output exceeds %d bytes", domain.ErrValidation, outputcodec.MaxDecompressedBytes)
		}
		pre = d.precomputePassiveOutput(&cmd)
	}

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return ErrInactive
	}
	fx := &effects{now: d.clk.Now()}
	if cmd.Timestamp.IsZero() {
		cmd.Timestamp = fx.now
	}
	if err := d.runCommandLocked(&cmd, pre, fx); err != nil {
		d.mu.Unlock()
		return err
	}
	if cmd.Kind != domain.CmdPassiveCheckResult {
		fx.publish(domain.BrokExternalCommand, domain.ExternalCommandLog{
			Line: cmd.LogLine(), Author: cmd.Author, OccurredAt: cmd.Timestamp,
		})
	}
	d.concludeAndUnlock(fx)
	return nil
}

func (d *Daemon) precomputePassiveOutput(cmd *domain.ExternalCommand) *precomputedResult {
	d.outputMetaMu.RLock()
	m := d.svcOutMeta[domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}]
	if cmd.ObjectType == domain.ObjectHost {
		m = d.hostOutMeta[cmd.HostName]
	}
	d.outputMetaMu.RUnlock()
	p := d.precomputeOutputs(cmd.HostName, string(cmd.ObjectType), m.realm, m.checkCommand, cmd.ServiceDesc, m.sha256, m.dictID, cmd.Output, cmd.LongOutput)
	return &p
}

// runCommandLocked carries out a normalized command. On error, nothing has changed.
func (d *Daemon) runCommandLocked(cmd *domain.ExternalCommand, pre *precomputedResult, fx *effects) error {
	switch cmd.Kind {
	case domain.CmdCancelDowntime:
		return d.cancelDowntimeLocked(cmd, fx)
	case domain.CmdCancelDowntimes:
		return d.cancelMatchingDowntimesLocked(cmd, fx)
	case domain.CmdScheduleContactDowntime:
		return d.scheduleContactDowntimeLocked(cmd, fx)
	case domain.CmdCancelContactDowntime:
		return d.cancelContactDowntimeLocked(cmd, fx)
	case domain.CmdDeleteComment:
		return d.deleteCommentLocked(cmd, fx)
	case domain.CmdSaveStateInformation:
		fx.fullSync = !d.needsHydration
		return nil
	case domain.CmdReadStateInformation, domain.CmdRestartProgram, domain.CmdShutdownProgram:
		// The state is saved as it changes: reading it again would change nothing. The Arbiter
		// does the rest.
		return nil
	default:
	}
	if cmd.Kind == domain.CmdChangeAttribute {
		value, err := d.attributeValueLocked(cmd)
		if err != nil {
			return err
		}
		cmd.Value = value
	}
	switch cmd.Scope {
	case domain.ScopeProgram:
		return d.runProgramCommandLocked(cmd, fx)
	case domain.ScopeContact, domain.ScopeContactgroup:
		return d.runContactCommandLocked(cmd, fx)
	default:
	}

	targets, err := d.commandTargetsLocked(cmd)
	if err != nil {
		return err
	}
	if cmd.Kind == domain.CmdScheduleDowntime {
		return d.scheduleDowntimesLocked(cmd, targets, fx)
	}
	for _, key := range targets {
		// With several targets, the command applies to those it makes sense for.
		if err := d.runObjectCommandLocked(cmd, key, pre, fx); err != nil && len(targets) == 1 {
			return err
		}
	}
	return nil
}

// runObjectCommandLocked carries out a command on one host or service. It changes nothing when
// it returns an error.
func (d *Daemon) runObjectCommandLocked(cmd *domain.ExternalCommand, key checkKey, pre *precomputedResult, fx *effects) error {
	st, okS := d.statusLocked(key)
	cfg, okC := d.configLocked(key)
	if !okS || !okC {
		return fmt.Errorf("%w: unknown %s", ErrNotFound, key)
	}
	switch cmd.Kind {
	case domain.CmdForceCheck, domain.CmdScheduleCheck:
		return d.commandCheckLocked(cmd, key, &cfg, fx)
	case domain.CmdPassiveCheckResult:
		return d.takePassiveResultLocked(cmd, key, pre, fx)
	case domain.CmdSendCustomNotification:
		d.enqueueCustomNotificationLocked(key, cmd, fx)
		return nil
	case domain.CmdAddComment:
		d.addCommentLocked(key, cmd.Author, cmd.Comment, cmd.Persistent, fx)
		return nil
	case domain.CmdDeleteAllComments:
		d.deleteCommentsLocked(key, fx)
		return nil
	case domain.CmdChangeAttribute:
		return d.changeAttributeLocked(objectOwner(key), cmd.Attribute, cmd.Value, cmd.Author, fx)
	case domain.CmdEnableFlapDetection, domain.CmdDisableFlapDetection:
		on := cmd.Kind == domain.CmdEnableFlapDetection
		return d.changeAttributeLocked(objectOwner(key), domain.AttrFlapDetection, domain.BoolValue(on), cmd.Author, fx)
	case domain.CmdStartObsessing, domain.CmdStopObsessing:
		on := cmd.Kind == domain.CmdStartObsessing
		return d.changeAttributeLocked(objectOwner(key), domain.AttrObsess, domain.BoolValue(on), cmd.Author, fx)
	case domain.CmdChangeModifiedAttributes:
		d.resetModifiedAttributesLocked(key, cmd.ModAttr, cmd.Author, fx)
		return nil
	case domain.CmdDelayNotification:
		return d.delayNotificationsLocked(key, cmd, fx)

	case domain.CmdAcknowledge:
		// As with Nagios: acknowledging nothing would silence the next problem before anyone saw it.
		if !st.problem {
			return fmt.Errorf("%w: %s has no problem to acknowledge", domain.ErrValidation, key)
		}
		d.acknowledgeLocked(cmd, key, st, fx)
	case domain.CmdRemoveAck:
		d.dropAcksLocked(key, allAcks, fx)
		clearAckFields(st)
	case domain.CmdEnableChecks, domain.CmdDisableChecks:
		*st.activeChecks = cmd.Kind == domain.CmdEnableChecks
		if *st.activeChecks && cfg.command != "" {
			d.scheduleLocked(key, cfg.route, fx.now, false)
			d.notifyCheckWaitersLocked()
		}
	case domain.CmdEnableNotifications, domain.CmdDisableNotifications:
		*st.notifications = cmd.Kind == domain.CmdEnableNotifications
	case domain.CmdEnablePassiveChecks, domain.CmdDisablePassiveChecks:
		*st.passiveChecks = cmd.Kind == domain.CmdEnablePassiveChecks
	case domain.CmdEnableEventHandler, domain.CmdDisableEventHandler:
		*st.eventHandler = cmd.Kind == domain.CmdEnableEventHandler
	case domain.CmdSetNotificationNumber:
		if cmd.NotifNumber < 0 {
			return fmt.Errorf("%w: notif_number must be >= 0", domain.ErrValidation)
		}
		*st.notificationNumber = cmd.NotifNumber
	case domain.CmdClearFlapping:
		if !d.program.FlapDetection || !cfg.flapDetection {
			return nil
		}
		d.stopFlappingLocked(key, domain.NotificationFlappingStop, "Flapping state cleared", fx)
		*st.stateHistory = nil
		*st.percentStateChange = 0
	default:
		return fmt.Errorf("%w: unsupported command %q for %s", domain.ErrValidation, cmd.Kind, key)
	}
	*st.modifiedAttributes = d.modifiedAttributesLocked(key, &cfg, &st)
	d.publishStatusLocked(key, fx)
	return nil
}

// commandCheckLocked plans a check asked for by an operator. Business rules have no check to
// run: they are evaluated on the spot.
func (d *Daemon) commandCheckLocked(cmd *domain.ExternalCommand, key checkKey, cfg *objectConfig, fx *effects) error {
	due := fx.now
	if cmd.StartTime != nil && !cmd.StartTime.IsZero() {
		due = cmd.StartTime.UTC()
	}
	forced := cmd.Forced || cmd.Kind == domain.CmdForceCheck
	if cfg.businessRule {
		if forced || !due.After(fx.now) {
			d.markAllBPsLocked(fx)
		}
		return nil
	}
	if cfg.command == "" {
		return fmt.Errorf("%w: %s has no check_command, it only takes passive results", domain.ErrValidation, key)
	}
	d.scheduleLocked(key, cfg.route, due, forced)
	d.notifyCheckWaitersLocked()
	d.publishStatusLocked(key, fx)
	return nil
}

// refusesPassiveLocked reports whether passive results are off for the object.
func (d *Daemon) refusesPassiveLocked(key checkKey, st *liveStatus) bool {
	accepted := d.program.AcceptPassiveServiceChecks
	if key.isHost() {
		accepted = d.program.AcceptPassiveHostChecks
	}
	return !accepted || !*st.passiveChecks
}

func (d *Daemon) takePassiveResultLocked(cmd *domain.ExternalCommand, key checkKey, pre *precomputedResult, fx *effects) error {
	if st, ok := d.statusLocked(key); !ok || d.refusesPassiveLocked(key, &st) {
		return fmt.Errorf("passive checks are disabled for %s", key)
	}
	d.applyCheckResultLocked(domain.CheckResult{
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		ExitCode:    cmd.ExitCode,
		Output:      cmd.Output,
		LongOutput:  cmd.LongOutput,
		PerfdataRaw: cmd.PerfdataRaw,
		CheckTime:   cmd.Timestamp,
		Passive:     true,
		TimedOut:    cmd.TimedOut,
	}, pre, nil, fx)
	return nil
}

// programSwitch tells which program settings a verb changes, for hosts and for services.
type programSwitch struct {
	on            bool
	host, service domain.Attribute
}

var programSwitches = map[domain.ExternalCommandKind]programSwitch{
	domain.CmdEnableNotifications:    {true, domain.AttrNotifications, domain.AttrNotifications},
	domain.CmdDisableNotifications:   {false, domain.AttrNotifications, domain.AttrNotifications},
	domain.CmdEnableEventHandler:     {true, domain.AttrEventHandlers, domain.AttrEventHandlers},
	domain.CmdDisableEventHandler:    {false, domain.AttrEventHandlers, domain.AttrEventHandlers},
	domain.CmdEnableFlapDetection:    {true, domain.AttrFlapDetection, domain.AttrFlapDetection},
	domain.CmdDisableFlapDetection:   {false, domain.AttrFlapDetection, domain.AttrFlapDetection},
	domain.CmdEnablePerformanceData:  {true, domain.AttrPerformanceData, domain.AttrPerformanceData},
	domain.CmdDisablePerformanceData: {false, domain.AttrPerformanceData, domain.AttrPerformanceData},
	domain.CmdEnableChecks:           {true, domain.AttrExecuteHostChecks, domain.AttrExecuteServiceChecks},
	domain.CmdDisableChecks:          {false, domain.AttrExecuteHostChecks, domain.AttrExecuteServiceChecks},
	domain.CmdEnablePassiveChecks:    {true, domain.AttrAcceptPassiveHost, domain.AttrAcceptPassiveService},
	domain.CmdDisablePassiveChecks:   {false, domain.AttrAcceptPassiveHost, domain.AttrAcceptPassiveService},
	domain.CmdEnableFreshnessChecks:  {true, domain.AttrCheckHostFreshness, domain.AttrCheckServiceFreshness},
	domain.CmdDisableFreshnessChecks: {false, domain.AttrCheckHostFreshness, domain.AttrCheckServiceFreshness},
	domain.CmdStartObsessing:         {true, domain.AttrObsessOverHosts, domain.AttrObsessOverServices},
	domain.CmdStopObsessing:          {false, domain.AttrObsessOverHosts, domain.AttrObsessOverServices},
}

// attributes returns the settings to change for a command about object, or about both kinds of
// objects when it is empty.
func (s programSwitch) attributes(object domain.ObjectType) []domain.Attribute {
	switch {
	case object == domain.ObjectService || s.host == s.service:
		return []domain.Attribute{s.service}
	case object == domain.ObjectHost:
		return []domain.Attribute{s.host}
	default:
		return []domain.Attribute{s.host, s.service}
	}
}

func (d *Daemon) runProgramCommandLocked(cmd *domain.ExternalCommand, fx *effects) error {
	owner := overrideOwner{scope: domain.ScopeProgram}
	if cmd.Kind == domain.CmdChangeAttribute {
		return d.changeAttributeLocked(owner, cmd.Attribute, cmd.Value, cmd.Author, fx)
	}
	sw, ok := programSwitches[cmd.Kind]
	if !ok {
		return fmt.Errorf("%w: unsupported command %q for the whole program", domain.ErrValidation, cmd.Kind)
	}
	for _, attr := range sw.attributes(cmd.ObjectType) {
		if err := d.changeAttributeLocked(owner, attr, domain.BoolValue(sw.on), cmd.Author, fx); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daemon) runContactCommandLocked(cmd *domain.ExternalCommand, fx *effects) error {
	contacts, err := d.commandContactsLocked(cmd)
	if err != nil {
		return err
	}
	notifications := programSwitch{host: domain.AttrHostNotifications, service: domain.AttrServiceNotifications}
	for _, name := range contacts {
		owner := overrideOwner{scope: domain.ScopeContact, contact: name}
		switch cmd.Kind {
		case domain.CmdEnableNotifications, domain.CmdDisableNotifications:
			on := cmd.Kind == domain.CmdEnableNotifications
			for _, attr := range notifications.attributes(cmd.ObjectType) {
				if err := d.changeAttributeLocked(owner, attr, domain.BoolValue(on), cmd.Author, fx); err != nil {
					return err
				}
			}
		case domain.CmdChangeAttribute:
			if err := d.changeAttributeLocked(owner, cmd.Attribute, cmd.Value, cmd.Author, fx); err != nil {
				return err
			}
		case domain.CmdChangeModifiedAttributes:
			d.resetContactAttributesLocked(owner, cmd.ObjectType, cmd.ModAttr, cmd.Author, fx)
		default:
			return fmt.Errorf("%w: unsupported command %q for a contact", domain.ErrValidation, cmd.Kind)
		}
	}
	return nil
}

func (d *Daemon) addCommentLocked(key checkKey, author, content string, persistent bool, fx *effects) {
	c := domain.Comment{
		ID:          uuid.New().String(),
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		Author:      author,
		Content:     content,
		Persistent:  persistent,
		CreatedAt:   fx.now,
	}
	d.comments[c.ID] = c
	fx.publish(domain.BrokComment, c)
}

func (d *Daemon) deleteCommentLocked(cmd *domain.ExternalCommand, fx *effects) error {
	id := strings.TrimSpace(cmd.TargetID)
	if id == "" {
		return fmt.Errorf("%w: comment id is required", domain.ErrValidation)
	}
	if err := d.checkOwnedLocked(cmd); err != nil {
		return err
	}
	c, ok := d.findCommentLocked(id)
	if !ok {
		return fmt.Errorf("%w: unknown comment %q", ErrNotFound, id)
	}
	if err := d.checkTargetLocked(cmd, makeCheckKey(c.ObjectType, c.HostName, c.ServiceDesc)); err != nil {
		return err
	}
	delete(d.comments, c.ID)
	fx.publish(domain.BrokCommentDelete, map[string]string{"id": c.ID})
	return nil
}

// findCommentLocked returns the comment ref designates, by its ID or by its number.
func (d *Daemon) findCommentLocked(ref string) (domain.Comment, bool) {
	if c, ok := d.comments[ref]; ok {
		return c, true
	}
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil {
		for _, c := range d.comments {
			if c.Number() == n {
				return c, true
			}
		}
	}
	return domain.Comment{}, false
}

func (d *Daemon) deleteCommentsLocked(key checkKey, fx *effects) {
	var ids []string
	for id, c := range d.comments {
		if makeCheckKey(c.ObjectType, c.HostName, c.ServiceDesc) == key {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		delete(d.comments, id)
		fx.publish(domain.BrokCommentDelete, map[string]string{"id": id})
	}
}

// commandWindow returns the time window of a downtime command, by default the next two hours.
func commandWindow(cmd *domain.ExternalCommand, now time.Time) (start, end time.Time, err error) {
	const defaultWindow = 2 * time.Hour
	start = now
	if cmd.StartTime != nil {
		start = cmd.StartTime.UTC()
	}
	end = start.Add(defaultWindow)
	if cmd.EndTime != nil {
		end = cmd.EndTime.UTC()
	}
	switch {
	case !end.After(start):
		return time.Time{}, time.Time{}, fmt.Errorf("%w: downtime end_time must be after start_time", domain.ErrValidation)
	case !end.After(now):
		return time.Time{}, time.Time{}, fmt.Errorf("%w: this downtime is already over", domain.ErrValidation)
	}
	return start, end, nil
}

// commandID returns the identifier chosen by whoever sent the command, or else a new one.
func commandID(cmd *domain.ExternalCommand) string {
	return cmp.Or(strings.TrimSpace(cmd.TargetID), uuid.New().String())
}
