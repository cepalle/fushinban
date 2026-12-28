-- SPDX-License-Identifier: AGPL-3.0-or-later

ALTER TABLE host_states
    ADD COLUMN IF NOT EXISTS event_handler         TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS event_handler_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS active_modulations    JSONB   NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS event_handler         TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS event_handler_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS active_modulations    JSONB   NOT NULL DEFAULT '[]'::jsonb;

CREATE TABLE IF NOT EXISTS discovery_runs (
    id            TEXT PRIMARY KEY,
    targets       TEXT        NOT NULL,
    ports         JSONB       NOT NULL DEFAULT '[]'::jsonb,
    triggered_by  TEXT        NOT NULL DEFAULT '',
    started_at    TIMESTAMPTZ NOT NULL,
    completed_at  TIMESTAMPTZ NOT NULL,
    hosts_found   INT         NOT NULL DEFAULT 0,
    results       JSONB       NOT NULL DEFAULT '[]'::jsonb,
    generated_cfg TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_discovery_runs_started_at ON discovery_runs (started_at DESC);
