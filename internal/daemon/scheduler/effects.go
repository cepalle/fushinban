// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
)

// effects collects what a change of state made under d.mu leads to. Every entry point that
// changes the state (results, commands, ticks, leases) fills one, then hands it to
// concludeAndUnlock.
type effects struct {
	now     time.Time
	pending []pendingBrok  // events for the Brokers
	raised  []*queuedAlert // alerts queued, still to be recorded
	// outcomes are the check results not taken through the dependency graph and the
	// notification rules yet.
	outcomes []pendingOutcome
	// dirtyBPs are the business rules to evaluate again.
	dirtyBPs map[domain.ServiceKey]struct{}
	// fullSync makes Brokers read the whole state again.
	fullSync bool
	// warnings are logged once d.mu is released.
	warnings []warning
}

type warning struct {
	msg  string
	args []any
}

func (fx *effects) warn(msg string, args ...any) {
	fx.warnings = append(fx.warnings, warning{msg: msg, args: args})
}

func (fx *effects) markBP(k domain.ServiceKey) {
	if fx.dirtyBPs == nil {
		fx.dirtyBPs = make(map[domain.ServiceKey]struct{}, 4)
	}
	fx.dirtyBPs[k] = struct{}{}
}

type pendingOutcome struct {
	key          checkKey
	outcome      fsm.CheckOutcome
	stateChanged bool
}

func (fx *effects) publish(typ domain.BrokType, payload any) {
	fx.pending = append(fx.pending, pendingBrok{typ: typ, ts: fx.now, payload: payload})
}

func (fx *effects) empty() bool {
	return len(fx.pending) == 0 && len(fx.raised) == 0 && len(fx.outcomes) == 0 && len(fx.dirtyBPs) == 0 &&
		len(fx.warnings) == 0 && !fx.fullSync
}

// settleLocked draws the consequences of the outcomes: business rules, flexible downtimes that
// were waiting for a problem, dependency graph, then notifications.
func (d *Daemon) settleLocked(fx *effects) {
	d.evaluateDirtyBPRulesLocked(fx)
	if d.startsWaitingDowntimeLocked(fx.outcomes) {
		d.refreshDowntimesLocked(fx, true)
	}
	d.finalizeCheckPipelineLocked(fx)
	fx.outcomes = nil
}

// concludeAndUnlock settles the effects, releases d.mu, then tells the Brokers and the alert
// register.
func (d *Daemon) concludeAndUnlock(fx *effects) {
	d.settleLocked(fx)
	shed := d.collectShedAlertLogsLocked(fx.raised)
	d.recordRaisedLocked(fx.raised)
	d.syncQueueStatsLocked()
	commit := d.beginBrokCommitWithResetLocked(fx.pending, fx.fullSync)
	d.mu.Unlock()

	d.logShedAlerts(shed)
	for _, w := range fx.warnings {
		d.logger.Warn(w.msg, w.args...)
	}
	d.finishBrokCommit(commit)
	d.writeRegister()
}
