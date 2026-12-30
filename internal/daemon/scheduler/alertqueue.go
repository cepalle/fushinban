// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"container/heap"
	"container/list"
	"slices"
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
	route     workRoute
	readyEl   *list.Element
	delayedIx int // >= 0 when stored in routeAlertQueue.delayed, -1 otherwise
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

type routeAlertQueue struct {
	ready   *list.List       // FIFO list of immediately due alerts (*queuedAlert)
	delayed delayedAlertHeap // min-heap of alerts ordered by (notBefore, seq)
}

func (rq *routeAlertQueue) empty() bool {
	return (rq.ready == nil || rq.ready.Len() == 0) && rq.delayed.Len() == 0
}

// alertQueue holds the alerts waiting for a Reactionner, per route and oldest first, and those
// handed over. It is guarded by Daemon.mu.
//
// Performance invariants:
//   - putBack checks recovery waiting in O(1) via recoveryCount[target] (no O(Q) list scans).
//   - Alerts with a non-zero notBefore live in a per-route min-heap ordered by notBefore so
//     popRoute skips future-delayed alerts in O(1) instead of scanning up to 65,536 entries.
type alertQueue struct {
	capacity int
	nextSeq  uint64
	waiting  map[workRoute]*routeAlertQueue // ready list + delayed min-heap
	byID     map[string]*queuedAlert
	// problems points to the last waiting PROBLEM of each target.
	problems map[string]*queuedAlert
	// recoveryCount counts waiting RECOVERY alerts per target for O(1) putBack checks.
	recoveryCount map[string]int
	// delayedByTarget lists delayed alerts per target (typically 0-2 entries) so a ready
	// RECOVERY never overtakes an earlier delayed PROBLEM of the same target.
	delayedByTarget map[string][]*queuedAlert
	turn            int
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
		waiting:         make(map[workRoute]*routeAlertQueue),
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
	q.waiting = make(map[workRoute]*routeAlertQueue)
	q.byID = make(map[string]*queuedAlert)
	q.problems = make(map[string]*queuedAlert)
	q.recoveryCount = make(map[string]int)
	q.delayedByTarget = make(map[string][]*queuedAlert)
	q.turn = 0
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

// attach files an alert under its route, by default that of its realm for untagged workers.
// Every alert of one target must have the same route, for their order to be kept.
func (q *alertQueue) attach(a *queuedAlert, frontHint bool) {
	if a.route == (workRoute{}) {
		a.route = newWorkRoute(a.entry.Request.Realm, "")
	}
	rq := q.waiting[a.route]
	if rq == nil {
		rq = &routeAlertQueue{ready: list.New()}
		q.waiting[a.route] = rq
	}
	a.readyEl, a.delayedIx = nil, -1
	if a.notBefore.IsZero() {
		q.insertReadyOrdered(rq, a, frontHint)
	} else {
		q.addDelayed(rq, a, a.target())
	}
}

func (q *alertQueue) detach(a *queuedAlert) {
	rq := q.waiting[a.route]
	if rq == nil {
		return
	}
	if a.readyEl != nil {
		rq.ready.Remove(a.readyEl)
		a.readyEl = nil
	} else if a.delayedIx >= 0 && a.delayedIx < rq.delayed.Len() {
		heap.Remove(&rq.delayed, a.delayedIx)
		q.removeDelayedTarget(a.target(), a)
	}
	if rq.empty() {
		delete(q.waiting, a.route)
	}
}

// reroute files the waiting alerts again, after the realm or the tag of objects changed.
func (q *alertQueue) reroute(routeOf func(*domain.NotificationRequest) workRoute) {
	for _, a := range q.byID {
		if route := routeOf(&a.entry.Request); route != a.route {
			q.detach(a)
			a.route = route
			q.attach(a, true)
		}
	}
}

func (q *alertQueue) insertReadyOrdered(rq *routeAlertQueue, a *queuedAlert, frontHint bool) {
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

func (q *alertQueue) addDelayed(rq *routeAlertQueue, a *queuedAlert, target string) {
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
	q.attach(a, false)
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
		q.attach(a, true)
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
	target := a.target()
	q.detach(a)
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
	q.drop(func(a *queuedAlert) bool { return !keep(a.entry.Request.HostName) })
}

// drop removes the waiting alerts that match and returns them.
func (q *alertQueue) drop(match func(*queuedAlert) bool) []*queuedAlert {
	var dropped []*queuedAlert
	for _, a := range q.byID {
		if match(a) {
			dropped = append(dropped, q.remove(a))
		}
	}
	return dropped
}

// promoteDueLocked moves alerts whose notBefore <= now from the delayed min-heap to ready.
func (q *alertQueue) promoteDueLocked(rq *routeAlertQueue, now time.Time) {
	for rq.delayed.Len() > 0 && !now.Before(rq.delayed[0].notBefore) {
		a := heap.Pop(&rq.delayed).(*queuedAlert)
		q.removeDelayedTarget(a.target(), a)
		a.notBefore = time.Time{}
		q.insertReadyOrdered(rq, a, true)
	}
}

// popRoute takes the due alerts of one route, except those of the targets in blocked. An alert
// blocks the later ones of its target, so a RECOVERY never overtakes its PROBLEM. Event handler
// runs only wait for an earlier run that is not due yet.
func (q *alertQueue) popRoute(route workRoute, limit int, now time.Time, blocked map[string]bool, out *[]*queuedAlert) {
	rq := q.waiting[route]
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

// pop removes up to limit due alerts that a Reactionner of realm without tags may send.
func (q *alertQueue) pop(realm string, limit int, now time.Time) []*queuedAlert {
	return q.popWithTags(realm, nil, limit, now)
}

// popWithTags removes up to limit due alerts that a Reactionner of realm carrying tags may send.
// A contact is told about one object by one alert at a time: the next one waits for the outcome
// of the previous one.
func (q *alertQueue) popWithTags(realm string, tags []string, limit int, now time.Time) []*queuedAlert {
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
	for _, route := range q.servedRoutes(normalizeRealmKey(realm), tags) {
		q.popRoute(route, limit, now, blocked, &out)
	}
	return out
}

// servedRoutes returns the routes with waiting alerts that a Reactionner of realm key realm
// carrying tags may take: those of its realm, then those open to every realm. Each group starts
// with another route every time, so that none starves.
func (q *alertQueue) servedRoutes(realm string, tags []string) []workRoute {
	var own, shared []workRoute
	for route := range q.waiting {
		switch {
		case !route.servedBy(realm, tags):
		case route.realm == realm && realm != "all":
			own = append(own, route)
		default:
			shared = append(shared, route)
		}
	}
	turn := q.turn
	q.turn++
	var routes []workRoute
	for _, group := range [][]workRoute{own, shared} {
		slices.SortFunc(group, func(a, b workRoute) int {
			return cmp.Or(cmp.Compare(a.realm, b.realm), cmp.Compare(a.tag, b.tag))
		})
		if n := len(group); n > 0 {
			routes = append(append(routes, group[turn%n:]...), group[:turn%n]...)
		}
	}
	return routes
}

// nextDelayedDue returns when the first delayed alert that such a Reactionner may take is due.
func (q *alertQueue) nextDelayedDue(realm string, tags []string) (time.Time, bool) {
	var best time.Time
	found := false
	for route, rq := range q.waiting {
		if rq.delayed.Len() == 0 || !route.servedBy(realm, tags) {
			continue
		}
		if t := rq.delayed[0].notBefore; !found || t.Before(best) {
			best, found = t, true
		}
	}
	return best, found
}
