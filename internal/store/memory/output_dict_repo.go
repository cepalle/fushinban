// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

type preparedOutput struct {
	hasLongCompact bool
	longCompact    outputcodec.CompactText
	longSHA256     string
	hasOutCompact  bool
	outCompact     outputcodec.CompactText
	longUnchanged  bool
}

func cloneOutputDict(d outputcodec.Dictionary) outputcodec.Dictionary {
	cp := d
	if d.Bytes != nil {
		cp.Bytes = make([]byte, len(d.Bytes))
		copy(cp.Bytes, d.Bytes)
	}
	return cp
}

func prepareHostOutput(h domain.HostStatus) preparedOutput {
	return prepareOutput(h.Name, h.Output, h.LongOutput, false, "")
}

func prepareHostOutputWithSidecar(h domain.HostStatus, unchanged bool, sha string) preparedOutput {
	return prepareOutput(h.Name, h.Output, h.LongOutput, unchanged, sha)
}

func prepareServiceOutput(svc domain.ServiceStatus) preparedOutput {
	return prepareOutput(svc.HostName, svc.Output, svc.LongOutput, false, "")
}

func prepareServiceOutputWithSidecar(svc domain.ServiceStatus, unchanged bool, sha string) preparedOutput {
	return prepareOutput(svc.HostName, svc.Output, svc.LongOutput, unchanged, sha)
}

func prepareOutput(hostHint, out, longOut string, unchanged bool, sha string) preparedOutput {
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
	if longOut != "" {
		p.longSHA256 = outputcodec.SHA256Hex(longOut)
		if len(longOut) >= outputcodec.MinCompactBytes {
			p.hasLongCompact = true
			p.longCompact = outputcodec.Compact(longOut, hostHint)
		}
	}
	return p
}

func (s *Store) materializeHostLocked(h domain.HostStatus, omitLongOutput bool) domain.HostStatus {
	out := *h.Clone()
	if c, ok := s.hostOutputs[out.Name]; ok {
		out.Output = c.String()
	}
	if omitLongOutput {
		out.LongOutput = ""
	} else if c, ok := s.hostLongOutputs[out.Name]; ok {
		out.LongOutput = c.String()
	}
	return out
}

func (s *Store) materializeServiceLocked(svc domain.ServiceStatus, omitLongOutput bool) domain.ServiceStatus {
	out := *svc.Clone()
	k := out.Key()
	if c, ok := s.svcOutputs[k]; ok {
		out.Output = c.String()
	}
	if omitLongOutput {
		out.LongOutput = ""
	} else if c, ok := s.svcLongOutputs[k]; ok {
		out.LongOutput = c.String()
	}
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
// outputs and long outputs across compacted template entries and inline strings.
func (s *Store) CompactedOutputPrivateBytes() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	total := 0
	for _, c := range s.hostLongOutputs {
		total += c.PrivateBytes()
	}
	for _, c := range s.hostOutputs {
		total += c.PrivateBytes()
	}
	for _, c := range s.svcLongOutputs {
		total += c.PrivateBytes()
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

// SaveOutputDictionary stores a cloned copy of dict and registers it with the codec outside s.mu.
// Saving an existing ID with a different ContentSHA256 returns store.ErrConflict; saving the same
// hash refreshes LastUsedAt while preserving CreatedAt.
func (s *Store) SaveOutputDictionary(_ context.Context, dict outputcodec.Dictionary) error {
	cp := cloneOutputDict(dict)
	if cp.ContentSHA256 == "" && len(cp.Bytes) > 0 {
		cp.ContentSHA256 = outputcodec.SHA256Hex(string(cp.Bytes))
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	if cp.LastUsedAt.IsZero() {
		cp.LastUsedAt = now
	}

	var (
		existed    bool
		toRegister outputcodec.Dictionary
	)
	s.mu.Lock()
	if s.outputDicts == nil {
		s.outputDicts = make(map[int32]outputcodec.Dictionary)
	}
	if existing, ok := s.outputDicts[cp.ID]; ok {
		if existing.ContentSHA256 != cp.ContentSHA256 {
			s.mu.Unlock()
			return store.ErrConflict
		}
		existed = true
		existing.LastUsedAt = now
		s.outputDicts[cp.ID] = existing
		toRegister = cloneOutputDict(existing)
	} else {
		s.outputDicts[cp.ID] = cloneOutputDict(cp)
		toRegister = cloneOutputDict(cp)
	}
	s.mu.Unlock()

	if s.outputCodec != nil && !existed {
		if err := s.outputCodec.RegisterDictionary(toRegister); err != nil {
			s.mu.Lock()
			if cur, ok := s.outputDicts[toRegister.ID]; ok && cur.ContentSHA256 == toRegister.ContentSHA256 {
				delete(s.outputDicts, toRegister.ID)
			}
			s.mu.Unlock()
			return err
		}
	}
	return nil
}

// GetOutputDictionary returns a cloned copy of the stored dictionary for dictID, or store.ErrNotFound.
func (s *Store) GetOutputDictionary(_ context.Context, dictID int32) (*outputcodec.Dictionary, error) {
	s.mu.RLock()
	d, ok := s.outputDicts[dictID]
	s.mu.RUnlock()
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cloneOutputDict(d)
	return &cp, nil
}

// ListOutputDictionaries returns cloned dictionaries ordered by CreatedAt ASC, ID ASC.
func (s *Store) ListOutputDictionaries(_ context.Context) ([]outputcodec.Dictionary, error) {
	s.mu.RLock()
	out := make([]outputcodec.Dictionary, 0, len(s.outputDicts))
	for _, d := range s.outputDicts {
		out = append(out, cloneOutputDict(d))
	}
	s.mu.RUnlock()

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
func (s *Store) TouchOutputDictionary(_ context.Context, dictID int32) error {
	s.mu.Lock()
	if d, ok := s.outputDicts[dictID]; ok {
		d.LastUsedAt = time.Now().UTC()
		s.outputDicts[dictID] = d
	}
	s.mu.Unlock()
	return nil
}

// maybeTrainOutputDict records a sample for familyKey and synchronously trains and saves a
// dictionary outside s.mu when the codec's reservoir reaches the training threshold.
func (s *Store) maybeTrainOutputDict(ctx context.Context, familyKey, plaintext string) {
	if s.outputCodec == nil || familyKey == "" || len(plaintext) < outputcodec.MinCompressBytes {
		return
	}
	samples, shouldTrain := s.outputCodec.RecordSample(familyKey, plaintext)
	if !shouldTrain {
		return
	}
	succeeded := false
	defer func() {
		s.outputCodec.MarkTrainingDone(familyKey, succeeded)
	}()

	dict, err := outputcodec.TrainDictionary(familyKey, samples)
	if err != nil {
		return
	}
	if err := s.SaveOutputDictionary(ctx, dict); err != nil && !errors.Is(err, store.ErrConflict) {
		return
	}
	succeeded = true
}
