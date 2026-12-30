-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Expression indexes matching sort=state keyset pagination on hot tables.
-- Steady-state OK/UP ticks do not alter state or effective_business_impact, preserving HOT updates.

CREATE INDEX IF NOT EXISTS idx_host_states_state_sort
    ON host_states (
        (CASE state WHEN 1 THEN 3 WHEN 2 THEN 2 WHEN 0 THEN 1 ELSE 0 END) DESC,
        effective_business_impact DESC,
        name ASC
    );

CREATE INDEX IF NOT EXISTS idx_service_states_state_sort
    ON service_states (
        (CASE state WHEN 2 THEN 4 WHEN 1 THEN 3 WHEN 3 THEN 2 WHEN 0 THEN 1 ELSE 0 END) DESC,
        effective_business_impact DESC,
        host_name ASC,
        description ASC
    );
