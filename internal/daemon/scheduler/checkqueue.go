// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

const (
	shrinkThreshold         = 4096
	overdueCheckGracePeriod = 5 * time.Second
)

// checkQueue holds the checks waiting for their due time, per route, and those leased to
// Pollers. It is guarded by Daemon.mu.
type checkQueue struct {
	heaps      map[workRoute]*checkHeap
	queuedKeys map[checkKey]*scheduledItem
	inflight   map[string]*inflightLease
	// leased counts the leases of each object, so that knowing whether a check is running does
	// not take a walk through inflight.
	leased       map[checkKey]int
	inflightPeak int
	inflightHeap leaseHeap
}

func newCheckQueue() checkQueue {
	return checkQueue{
		heaps:      make(map[workRoute]*checkHeap),
		queuedKeys: make(map[checkKey]*scheduledItem),
		inflight:   make(map[string]*inflightLease),
		leased:     make(map[checkKey]int),
	}
}

type scheduledItem struct {
	key    checkKey
	route  workRoute
	dueAt  time.Time
	forced bool
	index  int
}

type checkHeap []*scheduledItem

func (h checkHeap) Len() int           { return len(h) }
func (h checkHeap) Less(i, j int) bool { return h[i].dueAt.Before(h[j].dueAt) }
func (h checkHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}
func (h *checkHeap) Push(x any) {
	it := x.(*scheduledItem)
	it.index = len(*h)
	*h = append(*h, it)
}
func (h *checkHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	it.index = -1
	*h = old[:n-1]
	return it
}

func (h *checkHeap) shrink() {
	if cap(*h) > shrinkThreshold && len(*h) < cap(*h)/4 {
		newCap := max(len(*h)*2, 256)
		shrunk := make(checkHeap, len(*h), newCap)
		copy(shrunk, *h)
		*h = shrunk
	}
}

type inflightLease struct {
	req        domain.CheckRequest
	route      workRoute
	leasedAt   time.Time
	deadline   time.Time
	poller     string
	activeMods []string
	heapIdx    int
}

func (l *inflightLease) key() checkKey {
	return makeCheckKey(l.req.ObjectType, l.req.HostName, l.req.ServiceDesc)
}

type leaseHeap []*inflightLease

func (h leaseHeap) Len() int           { return len(h) }
func (h leaseHeap) Less(i, j int) bool { return h[i].deadline.Before(h[j].deadline) }
func (h leaseHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].heapIdx = i
	h[j].heapIdx = j
}
func (h *leaseHeap) Push(x any) {
	l := x.(*inflightLease)
	l.heapIdx = len(*h)
	*h = append(*h, l)
}
func (h *leaseHeap) Pop() any {
	old := *h
	n := len(old)
	l := old[n-1]
	old[n-1] = nil
	l.heapIdx = -1
	*h = old[:n-1]
	return l
}

func (h *leaseHeap) shrink() {
	if cap(*h) > shrinkThreshold && len(*h) < cap(*h)/4 {
		newCap := max(len(*h)*2, 256)
		shrunk := make(leaseHeap, len(*h), newCap)
		copy(shrunk, *h)
		*h = shrunk
	}
}

func (q *checkQueue) shrinkLocked() {
	q.inflightHeap.shrink()
	for _, h := range q.heaps {
		h.shrink()
	}
	if n := len(q.inflight); n > q.inflightPeak {
		q.inflightPeak = n
	}
	if len(q.inflight) == 0 && q.inflightPeak > shrinkThreshold {
		q.inflight = make(map[string]*inflightLease)
		q.leased = make(map[checkKey]int)
		q.inflightPeak = 0
	}
}

func (q *checkQueue) checkHeapCountLocked() int { return len(q.queuedKeys) }

func (q *checkQueue) attachLocked(it *scheduledItem) {
	h := q.heaps[it.route]
	if h == nil {
		h = &checkHeap{}
		q.heaps[it.route] = h
	}
	heap.Push(h, it)
}

func (q *checkQueue) detachLocked(it *scheduledItem) {
	h := q.heaps[it.route]
	if h == nil || it.index < 0 || it.index >= h.Len() {
		return
	}
	heap.Remove(h, it.index)
	if h.Len() == 0 {
		delete(q.heaps, it.route)
	}
}

// scheduleItemLocked plans a check and returns when it is due. A check already planned earlier
// is left as it is, unless forced.
func (q *checkQueue) scheduleItemLocked(key checkKey, route workRoute, due time.Time, forced bool) time.Time {
	it, ok := q.queuedKeys[key]
	if !ok {
		it = &scheduledItem{key: key, route: route, dueAt: due, forced: forced}
		q.queuedKeys[key] = it
		q.attachLocked(it)
		return due
	}
	if forced || due.Before(it.dueAt) {
		it.forced = forced || it.forced
		q.moveItemLocked(it, route, due)
	} else {
		q.moveItemLocked(it, route, it.dueAt)
	}
	return it.dueAt
}

// rescheduleItemLocked plans a check at due, even if it was planned earlier.
func (q *checkQueue) rescheduleItemLocked(key checkKey, route workRoute, due time.Time) {
	if it, ok := q.queuedKeys[key]; ok {
		q.moveItemLocked(it, route, due)
		return
	}
	q.scheduleItemLocked(key, route, due, false)
}

func (q *checkQueue) moveItemLocked(it *scheduledItem, route workRoute, due time.Time) {
	if it.route != route {
		q.detachLocked(it)
		it.route, it.dueAt = route, due
		q.attachLocked(it)
		return
	}
	if !it.dueAt.Equal(due) {
		it.dueAt = due
		heap.Fix(q.heaps[route], it.index)
	}
}

func (q *checkQueue) removeScheduledItemLocked(key checkKey) {
	if item, ok := q.queuedKeys[key]; ok {
		delete(q.queuedKeys, key)
		q.detachLocked(item)
	}
}

// nextItemLocked returns the check due first among those a Poller of realm key realm carrying
// tags may run: in its own realm and "all", or in every realm when it serves "all".
func (q *checkQueue) nextItemLocked(realm string, tags []string) *scheduledItem {
	var next *scheduledItem
	for route, h := range q.heaps {
		if !route.servedBy(realm, tags) {
			continue
		}
		top := (*h)[0]
		if next == nil || top.dueAt.Before(next.dueAt) ||
			(top.dueAt.Equal(next.dueAt) && (route.realm < next.route.realm || (route.realm == next.route.realm && route.tag < next.route.tag))) {
			next = top
		}
	}
	return next
}

// popDueItemLocked removes and returns the check due the longest that such a Poller may run.
func (q *checkQueue) popDueItemLocked(realm string, tags []string, now time.Time) *scheduledItem {
	it := q.nextItemLocked(realm, tags)
	if it == nil || it.dueAt.After(now) {
		return nil
	}
	q.removeScheduledItemLocked(it.key)
	return it
}

func (q *checkQueue) addLeaseLocked(lease *inflightLease) {
	q.inflight[lease.req.ID] = lease
	q.leased[lease.key()]++
	if n := len(q.inflight); n > q.inflightPeak {
		q.inflightPeak = n
	}
	heap.Push(&q.inflightHeap, lease)
}

// endLeaseLocked closes a lease and returns it, nil if there is none with this id.
func (q *checkQueue) endLeaseLocked(id string) *inflightLease {
	lease, ok := q.inflight[id]
	if !ok {
		return nil
	}
	delete(q.inflight, id)
	if lease.heapIdx >= 0 {
		heap.Remove(&q.inflightHeap, lease.heapIdx)
	}
	key := lease.key()
	if q.leased[key]--; q.leased[key] <= 0 {
		delete(q.leased, key)
	}
	return lease
}

// requeueExpiredCheckLeasesLocked puts back the checks whose Poller did not answer in time.
func (q *checkQueue) requeueExpiredCheckLeasesLocked(now time.Time) {
	for q.inflightHeap.Len() > 0 && !q.inflightHeap[0].deadline.After(now) {
		lease := q.endLeaseLocked(q.inflightHeap[0].req.ID)
		if lease == nil {
			heap.Pop(&q.inflightHeap)
			continue
		}
		q.scheduleItemLocked(lease.key(), lease.route, now, false)
	}
}

// countOverdueLocked counts queued checks whose dueAt is strictly before cutoff.
// Because each route queue is a binary min-heap ordered by dueAt, it executes in O(1)
// per route when no checks are overdue and performs zero heap allocations.
func (q *checkQueue) countOverdueLocked(cutoff time.Time) int64 {
	var total int64
	var stack [64]int
	for _, h := range q.heaps {
		items := *h
		n := len(items)
		if n == 0 || !items[0].dueAt.Before(cutoff) {
			continue
		}
		sp := 1
		stack[0] = 0
		for sp > 0 {
			sp--
			idx := stack[sp]
			total++
			left := 2*idx + 1
			right := left + 1
			if right < n && items[right].dueAt.Before(cutoff) && sp < len(stack) {
				stack[sp] = right
				sp++
			}
			if left < n && items[left].dueAt.Before(cutoff) && sp < len(stack) {
				stack[sp] = left
				sp++
			}
		}
	}
	return total
}
