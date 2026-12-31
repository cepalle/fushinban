// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

func cloneSavedView(v store.SavedView) store.SavedView {
	v = store.NormalizeSavedView(v)
	v.Filters = slices.Clone(v.Filters)
	v.Layout = slices.Clone(v.Layout)
	v.ShareGroups = slices.Clone(v.ShareGroups)
	return v
}

func (s *Store) ListSavedViews(ctx context.Context, owner string, includeShared bool) ([]store.SavedView, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	out := make([]store.SavedView, 0, len(s.savedViews))
	for _, v := range s.savedViews {
		isShared := v.Shared || v.ShareScope == "all" || v.ShareScope == "groups"
		if owner == "" || v.Owner == owner || (includeShared && isShared) {
			out = append(out, cloneSavedView(v))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 500 {
		out = out[:500]
	}
	return out, nil
}

func (s *Store) GetSavedView(ctx context.Context, id string) (*store.SavedView, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	v, ok := s.savedViews[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cloneSavedView(v)
	return &cp, nil
}

func (s *Store) SaveSavedView(ctx context.Context, v store.SavedView) (*store.SavedView, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	v.ID = strings.TrimSpace(v.ID)
	v.Name = strings.TrimSpace(v.Name)
	v.Kind = strings.TrimSpace(v.Kind)
	v.Owner = strings.TrimSpace(v.Owner)
	if v.ID == "" || v.Name == "" || v.Owner == "" || !store.ValidateSavedViewKind(v.Kind) {
		return nil, fmt.Errorf("%w: saved view requires id, name, owner, and valid kind", store.ErrValidation)
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	now := time.Now().UTC()
	if existing, ok := s.savedViews[v.ID]; ok {
		v.Owner = existing.Owner
		v.CreatedAt = existing.CreatedAt
	} else if v.CreatedAt.IsZero() {
		v.CreatedAt = now
	}
	v.UpdatedAt = now
	v = cloneSavedView(v)
	s.savedViews[v.ID] = v
	cp := cloneSavedView(v)
	return &cp, nil
}

func (s *Store) DeleteSavedView(ctx context.Context, id string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if _, ok := s.savedViews[id]; !ok {
		return store.ErrNotFound
	}
	delete(s.savedViews, id)
	return nil
}
