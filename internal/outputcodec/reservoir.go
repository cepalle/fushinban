// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"crypto/sha256"
	"time"
	"unsafe"

	"github.com/cepalle/shinken-go/internal/redact"
)

type sampleState struct {
	samples       [][]byte
	seen          map[[sha256.Size]byte]struct{}
	bytes         int
	inFlight      bool
	failCount     int
	cooldownUntil time.Time
}

// Codec provides concurrency-safe Zstd compression and decompression using per-family
// shared dictionaries, bounded LRU caching, lazy encoder allocation, drift detection,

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
		redacted = redacted[:DefaultMaxRawDictBytes]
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
		}
	} else if len(c.familyActive) >= c.opts.MaxFamilies {
		return nil, false
	}

	st := c.samples[familyKey]
	if st != nil {
		if st.inFlight {
			return nil, false
		}
		if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
			return nil, false
		}
		if _, dup := st.seen[sum]; dup {
			return nil, false
		}
	} else {
		st = &sampleState{
			seen: make(map[[sha256.Size]byte]struct{}, c.opts.TrainMinSamples),
		}
		c.samples[familyKey] = st
	}

	if c.sampleBufferBytes+len(redacted) > c.opts.MaxSampleBufferBytes {
		if len(st.samples) == 0 {
			delete(c.samples, familyKey)
		}
		return nil, false
	}

	cp := []byte(redacted)
	st.seen[sum] = struct{}{}
	st.samples = append(st.samples, cp)
	st.bytes += len(cp)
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
			delete(c.samples, familyKey)
		}
		return
	}
	c.statTrainFailures.Add(1)
	if st == nil {
		st = &sampleState{}
		c.samples[familyKey] = st
	}
	st.inFlight = false
	st.failCount++
	shift := min(st.failCount-1, 5)
	backoff := min(c.opts.RetrainCooldown<<shift, maxRetrainCooldown)
	st.cooldownUntil = time.Now().Add(backoff)
	if st.seen == nil {
		st.seen = make(map[[sha256.Size]byte]struct{}, c.opts.TrainMinSamples)
	}
}
