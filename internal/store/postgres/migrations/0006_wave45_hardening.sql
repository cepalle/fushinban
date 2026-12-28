-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Wave 4/5 PostgreSQL 16 Hardening:
-- 1. Drop 3 redundant indexes superseded by composite/partial indexes.
-- 2. True physical HOT split: move cold metadata/extinfo/custom_vars into host_metadata &
--    service_metadata, add service_states.has_bp_rule, DROP cold columns from hot state tables,
--    and set fillfactor = 80 on host_states / service_states.
-- 3. Composite keyset pagination indexes and best-effort pg_trgm GIN search indexes.
-- 4. HA & security tables/columns: sse_tickets, global pending outbox index, canonical leader_epoch.

-- 1. Drop 3 redundant indexes
DROP INDEX IF EXISTS idx_service_states_problem_bi;
DROP INDEX IF EXISTS idx_host_states_scheduler;
DROP INDEX IF EXISTS idx_service_states_scheduler;

-- 2. True Physical HOT Split
DROP VIEW IF EXISTS host_hot_states;
DROP VIEW IF EXISTS service_hot_states;

CREATE TABLE IF NOT EXISTS host_metadata (
    name                  TEXT PRIMARY KEY REFERENCES host_states(name) ON DELETE CASCADE,
    alias                 TEXT        NOT NULL DEFAULT '',
    address               TEXT        NOT NULL DEFAULT '',
    display_name          TEXT        NOT NULL DEFAULT '',
    host_groups           JSONB       NOT NULL DEFAULT '[]'::jsonb,
    parents               JSONB       NOT NULL DEFAULT '[]'::jsonb,
    check_command         TEXT        NOT NULL DEFAULT '',
    event_handler         TEXT        NOT NULL DEFAULT '',
    event_handler_enabled BOOLEAN     NOT NULL DEFAULT FALSE,
    notes                 TEXT        NOT NULL DEFAULT '',
    notes_url             TEXT        NOT NULL DEFAULT '',
    action_url            TEXT        NOT NULL DEFAULT '',
    icon_image            TEXT        NOT NULL DEFAULT '',
    icon_image_alt        TEXT        NOT NULL DEFAULT '',
    coords_2d             TEXT        NOT NULL DEFAULT '',
    custom_vars           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS service_metadata (
    host_name             TEXT        NOT NULL,
    description           TEXT        NOT NULL,
    display_name          TEXT        NOT NULL DEFAULT '',
    service_groups        JSONB       NOT NULL DEFAULT '[]'::jsonb,
    bp_rule               TEXT        NOT NULL DEFAULT '',
    bp_explanation        TEXT        NOT NULL DEFAULT '',
    check_command         TEXT        NOT NULL DEFAULT '',
    event_handler         TEXT        NOT NULL DEFAULT '',
    event_handler_enabled BOOLEAN     NOT NULL DEFAULT FALSE,
    notes                 TEXT        NOT NULL DEFAULT '',
    notes_url             TEXT        NOT NULL DEFAULT '',
    action_url            TEXT        NOT NULL DEFAULT '',
    icon_image            TEXT        NOT NULL DEFAULT '',
    icon_image_alt        TEXT        NOT NULL DEFAULT '',
    coords_2d             TEXT        NOT NULL DEFAULT '',
    custom_vars           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (host_name, description),
    FOREIGN KEY (host_name, description) REFERENCES service_states(host_name, description) ON DELETE CASCADE
);

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS has_bp_rule BOOLEAN NOT NULL DEFAULT FALSE;

-- Idempotently backfill cold metadata & has_bp_rule before dropping cold columns.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'host_states'
          AND column_name = 'alias'
    ) THEN
        INSERT INTO host_metadata (
            name, alias, address, display_name, host_groups, parents,
            check_command, event_handler, event_handler_enabled,
            notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
            custom_vars, updated_at
        )
        SELECT
            name, alias, address, '', host_groups, parents,
            check_command, event_handler, event_handler_enabled,
            notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
            custom_vars, updated_at
        FROM host_states
        ON CONFLICT (name) DO NOTHING;
    END IF;

    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'service_states'
          AND column_name = 'bp_rule'
    ) THEN
        UPDATE service_states
        SET has_bp_rule = (bp_rule <> '')
        WHERE bp_rule <> '' AND NOT has_bp_rule;

        INSERT INTO service_metadata (
            host_name, description, display_name, service_groups,
            bp_rule, bp_explanation, check_command, event_handler, event_handler_enabled,
            notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
            custom_vars, updated_at
        )
        SELECT
            host_name, description, display_name, service_groups,
            bp_rule, bp_explanation, check_command, event_handler, event_handler_enabled,
            notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
            custom_vars, updated_at
        FROM service_states
        ON CONFLICT (host_name, description) DO NOTHING;
    END IF;
END $$;

-- Drop indexes referencing columns about to be moved off hot tables.
DROP INDEX IF EXISTS idx_host_states_groups_gin;
DROP INDEX IF EXISTS idx_service_states_groups_gin;
DROP INDEX IF EXISTS idx_service_states_bp_only;

-- Drop cold columns from hot state tables for true physical HOT updates.
ALTER TABLE host_states
    DROP COLUMN IF EXISTS alias,
    DROP COLUMN IF EXISTS address,
    DROP COLUMN IF EXISTS host_groups,
    DROP COLUMN IF EXISTS parents,
    DROP COLUMN IF EXISTS check_command,
    DROP COLUMN IF EXISTS event_handler,
    DROP COLUMN IF EXISTS event_handler_enabled,
    DROP COLUMN IF EXISTS notes,
    DROP COLUMN IF EXISTS notes_url,
    DROP COLUMN IF EXISTS action_url,
    DROP COLUMN IF EXISTS icon_image,
    DROP COLUMN IF EXISTS icon_image_alt,
    DROP COLUMN IF EXISTS coords_2d,
    DROP COLUMN IF EXISTS custom_vars;

ALTER TABLE service_states
    DROP COLUMN IF EXISTS display_name,
    DROP COLUMN IF EXISTS service_groups,
    DROP COLUMN IF EXISTS bp_rule,
    DROP COLUMN IF EXISTS bp_explanation,
    DROP COLUMN IF EXISTS check_command,
    DROP COLUMN IF EXISTS event_handler,
    DROP COLUMN IF EXISTS event_handler_enabled,
    DROP COLUMN IF EXISTS notes,
    DROP COLUMN IF EXISTS notes_url,
    DROP COLUMN IF EXISTS action_url,
    DROP COLUMN IF EXISTS icon_image,
    DROP COLUMN IF EXISTS icon_image_alt,
    DROP COLUMN IF EXISTS coords_2d,
    DROP COLUMN IF EXISTS custom_vars;

ALTER TABLE host_states SET (fillfactor = 80);
ALTER TABLE service_states SET (fillfactor = 80);

-- Recreate group GIN indexes on metadata tables and BP-rule partial index on hot flag.
CREATE INDEX IF NOT EXISTS idx_host_metadata_groups_gin
    ON host_metadata USING gin (host_groups jsonb_path_ops);

CREATE INDEX IF NOT EXISTS idx_service_metadata_groups_gin
    ON service_metadata USING gin (service_groups jsonb_path_ops);

CREATE INDEX IF NOT EXISTS idx_service_states_bp_only
    ON service_states (host_name ASC, description ASC)
    WHERE has_bp_rule = TRUE;

-- Recreate slim hot-status views aligned with the physical HOT split.
CREATE OR REPLACE VIEW host_hot_states AS
SELECT
    name, realm, state, state_type, attempt, max_attempts, output,
    latency_ms, execution_time_ms, last_check, next_check,
    last_state_change, last_hard_state_change, last_hard_state,
    problem_started_at, flapping, percent_state_change,
    acknowledged, in_downtime, downtime_depth,
    business_impact, effective_business_impact, is_problem, is_impact,
    scheduler_name, scheduler_epoch, brok_seq, updated_at
FROM host_states;

CREATE OR REPLACE VIEW service_hot_states AS
SELECT
    host_name, description, realm, state, state_type, attempt, max_attempts, output,
    latency_ms, execution_time_ms, last_check, next_check,
    last_state_change, last_hard_state_change, last_hard_state,
    problem_started_at, flapping, percent_state_change,
    acknowledged, in_downtime, downtime_depth,
    business_impact, effective_business_impact, is_problem, is_impact,
    has_bp_rule, scheduler_name, scheduler_epoch, brok_seq, updated_at
FROM service_states;

-- 3. Keyset & Search Indexes
CREATE INDEX IF NOT EXISTS idx_host_states_sort_impact
    ON host_states (effective_business_impact DESC, state DESC, name ASC);

CREATE INDEX IF NOT EXISTS idx_service_states_sort_impact
    ON service_states (effective_business_impact DESC, state DESC, host_name ASC, description ASC);

CREATE INDEX IF NOT EXISTS idx_state_history_time_id
    ON state_history (occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_notifications_time_id
    ON notifications (occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_time_id
    ON audit_log (occurred_at DESC, id DESC);

-- Best-effort pg_trgm extension + schema-qualified GIN trigram indexes.
DO $$
BEGIN
    CREATE EXTENSION IF NOT EXISTS pg_trgm;
EXCEPTION WHEN insufficient_privilege OR undefined_file OR feature_not_supported THEN
    NULL;
END $$;

DO $$
DECLARE
    v_ext_schema TEXT;
BEGIN
    SELECT n.nspname INTO v_ext_schema
    FROM pg_extension e
    JOIN pg_namespace n ON n.oid = e.extnamespace
    WHERE e.extname = 'pg_trgm';

    IF v_ext_schema IS NOT NULL THEN
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_host_states_name_trgm ON host_states USING gin (name %I.gin_trgm_ops)', v_ext_schema);
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_host_metadata_alias_trgm ON host_metadata USING gin (alias %I.gin_trgm_ops)', v_ext_schema);
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_host_metadata_address_trgm ON host_metadata USING gin (address %I.gin_trgm_ops)', v_ext_schema);
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_service_states_host_trgm ON service_states USING gin (host_name %I.gin_trgm_ops)', v_ext_schema);
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_service_states_desc_trgm ON service_states USING gin (description %I.gin_trgm_ops)', v_ext_schema);
    END IF;
END $$;

-- 4. HA & Security tables
CREATE TABLE IF NOT EXISTS sse_tickets (
    ticket_hash   TEXT PRIMARY KEY,
    user_id       BIGINT      NOT NULL,
    username      TEXT        NOT NULL,
    role          TEXT        NOT NULL,
    token_version BIGINT      NOT NULL,
    expires_at    TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sse_tickets_expires_at
    ON sse_tickets (expires_at);

CREATE INDEX IF NOT EXISTS idx_notification_outbox_global_pending
    ON notification_outbox (next_attempt_at ASC, created_at ASC)
    WHERE status = 'pending';

ALTER TABLE canonical_config_files
    ADD COLUMN IF NOT EXISTS leader_epoch BIGINT NOT NULL DEFAULT 0;
