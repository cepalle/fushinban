-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Review Hardening:
-- 1. Restore bp_explanation on hot service_states table (backfilled from service_metadata)
--    so status ticks do not lose live BP explanations; update service_hot_states view.
-- 2. Persist session_exp on sse_tickets.
-- 3. Add claim lease columns + partial host lookup index on notification_outbox.
-- 4. Move name/host_name/description pg_trgm GIN indexes from hot tables to cold metadata tables.
-- 5. Align unhandled partial indexes with is_problem = TRUE filter.
-- 6. Add GIN jsonb_ops index on host_metadata(parents) for ?| subgraph expansion.
-- 7. Add retention pruning indexes across catalog, operational tables, and outbox.
-- 8. Add safe CHECK constraint on perfdata_points.value rejecting NaN/Infinity/-Infinity.

-- 1. Restore bp_explanation on service_states & backfill from service_metadata
ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS bp_explanation TEXT NOT NULL DEFAULT '';

UPDATE service_states ss
SET bp_explanation = sm.bp_explanation
FROM service_metadata sm
WHERE sm.host_name = ss.host_name
  AND sm.description = ss.description
  AND sm.bp_explanation <> ''
  AND ss.bp_explanation IS DISTINCT FROM sm.bp_explanation;

-- Append bp_explanation at the end so CREATE OR REPLACE VIEW never shifts existing column positions.
CREATE OR REPLACE VIEW service_hot_states AS
SELECT
    host_name, description, realm, state, state_type, attempt, max_attempts, output,
    latency_ms, execution_time_ms, last_check, next_check,
    last_state_change, last_hard_state_change, last_hard_state,
    problem_started_at, flapping, percent_state_change,
    acknowledged, in_downtime, downtime_depth,
    business_impact, effective_business_impact, is_problem, is_impact,
    has_bp_rule, scheduler_name, scheduler_epoch, brok_seq, updated_at,
    bp_explanation
FROM service_states;

-- 2. Persist original session expiry on sse_tickets
ALTER TABLE sse_tickets
    ADD COLUMN IF NOT EXISTS session_exp TIMESTAMPTZ;

-- 3. Outbox claim lease columns & partial index for failover host lookup
ALTER TABLE notification_outbox
    ADD COLUMN IF NOT EXISTS claimed_by    TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS claimed_until TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_notification_outbox_pending_host
    ON notification_outbox ((request_json->>'host_name'))
    WHERE status = 'pending';

-- 4. Move pg_trgm GIN indexes off hot tables onto metadata tables (preserving HOT updates)
DROP INDEX IF EXISTS idx_host_states_name_trgm;
DROP INDEX IF EXISTS idx_service_states_host_trgm;
DROP INDEX IF EXISTS idx_service_states_desc_trgm;

DO $$
DECLARE
    v_ext_schema TEXT;
BEGIN
    SELECT n.nspname INTO v_ext_schema
    FROM pg_extension e
    JOIN pg_namespace n ON n.oid = e.extnamespace
    WHERE e.extname = 'pg_trgm';

    IF v_ext_schema IS NOT NULL THEN
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_host_metadata_name_trgm ON host_metadata USING gin (name %I.gin_trgm_ops)', v_ext_schema);
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_service_metadata_host_trgm ON service_metadata USING gin (host_name %I.gin_trgm_ops)', v_ext_schema);
        EXECUTE format('CREATE INDEX IF NOT EXISTS idx_service_metadata_desc_trgm ON service_metadata USING gin (description %I.gin_trgm_ops)', v_ext_schema);
    END IF;
END $$;

-- 5. Align unhandled partial indexes with is_problem = TRUE predicate
DROP INDEX IF EXISTS idx_host_states_unhandled;
CREATE INDEX idx_host_states_unhandled
    ON host_states (effective_business_impact DESC, state DESC, name ASC)
    WHERE is_problem = TRUE AND state IN (1, 2) AND acknowledged = FALSE AND in_downtime = FALSE;

DROP INDEX IF EXISTS idx_service_states_unhandled;
CREATE INDEX idx_service_states_unhandled
    ON service_states (effective_business_impact DESC, state DESC, host_name ASC, description ASC)
    WHERE is_problem = TRUE AND state IN (1, 2, 3) AND acknowledged = FALSE AND in_downtime = FALSE;

-- 6. GIN jsonb_ops index on host_metadata(parents) for ?| operator lookups
CREATE INDEX IF NOT EXISTS idx_host_metadata_parents_gin
    ON host_metadata USING gin (parents jsonb_ops);

-- 7. Retention pruning indexes
CREATE INDEX IF NOT EXISTS idx_perfdata_metric_catalog_last_seen
    ON perfdata_metric_catalog (last_seen);

CREATE INDEX IF NOT EXISTS idx_downtimes_prune
    ON downtimes (end_time)
    WHERE cancelled = TRUE OR active = FALSE;

CREATE INDEX IF NOT EXISTS idx_contact_downtimes_prune
    ON contact_downtimes (end_time)
    WHERE cancelled = TRUE OR active = FALSE;

CREATE INDEX IF NOT EXISTS idx_acknowledgements_prune
    ON acknowledgements (created_at)
    WHERE active = FALSE;

CREATE INDEX IF NOT EXISTS idx_notification_outbox_prune
    ON notification_outbox (updated_at)
    WHERE status IN ('delivered', 'dead_letter');

-- 8. Safe finite-value CHECK constraint on perfdata_points (explicit NaN/Infinity bounds)
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_perfdata_points_value_finite'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'perfdata_points'::regclass
    ) THEN
        ALTER TABLE perfdata_points ADD CONSTRAINT chk_perfdata_points_value_finite
            CHECK (value <> 'NaN'::float8 AND value <> 'Infinity'::float8 AND value <> '-Infinity'::float8) NOT VALID;
        IF NOT EXISTS (
            SELECT 1 FROM perfdata_points
            WHERE NOT (value <> 'NaN'::float8 AND value <> 'Infinity'::float8 AND value <> '-Infinity'::float8)
        ) THEN
            ALTER TABLE perfdata_points VALIDATE CONSTRAINT chk_perfdata_points_value_finite;
        END IF;
    END IF;
END $$;
