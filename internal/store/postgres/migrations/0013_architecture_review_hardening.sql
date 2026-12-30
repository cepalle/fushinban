-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Architecture Review Hardening (C6, C7, H9, H10):
-- 1. C6: Convert host_states/service_states.long_output_dict_id to nullable INTEGER with
--    FOREIGN KEY REFERENCES output_dictionaries(dict_id) ON DELETE RESTRICT (eliminating
--    TOCTOU dangling references).
-- 2. H10: Drop redundant 5-column idx_perfdata_points_brok_idemp B-tree to unlock tx.CopyFrom
--    bulk perfdata ingestion on the cursor-fenced production path.
-- 3. C7: Migrate any valid rows out of perfdata_points_default into daily UTC partitions,
--    DROP perfdata_points_default to enable DETACH PARTITION ... CONCURRENTLY, and pre-create
--    14 days ahead.
-- 4. H9: Create and backfill alert_latest_object_state for O(active) TakeOverAlerts, and
--    drop dead 0007 columns/indexes from notification_outbox.

-- 1. C6: Nullable long_output_dict_id + ON DELETE RESTRICT FK
ALTER TABLE host_states
    ALTER COLUMN long_output_dict_id DROP DEFAULT,
    ALTER COLUMN long_output_dict_id DROP NOT NULL;

ALTER TABLE service_states
    ALTER COLUMN long_output_dict_id DROP DEFAULT,
    ALTER COLUMN long_output_dict_id DROP NOT NULL;

UPDATE host_states
SET long_output_dict_id = NULL
WHERE long_output_dict_id = 0;

UPDATE service_states
SET long_output_dict_id = NULL
WHERE long_output_dict_id = 0;

-- Clean any orphaned dictionary references before enforcing the FK constraint.
UPDATE host_states hs
SET long_output_dict_id = NULL,
    long_output_blob = ''::bytea,
    long_output_sha256 = CASE
        WHEN hs.long_output <> '' THEN encode(sha256(convert_to(hs.long_output, 'UTF8')), 'hex')
        ELSE ''
    END
WHERE hs.long_output_dict_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM output_dictionaries od WHERE od.dict_id = hs.long_output_dict_id);

UPDATE service_states ss
SET long_output_dict_id = NULL,
    long_output_blob = ''::bytea,
    long_output_sha256 = CASE
        WHEN ss.long_output <> '' THEN encode(sha256(convert_to(ss.long_output, 'UTF8')), 'hex')
        ELSE ''
    END
WHERE ss.long_output_dict_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM output_dictionaries od WHERE od.dict_id = ss.long_output_dict_id);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'fk_host_states_long_output_dict'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'host_states'::regclass
    ) THEN
        ALTER TABLE host_states
            ADD CONSTRAINT fk_host_states_long_output_dict
            FOREIGN KEY (long_output_dict_id)
            REFERENCES output_dictionaries(dict_id)
            ON DELETE RESTRICT;
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'fk_service_states_long_output_dict'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'service_states'::regclass
    ) THEN
        ALTER TABLE service_states
            ADD CONSTRAINT fk_service_states_long_output_dict
            FOREIGN KEY (long_output_dict_id)
            REFERENCES output_dictionaries(dict_id)
            ON DELETE RESTRICT;
    END IF;
END $$;

DROP INDEX IF EXISTS idx_host_states_long_output_dict_id;
CREATE INDEX idx_host_states_long_output_dict_id
    ON host_states (long_output_dict_id) WHERE long_output_dict_id IS NOT NULL;

DROP INDEX IF EXISTS idx_service_states_long_output_dict_id;
CREATE INDEX idx_service_states_long_output_dict_id
    ON service_states (long_output_dict_id) WHERE long_output_dict_id IS NOT NULL;

-- 2. H10: Drop redundant 5-column perfdata idempotency B-tree
DROP INDEX IF EXISTS idx_perfdata_points_brok_idemp;

-- 3. C7: Evacuate valid rows from perfdata_points_default, drop default partition, pre-create +14d
DO $$
DECLARE
    v_relkind    "char";
    v_has_def    BOOLEAN;
    v_def_parent OID;
    d            DATE;
    part_name    TEXT;
    start_ts     TIMESTAMPTZ;
    end_ts       TIMESTAMPTZ;
BEGIN
    SELECT c.relkind INTO v_relkind
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points';

    IF v_relkind = 'p' THEN
        SELECT EXISTS (
            SELECT 1 FROM pg_class c
            JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points_default'
        ) INTO v_has_def;

        IF v_has_def THEN
            CREATE TEMP TABLE tmp_perfdata_default_0013 (LIKE perfdata_points) ON COMMIT DROP;

            INSERT INTO tmp_perfdata_default_0013
            SELECT * FROM perfdata_points_default
            WHERE time >= '1970-01-01T00:00:00Z'::timestamptz
              AND time <  '2100-01-01T00:00:00Z'::timestamptz;

            SELECT i.inhparent INTO v_def_parent
            FROM pg_inherits i
            JOIN pg_class c ON c.oid = i.inhrelid
            JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points_default'
            LIMIT 1;

            IF v_def_parent IS NOT NULL THEN
                ALTER TABLE perfdata_points DETACH PARTITION perfdata_points_default;
            END IF;
            DROP TABLE IF EXISTS perfdata_points_default;

            FOR d IN SELECT DISTINCT (time AT TIME ZONE 'UTC')::DATE FROM tmp_perfdata_default_0013 ORDER BY 1
            LOOP
                part_name := 'perfdata_points_' || to_char(d, 'YYYYMMDD');
                start_ts  := (d::TIMESTAMP AT TIME ZONE 'UTC');
                end_ts    := ((d + 1)::TIMESTAMP AT TIME ZONE 'UTC');
                EXECUTE format(
                    'CREATE TABLE IF NOT EXISTS %I PARTITION OF perfdata_points FOR VALUES FROM (%L) TO (%L)',
                    part_name, start_ts, end_ts
                );
            END LOOP;

            INSERT INTO perfdata_points SELECT * FROM tmp_perfdata_default_0013;
        END IF;

        FOR d IN SELECT generate_series(
            (CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::DATE,
            (CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::DATE + 14,
            INTERVAL '1 day'
        )::DATE
        LOOP
            part_name := 'perfdata_points_' || to_char(d, 'YYYYMMDD');
            start_ts  := (d::TIMESTAMP AT TIME ZONE 'UTC');
            end_ts    := ((d + 1)::TIMESTAMP AT TIME ZONE 'UTC');
            EXECUTE format(
                'CREATE TABLE IF NOT EXISTS %I PARTITION OF perfdata_points FOR VALUES FROM (%L) TO (%L)',
                part_name, start_ts, end_ts
            );
        END LOOP;
    END IF;
END $$;

-- 4. H9: Create and backfill alert_latest_object_state; drop dead 0007 outbox columns/indexes
CREATE TABLE IF NOT EXISTS alert_latest_object_state (
    host_name    TEXT        NOT NULL,
    service_desc TEXT        NOT NULL DEFAULT '',
    state_json   JSONB       NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (host_name, service_desc)
);

CREATE INDEX IF NOT EXISTS idx_alert_latest_object_state_updated_at
    ON alert_latest_object_state (updated_at);

INSERT INTO alert_latest_object_state (host_name, service_desc, state_json, updated_at)
SELECT DISTINCT ON (request_json->>'host_name', COALESCE(request_json->>'service_desc', ''))
    request_json->>'host_name',
    COALESCE(request_json->>'service_desc', ''),
    object_state,
    created_at
FROM notification_outbox
WHERE object_state IS NOT NULL
  AND (request_json->>'host_name') IS NOT NULL
ORDER BY request_json->>'host_name', COALESCE(request_json->>'service_desc', ''), created_at DESC, record_seq DESC
ON CONFLICT (host_name, service_desc) DO UPDATE SET
    state_json = EXCLUDED.state_json,
    updated_at = EXCLUDED.updated_at
WHERE EXCLUDED.updated_at >= alert_latest_object_state.updated_at;

ALTER TABLE notification_outbox
    DROP COLUMN IF EXISTS claimed_by,
    DROP COLUMN IF EXISTS claimed_until;

DROP INDEX IF EXISTS idx_notification_outbox_pending;
DROP INDEX IF EXISTS idx_notification_outbox_global_pending;
