// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const savedViewSelectCols = `
	id, name, description, kind, owner, team, shared,
	share_scope, share_groups, share_access, default_for_team,
	filters_json, layout_json, created_at, updated_at
`

func scanSavedView(row pgx.Row) (store.SavedView, error) {
	var v store.SavedView
	var groupsRaw []byte
	err := row.Scan(
		&v.ID, &v.Name, &v.Description, &v.Kind, &v.Owner, &v.Team, &v.Shared,
		&v.ShareScope, &groupsRaw, &v.ShareAccess, &v.DefaultForTeam,
		&v.Filters, &v.Layout, &v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return v, err
	}
	if len(groupsRaw) > 0 {
		if uErr := json.Unmarshal(groupsRaw, &v.ShareGroups); uErr != nil {
			return v, uErr
		}
	}
	return store.NormalizeSavedView(v), nil
}

func (s *Store) ListSavedViews(ctx context.Context, owner string, includeShared bool) ([]store.SavedView, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if owner == "" {
		rows, err = s.pool.Query(ctx, "SELECT "+savedViewSelectCols+" FROM saved_views ORDER BY updated_at DESC, name ASC LIMIT 500")
	} else if includeShared {
		rows, err = s.pool.Query(ctx, "SELECT "+savedViewSelectCols+" FROM saved_views WHERE owner = $1 OR shared = TRUE OR share_scope IN ('all','groups') ORDER BY updated_at DESC, name ASC LIMIT 500", textenc.SanitizeUTF8(owner))
	} else {
		rows, err = s.pool.Query(ctx, "SELECT "+savedViewSelectCols+" FROM saved_views WHERE owner = $1 ORDER BY updated_at DESC, name ASC LIMIT 500", textenc.SanitizeUTF8(owner))
	}
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []store.SavedView
	for rows.Next() {
		v, err := scanSavedView(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) GetSavedView(ctx context.Context, id string) (*store.SavedView, error) {
	v, err := scanSavedView(s.pool.QueryRow(ctx, "SELECT "+savedViewSelectCols+" FROM saved_views WHERE id = $1", textenc.SanitizeUTF8(id)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &v, nil
}

func (s *Store) SaveSavedView(ctx context.Context, v store.SavedView) (*store.SavedView, error) {
	v.ID = strings.TrimSpace(v.ID)
	v.Name = strings.TrimSpace(v.Name)
	v.Kind = strings.TrimSpace(v.Kind)
	v.Owner = strings.TrimSpace(v.Owner)
	if v.ID == "" || v.Name == "" || v.Owner == "" || !store.ValidateSavedViewKind(v.Kind) {
		return nil, fmt.Errorf("%w: saved view requires id, name, owner, and valid kind", store.ErrValidation)
	}
	v = store.NormalizeSavedView(v)
	now := time.Now().UTC()
	if v.CreatedAt.IsZero() {
		v.CreatedAt = now
	}
	groupsJSON := mustJSON(v.ShareGroups, "[]")
	pg := textenc.SanitizeUTF8
	out, err := scanSavedView(s.pool.QueryRow(ctx, `
		INSERT INTO saved_views (
			id, name, description, kind, owner, team, shared,
			share_scope, share_groups, share_access, default_for_team,
			filters_json, layout_json, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		ON CONFLICT (id) DO UPDATE SET
			name = EXCLUDED.name,
			description = EXCLUDED.description,
			kind = EXCLUDED.kind,
			team = EXCLUDED.team,
			shared = EXCLUDED.shared,
			share_scope = EXCLUDED.share_scope,
			share_groups = EXCLUDED.share_groups,
			share_access = EXCLUDED.share_access,
			default_for_team = EXCLUDED.default_for_team,
			filters_json = EXCLUDED.filters_json,
			layout_json = EXCLUDED.layout_json,
			updated_at = EXCLUDED.updated_at
		RETURNING `+savedViewSelectCols,
		pg(v.ID), pg(v.Name), pg(v.Description), v.Kind, pg(v.Owner), pg(v.Team), v.Shared,
		v.ShareScope, json.RawMessage(groupsJSON), v.ShareAccess, v.DefaultForTeam,
		v.Filters, v.Layout, v.CreatedAt, now,
	))
	if err != nil {
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) DeleteSavedView(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM saved_views WHERE id = $1", textenc.SanitizeUTF8(id))
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}
