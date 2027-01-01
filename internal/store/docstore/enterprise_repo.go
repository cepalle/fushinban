// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/store"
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
	v, err := store.ValidateSavedView(v)
	if err != nil {
		return nil, err
	}
	v = store.NormalizeSavedView(v)
	var saved store.SavedView
	err = s.update(ctx, "", func(u *unit) error {
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		cur := v
		if existing, exists, err := getJSON[store.SavedView](ctx, u, viewTable, nameKey(cur.ID)); err != nil {
			return err
		} else if exists {
			cur.Owner = existing.Owner
			cur.CreatedAt = existing.CreatedAt
		} else if cur.CreatedAt.IsZero() {
			cur.CreatedAt = now
		}
		cur.UpdatedAt = now
		if err := putJSON(u, viewTable, nameKey(cur.ID), "", cur); err != nil {
			return err
		}
		saved = cur
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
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
