// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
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
	typ     domain.BrokType
	ts      time.Time
	payload any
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
// commits in exact causal order, and appends into brokRing under brokMu.
func (d *Daemon) finishBrokCommit(c brokCommit) {
	if c.slot == nil {
		return
	}

	marshaled := make([]domain.Brok, 0, len(c.items))
	for _, item := range c.items {
		raw, err := json.Marshal(item.payload)
		if err != nil {
			d.logger.Error("failed to marshal brok payload", "type", item.typ, "err", err)
			continue
		}
		marshaled = append(marshaled, domain.Brok{
			Type:      item.typ,
			Timestamp: item.ts,
			Source:    d.opts.Name,
			Payload:   raw,
		})
	}

	var endSeq uint64
	if c.prev != nil {
		<-c.prev.done
		endSeq = c.prev.endSeq
	}
	if len(marshaled) > 0 && d.activeGen.Load() == c.gen && (d.activeAtomic.Load() || d.draining.Load()) {
		d.brokMu.Lock()
		for i := range marshaled {
			d.appendBrokLocked(marshaled[i])
		}
		endSeq = d.brokSeq
		d.brokMu.Unlock()
		d.statBroksEmitted.Add(int64(len(marshaled)))
	} else if c.prev == nil {
		endSeq = d.lastBrokSeq()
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

func (d *Daemon) buildInitialSyncPayloadLocked() domain.InitialSyncPayload {
	payload := domain.InitialSyncPayload{
		SchedulerName:    d.opts.Name,
		Hosts:            make([]domain.HostStatus, 0, len(d.hosts)),
		Services:         make([]domain.ServiceStatus, 0, len(d.svcs)),
		Downtimes:        make([]domain.Downtime, 0, len(d.downtimes)),
		Acknowledgements: make([]domain.Acknowledgement, 0, len(d.acks)),
		Comments:         make([]domain.Comment, 0, len(d.comments)),
		ContactDowntimes: make([]domain.ContactDowntime, 0, len(d.contactDowntimes)),
	}
	for _, h := range d.hosts {
		payload.Hosts = append(payload.Hosts, *h.Clone())
	}
	for _, s := range d.svcs {
		payload.Services = append(payload.Services, *s.Clone())
	}
	for _, dt := range d.downtimes {
		payload.Downtimes = append(payload.Downtimes, dt)
	}
	for _, a := range d.acks {
		payload.Acknowledgements = append(payload.Acknowledgements, a)
	}
	for _, c := range d.comments {
		payload.Comments = append(payload.Comments, c)
	}
	for _, cd := range d.contactDowntimes {
		payload.ContactDowntimes = append(payload.ContactDowntimes, cd)
	}
	return payload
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
	payload := d.buildInitialSyncPayloadLocked()
	prev := d.lastBrokDone
	var baseSeq uint64
	if prev == nil {
		baseSeq = d.lastBrokSeq()
	}
	d.mu.Unlock()

	raw, err := json.Marshal(payload)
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
	if len(payload.Hosts) == 0 && len(payload.Services) == 0 && d.bufferEmpty() {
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
