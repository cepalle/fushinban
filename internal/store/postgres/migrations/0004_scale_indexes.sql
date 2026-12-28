-- SPDX-License-Identifier: AGPL-3.0-or-later
-- High-scale PostgreSQL 16 storage tuning & index optimizations:
-- 1. fillfactor=70 + aggressive autovacuum on hot state tables enables PostgreSQL HOT updates (~70-85% less index WAL).
-- 2. Partial indexes for root problems, unhandled alerts, BP rules, and active downtimes/acks.
-- 3. GIN jsonb_path_ops indexes for O(log N) hostgroup/servicegroup filtering.
-- 4. Missing composite (host_name, service_desc, occurred_at DESC, id DESC) index on notifications + BRIN on perfdata_points(time).

ALTER TABLE host_states SET (
    fillfactor = 70,
    autovacuum_vacuum_scale_factor = 0.02,
    autovacuum_analyze_scale_factor = 0.02
);

ALTER TABLE service_states SET (
    fillfactor = 70,
    autovacuum_vacuum_scale_factor = 0.02,
    autovacuum_analyze_scale_factor = 0.02
);

-- JSONB group containment (@>) indexes
CREATE INDEX IF NOT EXISTS idx_host_states_groups_gin
    ON host_states USING gin (host_groups jsonb_path_ops);

CREATE INDEX IF NOT EXISTS idx_service_states_groups_gin
    ON service_states USING gin (service_groups jsonb_path_ops);

-- Partial root-problem indexes (avoids scanning impacted rows during outages)
CREATE INDEX IF NOT EXISTS idx_host_states_root_problems
    ON host_states (effective_business_impact DESC, name ASC)
    WHERE is_problem = TRUE;

CREATE INDEX IF NOT EXISTS idx_service_states_root_problems
    ON service_states (effective_business_impact DESC, host_name ASC, description ASC)
    WHERE is_problem = TRUE;

-- Partial unhandled-problem and BP-rule indexes
CREATE INDEX IF NOT EXISTS idx_host_states_unhandled
    ON host_states (effective_business_impact DESC, state DESC, name ASC)
    WHERE state IN (1, 2) AND acknowledged = FALSE AND in_downtime = FALSE;

CREATE INDEX IF NOT EXISTS idx_service_states_unhandled
    ON service_states (effective_business_impact DESC, state DESC, host_name ASC, description ASC)
    WHERE state IN (1, 2, 3) AND acknowledged = FALSE AND in_downtime = FALSE;

CREATE INDEX IF NOT EXISTS idx_service_states_bp_only
    ON service_states (host_name ASC, description ASC)
    WHERE bp_rule <> '';

-- Missing composite index for per-host/service notifications + tie-breaking (occurred_at DESC, id DESC)
CREATE INDEX IF NOT EXISTS idx_notifications_host_time
    ON notifications (host_name, service_desc, occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_notifications_time_id
    ON notifications (occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_state_history_time_id
    ON state_history (occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_time_id
    ON audit_log (occurred_at DESC, id DESC);

-- Partial active indexes for global downtime/ack queries
CREATE INDEX IF NOT EXISTS idx_downtimes_active_global
    ON downtimes (start_time DESC)
    WHERE cancelled = FALSE;

CREATE INDEX IF NOT EXISTS idx_acknowledgements_active_global
    ON acknowledgements (created_at DESC)
    WHERE active = TRUE;

CREATE INDEX IF NOT EXISTS idx_contact_downtimes_active_global
    ON contact_downtimes (start_time DESC)
    WHERE cancelled = FALSE;

-- Compact BRIN index for append-only perfdata time-range scans and TTL pruning
CREATE INDEX IF NOT EXISTS idx_perfdata_points_time_brin
    ON perfdata_points USING brin (time);
