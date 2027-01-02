// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
)

const (
	sseRingCapacity  = 4096
	maxSSEEventBytes = 128 << 10 // 128 KiB per-event cap for SSE ring and broadcast
	maxSSERingBytes  = 16 << 20  // 16 MiB total byte budget across replay ring (Raw + cached redacted)
)

var compactInitialSyncData = json.RawMessage(`{"reason":"initial_sync"}`)

// sseRing is the sequential, lock-free state model for the bounded SSE replay
// buffer, byte-budget accounting, and upstream gap tracking. Callers (such as
// sseHub) are responsible for external synchronization.
type sseRing struct {
	ring         []*sseRecord
	ringHead     int // next write index in ring
	ringCount    int // number of valid elements in ring (<= len(ring))
	ringBytes    int // total Raw + cached redacted bytes currently held in ring
	maxRingBytes int // byte budget across ring (defaults to maxSSERingBytes)
	nextID       uint64
	gapEpoch     uint64
	gapSeq       uint64
	hasGap       bool
}

func newSSERing(capacity, maxBytes int) sseRing {
	if capacity <= 0 {
		capacity = sseRingCapacity
	}
	if maxBytes <= 0 {
		maxBytes = maxSSERingBytes
	}
	return sseRing{
		ring:         make([]*sseRecord, capacity),
		maxRingBytes: maxBytes,
	}
}

func (r *sseRing) ensureInit() {
	if len(r.ring) == 0 {
		r.ring = make([]*sseRecord, sseRingCapacity)
	}
}

func (r *sseRing) latestID() uint64 {
	return r.nextID
}

func (r *sseRing) evictOldest() {
	capN := len(r.ring)
	if r.ringCount <= 0 || capN == 0 {
		return
	}
	oldestIdx := (r.ringHead - r.ringCount + capN) % capN
	if old := r.ring[oldestIdx]; old != nil {
		r.ringBytes -= old.accountedBytes
		old.inRing = false
		old.accountedBytes = 0
		r.ring[oldestIdx] = nil
	}
	r.ringCount--
	if r.ringBytes < 0 || r.ringCount == 0 {
		r.ringBytes = 0
	}
}

func (r *sseRing) evictOverBudget() {
	budget := r.maxRingBytes
	if budget <= 0 {
		budget = maxSSERingBytes
	}
	for r.ringCount > 0 && r.ringBytes > budget {
		r.evictOldest()
	}
}

func (r *sseRing) accountExtraBytes(rec *sseRecord, delta int) {
	if rec == nil || delta <= 0 || !rec.inRing {
		return
	}
	rec.accountedBytes += delta
	r.ringBytes += delta
	r.evictOverBudget()
}

func (r *sseRing) record(rec *sseRecord) uint64 {
	if rec == nil {
		return 0
	}
	r.ensureInit()
	r.nextID++
	rec.ID = r.nextID
	rec.inRing = true
	rec.accountedBytes = len(rec.Raw)

	capN := len(r.ring)
	if r.ringCount == capN {
		r.evictOldest()
	}
	r.ring[r.ringHead] = rec
	r.ringHead = (r.ringHead + 1) % capN
	r.ringCount++
	r.ringBytes += rec.accountedBytes
	r.evictOverBudget()
	return rec.ID
}

func (r *sseRing) markGap() {
	r.hasGap = true
	r.gapEpoch++
	r.gapSeq = r.nextID
}

func (r *sseRing) replayAfter(lastID uint64) (items []*sseRecord, needResync bool, reason string, oldestID, latestID uint64) {
	latestID = r.nextID
	capN := len(r.ring)
	if r.ringCount == 0 || capN == 0 {
		if lastID > latestID {
			return nil, true, "sequence_reset", 0, latestID
		}
		if r.hasGap && lastID <= r.gapSeq {
			return nil, true, "subscription_gap", 0, latestID
		}
		if latestID > 0 && lastID < latestID {
			return nil, true, "buffer_overflow", 0, latestID
		}
		return nil, false, "", 0, latestID
	}

	oldestIdx := (r.ringHead - r.ringCount + capN) % capN
	oldestID = r.ring[oldestIdx].ID

	if lastID > latestID {
		return nil, true, "sequence_reset", oldestID, latestID
	}
	if oldestID > 0 && lastID < oldestID-1 {
		return nil, true, "buffer_overflow", oldestID, latestID
	}
	if r.hasGap && lastID <= r.gapSeq {
		return nil, true, "subscription_gap", oldestID, latestID
	}

	for i := range r.ringCount {
		rec := r.ring[(oldestIdx+i)%capN]
		if rec.ID <= lastID {
			continue
		}
		items = append(items, rec)
	}
	return items, false, "", oldestID, latestID
}

func formatSSEEventID(instanceID string, seq uint64) string {
	return instanceID + ":" + strconv.FormatUint(seq, 10)
}

func parseSSEEventID(raw string) (instance string, seq uint64, ok bool) {
	raw = strings.TrimSpace(raw)
	inst, seqStr, found := strings.Cut(raw, ":")
	if !found || inst == "" || seqStr == "" {
		return "", 0, false
	}
	parsed, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		return "", 0, false
	}
	return inst, parsed, true
}

func isPerfdataEvent(evType string) bool {
	lt := strings.ToLower(strings.TrimSpace(evType))
	return lt == "perfdata" || strings.HasPrefix(lt, "perfdata_") || strings.HasPrefix(lt, "perfdata.")
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// resyncObjectEvent tells clients that they missed events.
const resyncObjectEvent = "resync_object"

func compactOversizedSSEEvent(ev domain.StreamEvent) (domain.StreamEvent, []byte, error) {
	origType := truncateUTF8Bytes(ev.Type, 64)
	source := truncateUTF8Bytes(ev.Source, 128)
	compactData, err := json.Marshal(struct {
		OriginalType string `json:"original_type,omitempty"`
		Reason       string `json:"reason"`
		Truncated    bool   `json:"truncated"`
	}{
		OriginalType: origType,
		Reason:       "oversized_event",
		Truncated:    true,
	})
	if err != nil {
		return domain.StreamEvent{}, nil, err
	}
	compactEv := domain.StreamEvent{
		Type:      resyncObjectEvent,
		Source:    source,
		Timestamp: ev.Timestamp,
		Data:      compactData,
	}
	raw, err := json.Marshal(compactEv)
	return compactEv, raw, err
}

func marshalBoundedSSEEvent(ev domain.StreamEvent) (domain.StreamEvent, []byte, error) {
	bounded, raw, _, err := prepareSSEEvent(ev)
	return bounded, raw, err
}

// prepareSSEEvent bounds ev and extracts contact-scope routing metadata once
// BEFORE JSON marshaling so sseHub fan-out never runs per-client json.Unmarshal.
func prepareSSEEvent(ev domain.StreamEvent) (domain.StreamEvent, []byte, sseEventTarget, error) {
	if ev.Type == string(domain.BrokInitialSync) {
		compactEv := domain.StreamEvent{
			Type:      string(domain.BrokInitialSync),
			Source:    truncateUTF8Bytes(ev.Source, 128),
			Timestamp: ev.Timestamp,
			Data:      compactInitialSyncData,
		}
		raw, err := json.Marshal(compactEv)
		return compactEv, raw, sseEventTarget{unscoped: true}, err
	}
	if len(ev.Data) > maxSSEEventBytes {
		compactEv, raw, err := compactOversizedSSEEvent(ev)
		return compactEv, raw, sseEventTarget{unscoped: true}, err
	}
	target := extractSSEEventTarget(ev)
	raw, err := json.Marshal(ev)
	if err != nil {
		return domain.StreamEvent{}, nil, sseEventTarget{}, err
	}
	if len(raw) > maxSSEEventBytes {
		compactEv, compactRaw, cErr := compactOversizedSSEEvent(ev)
		return compactEv, compactRaw, sseEventTarget{unscoped: true}, cErr
	}
	return ev, raw, target, nil
}

func extraRedactedBytes(raw, redacted []byte) int {
	if len(redacted) == 0 {
		return 0
	}
	if len(raw) > 0 && &redacted[0] == &raw[0] {
		return 0
	}
	if len(redactedStreamEnvelope) > 0 && &redacted[0] == &redactedStreamEnvelope[0] {
		return 0
	}
	return len(redacted)
}
