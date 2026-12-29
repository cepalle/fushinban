-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Cross-check output mutualization:
-- 1. output_dictionaries stores shared Zstd dictionaries (or raw baselines) per check family.
-- 2. host_states and service_states gain sidecar columns for dictionary-compressed long_output
--    and its plaintext SHA-256 so unchanged or identical-dict writes skip TOAST rewrites.
-- 3. STORAGE EXTERNAL disables wasted PG pglz/lz4 re-compression on already-compressed Zstd blobs.
-- 4. Partial indexes speed up retention pruning NOT EXISTS reference checks.
-- 5. Backfill long_output_sha256 for existing non-empty plaintext rows.

CREATE TABLE IF NOT EXISTS output_dictionaries (
    dict_id        INT PRIMARY KEY,
    family_key     TEXT        NOT NULL,
    kind           TEXT        NOT NULL CHECK (kind IN ('zstd', 'raw')),
    content_sha256 TEXT        NOT NULL,
    dict_bytes     BYTEA       NOT NULL,
    sample_count   INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_used_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_output_dictionaries_family_created
    ON output_dictionaries (family_key, created_at DESC);

ALTER TABLE host_states
    ADD COLUMN IF NOT EXISTS long_output_dict_id INT   NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS long_output_blob    BYTEA NOT NULL DEFAULT ''::bytea,
    ADD COLUMN IF NOT EXISTS long_output_sha256  TEXT  NOT NULL DEFAULT '';

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS long_output_dict_id INT   NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS long_output_blob    BYTEA NOT NULL DEFAULT ''::bytea,
    ADD COLUMN IF NOT EXISTS long_output_sha256  TEXT  NOT NULL DEFAULT '';

ALTER TABLE host_states ALTER COLUMN long_output_blob SET STORAGE EXTERNAL;
ALTER TABLE service_states ALTER COLUMN long_output_blob SET STORAGE EXTERNAL;

CREATE INDEX IF NOT EXISTS idx_host_states_long_output_dict_id
    ON host_states (long_output_dict_id) WHERE long_output_dict_id > 0;
CREATE INDEX IF NOT EXISTS idx_service_states_long_output_dict_id
    ON service_states (long_output_dict_id) WHERE long_output_dict_id > 0;

UPDATE host_states
SET long_output_sha256 = encode(sha256(convert_to(long_output, 'UTF8')), 'hex')
WHERE long_output <> '' AND long_output_sha256 = '';

UPDATE service_states
SET long_output_sha256 = encode(sha256(convert_to(long_output, 'UTF8')), 'hex')
WHERE long_output <> '' AND long_output_sha256 = '';
