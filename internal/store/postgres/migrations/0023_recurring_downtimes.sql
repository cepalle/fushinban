-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Cycle 6: first-class recurring maintenance schedules.

CREATE TABLE IF NOT EXISTS recurring_downtimes (
    id               TEXT        PRIMARY KEY,
    name             TEXT        NOT NULL,
    target_type      TEXT        NOT NULL CHECK (target_type IN ('host', 'service', 'hostgroup', 'servicegroup', 'realm')),
    host_name        TEXT        NOT NULL DEFAULT '',
    service_desc     TEXT        NOT NULL DEFAULT '',
    target_name      TEXT        NOT NULL DEFAULT '',
    include_services BOOLEAN     NOT NULL DEFAULT FALSE,
    schedule_kind    TEXT        NOT NULL CHECK (schedule_kind IN ('daily', 'weekly', 'monthly')),
    weekdays         JSONB       NOT NULL DEFAULT '[]'::jsonb,
    day_of_month     INTEGER     NOT NULL DEFAULT 0,
    start_hour       INTEGER     NOT NULL CHECK (start_hour >= 0 AND start_hour <= 23),
    start_minute     INTEGER     NOT NULL CHECK (start_minute >= 0 AND start_minute <= 59),
    duration_minutes INTEGER     NOT NULL CHECK (duration_minutes >= 1 AND duration_minutes <= 43200),
    timezone         TEXT        NOT NULL DEFAULT 'UTC',
    fixed            BOOLEAN     NOT NULL DEFAULT TRUE,
    comment          TEXT        NOT NULL DEFAULT '',
    author           TEXT        NOT NULL DEFAULT '',
    enabled          BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_recurring_downtimes_enabled ON recurring_downtimes (enabled, name ASC, id ASC);
