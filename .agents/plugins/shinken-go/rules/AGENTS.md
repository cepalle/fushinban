---
description: Operational rules, safety invariants, and architecture guidelines for configuring, customizing, operating, and migrating Shinken-Go.
---

# Shinken-Go Operational Rules

Apply these invariants whenever working on Shinken-Go configurations, customizations, deployments, or legacy migrations:

1. **Always validate before reloading**:
   - Run `shinken check-config --config-dir <dir>` (or `POST /api/v1/config/validate`) before applying any `.cfg` change.
   - When modifying live cluster configs via the API, use `PUT /api/v1/config/file` (which stages, compiles, and validates in an isolated directory before atomic disk write and Arbiter hot reload) and rely on `POST /api/v1/config/revisions/{id}/rollback` if a change must be reverted.
   - Never delete `shinken.cfg`.
2. **Zero-loss legacy migration rule**:
   - Never overwrite, mutate, or delete a client's original legacy Shinken 2.x / Nagios 3/4 directory in place.
   - Always create an immutable timestamped backup archive + SHA-256 checksum manifest BEFORE running `shinken migrate-config` or `shinken import-legacy-data`.
   - Always verify object-count parity (hosts, services, contacts, groups, dependencies) and run `shinken import-legacy-data --dry-run` before writing into the database.
3. **Prefer pure-Go built-in plugins & safe declarative triggers**:
   - Use `builtin://check_http`, `builtin://check_json`, `builtin://check_tcp`, `builtin://check_dns`, `builtin://check_tls`, `builtin://check_icmp`, `builtin://check_snmp`, `builtin://check_nrpe`, `builtin://check_smtp`, `builtin://check_ssh`, `builtin://check_redis`, `builtin://check_postgres`, `builtin://check_statuspage`, `builtin://check_aws`, `builtin://check_gcp`, `builtin://check_ovh`, `builtin://check_azure`, `builtin://check_scaleway`, `builtin://check_cloudflare`, `builtin://check_dummy`, `builtin://check_self`, and `builtin://notify_smtp` / `builtin://notify_webhook` / `builtin://notify_log` whenever possible.
   - Only enable external plugin execution with BOTH `--allow-external-plugins` AND a strictly confined `--plugin-dir <dir>`.
   - Never reintroduce arbitrary Python `eval()` triggers; express check transformations using safe declarative `define trigger { ... }` blocks.
4. **Preserve HA & security posture**:
   - Keep `SHINKEN_RPC_TOKEN` set across all 6 daemons (`arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker`); enable mTLS (`--rpc-tls-cert`/`--rpc-tls-key`/`--rpc-tls-ca`) and API HTTPS (`--api-tls-cert`/`--api-tls-key`) in production.
   - Never store plaintext secrets or production passwords in committed `.cfg` files; pass secrets via environment variables or Kubernetes Secrets.
   - Ensure `cfg_dir=packs` exists in `shinken.cfg` so Monitoring Packs and WebUI-imported legacy configs hot-load cleanly.
5. **Never cause a duplicate alert**:
   - Give every `scheduler` the same `SHINKEN_DATABASE_URL`, and run a single `all-in-one` per database. Never start another one, on another database, to work around an outage.
   - Never delete `<config-dir>/.shinken` (or `SHINKEN_STATE_DIR`): it records the alerts sent while the database was down. Keep it out of version control.
   - An *unconfirmed* alert may already have been received. Check with the recipient before sending it again by hand.
