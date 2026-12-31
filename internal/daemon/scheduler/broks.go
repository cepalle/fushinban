// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	// What stays in the buffer once a Broker has read it, for another one or after a failure.
	keptBroks           = 65536
	keptBrokBytes int64 = 64 << 20

	// What waits for a Broker that is late, such as when all the checks of a large site run at
	// once. Beyond that, the oldest events are lost.
	defaultMaxBroks           = 1 << 20
	defaultMaxBrokBytes int64 = 512 << 20

	initialBrokRingCap = 256
)

// brokBytesWithin returns how much memory late events may take under a limit on the whole
// process, as set by GOMEMLIMIT or the container: a quarter of it.
func brokBytesWithin(memoryLimit int64) int64 {
	return min(defaultMaxBrokBytes, max(keptBrokBytes, memoryLimit/4))
}

// brokLog is the bounded incremental ring buffer of events Brokers read.
//
// Lock acquisition order (strictly top-down across scheduler):
//
//	configMu -> mu -> {outputMetaMu, brokMetaMu, brokMu, register.mu}
//
// brokMu is a leaf lock: callers may acquire brokMu either standalone (steady-state
// FetchBroks / finishBrokCommit) or while holding d.mu (demoteLocked / buildInitialSyncBatch),
// and code holding brokMu MUST NEVER acquire mu, configMu, outputMetaMu, brokMetaMu, or register.mu.
//
// BrokInitialSync snapshots are NEVER stored inside brokRing and NEVER serialize behind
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

	brokMu         sync.Mutex
	brokSeq        uint64
	brokRing       []domain.Brok
	brokHead       int
	brokCount      int
	brokBaseSeq    uint64 // number of the last event dropped from the buffer
	syncResetSeq   uint64 // latest config-sync sequence; Brokers with after < syncResetSeq receive a fresh InitialSync
	brokCap        int
	brokBytes      int64
	maxBrokBytes   int64
	brokNotifyCh   chan struct{}
	brokReadSeq    uint64 // last event a Broker said it stored
	lastFetchedSeq atomic.Uint64
}

// newBrokLog numbers events from the current time in microseconds. A process would have to
// emit more than a million events per second for its successor to start below it.
// brokRing is allocated lazily on the first append and grows in powers of 2 up to capacity.
func newBrokLog(capacity int, maxBytes int64, now time.Time) brokLog {
	if capacity <= 0 {
		capacity = defaultMaxBroks
	}
	if maxBytes <= 0 {
		maxBytes = brokBytesWithin(debug.SetMemoryLimit(-1))
	}
	first := uint64(max(now.UnixMicro(), 0))
	return brokLog{
		brokCap:      capacity,
		maxBrokBytes: maxBytes,
		brokSeq:      first,
		brokBaseSeq:  first,
		brokNotifyCh: make(chan struct{}),
	}
}

func brokApproxBytes(b domain.Brok) int64 {
	return int64(len(b.Payload)+len(b.LongOutputBlob)+len(b.LongOutputSHA256)+len(b.Source)) + 128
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
	return b.brokCount == 0
}

// clearBrokRing drops the buffered events and keeps the numbering.
func (b *brokLog) clearBrokRing() {
	b.brokMu.Lock()
	b.brokRing = nil
	b.brokHead = 0
	b.brokCount = 0
	b.brokBytes = 0
	b.brokBaseSeq = b.brokSeq
	b.notifyWaitersLocked()
	b.brokMu.Unlock()
}

func (b *brokLog) evictOldestLocked() {
	if b.brokCount == 0 || len(b.brokRing) == 0 {
		return
	}
	ringCap := len(b.brokRing)
	evicted := b.brokRing[b.brokHead]
	b.brokRing[b.brokHead] = domain.Brok{} // release Payload/Blob references for immediate GC
	b.brokBytes -= brokApproxBytes(evicted)
	if b.brokBytes < 0 {
		b.brokBytes = 0
	}
	b.brokHead = (b.brokHead + 1) % ringCap
	b.brokCount--
	if b.brokCount > 0 {
		b.brokBaseSeq = b.brokRing[b.brokHead].Seq - 1
	} else {
		b.brokBaseSeq = evicted.Seq
	}
}

// makeRoomLocked drops the oldest events so that one of the given size fits. Those no Broker has
// read yet are only dropped when the buffer cannot grow any more. The caller holds brokMu.
func (b *brokLog) makeRoomLocked(size int64) {
	kept, keptBytes := min(keptBroks, b.brokCap), min(keptBrokBytes, b.maxBrokBytes)
	for b.brokCount > 0 {
		read := b.brokRing[b.brokHead].Seq <= b.brokReadSeq
		full := b.brokCount >= b.brokCap || b.brokBytes+size > b.maxBrokBytes
		if !full && (!read || b.brokCount < kept && b.brokBytes+size <= keptBytes) {
			break
		}
		b.evictOldestLocked()
	}
	if ringCap := len(b.brokRing); ringCap > keptBroks && b.brokCount <= ringCap/4 {
		b.resizeRingLocked(ringCap / 2)
	}
}

// resizeRingLocked moves the events to a ring of the given capacity, which must hold them all.
func (b *brokLog) resizeRingLocked(capacity int) {
	next := make([]domain.Brok, capacity)
	n := copy(next, b.brokRing[b.brokHead:min(b.brokHead+b.brokCount, len(b.brokRing))])
	copy(next[n:], b.brokRing[:b.brokCount-n])
	b.brokRing, b.brokHead = next, 0
}

// appendBrokLocked numbers and stores an incremental event, enforcing both count and byte budgets.
// The caller holds brokMu.
func (b *brokLog) appendBrokLocked(brok domain.Brok) {
	b.brokSeq++
	brok.Seq = b.brokSeq
	if b.brokCap <= 0 {
		b.brokCap = defaultMaxBroks
	}
	if b.brokRing == nil {
		b.brokRing = make([]domain.Brok, min(initialBrokRingCap, b.brokCap))
		b.brokHead = 0
		b.brokCount = 0
	}
	sz := brokApproxBytes(brok)
	b.makeRoomLocked(sz)
	if b.brokCount >= len(b.brokRing) {
		b.resizeRingLocked(min(len(b.brokRing)*2, b.brokCap))
	}
	b.brokRing[(b.brokHead+b.brokCount)%len(b.brokRing)] = brok
	b.brokCount++
	b.brokBytes += sz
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
// commits in exact causal order, appends into brokRing under brokMu, and updates
// lastBrokLong metadata ONLY after the brok is actually committed to brokRing.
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
			// or pinning a giant BrokInitialSync blob in brokRing or blocking lastBrokDone.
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

// emitDirectBrok marshals outside all locks and commits directly to brokRing (used by benchmarks).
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

// FetchBroks returns broks strictly after seq in O(log N + returned) time using brokMu (without
// blocking on d.mu in the steady-state path). When after == 0 or behind syncResetSeq/brokBaseSeq,
// it serves a clean point-in-time BrokInitialSync snapshot directly without pinning snapshots in brokRing.
func (d *Daemon) FetchBroks(after uint64, limit int) rpc.BrokBatchResponse {
	leaderEpoch := d.leaderEpoch.Load()
	schedEpoch := d.schedulerEpoch.Load()
	draining := d.draining.Load()

	if !d.activeAtomic.Load() && !draining {
		return rpc.BrokBatchResponse{
			Draining:       false,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
	}

	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}

	// Clean initial sync for fresh or restarted Brokers (after == 0): never replay old
	// append-only perfdata/history/notification broks from the ring buffer.
	if after == 0 {
		resp := d.buildInitialSyncBatch()
		if resp.LastSeq > 0 {
			d.recordFetchedSeq(resp.LastSeq)
		}
		return resp
	}

	d.brokMu.Lock()
	if after <= d.brokSeq {
		d.brokReadSeq = max(d.brokReadSeq, after)
	}
	if after < d.brokBaseSeq || after > d.brokSeq {
		// The Broker fell behind the bounded buffer, or last read another process.
		d.brokMu.Unlock()
		resp := d.buildInitialSyncBatch()
		if resp.LastSeq > 0 {
			d.recordFetchedSeq(resp.LastSeq)
		}
		return resp
	}
	if after < d.syncResetSeq {
		// A config reload/rebalance occurred after the Broker's cursor: build a fresh
		// point-in-time InitialSync snapshot plus any append-only broks emitted since after.
		d.brokMu.Unlock()
		resp := d.buildInitialSyncBatchWithAppendOnly(after, limit)
		if resp.LastSeq > 0 {
			d.recordFetchedSeq(resp.LastSeq)
		}
		return resp
	}
	if d.brokCount == 0 || after >= d.brokSeq {
		lastSeq := d.brokSeq
		d.brokMu.Unlock()
		d.recordFetchedSeq(lastSeq)
		return rpc.BrokBatchResponse{
			LastSeq:        lastSeq,
			Draining:       draining,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
	}
	ringCap := len(d.brokRing)
	startOffset := sort.Search(d.brokCount, func(i int) bool {
		return d.brokRing[(d.brokHead+i)%ringCap].Seq > after
	})
	if startOffset >= d.brokCount {
		lastSeq := d.brokSeq
		d.brokMu.Unlock()
		d.recordFetchedSeq(lastSeq)
		return rpc.BrokBatchResponse{
			LastSeq:        lastSeq,
			Draining:       draining,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
	}
	avail := min(d.brokCount-startOffset, limit)
	out := make([]domain.Brok, avail)
	for i := range avail {
		out[i] = d.brokRing[(d.brokHead+startOffset+i)%ringCap]
	}
	lastSeq := d.brokSeq
	d.brokMu.Unlock()

	if len(out) > 0 {
		d.recordFetchedSeq(out[len(out)-1].Seq)
	} else {
		d.recordFetchedSeq(lastSeq)
	}

	return rpc.BrokBatchResponse{
		Broks:          out,
		LastSeq:        lastSeq,
		Draining:       draining,
		LeaderEpoch:    leaderEpoch,
		SchedulerEpoch: schedEpoch,
	}
}

// FetchBroksColdStart returns early append-only broks (notifications, state history, perfdata)
// still retained in the ring buffer with Seq <= LastSeq, followed by the clean BrokInitialSync
// snapshot at LastSeq. Used only on a Broker's first sync against an empty brok cursor so early
// cold-start events emitted before the first poll are not silently skipped.
func (d *Daemon) FetchBroksColdStart(limit int) rpc.BrokBatchResponse {
	resp := d.buildInitialSyncBatchWithAppendOnly(0, limit)
	if resp.LastSeq > 0 {
		d.recordFetchedSeq(resp.LastSeq)
	}
	return resp
}

func (d *Daemon) buildInitialSyncBatchWithAppendOnly(after uint64, limit int) rpc.BrokBatchResponse {
	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}
	initResp := d.buildInitialSyncBatch()
	if len(initResp.Broks) != 1 || initResp.Broks[0].Type != domain.BrokInitialSync {
		return initResp
	}
	maxEarly := limit - 1
	if maxEarly <= 0 {
		return initResp
	}
	d.brokMu.Lock()
	var early []domain.Brok
	if d.brokCount > 0 && len(d.brokRing) > 0 {
		ringCap := len(d.brokRing)
		start := 0
		if after > 0 {
			start = sort.Search(d.brokCount, func(i int) bool {
				return d.brokRing[(d.brokHead+i)%ringCap].Seq > after
			})
		}
		for i := start; i < d.brokCount; i++ {
			b := d.brokRing[(d.brokHead+i)%ringCap]
			if b.Seq > initResp.LastSeq {
				break
			}
			switch b.Type {
			case domain.BrokNotification, domain.BrokStateHistory, domain.BrokPerfdata, domain.BrokExternalCommand:
				early = append(early, b)
			default:
			}
		}
	}
	d.brokMu.Unlock()
	if len(early) > maxEarly {
		early = early[len(early)-maxEarly:]
	}
	if len(early) > 0 {
		combined := make([]domain.Brok, 0, len(early)+1)
		combined = append(combined, early...)
		combined = append(combined, initResp.Broks[0])
		initResp.Broks = combined
	}
	return initResp
}

// buildInitialSyncBatch snapshots live state under d.mu, marshals completely outside all locks
// WITHOUT inserting a blocking barrier into lastBrokDone, and reads the exact linearizable
// brokSeq emitted by the last commit included in the snapshot.
func (d *Daemon) buildInitialSyncBatch() rpc.BrokBatchResponse {
	draining := d.draining.Load()
	// While running in degraded check-only mode before Broker retention hydration succeeds,
	// refuse to emit a destructive BrokInitialSync that would overwrite persisted DB state
	// (downtimes, acks, comments, retained states) with PENDING defaults.
	if d.needsHydrationAtomic.Load() {
		return rpc.BrokBatchResponse{
			LastSeq:        d.lastBrokSeq(),
			Draining:       draining,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
		}
	}
	d.mu.Lock()
	if !d.active && !d.draining.Load() {
		d.mu.Unlock()
		return rpc.BrokBatchResponse{
			Draining:       false,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
		}
	}
	if d.needsHydration {
		seq := d.lastBrokSeq()
		d.mu.Unlock()
		return rpc.BrokBatchResponse{
			LastSeq:        seq,
			Draining:       draining,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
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
	raw, err := json.Marshal(initJob.payload)
	var seq uint64
	if prev != nil {
		<-prev.done
		seq = prev.endSeq
	} else {
		seq = baseSeq
	}

	if !d.activeAtomic.Load() && !d.draining.Load() {
		return rpc.BrokBatchResponse{
			Draining:       false,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
		}
	}
	if err != nil {
		d.logger.Error("failed to marshal initial sync brok", "err", err)
		return rpc.BrokBatchResponse{
			LastSeq:        seq,
			Draining:       draining,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
		}
	}
	if len(initJob.payload.Hosts) == 0 && len(initJob.payload.Services) == 0 && d.bufferEmpty() {
		// Nothing was assigned yet: an empty snapshot would only erase what the Broker knows.
		return rpc.BrokBatchResponse{
			Draining:       draining,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
		}
	}

	syncBrok := domain.Brok{
		Seq:       seq,
		Type:      domain.BrokInitialSync,
		Timestamp: now,
		Source:    d.opts.Name,
		Payload:   raw,
	}
	return rpc.BrokBatchResponse{
		Broks:          []domain.Brok{syncBrok},
		LastSeq:        seq,
		Reset:          true,
		Draining:       draining,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	}
}
