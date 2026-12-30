-- Multi-tenant contact scoping for RBAC users.
ALTER TABLE users ADD COLUMN IF NOT EXISTS contact_name TEXT NOT NULL DEFAULT '';
