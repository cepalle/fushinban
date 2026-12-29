// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/list"
	"slices"
	"sort"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// queuedAlert is an alert (or event handler run) on its way to a Reactionner.
type queuedAlert struct {
	// entry is what the outbox records. entry.Attempts numbers the last hand-over tried.
	entry domain.OutboxEntry
	// failures counts the hand-overs that ended with the proof that nothing left.
	failures  int
	notBefore time.Time
}

func (a *queuedAlert) id() string { return a.entry.ID }

func (a *queuedAlert) isNotification() bool {
	return a.entry.Request.Kind != domain.NotificationKindEventHandler
}

func (a *queuedAlert) isProblem() bool {
	return a.isNotification() && a.entry.Request.NotificationType == domain.NotificationProblem
}

func (a *queuedAlert) isRecovery() bool {
	return a.isNotification() && a.entry.Request.NotificationType == domain.NotificationRecovery
}

// target identifies who is told about what: two unsent PROBLEM alerts of one target say the
// same thing.
func (a *queuedAlert) target() string {
	r := &a.entry.Request
	return r.Kind + "\x00" + string(r.ObjectType) + "\x00" + r.HostName + "\x00" + r.ServiceDesc +
		"\x00" + r.ContactName + "\x00" + r.CommandName
}

// inflightAlert is an alert handed to a Reactionner whose outcome is not known yet.
type inflightAlert struct {
	*queuedAlert
	handedAt time.Time
	deadline time.Time
	// instance is the Reactionner process that received the alert, "" when it did not say.
	instance string
}

// alertQueue holds the alerts waiting for a Reactionner, per realm and oldest first, and those
// handed over. It is guarded by Daemon.mu.
type alertQueue struct {
	capacity int
	waiting  map[string]*list.List // realm key -> *queuedAlert
	byID     map[string]*list.Element
	// problems points to the last waiting PROBLEM of each target.
	problems map[string]*list.Element
	rrIdx    int
	// claiming holds the alerts being recorded as dispatched, outside the lock.
	claiming map[string]*queuedAlert
	handed   map[string]*inflightAlert
	// instances is the last time each Reactionner process asked for work.
	instances map[string]time.Time
}

func newAlertQueue(capacity int) alertQueue {
	return alertQueue{
		capacity:  capacity,
		waiting:   make(map[string]*list.List),
		byID:      make(map[string]*list.Element),
		problems:  make(map[string]*list.Element),
		claiming:  make(map[string]*queuedAlert),
		handed:    make(map[string]*inflightAlert),
		instances: make(map[string]time.Time),
	}
}

// clearWaiting forgets the alerts that were not handed over.
func (q *alertQueue) clearWaiting() {
	q.waiting = make(map[string]*list.List)
	q.byID = make(map[string]*list.Element)
	q.problems = make(map[string]*list.Element)
	q.rrIdx = 0
}

func (q *alertQueue) waitingCount() int { return len(q.byID) }

func (q *alertQueue) knows(id string) bool {
	if _, ok := q.byID[id]; ok {
		return true
	}
	if _, ok := q.claiming[id]; ok {
		return true
	}
	_, ok := q.handed[id]
	return ok
}

// push appends an alert. A PROBLEM replaces the previous PROBLEM of the same target when that
// one is still waiting, for example because the alerts are on hold: the contact gets one
// up-to-date alert instead of a burst of reminders. ok is false when the queue is full.
func (q *alertQueue) push(a *queuedAlert) (superseded *queuedAlert, ok bool) {
	target := a.target()
	if a.isProblem() {
		if prev := q.problems[target]; prev != nil {
			superseded = q.remove(prev)
		}
	}
	if len(q.byID) >= q.capacity {
		return superseded, false
	}
	rk := normalizeRealmKey(a.entry.Request.Realm)
	l := q.waiting[rk]
	if l == nil {
		l = list.New()
		q.waiting[rk] = l
	}
	el := l.PushBack(a)
	q.byID[a.id()] = el
	switch {
	case a.isProblem():
		q.problems[target] = el
	case a.isRecovery():
		delete(q.problems, target)
	}
	return superseded, true
}

// putBack returns alerts that did not leave to the head of their queue. It drops, and returns,
// the PROBLEM alerts that a more recent one replaced in the meantime.
func (q *alertQueue) putBack(alerts ...*queuedAlert) (superseded []*queuedAlert) {
	for _, a := range slices.Backward(alerts) {
		rk := normalizeRealmKey(a.entry.Request.Realm)
		l := q.waiting[rk]
		if l == nil {
			l = list.New()
		}
		target := a.target()
		problem := a.isProblem() && !q.recoveryWaiting(l, target)
		if problem && q.problems[target] != nil {
			superseded = append(superseded, a)
			continue
		}
		q.waiting[rk] = l
		el := l.PushFront(a)
		q.byID[a.id()] = el
		if problem {
			q.problems[target] = el
		}
	}
	return superseded
}

func (q *alertQueue) recoveryWaiting(l *list.List, target string) bool {
	for el := l.Front(); el != nil; el = el.Next() {
		if a := el.Value.(*queuedAlert); a.isRecovery() && a.target() == target {
			return true
		}
	}
	return false
}

func (q *alertQueue) remove(el *list.Element) *queuedAlert {
	a := el.Value.(*queuedAlert)
	rk := normalizeRealmKey(a.entry.Request.Realm)
	if l := q.waiting[rk]; l != nil {
		l.Remove(el)
		if l.Len() == 0 {
			delete(q.waiting, rk)
		}
	}
	delete(q.byID, a.id())
	if target := a.target(); q.problems[target] == el {
		delete(q.problems, target)
	}
	return a
}

// retainHosts drops the waiting alerts of the hosts that keep rejects.
func (q *alertQueue) retainHosts(keep func(host string) bool) {
	for _, el := range q.byID {
		if !keep(el.Value.(*queuedAlert).entry.Request.HostName) {
			q.remove(el)
		}
	}
}

// popRealm takes the due alerts of one realm, except those of the targets in blocked. An alert
// blocks the later ones of its target, so a RECOVERY never overtakes its PROBLEM. Event handler
// runs only wait for an earlier run that is not due yet.
func (q *alertQueue) popRealm(rk string, limit int, now time.Time, blocked map[string]bool, out *[]*queuedAlert) {
	l := q.waiting[rk]
	if l == nil {
		return
	}
	for el := l.Front(); el != nil && len(*out) < limit; {
		next := el.Next()
		a := el.Value.(*queuedAlert)
		if target := a.target(); !blocked[target] {
			due := !now.Before(a.notBefore)
			blocked[target] = !due || a.isNotification()
			if due {
				*out = append(*out, q.remove(el))
			}
		}
		el = next
	}
}

// pop removes up to limit due alerts that a Reactionner of realm may send: its own realm then
// "all", or every realm in turn when it serves "all". A contact is told about one object by one
// alert at a time: the next one waits for the outcome of the previous one.
func (q *alertQueue) pop(realm string, limit int, now time.Time) []*queuedAlert {
	if len(q.byID) == 0 || limit <= 0 {
		return nil
	}
	var out []*queuedAlert
	blocked := make(map[string]bool, len(q.claiming)+len(q.handed))
	for _, a := range q.claiming {
		blocked[a.target()] = a.isNotification()
	}
	for _, f := range q.handed {
		blocked[f.target()] = f.isNotification()
	}
	if rk := normalizeRealmKey(realm); rk != "all" {
		q.popRealm(rk, limit, now, blocked, &out)
		q.popRealm("all", limit, now, blocked, &out)
		return out
	}
	keys := make([]string, 0, len(q.waiting))
	for rk := range q.waiting {
		keys = append(keys, rk)
	}
	sort.Strings(keys)
	start := q.rrIdx % len(keys)
	q.rrIdx = (q.rrIdx + 1) % len(keys)
	for i := range keys {
		q.popRealm(keys[(start+i)%len(keys)], limit, now, blocked, &out)
	}
	return out
}
