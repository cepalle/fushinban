// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"encoding/json"

	"github.com/cepalle/shinken-go/internal/domain"
)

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

// preparePublishEvent filters and transforms an outgoing StreamEvent for local SSE
// fanout and cross-Broker EventBus publishing:
//   - BrokPerfdata is omitted from both local SSE and EventBus (ok == false), and so is
//     BrokExternalCommand and BrokPerfdataLine: they are for files, and pages need nothing
//     from them.
//   - BrokInitialSync replaces Data with a compact marker for local SSE (keeping
//     Type == BrokInitialSync) and emits a compact resync_object marker on EventBus.
//   - All other events pass through identically to both local SSE and EventBus.
func preparePublishEvent(ev StreamEvent, origin string) (localEv StreamEvent, busEv StreamEvent, ok bool) {
	switch domain.BrokType(ev.Type) {
	case domain.BrokPerfdata, domain.BrokExternalCommand, domain.BrokPerfdataLine:
		return StreamEvent{}, StreamEvent{}, false
	default:
	}
	if ev.Type == string(domain.BrokInitialSync) {
		resyncData, marshalErr := json.Marshal(map[string]any{
			"origin": origin,
			"reason": "initial_sync",
		})
		if marshalErr != nil {
			resyncData = []byte(`{"reason":"initial_sync"}`)
		}
		localEv = ev
		localEv.Data = resyncData
		busEv = StreamEvent{
			Type:      "resync_object",
			Source:    ev.Source,
			Timestamp: ev.Timestamp,
			Data:      resyncData,
		}
		return localEv, busEv, true
	}
	return ev, ev, true
}

// decodeBusIncomingEvents decodes either a legacy single-event or coalesced batch
// EventBus envelope and returns the events to fan out locally. Invalid JSON,
// missing origin, and self-origin echoes return nil.
func decodeBusIncomingEvents(payload []byte, selfOrigin string) []StreamEvent {
	var env busIncomingEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil
	}
	if env.Origin == "" || env.Origin == selfOrigin {
		return nil
	}
	if env.Event == nil {
		if len(env.Events) == 0 {
			return nil
		}
		return env.Events
	}
	if len(env.Events) == 0 {
		return []StreamEvent{*env.Event}
	}
	out := make([]StreamEvent, 0, 1+len(env.Events))
	out = append(out, *env.Event)
	out = append(out, env.Events...)
	return out
}

// busBatcher is a sequential, lock-free accumulator that packs JSON-encoded
// StreamEvents into coalesced EventBus batch envelopes strictly smaller than
// maxBytes (safely under PostgreSQL's 8000-byte NOTIFY limit) and capped at
// maxEvents items per batch.
type busBatcher struct {
	header    []byte
	footer    []byte
	baseSize  int
	maxBytes  int
	maxEvents int
	batch     [][]byte
	batchSize int
}

func newBusBatcher(originJSON []byte, maxBytes, maxEvents int) *busBatcher {
	const (
		prefix = `{"origin":`
		mid    = `,"events":[`
	)
	header := make([]byte, 0, len(prefix)+len(originJSON)+len(mid))
	header = append(header, prefix...)
	header = append(header, originJSON...)
	header = append(header, mid...)
	footer := []byte(`]}`)
	baseSize := len(header) + len(footer)
	return &busBatcher{
		header:    header,
		footer:    footer,
		baseSize:  baseSize,
		maxBytes:  maxBytes,
		maxEvents: maxEvents,
		batchSize: baseSize,
	}
}

func (b *busBatcher) len() int {
	return len(b.batch)
}

// addEncoded appends an already-marshaled StreamEvent JSON payload to the active
// batch. If evBytes alone cannot fit strictly under maxBytes, oversized is true
// and the active batch is untouched. If adding evBytes would reach/exceed maxBytes
// or maxEvents, the existing batch is drained into flushed first and evBytes starts
// the new batch. full is true when the resulting batch has reached maxEvents.
func (b *busBatcher) addEncoded(evBytes []byte) (flushed []byte, oversized bool, full bool) {
	if b.baseSize+len(evBytes) >= b.maxBytes {
		return nil, true, false
	}
	added := len(evBytes)
	if len(b.batch) > 0 {
		added++
	}
	if len(b.batch) > 0 && (b.batchSize+added >= b.maxBytes || (b.maxEvents > 0 && len(b.batch) >= b.maxEvents)) {
		flushed = b.drain()
		added = len(evBytes)
	}
	b.batch = append(b.batch, evBytes)
	b.batchSize += added
	full = b.maxEvents > 0 && len(b.batch) >= b.maxEvents
	return flushed, false, full
}

// flushWithResync drains the active batch together with an encoded resync_object
// event. If appending resyncBytes to the active batch would reach/exceed maxBytes
// (or maxEvents), the active batch is emitted first followed by a second payload
// containing resyncBytes. If resyncBytes itself cannot fit strictly under maxBytes
// (or is empty), any pending batch is still drained and resyncOversized is true.
func (b *busBatcher) flushWithResync(resyncBytes []byte) (payloads [][]byte, resyncOversized bool) {
	if len(resyncBytes) == 0 || b.baseSize+len(resyncBytes) >= b.maxBytes {
		if p := b.drain(); p != nil {
			payloads = [][]byte{p}
		}
		return payloads, true
	}
	if len(b.batch) > 0 && (b.batchSize+1+len(resyncBytes) >= b.maxBytes || (b.maxEvents > 0 && len(b.batch) >= b.maxEvents)) {
		payloads = append(payloads, b.drain())
	}
	if len(b.batch) > 0 {
		b.batchSize++
	}
	b.batch = append(b.batch, resyncBytes)
	b.batchSize += len(resyncBytes)
	payloads = append(payloads, b.drain())
	return payloads, false
}

// drain assembles and clears the active batch, returning nil if empty.
func (b *busBatcher) drain() []byte {
	if len(b.batch) == 0 {
		return nil
	}
	payload := assembleBusBatch(b.header, b.batch, b.footer, b.batchSize)
	clear(b.batch)
	b.batch = b.batch[:0]
	b.batchSize = b.baseSize
	return payload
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
