-- shinken:no-transaction
-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Partial expression indexes matching ListRootProblemsPage and GetOverview ordering
-- (effective_business_impact DESC, severity DESC, COLLATE "C" name/description ASC).
-- Partial WHERE is_problem = TRUE excludes healthy OK/UP rows so steady-state HOT updates stay intact.

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_host_states_root_problems_severity
    ON host_states (
        effective_business_impact DESC,
        (CASE state WHEN 1 THEN 5 ELSE 3 END) DESC,
        name COLLATE "C" ASC
    )
    WHERE is_problem = TRUE AND state IN (1, 2);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_service_states_root_problems_severity
    ON service_states (
        effective_business_impact DESC,
        (CASE state WHEN 2 THEN 4 WHEN 3 THEN 2 ELSE 1 END) DESC,
        host_name COLLATE "C" ASC,
        description COLLATE "C" ASC
    )
    WHERE is_problem = TRUE AND state IN (1, 2, 3);
