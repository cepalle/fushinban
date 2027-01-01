-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Enterprise Lots 2, 4, 5: daily SLA rollups, configuration change drafts, and scheduled collector runs.

CREATE TABLE IF NOT EXISTS sla_daily_rollups (
    day                        DATE             NOT NULL,
    object_type                TEXT             NOT NULL,
    host_name                  TEXT             NOT NULL,
    service_desc               TEXT             NOT NULL DEFAULT '',
    time_period                TEXT             NOT NULL DEFAULT '',
    total_seconds              DOUBLE PRECISION NOT NULL DEFAULT 0,
    available_seconds          DOUBLE PRECISION NOT NULL DEFAULT 0,
    unplanned_downtime_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
    scheduled_downtime_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
    indeterminate_seconds      DOUBLE PRECISION NOT NULL DEFAULT 0,
    transitions                INTEGER          NOT NULL DEFAULT 0,
    PRIMARY KEY (day, object_type, host_name, service_desc, time_period)
);

CREATE INDEX IF NOT EXISTS idx_sla_daily_rollups_obj ON sla_daily_rollups (host_name, service_desc, day DESC);

CREATE TABLE IF NOT EXISTS config_drafts (
    id                TEXT        PRIMARY KEY,
    title             TEXT        NOT NULL,
    description       TEXT        NOT NULL DEFAULT '',
    author            TEXT        NOT NULL,
    delegated_contact TEXT        NOT NULL DEFAULT '',
    status            TEXT        NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'pending_review', 'applied', 'discarded')),
    changes_json      JSONB       NOT NULL DEFAULT '[]'::jsonb,
    reviewer          TEXT        NOT NULL DEFAULT '',
    review_note       TEXT        NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    applied_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_config_drafts_status ON config_drafts (status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_config_drafts_author ON config_drafts (author, updated_at DESC);

CREATE TABLE IF NOT EXISTS collector_runs (
    id               TEXT        PRIMARY KEY,
    source_name      TEXT        NOT NULL,
    source_type      TEXT        NOT NULL,
    status           TEXT        NOT NULL,
    assets_seen      INTEGER     NOT NULL DEFAULT 0,
    added_count      INTEGER     NOT NULL DEFAULT 0,
    changed_count    INTEGER     NOT NULL DEFAULT 0,
    missing_count    INTEGER     NOT NULL DEFAULT 0,
    draft_id         TEXT        NOT NULL DEFAULT '',
    error_message    TEXT        NOT NULL DEFAULT '',
    details_json     JSONB       NOT NULL DEFAULT '{}'::jsonb,
    started_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_collector_runs_source ON collector_runs (source_name, started_at DESC);
