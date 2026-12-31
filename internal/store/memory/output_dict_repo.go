// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	outputTrainQueueCap       = 16
	maxDictIDCollisionRetries = 4
)

type outputTrainJob struct {
	familyKey string
	samples   [][]byte
}

type storedLongOutput struct {
	sha256  string
	dictID  int32
	blob    []byte
	compact outputcodec.CompactText
}

func (sl storedLongOutput) isStored() bool {
	return len(sl.blob) > 0 || sl.compact.IsCompacted()
}

func (sl storedLongOutput) privateBytes() int {
	if len(sl.blob) > 0 {
		return len(sl.blob)
	}
	return sl.compact.PrivateBytes()
}

type preparedOutput struct {
	hasLongStored bool
	longStored    storedLongOutput
	longSHA256    string
	hasOutCompact bool
	outCompact    outputcodec.CompactText
	longUnchanged bool
}

func cloneOutputDict(d outputcodec.Dictionary) outputcodec.Dictionary {
	cp := d
	if d.Bytes != nil {
		cp.Bytes = make([]byte, len(d.Bytes))
		copy(cp.Bytes, d.Bytes)
	}
	return cp
}

func (s *Store) prepareHostOutput(h domain.HostStatus) preparedOutput {
	fk := outputcodec.FamilyKeyForRealm(h.Realm, string(domain.ObjectHost), h.CheckCommand, "")
	return s.prepareOutput(h.Name, fk, h.Output, h.LongOutput, false, "", 0, nil)
}

func (s *Store) prepareHostOutputWithSidecar(h domain.HostStatus, unchanged bool, sha string, dictID int32, blob []byte) preparedOutput {
	fk := outputcodec.FamilyKeyForRealm(h.Realm, string(domain.ObjectHost), h.CheckCommand, "")
	return s.prepareOutput(h.Name, fk, h.Output, h.LongOutput, unchanged, sha, dictID, blob)
}

func (s *Store) prepareServiceOutput(svc domain.ServiceStatus) preparedOutput {
	fk := outputcodec.FamilyKeyForRealm(svc.Realm, string(domain.ObjectService), svc.CheckCommand, svc.Description)
	return s.prepareOutput(svc.HostName, fk, svc.Output, svc.LongOutput, false, "", 0, nil)
}

func (s *Store) prepareServiceOutputWithSidecar(svc domain.ServiceStatus, unchanged bool, sha string, dictID int32, blob []byte) preparedOutput {
	fk := outputcodec.FamilyKeyForRealm(svc.Realm, string(domain.ObjectService), svc.CheckCommand, svc.Description)
	return s.prepareOutput(svc.HostName, fk, svc.Output, svc.LongOutput, unchanged, sha, dictID, blob)
}

func (s *Store) prepareOutput(hostHint, familyKey, out, longOut string, unchanged bool, sha string, dictID int32, blob []byte) preparedOutput {
	var p preparedOutput
	if len(out) >= outputcodec.MinCompactOutputBytes {
		p.hasOutCompact = true
		p.outCompact = outputcodec.CompactWithMin(out, hostHint, outputcodec.MinCompactOutputBytes)
	}
	if unchanged {
		p.longUnchanged = true
		p.longSHA256 = sha
		return p
	}
	if len(blob) > 0 {
		p.hasLongStored = true
		p.longSHA256 = sha
		p.longStored = storedLongOutput{
			sha256: sha,
			dictID: dictID,
			blob:   bytes.Clone(blob),
		}
		return p
	}
	if longOut != "" {
		p.longSHA256 = outputcodec.SHA256Hex(longOut)
		if len(longOut) >= outputcodec.MinCompressBytes {
			if s != nil && s.outputCodec != nil {
				if encID, encBlob, ok := s.outputCodec.Encode(familyKey, longOut); ok {
					p.hasLongStored = true
					p.longStored = storedLongOutput{
						sha256: p.longSHA256,
						dictID: encID,
						blob:   encBlob,
					}
					return p
				}
			}
			return p
		}
		if len(longOut) >= outputcodec.MinCompactBytes {
			c := outputcodec.Compact(longOut, hostHint)
			if c.IsCompacted() {
				p.hasLongStored = true
				p.longStored = storedLongOutput{
					sha256:  p.longSHA256,
					compact: c,
				}
			}
		}
	}
	return p
}

func (s *Store) decodeStoredLong(ctx context.Context, sl storedLongOutput) string {
	if len(sl.blob) > 0 {
		if s.outputCodec == nil {
			return ""
		}
		decoded, err := s.outputCodec.Decode(ctx, sl.dictID, sl.blob)
		if err != nil {
			slog.Warn("memory store failed to decode stored long_output", "dict_id", sl.dictID, "err", err)
			return ""
		}
		return decoded
	}
	if sl.compact.IsCompacted() {
		return sl.compact.String()
	}
	return ""
}

func (s *Store) materializeHostLocked(h domain.HostStatus) domain.HostStatus {
	out := *h.Clone()
	if c, ok := s.hostOutputs[out.Name]; ok {
		out.Output = c.String()
	}
	out.LongOutput = ""
	return out
}

func (s *Store) materializeServiceLocked(svc domain.ServiceStatus) domain.ServiceStatus {
	out := *svc.Clone()
	k := out.Key()
	if c, ok := s.svcOutputs[k]; ok {
		out.Output = c.String()
	}
	out.LongOutput = ""
	return out
}

func (s *Store) materializeHostOutputLocked(name, fallback string) string {
	if c, ok := s.hostOutputs[name]; ok {
		return c.String()
	}
	return fallback
}

func (s *Store) materializeServiceOutputLocked(k domain.ServiceKey, fallback string) string {
	if c, ok := s.svcOutputs[k]; ok {
		return c.String()
	}
	return fallback
}

// OutputCodec returns the store's shared output codec.
func (s *Store) OutputCodec() *outputcodec.Codec {
	return s.outputCodec
}

// CompactedOutputPrivateBytes returns the total private bytes retained for host and service
// outputs and long outputs across compressed blobs, compacted template entries, and inline strings.
func (s *Store) CompactedOutputPrivateBytes() int {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()

	total := 0
	for _, sl := range s.hostLongOutputs {
		total += sl.privateBytes()
	}
	for _, c := range s.hostOutputs {
		total += c.PrivateBytes()
	}
	for _, sl := range s.svcLongOutputs {
		total += sl.privateBytes()
	}
	for _, c := range s.svcOutputs {
		total += c.PrivateBytes()
	}
	for _, h := range s.hosts {
		total += len(h.LongOutput) + len(h.Output)
	}
	for _, svc := range s.services {
		total += len(svc.LongOutput) + len(svc.Output)
	}
	return total
}

// SaveOutputDictionary validates, registers with codec (before inserting to avoid dirty-read
// rollback windows), and stores a cloned copy of dict.
// Saving an existing ID with a different ContentSHA256 returns store.ErrConflict; saving the same
// hash refreshes LastUsedAt while preserving CreatedAt.
func (s *Store) SaveOutputDictionary(ctx context.Context, dict outputcodec.Dictionary) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if dict.ID <= 0 {
		return fmt.Errorf("%w: output dictionary id must be positive, got %d", store.ErrValidation, dict.ID)
	}
	familyKey := strings.ToValidUTF8(strings.TrimSpace(dict.FamilyKey), "")
	if familyKey == "" {
		return fmt.Errorf("%w: output dictionary family_key is required", store.ErrValidation)
	}
	if dict.Kind != outputcodec.DictKindZstd && dict.Kind != outputcodec.DictKindRaw {
		return fmt.Errorf("%w: unsupported output dictionary kind %q", store.ErrValidation, dict.Kind)
	}
	if len(dict.Bytes) == 0 {
		return fmt.Errorf("%w: output dictionary %d bytes are empty", store.ErrValidation, dict.ID)
	}

	cp := cloneOutputDict(dict)
	cp.FamilyKey = familyKey
	if cp.ContentSHA256 == "" {
		cp.ContentSHA256 = outputcodec.SHA256Hex(string(cp.Bytes))
	} else {
		cp.ContentSHA256 = strings.ToValidUTF8(cp.ContentSHA256, "")
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	if cp.LastUsedAt.IsZero() {
		cp.LastUsedAt = cp.CreatedAt
	}

	// Pre-check conflict before touching codec. Uses dictMu exclusively so codec lazy
	// reloads never acquire Store.mu (eliminating writer-starvation deadlock).
	s.dictMu.RLock()
	if existing, ok := s.outputDicts[cp.ID]; ok {
		if existing.ContentSHA256 != cp.ContentSHA256 {
			s.dictMu.RUnlock()
			return store.ErrConflict
		}
		s.dictMu.RUnlock()
		s.dictMu.Lock()
		if cur, ok2 := s.outputDicts[cp.ID]; ok2 {
			if cur.ContentSHA256 != cp.ContentSHA256 {
				s.dictMu.Unlock()
				return store.ErrConflict
			}
			cur.LastUsedAt = now
			s.outputDicts[cp.ID] = cur
			s.changed(KindDictionary, DictionaryKey(cp.ID))
		}
		s.dictMu.Unlock()
		return nil
	}
	s.dictMu.RUnlock()

	// Validate dictionary bytes and cache strictly for decoding BEFORE making it visible in s.outputDicts
	// so SaveOutputDictionary matches postgres (never unexpectedly changing familyActive on historical inserts).
	if err := outputcodec.ValidateDictionary(cp); err != nil {
		return fmt.Errorf("%w: %w", store.ErrValidation, err)
	}
	if s.outputCodec != nil {
		if err := s.outputCodec.RegisterForDecode(cp); err != nil {
			return err
		}
	}

	s.dictMu.Lock()
	if s.outputDicts == nil {
		s.outputDicts = make(map[int32]outputcodec.Dictionary)
	}
	if existing, ok := s.outputDicts[cp.ID]; ok {
		if existing.ContentSHA256 != cp.ContentSHA256 {
			s.dictMu.Unlock()
			return store.ErrConflict
		}
		existing.LastUsedAt = now
		s.outputDicts[cp.ID] = existing
		s.changed(KindDictionary, DictionaryKey(cp.ID))
		s.dictMu.Unlock()
		return nil
	}
	s.outputDicts[cp.ID] = cp
	s.changed(KindDictionary, DictionaryKey(cp.ID))
	observeMapPeak(len(s.outputDicts), &s.peakOutputDicts)
	s.dictMu.Unlock()
	return nil
}

// GetOutputDictionary returns a cloned copy of the stored dictionary for dictID, or store.ErrNotFound.
func (s *Store) GetOutputDictionary(ctx context.Context, dictID int32) (*outputcodec.Dictionary, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.dictMu.RLock()
	d, ok := s.outputDicts[dictID]
	s.dictMu.RUnlock()
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cloneOutputDict(d)
	return &cp, nil
}

// ListOutputDictionaries returns cloned dictionaries ordered by CreatedAt ASC, ID ASC.
func (s *Store) ListOutputDictionaries(ctx context.Context) ([]outputcodec.Dictionary, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.dictMu.RLock()
	out := make([]outputcodec.Dictionary, 0, len(s.outputDicts))
	for _, d := range s.outputDicts {
		out = append(out, cloneOutputDict(d))
	}
	s.dictMu.RUnlock()

	slices.SortFunc(out, func(a, b outputcodec.Dictionary) int {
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
	return out, nil
}

// ListOutputDictionaryMeta returns dictionary metadata (without copying Bytes) ordered by CreatedAt ASC, ID ASC.
func (s *Store) ListOutputDictionaryMeta(ctx context.Context) ([]outputcodec.Dictionary, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.dictMu.RLock()
	out := make([]outputcodec.Dictionary, 0, len(s.outputDicts))
	for _, d := range s.outputDicts {
		d.Bytes = nil
		out = append(out, d)
	}
	s.dictMu.RUnlock()

	slices.SortFunc(out, func(a, b outputcodec.Dictionary) int {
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
	return out, nil
}

// TouchOutputDictionary refreshes LastUsedAt for dictID if present. Missing IDs are a no-op.
func (s *Store) TouchOutputDictionary(ctx context.Context, dictID int32) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.dictMu.Lock()
	if d, ok := s.outputDicts[dictID]; ok {
		d.LastUsedAt = time.Now().UTC()
		s.outputDicts[dictID] = d
		s.changed(KindDictionary, DictionaryKey(dictID))
	}
	s.dictMu.Unlock()
	return nil
}

// DeleteOutputDictionary deletes an unreferenced dictionary (returning ErrConflict if referenced
// by live host/service status entries, or ErrNotFound if absent) and evicts it from codec cache.
func (s *Store) DeleteOutputDictionary(ctx context.Context, dictID int32) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if dictID <= 0 {
		return fmt.Errorf("%w: output dictionary id must be positive, got %d", store.ErrValidation, dictID)
	}
	// Lock order invariant: always acquire stateMu before dictMu.
	s.stateMu.RLock()
	s.dictMu.Lock()
	if _, ok := s.outputDicts[dictID]; !ok {
		s.dictMu.Unlock()
		s.stateMu.RUnlock()
		return store.ErrNotFound
	}
	for _, sl := range s.hostLongOutputs {
		if len(sl.blob) > 0 && sl.dictID == dictID {
			s.dictMu.Unlock()
			s.stateMu.RUnlock()
			return fmt.Errorf("%w: output dictionary %d is still referenced by live host status", store.ErrConflict, dictID)
		}
	}
	for _, sl := range s.svcLongOutputs {
		if len(sl.blob) > 0 && sl.dictID == dictID {
			s.dictMu.Unlock()
			s.stateMu.RUnlock()
			return fmt.Errorf("%w: output dictionary %d is still referenced by live service status", store.ErrConflict, dictID)
		}
	}
	observeMapPeak(len(s.outputDicts), &s.peakOutputDicts)
	delete(s.outputDicts, dictID)
	s.changed(KindDictionary, DictionaryKey(dictID))
	s.dictMu.Unlock()
	s.stateMu.RUnlock()
	if s.outputCodec != nil {
		s.outputCodec.EvictDictionary(dictID)
	}
	return nil
}

func (s *Store) maybeEnqueueTrainOutputDict(familyKey, plaintext string) {
	if s.outputCodec == nil || s.trainCh == nil || familyKey == "" || len(plaintext) < outputcodec.MinCompressBytes {
		return
	}
	samples, shouldTrain := s.outputCodec.RecordSample(familyKey, plaintext)
	if !shouldTrain {
		return
	}
	select {
	case s.trainCh <- outputTrainJob{familyKey: familyKey, samples: samples}:
	default:
		s.outputCodec.RecordTrainDropped()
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
			s.trainAndSaveOutputDict(ctx, job)
		}
	}
}

func (s *Store) trainAndSaveOutputDict(ctx context.Context, job outputTrainJob) {
	succeeded := false
	defer func() {
		if s.outputCodec != nil {
			s.outputCodec.MarkTrainingDone(job.familyKey, succeeded)
		}
	}()
	for salt := range maxDictIDCollisionRetries {
		if ctx.Err() != nil {
			return
		}
		dict, err := outputcodec.TrainPreRedactedDictionaryWithSalt(job.familyKey, job.samples, salt)
		if err != nil {
			return
		}
		if s.opts.Sink != nil {
			err = s.opts.Sink.SaveDictionary(ctx, dict)
		} else {
			err = s.SaveOutputDictionary(ctx, dict)
		}
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return
		}
		if s.outputCodec != nil {
			if rerr := s.outputCodec.RegisterDictionary(dict); rerr != nil {
				slog.Warn("memory store failed to activate trained dictionary", "dict_id", dict.ID, "err", rerr)
			}
		}
		succeeded = true
		return
	}
}
