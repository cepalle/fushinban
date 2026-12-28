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

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func (d *Daemon) runSchedulerPoller(ctx context.Context, s rpc.PeerEndpoint) {
	defer d.releaseSchedulerLease(s.Name)

	ticker := time.NewTicker(defaultBrokPollPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.drainSchedulerBroks(ctx, s)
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

func (d *Daemon) releaseSchedulerLease(schedName string) {
	leaseStore, ok := d.store.(store.LeaseStore)
	if !ok {
		return
	}
	d.mu.Lock()
	leaseKey, held := d.heldLeases[schedName]
	delete(d.heldLeases, schedName)
	delete(d.lastSeq, schedName)
	delete(d.schedulerEpoch, schedName)
	delete(d.cursorLoaded, schedName)
	delete(d.brokFailures, schedName)
	d.mu.Unlock()
	if !held || leaseKey == "" {
		return
	}
	relCtx, cancel := context.WithTimeout(context.Background(), leaseReleaseTimeout)
	defer cancel()
	if err := leaseStore.ReleaseLease(relCtx, leaseKey, d.ingestHolder()); err != nil {
		d.logger.Warn("failed to release broker ingest lease", "scheduler", schedName, "key", leaseKey, "err", err)
	}
}

func (d *Daemon) releaseAllHeldLeases() {
	leaseStore, ok := d.store.(store.LeaseStore)
	if !ok {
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
		delete(d.brokFailures, schedName)
	}
	d.mu.Unlock()

	holder := d.ingestHolder()
	relCtx, cancel := context.WithTimeout(context.Background(), leaseReleaseTimeout)
	defer cancel()
	for schedName, key := range keys {
		if err := leaseStore.ReleaseLease(relCtx, key, holder); err != nil {
			d.logger.Warn("failed to release broker ingest lease on shutdown", "scheduler", schedName, "key", key, "err", err)
		}
	}
}

func (d *Daemon) pollBroks(ctx context.Context) {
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

func (d *Daemon) drainSchedulerBroks(ctx context.Context, s rpc.PeerEndpoint) {
	const (
		fetchLimit = 1000
		maxRounds  = 8
	)
	if d.store == nil {
		return
	}

	schedLock := d.schedulerLock(s.Name)
	schedLock.Lock()
	defer schedLock.Unlock()

	leaseStore, hasLeaseStore := d.store.(store.LeaseStore)
	leaseKey := "broker:ingest:" + s.Name
	holder := d.ingestHolder()
	var (
		lastLeaseRenew time.Time
		ingestLeaseKey string
		leaseEpoch     int64
	)

	acquireOrRenew := func() bool {
		if !hasLeaseStore {
			ingestLeaseKey = ""
			leaseEpoch = 0
			return true
		}
		lease, held, err := leaseStore.AcquireOrRenewLease(ctx, leaseKey, holder, d.opts.IngestLeaseTTL)
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Warn("broker ingest lease acquire/renew failed", "scheduler", s.Name, "key", leaseKey, "err", err)
			}
			d.clearSchedulerState(s.Name)
			return false
		}
		if !held || lease.Epoch <= 0 {
			d.clearSchedulerState(s.Name)
			return false
		}
		ingestLeaseKey = leaseKey
		leaseEpoch = lease.Epoch
		d.mu.Lock()
		d.heldLeases[s.Name] = leaseKey
		d.mu.Unlock()
		lastLeaseRenew = d.clk.Now()
		return true
	}

	if !acquireOrRenew() {
		return
	}

	cursorStore, hasCursorStore := d.store.(store.BrokCursorStore)
	if hasCursorStore && !d.isCursorLoaded(s.Name) {
		cur, err := cursorStore.GetBrokCursor(ctx, s.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Warn("load durable brok cursor failed", "scheduler", s.Name, "err", err)
			}
			return
		}
		d.mu.Lock()
		if cur != nil {
			if cur.LastSeq > 0 {
				d.lastSeq[s.Name] = uint64(cur.LastSeq)
			} else {
				d.lastSeq[s.Name] = 0
			}
			d.schedulerEpoch[s.Name] = cur.SchedulerEpoch
		}
		d.cursorLoaded[s.Name] = true
		d.mu.Unlock()
	}

	brokBatchStore, hasBrokBatchStore := d.store.(store.BrokBatchStore)
	legacyBatchApplier, hasLegacyBatch := d.store.(batchBrokApplier)

	for round := range maxRounds {
		if ctx.Err() != nil {
			return
		}
		if round > 0 && hasLeaseStore && d.clk.Now().Sub(lastLeaseRenew) >= d.opts.IngestLeaseTTL/3 {
			if !acquireOrRenew() {
				return
			}
		}

		d.mu.RLock()
		after := d.lastSeq[s.Name]
		curEpoch := d.schedulerEpoch[s.Name]
		d.mu.RUnlock()

		resp, err := d.client.FetchBroks(ctx, s.BaseURL(), after, fetchLimit)
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
			}
			return
		}

		if resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch < curEpoch {
			d.logger.Warn("ignoring stale scheduler epoch brok response",
				"scheduler", s.Name, "resp_epoch", resp.SchedulerEpoch, "cur_epoch", curEpoch)
			return
		}

		if len(resp.Broks) == 0 {
			// If the Scheduler bumped its epoch (e.g. fast BootID restart where new brokSeq
			// happens to equal or exceed our old cursor), force a fresh after=0 InitialSync
			// on the next poll instead of silently skipping the new epoch's state.
			if !resp.Reset && resp.LastSeq >= after && resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch > curEpoch {
				d.logger.Info("detected scheduler epoch advance with empty brok batch; forcing initial sync",
					"scheduler", s.Name, "cur_epoch", curEpoch, "resp_epoch", resp.SchedulerEpoch, "after", after)
				d.mu.Lock()
				d.lastSeq[s.Name] = 0
				d.mu.Unlock()
				continue
			}
			if resp.Reset || resp.LastSeq < after {
				nextEpoch := curEpoch
				if resp.SchedulerEpoch > nextEpoch {
					nextEpoch = resp.SchedulerEpoch
				}
				if hasBrokBatchStore && ingestLeaseKey != "" && (!resp.Reset || resp.SchedulerEpoch != 0 || curEpoch != 0) {
					if cerr := brokBatchStore.ApplyBroksBatchFenced(ctx, s.Name, nextEpoch, ingestLeaseKey, leaseEpoch, nil, int64(resp.LastSeq)); cerr != nil {
						if errors.Is(cerr, store.ErrLeaseNotHeld) {
							d.logger.Warn("broker ingest lease lost during cursor reset; stepping down", "scheduler", s.Name, "lease_epoch", leaseEpoch)
							d.clearSchedulerState(s.Name)
							return
						}
						if errors.Is(cerr, store.ErrStaleEpoch) {
							d.handleStaleEpoch(ctx, s.Name, cursorStore)
							return
						}
						if ctx.Err() == nil {
							d.errors.Add(1)
							d.logger.Warn("fenced reset brok cursor failed", "scheduler", s.Name, "err", cerr)
						}
						return
					}
				} else if hasCursorStore {
					if cerr := cursorStore.SaveBrokCursor(ctx, store.BrokCursor{
						SchedulerName:  s.Name,
						SchedulerEpoch: nextEpoch,
						LastSeq:        int64(resp.LastSeq),
						UpdatedAt:      d.clk.Now(),
					}); cerr != nil {
						if errors.Is(cerr, store.ErrStaleEpoch) {
							d.handleStaleEpoch(ctx, s.Name, cursorStore)
							return
						}
						if ctx.Err() == nil {
							d.errors.Add(1)
							d.logger.Warn("save reset brok cursor failed", "scheduler", s.Name, "err", cerr)
						}
						return
					}
				}
				d.mu.Lock()
				d.lastSeq[s.Name] = resp.LastSeq
				if nextEpoch > 0 {
					d.schedulerEpoch[s.Name] = nextEpoch
				}
				delete(d.brokFailures, s.Name)
				d.mu.Unlock()
			}
			return
		}

		batchLastSeq := resp.Broks[len(resp.Broks)-1].Seq

		// Fast path 1: transactional bulk persistence + durable cursor + HA ingest lease fence
		// in ONE DB transaction.
		if hasBrokBatchStore {
			err := brokBatchStore.ApplyBroksBatchFenced(ctx, s.Name, resp.SchedulerEpoch, ingestLeaseKey, leaseEpoch, resp.Broks, int64(batchLastSeq))
			if err == nil {
				d.processed.Add(int64(len(resp.Broks)))
				d.mu.Lock()
				d.lastSeq[s.Name] = batchLastSeq
				if resp.SchedulerEpoch > d.schedulerEpoch[s.Name] {
					d.schedulerEpoch[s.Name] = resp.SchedulerEpoch
				}
				delete(d.brokFailures, s.Name)
				d.mu.Unlock()
				d.fanoutAndDispatch(resp.Broks)
				if len(resp.Broks) < fetchLimit {
					return
				}
				continue
			}
			if errors.Is(err, store.ErrLeaseNotHeld) {
				d.logger.Warn("broker ingest lease lost during batch persist; stepping down without fanout",
					"scheduler", s.Name, "lease_key", ingestLeaseKey, "lease_epoch", leaseEpoch)
				d.clearSchedulerState(s.Name)
				return
			}
			if errors.Is(err, store.ErrStaleEpoch) {
				d.handleStaleEpoch(ctx, s.Name, cursorStore)
				return
			}
			if ctx.Err() != nil || isContextErr(err) {
				return
			}
			// Fall back to individual fenced brok application to isolate poison-pill broks.
		} else if hasLegacyBatch && len(resp.Broks) > 1 {
			if err := legacyBatchApplier.ApplyBroksBatch(ctx, resp.Broks); err == nil {
				nextEpoch := curEpoch
				if resp.SchedulerEpoch > nextEpoch {
					nextEpoch = resp.SchedulerEpoch
				}
				if hasCursorStore {
					if cerr := cursorStore.SaveBrokCursor(ctx, store.BrokCursor{
						SchedulerName:  s.Name,
						SchedulerEpoch: nextEpoch,
						LastSeq:        int64(batchLastSeq),
						UpdatedAt:      d.clk.Now(),
					}); cerr != nil {
						if errors.Is(cerr, store.ErrStaleEpoch) {
							d.handleStaleEpoch(ctx, s.Name, cursorStore)
							return
						}
						if ctx.Err() == nil {
							d.errors.Add(1)
							d.logger.Warn("save brok cursor failed after batch apply", "scheduler", s.Name, "err", cerr)
						}
					}
				}
				d.processed.Add(int64(len(resp.Broks)))
				d.mu.Lock()
				d.lastSeq[s.Name] = batchLastSeq
				if nextEpoch > 0 {
					d.schedulerEpoch[s.Name] = nextEpoch
				}
				delete(d.brokFailures, s.Name)
				d.mu.Unlock()
				d.fanoutAndDispatch(resp.Broks)
				if len(resp.Broks) < fetchLimit {
					return
				}
				continue
			}
		}

		// Individual fallback path: persist each brok through ApplyBroksBatchFenced
		// whenever BrokBatchStore is available so epoch & ingest lease fencing always apply.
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
			if err := d.applySingleBrok(ctx, s.Name, resp.SchedulerEpoch, ingestLeaseKey, leaseEpoch, b); err != nil {
				if errors.Is(err, store.ErrLeaseNotHeld) {
					leaseLost = true
					d.logger.Warn("broker ingest lease lost during single-brok persist; stepping down",
						"scheduler", s.Name, "seq", b.Seq, "lease_epoch", leaseEpoch)
					d.clearSchedulerState(s.Name)
					break
				}
				if errors.Is(err, store.ErrStaleEpoch) {
					staleEpoch = true
					d.handleStaleEpoch(ctx, s.Name, cursorStore)
					break
				}
				if ctx.Err() != nil || isContextErr(err) {
					failed = true
					break
				}
				d.errors.Add(1)
				attempts := d.recordBrokFailure(s.Name, b.Seq)
				if attempts >= maxBrokRetries {
					d.clearBrokFailure(s.Name)
					d.deadLettered.Add(1)
					d.logger.Error("dead-lettering poison brok after max retries",
						"scheduler", s.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
						"attempts", attempts, "err", err)
					if b.Seq > contiguousSeq {
						contiguousSeq = b.Seq
					}
					continue
				}
				d.logger.Warn("apply brok failed; halting batch for retry",
					"scheduler", s.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
					"attempt", attempts, "max_retries", maxBrokRetries, "err", err)
				failed = true
				break
			}

			d.clearBrokFailure(s.Name)
			d.processed.Add(1)
			if b.Seq > contiguousSeq {
				contiguousSeq = b.Seq
			}
			d.publish(StreamEvent{
				Type:      string(b.Type),
				Source:    b.Source,
				Timestamp: b.Timestamp,
				Data:      b.Payload,
			})
			appliedBroks = append(appliedBroks, b)
		}

		if len(appliedBroks) > 0 {
			d.dispatchModules(appliedBroks)
		}

		if leaseLost || staleEpoch {
			return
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
			nextEpoch := curEpoch
			if resp.SchedulerEpoch > nextEpoch {
				nextEpoch = resp.SchedulerEpoch
			}
			if hasBrokBatchStore && ingestLeaseKey != "" {
				if cerr := brokBatchStore.ApplyBroksBatchFenced(ctx, s.Name, nextEpoch, ingestLeaseKey, leaseEpoch, nil, int64(nextSeq)); cerr != nil {
					if errors.Is(cerr, store.ErrLeaseNotHeld) {
						d.clearSchedulerState(s.Name)
						return
					}
					if errors.Is(cerr, store.ErrStaleEpoch) {
						d.handleStaleEpoch(ctx, s.Name, cursorStore)
						return
					}
					if ctx.Err() == nil {
						d.errors.Add(1)
						d.logger.Warn("save fenced brok cursor failed", "scheduler", s.Name, "seq", nextSeq, "err", cerr)
					}
				}
			} else if hasCursorStore {
				if cerr := cursorStore.SaveBrokCursor(ctx, store.BrokCursor{
					SchedulerName:  s.Name,
					SchedulerEpoch: nextEpoch,
					LastSeq:        int64(nextSeq),
					UpdatedAt:      d.clk.Now(),
				}); cerr != nil {
					if errors.Is(cerr, store.ErrStaleEpoch) {
						d.handleStaleEpoch(ctx, s.Name, cursorStore)
						return
					}
					if ctx.Err() == nil {
						d.errors.Add(1)
						d.logger.Warn("save brok cursor failed", "scheduler", s.Name, "seq", nextSeq, "err", cerr)
					}
				}
			}
			d.mu.Lock()
			d.lastSeq[s.Name] = nextSeq
			if nextEpoch > 0 {
				d.schedulerEpoch[s.Name] = nextEpoch
			}
			d.mu.Unlock()
		}

		if len(resp.Broks) < fetchLimit || failed {
			return
		}
	}
}

func (d *Daemon) fanoutAndDispatch(broks []domain.Brok) {
	for _, b := range broks {
		d.publish(StreamEvent{
			Type:      string(b.Type),
			Source:    b.Source,
			Timestamp: b.Timestamp,
			Data:      b.Payload,
		})
	}
	d.dispatchModules(broks)
}

func (d *Daemon) applySingleBrok(ctx context.Context, schedName string, epoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, b domain.Brok) error {
	if brokBatchStore, ok := d.store.(store.BrokBatchStore); ok {
		return brokBatchStore.ApplyBroksBatchFenced(ctx, schedName, epoch, ingestLeaseKey, ingestLeaseEpoch, []domain.Brok{b}, int64(b.Seq))
	}
	if b.Type == domain.BrokInitialSync && epoch > 0 {
		if fenced, ok := d.store.(store.FencedStateStore); ok {
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				return err
			}
			targetSched := p.SchedulerName
			if targetSched == "" {
				targetSched = schedName
			}
			if err := fenced.SyncSchedulerStateFenced(ctx, targetSched, epoch, p.Hosts, p.Services); err != nil {
				return err
			}
			for _, dt := range p.Downtimes {
				if err := d.store.UpsertDowntime(ctx, dt); err != nil {
					return err
				}
			}
			for _, a := range p.Acknowledgements {
				if err := d.store.UpsertAcknowledgement(ctx, a); err != nil {
					return err
				}
			}
			for _, c := range p.Comments {
				if err := d.store.UpsertComment(ctx, c); err != nil {
					return err
				}
			}
			for _, cd := range p.ContactDowntimes {
				if err := d.store.UpsertContactDowntime(ctx, cd); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return d.store.ApplyBrok(ctx, b)
}

func (d *Daemon) handleStaleEpoch(ctx context.Context, schedName string, cursorStore store.BrokCursorStore) {
	d.logger.Warn("stale scheduler epoch rejected; preserving cursor without regression", "scheduler", schedName)
	if cursorStore == nil {
		return
	}
	cur, err := cursorStore.GetBrokCursor(ctx, schedName)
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
