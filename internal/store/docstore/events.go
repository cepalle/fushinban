// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

const (
	eventPoll = 500 * time.Millisecond
	// eventOverlap is read again each time: a transaction may be committed after a later one.
	eventOverlap = 5 * time.Second
	eventLife    = time.Minute
	eventPrune   = 100
	maxEventSize = 7500
)

type eventDoc struct {
	Sender  string          `json:"sender"`
	Payload json.RawMessage `json:"payload"`
}

// eventBus tells the web consoles what happened. Within the process it is immediate. The other
// Brokers read a table that several machines share.
type eventBus struct {
	sender string
	local  *memory.Store
	ctx    context.Context //nolint:containedctx // the life of the store
	stop   context.CancelFunc
	done   sync.WaitGroup

	mu        sync.Mutex
	published int
	polling   bool
}

func (b *eventBus) init(sender string) {
	b.sender = sender
	b.local = memory.NewWithOptions(memory.Options{DisableOutputCodec: true})
	b.ctx, b.stop = context.WithCancel(context.Background())
}

func (b *eventBus) close() {
	b.stop()
	b.done.Wait()
	b.local.Close()
}

// PublishEvent implements store.EventBus.
func (s *Store) PublishEvent(ctx context.Context, payload []byte) error {
	if err := s.bus.local.PublishEvent(ctx, payload); err != nil || len(payload) == 0 || !s.eng.Shared() {
		return err
	}
	if len(payload) > maxEventSize || !json.Valid(payload) {
		payload = store.CompactOversizedEnvelope(payload)
	}
	b := &s.bus
	b.mu.Lock()
	b.published++
	number := b.published
	b.mu.Unlock()
	return s.update(ctx, "", func(u *unit) error {
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		if number%eventPrune == 0 {
			if _, err := u.DeleteRange(ctx, eventTable, Range{From: eventKey(minKeyTime, ""), To: eventKey(now.Add(-eventLife), ""), Limit: pruneBatch}); err != nil {
				return err
			}
		}
		return putJSON(u, eventTable, eventKey(now, s.bus.sender+be64(uint64(number))), "", eventDoc{s.bus.sender, payload}) //nolint:gosec // a count
	})
}

func eventKey(at time.Time, id string) string { return timeKey(at) + hashKey(id) }

// SubscribeEvents implements store.EventBus.
func (s *Store) SubscribeEvents(ctx context.Context, handler func(payload []byte)) error {
	b := &s.bus
	b.mu.Lock()
	if s.eng.Shared() && !b.polling && b.ctx.Err() == nil {
		b.polling = true
		b.done.Go(s.pollEvents)
	}
	b.mu.Unlock()
	return b.local.SubscribeEvents(ctx, handler)
}

// pollEvents gives the subscribers of the process what the others publish.
func (s *Store) pollEvents() {
	b := &s.bus
	// Everything before is known, and what is after is new unless it is in seen.
	var since, start time.Time
	seen := make(map[string]time.Time)
	lost := false
	for ticker := time.NewTicker(eventPoll); ; {
		select {
		case <-b.ctx.Done():
			ticker.Stop()
			return
		case <-ticker.C:
		}
		if since.IsZero() {
			now, err := s.databaseTime(b.ctx)
			if err != nil {
				continue
			}
			since = now
			start = now
		}
		var docs []Doc
		err := each(b.ctx, s.eng, eventTable, Range{From: eventKey(since.Add(-eventOverlap), ""), To: eventKey(maxKeyTime, "")}, func(d Doc) (bool, error) {
			docs = append(docs, d)
			return true, nil
		})
		if err != nil {
			if !lost && b.ctx.Err() == nil {
				slog.Warn("cannot read the events of the other Brokers", "err", err)
			}
			lost = true
			continue
		}
		if lost {
			lost = false
			_ = b.local.PublishEvent(b.ctx, store.SyntheticResyncEnvelope("local_reconnect", "listener_reconnected")) //nolint:errcheck // in memory, only fails once closed
		}
		s.deliver(docs, start, seen)
		for _, d := range docs {
			if at := readTimeKey(d.Key[:8]); at.After(since) {
				since = at
			}
		}
		for key, at := range seen {
			if at.Before(since.Add(-2 * eventOverlap)) {
				delete(seen, key)
			}
		}
	}
}

// deliver publishes the events that others sent after start and that are not in seen.
func (s *Store) deliver(docs []Doc, start time.Time, seen map[string]time.Time) {
	for _, d := range docs {
		if _, known := seen[d.Key]; known {
			continue
		}
		at := readTimeKey(d.Key[:8])
		seen[d.Key] = at
		e, err := decode[eventDoc](eventTable, d.Body)
		if err != nil || e.Sender == s.bus.sender || at.Before(start) {
			continue
		}
		_ = s.bus.local.PublishEvent(s.bus.ctx, e.Payload) //nolint:errcheck // in memory, only fails once closed
	}
}

func (s *Store) databaseTime(ctx context.Context) (now time.Time, err error) {
	err = s.eng.Update(ctx, func(tx Tx) (err error) {
		now, err = tx.Now(ctx)
		return err
	})
	return now, err
}
