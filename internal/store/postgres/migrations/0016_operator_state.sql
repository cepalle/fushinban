-- SPDX-License-Identifier: AGPL-3.0-or-later
-- What operators changed, and what events and problems are numbered, must survive a restart.

-- Settings changed at runtime. removed = TRUE keeps an override that was taken back, so that a
-- late copy cannot revive it.
CREATE TABLE IF NOT EXISTS runtime_overrides (
    scope        TEXT        NOT NULL DEFAULT '',
    host_name    TEXT        NOT NULL DEFAULT '',
    service_desc TEXT        NOT NULL DEFAULT '',
    contact_name TEXT        NOT NULL DEFAULT '',
    attribute    TEXT        NOT NULL,
    value        TEXT        NOT NULL DEFAULT '',
    author       TEXT        NOT NULL DEFAULT '',
    removed      BOOLEAN     NOT NULL DEFAULT FALSE,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (scope, host_name, service_desc, contact_name, attribute)
);

CREATE INDEX IF NOT EXISTS idx_runtime_overrides_host ON runtime_overrides (host_name);
CREATE INDEX IF NOT EXISTS idx_runtime_overrides_prune ON runtime_overrides (updated_at);

-- Flexible, triggered and propagated downtimes. expires_at is set when the downtime does not
-- end at end_time, which is the case of a flexible one once it has started.
ALTER TABLE downtimes
    ADD COLUMN IF NOT EXISTS fixed        BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS duration_ns  BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS trigger_id   BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS triggered_by TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS started_at   TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS expires_at   TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS propagated   BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE host_metadata
    ADD COLUMN IF NOT EXISTS display_name TEXT NOT NULL DEFAULT '';

ALTER TABLE host_states
    ADD COLUMN IF NOT EXISTS last_state          INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS event_id            BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_event_id       BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS problem_id          BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_problem_id     BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS check_type          INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS ack_type            INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS ack_author          TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS ack_comment         TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS modified_attributes BIGINT  NOT NULL DEFAULT 0;

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS last_state          INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS event_id            BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_event_id       BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS problem_id          BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_problem_id     BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS check_type          INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS ack_type            INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS ack_author          TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS ack_comment         TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS modified_attributes BIGINT  NOT NULL DEFAULT 0;
