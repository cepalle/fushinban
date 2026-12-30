-- shinken:no-transaction
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Non-blocking search and comment retention indexes (H11 & H13).

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_comments_created_at
    ON comments (created_at DESC);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_state_history_host_trgm
    ON state_history USING gin (host_name /*shinken:pg_trgm*/gin_trgm_ops);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_notifications_host_trgm
    ON notifications USING gin (host_name /*shinken:pg_trgm*/gin_trgm_ops);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_audit_log_actor_target_trgm
    ON audit_log USING gin (actor /*shinken:pg_trgm*/gin_trgm_ops, target /*shinken:pg_trgm*/gin_trgm_ops);
