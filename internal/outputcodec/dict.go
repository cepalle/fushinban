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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/dict"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sync/singleflight"

	"github.com/cepalle/shinken-go/internal/redact"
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
	// DefaultMaxFamilies caps the number of active/tracked dictionary families globally.
	DefaultMaxFamilies = 512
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
	minDictID              = 32768
	maxDictID              = 2147483647
	maxFamilyKeyBytes      = 128

	zstdFrameMagic uint32 = 0xFD2FB528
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
	MaxFamilies          int
	MaxSampleBufferBytes int
	RetrainCooldown      time.Duration
	EncoderConcurrency   int
	DecoderConcurrency   int
	DictMaxAge           time.Duration
}

func defaultDictConcurrency() int {
	n := runtime.GOMAXPROCS(0) / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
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
	if o.MaxFamilies <= 0 {
		o.MaxFamilies = DefaultMaxFamilies
	}
	if o.MaxSampleBufferBytes <= 0 {
		o.MaxSampleBufferBytes = DefaultMaxSampleBufferBytes
	}
	if o.RetrainCooldown <= 0 {
		o.RetrainCooldown = defaultRetrainCooldown
	}
	if o.EncoderConcurrency <= 0 {
		o.EncoderConcurrency = defaultDictConcurrency()
	}
	if o.DecoderConcurrency <= 0 {
		o.DecoderConcurrency = defaultDictConcurrency()
	}
	if o.DictMaxAge <= 0 {
		o.DictMaxAge = DefaultDictMaxAge
	}
	return o
}

// FamilyKey normalizes a check's family key for dictionary grouping (unscoped/All realm).
func FamilyKey(objectType, checkCommand, serviceDesc string) string {
	return FamilyKeyForRealm("", objectType, checkCommand, serviceDesc)
}

// FamilyKeyForRealm normalizes a check's family key, prefixing non-"All" realms with "r:<realm>:"
// so dictionaries remain strictly tenant/realm-isolated.
func FamilyKeyForRealm(realm, objectType, checkCommand, serviceDesc string) string {
	cmd := checkCommand
	if bang := strings.IndexByte(cmd, '!'); bang >= 0 {
		cmd = cmd[:bang]
	}
	cmd = strings.TrimSpace(cmd)
	if sp := strings.IndexAny(cmd, " \t"); sp >= 0 {
		cmd = cmd[:sp]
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
	normRealm := strings.ToLower(strings.TrimSpace(realm))
	if normRealm != "" && normRealm != "all" {
		key = "r:" + normRealm + ":" + key
	}
	key = strings.ToValidUTF8(key, "")
	return truncateUTF8(key, maxFamilyKeyBytes)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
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
	if cmd == "" {
		return true
	}
	switch cmd {
	case "sh", "bash", "dash", "zsh", "env", "sudo",
		"python", "python2", "python3", "perl", "ruby",
		"node", "php", "powershell", "pwsh":
		return true
	}
	for _, prefix := range []string{
		"check_nrpe",
		"check_by_ssh",
		"check_ncpa",
		"check_nt",
		"check_wmi",
		"check_snmp",
		"check_multi",
		"check_centreon_",
		"check_nscp",
	} {
		if strings.HasPrefix(cmd, prefix) {
			return true
		}
	}
	return false
}

// DeterministicDictID maps (familyKey, content) into RFC 8878 user dictionary ID range [32768, 2147483647].
func DeterministicDictID(familyKey string, content []byte) int32 {
	return deterministicDictIDWithSalt(familyKey, content, 0)
}

func deterministicDictIDWithSalt(familyKey string, content []byte, salt int) int32 {
	h := sha256.New()
	h.Write([]byte(familyKey))
	h.Write([]byte{0})
	if salt != 0 {
		var sBuf [8]byte
		binary.BigEndian.PutUint64(sBuf[:], uint64(salt))
		h.Write(sBuf[:])
		h.Write([]byte{0})
	}
	h.Write(content)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	span := uint64(maxDictID - minDictID + 1)
	return int32(uint64(minDictID) + uint64(binary.BigEndian.Uint32(sum[:4]))%span)
}

// ValidateZstdFrame verifies in O(1) time that blob begins with a valid RFC 8878 Zstd frame header
// whose embedded dictionary ID matches expectedDictID (0 when standalone).
func ValidateZstdFrame(blob []byte, expectedDictID int32) error {
	if expectedDictID < 0 {
		return fmt.Errorf("%w: negative expected dict_id %d", ErrInvalidFrame, expectedDictID)
	}
	if len(blob) < 6 {
		return fmt.Errorf("%w: truncated frame (%d bytes)", ErrInvalidFrame, len(blob))
	}
	if binary.LittleEndian.Uint32(blob[:4]) != zstdFrameMagic {
		return fmt.Errorf("%w: bad magic", ErrInvalidFrame)
	}
	fhd := blob[4]
	if (fhd & 0x08) != 0 {
		return fmt.Errorf("%w: reserved frame header bit set", ErrInvalidFrame)
	}
	singleSegment := (fhd & 0x20) != 0
	dictIDFlag := fhd & 0x03
	off := 5
	if !singleSegment {
		off++ // Window_Descriptor byte
	}
	var dictIDLen int
	switch dictIDFlag {
	case 0:
		dictIDLen = 0
	case 1:
		dictIDLen = 1
	case 2:
		dictIDLen = 2
	case 3:
		dictIDLen = 4
	}
	if off+dictIDLen >= len(blob) {
		return fmt.Errorf("%w: truncated frame header", ErrInvalidFrame)
	}
	var gotID uint32
	switch dictIDLen {
	case 1:
		gotID = uint32(blob[off])
	case 2:
		gotID = uint32(binary.LittleEndian.Uint16(blob[off : off+2]))
	case 4:
		gotID = binary.LittleEndian.Uint32(blob[off : off+4])
	}
	if gotID != uint32(expectedDictID) {
		return fmt.Errorf("%w: frame dict_id %d != expected %d", ErrInvalidFrame, gotID, expectedDictID)
	}
	return nil
}

func newRuntimeEncoderOptions(extra ...zstd.EOption) []zstd.EOption {
	opts := make([]zstd.EOption, 0, 4+len(extra))
	opts = append(opts, extra...)
	opts = append(opts,
		zstd.WithEncoderLevel(zstd.SpeedFastest),
		zstd.WithWindowSize(EncoderWindowSize),
		zstd.WithLowerEncoderMem(true),
	)
	return opts
}

// TrainDictionary builds and validates either a trained Zstd dictionary or a raw-baseline dictionary
// for familyKey, redacting secrets before sampling and selecting the candidate that yields the best
// compression over holdout samples.
func TrainDictionary(familyKey string, samples [][]byte) (Dictionary, error) {
	return TrainDictionaryWithSalt(familyKey, samples, 0)
}

// TrainDictionaryWithSalt behaves like TrainDictionary while salting the deterministic dict ID so
// rare 31-bit ID collisions can be retried deterministically.
func TrainDictionaryWithSalt(familyKey string, samples [][]byte, salt int) (Dictionary, error) {
	seen := make(map[[sha256.Size]byte]struct{}, len(samples))
	uniqueSamples := make([][]byte, 0, len(samples))
	for _, s := range samples {
		redacted := redact.SecretOutputString(string(s))
		if len(redacted) < MinCompressBytes {
			continue
		}
		if len(redacted) > DefaultMaxRawDictBytes {
			redacted = redacted[:DefaultMaxRawDictBytes]
		}
		sum := sha256.Sum256([]byte(redacted))
		if _, dup := seen[sum]; dup {
			continue
		}
		seen[sum] = struct{}{}
		uniqueSamples = append(uniqueSamples, []byte(redacted))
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
	rawID := deterministicDictIDWithSalt(familyKey, rawDict, salt)

	// Hold out unseen samples (never equal to rawDict and never fed to BuildZstdDict)
	// so candidate benchmarks cannot overfit or self-match on incompressible data.
	reps, trainSamples := splitHoldoutSamples(uniqueSamples, rawIdx)

	standaloneEnc, err := zstd.NewWriter(nil, newRuntimeEncoderOptions(zstd.WithEncoderConcurrency(1))...)
	if err != nil {
		return Dictionary{}, fmt.Errorf("create standalone encoder: %w", err)
	}
	defer standaloneEnc.Close()

	standaloneTotal := totalEncodedSize(standaloneEnc, reps)

	rawEnc, err := newDictEncoder(Dictionary{
		ID:    rawID,
		Kind:  DictKindRaw,
		Bytes: rawDict,
	}, 1)
	if err != nil {
		return Dictionary{}, fmt.Errorf("create raw dict encoder: %w", err)
	}
	defer rawEnc.Close()
	rawDec, err := newDictDecoder(Dictionary{
		ID:    rawID,
		Kind:  DictKindRaw,
		Bytes: rawDict,
	}, 1)
	if err != nil {
		return Dictionary{}, fmt.Errorf("create raw dict decoder: %w", err)
	}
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

	if len(trainSamples) >= 4 {
		// Derive a deterministic ID before BuildZstdDict so the embedded header ID matches Dictionary.ID.
		provisionalInput := sha256Samples(trainSamples)
		trainedID := deterministicDictIDWithSalt(familyKey, provisionalInput, salt)
		trainedBytes, buildErr := dict.BuildZstdDict(trainSamples, dict.Options{
			HashBytes:   6,
			MaxDictSize: DefaultMaxDictBytes,
			ZstdLevel:   zstd.SpeedFastest,
			ZstdDictID:  uint32(trainedID),
		})
		if buildErr == nil && len(trainedBytes) > 0 {
			candDict := Dictionary{
				ID:    trainedID,
				Kind:  DictKindZstd,
				Bytes: trainedBytes,
			}
			candEnc, eErr := newDictEncoder(candDict, 1)
			if eErr == nil {
				candDec, dErr := newDictDecoder(candDict, 1)
				if dErr != nil {
					candEnc.Close()
				} else {
					trainedEnc = candEnc
					trainedDec = candDec
					trainedTotal := totalEncodedSize(trainedEnc, reps)
					// Prefer trained zstd when it is within 5% of raw baseline; otherwise keep redacted raw.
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
	}

	// Require at least 5% improvement over standalone zstd.
	if chosenTotal*100 > standaloneTotal*95 {
		return Dictionary{}, fmt.Errorf("%w: dict=%d standalone=%d", ErrDictNoImprovement, chosenTotal, standaloneTotal)
	}

	verifySample := reps[len(reps)-1]
	encoded := chosenEnc.EncodeAll(verifySample, nil)
	if err := ValidateZstdFrame(encoded, chosenID); err != nil {
		return Dictionary{}, fmt.Errorf("verify dictionary frame header: %w", err)
	}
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
	var scratch []byte
	for _, s := range samples {
		scratch = enc.EncodeAll(s, scratch[:0])
		total += int64(len(scratch))
	}
	return total
}

func validateDictMeta(d Dictionary) error {
	if d.ID <= 0 {
		return fmt.Errorf("%w: dict_id must be positive, got %d", ErrInvalidDictionary, d.ID)
	}
	if len(d.Bytes) == 0 {
		return fmt.Errorf("%w: dict %d has empty bytes", ErrInvalidDictionary, d.ID)
	}
	if d.Kind != DictKindZstd && d.Kind != DictKindRaw {
		return fmt.Errorf("%w: unsupported kind %q", ErrInvalidDictionary, d.Kind)
	}
	return nil
}

func newDictDecoder(d Dictionary, decConc int) (*zstd.Decoder, error) {
	if err := validateDictMeta(d); err != nil {
		return nil, err
	}
	if decConc <= 0 {
		decConc = 1
	}
	var dOpt zstd.DOption
	switch d.Kind {
	case DictKindZstd:
		dOpt = zstd.WithDecoderDicts(d.Bytes)
	case DictKindRaw:
		dOpt = zstd.WithDecoderDictRaw(uint32(d.ID), d.Bytes)
	}
	dec, err := zstd.NewReader(nil,
		dOpt,
		zstd.WithDecoderMaxWindow(MaxDecompressedBytes),
		zstd.WithDecoderMaxMemory(MaxDecompressedBytes),
		zstd.WithDecoderConcurrency(decConc),
		zstd.WithDecoderLowmem(true),
	)
	if err != nil {
		return nil, fmt.Errorf("create dict decoder %d: %w", d.ID, err)
	}
	return dec, nil
}

func newDictEncoder(d Dictionary, encConc int) (*zstd.Encoder, error) {
	if err := validateDictMeta(d); err != nil {
		return nil, err
	}
	if encConc <= 0 {
		encConc = 1
	}
	var eOpt zstd.EOption
	switch d.Kind {
	case DictKindZstd:
		eOpt = zstd.WithEncoderDict(d.Bytes)
	case DictKindRaw:
		eOpt = zstd.WithEncoderDictRaw(uint32(d.ID), d.Bytes)
	}
	enc, err := zstd.NewWriter(nil, newRuntimeEncoderOptions(eOpt, zstd.WithEncoderConcurrency(encConc))...)
	if err != nil {
		return nil, fmt.Errorf("create dict encoder %d: %w", d.ID, err)
	}
	return enc, nil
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
	dict             Dictionary // immutable after creation; LastUsedAt read from lastUsedUnixNano
	lastUsedUnixNano atomic.Int64
	encodeCount      atomic.Uint64
	driftFails       atomic.Int32

	encMu sync.Mutex
	enc   *zstd.Encoder // lazily allocated on first Encode

	dec     *zstd.Decoder
	elem    *list.Element
	refs    int
	evicted bool
}

func (e *cachedDict) getOrCreateEncoder(encConc int) (*zstd.Encoder, error) {
	e.encMu.Lock()
	defer e.encMu.Unlock()
	if e.enc != nil {
		return e.enc, nil
	}
	enc, err := newDictEncoder(e.dict, encConc)
	if err != nil {
		return nil, err
	}
	e.enc = enc
	return enc, nil
}

func (e *cachedDict) closeResources() {
	e.encMu.Lock()
	enc := e.enc
	e.enc = nil
	e.encMu.Unlock()
	if enc != nil {
		enc.Close()
	}
	if e.dec != nil {
		e.dec.Close()
	}
}

func (e *cachedDict) snapshot() Dictionary {
	cp := e.dict.clone()
	if ns := e.lastUsedUnixNano.Load(); ns > 0 {
		cp.LastUsedAt = time.Unix(0, ns).UTC()
	}
	return cp
}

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
// singleflight lazy loading, and bounded sample collection.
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
	familyRetrain     map[string]bool
	touched           map[int32]struct{}
	loader            func(ctx context.Context, dictID int32) (*Dictionary, error)
	samples           map[string]*sampleState
	sampleBufferBytes int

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
	sEncConc := min(max(runtime.GOMAXPROCS(0), 2), 8)
	enc, err := zstd.NewWriter(nil, newRuntimeEncoderOptions(zstd.WithEncoderConcurrency(sEncConc))...)
	if err != nil {
		return nil, fmt.Errorf("create standalone zstd encoder: %w", err)
	}
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderMaxWindow(MaxDecompressedBytes),
		zstd.WithDecoderMaxMemory(MaxDecompressedBytes),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderConcurrency(opts.DecoderConcurrency),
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
		familyRetrain:   make(map[string]bool),
		touched:         make(map[int32]struct{}),
		samples:         make(map[string]*sampleState),
	}, nil
}

// Stats returns a snapshot of codec telemetry.
func (c *Codec) Stats() CodecStats {
	c.mu.Lock()
	dictCount := len(c.cache)
	c.mu.Unlock()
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
	c.familyActive = make(map[string]int32)
	c.familyCreatedAt = make(map[string]time.Time)
	c.familyRetrain = make(map[string]bool)
	c.touched = make(map[int32]struct{})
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
		entry.closeResources()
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
	if existing, ok := c.cache[cp.ID]; ok && existing.dict.ContentSHA256 == cp.ContentSHA256 && existing.dict.Kind == cp.Kind {
		existing.lastUsedUnixNano.Store(now.UnixNano())
		c.lru.MoveToFront(existing.elem)
		if updateActive {
			c.updateFamilyActiveLocked(cp, forceActive)
		}
		if borrow {
			existing.refs++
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
		if existing.dict.ContentSHA256 == cp.ContentSHA256 && existing.dict.Kind == cp.Kind {
			existing.lastUsedUnixNano.Store(now.UnixNano())
			c.lru.MoveToFront(existing.elem)
			if updateActive {
				c.updateFamilyActiveLocked(cp, forceActive)
			}
			if borrow {
				existing.refs++
			}
			c.mu.Unlock()
			dec.Close()
			return existing, nil
		}
		delete(c.cache, cp.ID)
		if existing.elem != nil {
			c.lru.Remove(existing.elem)
			existing.elem = nil
		}
		existing.evicted = true
		if c.familyActive[existing.dict.FamilyKey] == existing.dict.ID {
			delete(c.familyActive, existing.dict.FamilyKey)
			delete(c.familyCreatedAt, existing.dict.FamilyKey)
		}
		if existing.refs == 0 {
			evicted = append(evicted, existing)
		}
	}

	entry := &cachedDict{
		dict: cp,
		dec:  dec,
	}
	entry.lastUsedUnixNano.Store(cp.LastUsedAt.UnixNano())
	if borrow {
		entry.refs = 1
	}
	entry.elem = c.lru.PushFront(entry)
	c.cache[cp.ID] = entry
	if updateActive {
		c.updateFamilyActiveLocked(cp, forceActive)
	}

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
		c.statEvictions.Add(1)
		if c.familyActive[old.dict.FamilyKey] == old.dict.ID {
			delete(c.familyActive, old.dict.FamilyKey)
			delete(c.familyCreatedAt, old.dict.FamilyKey)
		}
		if old.refs == 0 {
			evicted = append(evicted, old)
		}
	}
	c.mu.Unlock()

	for _, old := range evicted {
		old.closeResources()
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
		}
		if _, pinned := pinnedIDs[id]; pinned {
			continue
		}
		delete(c.cache, id)
		if entry.elem != nil {
			c.lru.Remove(entry.elem)
			entry.elem = nil
		}
		entry.evicted = true
		c.statEvictions.Add(1)
		if entry.refs == 0 {
			toEvict = append(toEvict, entry)
		}
	}
	c.mu.Unlock()
	for _, old := range toEvict {
		old.closeResources()
	}

	for _, d := range ordered {
		c.mu.Lock()
		existing, ok := c.cache[d.ID]
		unchanged := ok && existing.dict.ContentSHA256 == d.ContentSHA256 && existing.dict.Kind == d.Kind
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
		if entry.elem != nil {
			c.lru.Remove(entry.elem)
			entry.elem = nil
		}
		entry.evicted = true
		c.statEvictions.Add(1)
		if c.familyActive[entry.dict.FamilyKey] == dictID {
			delete(c.familyActive, entry.dict.FamilyKey)
			delete(c.familyCreatedAt, entry.dict.FamilyKey)
		}
		if entry.refs == 0 {
			old = entry
		}
	}
	c.mu.Unlock()
	if old != nil {
		old.closeResources()
	}
}

// HasDict reports whether dictID is currently cached.
func (c *Codec) HasDict(dictID int32) bool {
	c.mu.Lock()
	_, ok := c.cache[dictID]
	c.mu.Unlock()
	return ok
}

// GetCachedDictFamily returns the family key of cached dictID if present.
func (c *Codec) GetCachedDictFamily(dictID int32) (familyKey string, ok bool) {
	c.mu.Lock()
	if entry, found := c.cache[dictID]; found {
		familyKey = entry.dict.FamilyKey
		ok = true
	}
	c.mu.Unlock()
	return familyKey, ok
}

// DrainTouchedDictIDs returns and clears dictionary IDs used since the last drain.
func (c *Codec) DrainTouchedDictIDs() []int32 {
	c.mu.Lock()
	if len(c.touched) == 0 {
		c.mu.Unlock()
		return nil
	}
	out := make([]int32, 0, len(c.touched))
	for id := range c.touched {
		out = append(out, id)
	}
	clear(c.touched)
	c.mu.Unlock()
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
	c.mu.Lock()
	id := c.familyActive[familyKey]
	if id != 0 {
		if _, ok := c.cache[id]; !ok {
			delete(c.familyActive, familyKey)
			delete(c.familyCreatedAt, familyKey)
			id = 0
		}
	}
	c.mu.Unlock()
	return id
}

// NeedsSample reports whether familyKey is currently eligible to receive training samples.
func (c *Codec) NeedsSample(familyKey string) bool {
	if familyKey == "" {
		return false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	activeID := c.familyActive[familyKey]
	if activeID != 0 {
		if entry, ok := c.cache[activeID]; ok {
			if !c.familyRetrain[familyKey] && time.Since(entry.dict.CreatedAt) <= c.opts.DictMaxAge {
				return false
			}
		} else {
			delete(c.familyActive, familyKey)
			delete(c.familyCreatedAt, familyKey)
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
	return c.sampleBufferBytes < c.opts.MaxSampleBufferBytes
}

// ListDictionaries returns cloned snapshots of all currently cached dictionaries (most-recently-used first).
func (c *Codec) ListDictionaries() []Dictionary {
	c.mu.Lock()
	out := make([]Dictionary, 0, c.lru.Len())
	for e := c.lru.Front(); e != nil; e = e.Next() {
		if entry, ok := e.Value.(*cachedDict); ok && entry != nil {
			out = append(out, entry.snapshot())
		}
	}
	c.mu.Unlock()
	return out
}

func (c *Codec) borrowDict(dictID int32) *cachedDict {
	now := time.Now().UTC()
	c.mu.Lock()
	entry, ok := c.cache[dictID]
	if !ok || c.closed {
		c.mu.Unlock()
		return nil
	}
	entry.refs++
	entry.lastUsedUnixNano.Store(now.UnixNano())
	c.touched[dictID] = struct{}{}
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
		entry.closeResources()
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
	src := []byte(plaintext)
	now := time.Now().UTC()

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
			entry.lastUsedUnixNano.Store(now.UnixNano())
			c.touched[activeID] = struct{}{}
			c.lru.MoveToFront(entry.elem)
		} else {
			delete(c.familyActive, familyKey)
			delete(c.familyCreatedAt, familyKey)
		}
	}
	c.mu.Unlock()

	if entry != nil {
		enc, err := entry.getOrCreateEncoder(c.opts.EncoderConcurrency)
		if err == nil {
			scratchPtr := acquireScratch()
			out := enc.EncodeAll(src, (*scratchPtr)[:0])
			*scratchPtr = out
			outLen := len(out)

			// Periodic drift probe: compare against standalone Zstd every driftProbeInterval encodes.
			cnt := entry.encodeCount.Add(1)
			if cnt%driftProbeInterval == 0 {
				c.probeDictDrift(familyKey, entry, src, outLen)
			} else if time.Since(entry.dict.CreatedAt) > c.opts.DictMaxAge {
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
	if !c.closed && !c.familyRetrain[familyKey] {
		c.familyRetrain[familyKey] = true
		c.statDriftRetrains.Add(1)
	}
	c.mu.Unlock()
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
	if ctx == nil {
		ctx = context.Background()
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

// RecordSample redacts secrets and records plaintext in the bounded per-family training reservoir.
// When enough distinct samples are collected, it returns cloned samples and shouldTrain=true,
// marking the family in-flight until MarkTrainingDone is called.
func (c *Codec) RecordSample(familyKey, plaintext string) (samples [][]byte, shouldTrain bool) {
	if familyKey == "" || len(plaintext) < MinCompressBytes {
		return nil, false
	}
	redacted := redact.SecretOutputString(plaintext)
	if len(redacted) < MinCompressBytes {
		return nil, false
	}
	if len(redacted) > DefaultMaxRawDictBytes {
		redacted = redacted[:DefaultMaxRawDictBytes]
	}

	sum := sha256.Sum256([]byte(redacted))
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
