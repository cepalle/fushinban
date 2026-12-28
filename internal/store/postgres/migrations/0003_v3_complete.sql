-- SPDX-License-Identifier: AGPL-3.0-or-later

ALTER TABLE host_states
    ADD COLUMN IF NOT EXISTS notes          TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS notes_url      TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS action_url     TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS icon_image     TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS icon_image_alt TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS coords_2d      TEXT NOT NULL DEFAULT '';

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS notes          TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS notes_url      TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS action_url     TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS icon_image     TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS icon_image_alt TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS coords_2d      TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS contact_downtimes (
    id           TEXT PRIMARY KEY,
    contact_name TEXT        NOT NULL,
    author       TEXT        NOT NULL,
    comment      TEXT        NOT NULL DEFAULT '',
    start_time   TIMESTAMPTZ NOT NULL,
    end_time     TIMESTAMPTZ NOT NULL,
    active       BOOLEAN     NOT NULL DEFAULT FALSE,
    cancelled    BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_contact_downtimes_name ON contact_downtimes (contact_name, cancelled, end_time DESC);

CREATE TABLE IF NOT EXISTS perfdata_hourly (
    bucket       TIMESTAMPTZ      NOT NULL,
    host_name    TEXT             NOT NULL,
    service_desc TEXT             NOT NULL DEFAULT '',
    metric       TEXT             NOT NULL,
    avg_val      DOUBLE PRECISION NOT NULL,
    min_val      DOUBLE PRECISION NOT NULL,
    max_val      DOUBLE PRECISION NOT NULL,
    samples      INT              NOT NULL DEFAULT 1,
    uom          TEXT             NOT NULL DEFAULT '',
    warn         DOUBLE PRECISION,
    crit         DOUBLE PRECISION,
    PRIMARY KEY (bucket, host_name, service_desc, metric)
);

CREATE INDEX IF NOT EXISTS idx_perfdata_hourly_lookup ON perfdata_hourly (host_name, service_desc, metric, bucket DESC);

CREATE TABLE IF NOT EXISTS config_revisions (
    id               BIGSERIAL PRIMARY KEY,
    path             TEXT        NOT NULL,
    content          TEXT        NOT NULL,
    previous_content TEXT        NOT NULL DEFAULT '',
    author           TEXT        NOT NULL DEFAULT '',
    message          TEXT        NOT NULL DEFAULT '',
    sha256           TEXT        NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_config_revisions_path_time ON config_revisions (path, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_config_revisions_time ON config_revisions (created_at DESC);
