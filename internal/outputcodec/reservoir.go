// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"crypto/sha256"
	"slices"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/cepalle/fushinban/internal/redact"
)

type sampleState struct {
	samples       [][]byte
	seen          map[[sha256.Size]byte]struct{}
	bytes         int
	inFlight      bool
	failCount     int
	cooldownUntil time.Time
	lastSampleAt  time.Time
}

func (c *Codec) reservoirStaleAge() time.Duration {
	return min(c.opts.RetrainCooldown, defaultRetrainCooldown)
}

func (c *Codec) hasEvictableStaleReservoirLocked(excludeKey string, now time.Time) bool {
	staleAge := c.reservoirStaleAge()
	for k, st := range c.samples {
		if k == excludeKey || st.inFlight || st.bytes <= 0 {
			continue
		}
		if now.Sub(st.lastSampleAt) >= staleAge {
			return true
		}
	}
	return false
}

// evictOneSampleLocked evicts a single non-inFlight sampleState to keep len(c.samples) < MaxFamilies,
// preferring expired-cooldown empty entries, then empty entries, then oldest lastSampleAt.
func (c *Codec) evictOneSampleLocked(now time.Time, excludeKey string) bool {
	var (
		victimKey string
		victim    *sampleState
		bestTier  = 3
	)
	for k, st := range c.samples {
		if k == excludeKey || st.inFlight {
			continue
		}
		tier := 2
		if len(st.samples) == 0 && st.bytes == 0 {
			if st.cooldownUntil.IsZero() || !now.Before(st.cooldownUntil) {
				tier = 0
			} else {
				tier = 1
			}
		}
		if tier < bestTier ||
			(tier == bestTier && (victim == nil ||
				st.lastSampleAt.Before(victim.lastSampleAt) ||
				(st.lastSampleAt.Equal(victim.lastSampleAt) && k < victimKey))) {
			bestTier = tier
			victimKey = k
			victim = st
		}
	}
	if victim == nil {
		return false
	}
	c.sampleBufferBytes -= victim.bytes
	if c.sampleBufferBytes < 0 {
		c.sampleBufferBytes = 0
	}
	delete(c.samples, victimKey)
	return true
}

// evictStaleSampleBytesLocked evicts oldest stale non-inFlight partial reservoirs by lastSampleAt
// to free at least needed bytes, returning false without evicting anything if not enough stale
// bytes are available.
func (c *Codec) evictStaleSampleBytesLocked(now time.Time, excludeKey string, needed int) bool {
	if needed <= 0 {
		return true
	}
	staleAge := c.reservoirStaleAge()
	type candidate struct {
		key          string
		lastSampleAt time.Time
		bytes        int
	}
	var cands []candidate
	totalStale := 0
	for k, st := range c.samples {
		if k == excludeKey || st.inFlight || st.bytes <= 0 {
			continue
		}
		if now.Sub(st.lastSampleAt) >= staleAge {
			cands = append(cands, candidate{key: k, lastSampleAt: st.lastSampleAt, bytes: st.bytes})
			totalStale += st.bytes
		}
	}
	if totalStale < needed {
		return false
	}
	slices.SortFunc(cands, func(a, b candidate) int {
		if cmp := a.lastSampleAt.Compare(b.lastSampleAt); cmp != 0 {
			return cmp
		}
		if a.key < b.key {
			return -1
		}
		if a.key > b.key {
			return 1
		}
		return 0
	})
	freed := 0
	for _, cand := range cands {
		if freed >= needed {
			break
		}
		if st, ok := c.samples[cand.key]; ok && !st.inFlight {
			c.sampleBufferBytes -= st.bytes
			if c.sampleBufferBytes < 0 {
				c.sampleBufferBytes = 0
			}
			freed += st.bytes
			delete(c.samples, cand.key)
		}
	}
	return freed >= needed
}

// applyEvictionCooldownLocked puts an LRU-evicted active family on cooldown so decode-induced
// cache pressure cannot cause immediate retrain thrashing.
func (c *Codec) applyEvictionCooldownLocked(familyKey string, now time.Time) {
	if familyKey == "" {
		return
	}
	st := c.samples[familyKey]
	if st == nil {
		if len(c.samples) >= c.opts.MaxFamilies {
			if !c.evictOneSampleLocked(now, familyKey) {
				return
			}
		}
		st = &sampleState{lastSampleAt: now}
		c.samples[familyKey] = st
	} else if st.inFlight {
		return
	}
	until := now.Add(c.opts.RetrainCooldown)
	if until.After(st.cooldownUntil) {
		st.cooldownUntil = until
	}
	st.lastSampleAt = now
}

// RecordSample redacts secrets and records plaintext in the bounded per-family training reservoir.
// When enough distinct samples are collected, it returns cloned samples and shouldTrain=true,
// marking the family in-flight until MarkTrainingDone is called.
func (c *Codec) RecordSample(familyKey, plaintext string) (samples [][]byte, shouldTrain bool) {
	if familyKey == "" || len(plaintext) < MinCompressBytes {
		return nil, false
	}
	// Fast pre-check before running regex redaction and SHA-256 on steady-state families.
	if !c.NeedsSample(familyKey) {
		return nil, false
	}
	redacted := redact.SecretOutputString(plaintext)
	if len(redacted) < MinCompressBytes {
		return nil, false
	}
	if len(redacted) > DefaultMaxRawDictBytes {
		cut := DefaultMaxRawDictBytes
		for cut > 0 && !utf8.RuneStart(redacted[cut]) {
			cut--
		}
		redacted = redacted[:cut]
	}

	sum := sha256.Sum256(unsafe.Slice(unsafe.StringData(redacted), len(redacted)))
	now := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, false
	}
	if activeID := c.familyActive[familyKey]; activeID != 0 {
		if entry, ok := c.cache[activeID]; ok {
			if !c.familyRetrain[familyKey] && time.Since(entry.dict.CreatedAt) <= c.opts.DictMaxAge {
				return nil, false
			}
		} else {
			delete(c.familyActive, familyKey)
			delete(c.familyCreatedAt, familyKey)
			delete(c.familyRetrain, familyKey)
		}
	} else if len(c.familyActive) >= c.opts.MaxFamilies {
		return nil, false
	}

	if len(redacted) > c.opts.MaxSampleBufferBytes {
		return nil, false
	}

	st := c.samples[familyKey]
	created := false
	if st != nil {
		if st.inFlight {
			return nil, false
		}
		if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
			return nil, false
		}
		if st.seen != nil {
			if _, dup := st.seen[sum]; dup {
				return nil, false
			}
		}
	} else {
		if len(c.samples) >= c.opts.MaxFamilies {
			if !c.evictOneSampleLocked(now, familyKey) {
				return nil, false
			}
		}
		st = &sampleState{lastSampleAt: now}
		c.samples[familyKey] = st
		created = true
	}

	if c.sampleBufferBytes+len(redacted) > c.opts.MaxSampleBufferBytes {
		needed := c.sampleBufferBytes + len(redacted) - c.opts.MaxSampleBufferBytes
		if !c.evictStaleSampleBytesLocked(now, familyKey, needed) {
			if created && len(st.samples) == 0 {
				delete(c.samples, familyKey)
			}
			return nil, false
		}
	}

	if st.seen == nil {
		st.seen = make(map[[sha256.Size]byte]struct{}, c.opts.TrainMinSamples)
	}
	cp := []byte(redacted)
	st.seen[sum] = struct{}{}
	st.samples = append(st.samples, cp)
	st.bytes += len(cp)
	st.lastSampleAt = now
	c.sampleBufferBytes += len(cp)

	if len(st.samples) < c.opts.TrainMinSamples {
		return nil, false
	}

	out := st.samples
	c.sampleBufferBytes -= st.bytes
	st.samples = nil
	st.seen = nil
	st.bytes = 0
	st.inFlight = true
	return out, true
}

// MarkTrainingDone clears a family's in-flight training flag and applies exponential retry backoff on failure.
func (c *Codec) MarkTrainingDone(familyKey string, succeeded bool) {
	if familyKey == "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return
	}
	st := c.samples[familyKey]
	if succeeded {
		c.statTrainSuccess.Add(1)
		delete(c.familyRetrain, familyKey)
		if st != nil {
			c.sampleBufferBytes -= st.bytes
			if c.sampleBufferBytes < 0 {
				c.sampleBufferBytes = 0
			}
			delete(c.samples, familyKey)
		}
		return
	}
	c.statTrainFailures.Add(1)
	if st == nil {
		if len(c.samples) >= c.opts.MaxFamilies {
			if !c.evictOneSampleLocked(now, familyKey) {
				return
			}
		}
		st = &sampleState{}
		c.samples[familyKey] = st
	}
	st.inFlight = false
	st.failCount++
	shift := min(st.failCount-1, 5)
	backoff := min(c.opts.RetrainCooldown<<shift, maxRetrainCooldown)
	st.cooldownUntil = now.Add(backoff)
	st.lastSampleAt = now
	// Leave st.seen nil until the next accepted sample after cooldown to avoid idle map overhead.
}
