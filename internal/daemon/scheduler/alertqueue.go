// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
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

	// Queue metadata managed exclusively by alertQueue under Daemon.mu.
	seq       uint64
	realmKey  string
	tag       string
	readyEl   *list.Element
	delayedIx int // >= 0 when stored in realmAlertQueue.delayed, -1 otherwise
	shed      bool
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

type delayedAlertHeap []*queuedAlert

func (h delayedAlertHeap) Len() int { return len(h) }
func (h delayedAlertHeap) Less(i, j int) bool {
	if !h[i].notBefore.Equal(h[j].notBefore) {
		return h[i].notBefore.Before(h[j].notBefore)
	}
	return h[i].seq < h[j].seq
}
func (h delayedAlertHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].delayedIx = i
	h[j].delayedIx = j
}
func (h *delayedAlertHeap) Push(x any) {
	a := x.(*queuedAlert)
	a.delayedIx = len(*h)
	*h = append(*h, a)
}
func (h *delayedAlertHeap) Pop() any {
	old := *h
	n := len(old)
	a := old[n-1]
	a.delayedIx = -1
	old[n-1] = nil
	*h = old[:n-1]
	return a
}

type realmAlertQueue struct {
	ready   *list.List       // FIFO list of immediately due alerts (*queuedAlert)
	delayed delayedAlertHeap // min-heap of alerts ordered by (notBefore, seq)
}

func (rq *realmAlertQueue) empty() bool {
	return (rq.ready == nil || rq.ready.Len() == 0) && rq.delayed.Len() == 0
}

// alertQueue holds the alerts waiting for a Reactionner, per realm and oldest first, and those
// handed over. It is guarded by Daemon.mu.
//
// Performance invariants:
//   - putBack checks recovery waiting in O(1) via recoveryCount[target] (no O(Q) list scans).
//   - Alerts with a non-zero notBefore live in a per-realm min-heap ordered by notBefore so
//     popRealm skips future-delayed alerts in O(1) instead of scanning up to 65,536 entries.
type alertQueue struct {
	capacity int
	nextSeq  uint64
	waiting  map[string]*realmAlertQueue // realm key -> ready list + delayed min-heap
	byID     map[string]*queuedAlert
	// problems points to the last waiting PROBLEM of each target.
	problems map[string]*queuedAlert
	// recoveryCount counts waiting RECOVERY alerts per target for O(1) putBack checks.
	recoveryCount map[string]int
	// delayedByTarget lists delayed alerts per target (typically 0-2 entries) so a ready
	// RECOVERY never overtakes an earlier delayed PROBLEM of the same target.
	delayedByTarget map[string][]*queuedAlert
	rrIdx           int
	// claiming holds the alerts being recorded as dispatched, outside the lock.
	claiming map[string]*queuedAlert
	handed   map[string]*inflightAlert
	// instances is the last time each Reactionner process asked for work.
	instances map[string]time.Time

	byIDPeak            int
	problemsPeak        int
	recoveryCountPeak   int
	delayedByTargetPeak int
	handedPeak          int
	claimingPeak        int
}

func newAlertQueue(capacity int) alertQueue {
	return alertQueue{
		capacity:        capacity,
		waiting:         make(map[string]*realmAlertQueue),
		byID:            make(map[string]*queuedAlert),
		problems:        make(map[string]*queuedAlert),
		recoveryCount:   make(map[string]int),
		delayedByTarget: make(map[string][]*queuedAlert),
		claiming:        make(map[string]*queuedAlert),
		handed:          make(map[string]*inflightAlert),
		instances:       make(map[string]time.Time),
	}
}

// clearWaiting forgets the alerts that were not handed over.
func (q *alertQueue) clearWaiting() {
	q.waiting = make(map[string]*realmAlertQueue)
	q.byID = make(map[string]*queuedAlert)
	q.problems = make(map[string]*queuedAlert)
	q.recoveryCount = make(map[string]int)
	q.delayedByTarget = make(map[string][]*queuedAlert)
	q.rrIdx = 0
	q.byIDPeak = 0
	q.problemsPeak = 0
	q.recoveryCountPeak = 0
	q.delayedByTargetPeak = 0
}

func (q *alertQueue) notePeaks() {
	if n := len(q.byID); n > q.byIDPeak {
		q.byIDPeak = n
	}
	if n := len(q.problems); n > q.problemsPeak {
		q.problemsPeak = n
	}
	if n := len(q.recoveryCount); n > q.recoveryCountPeak {
		q.recoveryCountPeak = n
	}
	if n := len(q.delayedByTarget); n > q.delayedByTargetPeak {
		q.delayedByTargetPeak = n
	}
	if n := len(q.handed); n > q.handedPeak {
		q.handedPeak = n
	}
	if n := len(q.claiming); n > q.claimingPeak {
		q.claimingPeak = n
	}
}

// shrink recreates empty high-churn maps after peaking above shrinkThreshold and
// shrinks oversized delayed heaps.
func (q *alertQueue) shrink() {
	q.notePeaks()
	for _, rq := range q.waiting {
		if rq != nil && cap(rq.delayed) > shrinkThreshold && len(rq.delayed) < cap(rq.delayed)/4 {
			newCap := max(len(rq.delayed)*2, 256)
			shrunk := make(delayedAlertHeap, len(rq.delayed), newCap)
			copy(shrunk, rq.delayed)
			rq.delayed = shrunk
		}
	}
	if len(q.byID) == 0 && q.byIDPeak > shrinkThreshold {
		q.byID = make(map[string]*queuedAlert)
		q.byIDPeak = 0
	}
	if len(q.problems) == 0 && q.problemsPeak > shrinkThreshold {
		q.problems = make(map[string]*queuedAlert)
		q.problemsPeak = 0
	}
	if len(q.recoveryCount) == 0 && q.recoveryCountPeak > shrinkThreshold {
		q.recoveryCount = make(map[string]int)
		q.recoveryCountPeak = 0
	}
	if len(q.delayedByTarget) == 0 && q.delayedByTargetPeak > shrinkThreshold {
		q.delayedByTarget = make(map[string][]*queuedAlert)
		q.delayedByTargetPeak = 0
	}
	if len(q.handed) == 0 && q.handedPeak > shrinkThreshold {
		q.handed = make(map[string]*inflightAlert)
		q.handedPeak = 0
	}
	if len(q.claiming) == 0 && q.claimingPeak > shrinkThreshold {
		q.claiming = make(map[string]*queuedAlert)
		q.claimingPeak = 0
	}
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

func (q *alertQueue) ensureRealm(rk string) *realmAlertQueue {
	rq := q.waiting[rk]
	if rq == nil {
		rq = &realmAlertQueue{ready: list.New()}
		q.waiting[rk] = rq
	}
	return rq
}

func (q *alertQueue) insertReadyOrdered(rq *realmAlertQueue, a *queuedAlert, frontHint bool) {
	a.delayedIx = -1
	if rq.ready == nil {
		rq.ready = list.New()
	}
	if rq.ready.Len() == 0 {
		a.readyEl = rq.ready.PushBack(a)
		return
	}
	if frontHint {
		// putBack / promoted earlier-seq items typically belong at the front.
		for el := rq.ready.Front(); el != nil; el = el.Next() {
			if a.seq < el.Value.(*queuedAlert).seq {
				a.readyEl = rq.ready.InsertBefore(a, el)
				return
			}
		}
		a.readyEl = rq.ready.PushBack(a)
		return
	}
	// Normal push appends in ascending seq order; check back first for O(1) common case.
	if back := rq.ready.Back(); back != nil && back.Value.(*queuedAlert).seq <= a.seq {
		a.readyEl = rq.ready.PushBack(a)
		return
	}
	for el := rq.ready.Back(); el != nil; el = el.Prev() {
		if el.Value.(*queuedAlert).seq <= a.seq {
			a.readyEl = rq.ready.InsertAfter(a, el)
			return
		}
	}
	a.readyEl = rq.ready.PushFront(a)
}

func (q *alertQueue) addDelayed(rq *realmAlertQueue, a *queuedAlert, target string) {
	a.readyEl = nil
	heap.Push(&rq.delayed, a)
	q.delayedByTarget[target] = append(q.delayedByTarget[target], a)
	if n := len(q.delayedByTarget); n > q.delayedByTargetPeak {
		q.delayedByTargetPeak = n
	}
}

func (q *alertQueue) removeDelayedTarget(target string, a *queuedAlert) {
	list := q.delayedByTarget[target]
	for i, item := range list {
		if item == a {
			last := len(list) - 1
			list[i] = list[last]
			list[last] = nil
			list = list[:last]
			if len(list) == 0 {
				delete(q.delayedByTarget, target)
			} else {
				q.delayedByTarget[target] = list
			}
			return
		}
	}
}

func (q *alertQueue) minDelayedSeq(target string) (uint64, bool) {
	items := q.delayedByTarget[target]
	if len(items) == 0 {
		return 0, false
	}
	minSeq := items[0].seq
	for _, item := range items[1:] {
		if item.seq < minSeq {
			minSeq = item.seq
		}
	}
	return minSeq, true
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
	q.nextSeq++
	a.seq = q.nextSeq
	rk := normalizeRealmKey(a.entry.Request.Realm)
	a.realmKey = rk
	a.readyEl = nil
	a.delayedIx = -1

	rq := q.ensureRealm(rk)
	if !a.notBefore.IsZero() {
		q.addDelayed(rq, a, target)
	} else {
		q.insertReadyOrdered(rq, a, false)
	}
	q.byID[a.id()] = a
	switch {
	case a.isProblem():
		q.problems[target] = a
	case a.isRecovery():
		delete(q.problems, target)
		q.recoveryCount[target]++
	}
	q.notePeaks()
	return superseded, true
}

// putBack returns alerts that did not leave to the head of their queue. It drops, and returns,
// the PROBLEM alerts that a more recent one replaced in the meantime.
func (q *alertQueue) putBack(alerts ...*queuedAlert) (superseded []*queuedAlert) {
	for _, a := range slices.Backward(alerts) {
		rk := normalizeRealmKey(a.entry.Request.Realm)
		target := a.target()
		problem := a.isProblem() && q.recoveryCount[target] == 0
		if problem && q.problems[target] != nil {
			superseded = append(superseded, a)
			continue
		}
		if a.seq == 0 {
			q.nextSeq++
			a.seq = q.nextSeq
		}
		a.realmKey = rk
		a.readyEl = nil
		a.delayedIx = -1
		rq := q.ensureRealm(rk)
		if !a.notBefore.IsZero() {
			q.addDelayed(rq, a, target)
		} else {
			q.insertReadyOrdered(rq, a, true)
		}
		q.byID[a.id()] = a
		if problem {
			q.problems[target] = a
		} else if a.isRecovery() {
			q.recoveryCount[target]++
		}
		q.notePeaks()
	}
	return superseded
}

func (q *alertQueue) remove(a *queuedAlert) *queuedAlert {
	if a == nil {
		return nil
	}
	rk := a.realmKey
	if rk == "" {
		rk = normalizeRealmKey(a.entry.Request.Realm)
	}
	target := a.target()
	if rq := q.waiting[rk]; rq != nil {
		if a.readyEl != nil {
			rq.ready.Remove(a.readyEl)
			a.readyEl = nil
		} else if a.delayedIx >= 0 && a.delayedIx < rq.delayed.Len() {
			heap.Remove(&rq.delayed, a.delayedIx)
			q.removeDelayedTarget(target, a)
		}
		if rq.empty() {
			delete(q.waiting, rk)
		}
	}
	delete(q.byID, a.id())
	if q.problems[target] == a {
		delete(q.problems, target)
	}
	if a.isRecovery() {
		if cnt := q.recoveryCount[target] - 1; cnt <= 0 {
			delete(q.recoveryCount, target)
		} else {
			q.recoveryCount[target] = cnt
		}
	}
	return a
}

// retainHosts drops the waiting alerts of the hosts that keep rejects.
func (q *alertQueue) retainHosts(keep func(host string) bool) {
	for _, a := range q.byID {
		if !keep(a.entry.Request.HostName) {
			q.remove(a)
		}
	}
}

// promoteDueLocked moves alerts whose notBefore <= now from the delayed min-heap to ready.
func (q *alertQueue) promoteDueLocked(rq *realmAlertQueue, now time.Time) {
	for rq.delayed.Len() > 0 && !now.Before(rq.delayed[0].notBefore) {
		a := heap.Pop(&rq.delayed).(*queuedAlert)
		q.removeDelayedTarget(a.target(), a)
		a.notBefore = time.Time{}
		q.insertReadyOrdered(rq, a, true)
	}
}

// popRealm takes the due alerts of one realm, except those of the targets in blocked. An alert
// blocks the later ones of its target, so a RECOVERY never overtakes its PROBLEM. Event handler
// runs only wait for an earlier run that is not due yet.
func (q *alertQueue) popRealm(rk string, limit int, now time.Time, blocked map[string]bool, out *[]*queuedAlert) {
	rq := q.waiting[rk]
	if rq == nil {
		return
	}
	q.promoteDueLocked(rq, now)
	if rq.ready == nil || rq.ready.Len() == 0 {
		return
	}
	for el := rq.ready.Front(); el != nil && len(*out) < limit; {
		next := el.Next()
		a := el.Value.(*queuedAlert)
		target := a.target()
		if !blocked[target] {
			if minDelSeq, hasDel := q.minDelayedSeq(target); hasDel && minDelSeq < a.seq {
				blocked[target] = true
			} else {
				blocked[target] = a.isNotification()
				*out = append(*out, q.remove(a))
			}
		}
		el = next
	}
}

func (q *alertQueue) popRealmWithTags(rk string, workerTags []string, limit int, now time.Time, blocked map[string]bool, out *[]*queuedAlert) {
	rq := q.waiting[rk]
	if rq == nil {
		return
	}
	q.promoteDueLocked(rq, now)
	if rq.ready == nil || rq.ready.Len() == 0 {
		return
	}
	for el := rq.ready.Front(); el != nil && len(*out) < limit; {
		next := el.Next()
		a := el.Value.(*queuedAlert)
		target := a.target()
		if !blocked[target] && (len(workerTags) == 0 || matchesTag(a.tag, workerTags)) {
			if minDelSeq, hasDel := q.minDelayedSeq(target); hasDel && minDelSeq < a.seq {
				blocked[target] = true
			} else {
				blocked[target] = a.isNotification()
				*out = append(*out, q.remove(a))
			}
		}
		el = next
	}
}

// pop removes up to limit due alerts that a Reactionner of realm may send: its own realm then
// "all", or every realm in turn when it serves "all". A contact is told about one object by one
// alert at a time: the next one waits for the outcome of the previous one.
func (q *alertQueue) pop(realm string, limit int, now time.Time) []*queuedAlert {
	return q.popWithTags(realm, nil, limit, now)
}

func (q *alertQueue) popWithTags(realm string, workerTags []string, limit int, now time.Time) []*queuedAlert {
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
		q.popRealmWithTags(rk, workerTags, limit, now, blocked, &out)
		q.popRealmWithTags("all", workerTags, limit, now, blocked, &out)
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
		q.popRealmWithTags(keys[(start+i)%len(keys)], workerTags, limit, now, blocked, &out)
	}
	return out
}

// nextDelayedDue returns the earliest notBefore among delayed alerts matching realm, if any.
func (q *alertQueue) nextDelayedDue(realm string) (time.Time, bool) {
	var best time.Time
	found := false
	consider := func(rk string) {
		rq := q.waiting[rk]
		if rq == nil || rq.delayed.Len() == 0 {
			return
		}
		t := rq.delayed[0].notBefore
		if !found || t.Before(best) {
			best = t
			found = true
		}
	}
	if rk := normalizeRealmKey(realm); rk != "all" {
		consider(rk)
		consider("all")
	} else {
		for rk := range q.waiting {
			consider(rk)
		}
	}
	return best, found
}
