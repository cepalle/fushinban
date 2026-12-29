// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/dict"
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
	// DefaultMaxRawDictBytes caps raw-baseline dictionary and per-sample size.
	DefaultMaxRawDictBytes = 256 << 10
	// DefaultMaxCachedDicts caps the number of LRU-cached encoder/decoder dictionary entries.
	DefaultMaxCachedDicts = 256
	// DefaultMaxSampleBufferBytes caps memory used across all per-family training reservoirs.
	DefaultMaxSampleBufferBytes = 16 << 20

	defaultRetrainCooldown = 5 * time.Minute
	minDictID              = 32768
	maxDictID              = 2147483647
	maxFamilyKeyBytes      = 128
)

var (
	// ErrInvalidDictionary is returned when a dictionary fails validation.
	ErrInvalidDictionary = errors.New("invalid output dictionary")
	// ErrDictNoImprovement is returned when neither candidate dictionary improves enough over standalone zstd.
	ErrDictNoImprovement = errors.New("dictionary does not sufficiently improve compression over standalone zstd")
	// ErrInsufficientSamples is returned when too few distinct eligible samples are provided to train.
	ErrInsufficientSamples = errors.New("insufficient distinct samples to train dictionary")
)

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

// CodecOptions configures a Codec instance.
type CodecOptions struct {
	TrainMinSamples      int
	TrainMaxSamples      int
	MaxCachedDicts       int
	MaxSampleBufferBytes int
	RetrainCooldown      time.Duration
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
	if o.MaxSampleBufferBytes <= 0 {
		o.MaxSampleBufferBytes = DefaultMaxSampleBufferBytes
	}
	if o.RetrainCooldown <= 0 {
		o.RetrainCooldown = defaultRetrainCooldown
	}
	return o
}

// FamilyKey normalizes a check's family key for dictionary grouping.
func FamilyKey(objectType, checkCommand, serviceDesc string) string {
	cmd := checkCommand
	if bang := strings.IndexByte(cmd, '!'); bang >= 0 {
		cmd = cmd[:bang]
	}
	cmd = strings.ToLower(strings.TrimSpace(baseName(cmd)))
	normDesc := strings.ToLower(strings.TrimSpace(serviceDesc))
	normObj := strings.ToLower(strings.TrimSpace(objectType))

	var key string
	if isGenericWrapper(cmd) {
		if normObj == "host" {
			key = "host:" + cmd
		} else {
			key = "svc:" + cmd + ":" + normDesc
		}
	} else {
		key = "cmd:" + cmd
	}
	if len(key) > maxFamilyKeyBytes {
		key = key[:maxFamilyKeyBytes]
	}
	return key
}

func baseName(s string) string {
	s = strings.TrimSpace(s)
	lastSlash := strings.LastIndexAny(s, `/\`)
	if lastSlash >= 0 {
		return s[lastSlash+1:]
	}
	return s
}

func isGenericWrapper(cmd string) bool {
	switch cmd {
	case "", "check_nrpe", "check_by_ssh", "check_ncpa", "check_nt", "check_wmi", "check_snmp", "check_multi":
		return true
	default:
		return false
	}
}

// DeterministicDictID maps (familyKey, content) into RFC 8878 user dictionary ID range [32768, 2147483647].
func DeterministicDictID(familyKey string, content []byte) int32 {
	h := sha256.New()
	h.Write([]byte(familyKey))
	h.Write([]byte{0})
	h.Write(content)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	span := uint64(maxDictID - minDictID + 1)
	return int32(uint64(minDictID) + uint64(binary.BigEndian.Uint32(sum[:4]))%span)
}

// TrainDictionary builds and validates either a trained Zstd dictionary or a raw-baseline dictionary
// for familyKey, selecting the candidate that yields the best compression over representative samples.
func TrainDictionary(familyKey string, samples [][]byte) (Dictionary, error) {
	seen := make(map[[sha256.Size]byte]struct{}, len(samples))
	uniqueSamples := make([][]byte, 0, len(samples))
	for _, s := range samples {
		if len(s) < MinCompressBytes {
			continue
		}
		if len(s) > DefaultMaxRawDictBytes {
			s = s[:DefaultMaxRawDictBytes]
		}
		sum := sha256.Sum256(s)
		if _, dup := seen[sum]; dup {
			continue
		}
		seen[sum] = struct{}{}
		cp := make([]byte, len(s))
		copy(cp, s)
		uniqueSamples = append(uniqueSamples, cp)
	}
	if len(uniqueSamples) < 2 {
		return Dictionary{}, fmt.Errorf("%w: got %d", ErrInsufficientSamples, len(uniqueSamples))
	}
	if len(uniqueSamples) > DefaultTrainMaxSamples {
		uniqueSamples = pickRepresentative(uniqueSamples, DefaultTrainMaxSamples)
	}

	slices.SortFunc(uniqueSamples, func(a, b []byte) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return bytes.Compare(a, b)
	})

	rawIdx := len(uniqueSamples) / 2
	rawDict := make([]byte, len(uniqueSamples[rawIdx]))
	copy(rawDict, uniqueSamples[rawIdx])
	rawID := DeterministicDictID(familyKey, rawDict)

	// Hold out unseen samples (never equal to rawDict and never fed to BuildZstdDict)
	// so candidate benchmarks cannot overfit or self-match on incompressible data.
	reps, trainSamples := splitHoldoutSamples(uniqueSamples, rawIdx)

	standaloneEnc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return Dictionary{}, fmt.Errorf("create standalone encoder: %w", err)
	}
	defer standaloneEnc.Close()

	standaloneTotal := totalEncodedSize(standaloneEnc, reps)

	rawEnc, rawDec, err := newDictCodec(Dictionary{
		ID:    rawID,
		Kind:  DictKindRaw,
		Bytes: rawDict,
	})
	if err != nil {
		return Dictionary{}, fmt.Errorf("create raw dict codec: %w", err)
	}
	defer rawEnc.Close()
	defer rawDec.Close()

	rawTotal := totalEncodedSize(rawEnc, reps)

	chosenKind := DictKindRaw
	chosenID := rawID
	chosenBytes := rawDict
	chosenTotal := rawTotal
	chosenEnc := rawEnc
	chosenDec := rawDec

	var (
		trainedEnc *zstd.Encoder
		trainedDec *zstd.Decoder
	)
	defer func() {
		if trainedEnc != nil {
			trainedEnc.Close()
		}
		if trainedDec != nil {
			trainedDec.Close()
		}
	}()

	if len(rawDict) <= DefaultMaxDictBytes && len(trainSamples) >= 4 {
		// Derive a deterministic ID before BuildZstdDict so the embedded header ID matches Dictionary.ID.
		provisionalInput := sha256Samples(trainSamples)
		trainedID := DeterministicDictID(familyKey, provisionalInput)
		trainedBytes, buildErr := dict.BuildZstdDict(trainSamples, dict.Options{
			HashBytes:   6,
			MaxDictSize: DefaultMaxDictBytes,
			ZstdLevel:   zstd.SpeedDefault,
			ZstdDictID:  uint32(trainedID),
		})
		if buildErr == nil && len(trainedBytes) > 0 {
			candEnc, candDec, codecErr := newDictCodec(Dictionary{
				ID:    trainedID,
				Kind:  DictKindZstd,
				Bytes: trainedBytes,
			})
			if codecErr == nil {
				trainedEnc = candEnc
				trainedDec = candDec
				trainedTotal := totalEncodedSize(trainedEnc, reps)
				// Prefer trained zstd when it is within 5% of raw baseline; otherwise keep raw.
				if trainedTotal*100 <= rawTotal*105 {
					chosenKind = DictKindZstd
					chosenID = trainedID
					chosenBytes = trainedBytes
					chosenTotal = trainedTotal
					chosenEnc = trainedEnc
					chosenDec = trainedDec
				}
			}
		}
	}

	// Require at least 5% improvement over standalone zstd.
	if chosenTotal*100 > standaloneTotal*95 {
		return Dictionary{}, fmt.Errorf("%w: dict=%d standalone=%d", ErrDictNoImprovement, chosenTotal, standaloneTotal)
	}

	verifySample := reps[len(reps)-1]
	encoded := chosenEnc.EncodeAll(verifySample, nil)
	decoded, err := decodeWith(chosenDec, encoded)
	if err != nil {
		return Dictionary{}, fmt.Errorf("verify dictionary round-trip decode: %w", err)
	}
	if !bytes.Equal([]byte(decoded), verifySample) {
		return Dictionary{}, errors.New("dictionary round-trip verification mismatch")
	}

	now := time.Now().UTC()
	return Dictionary{
		ID:            chosenID,
		FamilyKey:     familyKey,
		Kind:          chosenKind,
		ContentSHA256: SHA256Hex(string(chosenBytes)),
		Bytes:         chosenBytes,
		SampleCount:   len(uniqueSamples),
		CreatedAt:     now,
		LastUsedAt:    now,
	}, nil
}

func sha256Samples(samples [][]byte) []byte {
	h := sha256.New()
	var lenBuf [8]byte
	for _, s := range samples {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
		h.Write(lenBuf[:])
		h.Write(s)
	}
	return h.Sum(nil)
}

func splitHoldoutSamples(samples [][]byte, rawIdx int) (reps, train [][]byte) {
	n := len(samples)
	// Always exclude rawIdx from evaluation reps.
	evalCount := min(4, max(1, n/4))
	if n-evalCount < 1 {
		evalCount = 1
	}

	candidates := make([]int, 0, n-1)
	for i := range n {
		if i != rawIdx {
			candidates = append(candidates, i)
		}
	}
	evalSet := make(map[int]struct{}, evalCount)
	if len(candidates) <= evalCount {
		for _, idx := range candidates {
			evalSet[idx] = struct{}{}
		}
	} else if evalCount == 1 {
		evalSet[candidates[len(candidates)/2]] = struct{}{}
	} else {
		for i := range evalCount {
			pos := i * (len(candidates) - 1) / (evalCount - 1)
			evalSet[candidates[pos]] = struct{}{}
		}
	}

	reps = make([][]byte, 0, len(evalSet))
	train = make([][]byte, 0, n-len(evalSet))
	for i, s := range samples {
		if _, isEval := evalSet[i]; isEval {
			reps = append(reps, s)
		} else {
			train = append(train, s)
		}
	}
	return reps, train
}

func pickRepresentative(samples [][]byte, maxCount int) [][]byte {
	if len(samples) <= maxCount {
		return samples
	}
	out := make([][]byte, 0, maxCount)
	if maxCount == 1 {
		return append(out, samples[len(samples)/2])
	}
	for i := range maxCount {
		idx := i * (len(samples) - 1) / (maxCount - 1)
		out = append(out, samples[idx])
	}
	return out
}

func totalEncodedSize(enc *zstd.Encoder, samples [][]byte) int64 {
	var total int64
	for _, s := range samples {
		total += int64(len(enc.EncodeAll(s, nil)))
	}
	return total
}

func newDictCodec(d Dictionary) (*zstd.Encoder, *zstd.Decoder, error) {
	if d.ID <= 0 {
		return nil, nil, fmt.Errorf("%w: dict_id must be positive, got %d", ErrInvalidDictionary, d.ID)
	}
	if len(d.Bytes) == 0 {
		return nil, nil, fmt.Errorf("%w: dict %d has empty bytes", ErrInvalidDictionary, d.ID)
	}

	var (
		eOpt zstd.EOption
		dOpt zstd.DOption
	)
	switch d.Kind {
	case DictKindZstd:
		eOpt = zstd.WithEncoderDict(d.Bytes)
		dOpt = zstd.WithDecoderDicts(d.Bytes)
	case DictKindRaw:
		eOpt = zstd.WithEncoderDictRaw(uint32(d.ID), d.Bytes)
		dOpt = zstd.WithDecoderDictRaw(uint32(d.ID), d.Bytes)
	default:
		return nil, nil, fmt.Errorf("%w: unsupported kind %q", ErrInvalidDictionary, d.Kind)
	}

	enc, err := zstd.NewWriter(nil,
		eOpt,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("create dict encoder %d: %w", d.ID, err)
	}
	dec, err := zstd.NewReader(nil,
		dOpt,
		zstd.WithDecoderMaxWindow(MaxDecompressedBytes),
		zstd.WithDecoderMaxMemory(MaxDecompressedBytes),
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
	)
	if err != nil {
		enc.Close()
		return nil, nil, fmt.Errorf("create dict decoder %d: %w", d.ID, err)
	}
	return enc, dec, nil
}

func decodeWith(dec *zstd.Decoder, compressed []byte) (string, error) {
	out, err := dec.DecodeAll(compressed, nil)
	if err != nil {
		if errors.Is(err, zstd.ErrDecoderSizeExceeded) {
			return "", fmt.Errorf("%w: limit %d bytes", zstd.ErrDecoderSizeExceeded, MaxDecompressedBytes)
		}
		return "", err
	}
	if len(out) > MaxDecompressedBytes {
		return "", fmt.Errorf("%w: %d > %d", zstd.ErrDecoderSizeExceeded, len(out), MaxDecompressedBytes)
	}
	return string(out), nil
}

type cachedDict struct {
	dict    Dictionary
	enc     *zstd.Encoder
	dec     *zstd.Decoder
	elem    *list.Element
	refs    int
	evicted bool
}

type sampleState struct {
	samples       [][]byte
	seen          map[[sha256.Size]byte]struct{}
	bytes         int
	inFlight      bool
	cooldownUntil time.Time
}

// Codec provides concurrency-safe Zstd compression and decompression using per-family
// shared dictionaries, LRU caching, singleflight lazy loading, and bounded sample collection.
type Codec struct {
	opts CodecOptions

	mu                sync.Mutex
	closed            bool
	standaloneEnc     *zstd.Encoder
	standaloneDec     *zstd.Decoder
	standaloneRefs    int
	cache             map[int32]*cachedDict
	lru               *list.List
	familyActive      map[string]int32
	familyCreatedAt   map[string]time.Time
	loader            func(ctx context.Context, dictID int32) (*Dictionary, error)
	samples           map[string]*sampleState
	sampleBufferBytes int

	sf singleflight.Group
}

// NewCodec creates a Codec configured with opts.
func NewCodec(opts CodecOptions) (*Codec, error) {
	opts = opts.withDefaults()

	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, fmt.Errorf("create standalone zstd encoder: %w", err)
	}
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderMaxWindow(MaxDecompressedBytes),
		zstd.WithDecoderMaxMemory(MaxDecompressedBytes),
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
		lru:             list.New(),
		familyActive:    make(map[string]int32),
		familyCreatedAt: make(map[string]time.Time),
		samples:         make(map[string]*sampleState),
	}, nil
}

// Close releases standalone and cached encoders/decoders. Safe to call multiple times
// and concurrent with in-flight Encode/Decode calls.
func (c *Codec) Close() {
	var toClose []*cachedDict
	var closeStandaloneEnc *zstd.Encoder
	var closeStandaloneDec *zstd.Decoder

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if c.standaloneRefs == 0 {
		closeStandaloneEnc = c.standaloneEnc
		closeStandaloneDec = c.standaloneDec
		c.standaloneEnc = nil
		c.standaloneDec = nil
	}
	for id, entry := range c.cache {
		delete(c.cache, id)
		if entry.elem != nil {
			c.lru.Remove(entry.elem)
			entry.elem = nil
		}
		entry.evicted = true
		if entry.refs == 0 {
			toClose = append(toClose, entry)
		}
	}
	c.samples = make(map[string]*sampleState)
	c.sampleBufferBytes = 0
	c.mu.Unlock()

	if closeStandaloneEnc != nil {
		closeStandaloneEnc.Close()
	}
	if closeStandaloneDec != nil {
		closeStandaloneDec.Close()
	}
	for _, entry := range toClose {
		entry.enc.Close()
		entry.dec.Close()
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
	_, err := c.register(d, true, false)
	return err
}

func (c *Codec) register(d Dictionary, forceActive, borrow bool) (*cachedDict, error) {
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
	if existing, ok := c.cache[cp.ID]; ok && existing.dict.ContentSHA256 == cp.ContentSHA256 && existing.dict.Kind == cp.Kind {
		existing.dict.LastUsedAt = now
		c.lru.MoveToFront(existing.elem)
		c.updateFamilyActiveLocked(cp, forceActive)
		if borrow {
			existing.refs++
		}
		c.mu.Unlock()
		return existing, nil
	}
	c.mu.Unlock()

	enc, dec, err := newDictCodec(cp)
	if err != nil {
		return nil, err
	}

	var evicted []*cachedDict
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		enc.Close()
		dec.Close()
		return nil, zstd.ErrEncoderClosed
	}
	if existing, ok := c.cache[cp.ID]; ok {
		if existing.dict.ContentSHA256 == cp.ContentSHA256 && existing.dict.Kind == cp.Kind {
			existing.dict.LastUsedAt = now
			c.lru.MoveToFront(existing.elem)
			c.updateFamilyActiveLocked(cp, forceActive)
			if borrow {
				existing.refs++
			}
			c.mu.Unlock()
			enc.Close()
			dec.Close()
			return existing, nil
		}
		delete(c.cache, cp.ID)
		if existing.elem != nil {
			c.lru.Remove(existing.elem)
			existing.elem = nil
		}
		existing.evicted = true
		if existing.refs == 0 {
			evicted = append(evicted, existing)
		}
	}

	entry := &cachedDict{
		dict: cp,
		enc:  enc,
		dec:  dec,
	}
	if borrow {
		entry.refs = 1
	}
	entry.elem = c.lru.PushFront(entry)
	c.cache[cp.ID] = entry
	c.updateFamilyActiveLocked(cp, forceActive)

	for c.lru.Len() > c.opts.MaxCachedDicts {
		back := c.lru.Back()
		if back == nil {
			break
		}
		old, ok := back.Value.(*cachedDict)
		c.lru.Remove(back)
		if !ok || old == nil {
			continue
		}
		old.elem = nil
		delete(c.cache, old.dict.ID)
		old.evicted = true
		if old.refs == 0 {
			evicted = append(evicted, old)
		}
	}
	c.mu.Unlock()

	for _, old := range evicted {
		old.enc.Close()
		old.dec.Close()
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
		if st, ok := c.samples[d.FamilyKey]; ok && !st.inFlight {
			c.sampleBufferBytes -= st.bytes
			delete(c.samples, d.FamilyKey)
		}
	}
}

// LoadDictionaries registers a batch of dictionaries, ordered by CreatedAt ascending so the
// newest dictionary per family becomes active.
func (c *Codec) LoadDictionaries(dicts []Dictionary) {
	if len(dicts) == 0 {
		return
	}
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
	for _, d := range ordered {
		if err := c.RegisterDictionary(d); err != nil {
			continue
		}
	}
}

// ActiveDictID returns the active dictionary ID for familyKey, or 0 if none is registered.
func (c *Codec) ActiveDictID(familyKey string) int32 {
	c.mu.Lock()
	id := c.familyActive[familyKey]
	c.mu.Unlock()
	return id
}

// ListDictionaries returns cloned snapshots of all currently cached dictionaries (most-recently-used first).
func (c *Codec) ListDictionaries() []Dictionary {
	c.mu.Lock()
	out := make([]Dictionary, 0, c.lru.Len())
	for e := c.lru.Front(); e != nil; e = e.Next() {
		if entry, ok := e.Value.(*cachedDict); ok && entry != nil {
			out = append(out, entry.dict.clone())
		}
	}
	c.mu.Unlock()
	return out
}

func (c *Codec) borrowDict(dictID int32) *cachedDict {
	c.mu.Lock()
	entry, ok := c.cache[dictID]
	if !ok || c.closed {
		c.mu.Unlock()
		return nil
	}
	entry.refs++
	entry.dict.LastUsedAt = time.Now().UTC()
	c.lru.MoveToFront(entry.elem)
	c.mu.Unlock()
	return entry
}

func (c *Codec) releaseDict(entry *cachedDict) {
	var closeNow bool
	c.mu.Lock()
	entry.refs--
	if entry.evicted && entry.refs == 0 {
		closeNow = true
	}
	c.mu.Unlock()
	if closeNow {
		entry.enc.Close()
		entry.dec.Close()
	}
}

func (c *Codec) borrowStandalone() (*zstd.Encoder, *zstd.Decoder) {
	c.mu.Lock()
	if c.closed || c.standaloneEnc == nil || c.standaloneDec == nil {
		c.mu.Unlock()
		return nil, nil
	}
	c.standaloneRefs++
	enc, dec := c.standaloneEnc, c.standaloneDec
	c.mu.Unlock()
	return enc, dec
}

func (c *Codec) releaseStandalone() {
	var enc *zstd.Encoder
	var dec *zstd.Decoder
	c.mu.Lock()
	c.standaloneRefs--
	if c.closed && c.standaloneRefs == 0 {
		enc = c.standaloneEnc
		dec = c.standaloneDec
		c.standaloneEnc = nil
		c.standaloneDec = nil
	}
	c.mu.Unlock()
	if enc != nil {
		enc.Close()
	}
	if dec != nil {
		dec.Close()
	}
}

// Encode compresses plaintext using the family's active dictionary when cached, falling back to
// standalone Zstd. It returns ok=false when plaintext < MinCompressBytes or compression does not
// strictly shrink the payload.
func (c *Codec) Encode(familyKey, plaintext string) (dictID int32, compressed []byte, ok bool) {
	if len(plaintext) < MinCompressBytes {
		return 0, nil, false
	}
	src := []byte(plaintext)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, nil, false
	}
	activeID := c.familyActive[familyKey]
	var entry *cachedDict
	if activeID != 0 {
		if e, found := c.cache[activeID]; found {
			entry = e
			entry.refs++
			entry.dict.LastUsedAt = time.Now().UTC()
			c.lru.MoveToFront(entry.elem)
		}
	}
	c.mu.Unlock()

	if entry != nil {
		out := entry.enc.EncodeAll(src, nil)
		c.releaseDict(entry)
		if len(out) < len(src) {
			return activeID, out, true
		}
	}

	sEnc, _ := c.borrowStandalone()
	if sEnc == nil {
		return 0, nil, false
	}
	out := sEnc.EncodeAll(src, nil)
	c.releaseStandalone()
	if len(out) < len(src) {
		return 0, out, true
	}
	return 0, nil, false
}

// Decode decompresses compressed using dictID (or standalone Zstd when dictID == 0), lazily
// fetching missing dictionaries via the configured loader with singleflight deduplication and
// enforcing MaxDecompressedBytes.
func (c *Codec) Decode(ctx context.Context, dictID int32, compressed []byte) (string, error) {
	if len(compressed) == 0 {
		return "", nil
	}
	if dictID == 0 {
		_, sDec := c.borrowStandalone()
		if sDec == nil {
			return "", zstd.ErrDecoderClosed
		}
		out, err := decodeWith(sDec, compressed)
		c.releaseStandalone()
		return out, err
	}

	entry := c.borrowDict(dictID)
	if entry == nil {
		loaded, err := c.loadDict(ctx, dictID)
		if err != nil {
			return "", err
		}
		entry = loaded
	}
	out, err := decodeWith(entry.dec, compressed)
	c.releaseDict(entry)
	return out, err
}

func (c *Codec) loadDict(ctx context.Context, dictID int32) (*cachedDict, error) {
	c.mu.Lock()
	closed := c.closed
	loader := c.loader
	c.mu.Unlock()
	if closed {
		return nil, zstd.ErrDecoderClosed
	}
	if loader == nil {
		return nil, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
	}

	key := strconv.Itoa(int(dictID))
	val, err, _ := c.sf.Do(key, func() (any, error) {
		if existing := c.borrowDict(dictID); existing != nil {
			c.releaseDict(existing)
			return existing.dict, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d, err := loader(ctx, dictID)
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
		if _, err := c.register(cp, false, false); err != nil {
			return nil, err
		}
		return cp, nil
	})
	if err != nil {
		return nil, err
	}
	if entry := c.borrowDict(dictID); entry != nil {
		return entry, nil
	}
	d, ok := val.(Dictionary)
	if !ok {
		return nil, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
	}
	return c.register(d, false, true)
}

// RecordSample records plaintext in the bounded per-family training reservoir.
// When enough distinct samples are collected, it returns cloned samples and shouldTrain=true,
// marking the family in-flight until MarkTrainingDone is called.
func (c *Codec) RecordSample(familyKey, plaintext string) (samples [][]byte, shouldTrain bool) {
	if familyKey == "" || len(plaintext) < MinCompressBytes {
		return nil, false
	}
	if len(plaintext) > DefaultMaxRawDictBytes {
		plaintext = plaintext[:DefaultMaxRawDictBytes]
	}

	sum := sha256.Sum256([]byte(plaintext))
	now := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed || c.familyActive[familyKey] != 0 {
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

	if c.sampleBufferBytes+len(plaintext) > c.opts.MaxSampleBufferBytes {
		if len(st.samples) == 0 {
			delete(c.samples, familyKey)
		}
		return nil, false
	}

	cp := make([]byte, len(plaintext))
	copy(cp, plaintext)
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

// MarkTrainingDone clears a family's in-flight training flag and applies a retry cooldown on failure.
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
		if st != nil {
			c.sampleBufferBytes -= st.bytes
			delete(c.samples, familyKey)
		}
		return
	}
	if st == nil {
		st = &sampleState{}
		c.samples[familyKey] = st
	}
	st.inFlight = false
	st.cooldownUntil = time.Now().Add(c.opts.RetrainCooldown)
	if st.seen == nil {
		st.seen = make(map[[sha256.Size]byte]struct{}, c.opts.TrainMinSamples)
	}
}
