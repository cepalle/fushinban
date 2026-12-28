// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"container/heap"
	"context"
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
	dueAt      time.Time
	forced     bool
	index      int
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

func realmMatches(requestedRealm, itemRealm string) bool {
	req := strings.TrimSpace(requestedRealm)
	if req == "" || strings.EqualFold(req, "All") {
		return true
	}
	ir := strings.TrimSpace(itemRealm)
	if ir == "" || strings.EqualFold(ir, "All") {
		return true
	}
	return strings.EqualFold(req, ir)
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
	if len(d.actionBuf) == 0 {
		initial := 64
		if maxCap < initial {
			initial = maxCap
		}
		d.actionBuf = make([]queuedAction, initial)
	}
	if d.actionCount == len(d.actionBuf) {
		newCap := len(d.actionBuf) * 2
		if newCap > maxCap {
			newCap = maxCap
		}
		newBuf := make([]queuedAction, newCap)
		n1 := copy(newBuf, d.actionBuf[d.actionHead:])
		copy(newBuf[n1:], d.actionBuf[:d.actionHead])
		d.actionBuf = newBuf
		d.actionHead = 0
	}
	tail := (d.actionHead + d.actionCount) % len(d.actionBuf)
	d.actionBuf[tail] = act
	d.actionCount++
	return true
}

func (d *Daemon) popActionsForRealmLocked(realm string, max int, now time.Time) []queuedAction {
	if d.actionCount == 0 || max <= 0 {
		return nil
	}
	capBuf := len(d.actionBuf)
	matchAnyRealm := strings.TrimSpace(realm) == "" || strings.EqualFold(strings.TrimSpace(realm), "All")

	out := make([]queuedAction, 0, min(max, d.actionCount))
	kept := make([]queuedAction, 0, d.actionCount)
	for i := range d.actionCount {
		idx := (d.actionHead + i) % capBuf
		item := d.actionBuf[idx]
		d.actionBuf[idx] = queuedAction{}
		ready := item.notBefore.IsZero() || !now.Before(item.notBefore)
		if len(out) < max && ready && (matchAnyRealm || realmMatches(realm, item.req.Realm)) {
			out = append(out, item)
		} else {
			kept = append(kept, item)
		}
	}
	copy(d.actionBuf, kept)
	d.actionHead = 0
	d.actionCount = len(kept)
	return out
}

func (d *Daemon) scheduleItemLocked(obj domain.ObjectType, hostName, svcDesc, realm string, due time.Time, forced bool) {
	key := string(obj) + ":" + hostName + "\x00" + svcDesc
	if existing, ok := d.queuedKeys[key]; ok {
		existing.realm = realm
		if forced || due.Before(existing.dueAt) {
			existing.dueAt = due
			existing.forced = forced || existing.forced
			heap.Fix(&d.heap, existing.index)
		}
		return
	}
	it := &scheduledItem{
		key:        key,
		objectType: obj,
		hostName:   hostName,
		svcDesc:    svcDesc,
		realm:      realm,
		dueAt:      due,
		forced:     forced,
	}
	d.queuedKeys[key] = it
	heap.Push(&d.heap, it)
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

	out := make([]domain.CheckRequest, 0, min(max, d.heap.Len()))
	var skipped []*scheduledItem
	const maxRealmScan = 4096
	scanned := 0

	for len(out) < max && d.heap.Len() > 0 && scanned < maxRealmScan {
		top := d.heap[0]
		if top.dueAt.After(now) {
			break
		}
		item := heap.Pop(&d.heap).(*scheduledItem)
		scanned++

		if !realmMatches(realm, item.realm) {
			skipped = append(skipped, item)
			continue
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
	for _, it := range skipped {
		heap.Push(&d.heap, it)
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
		deferred  []deferredNotification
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
		if stateChanged := d.applyCheckResultLocked(res, checkMods, now, &pending, &outboxOps, &deferred); stateChanged {
			anyStateChanged = true
			d.markDirtyBPsLocked(&dirtyBPs, res.ObjectType, res.HostName, res.ServiceDesc)
		}
		executed++
	}
	if len(dirtyBPs) > 0 {
		d.evaluateDirtyBPRulesLocked(dirtyBPs, now, &pending, &outboxOps, &deferred)
	}
	if anyStateChanged {
		d.recomputeImpactGraphLocked(now, &pending)
	}
	d.flushDeferredNotificationsLocked(deferred, now, &outboxOps)
	if executed > 0 {
		d.statChecksExecuted.Add(executed)
	}
	d.syncQueueStatsLocked()
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.runOutboxOps(outboxOps)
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
		var matchedAct *inflightAction
		if act, ok := d.inflightAct[r.RequestID]; ok {
			matchedAct = act
			delete(d.inflightAct, r.RequestID)
			if act.heapIdx >= 0 {
				heap.Remove(&d.inflightActHeap, act.heapIdx)
			}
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
			if d.opts.Outbox != nil && r.RequestID != "" {
				outboxOps = append(outboxOps, outboxOp{
					kind: outboxDelivered,
					id:   r.RequestID,
				})
			}
			continue
		}

		attempts := 1
		maxTries := d.opts.MaxNotificationAttempts
		if maxTries <= 0 {
			maxTries = defaultMaxNotificationTries
		}
		if matchedAct != nil {
			attempts = matchedAct.item.attempts + 1
			if matchedAct.item.maxAttempts > 0 {
				maxTries = matchedAct.item.maxAttempts
			}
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
			if matchedAct != nil {
				retryItem := matchedAct.item
				retryItem.attempts = attempts
				retryItem.maxAttempts = maxTries
				retryItem.notBefore = nextAttempt
				d.pushActionLocked(retryItem)
			}
		}
		if d.opts.Outbox != nil && r.RequestID != "" {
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
	commit = d.beginBrokCommitLocked(pending)
	d.mu.Unlock()

	d.finishBrokCommit(commit)
	d.runOutboxOps(outboxOps)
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

func (d *Daemon) runOutboxOps(ops []outboxOp) {
	if d.opts.Outbox == nil || len(ops) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultOutboxOpTimeout)
	defer cancel()
	for _, op := range ops {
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
	}
}
