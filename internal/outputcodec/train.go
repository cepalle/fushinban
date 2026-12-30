// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/klauspost/compress/dict"
	"github.com/klauspost/compress/zstd"

	"github.com/cepalle/shinken-go/internal/redact"
)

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
	return trainDictionaryWithSalt(familyKey, samples, salt, false)
}

// TrainPreRedactedDictionaryWithSalt trains a dictionary from samples that have already been
// redacted (e.g. via Codec.RecordSample), avoiding redundant double-redaction and copies.
func TrainPreRedactedDictionaryWithSalt(familyKey string, samples [][]byte, salt int) (Dictionary, error) {
	return trainDictionaryWithSalt(familyKey, samples, salt, true)
}

func trainDictionaryWithSalt(familyKey string, samples [][]byte, salt int, preRedacted bool) (Dictionary, error) {
	seen := make(map[[sha256.Size]byte]struct{}, len(samples))
	uniqueSamples := make([][]byte, 0, len(samples))
	for _, s := range samples {
		var sample []byte
		if preRedacted {
			sample = s
		} else {
			sample = []byte(redact.SecretOutputString(string(s)))
		}
		if len(sample) < MinCompressBytes {
			continue
		}
		if len(sample) > DefaultMaxRawDictBytes {
			sample = sample[:DefaultMaxRawDictBytes]
		}
		sum := sha256.Sum256(sample)
		if _, dup := seen[sum]; dup {
			continue
		}
		seen[sum] = struct{}{}
		uniqueSamples = append(uniqueSamples, sample)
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

// ValidateDictionary verifies dictionary metadata and checks that a Zstd decoder can be built from Bytes.
func ValidateDictionary(d Dictionary) error {
	dec, err := newDictDecoder(d, 1)
	if err != nil {
		return err
	}
	dec.Close()
	return nil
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
	scratchPtr := encodeScratchPool.Get().(*[]byte)
	out, err := dec.DecodeAll(compressed, (*scratchPtr)[:0])
	*scratchPtr = out
	if err != nil {
		releaseScratch(scratchPtr)
		if errors.Is(err, zstd.ErrDecoderSizeExceeded) {
			return "", fmt.Errorf("%w: limit %d bytes", zstd.ErrDecoderSizeExceeded, MaxDecompressedBytes)
		}
		return "", err
	}
	if len(out) > MaxDecompressedBytes {
		releaseScratch(scratchPtr)
		return "", fmt.Errorf("%w: %d > %d", zstd.ErrDecoderSizeExceeded, len(out), MaxDecompressedBytes)
	}
	res := string(out)
	releaseScratch(scratchPtr)
	return res, nil
}
