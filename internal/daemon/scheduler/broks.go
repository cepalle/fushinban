// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/rpc"
)

const (
	// What stays in the buffer once a Broker has read it, for another one or after a failure.
	keptBroks           = 65536
	keptBrokBytes int64 = 64 << 20

	// brokOverhead is what an event takes in memory besides its texts.
	brokOverhead = 160
)

// lateBrokBytes returns how much memory may take the events that wait for a Broker, when it or the
// database is late or stopped: a quarter of what the process may use. Beyond that, the oldest ones
// are lost.
func lateBrokBytes(budget int64) int64 {
	return max(keptBrokBytes, budget/4)
}

// brokLog is the bounded incremental buffer of events Brokers read.
//
// Lock acquisition order (strictly top-down across scheduler):
//
//	configMu -> mu -> {outputMetaMu, brokMetaMu, brokMu, register.mu}
//
// brokMu is a leaf lock: callers may acquire brokMu either standalone (steady-state
// FetchBroks / finishBrokCommit) or while holding d.mu (demoteLocked / buildInitialSyncBatch),
// and code holding brokMu MUST NEVER acquire mu, configMu, outputMetaMu, brokMetaMu, or register.mu.
//
// BrokInitialSync snapshots are NEVER stored inside broks and NEVER serialize behind
// lastBrokDone JSON marshaling; config reloads advance syncResetSeq so Brokers build a
// bounded point-in-time InitialSync snapshot directly on demand without pinning 50-100 MiB
// blobs in RAM.
//
// Sequence numbers only ever grow, even across restarts: a Broker remembers the last one it
// processed and ignores what comes before.
type brokLog struct {
	// lastBrokDone orders off-lock brok marshaling commits strictly in mu-release order.
	// Guarded by Daemon.mu.
	lastBrokDone *brokSlot

	brokMu            sync.Mutex
	brokSeq           uint64
	broks             brokQueue
	brokBaseSeq       uint64 // number of the last event dropped from the buffer
	syncResetSeq      uint64 // latest config-sync sequence; Brokers with after < syncResetSeq receive a fresh InitialSync
	maxBroks          int    // 0 for no other limit than maxBrokBytes
	brokBytes         int64
	maxBrokBytes      int64
	brokNotifyCh      chan struct{}
	brokReadSeq       uint64 // last event a Broker said it stored
	lastFetchedSeq    atomic.Uint64
	resyncCursors     map[uint64]uint64 // lagging Broker page cursor -> insertion order (scoped per cursor, never mutates syncResetSeq)
	resyncCursorOrder uint64
}

const maxResyncCursors = 128

func (b *brokLog) recordResyncCursorLocked(seq uint64) {
	if b.resyncCursors == nil {
		b.resyncCursors = make(map[uint64]uint64, 4)
	}
	b.resyncCursorOrder++
	b.resyncCursors[seq] = b.resyncCursorOrder
	if len(b.resyncCursors) > maxResyncCursors {
		var oldestSeq, oldestOrd uint64
		for s, ord := range b.resyncCursors {
			if oldestOrd == 0 || ord < oldestOrd {
				oldestSeq, oldestOrd = s, ord
			}
		}
		delete(b.resyncCursors, oldestSeq)
	}
}

func (b *brokLog) consumeResyncCursorLocked(seq uint64) bool {
	if len(b.resyncCursors) == 0 {
		return false
	}
	if _, ok := b.resyncCursors[seq]; ok {
		delete(b.resyncCursors, seq)
		return true
	}
	return false
}

// newBrokLog numbers events from the current time in microseconds. A process would have to
// emit more than a million events per second for its successor to start below it.
func newBrokLog(maxBroks int, maxBytes int64, now time.Time) brokLog {
	if maxBytes <= 0 {
		maxBytes = lateBrokBytes(memlimit.Budget())
	}
	first := uint64(max(now.UnixMicro(), 0))
	return brokLog{
		maxBroks:     maxBroks,
		maxBrokBytes: maxBytes,
		brokSeq:      first,
		brokBaseSeq:  first,
		brokNotifyCh: make(chan struct{}),
	}
}

func brokApproxBytes(b domain.Brok) int64 {
	return int64(len(b.Payload)+len(b.LongOutputBlob)+len(b.LongOutputSHA256)+len(b.Source)) + brokOverhead
}

func (b *brokLog) notifyWaitersLocked() {
	if b.brokNotifyCh != nil {
		close(b.brokNotifyCh)
	}
	b.brokNotifyCh = make(chan struct{})
}

func (b *brokLog) brokWaitChan() <-chan struct{} {
	b.brokMu.Lock()
	ch := b.brokNotifyCh
	if ch == nil {
		ch = make(chan struct{})
		b.brokNotifyCh = ch
	}
	b.brokMu.Unlock()
	return ch
}

func (b *brokLog) notifyBrokWaiters() {
	b.brokMu.Lock()
	b.notifyWaitersLocked()
	b.brokMu.Unlock()
}

func (b *brokLog) recordFetchedSeq(seq uint64) {
	for {
		cur := b.lastFetchedSeq.Load()
		if seq <= cur {
			return
		}
		if b.lastFetchedSeq.CompareAndSwap(cur, seq) {
			return
		}
	}
}

func (b *brokLog) lastBrokSeq() uint64 {
	b.brokMu.Lock()
	defer b.brokMu.Unlock()
	return b.brokSeq
}

func (b *brokLog) bufferEmpty() bool {
	b.brokMu.Lock()
	defer b.brokMu.Unlock()
	return b.broks.n == 0
}

// clearBrokRing drops the buffered events and keeps the numbering.
func (b *brokLog) clearBrokRing() {
	b.brokMu.Lock()
	b.broks = brokQueue{}
	b.brokBytes = 0
	b.brokBaseSeq = b.brokSeq
	clear(b.resyncCursors)
	b.notifyWaitersLocked()
	b.brokMu.Unlock()
}

func (b *brokLog) evictOldestLocked() {
	evicted := b.broks.pop()
	b.brokBytes -= brokApproxBytes(evicted)
	b.brokBaseSeq = evicted.Seq
}

// makeRoomLocked drops the oldest events so that one of the given size fits. Those no Broker has
// read yet are only dropped when the buffer cannot grow any more. The caller holds brokMu.
func (b *brokLog) makeRoomLocked(size int64) {
	for b.broks.n > 0 {
		read := b.broks.at(0).Seq <= b.brokReadSeq
		full := b.maxBroks > 0 && b.broks.n >= b.maxBroks || b.brokBytes+size > b.maxBrokBytes
		if !full && (!read || b.broks.n < keptBroks && b.brokBytes+size <= keptBrokBytes) {
			break
		}
		b.evictOldestLocked()
	}
}

// appendBrokLocked numbers and stores an incremental event, enforcing both count and byte budgets.
// The caller holds brokMu.
func (b *brokLog) appendBrokLocked(brok domain.Brok) {
	b.brokSeq++
	brok.Seq = b.brokSeq
	size := brokApproxBytes(brok)
	b.makeRoomLocked(size)
	b.broks.push(brok)
	b.brokBytes += size
	b.notifyWaitersLocked()
}

type pendingBrok struct {
	typ                  domain.BrokType
	ts                   time.Time
	payload              any
	initSync             *initialSyncJob
	longOutputMode       string
	longOutputSHA256     string
	longOutputFamily     string
	longOutputPlain      string
	longOutputDictID     int32
	longOutputBlob       []byte
	longOutputCompact    outputcodec.CompactText
	longOutputHasCompact bool
	outputCompact        outputcodec.CompactText
	outputHasCompact     bool
	hasCommitLongMeta    bool
	clearCommitLongMeta  bool
	commitObjType        domain.ObjectType
	commitHost           string
	commitSvc            string
	commitLongMeta       lastBrokLongMeta
}

type brokSlot struct {
	done   chan struct{}
	endSeq uint64
}

type brokCommit struct {
	items     []pendingBrok
	syncReset bool
	prev      *brokSlot
	slot      *brokSlot
	gen       uint64
}

// beginBrokCommitLocked reserves a causal commit slot while holding d.mu.
// The caller MUST invoke finishBrokCommit AFTER releasing d.mu.
func (d *Daemon) beginBrokCommitLocked(items []pendingBrok) brokCommit {
	return d.beginBrokCommitWithResetLocked(items, false)
}

func (d *Daemon) beginBrokCommitWithResetLocked(items []pendingBrok, syncReset bool) brokCommit {
	if len(items) == 0 && !syncReset {
		return brokCommit{}
	}
	slot := &brokSlot{done: make(chan struct{})}
	prev := d.lastBrokDone
	d.lastBrokDone = slot
	return brokCommit{items: items, syncReset: syncReset, prev: prev, slot: slot, gen: d.activeGen.Load()}
}

// finishBrokCommit marshals JSON completely outside all locks, waits for prior
// commits in exact causal order, appends into the buffer under brokMu, and updates
// lastBrokLong metadata ONLY after the brok is actually committed to the buffer.
func (d *Daemon) finishBrokCommit(c brokCommit) {
	if c.slot == nil {
		return
	}

	type commitUpdate struct {
		objType domain.ObjectType
		host    string
		svc     string
		meta    lastBrokLongMeta
		set     bool
		clear   bool
	}
	marshaled := make([]domain.Brok, 0, len(c.items))
	updates := make([]commitUpdate, 0, len(c.items))
	failedClears := make([]commitUpdate, 0)
	for _, item := range c.items {
		brok, actualMeta, hasMeta, err := d.marshalPendingBrok(item)
		if err != nil {
			d.logger.Error("failed to marshal brok payload", "type", item.typ, "err", err)
			if item.hasCommitLongMeta || item.clearCommitLongMeta {
				failedClears = append(failedClears, commitUpdate{
					objType: item.commitObjType,
					host:    item.commitHost,
					svc:     item.commitSvc,
					clear:   true,
				})
			}
			continue
		}
		marshaled = append(marshaled, brok)
		if hasMeta {
			updates = append(updates, commitUpdate{
				objType: item.commitObjType,
				host:    item.commitHost,
				svc:     item.commitSvc,
				meta:    actualMeta,
				set:     true,
			})
		} else if item.clearCommitLongMeta {
			updates = append(updates, commitUpdate{
				objType: item.commitObjType,
				host:    item.commitHost,
				svc:     item.commitSvc,
				clear:   true,
			})
		}
	}

	var endSeq uint64
	if c.prev != nil {
		<-c.prev.done
		endSeq = c.prev.endSeq
	}
	committed := false
	if (c.syncReset || len(marshaled) > 0) && d.activeGen.Load() == c.gen && (d.activeAtomic.Load() || d.draining.Load()) {
		d.brokMu.Lock()
		if c.syncReset {
			// Advance sequence and record a lightweight sync-reset watermark WITHOUT marshaling
			// or pinning a giant BrokInitialSync blob in the buffer or blocking lastBrokDone.
			d.brokSeq++
			d.syncResetSeq = d.brokSeq
			d.notifyWaitersLocked()
		}
		for i := range marshaled {
			d.appendBrokLocked(marshaled[i])
		}
		endSeq = d.brokSeq
		d.brokMu.Unlock()
		if len(marshaled) > 0 {
			d.statBroksEmitted.Add(int64(len(marshaled)))
		}
		committed = true
	} else if c.prev == nil {
		endSeq = d.lastBrokSeq()
	}

	if len(failedClears) > 0 || (committed && len(updates) > 0) {
		d.brokMetaMu.Lock()
		for _, u := range failedClears {
			if u.objType == domain.ObjectHost {
				delete(d.hostLastBrokLong, u.host)
			} else {
				delete(d.svcLastBrokLong, domain.ServiceKey{HostName: u.host, Description: u.svc})
			}
		}
		if committed {
			for _, u := range updates {
				if u.set {
					if u.objType == domain.ObjectHost {
						d.hostLastBrokLong[u.host] = u.meta
					} else {
						d.svcLastBrokLong[domain.ServiceKey{HostName: u.host, Description: u.svc}] = u.meta
					}
				} else if u.clear {
					if u.objType == domain.ObjectHost {
						delete(d.hostLastBrokLong, u.host)
					} else {
						delete(d.svcLastBrokLong, domain.ServiceKey{HostName: u.host, Description: u.svc})
					}
				}
			}
		}
		d.brokMetaMu.Unlock()
	}
	c.slot.endSeq = endSeq
	close(c.slot.done)
}

// emitDirectBrok marshals outside all locks and commits directly to the buffer (used by benchmarks).
func (d *Daemon) emitDirectBrok(typ domain.BrokType, ts time.Time, payload any) uint64 {
	raw, err := json.Marshal(payload)
	if err != nil {
		d.logger.Error("failed to marshal brok payload", "type", typ, "err", err)
		return 0
	}
	d.brokMu.Lock()
	d.appendBrokLocked(domain.Brok{
		Type:      typ,
		Timestamp: ts,
		Source:    d.opts.Name,
		Payload:   raw,
	})
	seq := d.brokSeq
	d.brokMu.Unlock()
	d.statBroksEmitted.Add(1)
	return seq
}

func appendPerfdataPending(pending *[]pendingBrok, hostName, svcDesc string, metrics []domain.PerfMetric, ts time.Time) {
	pts := make([]domain.PerfdataPoint, 0, len(metrics))
	for _, m := range metrics {
		pts = append(pts, domain.PerfdataPoint{
			Time: ts, HostName: hostName, ServiceDesc: svcDesc,
			Metric: m.Label, Value: m.Value, UOM: m.UOM,
			Warn: m.Warn, Crit: m.Crit, Min: m.Min, Max: m.Max,
		})
	}
	*pending = append(*pending, pendingBrok{
		typ:     domain.BrokPerfdata,
		ts:      ts,
		payload: domain.PerfdataBatchPayload{Points: pts},
	})
}

// LastBrokSeq returns the latest emitted brok sequence number without building an InitialSync snapshot.
func (d *Daemon) LastBrokSeq() uint64 {
	return d.lastBrokSeq()
}

// streamedBrok mirrors domain.Brok on the wire while letting BrokInitialSync stream its
// *domain.InitialSyncPayload directly through rpc.StreamJSON without allocating a 200 MiB
// intermediate json.Marshal buffer.
type streamedBrok struct {
	Seq              uint64          `json:"seq"`
	Type             domain.BrokType `json:"type"`
	Timestamp        time.Time       `json:"timestamp"`
	Source           string          `json:"source"`
	Payload          any             `json:"payload"`
	LongOutputMode   string          `json:"long_output_mode,omitempty"`
	LongOutputDictID int32           `json:"long_output_dict_id,omitempty"`
	LongOutputSHA256 string          `json:"long_output_sha256,omitempty"`
	LongOutputBlob   []byte          `json:"long_output_blob,omitempty"`
}

// streamedBrokBatchResponse matches rpc.BrokBatchResponse wire-for-wire.
type streamedBrokBatchResponse struct {
	Broks          []streamedBrok `json:"broks"`
	LastSeq        uint64         `json:"last_seq"`
	Reset          bool           `json:"reset"`
	Draining       bool           `json:"draining,omitempty"`
	LeaderEpoch    int64          `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64          `json:"scheduler_epoch,omitempty"`
}

type initialSyncSnap struct {
	payload        *domain.InitialSyncPayload
	seq            uint64
	now            time.Time
	draining       bool
	leaderEpoch    int64
	schedulerEpoch int64
	empty          bool
}

type httpBrokFetchResult struct {
	// batch is populated for steady-state / incremental responses (no InitialSync).
	batch rpc.BrokBatchResponse
	// hasInitSync is true when this response includes a live InitialSync payload to stream.
	hasInitSync bool
	earlyBroks  []domain.Brok
	initSync    initialSyncSnap
}

// FetchBroks returns broks strictly after seq in O(log N + returned) time using brokMu (without
// blocking on d.mu in the steady-state path). When after == 0 or behind syncResetSeq/brokBaseSeq,
// it ends with a clean point-in-time BrokInitialSync snapshot, built on demand.
func (d *Daemon) FetchBroks(after uint64, limit int) rpc.BrokBatchResponse {
	res := d.fetchBroksInternal(after, limit, false)
	if !res.hasInitSync {
		return res.batch
	}
	return d.materializeInitialSyncBatch(res.earlyBroks, res.initSync)
}

// FetchBroksColdStart returns early append-only broks (notifications, state history, perfdata)
// still retained in the buffer with Seq <= LastSeq, followed by the clean BrokInitialSync
// snapshot at LastSeq. Used only on a Broker's first sync against an empty brok cursor so early
// cold-start events emitted before the first poll are not silently skipped.
func (d *Daemon) FetchBroksColdStart(limit int) rpc.BrokBatchResponse {
	res := d.fetchBroksInternal(0, limit, true)
	if !res.hasInitSync {
		return res.batch
	}
	return d.materializeInitialSyncBatch(res.earlyBroks, res.initSync)
}

func (d *Daemon) fetchBroksInternal(after uint64, limit int, coldStart bool) httpBrokFetchResult {
	leaderEpoch := d.leaderEpoch.Load()
	schedEpoch := d.schedulerEpoch.Load()
	draining := d.draining.Load()

	if !d.activeAtomic.Load() && !draining {
		return httpBrokFetchResult{
			batch: rpc.BrokBatchResponse{
				Draining:       false,
				LeaderEpoch:    leaderEpoch,
				SchedulerEpoch: schedEpoch,
			},
		}
	}

	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}

	if after == 0 {
		if coldStart {
			return d.buildInitialSyncResultWithAppendOnly(0, limit)
		}
		// Clean initial sync for fresh or restarted Brokers (after == 0): never replay old
		// append-only perfdata/history/notification broks from the buffer.
		return d.buildInitialSyncResult()
	}

	d.brokMu.Lock()
	if after <= d.brokSeq {
		d.brokReadSeq = max(d.brokReadSeq, after)
	}
	if after > d.brokSeq {
		// The Broker last read another process.
		d.brokMu.Unlock()
		return d.buildInitialSyncResult()
	}
	needsReset := after < d.brokBaseSeq || after < d.syncResetSeq || d.consumeResyncCursorLocked(after)
	if needsReset {
		// The Broker needs a snapshot: it missed events, or the configuration changed since. The
		// snapshot makes it skip everything before, so the measurements and the history that
		// still wait go first, a page at a time. Never mutate shared d.syncResetSeq here so a
		// lagging Broker never forces healthy Brokers into BrokInitialSync.
		page := d.appendOnlyLocked(after, d.brokSeq, limit)
		if len(page) == limit && page[limit-1].Seq < d.brokSeq {
			last := page[limit-1].Seq
			d.recordResyncCursorLocked(last)
			lastSeq := d.brokSeq
			d.brokMu.Unlock()
			d.recordFetchedSeq(last)
			return httpBrokFetchResult{
				batch: rpc.BrokBatchResponse{
					Broks:          page,
					LastSeq:        lastSeq,
					Draining:       draining,
					LeaderEpoch:    leaderEpoch,
					SchedulerEpoch: schedEpoch,
				},
			}
		}
		d.brokMu.Unlock()
		return d.buildInitialSyncResultWithAppendOnly(after, limit)
	}
	if d.broks.n == 0 || after >= d.brokSeq {
		lastSeq := d.brokSeq
		d.brokMu.Unlock()
		d.recordFetchedSeq(lastSeq)
		return httpBrokFetchResult{
			batch: rpc.BrokBatchResponse{
				LastSeq:        lastSeq,
				Draining:       draining,
				LeaderEpoch:    leaderEpoch,
				SchedulerEpoch: schedEpoch,
			},
		}
	}
	start := d.broks.after(after)
	if start >= d.broks.n {
		lastSeq := d.brokSeq
		d.brokMu.Unlock()
		d.recordFetchedSeq(lastSeq)
		return httpBrokFetchResult{
			batch: rpc.BrokBatchResponse{
				LastSeq:        lastSeq,
				Draining:       draining,
				LeaderEpoch:    leaderEpoch,
				SchedulerEpoch: schedEpoch,
			},
		}
	}
	avail := min(d.broks.n-start, limit)
	out := make([]domain.Brok, avail)
	for i := range avail {
		out[i] = *d.broks.at(start + i)
	}
	lastSeq := d.brokSeq
	d.brokMu.Unlock()

	if len(out) > 0 {
		d.recordFetchedSeq(out[len(out)-1].Seq)
	} else {
		d.recordFetchedSeq(lastSeq)
	}

	return httpBrokFetchResult{
		batch: rpc.BrokBatchResponse{
			Broks:          out,
			LastSeq:        lastSeq,
			Draining:       draining,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		},
	}
}

func (d *Daemon) buildInitialSyncResult() httpBrokFetchResult {
	snap := d.buildInitialSyncSnap()
	if snap.empty {
		return httpBrokFetchResult{
			batch: rpc.BrokBatchResponse{
				LastSeq:        snap.seq,
				Draining:       snap.draining,
				LeaderEpoch:    snap.leaderEpoch,
				SchedulerEpoch: snap.schedulerEpoch,
			},
		}
	}
	if snap.seq > 0 {
		d.recordFetchedSeq(snap.seq)
	}
	return httpBrokFetchResult{
		hasInitSync: true,
		initSync:    snap,
	}
}

func (d *Daemon) buildInitialSyncResultWithAppendOnly(after uint64, limit int) httpBrokFetchResult {
	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}
	res := d.buildInitialSyncResult()
	if !res.hasInitSync {
		return res
	}
	d.brokMu.Lock()
	early := d.appendOnlyLocked(after, res.initSync.seq, math.MaxInt)
	d.brokMu.Unlock()
	if after == 0 && len(early) >= limit {
		early = early[len(early)-limit+1:]
	}
	res.earlyBroks = early
	return res
}

func (d *Daemon) materializeInitialSyncBatch(early []domain.Brok, snap initialSyncSnap) rpc.BrokBatchResponse {
	raw, err := json.Marshal(snap.payload)
	if err != nil {
		d.logger.Error("failed to marshal initial sync brok", "err", err)
		return rpc.BrokBatchResponse{
			LastSeq:        snap.seq,
			Draining:       snap.draining,
			LeaderEpoch:    snap.leaderEpoch,
			SchedulerEpoch: snap.schedulerEpoch,
		}
	}
	syncBrok := domain.Brok{
		Seq:       snap.seq,
		Type:      domain.BrokInitialSync,
		Timestamp: snap.now,
		Source:    d.opts.Name,
		Payload:   raw,
	}
	broks := make([]domain.Brok, 0, len(early)+1)
	broks = append(broks, early...)
	broks = append(broks, syncBrok)
	return rpc.BrokBatchResponse{
		Broks:          broks,
		LastSeq:        snap.seq,
		Reset:          true,
		Draining:       snap.draining,
		LeaderEpoch:    snap.leaderEpoch,
		SchedulerEpoch: snap.schedulerEpoch,
	}
}

func (d *Daemon) buildStreamedInitialSyncResponse(early []domain.Brok, snap initialSyncSnap) streamedBrokBatchResponse {
	broks := make([]streamedBrok, 0, len(early)+1)
	for _, b := range early {
		broks = append(broks, streamedBrok{
			Seq:              b.Seq,
			Type:             b.Type,
			Timestamp:        b.Timestamp,
			Source:           b.Source,
			Payload:          b.Payload,
			LongOutputMode:   b.LongOutputMode,
			LongOutputDictID: b.LongOutputDictID,
			LongOutputSHA256: b.LongOutputSHA256,
			LongOutputBlob:   b.LongOutputBlob,
		})
	}
	broks = append(broks, streamedBrok{
		Seq:       snap.seq,
		Type:      domain.BrokInitialSync,
		Timestamp: snap.now,
		Source:    d.opts.Name,
		Payload:   snap.payload,
	})
	return streamedBrokBatchResponse{
		Broks:          broks,
		LastSeq:        snap.seq,
		Reset:          true,
		Draining:       snap.draining,
		LeaderEpoch:    snap.leaderEpoch,
		SchedulerEpoch: snap.schedulerEpoch,
	}
}

// appendOnlyLocked returns the first events numbered above after, up to last, that a snapshot does
// not replace: measurements, history, alerts and commands. The caller holds brokMu.
func (d *Daemon) appendOnlyLocked(after, last uint64, limit int) []domain.Brok {
	var out []domain.Brok
	for i := d.broks.after(after); i < d.broks.n && len(out) < limit; i++ {
		b := d.broks.at(i)
		if b.Seq > last {
			break
		}
		switch b.Type {
		case domain.BrokNotification, domain.BrokStateHistory, domain.BrokPerfdata, domain.BrokExternalCommand, domain.BrokPerfdataLine:
			out = append(out, *b)
		default:
		}
	}
	return out
}

// buildInitialSyncSnap snapshots live state under d.mu, finalizes outputs outside all locks
// WITHOUT inserting a blocking barrier into lastBrokDone and WITHOUT json.Marshaling the
// full snapshot into a giant byte slice, reading the exact linearizable brokSeq emitted by
// the last commit included in the snapshot.
func (d *Daemon) buildInitialSyncSnap() initialSyncSnap {
	draining := d.draining.Load()
	// While running in degraded check-only mode before Broker retention hydration succeeds,
	// refuse to emit a destructive BrokInitialSync that would overwrite persisted DB state
	// (downtimes, acks, comments, retained states) with PENDING defaults.
	if d.needsHydrationAtomic.Load() {
		return initialSyncSnap{
			seq:            d.lastBrokSeq(),
			draining:       draining,
			leaderEpoch:    d.leaderEpoch.Load(),
			schedulerEpoch: d.schedulerEpoch.Load(),
			empty:          true,
		}
	}
	d.mu.Lock()
	if !d.active && !d.draining.Load() {
		d.mu.Unlock()
		return initialSyncSnap{
			draining:       false,
			leaderEpoch:    d.leaderEpoch.Load(),
			schedulerEpoch: d.schedulerEpoch.Load(),
			empty:          true,
		}
	}
	if d.needsHydration {
		seq := d.lastBrokSeq()
		d.mu.Unlock()
		return initialSyncSnap{
			seq:            seq,
			draining:       draining,
			leaderEpoch:    d.leaderEpoch.Load(),
			schedulerEpoch: d.schedulerEpoch.Load(),
			empty:          true,
		}
	}
	now := d.clk.Now()
	initJob := d.buildInitialSyncSnapshotLocked()
	prev := d.lastBrokDone
	var baseSeq uint64
	if prev == nil {
		baseSeq = d.lastBrokSeq()
	}
	d.mu.Unlock()

	d.finalizeInitialSyncPayload(initJob)
	var seq uint64
	if prev != nil {
		<-prev.done
		seq = prev.endSeq
	} else {
		seq = baseSeq
	}

	if !d.activeAtomic.Load() && !d.draining.Load() {
		return initialSyncSnap{
			draining:       false,
			leaderEpoch:    d.leaderEpoch.Load(),
			schedulerEpoch: d.schedulerEpoch.Load(),
			empty:          true,
		}
	}
	if len(initJob.payload.Hosts) == 0 && len(initJob.payload.Services) == 0 && d.bufferEmpty() {
		// Nothing was assigned yet: an empty snapshot would only erase what the Broker knows.
		return initialSyncSnap{
			draining:       draining,
			leaderEpoch:    d.leaderEpoch.Load(),
			schedulerEpoch: d.schedulerEpoch.Load(),
			empty:          true,
		}
	}

	return initialSyncSnap{
		payload:        &initJob.payload,
		seq:            seq,
		now:            now,
		draining:       draining,
		leaderEpoch:    d.leaderEpoch.Load(),
		schedulerEpoch: d.schedulerEpoch.Load(),
	}
}
