// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"sort"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
	"github.com/cepalle/fushinban/internal/macro"
)

const (
	// fallbackNotificationCommand is what contacts without any command get.
	fallbackNotificationCommand = "notify-log"
	builtinNotifyLog            = "builtin://notify_log"
)

// notifyOutcomeLocked applies the notification rules to an outcome. It reports whether contacts
// had to be told something.
func (d *Daemon) notifyOutcomeLocked(key checkKey, outcome fsm.CheckOutcome, fx *effects) bool {
	st, ok := d.statusLocked(key)
	if !ok {
		return false
	}
	if *st.output == "" {
		// Long outputs are kept compacted, out of the status.
		*st.output = d.outputLocked(key)
		defer func() { *st.output = "" }()
	}
	ctx := d.buildFSMEvalContextLocked(fx.now, nil, nil)
	ctx.ProblemsHeldUntil = d.problemsHeldUntilLocked(key)
	ctx.HoldProblems = d.causesHandledLocked(key)
	if key.isHost() {
		if !ctx.HoldProblems && st.problem && !st.soft && *st.notificationNumber == 0 && d.hasPendingActiveParentLocked(key.hostName, fx.now) {
			ctx.HoldProblems = true
			if d.pendingParentHeld == nil {
				d.pendingParentHeld = make(map[string]struct{}, 4)
			}
			d.pendingParentHeld[key.hostName] = struct{}{}
		} else {
			delete(d.pendingParentHeld, key.hostName)
		}
	}
	var events []fsm.NotificationEvent
	if key.isHost() {
		events = fsm.EvaluateHostNotifications(st.host, d.hostCfg[key.hostName], outcome, d.hostEscs[key.hostName], ctx)
	} else {
		events = fsm.EvaluateServiceNotifications(st.svc, d.svcCfg[key.service()], outcome, d.svcEscs[key.service()], ctx)
	}
	for _, ev := range events {
		ev.Logged = outcome.HistoryEntry != nil
		d.notifyLocked(key, ev, "", "", fx)
	}
	return len(events) > 0
}

// checkNotificationTimersLocked sends what the passing of time makes due without any new check
// result: first notifications that were delayed, and reminders.
func (d *Daemon) checkNotificationTimersLocked(fx *effects) {
	if !d.program.Notifications || fx.now.Sub(d.lastNotifTimerCheck).Abs() < time.Second {
		return
	}
	d.lastNotifTimerCheck = fx.now
	for _, host := range d.releasePendingParentHeldLocked(fx.now) {
		key := hostCheckKey(host)
		if d.notifyOutcomeLocked(key, fsm.CheckOutcome{Now: fx.now, HardChange: true}, fx) {
			d.publishStatusLocked(key, fx)
		}
	}
	for name := range d.dirtyGraphHosts {
		d.remindLocked(hostCheckKey(name), fx)
	}
	for k := range d.dirtyGraphSvcs {
		d.remindLocked(serviceCheckKey(k), fx)
	}
}

func (d *Daemon) remindLocked(key checkKey, fx *effects) {
	st, ok := d.statusLocked(key)
	if !ok || !st.problem || st.soft || *st.acknowledged || *st.inDowntime || *st.flapping || !*st.notifications {
		return
	}
	heldUntil := d.problemsHeldUntilLocked(key)
	if fx.now.Before(heldUntil) {
		return
	}
	d.endNotificationDelayLocked(key, fx)

	ctx := d.buildFSMEvalContextLocked(fx.now, nil, nil)
	cfg, _ := d.configLocked(key)
	// No check will come and notify the problem of a rule that something held back until now.
	due := (!heldUntil.IsZero() || cfg.businessRule) && *st.notificationNumber == 0
	switch {
	case due:
	case key.isHost():
		due = fsm.HostReminderDue(st.host, d.hostCfg[key.hostName], d.hostEscs[key.hostName], ctx)
	default:
		due = fsm.ServiceReminderDue(st.svc, d.svcCfg[key.service()], d.svcEscs[key.service()], ctx)
	}
	if due && d.notifyOutcomeLocked(key, fsm.CheckOutcome{Now: fx.now}, fx) {
		d.publishStatusLocked(key, fx)
	}
}

// announcement is a notification that does not come from the state of an object.
type announcement struct {
	typ             domain.NotificationType
	option          string // the notification option that contacts and objects filter it with
	author, comment string
}

// announceLocked notifies the contacts of an object, if its notification settings allow it.
func (d *Daemon) announceLocked(key checkKey, a announcement, fx *effects) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS || !*st.notifications || !domain.OptionAllowed(cfg.notificationOptions, a.option) ||
		!d.periods.IsActive(cfg.notificationPeriod, fx.now) {
		return
	}
	d.notifyLocked(key, fsm.NotificationEvent{Type: a.typ, State: st.state, Output: d.outputLocked(key), Logged: true}, a.author, a.comment, fx)
}

// stopFlappingLocked declares an object stable. It reports whether it was flapping.
func (d *Daemon) stopFlappingLocked(key checkKey, typ domain.NotificationType, reason string, fx *effects) bool {
	st, ok := d.statusLocked(key)
	if !ok || !*st.flapping {
		return false
	}
	*st.flapping = false
	if !*st.inDowntime {
		d.announceLocked(key, announcement{typ: typ, option: "f", comment: reason}, fx)
	}
	return true
}

// forgetFlappingLocked is for an object whose flap detection was just turned off.
func (d *Daemon) forgetFlappingLocked(key checkKey, fx *effects) {
	st, ok := d.statusLocked(key)
	if !ok || (!*st.flapping && *st.percentStateChange == 0) {
		return
	}
	d.stopFlappingLocked(key, domain.NotificationFlappingDisabled, "Flap detection disabled", fx)
	*st.percentStateChange = 0
	d.publishStatusLocked(key, fx)
}

// recipient is a contact to notify and the commands that do it.
type recipient struct {
	contact  domain.Contact
	commands []string
}

// notifyLocked queues a notification for the contacts of an object, or for those of the
// escalations in force.
func (d *Daemon) notifyLocked(key checkKey, ev fsm.NotificationEvent, author, comment string, fx *effects) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !d.program.Notifications || !okC || !okS {
		return
	}
	names := ev.Targets
	if !ev.UseEsc {
		names = d.expandContactsLocked(cfg.contacts, cfg.contactGroups)
	}
	to := d.recipientsLocked(key, &cfg, &st, names, notificationOptionCode(key, &ev, &st), false, fx.now)
	d.sendNotificationsLocked(key, &cfg, &st, to, ev, message{typ: ev.Type, author: author, comment: comment, escalated: ev.UseEsc}, fx)
}

// enqueueCustomNotificationLocked sends the message of an operator. A forced one goes out
// whatever the notification settings, and a broadcast one to the contacts of escalations too.
func (d *Daemon) enqueueCustomNotificationLocked(key checkKey, cmd *domain.ExternalCommand, fx *effects) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS {
		return
	}
	if !cmd.Forced && (!d.program.Notifications || !*st.notifications || *st.inDowntime || !d.periods.IsActive(cfg.notificationPeriod, fx.now)) {
		return
	}
	names := d.expandContactsLocked(cfg.contacts, cfg.contactGroups)
	if cmd.Broadcast {
		for _, esc := range d.hostEscs[key.hostName] {
			if key.isHost() {
				names = mergeUniqueStrings(names, d.expandContactsLocked(esc.Contacts, esc.ContactGroups))
			}
		}
		for _, esc := range d.svcEscs[key.service()] {
			names = mergeUniqueStrings(names, d.expandContactsLocked(esc.Contacts, esc.ContactGroups))
		}
		sort.Strings(names)
	}
	to := d.recipientsLocked(key, &cfg, &st, names, "", cmd.Forced, fx.now)
	ev := fsm.NotificationEvent{Type: domain.NotificationCustom, State: st.state, Output: d.outputLocked(key), Logged: true}
	d.sendNotificationsLocked(key, &cfg, &st, to, ev, message{typ: ev.Type, author: cmd.Author, comment: cmd.Comment}, fx)
}

// recipientsLocked returns, among the contacts names, those that want to be told now.
func (d *Daemon) recipientsLocked(key checkKey, cfg *objectConfig, st *liveStatus, names []string, optCode string, forced bool, now time.Time) []recipient {
	var to []recipient
	for _, name := range names {
		c, ok := d.contacts[name]
		if !ok {
			continue
		}
		enabled := c.ServiceNotificationsEnabled
		if key.isHost() {
			enabled = c.HostNotificationsEnabled
		}
		if !forced && (!enabled || d.isContactInDowntimeLocked(name, now) || (c.MinimumImportance > 0 && cfg.importance < c.MinimumImportance)) {
			continue
		}
		if commands := d.notificationCommandsLocked(&c, key.objectType, st.businessImpact, optCode, forced, now); len(commands) > 0 {
			to = append(to, recipient{contact: c, commands: commands})
		}
	}
	return to
}

// channel is when and how a contact, or one of its notification ways, is told.
type channel struct {
	period   string
	options  []string
	commands []string
}

func contactChannel(c *domain.Contact, obj domain.ObjectType) channel {
	if obj == domain.ObjectHost {
		return channel{c.HostNotificationPeriod, c.HostNotificationOptions, c.HostNotificationCommands}
	}
	return channel{c.ServiceNotificationPeriod, c.ServiceNotificationOptions, c.ServiceNotificationCommands}
}

func wayChannel(w *domain.NotificationWay, obj domain.ObjectType) channel {
	if obj == domain.ObjectHost {
		return channel{w.HostNotificationPeriod, w.HostNotificationOptions, w.HostNotificationCommands}
	}
	return channel{w.ServiceNotificationPeriod, w.ServiceNotificationOptions, w.ServiceNotificationCommands}
}

// notificationCommandsLocked returns the commands that tell a contact about an event of option
// code optCode. The notification ways of the contact complete each other, and take what they do
// not say from the contact.
func (d *Daemon) notificationCommandsLocked(c *domain.Contact, obj domain.ObjectType, impact domain.BusinessImpact, optCode string, forced bool, now time.Time) []string {
	accepts := func(ch *channel) bool {
		return forced || (d.periods.IsActive(ch.period, now) && contactOptionAllowed(ch.options, optCode))
	}
	base := contactChannel(c, obj)
	if len(base.commands) == 0 {
		base.commands = []string{fallbackNotificationCommand}
	}
	if len(c.NotificationWays) == 0 {
		if !accepts(&base) || (!forced && impact < c.MinBusinessImpact) {
			return nil
		}
		return mergeUniqueStrings(nil, base.commands)
	}
	var commands []string
	for _, name := range c.NotificationWays {
		way, ok := d.notificationWays[name]
		if !ok || impact < way.MinBusinessImpact {
			continue
		}
		ch := wayChannel(&way, obj)
		ch.period = cmp.Or(ch.period, base.period)
		if len(ch.options) == 0 {
			ch.options = base.options
		}
		if len(ch.commands) == 0 {
			ch.commands = base.commands
		}
		if accepts(&ch) {
			commands = mergeUniqueStrings(commands, ch.commands)
		}
	}
	if len(commands) == 0 && forced {
		return mergeUniqueStrings(nil, base.commands)
	}
	return commands
}

func (d *Daemon) sendNotificationsLocked(key checkKey, cfg *objectConfig, st *liveStatus, to []recipient, ev fsm.NotificationEvent, msg message, fx *effects) {
	if len(to) == 0 {
		return
	}
	names := make([]string, len(to))
	for i := range to {
		names[i] = to[i].contact.Name
	}
	msg.recipients = strings.Join(names, ",")
	*st.notificationID = d.ids.next(fx.now)
	subject := d.commandSubjectLocked(key, fx.now)
	d.expandOutputsLocked(&subject, to)
	subject.setNotificationNumber(ev.Number)
	for i := range to {
		contact := &to[i].contact
		for _, spec := range to[i].commands {
			cmd, found, err := d.resolveCommandLocked(spec, &subject, contact, &msg, fx.now)
			if err != nil {
				fx.warn("cannot resolve the arguments of a notification command, not running it", "object", key.String(), "contact", contact.Name, "command", cmd.name, "err", err)
				continue
			}
			if !found || cmd.line == "" {
				fx.warn("missing notification command, writing to the log instead", "object", key.String(), "contact", contact.Name, "command", spec)
				cmd.line, cmd.args = builtinNotifyLog, []string{builtinNotifyLog}
			}
			d.raiseAlertLocked(domain.NotificationRequest{
				ID:               uuid.New().String(),
				Kind:             domain.NotificationKindNotification,
				ObjectType:       key.objectType,
				HostName:         key.hostName,
				ServiceDesc:      key.svcDesc,
				NotificationType: ev.Type,
				State:            ev.State,
				Output:           ev.Output,
				ContactName:      contact.Name,
				ContactEmail:     contact.Email,
				CommandName:      cmd.name,
				Command:          spec,
				CommandLine:      cmd.line,
				CommandArgs:      cmd.args,
				Env:              cmd.env,
				StateType:        st.stateType(),
				CheckAttempt:     st.attempt,
				Author:           msg.author,
				Comment:          msg.comment,
				Timeout:          cmp.Or(max(d.globalSettings.NotificationTimeout, 0), defaultActionTimeout),
				CreatedAt:        fx.now,
				Realm:            cfg.realm,
				Scheduler:        d.opts.Name,
			}, ev.Number, st.lastHardStateChange, fx)
		}
	}
	if !ev.Logged && domain.StalkingOptionAllowed(cfg.stalkingOptions, "N") {
		fx.publish(domain.BrokStateHistory, domain.StateHistoryEntry{
			ObjectType:  key.objectType,
			HostName:    key.hostName,
			ServiceDesc: key.svcDesc,
			State:       ev.State,
			StateType:   st.stateType(),
			Attempt:     st.attempt,
			Output:      ev.Output,
			OccurredAt:  fx.now,
		})
	}
}

// setNotificationNumber makes macros tell number: the status already counts from zero again when
// an object recovers.
func (s *commandSubject) setNotificationNumber(number int) {
	switch {
	case number <= 0:
	case s.serviceStatus != nil && s.serviceStatus.NotificationNumber != number:
		status := *s.serviceStatus
		status.NotificationNumber = number
		s.serviceStatus = &status
	case s.serviceStatus == nil && s.hostStatus != nil && s.hostStatus.NotificationNumber != number:
		status := *s.hostStatus
		status.NotificationNumber = number
		s.hostStatus = &status
	}
}

// expandOutputsLocked expands the compacted outputs the commands refer to once for all of them.
func (d *Daemon) expandOutputsLocked(subject *commandSubject, to []recipient) {
	var hostShort, hostLong, svcShort, svcLong bool
	for i := range to {
		for _, spec := range to[i].commands {
			name, _ := macro.SplitCommandCall(spec)
			hs, hl, ss, sl := commandOutputNeeds(d.commands[name].CommandLine)
			hostShort, hostLong, svcShort, svcLong = hostShort || hs, hostLong || hl, svcShort || ss, svcLong || sl
		}
	}
	subject.hostStatus = d.materializedHostCopyLocked(subject.hostStatus, hostShort, hostLong)
	subject.serviceStatus = d.materializedSvcCopyLocked(subject.serviceStatus, svcShort, svcLong)
}

// notificationOptionCode returns the option that contacts filter an event with, "" when nothing
// but notification_options "n" does.
func notificationOptionCode(key checkKey, ev *fsm.NotificationEvent, st *liveStatus) string {
	switch strings.ToUpper(strings.TrimSpace(ev.Type)) {
	case domain.NotificationRecovery:
		return "r"
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop, domain.NotificationFlappingDisabled:
		return "f"
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd, domain.NotificationDowntimeCancelled:
		return "s"
	case domain.NotificationProblem:
	default:
		return ""
	}
	switch strings.ToUpper(cmp.Or(strings.TrimSpace(ev.State), st.state)) {
	case domain.HostUnreachable.String(), domain.ServiceUnknown.String():
		return "u"
	case domain.ServiceCritical.String():
		return "c"
	default:
		if key.isHost() {
			return "d"
		}
		return "w"
	}
}

func contactOptionAllowed(opts []string, code string) bool {
	if code != "" || len(opts) == 0 {
		return domain.OptionAllowed(opts, code)
	}
	for _, any := range []string{"d", "u", "r", "w", "c", "f", "s"} {
		if domain.OptionAllowed(opts, any) {
			return true
		}
	}
	return false
}

func (d *Daemon) isContactInDowntimeLocked(contactName string, now time.Time) bool {
	for id := range d.contactDowntimesByContact[contactName] {
		cd := d.contactDowntimes[id]
		if !cd.Cancelled && !now.Before(cd.StartTime) && now.Before(cd.EndTime) {
			return true
		}
	}
	return false
}

func (d *Daemon) expandContactsLocked(direct, groups []string) []string {
	out := mergeUniqueStrings(nil, direct)
	for _, name := range groups {
		out = mergeUniqueStrings(out, d.contactGrps[name].Members)
	}
	sort.Strings(out)
	return out
}
