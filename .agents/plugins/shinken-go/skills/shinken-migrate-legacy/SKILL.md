---
name: shinken-migrate-legacy
description: >-
  Perform a zero-loss migration from a legacy Shinken 2.x (Python) or Nagios 3/4 installation
  to Shinken-Go while preserving 100% of the original configuration untouched and importing all
  runtime state, active acknowledgements, downtimes, comments, alert/notification history, and
  performance metrics into persistent storage. Use whenever the user asks to migrate an old Shinken
  or Nagios instance, convert legacy .cfg files, or import legacy retention/history/perfdata
  without losing any data or configuration.
---

# Zero-Loss Legacy Shinken / Nagios Migration

Follow this strict 6-phase runbook to migrate an existing **Shinken 2.x** or **Nagios 3/4** installation to **Shinken-Go** with **zero data loss** and **100% preservation of the original configuration**.

## Helper Scripts & Mapping Reference

- Bash automation script (Linux/macOS BSD-portable): [scripts/zero-loss-migrate.sh](./scripts/zero-loss-migrate.sh)
- PowerShell automation script (Windows): [scripts/zero-loss-migrate.ps1](./scripts/zero-loss-migrate.ps1)
- Detailed directive/module/plugin/state mapping: [references/legacy-mapping-guide.md](./references/legacy-mapping-guide.md)

## Non-Negotiable Safety Invariants

1. **NEVER modify or delete the client's original legacy configuration directory in place.** `check-config` only reads it, but never start `all-in-one` or `arbiter` on it: they write Web Console changes, and a `.shinken` directory, into their `--config-dir`. Start them on the converted directory, or on a copy.
2. **ALWAYS create a timestamped read-only backup + SHA-256 manifest** of ALL inputs — config (`/etc/shinken` or `/etc/nagios`), retention/state (`/var/lib/shinken`), logs (`/var/log/shinken`), and perfdata spools — before converting or importing anything.
3. **ALWAYS verify object-count parity** (`hosts`, `services`, `contacts`, `commands`, `timeperiods`) between the legacy config and the migrated Shinken-Go config and abort on any mismatch before cutover.
4. **ALWAYS dry-run the data import** (`shinken import-legacy-data --dry-run`) before writing to the database, and pass database credentials via `SHINKEN_DATABASE_URL` environment variable (never `--database-url` CLI argv).

---

## Phase 1 — Immutable Backup (Preserve 100% of Legacy Config & Data)

Archive the entire legacy installation into a timestamped backup folder and record SHA-256 checksums (POSIX/macOS-portable):

```bash
TS=$(date -u +%Y%m%dT%H%M%SZ)
BACKUP_DIR="/var/backups/shinken-migration-${TS}"
mkdir -p "${BACKUP_DIR}"

# Preserve original configuration untouched
cp -Rp /etc/shinken "${BACKUP_DIR}/legacy-config-original"
# Preserve runtime state, retention, logs & perfdata
cp -Rp /var/lib/shinken "${BACKUP_DIR}/legacy-state-original"
cp -Rp /var/log/shinken "${BACKUP_DIR}/legacy-logs-original"
# Preserve custom plugins (if present)
[ -d /usr/lib/nagios/plugins ] && cp -Rp /usr/lib/nagios/plugins "${BACKUP_DIR}/legacy-plugins-original"

# Generate tamper-evident checksum manifest (works on Linux and stock macOS)
(cd "${BACKUP_DIR}" && find . -type f ! -name SHA256SUMS | LC_ALL=C sort | while IFS= read -r f; do
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$f"; else shasum -a 256 "$f"; fi
done > SHA256SUMS)
```

*(Or run `[scripts/zero-loss-migrate.sh](./scripts/zero-loss-migrate.sh)` / `[scripts/zero-loss-migrate.ps1](./scripts/zero-loss-migrate.ps1)` which executes Phases 1–5 automatically with strict parity enforcement.)*

---

## Phase 2 — Baseline Validation & Drop-In Parity Check

Validate the untouched legacy copy **directly** using Shinken-Go's native legacy parser (supports `shinken.cfg`, `nagios.cfg`, `interval_length=60`, host-template service inheritance, `duplicate_foreach`, `check_command bp_rule!...`, `criticity`, `normal_check_interval`, `\` continuations, Nagios holiday calendars):

```bash
shinken check-config --config-dir "${BACKUP_DIR}/legacy-config-original"
```

Record the exact baseline object counts (`hosts`, `services`, `commands`, `contacts`, `timeperiods`, `realms`, `service_deps`).

---

## Phase 3 — Automatic Config Conversion & Parity Audit

Run `shinken migrate-config` into a **brand-new output directory** (the original legacy folder stays 100% untouched as a permanent reference):

```bash
# 1. Inspect full JSON conversion & warning report first
shinken migrate-config \
  --from "${BACKUP_DIR}/legacy-config-original" \
  --convert-plugins=true \
  --target-mode=all-in-one \
  --dry-run --json > "${BACKUP_DIR}/migration-report.json"

# 2. Generate canonical Shinken-Go config directory (validated automatically)
shinken migrate-config \
  --from "${BACKUP_DIR}/legacy-config-original" \
  --to "/etc/shinken-go" \
  --convert-plugins=true \
  --target-mode=all-in-one
```

*(Pass `--target-mode=cluster` to retain distributed Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker blocks. Every Scheduler then needs `SHINKEN_DATABASE_URL`. Run a single `all-in-one` per database.)*

Verify **100% object-count parity**:

```bash
shinken check-config --config-dir /etc/shinken-go
```

Confirm:
- `hosts`, `services`, `contacts`, `commands`, and `timeperiods` counts in `/etc/shinken-go` match baseline counts exactly.
- Review every item in `warnings` from `migration-report.json`:
  - **Custom external plugins** (e.g. `check_custom_oracle.sh`): preserved untouched; copy them to `/opt/shinken-go/plugins` and run Poller/All-in-One with `--allow-external-plugins --plugin-dir /opt/shinken-go/plugins`.
  - **Legacy Python `.trig` triggers**: rewrite into safe declarative `define trigger { ... }` blocks in `/etc/shinken-go/advanced.cfg` (see `shinken-customize`).
  - **Legacy `poller_tag` / `reactionner_tag`**: map to `define realm` + `realm` on hosts/satellites if network segmentation is required.
  - **Legacy `define module`**: verify each mapped native replacement (Livestatus `:6557`, NSCA `:5667`, persistent retention, NOC Web Console, OIDC SSO).

*(Tip: For smaller incremental imports into a live cluster, admins can also use **WebUI → Config & Validator → Legacy Auto-Converter & Importer** or `POST /api/v1/config/migrate` with `apply: true`.)*

---

## Phase 4 — Zero-Loss Runtime State, History & Perfdata Import

Import **every** runtime object and historical record into persistent storage BEFORE starting the new Schedulers so Schedulers hydrate 100% of existing state, silences, and acknowledgements on first boot!

Always pass database credentials via the `SHINKEN_DATABASE_URL` environment variable rather than `--database-url` CLI flags so credentials are never exposed in `ps` / `/proc/*/cmdline`.

1. **Apply database schema migrations**:
   ```bash
   export SHINKEN_DATABASE_URL="postgres://shinken:...@db.internal:5432/shinken?sslmode=require"
   shinken migrate
   ```
2. **If legacy Shinken used Python `pickle-retention-file` (`retention.dat` pickle)**:
   Export it to standard Nagios flat `retention.dat` / `status.dat` format while the old instance is still readable (e.g. via Livestatus dump or `status.dat`), or point directly at Nagios/Shinken `retention.dat` / `status.dat`.
3. **Dry-run first (verify exact counts without writing)**:
   ```bash
   shinken import-legacy-data \
     --retention-file "${BACKUP_DIR}/legacy-state-original/retention.dat" \
     --log-files "${BACKUP_DIR}/legacy-logs-original/nagios.log,${BACKUP_DIR}/legacy-logs-original/archives" \
     --perfdata-files "${BACKUP_DIR}/legacy-state-original/perfdata" \
     --dry-run
   ```
4. **Execute idempotent zero-loss import + hourly rollups**:
   ```bash
   shinken import-legacy-data \
     --retention-file "${BACKUP_DIR}/legacy-state-original/retention.dat" \
     --log-files "${BACKUP_DIR}/legacy-logs-original/nagios.log,${BACKUP_DIR}/legacy-logs-original/archives" \
     --perfdata-files "${BACKUP_DIR}/legacy-state-original/perfdata" \
     --run-rollups=true
   ```

What is guaranteed preserved with zero loss:
- Host & service states (`UP`/`DOWN`/`UNREACHABLE`, `OK`/`WARN`/`CRIT`/`UNKNOWN`), outputs, last check timestamps, `active_checks_enabled`, and `notifications_enabled` flags.
- Active **acknowledgements** (sticky & persistent), **host/service downtimes**, **contact downtimes**, and **operator comments**.
- Full **alert history** (`HOST ALERT` / `SERVICE ALERT` → `state_history`) and **notification history** (`HOST NOTIFICATION` / `SERVICE NOTIFICATION` → `notifications`).
- Historical **performance metrics** (`perfdata_points`) plus automatic **hourly rollups** (`perfdata_hourly`).

---

## Phase 5 — Parallel Shadow Validation (Zero-Downtime Verification)

1. Start Shinken-Go pointing at `/etc/shinken-go` and the migrated database (with notifications temporarily disabled or pointed to `builtin://notify_log` while the old Shinken is still alerting: the two installations do not know each other, so both would send every alert).
2. Confirm Schedulers logged `hydrated runtime state from broker retention` with non-zero hosts/services/acks/downtimes/comments.
3. Verify parity via API:
   - `GET /api/v1/overview` → `total_hosts` & `total_services` match legacy counts.
   - `GET /api/v1/problems` → existing acknowledged/downtimed problems retain `acknowledged: true` / `in_downtime: true`.
   - `GET /api/v1/contact-downtimes` → active contact silences preserved.
   - `GET /api/v1/history?type=state` and `?type=notification` → historical logs queryable.
   - `GET /api/v1/admin/maintenance/stats` → `perfdata_rows` & `hourly_rollup_rows` populated.

---

## Phase 6 — Cutover & Instant Rollback Plan

- **Cutover**: Stop the notifications of the legacy installation first, then enable real notifications (`SHINKEN_SMTP_*` / webhooks), so that no alert is sent twice. Switch NSCA (`:5667`), Livestatus (`:6557`), and WebUI DNS/load-balancer to Shinken-Go, then stop the legacy Shinken/Nagios daemons (keep their archived configs & volumes intact for at least 30 days).
- **Instant Rollback**: Because `/etc/shinken` and `/var/lib/shinken` were never modified (and archived in `${BACKUP_DIR}`), simply stop Shinken-Go and restart the original legacy service if any unexpected regression occurs.
