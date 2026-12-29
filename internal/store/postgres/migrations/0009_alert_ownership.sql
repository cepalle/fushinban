-- SPDX-License-Identifier: AGPL-3.0-or-later
-- At-most-once alert delivery:
-- 1. notification_outbox learns the 'dispatched' and 'unconfirmed' states, who dispatched an
--    alert and the state of the monitored object when it was raised.
-- 2. alert_owners names the only Scheduler process allowed to send alerts for each host.

ALTER TABLE notification_outbox
    ADD COLUMN IF NOT EXISTS dispatched_by TEXT        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS dispatched_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS object_state  JSONB,
    ADD COLUMN IF NOT EXISTS record_seq    BIGINT GENERATED ALWAYS AS IDENTITY;

ALTER TABLE notification_outbox DROP CONSTRAINT IF EXISTS notification_outbox_status_check;
ALTER TABLE notification_outbox
    ADD CONSTRAINT notification_outbox_status_check
    CHECK (status IN ('pending', 'dispatched', 'delivered', 'dead_letter', 'unconfirmed'));

-- Earlier versions could leave an alert pending after sending it. Nothing tells the two cases
-- apart, so what is still pending is closed instead of being sent a second time.
UPDATE notification_outbox
SET status = 'unconfirmed',
    last_error = 'recorded before the upgrade, may already have been sent',
    updated_at = NOW()
WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_notification_outbox_host_created
    ON notification_outbox ((request_json->>'host_name'), created_at DESC);

CREATE INDEX IF NOT EXISTS idx_notification_outbox_dispatched
    ON notification_outbox (dispatched_at)
    WHERE status = 'dispatched';

CREATE TABLE IF NOT EXISTS alert_owners (
    host_name       TEXT PRIMARY KEY,
    owner_id        TEXT        NOT NULL,
    leader_epoch    BIGINT      NOT NULL DEFAULT 0,
    scheduler_epoch BIGINT      NOT NULL DEFAULT 0,
    term            BIGINT      NOT NULL DEFAULT 1,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
