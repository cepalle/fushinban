// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

// ListSavedViews implements store.SavedViewStore.
func (s *Store) ListSavedViews(ctx context.Context, owner string, includeShared bool) ([]store.SavedView, error) {
	all, err := readAll[store.SavedView](ctx, s.eng, viewTable, Range{})
	if err != nil {
		return nil, err
	}
	out := make([]store.SavedView, 0, len(all))
	for _, v := range all {
		v = store.NormalizeSavedView(v)
		isShared := v.Shared || v.ShareScope == "all" || v.ShareScope == "groups"
		if owner == "" || v.Owner == owner || (includeShared && isShared) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b store.SavedView) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), strings.Compare(a.Name, b.Name))
	})
	if len(out) > 500 {
		out = out[:500]
	}
	return out, nil
}

// GetSavedView implements store.SavedViewStore.
func (s *Store) GetSavedView(ctx context.Context, id string) (*store.SavedView, error) {
	v, err := found(readJSON[store.SavedView](ctx, s.eng, viewTable, nameKey(strings.TrimSpace(id))))
	if err != nil {
		return nil, err
	}
	norm := store.NormalizeSavedView(*v)
	return &norm, nil
}

// SaveSavedView implements store.SavedViewStore.
func (s *Store) SaveSavedView(ctx context.Context, v store.SavedView) (*store.SavedView, error) {
	v.ID = strings.TrimSpace(v.ID)
	v.Name = strings.TrimSpace(v.Name)
	v.Kind = strings.TrimSpace(v.Kind)
	v.Owner = strings.TrimSpace(v.Owner)
	if v.ID == "" || v.Name == "" || v.Owner == "" || !store.ValidateSavedViewKind(v.Kind) {
		return nil, fmt.Errorf("%w: saved view requires id, name, owner, and valid kind", store.ErrValidation)
	}
	v = store.NormalizeSavedView(v)
	err := s.update(ctx, "", func(u *unit) error {
		now := time.Now().UTC()
		if existing, exists, err := getJSON[store.SavedView](ctx, u, viewTable, nameKey(v.ID)); err != nil {
			return err
		} else if exists {
			v.Owner = existing.Owner
			v.CreatedAt = existing.CreatedAt
		} else if v.CreatedAt.IsZero() {
			v.CreatedAt = now
		}
		v.UpdatedAt = now
		return putJSON(u, viewTable, nameKey(v.ID), "", v)
	})
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// DeleteSavedView implements store.SavedViewStore.
func (s *Store) DeleteSavedView(ctx context.Context, id string) error {
	key := nameKey(strings.TrimSpace(id))
	return s.update(ctx, "", func(u *unit) error {
		if _, exists, err := getJSON[store.SavedView](ctx, u, viewTable, key); err != nil {
			return err
		} else if !exists {
			return store.ErrNotFound
		}
		u.remove(viewTable, key)
		return nil
	})
}
