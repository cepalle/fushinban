// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	outputTrainQueueCap   = 16
	outputDictSaveTimeout = 10 * time.Second
)

type outputTrainJob struct {
	familyKey string
	samples   [][]byte
}

type preEncodedLongOutput struct {
	mode   string
	dictID int32
	sha256 string
	blob   []byte
}

// OutputCodec exposes the Store's shared Zstd dictionary codec for long_output mutualization.
func (s *Store) OutputCodec() *outputcodec.Codec {
	if s == nil {
		return nil
	}
	return s.outputCodec
}

// SaveOutputDictionary persists a shared Zstd or raw-baseline output dictionary.
// Re-saving an identical dict_id with the same content_sha256 refreshes last_used_at;
// a hash collision on an existing dict_id returns store.ErrConflict.
func (s *Store) SaveOutputDictionary(ctx context.Context, dict outputcodec.Dictionary) error {
	if dict.ID <= 0 {
		return fmt.Errorf("%w: output dictionary id must be positive, got %d", store.ErrValidation, dict.ID)
	}
	familyKey := textenc.SanitizeUTF8(dict.FamilyKey)
	if familyKey == "" {
		return fmt.Errorf("%w: output dictionary family_key is required", store.ErrValidation)
	}
	if dict.Kind != outputcodec.DictKindZstd && dict.Kind != outputcodec.DictKindRaw {
		return fmt.Errorf("%w: unsupported output dictionary kind %q", store.ErrValidation, dict.Kind)
	}
	if len(dict.Bytes) == 0 {
		return fmt.Errorf("%w: output dictionary %d bytes are empty", store.ErrValidation, dict.ID)
	}

	contentSHA := textenc.SanitizeUTF8(dict.ContentSHA256)
	if contentSHA == "" {
		contentSHA = outputcodec.SHA256Hex(string(dict.Bytes))
	}
	createdAt := dict.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	lastUsedAt := dict.LastUsedAt
	if lastUsedAt.IsZero() {
		lastUsedAt = createdAt
	}

	tag, err := s.pool.Exec(ctx, `
		INSERT INTO output_dictionaries (
			dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (dict_id) DO UPDATE SET
			last_used_at = NOW()
		WHERE output_dictionaries.content_sha256 = EXCLUDED.content_sha256
	`, dict.ID, familyKey, dict.Kind, contentSHA, dict.Bytes, dict.SampleCount, createdAt, lastUsedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: output dictionary %d exists with different content_sha256", store.ErrConflict, dict.ID)
	}
	return nil
}

// GetOutputDictionary loads a single output dictionary by ID, returning store.ErrNotFound if missing.
func (s *Store) GetOutputDictionary(ctx context.Context, dictID int32) (*outputcodec.Dictionary, error) {
	var d outputcodec.Dictionary
	err := s.pool.QueryRow(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM output_dictionaries
		WHERE dict_id = $1
	`, dictID).Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &d, nil
}

// ListOutputDictionaries returns all persisted output dictionaries ordered from oldest to newest
// so Codec.LoadDictionaries activates the newest dictionary per family.
func (s *Store) ListOutputDictionaries(ctx context.Context) ([]outputcodec.Dictionary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM output_dictionaries
		ORDER BY created_at ASC, dict_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []outputcodec.Dictionary
	for rows.Next() {
		var d outputcodec.Dictionary
		if err := rows.Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// TouchOutputDictionary refreshes last_used_at for dictID to protect active dictionaries from pruning.
func (s *Store) TouchOutputDictionary(ctx context.Context, dictID int32) error {
	_, err := s.pool.Exec(ctx, "UPDATE output_dictionaries SET last_used_at = NOW() WHERE dict_id = $1", dictID)
	return err
}

func (s *Store) maybeSampleLongOutput(familyKey, plaintext string) {
	if s == nil || s.outputCodec == nil || s.trainCh == nil {
		return
	}
	samples, shouldTrain := s.outputCodec.RecordSample(familyKey, plaintext)
	if !shouldTrain {
		return
	}
	select {
	case s.trainCh <- outputTrainJob{familyKey: familyKey, samples: samples}:
	default:
		s.outputCodec.MarkTrainingDone(familyKey, false)
	}
}

func (s *Store) runOutputDictTrainer(ctx context.Context) {
	defer s.trainWG.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-s.trainCh:
			s.trainAndPersistOutputDict(ctx, job)
		}
	}
}

func (s *Store) trainAndPersistOutputDict(ctx context.Context, job outputTrainJob) {
	ok := false
	defer func() {
		if s.outputCodec != nil {
			s.outputCodec.MarkTrainingDone(job.familyKey, ok)
		}
	}()
	if ctx.Err() != nil {
		return
	}
	dict, err := outputcodec.TrainDictionary(job.familyKey, job.samples)
	if err != nil {
		if !errors.Is(err, outputcodec.ErrDictNoImprovement) && !errors.Is(err, outputcodec.ErrInsufficientSamples) {
			slog.Warn("output dictionary training failed", "family_key", job.familyKey, "error", err)
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(ctx, outputDictSaveTimeout)
	err = s.SaveOutputDictionary(saveCtx, dict)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("persist output dictionary failed", "family_key", job.familyKey, "dict_id", dict.ID, "error", err)
		}
		return
	}
	if err := s.outputCodec.RegisterDictionary(dict); err != nil {
		if ctx.Err() == nil {
			slog.Warn("register output dictionary failed", "family_key", job.familyKey, "dict_id", dict.ID, "error", err)
		}
		return
	}
	ok = true
}

func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

func (s *Store) encodeLongOutputForWrite(ctx context.Context, familyKey, longOut string, pre *preEncodedLongOutput) (plainText string, dictID int32, blob []byte, shaHex string) {
	if pre != nil {
		preSHA := textenc.SanitizeUTF8(pre.sha256)
		switch pre.mode {
		case domain.BrokLongOutputUnchanged:
			return "", 0, []byte{}, preSHA
		case domain.BrokLongOutputZstd:
			if pre.dictID > 0 {
				return "", pre.dictID, nonNilBytes(pre.blob), preSHA
			}
			if s != nil && s.outputCodec != nil && len(pre.blob) > 0 {
				decoded, err := s.outputCodec.Decode(ctx, 0, pre.blob)
				if err == nil {
					if preSHA == "" {
						preSHA = outputcodec.SHA256Hex(decoded)
					}
					s.maybeSampleLongOutput(familyKey, decoded)
					if s.outputCodec.ActiveDictID(familyKey) > 0 {
						if reDictID, reBlob, ok := s.outputCodec.Encode(familyKey, decoded); ok && reDictID > 0 {
							return "", reDictID, nonNilBytes(reBlob), preSHA
						}
					}
				}
			}
			return "", 0, nonNilBytes(pre.blob), preSHA
		}
	}

	if longOut == "" {
		return "", 0, []byte{}, ""
	}
	shaHex = outputcodec.SHA256Hex(longOut)
	if s != nil && s.outputCodec != nil && len(longOut) >= outputcodec.MinCompressBytes {
		s.maybeSampleLongOutput(familyKey, longOut)
		if encodedDictID, encodedBlob, ok := s.outputCodec.Encode(familyKey, longOut); ok {
			return "", encodedDictID, nonNilBytes(encodedBlob), shaHex
		}
	}
	return textenc.SanitizeUTF8(longOut), 0, []byte{}, shaHex
}
