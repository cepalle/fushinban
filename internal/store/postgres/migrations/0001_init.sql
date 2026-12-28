-- SPDX-License-Identifier: AGPL-3.0-or-later

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT        NOT NULL UNIQUE,
    password_hash TEXT        NOT NULL,
    role          TEXT        NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
    display_name  TEXT        NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS config_snapshots (
    id            BIGSERIAL PRIMARY KEY,
    hash          TEXT        NOT NULL,
    source        TEXT        NOT NULL DEFAULT '',
    loaded_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    host_count    INT         NOT NULL DEFAULT 0,
    service_count INT         NOT NULL DEFAULT 0,
    command_count INT         NOT NULL DEFAULT 0,
    contact_count INT         NOT NULL DEFAULT 0,
    realm_count   INT         NOT NULL DEFAULT 0,
    raw_summary   JSONB       NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS idx_config_snapshots_loaded_at ON config_snapshots (loaded_at DESC);

CREATE TABLE IF NOT EXISTS daemons (
    name           TEXT PRIMARY KEY,
    role           TEXT        NOT NULL,
    realm          TEXT        NOT NULL DEFAULT 'All',
    address        TEXT        NOT NULL DEFAULT '',
    port           INT         NOT NULL DEFAULT 0,
    spare          BOOLEAN     NOT NULL DEFAULT FALSE,
    active         BOOLEAN     NOT NULL DEFAULT FALSE,
    healthy        BOOLEAN     NOT NULL DEFAULT FALSE,
    config_hash    TEXT        NOT NULL DEFAULT '',
    version        TEXT        NOT NULL DEFAULT '',
    last_heartbeat TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    stats          JSONB       NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE IF NOT EXISTS host_states (
    name                      TEXT PRIMARY KEY,
    alias                     TEXT        NOT NULL DEFAULT '',
    address                   TEXT        NOT NULL DEFAULT '',
    realm                     TEXT        NOT NULL DEFAULT 'All',
    host_groups               JSONB       NOT NULL DEFAULT '[]'::jsonb,
    parents                   JSONB       NOT NULL DEFAULT '[]'::jsonb,
    state                     INT         NOT NULL DEFAULT 3,
    state_type                INT         NOT NULL DEFAULT 0,
    attempt                   INT         NOT NULL DEFAULT 0,
    max_attempts              INT         NOT NULL DEFAULT 3,
    output                    TEXT        NOT NULL DEFAULT '',
    long_output               TEXT        NOT NULL DEFAULT '',
    perfdata                  JSONB       NOT NULL DEFAULT '[]'::jsonb,
    perfdata_raw              TEXT        NOT NULL DEFAULT '',
    latency_ms                DOUBLE PRECISION NOT NULL DEFAULT 0,
    execution_time_ms         DOUBLE PRECISION NOT NULL DEFAULT 0,
    last_check                TIMESTAMPTZ,
    next_check                TIMESTAMPTZ,
    last_state_change         TIMESTAMPTZ,
    last_hard_state_change    TIMESTAMPTZ,
    last_hard_state           INT         NOT NULL DEFAULT 3,
    last_notification         TIMESTAMPTZ,
    notification_number       INT         NOT NULL DEFAULT 0,
    problem_started_at        TIMESTAMPTZ,
    flapping                  BOOLEAN     NOT NULL DEFAULT FALSE,
    percent_state_change      DOUBLE PRECISION NOT NULL DEFAULT 0,
    state_history             JSONB       NOT NULL DEFAULT '[]'::jsonb,
    acknowledged              BOOLEAN     NOT NULL DEFAULT FALSE,
    in_downtime               BOOLEAN     NOT NULL DEFAULT FALSE,
    downtime_depth            INT         NOT NULL DEFAULT 0,
    active_checks_enabled     BOOLEAN     NOT NULL DEFAULT TRUE,
    passive_checks_enabled    BOOLEAN     NOT NULL DEFAULT TRUE,
    notifications_enabled     BOOLEAN     NOT NULL DEFAULT TRUE,
    business_impact           INT         NOT NULL DEFAULT 2,
    effective_business_impact INT         NOT NULL DEFAULT 2,
    is_problem                BOOLEAN     NOT NULL DEFAULT FALSE,
    is_impact                 BOOLEAN     NOT NULL DEFAULT FALSE,
    source_problems           JSONB       NOT NULL DEFAULT '[]'::jsonb,
    impacts                   JSONB       NOT NULL DEFAULT '[]'::jsonb,
    check_command             TEXT        NOT NULL DEFAULT '',
    scheduler_name            TEXT        NOT NULL DEFAULT '',
    custom_vars               JSONB       NOT NULL DEFAULT '{}'::jsonb,
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_host_states_state ON host_states (state);
CREATE INDEX IF NOT EXISTS idx_host_states_realm ON host_states (realm);
CREATE INDEX IF NOT EXISTS idx_host_states_scheduler ON host_states (scheduler_name);
CREATE INDEX IF NOT EXISTS idx_host_states_problem_bi ON host_states (is_problem, effective_business_impact DESC);

CREATE TABLE IF NOT EXISTS service_states (
    host_name                 TEXT        NOT NULL,
    description               TEXT        NOT NULL,
    display_name              TEXT        NOT NULL DEFAULT '',
    realm                     TEXT        NOT NULL DEFAULT 'All',
    service_groups            JSONB       NOT NULL DEFAULT '[]'::jsonb,
    state                     INT         NOT NULL DEFAULT 4,
    state_type                INT         NOT NULL DEFAULT 0,
    attempt                   INT         NOT NULL DEFAULT 0,
    max_attempts              INT         NOT NULL DEFAULT 3,
    output                    TEXT        NOT NULL DEFAULT '',
    long_output               TEXT        NOT NULL DEFAULT '',
    perfdata                  JSONB       NOT NULL DEFAULT '[]'::jsonb,
    perfdata_raw              TEXT        NOT NULL DEFAULT '',
    latency_ms                DOUBLE PRECISION NOT NULL DEFAULT 0,
    execution_time_ms         DOUBLE PRECISION NOT NULL DEFAULT 0,
    last_check                TIMESTAMPTZ,
    next_check                TIMESTAMPTZ,
    last_state_change         TIMESTAMPTZ,
    last_hard_state_change    TIMESTAMPTZ,
    last_hard_state           INT         NOT NULL DEFAULT 4,
    last_notification         TIMESTAMPTZ,
    notification_number       INT         NOT NULL DEFAULT 0,
    problem_started_at        TIMESTAMPTZ,
    flapping                  BOOLEAN     NOT NULL DEFAULT FALSE,
    percent_state_change      DOUBLE PRECISION NOT NULL DEFAULT 0,
    state_history             JSONB       NOT NULL DEFAULT '[]'::jsonb,
    acknowledged              BOOLEAN     NOT NULL DEFAULT FALSE,
    in_downtime               BOOLEAN     NOT NULL DEFAULT FALSE,
    downtime_depth            INT         NOT NULL DEFAULT 0,
    active_checks_enabled     BOOLEAN     NOT NULL DEFAULT TRUE,
    passive_checks_enabled    BOOLEAN     NOT NULL DEFAULT TRUE,
    notifications_enabled     BOOLEAN     NOT NULL DEFAULT TRUE,
    business_impact           INT         NOT NULL DEFAULT 2,
    effective_business_impact INT         NOT NULL DEFAULT 2,
    is_problem                BOOLEAN     NOT NULL DEFAULT FALSE,
    is_impact                 BOOLEAN     NOT NULL DEFAULT FALSE,
    source_problems           JSONB       NOT NULL DEFAULT '[]'::jsonb,
    impacts                   JSONB       NOT NULL DEFAULT '[]'::jsonb,
    bp_rule                   TEXT        NOT NULL DEFAULT '',
    bp_explanation            TEXT        NOT NULL DEFAULT '',
    check_command             TEXT        NOT NULL DEFAULT '',
    scheduler_name            TEXT        NOT NULL DEFAULT '',
    custom_vars               JSONB       NOT NULL DEFAULT '{}'::jsonb,
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (host_name, description)
);

CREATE INDEX IF NOT EXISTS idx_service_states_state ON service_states (state);
CREATE INDEX IF NOT EXISTS idx_service_states_realm ON service_states (realm);
CREATE INDEX IF NOT EXISTS idx_service_states_scheduler ON service_states (scheduler_name);
CREATE INDEX IF NOT EXISTS idx_service_states_problem_bi ON service_states (is_problem, effective_business_impact DESC);

CREATE TABLE IF NOT EXISTS state_history (
    id           BIGSERIAL PRIMARY KEY,
    object_type  TEXT        NOT NULL,
    host_name    TEXT        NOT NULL,
    service_desc TEXT        NOT NULL DEFAULT '',
    state        TEXT        NOT NULL,
    state_type   INT         NOT NULL,
    attempt      INT         NOT NULL DEFAULT 0,
    output       TEXT        NOT NULL DEFAULT '',
    occurred_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_state_history_lookup ON state_history (host_name, service_desc, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_state_history_time ON state_history (occurred_at DESC);

CREATE TABLE IF NOT EXISTS perfdata_points (
    id           BIGSERIAL PRIMARY KEY,
    time         TIMESTAMPTZ      NOT NULL,
    host_name    TEXT             NOT NULL,
    service_desc TEXT             NOT NULL DEFAULT '',
    metric       TEXT             NOT NULL,
    value        DOUBLE PRECISION NOT NULL,
    uom          TEXT             NOT NULL DEFAULT '',
    warn         DOUBLE PRECISION,
    crit         DOUBLE PRECISION,
    min_val      DOUBLE PRECISION,
    max_val      DOUBLE PRECISION
);

CREATE INDEX IF NOT EXISTS idx_perfdata_query ON perfdata_points (host_name, service_desc, metric, time DESC);
CREATE INDEX IF NOT EXISTS idx_perfdata_time ON perfdata_points (time DESC);

CREATE TABLE IF NOT EXISTS downtimes (
    id           TEXT PRIMARY KEY,
    object_type  TEXT        NOT NULL,
    host_name    TEXT        NOT NULL,
    service_desc TEXT        NOT NULL DEFAULT '',
    author       TEXT        NOT NULL,
    comment      TEXT        NOT NULL DEFAULT '',
    start_time   TIMESTAMPTZ NOT NULL,
    end_time     TIMESTAMPTZ NOT NULL,
    active       BOOLEAN     NOT NULL DEFAULT FALSE,
    cancelled    BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_downtimes_target ON downtimes (host_name, service_desc, cancelled);

CREATE TABLE IF NOT EXISTS acknowledgements (
    id           TEXT PRIMARY KEY,
    object_type  TEXT        NOT NULL,
    host_name    TEXT        NOT NULL,
    service_desc TEXT        NOT NULL DEFAULT '',
    author       TEXT        NOT NULL,
    comment      TEXT        NOT NULL DEFAULT '',
    sticky       BOOLEAN     NOT NULL DEFAULT FALSE,
    persistent   BOOLEAN     NOT NULL DEFAULT FALSE,
    notify       BOOLEAN     NOT NULL DEFAULT TRUE,
    active       BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_acks_target ON acknowledgements (host_name, service_desc, active);

CREATE TABLE IF NOT EXISTS comments (
    id           TEXT PRIMARY KEY,
    object_type  TEXT        NOT NULL,
    host_name    TEXT        NOT NULL,
    service_desc TEXT        NOT NULL DEFAULT '',
    author       TEXT        NOT NULL,
    content      TEXT        NOT NULL,
    persistent   BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_comments_target ON comments (host_name, service_desc, created_at DESC);

CREATE TABLE IF NOT EXISTS notifications (
    id                BIGSERIAL PRIMARY KEY,
    object_type       TEXT        NOT NULL,
    host_name         TEXT        NOT NULL,
    service_desc      TEXT        NOT NULL DEFAULT '',
    notification_type TEXT        NOT NULL,
    state             TEXT        NOT NULL,
    contact_name      TEXT        NOT NULL,
    command_name      TEXT        NOT NULL DEFAULT '',
    output            TEXT        NOT NULL DEFAULT '',
    success           BOOLEAN     NOT NULL DEFAULT TRUE,
    occurred_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_notifications_time ON notifications (occurred_at DESC);

CREATE TABLE IF NOT EXISTS audit_log (
    id          BIGSERIAL PRIMARY KEY,
    actor       TEXT        NOT NULL,
    action      TEXT        NOT NULL,
    target      TEXT        NOT NULL,
    details     JSONB       NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_audit_log_time ON audit_log (occurred_at DESC);
