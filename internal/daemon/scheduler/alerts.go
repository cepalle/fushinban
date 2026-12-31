// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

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

// raiseAlertLocked queues an alert, which concludeAndUnlock then has recorded.
func (d *Daemon) raiseAlertLocked(req domain.NotificationRequest, number int, incident *time.Time, fx *effects) {
	now := fx.now
	a := &queuedAlert{
		entry: domain.OutboxEntry{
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
		},
	}
	if !d.pushAlertLocked(a) {
		a.shed = true
	}
	fx.raised = append(fx.raised, a)
}

// alertRouteLocked tells which Reactionners may send the alerts of an object.
func (d *Daemon) alertRouteLocked(req *domain.NotificationRequest) workRoute {
	if s, ok := d.svcCfg[domain.ServiceKey{HostName: req.HostName, Description: req.ServiceDesc}]; ok {
		return newWorkRoute(s.Realm, s.ReactionnerTag)
	}
	if h, ok := d.hostCfg[req.HostName]; ok {
		return newWorkRoute(h.Realm, h.ReactionnerTag)
	}
	return newWorkRoute(req.Realm, "")
}

// putBackAlertsLocked queues again alerts that did not leave.
func (d *Daemon) putBackAlertsLocked(alerts ...*queuedAlert) {
	for _, a := range alerts {
		a.route = d.alertRouteLocked(&a.entry.Request)
	}
	d.forgetSupersededLocked(d.alerts.putBack(alerts...)...)
}

func (d *Daemon) pushAlertLocked(a *queuedAlert) bool {
	a.route = d.alertRouteLocked(&a.entry.Request)
	superseded, ok := d.alerts.push(a)
	d.forgetSupersededLocked(superseded)
	if !ok {
		d.statDroppedActions.Add(1)
		d.statErrors.Add(1)
	} else {
		d.notifyActionWaitersLocked()
	}
	return ok
}

func (d *Daemon) collectShedAlertLogsLocked(raised []*queuedAlert) []alertShedLog {
	var logs []alertShedLog
	for _, a := range raised {
		if a.shed {
			req := &a.entry.Request
			logs = append(logs, alertShedLog{
				capacity: d.opts.MaxActionQueue,
				host:     req.HostName,
				service:  req.ServiceDesc,
				contact:  req.ContactName,
				typ:      req.NotificationType,
			})
		}
	}
	return logs
}

func (d *Daemon) logShedAlerts(logs []alertShedLog) {
	for i := range logs {
		l := &logs[i]
		d.logger.Warn("action queue at capacity; shedding notification",
			"capacity", l.capacity,
			"host", l.host,
			"service", l.service,
			"contact", l.contact,
			"type", l.typ,
		)
	}
}

func (d *Daemon) logUnconfirmedAlerts(logs []unconfirmedAlertLog) {
	for i := range logs {
		l := &logs[i]
		d.logger.Warn("alert outcome unknown, not sending it again",
			"id", l.id, "host", l.host, "service", l.service,
			"contact", l.contact, "type", l.notificationType, "reason", l.reason)
	}
}

func (d *Daemon) logDeadLetterAlerts(logs []deadLetterAlertLog) {
	for i := range logs {
		l := &logs[i]
		d.logger.Error("alert could not be sent, giving up",
			"id", l.id, "host", l.host, "service", l.service,
			"contact", l.contact, "attempts", l.attempts, "err", l.err)
	}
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
	return d.LeaseActionsForRealmAndTags(reactionnerName, realm, nil, max)
}

// LeaseActionsForRealmAndTags hands up to max alerts matching realm and worker tags to a Reactionner.
func (d *Daemon) LeaseActionsForRealmAndTags(reactionnerName, realm string, tags []string, max int) []domain.NotificationRequest {
	return d.leaseActions(context.Background(), rpc.LeaseActionsRequest{ReactionnerName: reactionnerName, Realm: realm, Tags: tags, Max: max})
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
	mayAlert := d.mayAlertLocked(now)
	var batch []*queuedAlert
	if mayAlert {
		batch = d.alerts.popWithTags(req.Realm, req.Tags, limit-len(out), now)
	}
	out = append(out, d.leaseFollowUpsLocked(&req, limit-len(out)-len(batch), now)...)
	if !mayAlert {
		d.mu.Unlock()
		return out
	}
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
	for _, a := range batch {
		delete(d.alerts.claiming, a.id())
	}
	steppedDown := !d.active || d.activeGen.Load() != gen
	plan := planClaimOutcomes(&claimReconcileInput{
		batch:       batch,
		claims:      claims,
		claimErr:    err,
		steppedDown: steppedDown,
		ctxCanceled: ctx.Err() != nil,
		now:         now,
		ownedTerms:  d.owned.terms,
	})
	if plan.recordClaimErr {
		d.statErrors.Add(1)
	}
	if len(plan.registerOps) > 0 {
		d.register.add(plan.registerOps...)
	}
	for _, a := range plan.handOver {
		out = append(out, d.handOverLocked(a, req.InstanceID, now))
	}
	if plan.markDisowned {
		d.disowned = true
	}
	disowned := d.disowned
	if len(plan.requeue) > 0 {
		back := make([]*queuedAlert, len(plan.requeue))
		for i, rq := range plan.requeue {
			if rq.hasNotBefore {
				rq.alert.notBefore = rq.notBefore
			}
			back[i] = rq.alert
		}
		d.putBackAlertsLocked(back...)
	}
	d.syncQueueStatsLocked()
	d.mu.Unlock()

	if plan.recordClaimErr {
		d.logger.Error("cannot claim alerts, they are kept", "alerts", len(batch), "err", err)
	}
	for _, a := range plan.alreadyHandled {
		d.logger.Info("alert already handled, not sending it again",
			"id", a.id(), "host", a.entry.Request.HostName, "service", a.entry.Request.ServiceDesc)
	}
	if err == nil && disowned {
		d.logger.Warn("another scheduler owns the alerts of some hosts, holding them", "alerts", len(plan.requeue))
	}
	d.writeRegister()
	return out
}

func stringSet(in []string) map[string]bool {
	if len(in) == 0 {
		return nil
	}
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
// Callers emit returned unconfirmed logs strictly outside d.mu via logUnconfirmedAlerts.
func (d *Daemon) expireHandedAlertsLocked(now time.Time, pending *[]pendingBrok) ([]registerOp, []unconfirmedAlertLog) {
	plan := planHandedAlertExpirations(d.alerts.handed, d.alerts.instances, now)
	for _, id := range plan.expiredIDs {
		delete(d.alerts.handed, id)
	}
	for _, instance := range plan.pruneInstances {
		delete(d.alerts.instances, instance)
	}
	if n := int64(len(plan.expiredIDs)); n > 0 {
		d.statUnconfirmedActions.Add(n)
		d.statErrors.Add(n)
		*pending = append(*pending, plan.broks...)
	}
	return plan.ops, plan.logs
}

// recordUnconfirmedLocked records stats and a brok for an alert that may not have been sent,
// returning a structured log entry for the caller to emit outside d.mu.
func (d *Daemon) recordUnconfirmedLocked(e *domain.OutboxEntry, reason string, now time.Time, pending *[]pendingBrok) unconfirmedAlertLog {
	d.statUnconfirmedActions.Add(1)
	d.statErrors.Add(1)
	*pending = append(*pending, buildUnconfirmedBrok(&e.Request, reason, now))
	return makeUnconfirmedAlertLog(e, reason)
}

// SubmitActionResults records what Reactionners report. It also works for a Scheduler that was
// demoted in the meantime: only it knows what the report is about.
func (d *Daemon) SubmitActionResults(results []domain.NotificationResult) {
	d.mu.Lock()
	now := d.clk.Now()
	plan := planActionResults(&actionResultsInput{
		results:     results,
		handed:      d.alerts.handed,
		now:         now,
		active:      d.active,
		hasRegister: d.register != nil,
		ownedTerms:  d.owned.terms,
	})
	for _, id := range plan.removeHanded {
		delete(d.alerts.handed, id)
	}
	for _, rm := range plan.retries {
		rm.alert.failures = rm.failures
		rm.alert.notBefore = rm.notBefore
		if rm.requeue {
			rm.alert.entry.HostTerm = rm.hostTerm
			d.putBackAlertsLocked(rm.alert)
		}
	}
	if plan.stats.stale > 0 {
		d.statStaleResults.Add(plan.stats.stale)
	}
	if plan.stats.sent > 0 {
		d.statActionsSent.Add(plan.stats.sent)
	}
	if plan.stats.unconfirmed > 0 {
		d.statUnconfirmedActions.Add(plan.stats.unconfirmed)
	}
	if plan.stats.deadLetter > 0 {
		d.statDeadLetterActions.Add(plan.stats.deadLetter)
	}
	if plan.stats.errors > 0 {
		d.statErrors.Add(plan.stats.errors)
	}
	d.syncQueueStatsLocked()
	commit := d.beginBrokCommitLocked(plan.broks)
	d.mu.Unlock()

	d.logDeadLetterAlerts(plan.deadLetterLogs)
	d.finishBrokCommit(commit)
	if d.register != nil {
		d.register.record(plan.ops)
		d.writeRegister()
	}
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
	out := takeover{owner: d.alertOwner(req.LeaderEpoch, req.SchedulerEpoch)}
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
	return hostTermFromMap(d.owned.terms, host)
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
	var (
		pending         []pendingBrok
		unconfirmedLogs []unconfirmedAlertLog
		shedLog         *alertShedLog
	)
	d.mu.Lock()
	if d.active && d.activeGen.Load() == gen {
		if err == nil {
			d.lastOutboxSweep = now
		}
		for i := range lost {
			unconfirmedLogs = append(unconfirmedLogs, d.recordUnconfirmedLocked(&lost[i], store.OutboxOwnerLostReason, now, &pending))
		}
		shedLog = d.queueRecordedAlertsLocked(entries, touched)
		d.syncQueueStatsLocked()
	}
	commit := d.beginBrokCommitLocked(pending)
	d.mu.Unlock()
	d.logUnconfirmedAlerts(unconfirmedLogs)
	if shedLog != nil {
		d.logShedAlerts([]alertShedLog{*shedLog})
	}
	d.finishBrokCommit(commit)
}

// queueRecordedAlertsLocked queues the pending alerts read from the register, except those that
// are already known or were updated after the reading began. A PROBLEM that comes back after its
// RECOVERY was queued or sent is closed: it would announce an outage that is over.
func (d *Daemon) queueRecordedAlertsLocked(entries []domain.OutboxEntry, touched map[string]bool) *alertShedLog {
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
			entry.ID = uuid.New().String()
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
			// the queue is full, the others stay in the register for the next sweep
			return &alertShedLog{
				capacity: d.opts.MaxActionQueue,
				host:     req.HostName,
				service:  req.ServiceDesc,
				contact:  req.ContactName,
				typ:      req.NotificationType,
			}
		}
	}
	return nil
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
