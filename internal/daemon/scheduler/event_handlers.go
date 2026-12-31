// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

const defaultActionTimeout = 10 * time.Second

// runEventHandlersLocked has the event handler of an object run, then the one that every object
// of its kind shares.
func (d *Daemon) runEventHandlersLocked(key checkKey, own string, fx *effects) {
	global := d.program.GlobalServiceEventHandler
	if key.isHost() {
		global = d.program.GlobalHostEventHandler
	}
	for _, command := range []string{own, global} {
		if command != "" {
			d.runHandlerLocked(key, command, fx)
		}
	}
}

// obsessLocked has the OCSP or OCHP command run after a check, for the objects that want it.
func (d *Daemon) obsessLocked(key checkKey, cfg *objectConfig, fx *effects) {
	on, command := d.program.ObsessOverServices, d.globalSettings.OCSPCommand
	if key.isHost() {
		on, command = d.program.ObsessOverHosts, d.globalSettings.OCHPCommand
	}
	if on && cfg.obsess && command != "" {
		d.runHandlerLocked(key, command, fx)
	}
}

// runHandlerLocked queues a command that reacts to the present state of an object.
func (d *Daemon) runHandlerLocked(key checkKey, command string, fx *effects) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS {
		return
	}
	subject := d.commandSubjectLocked(key, fx.now)
	msg := message{typ: domain.NotificationEventHandler}
	name, _ := macro.SplitCommandCall(command)
	line, args, found, err := d.resolveCommandStrictLocked(command, subject.host, subject.hostStatus, subject.service, subject.serviceStatus, "", msg.typ, "", "", fx.now)
	if err == nil && !found && strings.HasPrefix(command, "builtin://") {
		found = true
		mctx := macro.Context{
			Host:             subject.host,
			HostStatus:       d.materializedHostCopyLocked(subject.hostStatus, true, true),
			Service:          subject.service,
			ServiceStatus:    d.materializedSvcCopyLocked(subject.serviceStatus, true, true),
			OnDemand:         lockedOnDemandLookup{d: d},
			NotificationType: msg.typ,
			UserMacros:       d.userMacros,
			Now:              fx.now,
		}
		if args, err = macro.ResolveArgs(command, mctx); err == nil {
			line = macro.Resolve(command, mctx)
		} else {
			d.statErrors.Add(1)
		}
	}
	switch {
	case err != nil:
		fx.warn("cannot resolve the arguments of an event handler, not running it", "object", key.String(), "command", name, "err", err)
		return
	case !found:
		fx.warn("unknown event handler command", "object", key.String(), "command", name)
		return
	}
	d.raiseAlertLocked(domain.NotificationRequest{
		ID:               uuid.New().String(),
		Kind:             domain.NotificationKindEventHandler,
		ObjectType:       key.objectType,
		HostName:         key.hostName,
		ServiceDesc:      key.svcDesc,
		NotificationType: msg.typ,
		State:            st.state,
		Output:           d.outputLocked(key),
		CommandName:      name,
		CommandLine:      line,
		CommandArgs:      args,
		Env:              d.envMacrosLocked(&subject, nil, msg, fx.now),
		Timeout:          cmp.Or(max(d.globalSettings.EventHandlerTimeout, 0), max(cfg.checkTimeout, 0), defaultActionTimeout),
		CreatedAt:        fx.now,
		Realm:            cfg.realm,
		Scheduler:        d.opts.Name,
	}, st.attempt, nil, fx)
}

// snapshotLocked runs the snapshot_command of an object in trouble, not more often than its
// snapshot_interval.
func (d *Daemon) snapshotLocked(key checkKey, cfg *objectConfig, st *liveStatus, fx *effects) {
	snap := cfg.snapshot
	if snap == nil || st.pending || !domain.OptionAllowed(snap.Criteria, stateOption(st)) || !d.periods.IsActive(snap.Period, fx.now) {
		return
	}
	if last, ok := d.lastSnapshots[key]; ok && fx.now.Sub(last) < snap.Interval {
		return
	}
	if d.lastSnapshots == nil {
		d.lastSnapshots = make(map[checkKey]time.Time)
	}
	d.lastSnapshots[key] = fx.now
	d.runHandlerLocked(key, snap.Command, fx)
}

// stateOption returns the letter that options such as snapshot_criteria have for the state of an
// object.
func stateOption(st *liveStatus) string {
	switch {
	case !st.problem:
		return "o"
	case st.host != nil && st.host.State == domain.HostDown:
		return "d"
	case st.host != nil:
		return "u"
	default:
		return strings.ToLower(st.state[:1])
	}
}
