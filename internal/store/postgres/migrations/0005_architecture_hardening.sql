-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Wave 1 Architecture Hardening:
-- 1. Drop 5 redundant indexes superseded by 0004 composite/partial/BRIN indexes.
-- 2. Monotonic epoch/seq fencing columns on host_states & service_states + slim hot-status views.
-- 3. Brok idempotency columns & partial unique indexes on state_history, notifications, perfdata_points.
-- 4. Safe CHECK constraints (NOT VALID + conditional VALIDATE) on time ranges, states, and business impact.
-- 5. Security columns on users (OIDC subject binding, token_version, updated_at) and audit_log.
-- 6. HA leases, brok cursors, canonical config files, OIDC state store, notification outbox,
--    maintenance run watermarks, and perfdata metric catalog.
-- 7. Declaratively range-partitioned perfdata_points (PARTITION BY RANGE (time)) with zero-loss upgrade.

-- 1. Drop 5 redundant indexes from 0001_init.sql
DROP INDEX IF EXISTS idx_host_states_problem_bi;
DROP INDEX IF EXISTS idx_notifications_time;
DROP INDEX IF EXISTS idx_state_history_time;
DROP INDEX IF EXISTS idx_audit_log_time;
DROP INDEX IF EXISTS idx_perfdata_time;

-- 2. Monotonic fencing columns on host_states & service_states
ALTER TABLE host_states
    ADD COLUMN IF NOT EXISTS scheduler_epoch BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS brok_seq        BIGINT NOT NULL DEFAULT 0;

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS scheduler_epoch BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS brok_seq        BIGINT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_host_states_sched_epoch
    ON host_states (scheduler_name, scheduler_epoch);

CREATE INDEX IF NOT EXISTS idx_service_states_sched_epoch
    ON service_states (scheduler_name, scheduler_epoch);

-- Slim hot-status views (excludes cold config metadata, extinfo, and custom_vars)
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
    bp_rule, scheduler_name, scheduler_epoch, brok_seq, updated_at
FROM service_states;

-- 3. Idempotency columns & partial unique indexes on append-only history & notification tables
ALTER TABLE state_history
    ADD COLUMN IF NOT EXISTS brok_source     TEXT,
    ADD COLUMN IF NOT EXISTS scheduler_epoch BIGINT,
    ADD COLUMN IF NOT EXISTS brok_seq        BIGINT,
    ADD COLUMN IF NOT EXISTS brok_item_idx   INT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_state_history_brok_idemp
    ON state_history (brok_source, scheduler_epoch, brok_seq, brok_item_idx)
    WHERE brok_source IS NOT NULL;

ALTER TABLE notifications
    ADD COLUMN IF NOT EXISTS brok_source     TEXT,
    ADD COLUMN IF NOT EXISTS scheduler_epoch BIGINT,
    ADD COLUMN IF NOT EXISTS brok_seq        BIGINT,
    ADD COLUMN IF NOT EXISTS brok_item_idx   INT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_notifications_brok_idemp
    ON notifications (brok_source, scheduler_epoch, brok_seq, brok_item_idx)
    WHERE brok_source IS NOT NULL;

-- 4. Safe CHECK constraints (NOT VALID + conditional VALIDATE so live upgrades never fail)
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_downtimes_time_order') THEN
        ALTER TABLE downtimes ADD CONSTRAINT chk_downtimes_time_order CHECK (end_time > start_time) NOT VALID;
        IF NOT EXISTS (SELECT 1 FROM downtimes WHERE NOT (end_time > start_time)) THEN
            ALTER TABLE downtimes VALIDATE CONSTRAINT chk_downtimes_time_order;
        END IF;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_contact_downtimes_time_order') THEN
        ALTER TABLE contact_downtimes ADD CONSTRAINT chk_contact_downtimes_time_order CHECK (end_time > start_time) NOT VALID;
        IF NOT EXISTS (SELECT 1 FROM contact_downtimes WHERE NOT (end_time > start_time)) THEN
            ALTER TABLE contact_downtimes VALIDATE CONSTRAINT chk_contact_downtimes_time_order;
        END IF;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_host_states_ranges') THEN
        ALTER TABLE host_states ADD CONSTRAINT chk_host_states_ranges
            CHECK (state BETWEEN 0 AND 3 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5) NOT VALID;
        IF NOT EXISTS (SELECT 1 FROM host_states WHERE NOT (state BETWEEN 0 AND 3 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5)) THEN
            ALTER TABLE host_states VALIDATE CONSTRAINT chk_host_states_ranges;
        END IF;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_service_states_ranges') THEN
        ALTER TABLE service_states ADD CONSTRAINT chk_service_states_ranges
            CHECK (state BETWEEN 0 AND 4 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5) NOT VALID;
        IF NOT EXISTS (SELECT 1 FROM service_states WHERE NOT (state BETWEEN 0 AND 4 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5)) THEN
            ALTER TABLE service_states VALIDATE CONSTRAINT chk_service_states_ranges;
        END IF;
    END IF;
END $$;

-- 5. Security columns on users & audit_log + config_revisions index
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS auth_source   TEXT        NOT NULL DEFAULT 'local',
    ADD COLUMN IF NOT EXISTS oidc_issuer   TEXT,
    ADD COLUMN IF NOT EXISTS oidc_subject  TEXT,
    ADD COLUMN IF NOT EXISTS token_version BIGINT      NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE UNIQUE INDEX IF NOT EXISTS idx_users_oidc_identity
    ON users (oidc_issuer, oidc_subject)
    WHERE oidc_issuer IS NOT NULL AND oidc_subject IS NOT NULL;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'chk_users_auth_source') THEN
        ALTER TABLE users ADD CONSTRAINT chk_users_auth_source CHECK (auth_source IN ('local', 'oidc')) NOT VALID;
        IF NOT EXISTS (SELECT 1 FROM users WHERE auth_source NOT IN ('local', 'oidc')) THEN
            ALTER TABLE users VALIDATE CONSTRAINT chk_users_auth_source;
        END IF;
    END IF;
END $$;

ALTER TABLE audit_log
    ADD COLUMN IF NOT EXISTS actor_id   BIGINT,
    ADD COLUMN IF NOT EXISTS client_ip  TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS request_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_log_actor_time
    ON audit_log (actor, occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_config_revisions_sha256
    ON config_revisions (path, sha256);

-- 6. HA coordination, canonical config, OIDC state, outbox, maintenance & perfdata catalog tables
CREATE TABLE IF NOT EXISTS ha_leases (
    lease_key  TEXT PRIMARY KEY,
    holder     TEXT        NOT NULL,
    epoch      BIGINT      NOT NULL DEFAULT 1,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS brok_cursors (
    scheduler_name  TEXT PRIMARY KEY,
    scheduler_epoch BIGINT      NOT NULL DEFAULT 0,
    last_seq        BIGINT      NOT NULL DEFAULT 0,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS canonical_config_files (
    path       TEXT PRIMARY KEY,
    content    TEXT        NOT NULL,
    sha256     TEXT        NOT NULL,
    version    BIGINT      NOT NULL DEFAULT 1,
    updated_by TEXT        NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS oidc_states (
    state          TEXT PRIMARY KEY,
    code_verifier  TEXT        NOT NULL,
    nonce          TEXT        NOT NULL,
    cookie_binding TEXT        NOT NULL,
    expires_at     TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_oidc_states_expires_at
    ON oidc_states (expires_at);

CREATE TABLE IF NOT EXISTS notification_outbox (
    id              TEXT PRIMARY KEY,
    idempotency_key TEXT UNIQUE NOT NULL,
    scheduler_name  TEXT        NOT NULL,
    request_json    JSONB       NOT NULL,
    attempts        INT         NOT NULL DEFAULT 0,
    max_attempts    INT         NOT NULL DEFAULT 5,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status          TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'dead_letter')),
    last_error      TEXT        NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_notification_outbox_pending
    ON notification_outbox (scheduler_name, next_attempt_at ASC)
    WHERE status = 'pending';

CREATE TABLE IF NOT EXISTS maintenance_runs (
    job_name           TEXT PRIMARY KEY,
    last_run_at        TIMESTAMPTZ NOT NULL,
    last_rollup_hour   TIMESTAMPTZ,
    pruned_last_run    BIGINT      NOT NULL DEFAULT 0,
    rolled_up_last_run BIGINT      NOT NULL DEFAULT 0,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS perfdata_metric_catalog (
    host_name    TEXT        NOT NULL,
    service_desc TEXT        NOT NULL DEFAULT '',
    metric       TEXT        NOT NULL,
    last_seen    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (host_name, service_desc, metric)
);

-- 7. Safely migrate perfdata_points to declarative RANGE partitioning on time (dropping wasteful BIGSERIAL PK)
DO $$
DECLARE
    v_relkind "char";
    d         DATE;
    part_name TEXT;
    start_ts  TIMESTAMPTZ;
    end_ts    TIMESTAMPTZ;
BEGIN
    SELECT c.relkind INTO v_relkind
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points';

    IF v_relkind = 'r' THEN
        DROP INDEX IF EXISTS idx_perfdata_query;
        DROP INDEX IF EXISTS idx_perfdata_time;
        DROP INDEX IF EXISTS idx_perfdata_points_time_brin;

        ALTER TABLE perfdata_points RENAME TO perfdata_points_legacy_0005;

        CREATE TABLE perfdata_points (
            time            TIMESTAMPTZ      NOT NULL,
            host_name       TEXT             NOT NULL,
            service_desc    TEXT             NOT NULL DEFAULT '',
            metric          TEXT             NOT NULL,
            value           DOUBLE PRECISION NOT NULL,
            uom             TEXT             NOT NULL DEFAULT '',
            warn            DOUBLE PRECISION,
            crit            DOUBLE PRECISION,
            min_val         DOUBLE PRECISION,
            max_val         DOUBLE PRECISION,
            brok_source     TEXT,
            scheduler_epoch BIGINT,
            brok_seq        BIGINT,
            brok_item_idx   INT
        ) PARTITION BY RANGE (time);

        CREATE TABLE perfdata_points_default PARTITION OF perfdata_points DEFAULT;

        FOR d IN SELECT generate_series((CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::DATE - 7,
                                        (CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::DATE + 7,
                                        INTERVAL '1 day')::DATE
        LOOP
            part_name := 'perfdata_points_' || to_char(d, 'YYYYMMDD');
            start_ts  := (d::TIMESTAMP AT TIME ZONE 'UTC');
            end_ts    := ((d + 1)::TIMESTAMP AT TIME ZONE 'UTC');
            EXECUTE format(
                'CREATE TABLE IF NOT EXISTS %I PARTITION OF perfdata_points FOR VALUES FROM (%L) TO (%L)',
                part_name, start_ts, end_ts
            );
        END LOOP;

        INSERT INTO perfdata_points (
            time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val
        )
        SELECT
            time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val
        FROM perfdata_points_legacy_0005;

        DROP TABLE perfdata_points_legacy_0005;
    ELSIF v_relkind = 'p' THEN
        ALTER TABLE perfdata_points
            ADD COLUMN IF NOT EXISTS brok_source     TEXT,
            ADD COLUMN IF NOT EXISTS scheduler_epoch BIGINT,
            ADD COLUMN IF NOT EXISTS brok_seq        BIGINT,
            ADD COLUMN IF NOT EXISTS brok_item_idx   INT;
    END IF;
END $$;

CREATE INDEX IF NOT EXISTS idx_perfdata_query
    ON perfdata_points (host_name, service_desc, metric, time DESC);

CREATE INDEX IF NOT EXISTS idx_perfdata_points_time_brin
    ON perfdata_points USING brin (time);

CREATE UNIQUE INDEX IF NOT EXISTS idx_perfdata_points_brok_idemp
    ON perfdata_points (time, brok_source, scheduler_epoch, brok_seq, brok_item_idx)
    WHERE brok_source IS NOT NULL;

-- Backfill perfdata_metric_catalog from existing data on upgrades
INSERT INTO perfdata_metric_catalog (host_name, service_desc, metric, last_seen)
SELECT host_name, service_desc, metric, MAX(ts)
FROM (
    SELECT host_name, service_desc, metric, MAX(time) AS ts
    FROM perfdata_points
    GROUP BY host_name, service_desc, metric
    UNION ALL
    SELECT host_name, service_desc, metric, MAX(bucket) AS ts
    FROM perfdata_hourly
    GROUP BY host_name, service_desc, metric
) src
GROUP BY host_name, service_desc, metric
ON CONFLICT (host_name, service_desc, metric) DO UPDATE
    SET last_seen = GREATEST(perfdata_metric_catalog.last_seen, EXCLUDED.last_seen);
