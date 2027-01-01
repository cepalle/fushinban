// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

// Concurrency & state ownership for per-scheduler ingestion:
//
//   - schedLocks[name] (outer lock) serializes all ingestion cycles and poller
//     lease teardown for scheduler name, including the steady-state
//     runSchedulerPoller loop, its deferred releaseSchedulerLease, and any
//     overlapping DrainForShutdown / pollBroks flush.
//   - d.mu (inner lock, brief critical sections, never held across RPC or DB I/O)
//     protects d.schedState (cohesive per-scheduler schedIngestState) and
//     d.schedLocks.
//   - Strict lock order: schedLocks[name] -> d.mu. Never acquire a scheduler lock
//     while holding d.mu.
//   - runSchedulerPoller caches its *sync.Mutex once at entry because
//     pruneSchedulerLock runs only in runSchedulerPoller's own defer (after
//     releaseSchedulerLease releases schedLock), and reconcile waits for the
//     previous poller's done channel before starting a replacement.
//   - Each drainSchedulerBroksLocked cycle snapshots d.schedState[name] once on
//     entry under d.mu.RLock, carries that local schedIngestState across all rounds
//     of the cycle, and commits cursor/epoch/retry progress back to d.schedState
//     only at transaction boundaries (preserving live heldLease so only
//     acquireOrRenewIngestLease ever sets lease ownership). handleStaleEpoch
//     merges authoritative DB cursors directly against live d.schedState under
//     d.mu.Lock so concurrent clears can never be clobbered.

func (d *Daemon) brokLongPollWait() time.Duration {
	wait := satellite.LongPollWait(d.opts.PollInterval)
	if maxWait := finalDrainTimeout / 2; wait > maxWait {
		return maxWait
	}
	return wait
}

func (d *Daemon) runSchedulerPoller(ctx context.Context, s rpc.PeerEndpoint, stopCh <-chan struct{}) {
	schedLock := d.schedulerLock(s.Name)
	defer func() {
		d.releaseSchedulerLease(context.WithoutCancel(ctx), s.Name, schedLock)
		d.pruneSchedulerLock(s.Name, schedLock)
		d.ingest.forget(s.Name)
	}()

	backoff := satellite.NewAdaptivePollBackoff(d.opts.PollInterval, 0)
	timer := time.NewTimer(backoff.Current())
	defer timer.Stop()
	var sess *ingestSession

	for {
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			drainCtx, cancel := context.WithTimeout(ctx, finalDrainTimeout)
			d.drainSchedulerBroksLocked(drainCtx, s, schedLock, sess, 0)
			cancel()
			return
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			drainCtx, cancel := context.WithTimeout(ctx, finalDrainTimeout)
			d.drainSchedulerBroksLocked(drainCtx, s, schedLock, sess, 0)
			cancel()
			return
		case <-timer.C:
			var gotWork bool
			sess, gotWork = d.drainSchedulerBroksLocked(ctx, s, schedLock, sess, d.brokLongPollWait())
			if gotWork {
				backoff.Reset()
			} else {
				backoff.RecordIdle()
			}
			timer.Reset(backoff.Current())
		}
	}
}

func (d *Daemon) signalSchedulersChanged() {
	select {
	case d.schedCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) ingestHolder() string {
	if h := strings.TrimSpace(d.opts.Name); h != "" {
		return h + ":" + d.instanceID
	}
	return d.instanceID
}

func (d *Daemon) schedulerLock(name string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.schedLocks[name]
	if !ok {
		m = &sync.Mutex{}
		d.schedLocks[name] = m
	}
	return m
}

func (d *Daemon) loadSchedulerState(name string) schedIngestState {
	d.mu.RLock()
	st := d.schedState[name]
	d.mu.RUnlock()
	return st
}

func (d *Daemon) commitSchedulerProgress(name string, st schedIngestState) {
	d.mu.Lock()
	st.heldLease = d.schedState[name].heldLease
	d.schedState[name] = st
	d.mu.Unlock()
}

func (d *Daemon) clearSchedulerState(name string) {
	d.mu.Lock()
	delete(d.schedState, name)
	d.mu.Unlock()
}

func (d *Daemon) releaseSchedulerLease(ctx context.Context, schedName string, schedLock *sync.Mutex) {
	if d.store == nil {
		return
	}
	schedLock.Lock()
	defer schedLock.Unlock()

	d.mu.Lock()
	leaseKey := d.schedState[schedName].heldLease
	delete(d.schedState, schedName)
	d.mu.Unlock()
	if leaseKey == "" {
		return
	}
	relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseTimeout)
	defer cancel()
	if err := d.store.ReleaseLease(relCtx, leaseKey, d.ingestHolder()); err != nil {
		d.logger.Warn("failed to release broker ingest lease", "scheduler", schedName, "key", leaseKey, "err", err)
	}
}

func (d *Daemon) releaseAllHeldLeases(ctx context.Context) {
	if d.store == nil {
		return
	}
	d.mu.Lock()
	if len(d.schedState) == 0 {
		d.mu.Unlock()
		return
	}
	var keys map[string]string
	for schedName, st := range d.schedState {
		if st.heldLease == "" {
			continue
		}
		if keys == nil {
			keys = make(map[string]string, len(d.schedState))
		}
		keys[schedName] = st.heldLease
		delete(d.schedState, schedName)
	}
	d.mu.Unlock()
	if len(keys) == 0 {
		return
	}

	holder := d.ingestHolder()
	relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseTimeout)
	defer cancel()
	for schedName, key := range keys {
		if err := d.store.ReleaseLease(relCtx, key, holder); err != nil {
			d.logger.Warn("failed to release broker ingest lease on shutdown", "scheduler", schedName, "key", key, "err", err)
		}
	}
}

func (d *Daemon) pollBroks(ctx context.Context) {
	if d.isStandby() {
		return
	}
	d.mu.RLock()
	scheds := filterSchedulersByRealm(d.opts.Realm, d.opts.RealmFilterEnabled, d.schedulers)
	d.mu.RUnlock()
	if len(scheds) == 0 {
		return
	}

	var g errgroup.Group
	g.SetLimit(16)
	for _, s := range scheds {
		if !s.Active {
			continue
		}
		sched := s
		g.Go(func() error {
			d.drainSchedulerBroks(ctx, sched)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		d.logger.Warn("poll broks wait error", "err", err)
	}
}

type ingestSession struct {
	sched          rpc.PeerEndpoint
	leaseKey       string
	holder         string
	ingestLeaseKey string
	leaseEpoch     int64
	lastLeaseRenew time.Time
}

func (d *Daemon) newIngestSession(s rpc.PeerEndpoint) *ingestSession {
	return &ingestSession{
		sched:    s,
		leaseKey: "broker:ingest:" + s.Name,
		holder:   d.ingestHolder(),
	}
}

func (d *Daemon) acquireOrRenewIngestLease(ctx context.Context, sess *ingestSession, state *schedIngestState) bool {
	lease, held, err := d.store.AcquireOrRenewLease(ctx, sess.leaseKey, sess.holder, d.opts.IngestLeaseTTL)
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.warnIngest(sess.sched.Name, "broker ingest lease acquire/renew failed", "key", sess.leaseKey, "err", err)
		}
		*state = schedIngestState{}
		d.clearSchedulerState(sess.sched.Name)
		return false
	}
	if !held || lease.Epoch <= 0 {
		*state = schedIngestState{}
		d.clearSchedulerState(sess.sched.Name)
		d.ingest.forget(sess.sched.Name) // another Broker reads it
		return false
	}
	sess.ingestLeaseKey = sess.leaseKey
	sess.leaseEpoch = lease.Epoch
	sess.lastLeaseRenew = d.clk.Now()
	if state.heldLease != sess.leaseKey {
		state.heldLease = sess.leaseKey
		d.mu.Lock()
		cur := d.schedState[sess.sched.Name]
		cur.heldLease = sess.leaseKey
		d.schedState[sess.sched.Name] = cur
		d.mu.Unlock()
	}
	return true
}

func (d *Daemon) ensureBrokCursorLoaded(ctx context.Context, sess *ingestSession, state *schedIngestState) bool {
	if state.cursorLoaded {
		return true
	}
	cur, err := d.store.GetBrokCursor(ctx, sess.sched.Name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.warnIngest(sess.sched.Name, "load durable brok cursor failed", "err", err)
		}
		return false
	}
	*state = applyLoadedBrokCursor(*state, cur)
	d.commitSchedulerProgress(sess.sched.Name, *state)
	return true
}

type cursorPersistOutcome int

const (
	cursorPersistOK cursorPersistOutcome = iota
	cursorPersistLeaseLost
	cursorPersistStaleEpoch
	cursorPersistError
)

func (d *Daemon) persistBrokCursor(ctx context.Context, sess *ingestSession, nextEpoch int64, nextSeq uint64, errMsg string) cursorPersistOutcome {
	cerr := d.store.ApplyBroksBatchFenced(ctx, sess.sched.Name, nextEpoch, sess.ingestLeaseKey, sess.leaseEpoch, nil, int64(nextSeq))
	if cerr == nil {
		return cursorPersistOK
	}
	if errors.Is(cerr, store.ErrLeaseNotHeld) {
		d.logger.Warn("broker ingest lease lost during cursor update; stepping down", "scheduler", sess.sched.Name, "lease_epoch", sess.leaseEpoch)
		d.clearSchedulerState(sess.sched.Name)
		return cursorPersistLeaseLost
	}
	if errors.Is(cerr, store.ErrStaleEpoch) {
		d.handleStaleEpoch(ctx, sess.sched.Name)
		return cursorPersistStaleEpoch
	}
	if ctx.Err() == nil {
		d.errors.Add(1)
		d.warnIngest(sess.sched.Name, errMsg, "seq", nextSeq, "err", cerr)
	}
	return cursorPersistError
}

func (d *Daemon) handleEmptyBrokBatch(ctx context.Context, sess *ingestSession, state schedIngestState, resp rpc.BrokBatchResponse) (schedIngestState, ingestStep) {
	dec := decideEmptyBrokBatch(state, state.lastSeq, resp)
	switch dec.action {
	case emptyBatchForceInitialSync:
		d.logger.Info("detected scheduler epoch advance with empty brok batch; forcing initial sync",
			"scheduler", sess.sched.Name, "cur_epoch", state.schedulerEpoch, "resp_epoch", resp.SchedulerEpoch, "after", state.lastSeq)
		d.commitSchedulerProgress(sess.sched.Name, dec.nextState)
		return dec.nextState, dec.step
	case emptyBatchPersistResetCursor:
		switch d.persistBrokCursor(ctx, sess, dec.nextEpoch, dec.nextSeq, "fenced reset brok cursor failed") {
		case cursorPersistOK:
			d.commitSchedulerProgress(sess.sched.Name, dec.nextState)
			return dec.nextState, dec.step
		case cursorPersistLeaseLost:
			return schedIngestState{}, ingestRetry
		case cursorPersistStaleEpoch, cursorPersistError:
			return state, ingestRetry
		}
	case emptyBatchUpToDate:
	}
	return state, dec.step
}

func (d *Daemon) tryFastApplyBroks(ctx context.Context, sess *ingestSession, state schedIngestState, resp rpc.BrokBatchResponse, fetchLimit int) (schedIngestState, ingestStep) {
	batchLastSeq := resp.Broks[len(resp.Broks)-1].Seq

	// Transactional bulk persistence + durable cursor + HA ingest lease fence in ONE DB transaction.
	err := d.store.ApplyBroksBatchFenced(ctx, sess.sched.Name, resp.SchedulerEpoch, sess.ingestLeaseKey, sess.leaseEpoch, resp.Broks, int64(batchLastSeq))
	if err == nil {
		d.countProcessed(resp.Broks...)
		next := applyFastBatchSuccess(state, batchLastSeq, resp.SchedulerEpoch)
		d.commitSchedulerProgress(sess.sched.Name, next)
		d.fanoutAndDispatch(resp.Broks)
		return next, stepAfter(len(resp.Broks), fetchLimit)
	}
	switch decideFastBatchError(err, ctx.Err()) {
	case fastBatchLeaseLost:
		d.logger.Warn("broker ingest lease lost during batch persist; stepping down without fanout",
			"scheduler", sess.sched.Name, "lease_key", sess.ingestLeaseKey, "lease_epoch", sess.leaseEpoch)
		d.clearSchedulerState(sess.sched.Name)
		return schedIngestState{}, ingestRetry
	case fastBatchStaleEpoch:
		return d.handleStaleEpoch(ctx, sess.sched.Name), ingestRetry
	case fastBatchLongOutputDesync:
		d.warnIngest(sess.sched.Name, "long_output desync detected during batch persist; requesting healing initial sync", "err", err)
		next := applyLongOutputDesync(state)
		d.commitSchedulerProgress(sess.sched.Name, next)
		return next, ingestMore
	case fastBatchContextCanceled:
		return state, ingestRetry
	case fastBatchTransientRetry:
		d.errors.Add(1)
		d.warnIngest(sess.sched.Name, "transient batch persist error; retrying without one-by-one fallback",
			"count", len(resp.Broks), "err", err)
		return state, ingestRetry
	case fastBatchPoisonFallback:
		// Permanent poison-pill brok error: fall back to individual fenced brok application to isolate it.
		return state, ingestOneByOne
	}
	return state, ingestRetry
}

func (d *Daemon) applyBroksIndividually(ctx context.Context, sess *ingestSession, state schedIngestState, resp rpc.BrokBatchResponse, fetchLimit int) (schedIngestState, ingestStep) {
	after := state.lastSeq
	curEpoch := state.schedulerEpoch
	initialFailure := state.brokFailure
	contiguousSeq := initialContiguousSeq(after, curEpoch, resp)
	failed := false
	var appliedBroks []domain.Brok

brokLoop:
	for _, b := range resp.Broks {
		if ctx.Err() != nil {
			failed = true
			break
		}
		if err := d.applySingleBrok(ctx, sess.sched.Name, resp.SchedulerEpoch, sess.ingestLeaseKey, sess.leaseEpoch, b); err != nil {
			dec := decideIndividualBrokFailure(state, b.Seq, err, ctx.Err(), maxBrokRetries)
			switch dec.action {
			case individualFailLeaseLost:
				d.logger.Warn("broker ingest lease lost during single-brok persist; stepping down",
					"scheduler", sess.sched.Name, "seq", b.Seq, "lease_epoch", sess.leaseEpoch)
				d.clearSchedulerState(sess.sched.Name)
				if len(appliedBroks) > 0 {
					d.dispatchModules(appliedBroks)
				}
				return dec.nextState, ingestRetry
			case individualFailStaleEpoch:
				state = d.handleStaleEpoch(ctx, sess.sched.Name)
				if len(appliedBroks) > 0 {
					d.dispatchModules(appliedBroks)
				}
				return state, ingestRetry
			case individualFailLongOutputDesync:
				d.warnIngest(sess.sched.Name, "long_output desync detected during single-brok persist; requesting healing initial sync", "seq", b.Seq, "err", err)
				d.commitSchedulerProgress(sess.sched.Name, dec.nextState)
				return dec.nextState, ingestMore
			case individualFailContextCanceled:
				failed = true
				break brokLoop
			case individualFailTransientHalt:
				d.errors.Add(1)
				d.warnIngest(sess.sched.Name, "transient apply brok error; halting batch for retry without dead-lettering",
					"seq", b.Seq, "type", b.Type, "source", b.Source, "err", err)
				failed = true
				break brokLoop
			case individualFailDeadLetterAdvance:
				state = dec.nextState
				d.errors.Add(1)
				d.deadLettered.Add(1)
				d.logger.Error("dead-lettering poison brok after max retries",
					"scheduler", sess.sched.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
					"attempts", dec.attempts, "err", err)
				if b.Seq > contiguousSeq {
					contiguousSeq = b.Seq
				}
				continue brokLoop
			case individualFailRetryHalt:
				state = dec.nextState
				d.errors.Add(1)
				d.logger.Warn("apply brok failed; halting batch for retry",
					"scheduler", sess.sched.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
					"attempt", dec.attempts, "max_retries", maxBrokRetries, "err", err)
				failed = true
				break brokLoop
			}
		}

		state.brokFailure = brokFailureState{}
		d.countProcessed(b)
		if b.Seq > contiguousSeq {
			contiguousSeq = b.Seq
		}
		d.publish(brokToStreamEvent(b))
		appliedBroks = append(appliedBroks, b)
	}

	if len(appliedBroks) > 0 {
		d.dispatchModules(appliedBroks)
	}

	nextSeq, nextEpoch, shouldAdvance, nextStep := decideIndividualBatchAdvance(after, curEpoch, resp, contiguousSeq, failed, fetchLimit)
	if shouldAdvance {
		switch d.persistBrokCursor(ctx, sess, nextEpoch, nextSeq, "save fenced brok cursor failed") {
		case cursorPersistOK:
			state = applyIndividualCursorAdvance(state, nextSeq, nextEpoch)
			d.commitSchedulerProgress(sess.sched.Name, state)
			return state, nextStep
		case cursorPersistLeaseLost:
			return schedIngestState{}, ingestRetry
		case cursorPersistStaleEpoch:
			return state, ingestRetry
		case cursorPersistError:
			if state.brokFailure != initialFailure {
				d.commitSchedulerProgress(sess.sched.Name, state)
			}
			return state, ingestRetry
		}
	}
	if state.brokFailure != initialFailure {
		d.commitSchedulerProgress(sess.sched.Name, state)
	}
	return state, nextStep
}

func (d *Daemon) drainSchedulerBroks(ctx context.Context, s rpc.PeerEndpoint) {
	d.drainSchedulerBroksLocked(ctx, s, d.schedulerLock(s.Name), nil, 0)
}

func (d *Daemon) drainSchedulerBroksLocked(ctx context.Context, s rpc.PeerEndpoint, schedLock *sync.Mutex, sess *ingestSession, wait time.Duration) (*ingestSession, bool) {
	const (
		fetchLimit = 2000
		maxRounds  = 16
	)
	if d.store == nil || ctx.Err() != nil {
		return nil, false
	}

	schedLock.Lock()
	defer schedLock.Unlock()
	if ctx.Err() != nil {
		return sess, false
	}

	d.ingest.start(s.Name, d.clk.Now())
	if sess == nil {
		sess = d.newIngestSession(s)
	}
	state := d.loadSchedulerState(s.Name)
	if sess.leaseEpoch == 0 || state.heldLease != sess.leaseKey || d.clk.Now().Sub(sess.lastLeaseRenew) >= d.opts.IngestLeaseTTL/3 {
		if !d.acquireOrRenewIngestLease(ctx, sess, &state) {
			return nil, false
		}
	}
	if !d.ensureBrokCursorLoaded(ctx, sess, &state) {
		return nil, false
	}

	gotWork := false
	for round := range maxRounds {
		if ctx.Err() != nil {
			return sess, gotWork
		}
		if round > 0 && d.clk.Now().Sub(sess.lastLeaseRenew) >= d.opts.IngestLeaseTTL/3 {
			if !d.acquireOrRenewIngestLease(ctx, sess, &state) {
				return nil, gotWork
			}
		}

		var (
			resp rpc.BrokBatchResponse
			err  error
		)
		switch selectBrokFetchMode(state, round, wait) {
		case brokFetchColdStart:
			resp, err = d.client.FetchBroksColdStart(ctx, s.BaseURL(), fetchLimit)
		case brokFetchLongPoll:
			resp, err = d.client.FetchBroksWithWait(ctx, s.BaseURL(), state.lastSeq, fetchLimit, wait)
		case brokFetchStandard:
			resp, err = d.client.FetchBroks(ctx, s.BaseURL(), state.lastSeq, fetchLimit)
		}
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.warnIngest(s.Name, "cannot read the events of a scheduler", "err", err)
			}
			return nil, gotWork
		}
		if isStaleBrokResponse(state.schedulerEpoch, resp.SchedulerEpoch) {
			d.warnIngest(s.Name, "ignoring stale scheduler epoch brok response",
				"resp_epoch", resp.SchedulerEpoch, "cur_epoch", state.schedulerEpoch)
			return sess, gotWork
		}
		if len(resp.Broks) > 0 {
			gotWork = true
		}
		var step ingestStep
		if len(resp.Broks) == 0 {
			state, step = d.handleEmptyBrokBatch(ctx, sess, state, resp)
		} else if state, step = d.tryFastApplyBroks(ctx, sess, state, resp, fetchLimit); step == ingestOneByOne {
			state, step = d.applyBroksIndividually(ctx, sess, state, resp, fetchLimit)
		}
		if step == ingestUpToDate {
			if lag := d.ingest.caughtUp(s.Name, d.clk.Now()); lag >= notableIngestLag {
				d.logger.Info("up to date again with a scheduler", "scheduler", s.Name, "lag", lag.Round(time.Second))
			}
		}
		if step != ingestMore {
			if step == ingestRetry {
				return nil, gotWork
			}
			return sess, gotWork
		}
	}
	return sess, gotWork
}

func (d *Daemon) fanoutAndDispatch(broks []domain.Brok) {
	for _, b := range broks {
		d.publish(brokToStreamEvent(b))
	}
	d.dispatchModules(broks)
}

func (d *Daemon) applySingleBrok(ctx context.Context, schedName string, epoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, b domain.Brok) error {
	return d.store.ApplyBroksBatchFenced(ctx, schedName, epoch, ingestLeaseKey, ingestLeaseEpoch, []domain.Brok{b}, int64(b.Seq))
}

func (d *Daemon) handleStaleEpoch(ctx context.Context, schedName string) schedIngestState {
	d.warnIngest(schedName, "stale scheduler epoch rejected; preserving cursor without regression")
	if d.store == nil {
		return d.loadSchedulerState(schedName)
	}
	cur, err := d.store.GetBrokCursor(ctx, schedName)
	if err != nil || cur == nil {
		return d.loadSchedulerState(schedName)
	}
	d.mu.Lock()
	live := d.schedState[schedName]
	next := applyAuthoritativeCursorOnStaleEpoch(live, cur)
	if next != live {
		d.schedState[schedName] = next
	}
	d.mu.Unlock()
	return next
}
