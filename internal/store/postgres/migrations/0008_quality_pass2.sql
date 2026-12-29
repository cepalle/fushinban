-- shinken:no-transaction
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Quality Pass 2 Hardening:
-- 1. Idempotently ensure all 5 CHECK constraints from 0005 exist in current_schema()
--    (0005 omitted connamespace = current_schema()::regnamespace, skipping them on
--    secondary schemas in the same database).
-- 2. Execute ADD CONSTRAINT ... NOT VALID and VALIDATE CONSTRAINT in separate
--    top-level transactions so ACCESS EXCLUSIVE is never held across table scans.
-- 3. Separately validate chk_perfdata_points_value_finite if still unvalidated.

-- 1. chk_downtimes_time_order
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_downtimes_time_order'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'downtimes'::regclass
    ) THEN
        ALTER TABLE downtimes
            ADD CONSTRAINT chk_downtimes_time_order CHECK (end_time > start_time) NOT VALID;
    END IF;
END $$;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_downtimes_time_order'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'downtimes'::regclass
          AND NOT convalidated
    ) AND NOT EXISTS (
        SELECT 1 FROM downtimes WHERE NOT (end_time > start_time)
    ) THEN
        ALTER TABLE downtimes VALIDATE CONSTRAINT chk_downtimes_time_order;
    END IF;
END $$;

-- 2. chk_contact_downtimes_time_order
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_contact_downtimes_time_order'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'contact_downtimes'::regclass
    ) THEN
        ALTER TABLE contact_downtimes
            ADD CONSTRAINT chk_contact_downtimes_time_order CHECK (end_time > start_time) NOT VALID;
    END IF;
END $$;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_contact_downtimes_time_order'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'contact_downtimes'::regclass
          AND NOT convalidated
    ) AND NOT EXISTS (
        SELECT 1 FROM contact_downtimes WHERE NOT (end_time > start_time)
    ) THEN
        ALTER TABLE contact_downtimes VALIDATE CONSTRAINT chk_contact_downtimes_time_order;
    END IF;
END $$;

-- 3. chk_host_states_ranges
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_host_states_ranges'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'host_states'::regclass
    ) THEN
        ALTER TABLE host_states
            ADD CONSTRAINT chk_host_states_ranges
            CHECK (state BETWEEN 0 AND 3 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5) NOT VALID;
    END IF;
END $$;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_host_states_ranges'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'host_states'::regclass
          AND NOT convalidated
    ) AND NOT EXISTS (
        SELECT 1 FROM host_states
        WHERE NOT (state BETWEEN 0 AND 3 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5)
    ) THEN
        ALTER TABLE host_states VALIDATE CONSTRAINT chk_host_states_ranges;
    END IF;
END $$;

-- 4. chk_service_states_ranges
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_service_states_ranges'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'service_states'::regclass
    ) THEN
        ALTER TABLE service_states
            ADD CONSTRAINT chk_service_states_ranges
            CHECK (state BETWEEN 0 AND 4 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5) NOT VALID;
    END IF;
END $$;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_service_states_ranges'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'service_states'::regclass
          AND NOT convalidated
    ) AND NOT EXISTS (
        SELECT 1 FROM service_states
        WHERE NOT (state BETWEEN 0 AND 4 AND state_type IN (0, 1) AND business_impact BETWEEN 0 AND 5 AND effective_business_impact BETWEEN 0 AND 5)
    ) THEN
        ALTER TABLE service_states VALIDATE CONSTRAINT chk_service_states_ranges;
    END IF;
END $$;

-- 5. chk_users_auth_source
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_users_auth_source'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'users'::regclass
    ) THEN
        ALTER TABLE users
            ADD CONSTRAINT chk_users_auth_source CHECK (auth_source IN ('local', 'oidc')) NOT VALID;
    END IF;
END $$;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_users_auth_source'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'users'::regclass
          AND NOT convalidated
    ) AND NOT EXISTS (
        SELECT 1 FROM users WHERE auth_source NOT IN ('local', 'oidc')
    ) THEN
        ALTER TABLE users VALIDATE CONSTRAINT chk_users_auth_source;
    END IF;
END $$;

-- 6. Validate chk_perfdata_points_value_finite if left NOT VALID by 0007
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'chk_perfdata_points_value_finite'
          AND connamespace = current_schema()::regnamespace
          AND conrelid = 'perfdata_points'::regclass
          AND NOT convalidated
    ) AND NOT EXISTS (
        SELECT 1 FROM perfdata_points
        WHERE NOT (value <> 'NaN'::float8 AND value <> 'Infinity'::float8 AND value <> '-Infinity'::float8)
    ) THEN
        ALTER TABLE perfdata_points VALIDATE CONSTRAINT chk_perfdata_points_value_finite;
    END IF;
END $$;
