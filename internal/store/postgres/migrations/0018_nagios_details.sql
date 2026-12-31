-- SPDX-License-Identifier: AGPL-3.0-or-later
-- What Nagios keeps about a check and a notification: when each state was last seen, who made
-- the check, and the message as contacts read it.

ALTER TABLE host_states
    ADD COLUMN IF NOT EXISTS state_times     BIGINT[] NOT NULL DEFAULT '{0,0,0,0}',
    ADD COLUMN IF NOT EXISTS check_source    TEXT     NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS notification_id BIGINT   NOT NULL DEFAULT 0;

ALTER TABLE service_states
    ADD COLUMN IF NOT EXISTS state_times     BIGINT[] NOT NULL DEFAULT '{0,0,0,0}',
    ADD COLUMN IF NOT EXISTS check_source    TEXT     NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS notification_id BIGINT   NOT NULL DEFAULT 0;

ALTER TABLE notifications
    ADD COLUMN IF NOT EXISTS command       TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS plugin_output TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS author        TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS comment       TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS state_type    INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS attempt       INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS global        BOOLEAN NOT NULL DEFAULT FALSE;
