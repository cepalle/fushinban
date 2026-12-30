// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	eventBusQueueCap       = 1024
	maxBusNotifyBytes      = 7000 // safely below PostgreSQL's 8000-byte NOTIFY payload limit
	eventBusFlushInterval  = 10 * time.Millisecond
	eventBusMaxBatchEvents = 128
	eventBusPublishTimeout = 2 * time.Second
)

// StreamEvent is pushed to SSE subscribers in real time.
type StreamEvent = domain.StreamEvent

type busEventEnvelope struct {
	Origin string      `json:"origin"`
	Event  StreamEvent `json:"event"`
}

type busBatchEnvelope struct {
	Origin string        `json:"origin"`
	Events []StreamEvent `json:"events"`
}

// busIncomingEnvelope decodes both legacy single-event envelopes and coalesced batch envelopes.
type busIncomingEnvelope struct {
	Origin string        `json:"origin"`
	Event  *StreamEvent  `json:"event,omitempty"`
	Events []StreamEvent `json:"events,omitempty"`
}

// Subscribe registers a live SSE event stream channel. Call the returned cancel func when done.
// If the Broker has already shut down, Subscribe returns an already-closed channel and a no-op cancel.
func (d *Daemon) Subscribe() (<-chan StreamEvent, func()) {
	d.subMu.Lock()
	defer d.subMu.Unlock()

	ch := make(chan StreamEvent, 1024)
	if d.subsClosed {
		close(ch)
		return ch, func() {}
	}
	d.subscribers[ch] = struct{}{}
	d.subCount.Add(1)
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			d.subMu.Lock()
			if _, ok := d.subscribers[ch]; ok {
				delete(d.subscribers, ch)
				d.subCount.Add(-1)
				close(ch)
			}
			d.subMu.Unlock()
		})
	}
}

func (d *Daemon) closeAllSubscribers() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.subsClosed = true
	for ch := range d.subscribers {
		delete(d.subscribers, ch)
		close(ch)
	}
	d.subCount.Store(0)
}

func (d *Daemon) isStopped() bool {
	d.subMu.RLock()
	defer d.subMu.RUnlock()
	return d.subsClosed
}

func (d *Daemon) fanoutLocal(ev StreamEvent) {
	if d.subCount.Load() == 0 {
		return
	}
	d.subMu.RLock()
	if d.subsClosed {
		d.subMu.RUnlock()
		return
	}
	var overflowed []chan StreamEvent
	for ch := range d.subscribers {
		select {
		case ch <- ev:
		default:
			d.localSSEDropped.Add(1)
			overflowed = append(overflowed, ch)
		}
	}
	d.subMu.RUnlock()
	if len(overflowed) == 0 {
		return
	}
	// Evict and close overflowing slow subscriber channels cleanly so upstream SSE
	// consumers (e.g. api.sseHub.onUpstreamClosed) mark a subscription gap and
	// trigger a resync instead of silently losing state events.
	d.subMu.Lock()
	for _, ch := range overflowed {
		if _, ok := d.subscribers[ch]; ok {
			delete(d.subscribers, ch)
			d.subCount.Add(-1)
			close(ch)
		}
	}
	d.subMu.Unlock()
}

// publish fans out ev immediately to local SSE subscribers and asynchronously
// enqueues eligible events onto the bounded EventBus coalescing queue.
// BrokPerfdata is consistently omitted from both local SSE and EventBus across
// all Brokers so HA Brokers deliver identical streams and perfdata bursts never
// evict state events or overflow subscriber channels.
// BrokInitialSync replaces ev.Data with a compact marker before local SSE fanout
// (keeping Type=BrokInitialSync) and emits a compact resync_object marker to peer
// Brokers instead of forwarding the full snapshot.
// When the queue overflows, a resync_object marker is scheduled so peer Brokers can resync.
func (d *Daemon) publish(ev StreamEvent) {
	if ev.Type == string(domain.BrokPerfdata) {
		return
	}
	isInitialSync := ev.Type == string(domain.BrokInitialSync)
	if isInitialSync {
		resyncData, marshalErr := json.Marshal(map[string]any{
			"origin": d.instanceID,
			"reason": "initial_sync",
		})
		if marshalErr != nil {
			resyncData = []byte(`{"reason":"initial_sync"}`)
		}
		ev.Data = resyncData
	}
	d.fanoutLocal(ev)
	if d.store == nil {
		return
	}
	if isInitialSync {
		ev = StreamEvent{
			Type:      "resync_object",
			Source:    ev.Source,
			Timestamp: ev.Timestamp,
			Data:      ev.Data,
		}
	}
	select {
	case d.busQueue <- ev:
	default:
		d.busDropped.Add(1)
		d.busResyncNeeded.Store(true)
	}
}

// runEventBusPublisher drains d.busQueue in the background using an event-driven
// flush timer (zero idle CPU wakeups) and emits resync_object after queue overflow.
func (d *Daemon) runEventBusPublisher(ctx context.Context) {
	originJSON, err := json.Marshal(d.instanceID)
	if err != nil {
		return
	}
	header := []byte(fmt.Sprintf(`{"origin":%s,"events":[`, originJSON))
	footer := []byte(`]}`)
	baseSize := len(header) + len(footer)

	var (
		batch      [][]byte
		batchSize  = baseSize
		flushTimer *time.Timer
		flushCh    <-chan time.Time
	)

	stopTimer := func() {
		if flushTimer != nil {
			if !flushTimer.Stop() {
				select {
				case <-flushTimer.C:
				default:
				}
			}
			flushCh = nil
		}
	}
	defer stopTimer()

	armTimer := func() {
		if flushTimer == nil {
			flushTimer = time.NewTimer(eventBusFlushInterval)
		} else {
			if !flushTimer.Stop() {
				select {
				case <-flushTimer.C:
				default:
				}
			}
			flushTimer.Reset(eventBusFlushInterval)
		}
		flushCh = flushTimer.C
	}

	flush := func() {
		stopTimer()
		resyncTriggered := d.busResyncNeeded.Swap(false)
		if resyncTriggered {
			resyncData, marshalErr := json.Marshal(map[string]any{
				"origin":  d.instanceID,
				"dropped": d.busDropped.Load(),
				"reason":  "event_bus_queue_overflow",
			})
			if marshalErr != nil {
				d.logger.Warn("event bus resync marshal failed", "err", marshalErr)
				resyncData = []byte(`{"reason":"event_bus_queue_overflow"}`)
			}
			resyncEv := StreamEvent{
				Type:      "resync_object",
				Source:    d.opts.Name,
				Timestamp: d.clk.Now(),
				Data:      resyncData,
			}
			if raw, mErr := json.Marshal(resyncEv); mErr == nil && baseSize+len(raw) < maxBusNotifyBytes {
				if len(batch) > 0 && batchSize+1+len(raw) >= maxBusNotifyBytes {
					payload := assembleBusBatch(header, batch, footer, batchSize)
					batch = batch[:0]
					batchSize = baseSize
					pubCtx, cancel := context.WithTimeout(ctx, eventBusPublishTimeout)
					pubErr := d.store.PublishEvent(pubCtx, payload)
					cancel()
					if pubErr != nil && ctx.Err() == nil {
						d.busDropped.Add(1)
						d.busResyncNeeded.Store(true)
						d.logger.Warn("event bus batch publish failed", "err", pubErr)
					}
				}
				if len(batch) > 0 {
					batchSize++
				}
				batch = append(batch, raw)
				batchSize += len(raw)
			} else {
				d.busResyncNeeded.Store(true)
			}
		}
		if len(batch) == 0 || ctx.Err() != nil {
			return
		}
		payload := assembleBusBatch(header, batch, footer, batchSize)
		batch = batch[:0]
		batchSize = baseSize

		pubCtx, cancel := context.WithTimeout(ctx, eventBusPublishTimeout)
		pubErr := d.store.PublishEvent(pubCtx, payload)
		cancel()
		if pubErr != nil && ctx.Err() == nil {
			d.busDropped.Add(1)
			d.busResyncNeeded.Store(true)
			d.logger.Debug("event bus batch publish skipped", "bytes", len(payload), "err", pubErr)
		}
	}

	enqueue := func(ev StreamEvent) {
		evBytes, marshalErr := json.Marshal(ev)
		if marshalErr != nil {
			return
		}
		if baseSize+len(evBytes) >= maxBusNotifyBytes {
			d.busDropped.Add(1)
			d.busResyncNeeded.Store(true)
			d.logger.Debug("event bus skipping oversized event; scheduling resync", "type", ev.Type, "bytes", len(evBytes))
			return
		}
		added := len(evBytes)
		if len(batch) > 0 {
			added++
		}
		if len(batch) > 0 && (batchSize+added >= maxBusNotifyBytes || len(batch) >= eventBusMaxBatchEvents) {
			flush()
			added = len(evBytes)
		}
		batch = append(batch, evBytes)
		batchSize += added
	}

	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-d.busQueue:
			enqueue(ev)
		drain:
			for len(batch) < eventBusMaxBatchEvents {
				if ctx.Err() != nil {
					return
				}
				select {
				case next := <-d.busQueue:
					enqueue(next)
				default:
					break drain
				}
			}
			if len(batch) >= eventBusMaxBatchEvents {
				flush()
			} else if (len(batch) > 0 || d.busResyncNeeded.Load()) && flushCh == nil {
				armTimer()
			}
		case <-flushCh:
			flush()
		}
	}
}

func assembleBusBatch(header []byte, items [][]byte, footer []byte, exactSize int) []byte {
	buf := make([]byte, 0, exactSize)
	buf = append(buf, header...)
	for i, item := range items {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, item...)
	}
	buf = append(buf, footer...)
	return buf
}

func (d *Daemon) runEventBusSubscriber(ctx context.Context) {
	for ctx.Err() == nil {
		err := d.store.SubscribeEvents(ctx, func(payload []byte) {
			var env busIncomingEnvelope
			if unmarshalErr := json.Unmarshal(payload, &env); unmarshalErr != nil {
				return
			}
			if env.Origin == "" || env.Origin == d.instanceID {
				return
			}
			if env.Event != nil {
				d.fanoutLocal(*env.Event)
			}
			for _, ev := range env.Events {
				d.fanoutLocal(ev)
			}
		})
		if err == nil || ctx.Err() != nil {
			return
		}
		d.logger.Warn("event bus subscription interrupted; retrying", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
