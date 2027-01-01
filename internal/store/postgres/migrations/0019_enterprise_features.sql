-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Shinken Enterprise parity: delegated config editing permission and saved/shared views
-- (portals, lists, event console, service weather).

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS can_manage_config BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE IF NOT EXISTS saved_views (
    id               TEXT        PRIMARY KEY,
    name             TEXT        NOT NULL,
    description      TEXT        NOT NULL DEFAULT '',
    kind             TEXT        NOT NULL CHECK (kind IN ('portal', 'list', 'events', 'weather')),
    owner            TEXT        NOT NULL,
    team             TEXT        NOT NULL DEFAULT '',
    shared           BOOLEAN     NOT NULL DEFAULT FALSE,
    share_scope      TEXT        NOT NULL DEFAULT 'private',
    share_groups     JSONB       NOT NULL DEFAULT '[]'::jsonb,
    share_access     TEXT        NOT NULL DEFAULT 'view',
    default_for_team BOOLEAN     NOT NULL DEFAULT FALSE,
    filters_json     JSONB       NOT NULL DEFAULT '{}'::jsonb,
    layout_json      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE saved_views
    ADD COLUMN IF NOT EXISTS share_scope      TEXT    NOT NULL DEFAULT 'private',
    ADD COLUMN IF NOT EXISTS share_groups     JSONB   NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS share_access     TEXT    NOT NULL DEFAULT 'view',
    ADD COLUMN IF NOT EXISTS default_for_team BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS idx_saved_views_owner ON saved_views (owner, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_saved_views_shared ON saved_views (shared, kind, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_saved_views_team ON saved_views (team) WHERE team <> '';
