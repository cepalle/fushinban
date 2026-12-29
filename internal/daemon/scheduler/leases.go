// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

type scheduledItem struct {
	key        string
	objectType domain.ObjectType
	hostName   string
	svcDesc    string
	realm      string
	realmKey   string
	dueAt      time.Time
	forced     bool
	index      int
}

type realmActionQueue struct {
	buf   []queuedAction
	head  int
	count int
}

func normalizeRealmKey(realm string) string {
	r := strings.ToLower(strings.TrimSpace(realm))
	if r == "" {
		return "all"
	}
	return r
}

func checkItemKey(obj domain.ObjectType, hostName, svcDesc string) string {
	return string(obj) + ":" + hostName + "\x00" + svcDesc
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
	it.index = -1
	*h = old[:n-1]
	return it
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
	l.heapIdx = -1
	*h = old[:n-1]
	return l
}

type queuedAction struct {
	req            domain.NotificationRequest
	idempotencyKey string
	attempts       int
	maxAttempts    int
	notBefore      time.Time
}

type inflightAction struct {
	item        queuedAction
	leasedAt    time.Time
	deadline    time.Time
	reactionner string
	heapIdx     int
}

type actionLeaseHeap []*inflightAction

func (h actionLeaseHeap) Len() int           { return len(h) }
func (h actionLeaseHeap) Less(i, j int) bool { return h[i].deadline.Before(h[j].deadline) }
func (h actionLeaseHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].heapIdx = i
	h[j].heapIdx = j
}
func (h *actionLeaseHeap) Push(x any) {
	a := x.(*inflightAction)
	a.heapIdx = len(*h)
	*h = append(*h, a)
}
func (h *actionLeaseHeap) Pop() any {
	old := *h
	n := len(old)
	a := old[n-1]
	a.heapIdx = -1
	*h = old[:n-1]
	return a
}

type outboxOpKind int

const (
	outboxEnqueue outboxOpKind = iota
	outboxDelivered
	outboxRetry
)

type outboxOp struct {
	kind        outboxOpKind
	entry       OutboxEntry
	id          string
	lastErr     string
	nextAttempt time.Time
	deadLetter  bool
}

func (d *Daemon) nextReqID(prefix string) string {
	return prefix + strconv.FormatUint(d.reqSeq.Add(1), 10)
}

func computeLeaseDeadline(now time.Time, timeout time.Duration) time.Time {
	ttl := timeout + 10*time.Second
	if ttl < defaultLeaseTimeout {
		ttl = defaultLeaseTimeout
	}
	return now.Add(ttl)
}

func (d *Daemon) enqueueActionWithOutboxLocked(req domain.NotificationRequest, idemKey string, now time.Time, outboxOps *[]outboxOp) {
	maxTries := d.opts.MaxNotificationAttempts
	if maxTries <= 0 {
		maxTries = defaultMaxNotificationTries
	}
	qa := queuedAction{
		req:            req,
		idempotencyKey: idemKey,
		attempts:       0,
		maxAttempts:    maxTries,
	}
	if !d.pushActionLocked(qa) {
		return
	}
	if d.opts.Outbox != nil && outboxOps != nil {
		*outboxOps = append(*outboxOps, outboxOp{
			kind: outboxEnqueue,
			entry: OutboxEntry{
				ID:             req.ID,
				IdempotencyKey: idemKey,
				SchedulerName:  d.opts.Name,
				Request:        req,
				Attempts:       0,
				MaxAttempts:    maxTries,
				NextAttemptAt:  now,
				Status:         "pending",
				CreatedAt:      now,
				UpdatedAt:      now,
			},
		})
	}
}

func (d *Daemon) pushActionLocked(act queuedAction) bool {
	maxCap := d.opts.MaxActionQueue
	if maxCap <= 0 {
		maxCap = defaultMaxActionQueue
	}
	if d.actionCount >= maxCap {
		d.statDroppedActions.Add(1)
		d.statErrors.Add(1)
		d.logger.Warn("action queue at capacity; shedding notification",
			"capacity", maxCap,
			"host", act.req.HostName,
			"service", act.req.ServiceDesc,
			"contact", act.req.ContactName,
			"type", act.req.NotificationType,
		)
		return false
	}
	if d.actionQueues == nil {
		d.actionQueues = make(map[string]*realmActionQueue)
	}
	rk := normalizeRealmKey(act.req.Realm)
	q := d.actionQueues[rk]
	if q == nil {
		initial := 64
		if maxCap < initial {
			initial = maxCap
		}
		q = &realmActionQueue{buf: make([]queuedAction, initial)}
		d.actionQueues[rk] = q
	}
	if q.count == len(q.buf) {
		newCap := len(q.buf) * 2
		if newCap > maxCap {
			newCap = maxCap
		}
		newBuf := make([]queuedAction, newCap)
		n1 := copy(newBuf, q.buf[q.head:])
		copy(newBuf[n1:], q.buf[:q.head])
		q.buf = newBuf
		q.head = 0
	}
	tail := (q.head + q.count) % len(q.buf)
	q.buf[tail] = act
	q.count++
	d.actionCount++
	return true
}

func (d *Daemon) popFromSingleActionQueueLocked(rk string, max int, now time.Time, out *[]queuedAction) {
	q := d.actionQueues[rk]
	if q == nil || q.count == 0 || len(*out) >= max {
		return
	}
	capBuf := len(q.buf)
	initCount := q.count
	for range initCount {
		if len(*out) >= max || q.count == 0 {
			break
		}
		item := q.buf[q.head]
		q.buf[q.head] = queuedAction{}
		q.head = (q.head + 1) % capBuf
		q.count--
		if item.notBefore.IsZero() || !now.Before(item.notBefore) {
			*out = append(*out, item)
			d.actionCount--
		} else {
			tail := (q.head + q.count) % capBuf
			q.buf[tail] = item
			q.count++
		}
	}
	if q.count == 0 {
		delete(d.actionQueues, rk)
	}
}

func (d *Daemon) popActionsForRealmLocked(realm string, max int, now time.Time) []queuedAction {
	if d.actionCount == 0 || max <= 0 {
		return nil
	}
	reqRK := normalizeRealmKey(realm)
	out := make([]queuedAction, 0, min(max, d.actionCount))

	if reqRK != "all" {
		d.popFromSingleActionQueueLocked(reqRK, max, now, &out)
		if len(out) < max {
			d.popFromSingleActionQueueLocked("all", max, now, &out)
		}
		return out
	}

	if len(d.actionQueues) == 1 {
		for rk := range d.actionQueues {
			d.popFromSingleActionQueueLocked(rk, max, now, &out)
		}
		return out
	}

	keys := make([]string, 0, len(d.actionQueues))
	for rk, q := range d.actionQueues {
		if q != nil && q.count > 0 {
			keys = append(keys, rk)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return nil
	}
	start := d.actionRRIdx % len(keys)
	d.actionRRIdx = (d.actionRRIdx + 1) % len(keys)
	for i := range len(keys) {
		if len(out) >= max {
			break
		}
		d.popFromSingleActionQueueLocked(keys[(start+i)%len(keys)], max, now, &out)
	}
	return out
}

func (d *Daemon) checkHeapCountLocked() int {
	total := 0
	for _, h := range d.heaps {
		if h != nil {
			total += h.Len()
		}
	}
	return total
}

func (d *Daemon) updateItemRealmLocked(existing *scheduledItem, realm string) {
	newRK := normalizeRealmKey(realm)
	existing.realm = realm
	if existing.realmKey == newRK {
		return
	}
	if oldH := d.heaps[existing.realmKey]; oldH != nil && existing.index >= 0 && existing.index < oldH.Len() {
		heap.Remove(oldH, existing.index)
		if oldH.Len() == 0 {
			delete(d.heaps, existing.realmKey)
		}
	}
	existing.realmKey = newRK
	newH := d.heaps[newRK]
	if newH == nil {
		newH = &checkHeap{}
		d.heaps[newRK] = newH
	}
	heap.Push(newH, existing)
}

func (d *Daemon) scheduleItemLocked(obj domain.ObjectType, hostName, svcDesc, realm string, due time.Time, forced bool) {
	if d.heaps == nil {
		d.heaps = make(map[string]*checkHeap)
	}
	key := checkItemKey(obj, hostName, svcDesc)
	newRK := normalizeRealmKey(realm)
	if existing, ok := d.queuedKeys[key]; ok {
		changedDue := forced || due.Before(existing.dueAt)
		if changedDue {
			existing.dueAt = due
			existing.forced = forced || existing.forced
		}
		if existing.realmKey != newRK {
			d.updateItemRealmLocked(existing, realm)
			return
		}
		existing.realm = realm
		if changedDue {
			heap.Fix(d.heaps[newRK], existing.index)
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
	d.queuedKeys[key] = it
	h := d.heaps[newRK]
	if h == nil {
		h = &checkHeap{}
		d.heaps[newRK] = h
	}
	heap.Push(h, it)
}

func (d *Daemon) rescheduleCheckDueLocked(obj domain.ObjectType, hostName, svcDesc, realm string, due time.Time) {
	key := checkItemKey(obj, hostName, svcDesc)
	if existing, ok := d.queuedKeys[key]; ok {
		existing.dueAt = due
		newRK := normalizeRealmKey(realm)
		if existing.realmKey != newRK {
			d.updateItemRealmLocked(existing, realm)
			return
		}
		existing.realm = realm
		heap.Fix(d.heaps[newRK], existing.index)
		return
	}
	d.scheduleItemLocked(obj, hostName, svcDesc, realm, due, false)
}

func (d *Daemon) popNextDueItemForRealmLocked(reqRK string, now time.Time) *scheduledItem {
	pick := func(candidates []string) (bestRK string, bestH *checkHeap) {
		for _, rk := range candidates {
			h := d.heaps[rk]
			if h == nil || h.Len() == 0 {
				continue
			}
			top := (*h)[0]
			if top.dueAt.After(now) {
				continue
			}
			if bestH == nil || top.dueAt.Before((*bestH)[0].dueAt) ||
				(top.dueAt.Equal((*bestH)[0].dueAt) && rk < bestRK) {
				bestRK = rk
				bestH = h
			}
		}
		return bestRK, bestH
	}

	var bestRK string
	var bestH *checkHeap
	if reqRK != "all" {
		bestRK, bestH = pick([]string{reqRK, "all"})
	} else {
		for rk, h := range d.heaps {
			if h == nil || h.Len() == 0 {
				continue
			}
			top := (*h)[0]
			if top.dueAt.After(now) {
				continue
			}
			if bestH == nil || top.dueAt.Before((*bestH)[0].dueAt) ||
				(top.dueAt.Equal((*bestH)[0].dueAt) && rk < bestRK) {
				bestRK = rk
				bestH = h
			}
		}
	}
	if bestH == nil {
		return nil
	}
	item := heap.Pop(bestH).(*scheduledItem)
	if bestH.Len() == 0 {
		delete(d.heaps, bestRK)
	}
	return item
}

// LeaseChecks pops up to max due checks across all realms and returns them to a Poller.
func (d *Daemon) LeaseChecks(pollerName string, max int) []domain.CheckRequest {
	return d.LeaseChecksForRealm(pollerName, "", max)
}

// LeaseChecksForRealm pops up to max due checks matching realm and returns them to a Poller.
func (d *Daemon) LeaseChecksForRealm(pollerName, realm string, max int) []domain.CheckRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return nil
	}
	if max <= 0 {
		max = 16
	}
	now := d.clk.Now()
	d.requeueExpiredCheckLeasesLocked(now)

	reqRK := normalizeRealmKey(realm)
	out := make([]domain.CheckRequest, 0, max)

	for len(out) < max {
		item := d.popNextDueItemForRealmLocked(reqRK, now)
		if item == nil {
			break
		}
		delete(d.queuedKeys, item.key)

		req, activeMods, ok := d.buildCheckRequestLocked(item, now)
		if !ok {
			continue
		}
		lease := &inflightLease{
			req:        req,
			leasedAt:   now,
			deadline:   computeLeaseDeadline(now, req.Timeout),
			poller:     pollerName,
			activeMods: activeMods,
			heapIdx:    -1,
		}
		d.inflight[req.ID] = lease
		heap.Push(&d.inflightHeap, lease)
		out = append(out, req)
	}
	d.syncQueueStatsLocked()
	return out
}

func (d *Daemon) buildCheckRequestLocked(item *scheduledItem, now time.Time) (domain.CheckRequest, []string, bool) {
	if item.objectType == domain.ObjectHost {
		cfg, ok := d.hostCfg[item.hostName]
		st, okS := d.hosts[item.hostName]
		if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
			return domain.CheckRequest{}, nil, false
		}
		if !item.forced {
			evalCtx := d.buildFSMEvalContextLocked(now, nil, nil)
			if evalCtx.IsExecutionSuppressed(domain.ObjectHost, cfg.Name, "", now) {
				interval := cfg.CheckInterval
				if interval <= 0 {
					interval = time.Minute
				}
				next := now.Add(interval)
				st.NextCheck = &next
				d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
				return domain.CheckRequest{}, nil, false
			}
			if d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
				next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
				if found {
					d.scheduleItemLocked(domain.ObjectHost, cfg.Name, "", cfg.Realm, next, false)
				}
				return domain.CheckRequest{}, nil, false
			}
		}

		cmdSpec := cfg.CheckCommand
		var activeMods []string
		if overridden, modName := d.applyCheckModulationsLocked(cfg.CheckModulations, now); modName != "" {
			cmdSpec = overridden
			activeMods = appendUniqueString(activeMods, modName)
		}
		hostCopy := cfg
		if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
			hostCopy.CustomVars = mergedVars
			activeMods = mergeUniqueStrings(activeMods, modNames)
		}
		if len(activeMods) > 0 {
			d.checkActiveMods[item.key] = activeMods
		} else {
			delete(d.checkActiveMods, item.key)
		}

		cmdLine, cmdArgs, okCmd := d.resolveCommandLocked(cmdSpec, &hostCopy, st, nil, nil, "", "", "", "", now)
		if !okCmd {
			return domain.CheckRequest{}, nil, false
		}
		return domain.CheckRequest{
			ID:          d.nextReqID("chk-"),
			ObjectType:  domain.ObjectHost,
			HostName:    cfg.Name,
			CommandLine: cmdLine,
			CommandArgs: cmdArgs,
			Timeout:     cfg.CheckTimeout,
			ScheduledAt: item.dueAt,
			Realm:       cfg.Realm,
			Scheduler:   d.opts.Name,
		}, activeMods, true
	}

	sKey := domain.ServiceKey{HostName: item.hostName, Description: item.svcDesc}
	cfg, ok := d.svcCfg[sKey]
	st, okS := d.svcs[sKey]
	if !ok || !okS || (!item.forced && !st.ActiveChecksEnabled) {
		return domain.CheckRequest{}, nil, false
	}
	if !item.forced {
		evalCtx := d.buildFSMEvalContextLocked(now, nil, nil)
		if evalCtx.IsExecutionSuppressed(domain.ObjectService, cfg.HostName, cfg.Description, now) {
			interval := cfg.CheckInterval
			if interval <= 0 {
				interval = time.Minute
			}
			next := now.Add(interval)
			st.NextCheck = &next
			d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
			return domain.CheckRequest{}, nil, false
		}
		if d.periods != nil && !d.periods.IsActive(cfg.CheckPeriod, now) {
			next, found := d.periods.NextValidTime(cfg.CheckPeriod, now.Add(time.Minute))
			if found {
				d.scheduleItemLocked(domain.ObjectService, cfg.HostName, cfg.Description, cfg.Realm, next, false)
			}
			return domain.CheckRequest{}, nil, false
		}
	}

	cmdSpec := cfg.CheckCommand
	var activeMods []string
	if overridden, modName := d.applyCheckModulationsLocked(cfg.CheckModulations, now); modName != "" {
		cmdSpec = overridden
		activeMods = appendUniqueString(activeMods, modName)
	}

	hCfgCopy := d.hostCfg[cfg.HostName]
	if mergedHostVars, modNames := d.applyMacroModulationsLocked(hCfgCopy.CustomVars, hCfgCopy.MacroModulations, now); len(modNames) > 0 {
		hCfgCopy.CustomVars = mergedHostVars
	}
	svcCopy := cfg
	if mergedVars, modNames := d.applyMacroModulationsLocked(cfg.CustomVars, cfg.MacroModulations, now); len(modNames) > 0 {
		svcCopy.CustomVars = mergedVars
		activeMods = mergeUniqueStrings(activeMods, modNames)
	}
	if len(activeMods) > 0 {
		d.checkActiveMods[item.key] = activeMods
	} else {
		delete(d.checkActiveMods, item.key)
	}

	hSt := d.hosts[cfg.HostName]
	cmdLine, cmdArgs, okCmd := d.resolveCommandLocked(cmdSpec, &hCfgCopy, hSt, &svcCopy, st, "", "", "", "", now)
	if !okCmd {
		return domain.CheckRequest{}, nil, false
	}
	return domain.CheckRequest{
		ID:          d.nextReqID("chk-"),
		ObjectType:  domain.ObjectService,
		HostName:    cfg.HostName,
		ServiceDesc: cfg.Description,
		CommandLine: cmdLine,
		CommandArgs: cmdArgs,
		Timeout:     cfg.CheckTimeout,
		ScheduledAt: item.dueAt,
		Realm:       cfg.Realm,
		Scheduler:   d.opts.Name,
	}, activeMods, true
}

// SubmitResults processes check results from Pollers (or passive checks).
// Active check results must match a live lease in d.inflight; stale or unleased active results
// are rejected and counted without mutating state.
func (d *Daemon) SubmitResults(results []domain.CheckResult) {
	var (
		pending   []pendingBrok
		outboxOps []outboxOp
		outcomes  []pendingOutcome
		commit    brokCommit
	)

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	now := d.clk.Now()
	anyStateChanged := false
	var dirtyBPs map[domain.ServiceKey]struct{}
	var executed int64

	for _, res := range results {
		var checkMods []string
		if !res.Passive {
			if res.RequestID == "" {
				d.statStaleResults.Add(1)
				continue
			}
			lease, ok := d.inflight[res.RequestID]
			if !ok {
				d.statStaleResults.Add(1)
				continue
			}
			delete(d.inflight, res.RequestID)
			if lease.heapIdx >= 0 {
				heap.Remove(&d.inflightHeap, lease.heapIdx)
			}
			checkMods = lease.activeMods
		}
		if res.CheckTime.IsZero() {
			res.CheckTime = now
		}
		if stateChanged := d.applyCheckResultLocked(res, checkMods, now, &pending, &outboxOps, &outcomes); stateChanged {
			anyStateChanged = true
			d.markDirtyBPsLocked(&dirtyBPs, res.ObjectType, res.HostName, res.ServiceDesc)
		}
		executed++
	}
	if len(dirtyBPs) > 0 {
		if d.evaluateDirtyBPRulesLocked(dirtyBPs, now, &pending, &outboxOps, &outcomes) {
			anyStateChanged = true
		}
	}
	d.finalizeCheckPipelineLocked(anyStateChanged, outcomes, now, &pending, &outboxOps)
	if executed > 0 {
		d.statChecksExecuted.Add(executed)
	}
	d.syncQueueStatsLocked()
	d.enqueueOutboxOpsLocked(outboxOps)
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.drainOutboxQueue()
}

// LeaseActions pops up to max pending notification requests across all realms.
func (d *Daemon) LeaseActions(reactionnerName string, max int) []domain.NotificationRequest {
	return d.LeaseActionsForRealm(reactionnerName, "", max)
}

// LeaseActionsForRealm pops up to max pending notification requests matching realm for a Reactionner.
func (d *Daemon) LeaseActionsForRealm(reactionnerName, realm string, max int) []domain.NotificationRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return nil
	}
	if max <= 0 {
		max = 16
	}
	now := d.clk.Now()
	items := d.popActionsForRealmLocked(realm, max, now)
	if len(items) == 0 {
		d.syncQueueStatsLocked()
		return nil
	}

	out := make([]domain.NotificationRequest, len(items))
	for i, qa := range items {
		act := &inflightAction{
			item:        qa,
			leasedAt:    now,
			deadline:    computeLeaseDeadline(now, qa.req.Timeout),
			reactionner: reactionnerName,
			heapIdx:     -1,
		}
		d.inflightAct[qa.req.ID] = act
		heap.Push(&d.inflightActHeap, act)
		out[i] = qa.req
	}
	d.syncQueueStatsLocked()
	return out
}

// SubmitActionResults records delivered notifications as broks using domain.NotificationLogEntry.
func (d *Daemon) SubmitActionResults(results []domain.NotificationResult) {
	var (
		pending   []pendingBrok
		outboxOps []outboxOp
		commit    brokCommit
	)

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		return
	}
	now := d.clk.Now()
	var sent int64

	for _, r := range results {
		if r.RequestID == "" {
			d.statStaleResults.Add(1)
			continue
		}
		matchedAct, ok := d.inflightAct[r.RequestID]
		if !ok {
			d.statStaleResults.Add(1)
			continue
		}
		delete(d.inflightAct, r.RequestID)
		if matchedAct.heapIdx >= 0 {
			heap.Remove(&d.inflightActHeap, matchedAct.heapIdx)
		}
		sent++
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
		pending = append(pending, pendingBrok{typ: domain.BrokNotification, ts: now, payload: entry})

		if r.Success {
			if d.opts.Outbox != nil {
				outboxOps = append(outboxOps, outboxOp{
					kind: outboxDelivered,
					id:   r.RequestID,
				})
			}
			continue
		}

		maxTries := d.opts.MaxNotificationAttempts
		if maxTries <= 0 {
			maxTries = defaultMaxNotificationTries
		}
		attempts := matchedAct.item.attempts + 1
		if matchedAct.item.maxAttempts > 0 {
			maxTries = matchedAct.item.maxAttempts
		}
		deadLetter := attempts >= maxTries
		var nextAttempt time.Time
		if deadLetter {
			d.statDeadLetterActions.Add(1)
			d.statErrors.Add(1)
			nextAttempt = now
		} else {
			backoff := min(time.Duration(1<<min(attempts, 6))*time.Second, 60*time.Second)
			nextAttempt = now.Add(backoff)
			retryItem := matchedAct.item
			retryItem.attempts = attempts
			retryItem.maxAttempts = maxTries
			retryItem.notBefore = nextAttempt
			d.pushActionLocked(retryItem)
		}
		if d.opts.Outbox != nil {
			errMsg := r.Error
			if errMsg == "" {
				errMsg = r.Output
			}
			outboxOps = append(outboxOps, outboxOp{
				kind:        outboxRetry,
				id:          r.RequestID,
				lastErr:     errMsg,
				nextAttempt: nextAttempt,
				deadLetter:  deadLetter,
			})
		}
	}
	if sent > 0 {
		d.statActionsSent.Add(sent)
	}
	d.syncQueueStatsLocked()
	d.enqueueOutboxOpsLocked(outboxOps)
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.drainOutboxQueue()
}

// requeueExpiredCheckLeasesLocked expires timed-out check leases using the per-lease deadline min-heap.
func (d *Daemon) requeueExpiredCheckLeasesLocked(now time.Time) {
	for d.inflightHeap.Len() > 0 && !d.inflightHeap[0].deadline.After(now) {
		lease := heap.Pop(&d.inflightHeap).(*inflightLease)
		delete(d.inflight, lease.req.ID)
		d.scheduleItemLocked(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc, lease.req.Realm, now, false)
	}
}

// requeueExpiredActionLeasesLocked expires timed-out action leases. Expired notifications retry
// up to MaxAttempts (default 5) before dead-lettering.
func (d *Daemon) requeueExpiredActionLeasesLocked(now time.Time, pending *[]pendingBrok) []outboxOp {
	var outboxOps []outboxOp

	for d.inflightActHeap.Len() > 0 && !d.inflightActHeap[0].deadline.After(now) {
		act := heap.Pop(&d.inflightActHeap).(*inflightAction)
		delete(d.inflightAct, act.item.req.ID)

		act.item.attempts++
		maxTries := act.item.maxAttempts
		if maxTries <= 0 {
			maxTries = d.opts.MaxNotificationAttempts
		}
		if act.item.attempts >= maxTries {
			d.statDeadLetterActions.Add(1)
			d.statErrors.Add(1)
			d.logger.Error("notification dead-lettered after max lease attempts",
				"request_id", act.item.req.ID,
				"idempotency_key", act.item.idempotencyKey,
				"host", act.item.req.HostName,
				"service", act.item.req.ServiceDesc,
				"contact", act.item.req.ContactName,
				"attempts", act.item.attempts,
			)
			if pending != nil {
				*pending = append(*pending, pendingBrok{
					typ: domain.BrokNotification,
					ts:  now,
					payload: domain.NotificationLogEntry{
						ObjectType:       act.item.req.ObjectType,
						HostName:         act.item.req.HostName,
						ServiceDesc:      act.item.req.ServiceDesc,
						NotificationType: act.item.req.NotificationType,
						State:            act.item.req.State,
						ContactName:      act.item.req.ContactName,
						CommandName:      act.item.req.CommandName,
						Output:           "dead-lettered after max lease attempts",
						Success:          false,
						OccurredAt:       now,
					},
				})
			}
			if d.opts.Outbox != nil {
				outboxOps = append(outboxOps, outboxOp{
					kind:        outboxRetry,
					id:          act.item.req.ID,
					lastErr:     "lease expired (max attempts reached)",
					nextAttempt: now,
					deadLetter:  true,
				})
			}
			continue
		}

		d.pushActionLocked(act.item)
		if d.opts.Outbox != nil {
			outboxOps = append(outboxOps, outboxOp{
				kind:        outboxRetry,
				id:          act.item.req.ID,
				lastErr:     "lease expired",
				nextAttempt: now,
				deadLetter:  false,
			})
		}
	}

	return outboxOps
}

func (d *Daemon) enqueueOutboxOpsLocked(ops []outboxOp) {
	if d.opts.Outbox == nil || len(ops) == 0 {
		return
	}
	d.outboxMu.Lock()
	d.outboxQueue = append(d.outboxQueue, ops...)
	d.outboxMu.Unlock()
}

func (d *Daemon) clearOutboxQueue() {
	d.outboxMu.Lock()
	d.outboxQueue = nil
	d.outboxMu.Unlock()
}

func (d *Daemon) drainOutboxQueue() {
	if d.opts.Outbox == nil {
		return
	}
	d.outboxDrainMu.Lock()
	defer d.outboxDrainMu.Unlock()
	for {
		d.outboxMu.Lock()
		if len(d.outboxQueue) == 0 {
			d.outboxMu.Unlock()
			return
		}
		ops := d.outboxQueue
		d.outboxQueue = nil
		d.outboxMu.Unlock()

		for _, op := range ops {
			if !d.activeAtomic.Load() {
				d.clearOutboxQueue()
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), defaultOutboxOpTimeout)
			switch op.kind {
			case outboxEnqueue:
				if err := d.opts.Outbox.EnqueueOutbox(ctx, op.entry); err != nil {
					d.logger.Warn("outbox enqueue failed", "id", op.entry.ID, "err", err)
				}
			case outboxDelivered:
				if err := d.opts.Outbox.MarkOutboxDelivered(ctx, op.id); err != nil {
					d.logger.Warn("outbox mark delivered failed", "id", op.id, "err", err)
				}
			case outboxRetry:
				if err := d.opts.Outbox.MarkOutboxRetry(ctx, op.id, op.lastErr, op.nextAttempt, op.deadLetter); err != nil {
					d.logger.Warn("outbox mark retry failed", "id", op.id, "dead_letter", op.deadLetter, "err", err)
				}
			}
			cancel()
		}
	}
}
