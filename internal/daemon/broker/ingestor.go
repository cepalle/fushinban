// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/daemon/satellite"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func (d *Daemon) brokLongPollWait() time.Duration {
	wait := satellite.LongPollWait(d.opts.PollInterval)
	if maxWait := finalDrainTimeout / 2; wait > maxWait {
		return maxWait
	}
	return wait
}

func (d *Daemon) runSchedulerPoller(ctx context.Context, s rpc.PeerEndpoint, stopCh <-chan struct{}) {
	defer func() {
		lock := d.schedulerLock(s.Name)
		d.releaseSchedulerLease(context.WithoutCancel(ctx), s.Name)
		d.pruneSchedulerLock(s.Name, lock)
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
			d.drainSchedulerBroksWithSession(drainCtx, s, sess, 0)
			cancel()
			return
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			drainCtx, cancel := context.WithTimeout(ctx, finalDrainTimeout)
			d.drainSchedulerBroksWithSession(drainCtx, s, sess, 0)
			cancel()
			return
		case <-timer.C:
			var gotWork bool
			sess, gotWork = d.drainSchedulerBroksWithSession(ctx, s, sess, d.brokLongPollWait())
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
		return h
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

func (d *Daemon) clearSchedulerState(name string) {
	d.mu.Lock()
	delete(d.lastSeq, name)
	delete(d.schedulerEpoch, name)
	delete(d.cursorLoaded, name)
	delete(d.coldStart, name)
	delete(d.heldLeases, name)
	delete(d.brokFailures, name)
	d.mu.Unlock()
}

func (d *Daemon) isCursorLoaded(name string) bool {
	d.mu.RLock()
	loaded := d.cursorLoaded[name]
	d.mu.RUnlock()
	return loaded
}

func (d *Daemon) recordBrokFailure(schedName string, seq uint64) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.brokFailures[schedName]
	if st.seq == seq {
		st.count++
	} else {
		st = brokFailureState{seq: seq, count: 1}
	}
	d.brokFailures[schedName] = st
	return st.count
}

func (d *Daemon) clearBrokFailure(schedName string) {
	d.mu.Lock()
	delete(d.brokFailures, schedName)
	d.mu.Unlock()
}

func (d *Daemon) releaseSchedulerLease(ctx context.Context, schedName string) {
	if d.store == nil {
		return
	}
	d.mu.Lock()
	leaseKey, held := d.heldLeases[schedName]
	delete(d.heldLeases, schedName)
	delete(d.lastSeq, schedName)
	delete(d.schedulerEpoch, schedName)
	delete(d.cursorLoaded, schedName)
	delete(d.coldStart, schedName)
	delete(d.brokFailures, schedName)
	d.mu.Unlock()
	if !held || leaseKey == "" {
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
	if len(d.heldLeases) == 0 {
		d.mu.Unlock()
		return
	}
	keys := make(map[string]string, len(d.heldLeases))
	for schedName, key := range d.heldLeases {
		keys[schedName] = key
		delete(d.heldLeases, schedName)
		delete(d.lastSeq, schedName)
		delete(d.schedulerEpoch, schedName)
		delete(d.cursorLoaded, schedName)
		delete(d.coldStart, schedName)
		delete(d.brokFailures, schedName)
	}
	d.mu.Unlock()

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
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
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

// ingestStep tells what to do after a batch of events.
type ingestStep int

const (
	ingestRetry    ingestStep = iota // not all of it could be stored: try again at the next poll
	ingestMore                       // stored, and the Scheduler has more
	ingestUpToDate                   // stored, and that was all
	ingestOneByOne                   // could not be stored at once
)

func stepAfter(stored, limit int) ingestStep {
	if stored >= limit {
		return ingestMore
	}
	return ingestUpToDate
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

func (d *Daemon) acquireOrRenewIngestLease(ctx context.Context, sess *ingestSession) bool {
	lease, held, err := d.store.AcquireOrRenewLease(ctx, sess.leaseKey, sess.holder, d.opts.IngestLeaseTTL)
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.warnIngest(sess.sched.Name, "broker ingest lease acquire/renew failed", "key", sess.leaseKey, "err", err)
		}
		d.clearSchedulerState(sess.sched.Name)
		return false
	}
	if !held || lease.Epoch <= 0 {
		d.clearSchedulerState(sess.sched.Name)
		d.ingest.forget(sess.sched.Name) // another Broker reads it
		return false
	}
	sess.ingestLeaseKey = sess.leaseKey
	sess.leaseEpoch = lease.Epoch
	d.mu.Lock()
	d.heldLeases[sess.sched.Name] = sess.leaseKey
	d.mu.Unlock()
	sess.lastLeaseRenew = d.clk.Now()
	return true
}

func (d *Daemon) ensureBrokCursorLoaded(ctx context.Context, sess *ingestSession) bool {
	if d.isCursorLoaded(sess.sched.Name) {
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
	d.mu.Lock()
	if cur != nil {
		if cur.LastSeq > 0 {
			d.lastSeq[sess.sched.Name] = uint64(cur.LastSeq)
		} else {
			d.lastSeq[sess.sched.Name] = 0
		}
		d.schedulerEpoch[sess.sched.Name] = cur.SchedulerEpoch
		d.coldStart[sess.sched.Name] = false
	} else {
		d.coldStart[sess.sched.Name] = true
	}
	d.cursorLoaded[sess.sched.Name] = true
	d.mu.Unlock()
	return true
}

func (d *Daemon) persistBrokCursor(ctx context.Context, sess *ingestSession, nextEpoch int64, nextSeq uint64, errMsg string) bool {
	if cerr := d.store.ApplyBroksBatchFenced(ctx, sess.sched.Name, nextEpoch, sess.ingestLeaseKey, sess.leaseEpoch, nil, int64(nextSeq)); cerr != nil {
		if errors.Is(cerr, store.ErrLeaseNotHeld) {
			d.logger.Warn("broker ingest lease lost during cursor update; stepping down", "scheduler", sess.sched.Name, "lease_epoch", sess.leaseEpoch)
			d.clearSchedulerState(sess.sched.Name)
			return false
		}
		if errors.Is(cerr, store.ErrStaleEpoch) {
			d.handleStaleEpoch(ctx, sess.sched.Name)
			return false
		}
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.warnIngest(sess.sched.Name, errMsg, "seq", nextSeq, "err", cerr)
		}
		return false
	}
	return true
}

func (d *Daemon) handleEmptyBrokBatch(ctx context.Context, sess *ingestSession, after uint64, curEpoch int64, resp rpc.BrokBatchResponse) ingestStep {
	// If the Scheduler bumped its epoch (e.g. fast BootID restart where new brokSeq
	// happens to equal or exceed our old cursor), force a fresh after=0 InitialSync
	// on the next poll instead of silently skipping the new epoch's state.
	if !resp.Reset && resp.LastSeq >= after && resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch > curEpoch {
		d.logger.Info("detected scheduler epoch advance with empty brok batch; forcing initial sync",
			"scheduler", sess.sched.Name, "cur_epoch", curEpoch, "resp_epoch", resp.SchedulerEpoch, "after", after)
		d.mu.Lock()
		d.lastSeq[sess.sched.Name] = 0
		d.schedulerEpoch[sess.sched.Name] = resp.SchedulerEpoch
		d.coldStart[sess.sched.Name] = false
		d.mu.Unlock()
		return ingestMore
	}
	if resp.Reset || resp.LastSeq < after {
		nextEpoch := max(curEpoch, resp.SchedulerEpoch)
		if !d.persistBrokCursor(ctx, sess, nextEpoch, resp.LastSeq, "fenced reset brok cursor failed") {
			return ingestRetry
		}
		d.mu.Lock()
		d.lastSeq[sess.sched.Name] = resp.LastSeq
		if nextEpoch > 0 {
			d.schedulerEpoch[sess.sched.Name] = nextEpoch
		}
		delete(d.coldStart, sess.sched.Name)
		delete(d.brokFailures, sess.sched.Name)
		d.mu.Unlock()
	}
	return ingestUpToDate
}

func (d *Daemon) tryFastApplyBroks(ctx context.Context, sess *ingestSession, resp rpc.BrokBatchResponse, fetchLimit int) ingestStep {
	batchLastSeq := resp.Broks[len(resp.Broks)-1].Seq

	// Transactional bulk persistence + durable cursor + HA ingest lease fence in ONE DB transaction.
	err := d.store.ApplyBroksBatchFenced(ctx, sess.sched.Name, resp.SchedulerEpoch, sess.ingestLeaseKey, sess.leaseEpoch, resp.Broks, int64(batchLastSeq))
	if err == nil {
		d.countProcessed(resp.Broks...)
		d.mu.Lock()
		d.lastSeq[sess.sched.Name] = batchLastSeq
		if resp.SchedulerEpoch > d.schedulerEpoch[sess.sched.Name] {
			d.schedulerEpoch[sess.sched.Name] = resp.SchedulerEpoch
		}
		delete(d.coldStart, sess.sched.Name)
		delete(d.brokFailures, sess.sched.Name)
		d.mu.Unlock()
		d.fanoutAndDispatch(resp.Broks)
		return stepAfter(len(resp.Broks), fetchLimit)
	}
	if errors.Is(err, store.ErrLeaseNotHeld) {
		d.logger.Warn("broker ingest lease lost during batch persist; stepping down without fanout",
			"scheduler", sess.sched.Name, "lease_key", sess.ingestLeaseKey, "lease_epoch", sess.leaseEpoch)
		d.clearSchedulerState(sess.sched.Name)
		return ingestRetry
	}
	if errors.Is(err, store.ErrStaleEpoch) {
		d.handleStaleEpoch(ctx, sess.sched.Name)
		return ingestRetry
	}
	if errors.Is(err, store.ErrLongOutputDesync) {
		d.warnIngest(sess.sched.Name, "long_output desync detected during batch persist; requesting healing initial sync", "err", err)
		d.mu.Lock()
		d.lastSeq[sess.sched.Name] = 0
		d.coldStart[sess.sched.Name] = false
		d.mu.Unlock()
		return ingestMore
	}
	if ctx.Err() != nil || isContextErr(err) {
		return ingestRetry
	}
	if isTransientDBError(err) {
		d.errors.Add(1)
		d.warnIngest(sess.sched.Name, "transient batch persist error; retrying without one-by-one fallback",
			"count", len(resp.Broks), "err", err)
		return ingestRetry
	}
	// Permanent poison-pill brok error: fall back to individual fenced brok application to isolate it.
	return ingestOneByOne
}

func (d *Daemon) applyBroksIndividually(ctx context.Context, sess *ingestSession, after uint64, curEpoch int64, resp rpc.BrokBatchResponse, fetchLimit int) ingestStep {
	epochReset := resp.Reset || (resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch > curEpoch)
	contiguousSeq := after
	if epochReset {
		contiguousSeq = 0
	}
	failed := false
	staleEpoch := false
	leaseLost := false
	var appliedBroks []domain.Brok

	for _, b := range resp.Broks {
		if ctx.Err() != nil {
			failed = true
			break
		}
		if err := d.applySingleBrok(ctx, sess.sched.Name, resp.SchedulerEpoch, sess.ingestLeaseKey, sess.leaseEpoch, b); err != nil {
			if errors.Is(err, store.ErrLeaseNotHeld) {
				leaseLost = true
				d.logger.Warn("broker ingest lease lost during single-brok persist; stepping down",
					"scheduler", sess.sched.Name, "seq", b.Seq, "lease_epoch", sess.leaseEpoch)
				d.clearSchedulerState(sess.sched.Name)
				break
			}
			if errors.Is(err, store.ErrStaleEpoch) {
				staleEpoch = true
				d.handleStaleEpoch(ctx, sess.sched.Name)
				break
			}
			if errors.Is(err, store.ErrLongOutputDesync) {
				d.warnIngest(sess.sched.Name, "long_output desync detected during single-brok persist; requesting healing initial sync", "seq", b.Seq, "err", err)
				d.mu.Lock()
				d.lastSeq[sess.sched.Name] = 0
				d.coldStart[sess.sched.Name] = false
				d.mu.Unlock()
				return ingestMore
			}
			if ctx.Err() != nil || isContextErr(err) {
				failed = true
				break
			}
			d.errors.Add(1)
			if isTransientDBError(err) {
				d.warnIngest(sess.sched.Name, "transient apply brok error; halting batch for retry without dead-lettering",
					"seq", b.Seq, "type", b.Type, "source", b.Source, "err", err)
				failed = true
				break
			}
			attempts := d.recordBrokFailure(sess.sched.Name, b.Seq)
			if attempts >= maxBrokRetries {
				d.clearBrokFailure(sess.sched.Name)
				d.deadLettered.Add(1)
				d.logger.Error("dead-lettering poison brok after max retries",
					"scheduler", sess.sched.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
					"attempts", attempts, "err", err)
				if b.Seq > contiguousSeq {
					contiguousSeq = b.Seq
				}
				continue
			}
			d.logger.Warn("apply brok failed; halting batch for retry",
				"scheduler", sess.sched.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
				"attempt", attempts, "max_retries", maxBrokRetries, "err", err)
			failed = true
			break
		}

		d.clearBrokFailure(sess.sched.Name)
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
	if leaseLost || staleEpoch {
		return ingestRetry
	}

	nextSeq := contiguousSeq
	advance := false
	if epochReset {
		if nextSeq == 0 && !failed {
			nextSeq = resp.LastSeq
		}
		advance = true
	} else if contiguousSeq > after {
		advance = true
	}
	if advance {
		nextEpoch := max(curEpoch, resp.SchedulerEpoch)
		if !d.persistBrokCursor(ctx, sess, nextEpoch, nextSeq, "save fenced brok cursor failed") {
			return ingestRetry
		}
		d.mu.Lock()
		d.lastSeq[sess.sched.Name] = nextSeq
		if nextEpoch > 0 {
			d.schedulerEpoch[sess.sched.Name] = nextEpoch
		}
		delete(d.coldStart, sess.sched.Name)
		d.mu.Unlock()
	}
	if failed {
		return ingestRetry
	}
	return stepAfter(len(resp.Broks), fetchLimit)
}

func (d *Daemon) drainSchedulerBroks(ctx context.Context, s rpc.PeerEndpoint) {
	d.drainSchedulerBroksWithSession(ctx, s, nil, 0)
}

func (d *Daemon) drainSchedulerBroksWithSession(ctx context.Context, s rpc.PeerEndpoint, sess *ingestSession, wait time.Duration) (*ingestSession, bool) {
	const (
		fetchLimit = 2000
		maxRounds  = 16
	)
	if d.store == nil || ctx.Err() != nil {
		return nil, false
	}

	schedLock := d.schedulerLock(s.Name)
	schedLock.Lock()
	defer schedLock.Unlock()
	if ctx.Err() != nil {
		return sess, false
	}

	d.ingest.start(s.Name, d.clk.Now())
	if sess == nil {
		sess = d.newIngestSession(s)
	}
	if sess.leaseEpoch == 0 || d.clk.Now().Sub(sess.lastLeaseRenew) >= d.opts.IngestLeaseTTL/3 {
		if !d.acquireOrRenewIngestLease(ctx, sess) {
			return nil, false
		}
	}
	if !d.ensureBrokCursorLoaded(ctx, sess) {
		return nil, false
	}

	gotWork := false
	for round := range maxRounds {
		if ctx.Err() != nil {
			return sess, gotWork
		}
		if round > 0 && d.clk.Now().Sub(sess.lastLeaseRenew) >= d.opts.IngestLeaseTTL/3 {
			if !d.acquireOrRenewIngestLease(ctx, sess) {
				return nil, gotWork
			}
		}

		d.mu.RLock()
		after := d.lastSeq[s.Name]
		curEpoch := d.schedulerEpoch[s.Name]
		coldStart := d.coldStart[s.Name]
		d.mu.RUnlock()

		var (
			resp rpc.BrokBatchResponse
			err  error
		)
		if after == 0 && coldStart {
			resp, err = d.client.FetchBroksColdStart(ctx, s.BaseURL(), fetchLimit)
		} else if round == 0 && wait > 0 {
			resp, err = d.client.FetchBroksWithWait(ctx, s.BaseURL(), after, fetchLimit, wait)
		} else {
			resp, err = d.client.FetchBroks(ctx, s.BaseURL(), after, fetchLimit)
		}
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.warnIngest(s.Name, "cannot read the events of a scheduler", "err", err)
			}
			return nil, gotWork
		}
		if (curEpoch > 0 && resp.SchedulerEpoch <= 0) || resp.SchedulerEpoch < curEpoch {
			d.warnIngest(s.Name, "ignoring stale scheduler epoch brok response",
				"resp_epoch", resp.SchedulerEpoch, "cur_epoch", curEpoch)
			return sess, gotWork
		}
		if len(resp.Broks) > 0 {
			gotWork = true
		}
		var step ingestStep
		if len(resp.Broks) == 0 {
			step = d.handleEmptyBrokBatch(ctx, sess, after, curEpoch, resp)
		} else if step = d.tryFastApplyBroks(ctx, sess, resp, fetchLimit); step == ingestOneByOne {
			step = d.applyBroksIndividually(ctx, sess, after, curEpoch, resp, fetchLimit)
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

func brokToStreamEvent(b domain.Brok) StreamEvent {
	ev := StreamEvent{
		Type:      string(b.Type),
		Source:    b.Source,
		Timestamp: b.Timestamp,
		Data:      b.Payload,
	}
	if b.LongOutputSHA256 != "" {
		ev.LongOutputSHA256 = b.LongOutputSHA256
	}
	if b.LongOutputMode == domain.BrokLongOutputZstd {
		ev.LongOutputChanged = true
	}
	return ev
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

func (d *Daemon) handleStaleEpoch(ctx context.Context, schedName string) {
	d.warnIngest(schedName, "stale scheduler epoch rejected; preserving cursor without regression")
	if d.store == nil {
		return
	}
	cur, err := d.store.GetBrokCursor(ctx, schedName)
	if err != nil || cur == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	curEpoch := d.schedulerEpoch[schedName]
	if cur.SchedulerEpoch > curEpoch {
		d.schedulerEpoch[schedName] = cur.SchedulerEpoch
		if cur.LastSeq >= 0 {
			d.lastSeq[schedName] = uint64(cur.LastSeq)
		}
		delete(d.brokFailures, schedName)
	} else if cur.SchedulerEpoch == curEpoch && cur.LastSeq > 0 && uint64(cur.LastSeq) > d.lastSeq[schedName] {
		d.lastSeq[schedName] = uint64(cur.LastSeq)
	}
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// isTransientDBError reports whether err represents a transient persistence failure
// (including store.IsRetryable errors such as disconnects, deadlocks, lock timeouts,
// or non-permanent DB failures) that should be retried as a whole batch without
// triggering poison-pill one-by-one fallback or dead-lettering.
func isTransientDBError(err error) bool {
	if err == nil || isContextErr(err) {
		return false
	}
	if store.IsRetryable(err) {
		return true
	}
	return !isPermanentBrokError(err)
}

// isPermanentBrokError classifies errors that will never succeed on retry
// (malformed JSON, domain/store validation failures, and PostgreSQL SQLSTATE
// classes 22xxx data exceptions / 23xxx integrity constraint violations).
// Transient errors (network, pool exhaustion, deadlocks, serialization/lock
// timeouts, failover, or unrecognized errors) return false so broks are never
// dead-lettered during outages.
func isPermanentBrokError(err error) bool {
	if err == nil || isContextErr(err) || store.IsRetryable(err) {
		return false
	}
	if errors.Is(err, domain.ErrValidation) || errors.Is(err, store.ErrValidation) {
		return true
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var unsupportedTypeErr *json.UnsupportedTypeError
	var unsupportedValErr *json.UnsupportedValueError
	if errors.As(err, &syntaxErr) ||
		errors.As(err, &typeErr) ||
		errors.As(err, &unsupportedTypeErr) ||
		errors.As(err, &unsupportedValErr) {
		return true
	}
	var sqlErr interface{ SQLState() string }
	if errors.As(err, &sqlErr) && sqlErr != nil {
		code := sqlErr.SQLState()
		if strings.HasPrefix(code, "22") || strings.HasPrefix(code, "23") {
			return true
		}
	}
	return false
}
