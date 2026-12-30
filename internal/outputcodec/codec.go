// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/singleflight"
)

const (
	// MinCompressBytes is the minimum plaintext size considered for Zstd compression.
	MinCompressBytes = 1024
	// MaxDecompressedBytes caps decoded payload size to guard against decompression bombs.
	MaxDecompressedBytes = 1 << 20

	// DictKindZstd identifies a standard trained Zstandard dictionary.
	DictKindZstd = "zstd"
	// DictKindRaw identifies a raw-baseline sample used as Zstandard history.
	DictKindRaw = "raw"

	// DefaultTrainMinSamples is the minimum distinct samples required before training.
	DefaultTrainMinSamples = 16
	// DefaultTrainMaxSamples caps the number of samples fed to dictionary training.
	DefaultTrainMaxSamples = 48
	// DefaultMaxDictBytes caps trained Zstandard dictionary size.
	DefaultMaxDictBytes = 64 << 10
	// DefaultMaxRawDictBytes caps raw-baseline dictionary and per-sample size (fits within 256 KiB window).
	DefaultMaxRawDictBytes = 128 << 10
	// DefaultMaxCachedDicts caps the number of LRU-cached encoder/decoder dictionary entries.
	DefaultMaxCachedDicts = 256
	// DefaultMaxCachedEncoders caps the number of live per-dictionary Zstd encoders retained in LRU.
	DefaultMaxCachedEncoders = 32
	// DefaultMaxFamilies caps the number of active/tracked dictionary families globally.
	DefaultMaxFamilies = DefaultMaxCachedDicts
	// DefaultMaxSampleBufferBytes caps memory used across all per-family training reservoirs.
	DefaultMaxSampleBufferBytes = 16 << 20
	// DefaultDictMaxAge triggers background re-training rotation for aging dictionaries.
	DefaultDictMaxAge = 30 * 24 * time.Hour

	// EncoderWindowSize caps Zstd back-reference window to keep per-dict encoder RAM small.
	EncoderWindowSize = 256 << 10

	defaultRetrainCooldown = 5 * time.Minute
	maxRetrainCooldown     = 24 * time.Hour
	maxPoolScratchBytes    = 256 << 10
	driftProbeInterval     = 256
	driftFailThreshold     = 4
	dictLoadTimeout        = 10 * time.Second
)

var (
	// ErrInvalidDictionary is returned when a dictionary fails validation.
	ErrInvalidDictionary = errors.New("invalid output dictionary")
	// ErrDictNoImprovement is returned when neither candidate dictionary improves enough over standalone zstd.
	ErrDictNoImprovement = errors.New("dictionary does not sufficiently improve compression over standalone zstd")
	// ErrInsufficientSamples is returned when too few distinct eligible samples are provided to train.
	ErrInsufficientSamples = errors.New("insufficient distinct samples to train dictionary")
	// ErrInvalidFrame is returned when a compressed blob does not contain a valid Zstd frame matching expectedDictID.
	ErrInvalidFrame = errors.New("invalid zstd frame")
)

var encodeScratchPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 8<<10)
		return &b
	},
}

// Dictionary holds a trained Zstd dictionary or raw baseline for a check family.
type Dictionary struct {
	ID            int32     `json:"dict_id"`
	FamilyKey     string    `json:"family_key"`
	Kind          string    `json:"kind"` // "zstd" | "raw"
	ContentSHA256 string    `json:"content_sha256"`
	Bytes         []byte    `json:"dict_bytes"`
	SampleCount   int       `json:"sample_count"`
	CreatedAt     time.Time `json:"created_at"`
	LastUsedAt    time.Time `json:"last_used_at"`
}

func (d Dictionary) clone() Dictionary {
	cp := d
	if d.Bytes != nil {
		cp.Bytes = make([]byte, len(d.Bytes))
		copy(cp.Bytes, d.Bytes)
	}
	return cp
}

// CodecStats exposes runtime telemetry for output mutualization codecs.
type CodecStats struct {
	DictCount        int
	EncodeDictHits   int64
	EncodeStandalone int64
	EncodeSkipped    int64
	DecodeCalls      int64
	DecodeErrors     int64
	Evictions        int64
	TrainSuccess     int64
	TrainFailures    int64
	TrainDropped     int64
	DriftRetrains    int64
	BytesIn          int64
	BytesOut         int64
}

// CodecOptions configures a Codec instance.
type CodecOptions struct {
	TrainMinSamples      int
	TrainMaxSamples      int
	MaxCachedDicts       int
	MaxCachedEncoders    int
	MaxFamilies          int
	MaxSampleBufferBytes int
	RetrainCooldown      time.Duration
	EncoderConcurrency   int
	DecoderConcurrency   int
	DictMaxAge           time.Duration
}

func (o CodecOptions) withDefaults() CodecOptions {
	if o.TrainMinSamples <= 0 {
		o.TrainMinSamples = DefaultTrainMinSamples
	}
	if o.TrainMaxSamples <= 0 {
		o.TrainMaxSamples = DefaultTrainMaxSamples
	}
	if o.TrainMaxSamples < o.TrainMinSamples {
		o.TrainMaxSamples = o.TrainMinSamples
	}
	if o.MaxCachedDicts <= 0 {
		o.MaxCachedDicts = DefaultMaxCachedDicts
	}
	if o.MaxCachedEncoders <= 0 {
		o.MaxCachedEncoders = DefaultMaxCachedEncoders
	}
	if o.MaxCachedEncoders > o.MaxCachedDicts {
		o.MaxCachedEncoders = o.MaxCachedDicts
	}
	if o.MaxFamilies <= 0 {
		o.MaxFamilies = min(DefaultMaxFamilies, o.MaxCachedDicts)
	}
	if o.MaxFamilies > o.MaxCachedDicts {
		o.MaxFamilies = o.MaxCachedDicts
	}
	if o.MaxSampleBufferBytes <= 0 {
		o.MaxSampleBufferBytes = DefaultMaxSampleBufferBytes
	}
	if o.RetrainCooldown <= 0 {
		o.RetrainCooldown = defaultRetrainCooldown
	}
	if o.EncoderConcurrency <= 0 {
		o.EncoderConcurrency = 1
	}
	if o.DecoderConcurrency <= 0 {
		o.DecoderConcurrency = 1
	}
	if o.DictMaxAge <= 0 {
		o.DictMaxAge = DefaultDictMaxAge
	}
	return o
}

type activeEncoder struct {
	enc       *zstd.Encoder
	refs      atomic.Int64 // 1 owned by cachedDict.enc slot (when cached) + 1 per in-flight Encode
	closeOnce sync.Once
}

func (a *activeEncoder) release() {
	if a.refs.Add(-1) == 0 {
		a.closeOnce.Do(func() {
			if a.enc != nil {
				a.enc.Close()
			}
		})
	}
}

type cachedDict struct {
	dict             Dictionary // immutable after creation; LastUsedAt read from lastUsedUnixNano
	lastUsedUnixNano atomic.Int64
	lastAccessSeq    atomic.Uint64
	lastEncSeq       atomic.Uint64
	encodeCount      atomic.Uint64
	driftFails       atomic.Int32
	touched          atomic.Bool
	refs             atomic.Int64
	evicted          atomic.Bool
	closeOnce        sync.Once

	encBuildMu sync.Mutex     // serializes cold encoder creation for this entry
	encMu      sync.Mutex     // protects enc (lock order: encBuildMu -> encCacheMu -> encMu)
	enc        *activeEncoder // lazily allocated on first Encode, LRU-bounded by MaxCachedEncoders

	dec *zstd.Decoder
}

func (e *cachedDict) closeResources() {
	e.closeOnce.Do(func() {
		e.encMu.Lock()
		ae := e.enc
		e.enc = nil
		e.encMu.Unlock()
		if ae != nil {
			ae.release()
		}
		if e.dec != nil {
			e.dec.Close()
		}
	})
}

func (e *cachedDict) snapshot() Dictionary {
	cp := e.dict.clone()
	if ns := e.lastUsedUnixNano.Load(); ns > 0 {
		cp.LastUsedAt = time.Unix(0, ns).UTC()
	}
	return cp
}

// Codec provides concurrency-safe Zstd compression and decompression using per-family
// shared dictionaries, bounded LRU caching, lazy bounded encoder allocation, drift detection,
// singleflight lazy loading, and bounded sample collection.
type Codec struct {
	opts CodecOptions

	mu                  sync.RWMutex
	closed              bool
	standaloneClosed    atomic.Bool
	standaloneCloseOnce sync.Once
	standaloneEnc       *zstd.Encoder
	standaloneDec       *zstd.Decoder
	standaloneRefs      atomic.Int64
	accessSeq           atomic.Uint64
	cache               map[int32]*cachedDict
	familyActive        map[string]int32
	familyCreatedAt     map[string]time.Time
	familyRetrain       map[string]bool
	loader              func(ctx context.Context, dictID int32) (*Dictionary, error)
	samples             map[string]*sampleState
	sampleBufferBytes   int

	encCacheMu   sync.Mutex
	activeEncs   map[*cachedDict]struct{}
	encAccessSeq atomic.Uint64

	sf singleflight.Group

	statEncodeDictHits   atomic.Int64
	statEncodeStandalone atomic.Int64
	statEncodeSkipped    atomic.Int64
	statDecodeCalls      atomic.Int64
	statDecodeErrors     atomic.Int64
	statEvictions        atomic.Int64
	statTrainSuccess     atomic.Int64
	statTrainFailures    atomic.Int64
	statTrainDropped     atomic.Int64
	statDriftRetrains    atomic.Int64
	statBytesIn          atomic.Int64
	statBytesOut         atomic.Int64
}

// NewCodec creates a Codec configured with opts.
func NewCodec(opts CodecOptions) (*Codec, error) {
	opts = opts.withDefaults()
	sConc := min(max(runtime.GOMAXPROCS(0), 2), 8)
	enc, err := zstd.NewWriter(nil, newRuntimeEncoderOptions(zstd.WithEncoderConcurrency(sConc))...)
	if err != nil {
		return nil, fmt.Errorf("create standalone zstd encoder: %w", err)
	}
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderMaxWindow(MaxDecompressedBytes),
		zstd.WithDecoderMaxMemory(MaxDecompressedBytes),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderConcurrency(sConc),
	)
	if err != nil {
		enc.Close()
		return nil, fmt.Errorf("create standalone zstd decoder: %w", err)
	}

	return &Codec{
		opts:            opts,
		standaloneEnc:   enc,
		standaloneDec:   dec,
		cache:           make(map[int32]*cachedDict),
		familyActive:    make(map[string]int32),
		familyCreatedAt: make(map[string]time.Time),
		familyRetrain:   make(map[string]bool),
		samples:         make(map[string]*sampleState),
		activeEncs:      make(map[*cachedDict]struct{}),
	}, nil
}

// Stats returns a snapshot of codec telemetry.
func (c *Codec) Stats() CodecStats {
	c.mu.RLock()
	dictCount := len(c.cache)
	c.mu.RUnlock()
	return CodecStats{
		DictCount:        dictCount,
		EncodeDictHits:   c.statEncodeDictHits.Load(),
		EncodeStandalone: c.statEncodeStandalone.Load(),
		EncodeSkipped:    c.statEncodeSkipped.Load(),
		DecodeCalls:      c.statDecodeCalls.Load(),
		DecodeErrors:     c.statDecodeErrors.Load(),
		Evictions:        c.statEvictions.Load(),
		TrainSuccess:     c.statTrainSuccess.Load(),
		TrainFailures:    c.statTrainFailures.Load(),
		TrainDropped:     c.statTrainDropped.Load(),
		DriftRetrains:    c.statDriftRetrains.Load(),
		BytesIn:          c.statBytesIn.Load(),
		BytesOut:         c.statBytesOut.Load(),
	}
}

// RecordTrainDropped increments the dropped training job counter.
func (c *Codec) RecordTrainDropped() {
	c.statTrainDropped.Add(1)
}

func (c *Codec) closeStandaloneOnce() {
	c.standaloneCloseOnce.Do(func() {
		if c.standaloneEnc != nil {
			c.standaloneEnc.Close()
		}
		if c.standaloneDec != nil {
			c.standaloneDec.Close()
		}
	})
}

// Close releases standalone and cached encoders/decoders. Safe to call multiple times
// and concurrent with in-flight Encode/Decode calls.
func (c *Codec) Close() {
	var toClose []*cachedDict
	var closeStandalone bool

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.standaloneClosed.Store(true)
	if c.standaloneRefs.Load() == 0 {
		closeStandalone = true
	}
	for id, entry := range c.cache {
		delete(c.cache, id)
		entry.evicted.Store(true)
		if entry.refs.Load() == 0 {
			toClose = append(toClose, entry)
		}
	}
	c.familyActive = make(map[string]int32)
	c.familyCreatedAt = make(map[string]time.Time)
	c.familyRetrain = make(map[string]bool)
	c.samples = make(map[string]*sampleState)
	c.sampleBufferBytes = 0
	c.mu.Unlock()

	if closeStandalone {
		c.closeStandaloneOnce()
	}
	for _, entry := range toClose {
		c.closeEntry(entry)
	}
}

// SetLoader registers a lazy loader invoked on cache misses during Decode.
func (c *Codec) SetLoader(fn func(ctx context.Context, dictID int32) (*Dictionary, error)) {
	c.mu.Lock()
	c.loader = fn
	c.mu.Unlock()
}

// RegisterDictionary validates and caches d, setting it as active for d.FamilyKey.
func (c *Codec) RegisterDictionary(d Dictionary) error {
	_, err := c.register(d, true, true, false)
	return err
}

// RegisterForDecode validates and caches d for decoding without modifying familyActive.
func (c *Codec) RegisterForDecode(d Dictionary) error {
	_, err := c.register(d, false, false, false)
	return err
}

func (c *Codec) register(d Dictionary, updateActive, forceActive, borrow bool) (*cachedDict, error) {
	cp := d.clone()
	if cp.ContentSHA256 == "" && len(cp.Bytes) > 0 {
		cp.ContentSHA256 = SHA256Hex(string(cp.Bytes))
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	if cp.LastUsedAt.IsZero() {
		cp.LastUsedAt = now
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, zstd.ErrEncoderClosed
	}
	if existing, ok := c.cache[cp.ID]; ok && existing.dict.ContentSHA256 == cp.ContentSHA256 && existing.dict.Kind == cp.Kind && existing.dict.FamilyKey == cp.FamilyKey {
		existing.lastUsedUnixNano.Store(now.UnixNano())
		existing.lastAccessSeq.Store(c.accessSeq.Add(1))
		if updateActive {
			c.updateFamilyActiveLocked(cp, forceActive)
		}
		if borrow {
			existing.refs.Add(1)
		}
		c.mu.Unlock()
		return existing, nil
	}
	c.mu.Unlock()

	dec, err := newDictDecoder(cp, c.opts.DecoderConcurrency)
	if err != nil {
		return nil, err
	}

	var evicted []*cachedDict
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		dec.Close()
		return nil, zstd.ErrEncoderClosed
	}
	if existing, ok := c.cache[cp.ID]; ok {
		if existing.dict.ContentSHA256 == cp.ContentSHA256 && existing.dict.Kind == cp.Kind && existing.dict.FamilyKey == cp.FamilyKey {
			existing.lastUsedUnixNano.Store(now.UnixNano())
			existing.lastAccessSeq.Store(c.accessSeq.Add(1))
			if updateActive {
				c.updateFamilyActiveLocked(cp, forceActive)
			}
			if borrow {
				existing.refs.Add(1)
			}
			c.mu.Unlock()
			dec.Close()
			return existing, nil
		}
		delete(c.cache, cp.ID)
		existing.evicted.Store(true)
		if c.familyActive[existing.dict.FamilyKey] == existing.dict.ID {
			delete(c.familyActive, existing.dict.FamilyKey)
			delete(c.familyCreatedAt, existing.dict.FamilyKey)
			delete(c.familyRetrain, existing.dict.FamilyKey)
		}
		if existing.refs.Load() == 0 {
			evicted = append(evicted, existing)
		}
	}

	entry := &cachedDict{
		dict: cp,
		dec:  dec,
	}
	entry.lastUsedUnixNano.Store(cp.LastUsedAt.UnixNano())
	entry.lastAccessSeq.Store(c.accessSeq.Add(1))
	if borrow {
		entry.refs.Store(1)
	}
	c.cache[cp.ID] = entry
	if updateActive {
		c.updateFamilyActiveLocked(cp, forceActive)
	}

	for len(c.cache) > c.opts.MaxCachedDicts {
		var victim *cachedDict
		var victimSeq uint64
		for _, cand := range c.cache {
			if cand == entry {
				continue
			}
			seq := cand.lastAccessSeq.Load()
			if victim == nil || seq < victimSeq || (seq == victimSeq && cand.dict.ID < victim.dict.ID) {
				victim = cand
				victimSeq = seq
			}
		}
		if victim == nil {
			break
		}
		delete(c.cache, victim.dict.ID)
		victim.evicted.Store(true)
		c.statEvictions.Add(1)
		if c.familyActive[victim.dict.FamilyKey] == victim.dict.ID {
			delete(c.familyActive, victim.dict.FamilyKey)
			delete(c.familyCreatedAt, victim.dict.FamilyKey)
			delete(c.familyRetrain, victim.dict.FamilyKey)
			// Apply cooldown to LRU-evicted active families to prevent immediate retrain thrash.
			c.applyEvictionCooldownLocked(victim.dict.FamilyKey, now)
		}
		if victim.refs.Load() == 0 {
			evicted = append(evicted, victim)
		}
	}
	c.mu.Unlock()

	for _, old := range evicted {
		c.closeEntry(old)
	}
	return entry, nil
}

func (c *Codec) updateFamilyActiveLocked(d Dictionary, force bool) {
	if d.FamilyKey == "" {
		return
	}
	curID := c.familyActive[d.FamilyKey]
	if force || curID == 0 || !d.CreatedAt.Before(c.familyCreatedAt[d.FamilyKey]) {
		c.familyActive[d.FamilyKey] = d.ID
		c.familyCreatedAt[d.FamilyKey] = d.CreatedAt
		delete(c.familyRetrain, d.FamilyKey)
		if st, ok := c.samples[d.FamilyKey]; ok && !st.inFlight {
			c.sampleBufferBytes -= st.bytes
			delete(c.samples, d.FamilyKey)
		}
	}
}

// LoadDictionaries registers a batch of dictionaries ordered by CreatedAt ascending so the
// newest dictionary per family becomes active.
func (c *Codec) LoadDictionaries(dicts []Dictionary) {
	if len(dicts) == 0 {
		return
	}
	ordered := sortDictsAsc(dicts)
	if len(ordered) > c.opts.MaxCachedDicts {
		ordered = ordered[len(ordered)-c.opts.MaxCachedDicts:]
	}
	for _, d := range ordered {
		if err := c.RegisterDictionary(d); err != nil {
			continue
		}
	}
}

// ReconcileDictionaries syncs the cache with an authoritative dictionary set: skips identical
// already-cached entries, registers new/changed ones, caps to MaxCachedDicts (newest kept),
// and evicts any cached dictionaries absent from dicts (except IDs in pinnedIDs, which stay
// cached strictly for decoding while clearing stale familyActive pointers).
func (c *Codec) ReconcileDictionaries(dicts []Dictionary, pinnedIDs map[int32]struct{}) {
	ordered := sortDictsAsc(dicts)
	if len(ordered) > c.opts.MaxCachedDicts {
		ordered = ordered[len(ordered)-c.opts.MaxCachedDicts:]
	}
	desired := make(map[int32]Dictionary, len(ordered))
	newestByFamily := make(map[string]Dictionary)
	for _, d := range ordered {
		desired[d.ID] = d
		if d.FamilyKey != "" {
			newestByFamily[d.FamilyKey] = d
		}
	}

	var toEvict []*cachedDict
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	for id, entry := range c.cache {
		if _, keep := desired[id]; keep {
			continue
		}
		if c.familyActive[entry.dict.FamilyKey] == id {
			delete(c.familyActive, entry.dict.FamilyKey)
			delete(c.familyCreatedAt, entry.dict.FamilyKey)
			delete(c.familyRetrain, entry.dict.FamilyKey)
		}
		if _, pinned := pinnedIDs[id]; pinned {
			continue
		}
		delete(c.cache, id)
		entry.evicted.Store(true)
		c.statEvictions.Add(1)
		if entry.refs.Load() == 0 {
			toEvict = append(toEvict, entry)
		}
	}
	c.mu.Unlock()
	for _, old := range toEvict {
		c.closeEntry(old)
	}

	for _, d := range ordered {
		c.mu.Lock()
		existing, ok := c.cache[d.ID]
		unchanged := ok && existing.dict.ContentSHA256 == d.ContentSHA256 && existing.dict.Kind == d.Kind && existing.dict.FamilyKey == d.FamilyKey
		if unchanged {
			if target, isNewest := newestByFamily[d.FamilyKey]; isNewest && target.ID == d.ID {
				c.updateFamilyActiveLocked(d, true)
			}
		}
		c.mu.Unlock()
		if unchanged {
			continue
		}
		_, isNewest := newestByFamily[d.FamilyKey]
		activate := isNewest && newestByFamily[d.FamilyKey].ID == d.ID
		if _, err := c.register(d, activate, activate, false); err != nil {
			continue
		}
	}
}

// EvictDictionary removes dictID from the cache and clears its familyActive entry if active.
func (c *Codec) EvictDictionary(dictID int32) {
	var old *cachedDict
	c.mu.Lock()
	if entry, ok := c.cache[dictID]; ok {
		delete(c.cache, dictID)
		entry.evicted.Store(true)
		c.statEvictions.Add(1)
		if c.familyActive[entry.dict.FamilyKey] == dictID {
			delete(c.familyActive, entry.dict.FamilyKey)
			delete(c.familyCreatedAt, entry.dict.FamilyKey)
			delete(c.familyRetrain, entry.dict.FamilyKey)
		}
		if entry.refs.Load() == 0 {
			old = entry
		}
	}
	c.mu.Unlock()
	if old != nil {
		c.closeEntry(old)
	}
}

// HasDict reports whether dictID is currently cached.
func (c *Codec) HasDict(dictID int32) bool {
	c.mu.RLock()
	_, ok := c.cache[dictID]
	c.mu.RUnlock()
	return ok
}

// GetCachedDictFamily returns the family key of cached dictID if present.
func (c *Codec) GetCachedDictFamily(dictID int32) (familyKey string, ok bool) {
	c.mu.RLock()
	if entry, found := c.cache[dictID]; found {
		familyKey = entry.dict.FamilyKey
		ok = true
	}
	c.mu.RUnlock()
	return familyKey, ok
}

// DrainTouchedDictIDs returns and clears dictionary IDs used since the last drain.
func (c *Codec) DrainTouchedDictIDs() []int32 {
	c.mu.RLock()
	var out []int32
	for id, entry := range c.cache {
		if entry.touched.Swap(false) {
			out = append(out, id)
		}
	}
	c.mu.RUnlock()
	return out
}

func sortDictsAsc(dicts []Dictionary) []Dictionary {
	ordered := make([]Dictionary, len(dicts))
	copy(ordered, dicts)
	slices.SortFunc(ordered, func(a, b Dictionary) int {
		if cmp := a.CreatedAt.Compare(b.CreatedAt); cmp != 0 {
			return cmp
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return ordered
}

// ActiveDictID returns the active dictionary ID for familyKey, or 0 if none is cached.
func (c *Codec) ActiveDictID(familyKey string) int32 {
	c.mu.RLock()
	id := c.familyActive[familyKey]
	if id != 0 {
		if _, ok := c.cache[id]; !ok {
			id = 0
		}
	}
	c.mu.RUnlock()
	return id
}

// NeedsSample reports whether familyKey is currently eligible to receive training samples.
func (c *Codec) NeedsSample(familyKey string) bool {
	if familyKey == "" {
		return false
	}
	now := time.Now()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return false
	}
	activeID := c.familyActive[familyKey]
	if activeID != 0 {
		if entry, ok := c.cache[activeID]; ok {
			if !c.familyRetrain[familyKey] && now.Sub(entry.dict.CreatedAt) <= c.opts.DictMaxAge {
				return false
			}
		}
	} else if len(c.familyActive) >= c.opts.MaxFamilies {
		return false
	}
	if st := c.samples[familyKey]; st != nil {
		if st.inFlight {
			return false
		}
		if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
			return false
		}
	}
	if c.sampleBufferBytes < c.opts.MaxSampleBufferBytes {
		return true
	}
	return c.hasEvictableStaleReservoirLocked(familyKey, now)
}

// ListDictionaries returns cloned snapshots of all currently cached dictionaries (most-recently-used first).
func (c *Codec) ListDictionaries() []Dictionary {
	type dictWithSeq struct {
		d   Dictionary
		seq uint64
	}
	c.mu.RLock()
	items := make([]dictWithSeq, 0, len(c.cache))
	for _, entry := range c.cache {
		items = append(items, dictWithSeq{d: entry.snapshot(), seq: entry.lastAccessSeq.Load()})
	}
	c.mu.RUnlock()
	slices.SortFunc(items, func(a, b dictWithSeq) int {
		if a.seq > b.seq {
			return -1
		}
		if a.seq < b.seq {
			return 1
		}
		return 0
	})
	out := make([]Dictionary, len(items))
	for i := range items {
		out[i] = items[i].d
	}
	return out
}

func (c *Codec) touchEntry(entry *cachedDict, nowUnixNano int64) {
	entry.lastUsedUnixNano.Store(nowUnixNano)
	if !entry.touched.Load() {
		entry.touched.Store(true)
	}
	if cur := c.accessSeq.Load(); entry.lastAccessSeq.Load() < cur {
		entry.lastAccessSeq.Store(c.accessSeq.Add(1))
	}
}

func (c *Codec) borrowDict(dictID int32) *cachedDict {
	now := time.Now().UTC()
	c.mu.RLock()
	entry, ok := c.cache[dictID]
	if !ok || c.closed {
		c.mu.RUnlock()
		return nil
	}
	entry.refs.Add(1)
	c.mu.RUnlock()
	c.touchEntry(entry, now.UnixNano())
	return entry
}

func (c *Codec) releaseDict(entry *cachedDict) {
	if entry.refs.Add(-1) == 0 && entry.evicted.Load() {
		c.closeEntry(entry)
	}
}

func (c *Codec) closeEntry(entry *cachedDict) {
	c.encCacheMu.Lock()
	delete(c.activeEncs, entry)
	entry.encMu.Lock()
	ae := entry.enc
	entry.enc = nil
	entry.encMu.Unlock()
	c.encCacheMu.Unlock()
	if ae != nil {
		ae.release()
	}
	entry.closeResources()
}

func (c *Codec) activeEncoderCount() int {
	c.encCacheMu.Lock()
	n := len(c.activeEncs)
	c.encCacheMu.Unlock()
	return n
}

func (c *Codec) acquireEncoder(entry *cachedDict) (*activeEncoder, error) {
	// Fast path: encoder already cached on entry.
	entry.encMu.Lock()
	if ae := entry.enc; ae != nil {
		ae.refs.Add(1)
		entry.lastEncSeq.Store(c.encAccessSeq.Add(1))
		entry.encMu.Unlock()
		return ae, nil
	}
	entry.encMu.Unlock()

	// Slow path: serialize per-entry encoder creation outside encCacheMu.
	entry.encBuildMu.Lock()
	defer entry.encBuildMu.Unlock()

	entry.encMu.Lock()
	if ae := entry.enc; ae != nil {
		ae.refs.Add(1)
		entry.lastEncSeq.Store(c.encAccessSeq.Add(1))
		entry.encMu.Unlock()
		return ae, nil
	}
	entry.encMu.Unlock()

	enc, err := newDictEncoder(entry.dict, c.opts.EncoderConcurrency)
	if err != nil {
		return nil, err
	}
	ae := &activeEncoder{enc: enc}

	var toRelease []*activeEncoder
	c.encCacheMu.Lock()
	if entry.evicted.Load() {
		c.encCacheMu.Unlock()
		ae.refs.Store(1) // uncached one-shot lease; closed when caller calls release()
		return ae, nil
	}
	ae.refs.Store(2) // 1 owned by entry.enc + 1 leased to caller
	entry.encMu.Lock()
	entry.enc = ae
	entry.lastEncSeq.Store(c.encAccessSeq.Add(1))
	entry.encMu.Unlock()
	c.activeEncs[entry] = struct{}{}

	for len(c.activeEncs) > c.opts.MaxCachedEncoders {
		var (
			idleVictim *cachedDict
			idleSeq    uint64
			busyVictim *cachedDict
			busySeq    uint64
		)
		for cand := range c.activeEncs {
			if cand == entry {
				continue
			}
			cand.encMu.Lock()
			cae := cand.enc
			if cae == nil {
				cand.encMu.Unlock()
				delete(c.activeEncs, cand)
				continue
			}
			idle := cae.refs.Load() == 1
			cand.encMu.Unlock()

			seq := cand.lastEncSeq.Load()
			if idle {
				if idleVictim == nil || seq < idleSeq || (seq == idleSeq && cand.dict.ID < idleVictim.dict.ID) {
					idleVictim = cand
					idleSeq = seq
				}
			} else {
				if busyVictim == nil || seq < busySeq || (seq == busySeq && cand.dict.ID < busyVictim.dict.ID) {
					busyVictim = cand
					busySeq = seq
				}
			}
		}
		if len(c.activeEncs) <= c.opts.MaxCachedEncoders {
			break
		}
		victim := idleVictim
		if victim == nil {
			victim = busyVictim
		}
		if victim == nil {
			break
		}
		delete(c.activeEncs, victim)
		victim.encMu.Lock()
		detached := victim.enc
		victim.enc = nil
		victim.encMu.Unlock()
		if detached != nil {
			toRelease = append(toRelease, detached)
		}
	}
	c.encCacheMu.Unlock()

	for _, detached := range toRelease {
		detached.release()
	}
	return ae, nil
}

func (c *Codec) borrowStandalone() (*zstd.Encoder, *zstd.Decoder) {
	c.mu.RLock()
	if c.closed || c.standaloneEnc == nil || c.standaloneDec == nil {
		c.mu.RUnlock()
		return nil, nil
	}
	c.standaloneRefs.Add(1)
	enc, dec := c.standaloneEnc, c.standaloneDec
	c.mu.RUnlock()
	return enc, dec
}

func (c *Codec) releaseStandalone() {
	if c.standaloneRefs.Add(-1) == 0 && c.standaloneClosed.Load() {
		c.closeStandaloneOnce()
	}
}

func acquireScratch() *[]byte {
	return encodeScratchPool.Get().(*[]byte)
}

func releaseScratch(p *[]byte) {
	if cap(*p) <= maxPoolScratchBytes {
		*p = (*p)[:0]
		encodeScratchPool.Put(p)
	}
}

// Encode compresses plaintext using the family's active dictionary when cached, falling back to
// standalone Zstd. It returns ok=false when plaintext < MinCompressBytes, > MaxDecompressedBytes,
// or compression does not strictly shrink the payload. Returned slices are clipped (cap == len).
func (c *Codec) Encode(familyKey, plaintext string) (dictID int32, compressed []byte, ok bool) {
	if len(plaintext) < MinCompressBytes || len(plaintext) > MaxDecompressedBytes {
		c.statEncodeSkipped.Add(1)
		return 0, nil, false
	}
	src := unsafe.Slice(unsafe.StringData(plaintext), len(plaintext))
	now := time.Now().UTC()

	c.mu.RLock()
	if c.closed {
		c.mu.RUnlock()
		return 0, nil, false
	}
	activeID := c.familyActive[familyKey]
	var entry *cachedDict
	if activeID != 0 {
		if e, found := c.cache[activeID]; found {
			entry = e
			entry.refs.Add(1)
		}
	}
	c.mu.RUnlock()
	if entry != nil {
		c.touchEntry(entry, now.UnixNano())
	}

	if entry != nil {
		ae, err := c.acquireEncoder(entry)
		if err == nil {
			scratchPtr := acquireScratch()
			out := ae.enc.EncodeAll(src, (*scratchPtr)[:0])
			*scratchPtr = out
			outLen := len(out)
			ae.release()

			// Periodic drift probe: compare against standalone Zstd every driftProbeInterval encodes.
			cnt := entry.encodeCount.Add(1)
			if cnt%driftProbeInterval == 0 {
				c.probeDictDrift(familyKey, entry, src, outLen)
			} else if now.Sub(entry.dict.CreatedAt) > c.opts.DictMaxAge {
				c.markFamilyRetrain(familyKey)
			}

			if outLen < len(src) {
				cloned := bytes.Clone(out)
				releaseScratch(scratchPtr)
				c.releaseDict(entry)
				c.statEncodeDictHits.Add(1)
				c.statBytesIn.Add(int64(len(src)))
				c.statBytesOut.Add(int64(len(cloned)))
				return activeID, cloned, true
			}
			releaseScratch(scratchPtr)
		}
		c.releaseDict(entry)
	}

	sEnc, _ := c.borrowStandalone()
	if sEnc == nil {
		return 0, nil, false
	}
	scratchPtr := acquireScratch()
	out := sEnc.EncodeAll(src, (*scratchPtr)[:0])
	*scratchPtr = out
	outLen := len(out)
	if outLen < len(src) {
		cloned := bytes.Clone(out)
		releaseScratch(scratchPtr)
		c.releaseStandalone()
		c.statEncodeStandalone.Add(1)
		c.statBytesIn.Add(int64(len(src)))
		c.statBytesOut.Add(int64(len(cloned)))
		return 0, cloned, true
	}
	releaseScratch(scratchPtr)
	c.releaseStandalone()
	c.statEncodeSkipped.Add(1)
	return 0, nil, false
}

func (c *Codec) probeDictDrift(familyKey string, entry *cachedDict, src []byte, dictOutLen int) {
	sEnc, _ := c.borrowStandalone()
	if sEnc == nil {
		return
	}
	scratchPtr := acquireScratch()
	sOut := sEnc.EncodeAll(src, (*scratchPtr)[:0])
	*scratchPtr = sOut
	sLen := len(sOut)
	releaseScratch(scratchPtr)
	c.releaseStandalone()

	if dictOutLen*100 > sLen*95 {
		if entry.driftFails.Add(1) >= driftFailThreshold {
			c.markFamilyRetrain(familyKey)
		}
		return
	}
	entry.driftFails.Store(0)
	if time.Since(entry.dict.CreatedAt) > c.opts.DictMaxAge {
		c.markFamilyRetrain(familyKey)
	}
}

func (c *Codec) markFamilyRetrain(familyKey string) {
	if familyKey == "" {
		return
	}
	c.mu.Lock()
	if !c.closed && c.familyActive[familyKey] != 0 && !c.familyRetrain[familyKey] {
		c.familyRetrain[familyKey] = true
		c.statDriftRetrains.Add(1)
	}
	c.mu.Unlock()
}

// DecodeCached decompresses compressed strictly from the in-memory dictionary cache without ever
// invoking the configured lazy loader (safe to call while holding caller locks).
func (c *Codec) DecodeCached(dictID int32, compressed []byte) (string, error) {
	if len(compressed) == 0 {
		return "", nil
	}
	c.statDecodeCalls.Add(1)
	if dictID == 0 {
		_, sDec := c.borrowStandalone()
		if sDec == nil {
			c.statDecodeErrors.Add(1)
			return "", zstd.ErrDecoderClosed
		}
		out, err := decodeWith(sDec, compressed)
		c.releaseStandalone()
		if err != nil {
			c.statDecodeErrors.Add(1)
		}
		return out, err
	}
	entry := c.borrowDict(dictID)
	if entry == nil {
		c.statDecodeErrors.Add(1)
		return "", fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
	}
	out, err := decodeWith(entry.dec, compressed)
	c.releaseDict(entry)
	if err != nil {
		c.statDecodeErrors.Add(1)
	}
	return out, err
}

// Decode decompresses compressed using dictID (or standalone Zstd when dictID == 0), lazily
// fetching missing dictionaries via the configured loader with singleflight deduplication and
// enforcing MaxDecompressedBytes.
func (c *Codec) Decode(ctx context.Context, dictID int32, compressed []byte) (string, error) {
	if len(compressed) == 0 {
		return "", nil
	}
	c.statDecodeCalls.Add(1)
	if dictID == 0 {
		_, sDec := c.borrowStandalone()
		if sDec == nil {
			c.statDecodeErrors.Add(1)
			return "", zstd.ErrDecoderClosed
		}
		out, err := decodeWith(sDec, compressed)
		c.releaseStandalone()
		if err != nil {
			c.statDecodeErrors.Add(1)
		}
		return out, err
	}

	entry := c.borrowDict(dictID)
	if entry == nil {
		loaded, err := c.loadDict(ctx, dictID)
		if err != nil {
			c.statDecodeErrors.Add(1)
			return "", err
		}
		entry = loaded
	}
	out, err := decodeWith(entry.dec, compressed)
	c.releaseDict(entry)
	if err != nil {
		c.statDecodeErrors.Add(1)
	}
	return out, err
}

func (c *Codec) loadDict(ctx context.Context, dictID int32) (*cachedDict, error) {
	c.mu.RLock()
	closed := c.closed
	loader := c.loader
	c.mu.RUnlock()
	if closed {
		return nil, zstd.ErrDecoderClosed
	}
	if loader == nil {
		return nil, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
	}
	if ctx == nil {
		ctx = context.Background() //nolint:contextcheck // defensive fallback for nil caller context
	}

	key := strconv.Itoa(int(dictID))
	ch := c.sf.DoChan(key, func() (any, error) {
		if existing := c.borrowDict(dictID); existing != nil {
			snap := existing.snapshot()
			c.releaseDict(existing)
			return snap, nil
		}
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dictLoadTimeout)
		defer cancel()
		d, err := loader(loadCtx, dictID)
		if err != nil {
			return nil, err
		}
		if d == nil {
			return nil, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
		}
		cp := d.clone()
		if cp.ID == 0 {
			cp.ID = dictID
		} else if cp.ID != dictID {
			return nil, fmt.Errorf("%w: loader returned dict %d for requested %d", ErrInvalidDictionary, cp.ID, dictID)
		}
		if _, err := c.register(cp, false, false, false); err != nil {
			return nil, err
		}
		return cp, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		if entry := c.borrowDict(dictID); entry != nil {
			return entry, nil
		}
		d, ok := res.Val.(Dictionary)
		if !ok {
			return nil, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
		}
		return c.register(d, false, false, true)
	}
}
