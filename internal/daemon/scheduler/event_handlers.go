// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/shinken-go/internal/domain"
)

const defaultActionTimeout = 10 * time.Second

// runEventHandlersLocked has the event handler that every object of a kind shares run, then the
// one of the object itself, unless its event_handler_period forbids it.
func (d *Daemon) runEventHandlersLocked(key checkKey, cfg *objectConfig, fx *effects) {
	global := d.program.GlobalServiceEventHandler
	if key.isHost() {
		global = d.program.GlobalHostEventHandler
	}
	if global != "" {
		d.runHandlerLocked(key, handlerRun{command: global, global: true}, fx)
	}
	if cfg.handlerCommand != "" && d.periods.IsActive(cfg.handlerPeriod, fx.now) {
		d.runHandlerLocked(key, handlerRun{command: cfg.handlerCommand}, fx)
	}
}

// handlerRun is a command that reacts to the state of an object.
type handlerRun struct {
	command string
	global  bool // it is the one of every object
}

// runHandlerLocked queues a command that reacts to the present state of an object.
func (d *Daemon) runHandlerLocked(key checkKey, run handlerRun, fx *effects) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS {
		return
	}
	subject := d.commandSubjectLocked(key, fx.now)
	msg := message{typ: domain.NotificationEventHandler}
	cmd, found, err := d.resolveCommandLocked(run.command, &subject, nil, &msg, fx.now)
	switch {
	case err != nil:
		fx.warn("cannot resolve the arguments of an event handler, not running it", "object", key.String(), "command", cmd.name, "err", err)
		return
	case !found:
		fx.warn("unknown event handler command", "object", key.String(), "command", cmd.name)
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
		CommandName:      cmd.name,
		Command:          run.command,
		StateType:        st.stateType(),
		CheckAttempt:     st.attempt,
		Global:           run.global,
		CommandLine:      cmd.line,
		CommandArgs:      cmd.args,
		Env:              cmd.env,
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
	d.runHandlerLocked(key, handlerRun{command: snap.Command}, fx)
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
