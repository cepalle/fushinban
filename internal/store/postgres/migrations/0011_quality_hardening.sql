-- SPDX-License-Identifier: AGPL-3.0-or-later

-- 1. Include 'unconfirmed' in notification_outbox retention pruning partial index
-- so RunRetentionMaintenance uses the index instead of scanning the full table.
DROP INDEX IF EXISTS idx_notification_outbox_prune;
CREATE INDEX idx_notification_outbox_prune
    ON notification_outbox (updated_at)
    WHERE status IN ('delivered', 'dead_letter', 'unconfirmed');
