// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"sort"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Pure functional decision helpers for alert expiration, retry backoff, dead-lettering,
// unconfirmed reporting, and reactionner action result reconciliation.
// None of these functions acquire locks, mutate inputs, record metrics, or log.

type unconfirmedAlertLog struct {
	id               string
	host             string
	service          string
	contact          string
	notificationType string
	reason           string
}

type deadLetterAlertLog struct {
	id       string
	host     string
	service  string
	contact  string
	attempts int
	err      string
}

type alertShedLog struct {
	capacity int
	host     string
	service  string
	contact  string
	typ      string
}

// buildUnconfirmedBrok constructs the NotificationLogEntry brok payload for an alert
// whose delivery outcome is unknown.
func buildUnconfirmedBrok(req *domain.NotificationRequest, reason string, now time.Time) pendingBrok {
	return pendingBrok{
		typ: domain.BrokNotification,
		ts:  now,
		payload: domain.NotificationLogEntry{
			ObjectType:       req.ObjectType,
			HostName:         req.HostName,
			ServiceDesc:      req.ServiceDesc,
			NotificationType: req.NotificationType,
			State:            req.State,
			ContactName:      req.ContactName,
			CommandName:      req.CommandName,
			Output:           "unconfirmed: " + reason,
			OccurredAt:       now,
			AlertDetails:     req.Details(),
		},
	}
}

func makeUnconfirmedAlertLog(e *domain.OutboxEntry, reason string) unconfirmedAlertLog {
	r := &e.Request
	return unconfirmedAlertLog{
		id:               e.ID,
		host:             r.HostName,
		service:          r.ServiceDesc,
		contact:          r.ContactName,
		notificationType: r.NotificationType,
		reason:           reason,
	}
}

type handedExpirationPlan struct {
	expiredIDs     []string
	ops            []registerOp
	broks          []pendingBrok
	logs           []unconfirmedAlertLog
	pruneInstances []string
}

// planHandedAlertExpirations decides which handed-over alerts have expired without a
// reactionner report and which reactionner instances have exceeded instanceMemory.
// It performs zero heap allocations when nothing expires and no instance is stale.
func planHandedAlertExpirations(handed map[string]*inflightAlert, instances map[string]time.Time, now time.Time) handedExpirationPlan {
	var plan handedExpirationPlan
	for id, f := range handed {
		if f == nil || now.Before(f.deadline) {
			continue
		}
		seen, hasSeen := instances[f.instance]
		alive := f.instance != "" && hasSeen && now.Sub(seen) < reactionnerSilence
		if alive && now.Sub(f.handedAt) < maxAlertWait {
			continue
		}
		plan.expiredIDs = append(plan.expiredIDs, id)
	}
	if len(plan.expiredIDs) > 1 {
		sort.Strings(plan.expiredIDs)
	}
	if len(plan.expiredIDs) > 0 {
		plan.ops = make([]registerOp, 0, len(plan.expiredIDs))
		plan.broks = make([]pendingBrok, 0, len(plan.expiredIDs))
		plan.logs = make([]unconfirmedAlertLog, 0, len(plan.expiredIDs))
		for _, id := range plan.expiredIDs {
			f := handed[id]
			plan.ops = append(plan.ops, registerOp{
				kind:    opUnconfirmed,
				id:      id,
				attempt: f.entry.Attempts,
				reason:  unconfirmedLostReason,
			})
			plan.broks = append(plan.broks, buildUnconfirmedBrok(&f.entry.Request, unconfirmedLostReason, now))
			plan.logs = append(plan.logs, makeUnconfirmedAlertLog(&f.entry, unconfirmedLostReason))
		}
	}
	for instance, seen := range instances {
		if now.Sub(seen) >= instanceMemory {
			plan.pruneInstances = append(plan.pruneInstances, instance)
		}
	}
	if len(plan.pruneInstances) > 1 {
		sort.Strings(plan.pruneInstances)
	}
	return plan
}

// retryAlertBackoff computes bounded exponential backoff: min((1<<min(failures,6))*1s, 1m).
func retryAlertBackoff(failures int) time.Duration {
	shift := min(max(failures, 0), 6)
	return min(time.Duration(1<<shift)*time.Second, time.Minute)
}

type alertRetryInput struct {
	alert       *queuedAlert
	reason      string
	now         time.Time
	active      bool
	hasRegister bool
	hostTerm    int64
}

type alertRetryDecision struct {
	op          registerOp
	newFailures int
	deadLetter  bool
	nextAttempt time.Time
	requeue     bool
	newHostTerm int64
	deadLog     *deadLetterAlertLog
}

// planAlertRetry decides whether a provably unsent alert should be dead-lettered or
// retried with exponential backoff, and whether this scheduler should requeue it locally.
func planAlertRetry(in *alertRetryInput) alertRetryDecision {
	a := in.alert
	newFailures := a.failures + 1
	op := registerOp{
		kind:        opRetry,
		id:          a.id(),
		attempt:     a.entry.Attempts,
		reason:      in.reason,
		nextAttempt: in.now,
	}
	if newFailures >= a.entry.MaxAttempts {
		op.deadLetter = true
		req := &a.entry.Request
		return alertRetryDecision{
			op:          op,
			newFailures: newFailures,
			deadLetter:  true,
			nextAttempt: in.now,
			deadLog: &deadLetterAlertLog{
				id:       a.id(),
				host:     req.HostName,
				service:  req.ServiceDesc,
				contact:  req.ContactName,
				attempts: newFailures,
				err:      in.reason,
			},
		}
	}
	nextAttempt := in.now.Add(retryAlertBackoff(newFailures))
	op.nextAttempt = nextAttempt
	requeue := in.active && (!in.hasRegister || in.hostTerm > 0)
	return alertRetryDecision{
		op:          op,
		newFailures: newFailures,
		nextAttempt: nextAttempt,
		requeue:     requeue,
		newHostTerm: in.hostTerm,
	}
}

type actionResultsInput struct {
	results     []domain.NotificationResult
	handed      map[string]*inflightAlert
	now         time.Time
	active      bool
	hasRegister bool
	ownedTerms  map[string]int64
}

type actionRetryMutation struct {
	alert     *queuedAlert
	failures  int
	notBefore time.Time
	hostTerm  int64
	requeue   bool
}

type actionResultsStats struct {
	stale       int64
	sent        int64
	unconfirmed int64
	deadLetter  int64
	errors      int64
}

type actionResultsPlan struct {
	removeHanded   []string
	retries        []actionRetryMutation
	ops            []registerOp
	broks          []pendingBrok
	stats          actionResultsStats
	deadLetterLogs []deadLetterAlertLog
}

// planActionResults classifies a batch of NotificationResult reports against currently
// handed-over alerts without mutating daemon or alert state.
func planActionResults(in *actionResultsInput) actionResultsPlan {
	var plan actionResultsPlan
	if in == nil || len(in.results) == 0 {
		return plan
	}
	var consumed map[string]struct{}
	if len(in.results) > 1 {
		consumed = make(map[string]struct{}, len(in.results))
	}
	for i := range in.results {
		r := &in.results[i]
		var f *inflightAlert
		if consumed == nil {
			f = in.handed[r.RequestID]
		} else if _, done := consumed[r.RequestID]; !done {
			f = in.handed[r.RequestID]
		}
		if f == nil || f.queuedAlert == nil || (r.Attempt > 0 && r.Attempt != f.entry.Attempts) {
			plan.stats.stale++
			if f == nil && r.Success && r.RequestID != "" {
				plan.ops = append(plan.ops, registerOp{kind: opDelivered, id: r.RequestID, attempt: r.Attempt})
			}
			continue
		}
		if consumed != nil {
			consumed[r.RequestID] = struct{}{}
		}
		plan.removeHanded = append(plan.removeHanded, r.RequestID)
		plan.stats.sent++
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
			AlertDetails:     f.entry.Request.Details(),
		}
		if entry.OccurredAt.IsZero() {
			entry.OccurredAt = in.now
		}
		reason := r.Error
		if reason == "" {
			reason = r.Output
		}
		switch {
		case r.Success:
			plan.ops = append(plan.ops, registerOp{kind: opDelivered, id: r.RequestID, attempt: f.entry.Attempts})
		case r.NotSent:
			retry := planAlertRetry(&alertRetryInput{
				alert:       f.queuedAlert,
				reason:      reason,
				now:         in.now,
				active:      in.active,
				hasRegister: in.hasRegister,
				hostTerm:    hostTermFromMap(in.ownedTerms, f.entry.Request.HostName),
			})
			plan.ops = append(plan.ops, retry.op)
			if retry.deadLetter {
				plan.stats.deadLetter++
				plan.stats.errors++
				if retry.deadLog != nil {
					plan.deadLetterLogs = append(plan.deadLetterLogs, *retry.deadLog)
				}
			} else {
				plan.retries = append(plan.retries, actionRetryMutation{
					alert:     f.queuedAlert,
					failures:  retry.newFailures,
					notBefore: retry.nextAttempt,
					hostTerm:  retry.newHostTerm,
					requeue:   retry.requeue,
				})
			}
		default:
			// It failed at a point where the message may already have left.
			plan.stats.unconfirmed++
			plan.stats.errors++
			entry.Output = "unconfirmed: " + reason
			plan.ops = append(plan.ops, registerOp{
				kind:    opUnconfirmed,
				id:      r.RequestID,
				attempt: f.entry.Attempts,
				reason:  reason,
			})
		}
		plan.broks = append(plan.broks, pendingBrok{typ: domain.BrokNotification, ts: in.now, payload: entry})
	}
	return plan
}
