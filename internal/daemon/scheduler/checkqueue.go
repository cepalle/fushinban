// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const shrinkThreshold = 4096

type checkKey struct {
	objectType domain.ObjectType
	hostName   string
	svcDesc    string
}

// checkQueue holds the checks waiting for their due time, per realm, and those leased to
// Pollers. It is guarded by Daemon.mu.
type checkQueue struct {
	heaps        map[string]*checkHeap
	queuedKeys   map[checkKey]*scheduledItem
	inflight     map[string]*inflightLease
	inflightPeak int
	inflightHeap leaseHeap
}

func newCheckQueue() checkQueue {
	return checkQueue{
		heaps:      make(map[string]*checkHeap),
		queuedKeys: make(map[checkKey]*scheduledItem),
		inflight:   make(map[string]*inflightLease),
	}
}

type scheduledItem struct {
	key        checkKey
	objectType domain.ObjectType
	hostName   string
	svcDesc    string
	realm      string
	realmKey   string
	tag        string
	dueAt      time.Time
	forced     bool
	index      int
}

func normalizeRealmKey(realm string) string {
	r := strings.ToLower(strings.TrimSpace(realm))
	if r == "" {
		return "all"
	}
	return r
}

func makeCheckKey(obj domain.ObjectType, hostName, svcDesc string) checkKey {
	return checkKey{objectType: obj, hostName: hostName, svcDesc: svcDesc}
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
	leasedAt   time.Time
	deadline   time.Time
	poller     string
	activeMods []string
	heapIdx    int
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
		if h != nil {
			h.shrink()
		}
	}
	if n := len(q.inflight); n > q.inflightPeak {
		q.inflightPeak = n
	}
	if len(q.inflight) == 0 && q.inflightPeak > shrinkThreshold {
		q.inflight = make(map[string]*inflightLease)
		q.inflightPeak = 0
	}
}

func (q *checkQueue) checkHeapCountLocked() int {
	total := 0
	for _, h := range q.heaps {
		if h != nil {
			total += h.Len()
		}
	}
	return total
}

func (q *checkQueue) updateItemRealmLocked(existing *scheduledItem, realm string) {
	newRK := normalizeRealmKey(realm)
	existing.realm = realm
	if existing.realmKey == newRK {
		return
	}
	q.detachLocked(existing)
	existing.realmKey = newRK
	q.attachLocked(existing)
}

func (q *checkQueue) attachLocked(it *scheduledItem) {
	h := q.heaps[it.realmKey]
	if h == nil {
		h = &checkHeap{}
		q.heaps[it.realmKey] = h
	}
	heap.Push(h, it)
}

func (q *checkQueue) detachLocked(it *scheduledItem) {
	h := q.heaps[it.realmKey]
	if h == nil || it.index < 0 || it.index >= h.Len() {
		return
	}
	heap.Remove(h, it.index)
	if h.Len() == 0 {
		delete(q.heaps, it.realmKey)
	}
}

func (q *checkQueue) scheduleItemLocked(obj domain.ObjectType, hostName, svcDesc, realm string, due time.Time, forced bool) {
	key := makeCheckKey(obj, hostName, svcDesc)
	newRK := normalizeRealmKey(realm)
	if existing, ok := q.queuedKeys[key]; ok {
		changedDue := forced || due.Before(existing.dueAt)
		if changedDue {
			existing.dueAt = due
			existing.forced = forced || existing.forced
		}
		if existing.realmKey != newRK {
			q.updateItemRealmLocked(existing, realm)
			return
		}
		existing.realm = realm
		if changedDue {
			heap.Fix(q.heaps[newRK], existing.index)
		}
		return
	}
	it := &scheduledItem{
		key:        key,
		objectType: obj,
		hostName:   hostName,
		svcDesc:    svcDesc,
		realm:      realm,
		realmKey:   newRK,
		dueAt:      due,
		forced:     forced,
	}
	q.queuedKeys[key] = it
	q.attachLocked(it)
}

func (q *checkQueue) rescheduleCheckDueLocked(obj domain.ObjectType, hostName, svcDesc, realm string, due time.Time) {
	key := makeCheckKey(obj, hostName, svcDesc)
	existing, ok := q.queuedKeys[key]
	if !ok {
		q.scheduleItemLocked(obj, hostName, svcDesc, realm, due, false)
		return
	}
	existing.dueAt = due
	newRK := normalizeRealmKey(realm)
	if existing.realmKey != newRK {
		q.updateItemRealmLocked(existing, realm)
		return
	}
	existing.realm = realm
	heap.Fix(q.heaps[newRK], existing.index)
}

func (q *checkQueue) removeScheduledItemLocked(key checkKey) {
	if item, ok := q.queuedKeys[key]; ok {
		delete(q.queuedKeys, key)
		q.detachLocked(item)
	}
}

// popNextDueItemForRealmLocked removes the check due the longest that a Poller of realm key
// reqRK may run: its own realm and "all", or every realm when reqRK is "all".
func (q *checkQueue) popNextDueItemForRealmLocked(reqRK string, now time.Time) *scheduledItem {
	var bestRK string
	var bestH *checkHeap
	consider := func(rk string) {
		h := q.heaps[rk]
		if h == nil || h.Len() == 0 {
			return
		}
		top := (*h)[0]
		if top.dueAt.After(now) {
			return
		}
		if bestH == nil || top.dueAt.Before((*bestH)[0].dueAt) ||
			(top.dueAt.Equal((*bestH)[0].dueAt) && rk < bestRK) {
			bestRK = rk
			bestH = h
		}
	}
	if reqRK == "all" {
		for rk := range q.heaps {
			consider(rk)
		}
	} else {
		consider(reqRK)
		consider("all")
	}
	if bestH == nil {
		return nil
	}
	item := heap.Pop(bestH).(*scheduledItem)
	if bestH.Len() == 0 {
		delete(q.heaps, bestRK)
	}
	return item
}

func (q *checkQueue) popNextDueItemForRealmAndTagsLocked(reqRK string, workerTags []string, tagOf func(item *scheduledItem) string, now time.Time) *scheduledItem {
	if len(workerTags) == 0 {
		return q.popNextDueItemForRealmLocked(reqRK, now)
	}
	var bestRK string
	var bestH *checkHeap
	bestIdx := -1
	var bestDue time.Time
	consider := func(rk string) {
		h := q.heaps[rk]
		if h == nil || h.Len() == 0 {
			return
		}
		for i, it := range *h {
			if it.dueAt.After(now) {
				continue
			}
			tag := it.tag
			if tagOf != nil {
				tag = tagOf(it)
			}
			if !matchesTag(tag, workerTags) {
				continue
			}
			if bestIdx < 0 || it.dueAt.Before(bestDue) || (it.dueAt.Equal(bestDue) && rk < bestRK) {
				bestRK = rk
				bestH = h
				bestIdx = i
				bestDue = it.dueAt
			}
		}
	}
	if reqRK == "all" {
		for rk := range q.heaps {
			consider(rk)
		}
	} else {
		consider(reqRK)
		consider("all")
	}
	if bestH == nil || bestIdx < 0 {
		return nil
	}
	item := heap.Remove(bestH, bestIdx).(*scheduledItem)
	if bestH.Len() == 0 {
		delete(q.heaps, bestRK)
	}
	return item
}

// nextDueTimeLocked returns the earliest dueAt across heaps matching reqRK, if any.
func (q *checkQueue) nextDueTimeLocked(reqRK string) (time.Time, bool) {
	var best time.Time
	found := false
	consider := func(rk string) {
		h := q.heaps[rk]
		if h == nil || h.Len() == 0 {
			return
		}
		t := (*h)[0].dueAt
		if !found || t.Before(best) {
			best = t
			found = true
		}
	}
	if reqRK == "all" {
		for rk := range q.heaps {
			consider(rk)
		}
	} else {
		consider(reqRK)
		consider("all")
	}
	return best, found
}

// requeueExpiredCheckLeasesLocked puts back the checks whose Poller did not answer in time.
func (q *checkQueue) requeueExpiredCheckLeasesLocked(now time.Time) {
	for q.inflightHeap.Len() > 0 && !q.inflightHeap[0].deadline.After(now) {
		lease := heap.Pop(&q.inflightHeap).(*inflightLease)
		delete(q.inflight, lease.req.ID)
		q.scheduleItemLocked(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc, lease.req.Realm, now, false)
	}
}
