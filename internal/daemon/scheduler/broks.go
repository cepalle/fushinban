// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

type pendingBrok struct {
	typ     domain.BrokType
	ts      time.Time
	payload any
}

type brokCommit struct {
	items []pendingBrok
	prev  <-chan struct{}
	done  chan struct{}
}

// beginBrokCommitLocked reserves a causal commit slot while holding d.mu.
// The caller MUST invoke finishBrokCommit AFTER releasing d.mu.
func (d *Daemon) beginBrokCommitLocked(items []pendingBrok) brokCommit {
	if len(items) == 0 {
		return brokCommit{}
	}
	done := make(chan struct{})
	prev := d.lastBrokDone
	d.lastBrokDone = done
	return brokCommit{items: items, prev: prev, done: done}
}

// beginBrokBarrierLocked reserves an ordering barrier without appending broks,
// ensuring FetchBroks(0) captures a strictly linearizable brokSeq for its snapshot.
func (d *Daemon) beginBrokBarrierLocked() brokCommit {
	done := make(chan struct{})
	prev := d.lastBrokDone
	d.lastBrokDone = done
	return brokCommit{prev: prev, done: done}
}

// finishBrokCommit marshals JSON completely outside all locks, waits for prior
// commits in exact causal order, and appends into brokRing under brokMu.
func (d *Daemon) finishBrokCommit(c brokCommit) {
	if c.done == nil {
		return
	}
	defer close(c.done)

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

	if c.prev != nil {
		<-c.prev
	}
	if len(marshaled) == 0 {
		return
	}

	d.brokMu.Lock()
	for i := range marshaled {
		d.brokSeq++
		marshaled[i].Seq = d.brokSeq
		d.appendBrokRingLocked(marshaled[i])
	}
	d.brokMu.Unlock()
	d.statBroksEmitted.Add(int64(len(marshaled)))
}

// emitDirectBrok marshals outside all locks and commits directly to brokRing (used by benchmarks).
func (d *Daemon) emitDirectBrok(typ domain.BrokType, ts time.Time, payload any) uint64 {
	raw, err := json.Marshal(payload)
	if err != nil {
		d.logger.Error("failed to marshal brok payload", "type", typ, "err", err)
		return 0
	}
	d.brokMu.Lock()
	d.brokSeq++
	seq := d.brokSeq
	d.appendBrokRingLocked(domain.Brok{
		Seq:       seq,
		Type:      typ,
		Timestamp: ts,
		Source:    d.opts.Name,
		Payload:   raw,
	})
	d.brokMu.Unlock()
	d.statBroksEmitted.Add(1)
	return seq
}

func (d *Daemon) appendBrokRingLocked(b domain.Brok) {
	ringCap := len(d.brokRing)
	if ringCap == 0 {
		ringCap = defaultMaxBroks
		d.brokRing = make([]domain.Brok, ringCap)
	}
	if d.brokCount < ringCap {
		idx := (d.brokHead + d.brokCount) % ringCap
		d.brokRing[idx] = b
		d.brokCount++
	} else {
		d.brokRing[d.brokHead] = b
		d.brokHead = (d.brokHead + 1) % ringCap
		d.brokBaseSeq = d.brokRing[d.brokHead].Seq - 1
	}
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
		d.brokMu.Lock()
		seq := d.brokSeq
		d.brokMu.Unlock()
		if after > 0 && seq == 0 {
			return rpc.BrokBatchResponse{
				Reset:          true,
				LastSeq:        0,
				Draining:       false,
				LeaderEpoch:    leaderEpoch,
				SchedulerEpoch: schedEpoch,
			}
		}
		return rpc.BrokBatchResponse{
			LastSeq:        0,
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
		return d.buildInitialSyncBatch(false)
	}

	d.brokMu.Lock()
	if d.brokSeq == 0 {
		d.brokMu.Unlock()
		return rpc.BrokBatchResponse{
			Reset:          true,
			LastSeq:        0,
			Draining:       draining,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
	}
	if after < d.brokBaseSeq || after > d.brokSeq {
		// Slow broker fell behind bounded ring buffer, or scheduler restarted with lower brokSeq.
		d.brokMu.Unlock()
		return d.buildInitialSyncBatch(true)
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

// buildInitialSyncBatch snapshots live state under d.mu, marshals completely outside all locks,
// and captures a linearizable sequence number via the brok commit barrier.
func (d *Daemon) buildInitialSyncBatch(appendToRing bool) rpc.BrokBatchResponse {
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
	barrier := d.beginBrokBarrierLocked()
	d.mu.Unlock()
	defer close(barrier.done)

	raw, err := json.Marshal(payload)
	if barrier.prev != nil {
		<-barrier.prev
	}

	var seq uint64
	d.brokMu.Lock()
	if err == nil {
		if appendToRing {
			d.brokSeq++
			seq = d.brokSeq
			d.appendBrokRingLocked(domain.Brok{
				Seq:       seq,
				Type:      domain.BrokInitialSync,
				Timestamp: now,
				Source:    d.opts.Name,
				Payload:   raw,
			})
		} else {
			seq = d.brokSeq
		}
	} else {
		seq = d.brokSeq
	}
	d.brokMu.Unlock()

	if err != nil {
		d.logger.Error("failed to marshal initial sync brok", "err", err)
		return rpc.BrokBatchResponse{
			LastSeq:        seq,
			Draining:       draining,
			LeaderEpoch:    d.leaderEpoch.Load(),
			SchedulerEpoch: d.schedulerEpoch.Load(),
		}
	}
	if appendToRing {
		d.statBroksEmitted.Add(1)
	}
	if seq == 0 && len(payload.Hosts) == 0 && len(payload.Services) == 0 {
		return rpc.BrokBatchResponse{
			LastSeq:        0,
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
