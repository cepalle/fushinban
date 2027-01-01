-- Add auth_source and contact_name scope fields to sse_tickets so HA multi-Broker
-- SSE stream tickets preserve full user scope parity across nodes.
ALTER TABLE sse_tickets
    ADD COLUMN IF NOT EXISTS auth_source  TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS contact_name TEXT NOT NULL DEFAULT '';
