// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// brokStream is the bounded buffer of events Brokers read. It has its own lock, never taken
// together with another one, so serving Brokers does not slow checks down.
//
// Sequence numbers only ever grow, even across restarts: a Broker remembers the last one it
// processed and ignores what comes before.
type brokStream struct {
	brokMu      sync.Mutex
	brokSeq     uint64
	brokRing    []domain.Brok
	brokHead    int
	brokCount   int
	brokBaseSeq uint64 // number of the last event dropped from the buffer
	brokCap     int
}

// newBrokStream numbers events from the current time in microseconds. A process would have to
// emit more than a million events per second for its successor to start below it.
func newBrokStream(capacity int, now time.Time) brokStream {
	first := uint64(max(now.UnixMicro(), 0))
	return brokStream{brokCap: capacity, brokRing: make([]domain.Brok, capacity), brokSeq: first, brokBaseSeq: first}
}

func (b *brokStream) lastBrokSeq() uint64 {
	b.brokMu.Lock()
	defer b.brokMu.Unlock()
	return b.brokSeq
}

func (b *brokStream) bufferEmpty() bool {
	b.brokMu.Lock()
	defer b.brokMu.Unlock()
	return b.brokCount == 0
}

// clearBrokRing drops the buffered events and keeps the numbering.
func (b *brokStream) clearBrokRing() {
	b.brokMu.Lock()
	b.brokRing = nil
	b.brokHead = 0
	b.brokCount = 0
	b.brokBaseSeq = b.brokSeq
	b.brokMu.Unlock()
}

// appendBrokLocked numbers and stores an event. The caller holds brokMu.
func (b *brokStream) appendBrokLocked(brok domain.Brok) {
	b.brokSeq++
	brok.Seq = b.brokSeq
	if b.brokRing == nil {
		b.brokRing = make([]domain.Brok, b.brokCap)
	}
	ringCap := len(b.brokRing)
	if b.brokCount < ringCap {
		b.brokRing[(b.brokHead+b.brokCount)%ringCap] = brok
		b.brokCount++
		return
	}
	b.brokRing[b.brokHead] = brok
	b.brokHead = (b.brokHead + 1) % ringCap
	b.brokBaseSeq = b.brokRing[b.brokHead].Seq - 1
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
	items []pendingBrok
	prev  *brokSlot
	slot  *brokSlot
	gen   uint64
}

// beginBrokCommitLocked reserves a causal commit slot while holding d.mu.
// The caller MUST invoke finishBrokCommit AFTER releasing d.mu.
func (d *Daemon) beginBrokCommitLocked(items []pendingBrok) brokCommit {
	if len(items) == 0 {
		return brokCommit{}
	}
	slot := &brokSlot{done: make(chan struct{})}
	prev := d.lastBrokDone
	d.lastBrokDone = slot
	return brokCommit{items: items, prev: prev, slot: slot, gen: d.activeGen.Load()}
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
	if len(marshaled) > 0 && d.activeGen.Load() == c.gen && (d.activeAtomic.Load() || d.draining.Load()) {
		d.brokMu.Lock()
		for i := range marshaled {
			d.appendBrokLocked(marshaled[i])
		}
		endSeq = d.brokSeq
		d.brokMu.Unlock()
		d.statBroksEmitted.Add(int64(len(marshaled)))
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

// FetchBroks returns broks strictly after seq in O(returned) time using brokMu (without blocking
// on d.mu in the steady-state path). When after == 0, it returns a clean BrokInitialSync snapshot
// with Reset=true and LastSeq=d.brokSeq without replaying historical append-only broks.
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
		return d.buildInitialSyncBatch()
	}

	d.brokMu.Lock()
	if after < d.brokBaseSeq || after > d.brokSeq {
		// The Broker fell behind the bounded buffer, or last read another process.
		d.brokMu.Unlock()
		return d.buildInitialSyncBatch()
	}
	if d.brokCount == 0 || after >= d.brokSeq {
		lastSeq := d.brokSeq
		d.brokMu.Unlock()
		return rpc.BrokBatchResponse{
			LastSeq:        lastSeq,
			Draining:       draining,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
	}
	startOffset := 0
	if after > d.brokBaseSeq {
		startOffset = int(after - d.brokBaseSeq)
	}
	if startOffset >= d.brokCount {
		lastSeq := d.brokSeq
		d.brokMu.Unlock()
		return rpc.BrokBatchResponse{
			LastSeq:        lastSeq,
			Draining:       draining,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
	}
	avail := d.brokCount - startOffset
	if avail > limit {
		avail = limit
	}
	out := make([]domain.Brok, avail)
	ringCap := len(d.brokRing)
	for i := range avail {
		out[i] = d.brokRing[(d.brokHead+startOffset+i)%ringCap]
	}
	lastSeq := d.brokSeq
	d.brokMu.Unlock()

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
		for i := range d.brokCount {
			b := d.brokRing[(d.brokHead+i)%ringCap]
			if b.Seq > initResp.LastSeq {
				break
			}
			switch b.Type {
			case domain.BrokNotification, domain.BrokStateHistory, domain.BrokPerfdata:
				early = append(early, b)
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
	d.mu.Lock()
	if !d.active && !d.draining.Load() {
		d.mu.Unlock()
		return rpc.BrokBatchResponse{
			Draining:       false,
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
