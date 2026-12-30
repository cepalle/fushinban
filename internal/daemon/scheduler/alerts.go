// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

// How an alert leaves, and why it leaves once:
//
//  1. raiseAlertLocked queues it, and recordRaisedLocked has it written to the shared register
//     as pending, with the state of the object that caused it.
//  2. A Reactionner asks for work. leaseActions first claims the alert in the register, which
//     grants it only to the Scheduler that owns the host, and only once per attempt.
//  3. The Reactionner reports. Only the proof that nothing left allows another attempt. Without
//     any report, the alert is offered again to the same process, which knows whether it already
//     sent it. If that process is gone, the alert is reported as unconfirmed.
//
// When the register cannot be reached, alerts wait, unless this Scheduler is certain to be the
// only one: it then uses a journal on its own disk. Checks never wait.

const (
	// reactionnerSilence is how long a Reactionner process may stop asking for work before the
	// alerts it holds are considered lost with it.
	reactionnerSilence = time.Minute
	// maxAlertWait bounds the wait for the report of a process that is still alive.
	maxAlertWait = 15 * time.Minute
	// foreignDispatchGrace is how long the previous owner of a host has to report what it sent.
	foreignDispatchGrace  = 2 * time.Minute
	notOwnedRetryDelay    = 5 * time.Second
	outboxSweepInterval   = 5 * time.Second
	outboxLoadLimit       = 1000
	instanceMemory        = time.Hour
	unconfirmedLostReason = "the reactionner stopped before reporting whether this alert was sent"
)

// alertKey identifies an alert across Schedulers. Reminders of one incident differ by their
// number, and incidents by the time they began.
func alertKey(req *domain.NotificationRequest, number int, incident *time.Time) string {
	key := fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s", req.HostName, req.ServiceDesc, req.NotificationType, req.State, number, req.ContactName, req.CommandName)
	oncePerIncident := req.NotificationType == domain.NotificationProblem || req.NotificationType == domain.NotificationRecovery
	if oncePerIncident && incident != nil {
		return fmt.Sprintf("%s|%d", key, incident.UnixMilli())
	}
	return key + "|" + req.ID
}

// raiseAlertLocked queues an alert. The caller passes raised to recordRaisedLocked before it
// releases d.mu.
func (d *Daemon) raiseAlertLocked(req domain.NotificationRequest, number int, incident *time.Time, now time.Time, raised *[]*queuedAlert) {
	a := &queuedAlert{entry: domain.OutboxEntry{
		ID:             req.ID,
		IdempotencyKey: alertKey(&req, number, incident),
		SchedulerName:  d.opts.Name,
		Request:        req,
		MaxAttempts:    d.opts.MaxNotificationAttempts,
		NextAttemptAt:  now,
		Status:         domain.OutboxPending,
		CreatedAt:      now,
		UpdatedAt:      now,
		HostTerm:       d.hostTermLocked(req.HostName),
	}}
	d.pushAlertLocked(a)
	*raised = append(*raised, a)
}

func (d *Daemon) pushAlertLocked(a *queuedAlert) bool {
	superseded, ok := d.alerts.push(a)
	d.forgetSupersededLocked(superseded)
	if !ok {
		d.statDroppedActions.Add(1)
		d.statErrors.Add(1)
		d.logger.Warn("action queue at capacity; shedding notification",
			"capacity", d.opts.MaxActionQueue,
			"host", a.entry.Request.HostName,
			"service", a.entry.Request.ServiceDesc,
			"contact", a.entry.Request.ContactName,
			"type", a.entry.Request.NotificationType,
		)
	} else {
		d.notifyActionWaitersLocked()
	}
	return ok
}

func (d *Daemon) forgetSupersededLocked(alerts ...*queuedAlert) {
	for _, a := range alerts {
		if a == nil || d.register == nil {
			continue
		}
		entry := a.entry
		entry.Attempts++
		d.register.add(registerOp{kind: opReplaced, id: entry.ID, entry: &entry})
	}
}

// recordRaisedLocked queues the writing of new alerts to the register. Alerts of one object
// raised together carry the same final state, whichever is read first by a successor.
func (d *Daemon) recordRaisedLocked(raised []*queuedAlert) {
	if d.register == nil || len(raised) == 0 {
		return
	}
	hosts := make(map[string]*domain.HostStatus)
	svcs := make(map[domain.ServiceKey]*domain.ServiceStatus)
	ops := make([]registerOp, 0, len(raised))
	for _, a := range raised {
		req := &a.entry.Request
		key := domain.ServiceKey{HostName: req.HostName, Description: req.ServiceDesc}
		if req.ServiceDesc == "" {
			if st := d.hosts[req.HostName]; st != nil && hosts[req.HostName] == nil {
				hosts[req.HostName] = d.materializedHostCopyLocked(st, true, true).Clone()
				hosts[req.HostName].UpdatedAt = a.entry.CreatedAt
			}
			a.entry.HostStatus = hosts[req.HostName]
		} else {
			if st := d.svcs[key]; st != nil && svcs[key] == nil {
				svcs[key] = d.materializedSvcCopyLocked(st, true, true).Clone()
				svcs[key].UpdatedAt = a.entry.CreatedAt
			}
			a.entry.ServiceStatus = svcs[key]
		}
		entry := a.entry
		ops = append(ops, registerOp{kind: opEnqueue, id: entry.ID, entry: &entry})
	}
	d.register.add(ops...)
}

// writeRegister has the queued register updates written: by the background writer when the
// daemon runs, right here otherwise.
func (d *Daemon) writeRegister() {
	if d.register == nil {
		return
	}
	if d.register.running.Load() {
		d.register.kick()
		return
	}
	d.register.flush(d.register.bgCtx)
}

func (d *Daemon) runRegisterWriter(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.register.wake:
			d.register.flush(ctx)
			d.maybeSweepOutbox(ctx)
		}
	}
}

// arbiterLeaseExpiredLocked reports whether the Arbiter was silent for so long that it may have
// given this Scheduler's work to another one.
func (d *Daemon) arbiterLeaseExpiredLocked(now time.Time) bool {
	ttl := d.effectiveHeartbeatLeaseTTL()
	last := d.lastArbiterContactNano.Load()
	return ttl > 0 && last > 0 && now.Sub(time.Unix(0, last)) >= ttl
}

func (d *Daemon) hasUnownedHostsLocked() bool {
	for h := range d.hostCfg {
		if d.owned.terms[h] <= 0 {
			return true
		}
	}
	return false
}

// mayAlertLocked reports whether asking to send alerts makes sense. While running in degraded
// check-only mode awaiting Broker retention hydration or initial outbox takeover, alerts stay
// safely held. With a register, the register decides alert by alert. Without one, only a recent
// word from the Arbiter tells that no other Scheduler took over.
func (d *Daemon) mayAlertLocked(now time.Time) bool {
	if d.needsHydration {
		return false
	}
	if d.register == nil {
		return !d.arbiterLeaseExpiredLocked(now)
	}
	if d.owned.stale && d.hasUnownedHostsLocked() {
		return false
	}
	return d.register.canClaim(d.alone)
}

// LeaseActions hands up to max alerts of any realm to a Reactionner.
func (d *Daemon) LeaseActions(reactionnerName string, max int) []domain.NotificationRequest {
	return d.LeaseActionsForRealm(reactionnerName, "", max)
}

// LeaseActionsForRealm hands up to max alerts matching realm to a Reactionner.
func (d *Daemon) LeaseActionsForRealm(reactionnerName, realm string, max int) []domain.NotificationRequest {
	return d.leaseActions(context.Background(), rpc.LeaseActionsRequest{ReactionnerName: reactionnerName, Realm: realm, Max: max})
}

func (d *Daemon) leaseActions(ctx context.Context, req rpc.LeaseActionsRequest) []domain.NotificationRequest {
	limit := req.Max
	if limit <= 0 {
		limit = 16
	}
	now := d.clk.Now()

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return nil
	}
	if req.InstanceID != "" {
		d.alerts.instances[req.InstanceID] = now
	}
	out := d.offerAgainLocked(req.InstanceID, limit, now)
	if !d.mayAlertLocked(now) {
		d.mu.Unlock()
		return out
	}
	batch := d.alerts.pop(req.Realm, limit-len(out), now)
	for _, a := range batch {
		a.entry.Attempts++
	}
	if d.register == nil || len(batch) == 0 {
		for _, a := range batch {
			out = append(out, d.handOverLocked(a, req.InstanceID, now))
		}
		d.syncQueueStatsLocked()
		d.mu.Unlock()
		return out
	}
	entries := make([]domain.OutboxEntry, len(batch))
	for i, a := range batch {
		entries[i] = a.entry
		d.alerts.claiming[a.id()] = a
	}
	if n := len(d.alerts.claiming); n > d.alerts.claimingPeak {
		d.alerts.claimingPeak = n
	}
	gen, alone := d.activeGen.Load(), d.alone
	d.mu.Unlock()

	claims, err := d.register.claim(ctx, entries, alone)

	d.mu.Lock()
	defer d.writeRegister()
	defer d.mu.Unlock()
	for _, a := range batch {
		delete(d.alerts.claiming, a.id())
	}
	defer d.syncQueueStatsLocked()
	steppedDown := !d.active || d.activeGen.Load() != gen
	if err != nil {
		// The register may have granted the claim without managing to tell. It does not matter:
		// nothing was handed over, and the next claim is for the next attempt.
		if !errors.Is(err, errRegisterUnavailable) {
			d.statErrors.Add(1)
			d.logger.Error("cannot claim alerts, they are kept", "alerts", len(batch), "err", err)
		}
		if !steppedDown {
			d.forgetSupersededLocked(d.alerts.putBack(batch...)...)
		}
		return out
	}

	granted, notOwned := stringSet(claims.Granted), stringSet(claims.NotOwned)
	var back []*queuedAlert
	for _, a := range batch {
		switch {
		case granted[a.id()] && steppedDown:
			// Whoever owns the host now finds it pending again.
			d.register.add(registerOp{kind: opRetry, id: a.id(), attempt: a.entry.Attempts, reason: "scheduler stepped down", nextAttempt: now})
		case granted[a.id()] && ctx.Err() != nil:
			back = append(back, a) // the Reactionner hung up before getting the answer
		case granted[a.id()]:
			out = append(out, d.handOverLocked(a, req.InstanceID, now))
		case notOwned[a.id()] && !steppedDown && a.entry.HostTerm == d.hostTermLocked(a.entry.Request.HostName):
			// Either this Scheduler is being replaced, and it is about to be told so, or it
			// gets the host back with a new term.
			d.disowned = true
			a.notBefore = now.Add(notOwnedRetryDelay)
			back = append(back, a)
		default:
			d.logger.Info("alert already handled, not sending it again",
				"id", a.id(), "host", a.entry.Request.HostName, "service", a.entry.Request.ServiceDesc)
		}
	}
	if d.disowned {
		d.logger.Warn("another scheduler owns the alerts of some hosts, holding them", "alerts", len(back))
	}
	d.forgetSupersededLocked(d.alerts.putBack(back...)...)
	return out
}

func stringSet(in []string) map[string]bool {
	set := make(map[string]bool, len(in))
	for _, s := range in {
		set[s] = true
	}
	return set
}

func (d *Daemon) handOverLocked(a *queuedAlert, instance string, now time.Time) domain.NotificationRequest {
	a.entry.Request.Attempt = a.entry.Attempts
	// Object state snapshots have already been persisted in the shared outbox (or local
	// journal + opDispatched queue in sole-scheduler outage mode) before handover; release
	// them immediately so in-flight alerts do not pin full HostStatus/ServiceStatus clones.
	a.entry.HostStatus = nil
	a.entry.ServiceStatus = nil
	d.alerts.handed[a.id()] = &inflightAlert{
		queuedAlert: a,
		handedAt:    now,
		deadline:    computeLeaseDeadline(now, a.entry.Request.Timeout),
		instance:    instance,
	}
	if n := len(d.alerts.handed); n > d.alerts.handedPeak {
		d.alerts.handedPeak = n
	}
	return a.entry.Request
}

// offerAgainLocked returns the alerts that this very process received and did not report on in
// time. It remembers what it received, so it repeats its report or, if the answer never
// reached it, sends the alert for the first time.
func (d *Daemon) offerAgainLocked(instance string, limit int, now time.Time) []domain.NotificationRequest {
	if instance == "" {
		return nil
	}
	var out []domain.NotificationRequest
	for _, f := range d.alerts.handed {
		if len(out) == limit {
			break
		}
		if f.instance == instance && !now.Before(f.deadline) {
			f.deadline = computeLeaseDeadline(now, f.entry.Request.Timeout)
			out = append(out, f.entry.Request)
		}
	}
	return out
}

// expireHandedAlertsLocked closes the alerts whose Reactionner will not report any more.
func (d *Daemon) expireHandedAlertsLocked(now time.Time, pending *[]pendingBrok) (ops []registerOp) {
	for id, f := range d.alerts.handed {
		if now.Before(f.deadline) {
			continue
		}
		alive := f.instance != "" && now.Sub(d.alerts.instances[f.instance]) < reactionnerSilence
		if alive && now.Sub(f.handedAt) < maxAlertWait {
			continue
		}
		delete(d.alerts.handed, id)
		ops = append(ops, registerOp{kind: opUnconfirmed, id: id, attempt: f.entry.Attempts, reason: unconfirmedLostReason})
		d.reportUnconfirmedLocked(&f.entry, unconfirmedLostReason, now, pending)
	}
	for instance, seen := range d.alerts.instances {
		if now.Sub(seen) >= instanceMemory {
			delete(d.alerts.instances, instance)
		}
	}
	return ops
}

// reportUnconfirmedLocked tells the operator about an alert that may not have been sent.
func (d *Daemon) reportUnconfirmedLocked(e *domain.OutboxEntry, reason string, now time.Time, pending *[]pendingBrok) {
	d.statUnconfirmedActions.Add(1)
	d.statErrors.Add(1)
	r := &e.Request
	d.logger.Warn("alert outcome unknown, not sending it again",
		"id", e.ID, "host", r.HostName, "service", r.ServiceDesc, "contact", r.ContactName, "type", r.NotificationType, "reason", reason)
	*pending = append(*pending, pendingBrok{typ: domain.BrokNotification, ts: now, payload: domain.NotificationLogEntry{
		ObjectType:       r.ObjectType,
		HostName:         r.HostName,
		ServiceDesc:      r.ServiceDesc,
		NotificationType: r.NotificationType,
		State:            r.State,
		ContactName:      r.ContactName,
		CommandName:      r.CommandName,
		Output:           "unconfirmed: " + reason,
		OccurredAt:       now,
	}})
}

// SubmitActionResults records what Reactionners report. It also works for a Scheduler that was
// demoted in the meantime: only it knows what the report is about.
func (d *Daemon) SubmitActionResults(results []domain.NotificationResult) {
	var (
		pending []pendingBrok
		ops     []registerOp
	)
	d.mu.Lock()
	now := d.clk.Now()
	for i := range results {
		r := &results[i]
		f := d.alerts.handed[r.RequestID]
		if f == nil || (r.Attempt > 0 && r.Attempt != f.entry.Attempts) {
			d.statStaleResults.Add(1)
			if f == nil && r.Success && r.RequestID != "" {
				ops = append(ops, registerOp{kind: opDelivered, id: r.RequestID, attempt: r.Attempt})
			}
			continue
		}
		delete(d.alerts.handed, r.RequestID)
		d.statActionsSent.Add(1)
		entry := domain.NotificationLogEntry{
			ObjectType:       r.ObjectType,
			HostName:         r.HostName,
			ServiceDesc:      r.ServiceDesc,
			NotificationType: r.NotificationType,
			State:            r.State,
			ContactName:      r.ContactName,
			CommandName:      r.CommandName,
			Output:           r.Output,
			Success:          r.Success,
			OccurredAt:       r.SentAt,
		}
		if entry.OccurredAt.IsZero() {
			entry.OccurredAt = now
		}
		reason := r.Error
		if reason == "" {
			reason = r.Output
		}
		switch {
		case r.Success:
			ops = append(ops, registerOp{kind: opDelivered, id: r.RequestID, attempt: f.entry.Attempts})
		case r.NotSent:
			ops = append(ops, d.retryAlertLocked(f.queuedAlert, reason, now))
		default:
			// It failed at a point where the message may already have left.
			d.statUnconfirmedActions.Add(1)
			d.statErrors.Add(1)
			entry.Output = "unconfirmed: " + reason
			ops = append(ops, registerOp{kind: opUnconfirmed, id: r.RequestID, attempt: f.entry.Attempts, reason: reason})
		}
		pending = append(pending, pendingBrok{typ: domain.BrokNotification, ts: now, payload: entry})
	}
	d.syncQueueStatsLocked()
	commit := d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	if d.register != nil {
		d.register.record(ops)
		d.writeRegister()
	}
}

// retryAlertLocked puts back an alert that provably did not leave, or gives up on it.
func (d *Daemon) retryAlertLocked(a *queuedAlert, reason string, now time.Time) registerOp {
	a.failures++
	op := registerOp{kind: opRetry, id: a.id(), attempt: a.entry.Attempts, reason: reason, nextAttempt: now}
	if a.failures >= a.entry.MaxAttempts {
		d.statDeadLetterActions.Add(1)
		d.statErrors.Add(1)
		op.deadLetter = true
		d.logger.Error("alert could not be sent, giving up",
			"id", a.id(), "host", a.entry.Request.HostName, "service", a.entry.Request.ServiceDesc,
			"contact", a.entry.Request.ContactName, "attempts", a.failures, "err", reason)
		return op
	}
	op.nextAttempt = now.Add(min(time.Duration(1<<min(a.failures, 6))*time.Second, time.Minute))
	a.notBefore = op.nextAttempt
	// Otherwise the owner of the host finds the alert in the register.
	if term := d.hostTermLocked(a.entry.Request.HostName); d.active && (d.register == nil || term > 0) {
		a.entry.HostTerm = term
		d.forgetSupersededLocked(d.alerts.putBack(a)...)
	}
	return op
}

// alertOwner is this process as the register knows it. A restarted Scheduler is another owner.
func (d *Daemon) alertOwner(leaderEpoch, schedulerEpoch int64) domain.AlertOwner {
	return domain.AlertOwner{ID: d.opts.Name + "/" + d.bootID, LeaderEpoch: leaderEpoch, SchedulerEpoch: schedulerEpoch}
}

// ownership is what the register answered when this process took its hosts over.
type ownership struct {
	owner domain.AlertOwner
	terms map[string]int64
	// stale is set when the register could not be told about the latest epochs.
	stale bool
}

// takeover is the result of takeOverAlerts, applied once everything else succeeded.
type takeover struct {
	ownership
	pending []domain.OutboxEntry
	// hosts and services are the states recorded with the last alert of each object.
	hosts    map[string]*domain.HostStatus
	services map[domain.ServiceKey]*domain.ServiceStatus
	// regained lists the hosts this process already had, but that another one handled in the
	// meantime: what is in memory about them is out of date.
	regained []string
}

// takeOverAlerts makes this process the only one that may alert for the hosts of req, and
// returns what the previous owners of the new ones sent or were about to send.
func (d *Daemon) takeOverAlerts(ctx context.Context, req rpc.PushConfigRequest, allHosts, newHosts []string) (takeover, error) {
	out := takeover{ownership: ownership{owner: d.alertOwner(req.LeaderEpoch, req.SchedulerEpoch)}}
	if d.register == nil || req.Slice == nil {
		return out, nil
	}
	isNew := stringSet(newHosts)
	d.mu.Lock()
	ask := make(map[string]int64, len(allHosts))
	refresh := d.owned.owner != out.owner || d.owned.stale || d.disowned
	out.terms = make(map[string]int64, len(allHosts))
	for _, h := range allHosts {
		switch {
		case isNew[h]:
			ask[h] = 0
		case refresh:
			ask[h] = d.owned.terms[h]
		}
		out.terms[h] = d.owned.terms[h]
	}
	d.mu.Unlock()
	if len(ask) == 0 {
		return out, nil
	}

	// What this process, or its previous life, already sent must be recorded first.
	flushed := d.register.flush(ctx)
	var (
		taken domain.AlertTakeover
		err   = errRegisterUnavailable
	)
	if flushed || len(newHosts) == 0 {
		tctx, cancel := context.WithTimeout(ctx, registerOpTimeout)
		taken, err = d.register.outbox.TakeOverAlerts(tctx, out.owner, ask)
		cancel()
	}
	switch {
	case err == nil:
		d.register.markUp()
	case errors.Is(err, store.ErrStaleEpoch):
		d.adoptRecordedEpochs(ctx)
		return out, fmt.Errorf("%w: a more recent scheduler owns some of the hosts", ErrStaleEpoch)
	case len(newHosts) > 0:
		// Activate in degraded check-only / alerts-held mode instead of stopping active checks.
		// Newly acquired hosts remain without a valid term (owned.stale = true) so alerts stay
		// safely held until the outbox recovers and Arbiter reconciles ownership.
		d.statErrors.Add(1)
		d.logger.Warn("cannot take over alert ownership; activating in degraded check-only mode with alerts held",
			"new_hosts", len(newHosts), "err", err)
		out.stale = true
		return out, nil
	default:
		// This process already had all the hosts. If it lost some, its claims are refused.
		d.logger.Warn("cannot refresh alert ownership, will retry", "err", err)
		out.stale = true
		return out, nil
	}
	for h, term := range taken.Terms {
		if !isNew[h] && out.terms[h] != term {
			out.regained = append(out.regained, h)
		}
		out.terms[h] = term
	}
	out.pending = taken.Pending
	out.hosts = make(map[string]*domain.HostStatus)
	out.services = make(map[domain.ServiceKey]*domain.ServiceStatus)
	for i := range taken.Latest {
		if st := taken.Latest[i].HostStatus; st != nil {
			out.hosts[st.Name] = st
		}
		if st := taken.Latest[i].ServiceStatus; st != nil {
			out.services[st.Key()] = st
		}
	}
	return out, nil
}

// hostTermLocked is the term during which alerts for host are being decided. When it is not
// known, it returns one that the register never grants.
func (d *Daemon) hostTermLocked(host string) int64 {
	if term := d.owned.terms[host]; term > 0 {
		return term
	}
	return -1
}

// needsConfigLocked reports whether the Arbiter should push the configuration again, with
// fresher epochs, because retention hydration is pending or the register does not know this
// Scheduler as the owner of its hosts.
func (d *Daemon) needsConfigLocked() bool {
	return d.active && (d.needsHydration || (d.register != nil && (d.owned.stale || d.disowned)))
}

// adoptRecordedEpochs learns the epochs already used for alerts. Reported in the answer to the
// next ping, they let an Arbiter that lost its memory continue above them.
func (d *Daemon) adoptRecordedEpochs(ctx context.Context) {
	fs, ok := d.register.outbox.(store.FencingEpochStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, registerOpTimeout)
	defer cancel()
	leaderEpoch, schedulerEpoch, err := fs.MaxFencingEpochs(ctx)
	if err != nil {
		d.logger.Warn("cannot read the recorded epochs", "err", err)
		return
	}
	d.recordedLeaderEpoch.Store(leaderEpoch)
	d.recordedSchedulerEpoch.Store(schedulerEpoch)
}

// newerSnapshot reports whether the state recorded with an alert is more recent than the one
// restored from the regularly saved state, whose timestamps are rounded to the microsecond.
func newerSnapshot(snapshot, restored time.Time) bool {
	return snapshot.Truncate(time.Microsecond).After(restored.Truncate(time.Microsecond))
}

// maybeSweepOutbox periodically picks up the alerts recorded for our hosts that are not in the
// queue, and closes those whose previous owner disappeared.
func (d *Daemon) maybeSweepOutbox(ctx context.Context) {
	if d.register == nil {
		return
	}
	d.mu.Lock()
	now := d.clk.Now()
	if !d.active || (!d.lastOutboxSweep.IsZero() && now.Sub(d.lastOutboxSweep) < outboxSweepInterval) || !d.register.available() {
		d.mu.Unlock()
		return
	}
	hosts := domain.CloneStrings(d.sortedHosts)
	gen := d.activeGen.Load()
	if len(hosts) == 0 {
		d.lastOutboxSweep = now
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()

	if !d.register.beginSweep() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, registerOpTimeout)
	defer cancel()
	var (
		err           error
		entries, lost []domain.OutboxEntry
	)
	entries, err = d.register.outbox.LoadPendingOutboxForHosts(ctx, hosts, outboxLoadLimit)
	if err == nil {
		lost, err = d.register.outbox.ExpireForeignDispatches(ctx, d.register.ownerID, hosts, foreignDispatchGrace)
	}
	touched := d.register.endSweep()

	if err != nil {
		d.statErrors.Add(1)
		d.logger.Error("periodic alert register sweep failed, will retry", "hosts", len(hosts), "err", err)
		if !refused(err) {
			d.register.markDown(err)
		}
	}
	var pending []pendingBrok
	d.mu.Lock()
	if d.active && d.activeGen.Load() == gen {
		if err == nil {
			d.lastOutboxSweep = now
		}
		for i := range lost {
			d.reportUnconfirmedLocked(&lost[i], store.OutboxOwnerLostReason, now, &pending)
		}
		d.queueRecordedAlertsLocked(entries, touched)
		d.syncQueueStatsLocked()
	}
	commit := d.beginBrokCommitLocked(pending)
	d.mu.Unlock()
	d.finishBrokCommit(commit)
}

// queueRecordedAlertsLocked queues the pending alerts read from the register, except those that
// are already known or were updated after the reading began. A PROBLEM that comes back after its
// RECOVERY was queued or sent is closed: it would announce an outage that is over.
func (d *Daemon) queueRecordedAlertsLocked(entries []domain.OutboxEntry, touched map[string]bool) {
	recovering := make(map[string]bool)
	for i := range entries {
		if a := (queuedAlert{entry: entries[i]}); a.isRecovery() && !touched[a.id()] && !d.alerts.knows(a.id()) {
			recovering[a.target()] = true
		}
	}
	for _, entry := range entries {
		hCfg, owned := d.hostCfg[entry.Request.HostName]
		if !owned || touched[entry.ID] || d.alerts.knows(entry.ID) {
			continue
		}
		req := &entry.Request
		if req.ID == "" {
			req.ID = entry.ID
		}
		if entry.ID == "" {
			entry.ID = uuid.NewString()
			req.ID = entry.ID
		}
		if req.Realm == "" {
			req.Realm = hCfg.Realm
			if sCfg, ok := d.svcCfg[domain.ServiceKey{HostName: req.HostName, Description: req.ServiceDesc}]; ok && sCfg.Realm != "" {
				req.Realm = sCfg.Realm
			}
		}
		req.Scheduler = d.opts.Name
		entry.HostTerm = d.hostTermLocked(req.HostName)
		if entry.MaxAttempts <= 0 {
			entry.MaxAttempts = d.opts.MaxNotificationAttempts
		}
		a := &queuedAlert{entry: entry, failures: entry.Attempts, notBefore: entry.NextAttemptAt}
		if a.isProblem() && !recovering[a.target()] && d.incidentOverLocked(req.HostName, req.ServiceDesc, entry.CreatedAt) {
			d.forgetSupersededLocked(a)
			continue
		}
		if !d.pushAlertLocked(a) {
			return // the queue is full, the others stay in the register for the next sweep
		}
	}
}

// incidentOverLocked reports whether the incident that was going on at raisedAt is over.
func (d *Daemon) incidentOverLocked(host, service string, raisedAt time.Time) bool {
	var (
		fine    bool
		started *time.Time
	)
	if service == "" {
		st := d.hosts[host]
		if st == nil {
			return false
		}
		fine, started = st.State == domain.HostUp, st.ProblemStartedAt
	} else {
		st := d.svcs[domain.ServiceKey{HostName: host, Description: service}]
		if st == nil {
			return false
		}
		fine, started = st.State == domain.ServiceOK, st.ProblemStartedAt
	}
	return fine || (started != nil && raisedAt.Before(started.Truncate(time.Microsecond)))
}
