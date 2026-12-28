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

	ch := make(chan StreamEvent, 256)
	if d.subsClosed {
		close(ch)
		return ch, func() {}
	}
	d.subscribers[ch] = struct{}{}
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			d.subMu.Lock()
			if _, ok := d.subscribers[ch]; ok {
				delete(d.subscribers, ch)
				close(ch)
			}
			d.subMu.Unlock()
		})
	}
}

// closeAllSubscribers closes every active SSE subscriber channel cleanly and prevents
// subsequent Subscribe calls from leaving dangling open channels or causing double-close panics.
func (d *Daemon) closeAllSubscribers() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.subsClosed = true
	for ch := range d.subscribers {
		delete(d.subscribers, ch)
		close(ch)
	}
}

func (d *Daemon) isStopped() bool {
	d.subMu.RLock()
	defer d.subMu.RUnlock()
	return d.subsClosed
}

func (d *Daemon) fanoutLocal(ev StreamEvent) {
	d.subMu.RLock()
	defer d.subMu.RUnlock()
	if d.subsClosed {
		return
	}
	for ch := range d.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop for slow consumers rather than blocking Broker ingestion.
		}
	}
}

// publish fans out ev immediately to local SSE subscribers (all brok types) and
// asynchronously enqueues eligible events onto the bounded EventBus coalescing queue.
// Raw perfdata and initial sync snapshots are excluded from pg_notify EventBus fan-out.
func (d *Daemon) publish(ev StreamEvent) {
	d.fanoutLocal(ev)
	if d.store == nil {
		return
	}
	if ev.Type == string(domain.BrokPerfdata) || ev.Type == string(domain.BrokInitialSync) {
		return
	}
	select {
	case d.busQueue <- ev:
	default:
		// Never block brok ingestion when EventBus queue is saturated.
		d.busDropped.Add(1)
	}
}

// runEventBusPublisher drains d.busQueue in the background and coalesces events into
// bounded JSON batch envelopes (< 7000 bytes) so pg_notify round-trips never block ingestion.
func (d *Daemon) runEventBusPublisher(ctx context.Context) {
	originJSON, err := json.Marshal(d.instanceID)
	if err != nil {
		return
	}
	header := []byte(fmt.Sprintf(`{"origin":%s,"events":[`, originJSON))
	footer := []byte(`]}`)
	baseSize := len(header) + len(footer)

	ticker := time.NewTicker(eventBusFlushInterval)
	defer ticker.Stop()

	var batch [][]byte
	batchSize := baseSize

	flush := func() {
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
			d.logger.Debug("event bus batch publish skipped", "bytes", len(payload), "err", pubErr)
		}
	}

	enqueue := func(ev StreamEvent) {
		evBytes, marshalErr := json.Marshal(ev)
		if marshalErr != nil {
			return
		}
		if baseSize+len(evBytes) >= maxBusNotifyBytes {
			d.logger.Debug("event bus skipping oversized event", "type", ev.Type, "bytes", len(evBytes))
			return
		}
		added := len(evBytes)
		if len(batch) > 0 {
			added++ // comma separator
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
			// Greedily coalesce any queued burst events into full batches before waiting.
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
			}
		case <-ticker.C:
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
