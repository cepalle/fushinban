<!-- Copy of docs/en/reference.md. Change that file, then run: node site/scripts/references.mjs -->

# Reference

Commands, API and environment variables. `fushinban <command> --help` always gives the options of the version you have.

## Commands

| Command | Use |
| --- | --- |
| `fushinban all-in-one` | Run everything in one process |
| `fushinban arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker` | Run one role |
| `fushinban check-config` | Check a configuration. `-s` adds a summary of the load. `fushinban -v` does the same |
| `fushinban migrate-config` | [Convert](https://cepalle.github.io/fushinban/docs/migration/) Nagios or Shinken files |
| `fushinban import-legacy-data` | [Import](https://cepalle.github.io/fushinban/docs/migration/#3-import-the-past) states, history and measurements |
| `fushinban packs` | List, show, install or remove [monitoring packs](https://cepalle.github.io/fushinban/docs/extend/#monitoring-packs) |
| `fushinban discover` | [Scan a network](https://cepalle.github.io/fushinban/docs/extend/#discovery) |
| `fushinban migrate` | Create or upgrade the tables of the database |
| `fushinban db-copy` | [Copy data](https://cepalle.github.io/fushinban/docs/storage/#back-up) from one supported database to another |
| `fushinban db-encrypt` | [Encrypt the database](./security.md#encrypt-the-database), or change the key |
| `fushinban objects-cache` | Write an `objects.cache` file |
| `fushinban nagios`, `fushinban nagiostats` | [Take the place](https://cepalle.github.io/fushinban/docs/compatibility/#programs-of-nagios) of the programs of Nagios |
| `fushinban status-dat` | Explain how to write a `status.dat` file |
| `fushinban version` | Show the version |

On Linux and macOS, `SIGHUP` makes `arbiter` and `all-in-one` read the configuration again. On Windows, the binary also runs natively as a Windows Service when started by the Service Control Manager (`sc.exe`).

## API

The API listens on port 8090 (`FUSHINBAN_API_ADDR`). Every route, request body, and RFC 7807 error response is specified in [openapi.yaml](https://cepalle.github.io/fushinban/downloads/raw/openapi.yaml), validated on every change.

### Authentication and examples

Browser sessions use an `HttpOnly` cookie set by `POST /api/v1/auth/login` or OpenID Connect SSO. Scripts and automation can pass the JWT returned in `.token` as `Authorization: Bearer $TOKEN`, or store the session cookie with `curl -c cookies.txt` / `-b cookies.txt`:

```bash
# Authenticate with Bearer token
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "fushinban-admin"}' | jq -r .token)

# Fetch open root problems
curl -s -H "Authorization: Bearer $TOKEN" "http://localhost:8090/api/v1/problems?unhandled=true"

# Bulk-acknowledge matching problems (up to 5,000 per request)
curl -s -X POST http://localhost:8090/api/v1/commands/problems \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"action":"acknowledge","hostgroup":"web-servers","sticky":true,"notify":false,"comment":"Investigating #INC-42"}'

# Open a live SSE stream using a short-lived ticket
TICKET=$(curl -s -X POST http://localhost:8090/api/v1/stream/ticket \
  -H "Authorization: Bearer $TOKEN" | jq -r .ticket)
curl -s --no-buffer "http://localhost:8090/api/v1/stream?ticket=$TICKET"
```

### Authentication and users

| Method and path | Role | Use |
| --- | --- | --- |
| `POST /api/v1/auth/login`, `POST /api/v1/auth/logout` | public | Sign in (returns JWT and sets `HttpOnly` cookie) or revoke session |
| `GET /api/v1/auth/oidc/config`, `GET /api/v1/auth/oidc/login`, `GET /api/v1/auth/oidc/callback` | public | OpenID Connect discovery, redirect and callback (`POST` callback when form post is enabled) |
| `GET /api/v1/auth/session` | public | Session check without `401` noise |
| `GET /api/v1/auth/me` | `viewer`+ | Current user profile, role, contact scope and config delegation flag |
| `GET /api/v1/users`, `POST /api/v1/users` | `admin` | List or create local accounts |
| `PUT /api/v1/users/{id}`, `PATCH /api/v1/users/{id}`, `DELETE /api/v1/users/{id}` | `admin` | Update role, password, contact scope or config delegation; delete account |

### Monitoring, triage and telemetry

All monitoring read routes respect contact scoping and redact sensitive fields for `viewer` accounts.

| Method and path | Role | Use |
| --- | --- | --- |
| `GET /api/v1/overview` | `viewer`+ | Cluster totals, unhandled problem counts, daemon health and storage backend |
| `GET /api/v1/problems` | `viewer`+ | Open root problems ordered by impact. Filter with `q`, `realm`, `hostgroup`, `servicegroup`, `host`, `check`, `business_impact`, `symptom`, `state`, `unhandled` |
| `GET /api/v1/problems/groups` | `viewer`+ | Root problems grouped by `symptom`, `check`, `host`, `hostgroup`, `servicegroup` or `realm` |
| `GET /api/v1/explore` | `viewer`+ | Hierarchical rollups at any level (`realm`, `hostgroup`, `servicegroup`, `business_impact`, `check`, `host`, `service`) |
| `GET /api/v1/diagnosis` | `viewer`+ | Automated clues, cause chain, concurrent failures, recent config edits and timeline for a host or service |
| `GET /api/v1/hosts`, `GET /api/v1/hosts/{name}` | `viewer`+ | Cursor-paginated host inventory (`state`, `realm`, `hostgroup`, `problem`, `unhandled`, `flapping`, `in_downtime`, `acknowledged`, `state_type`, `checks_disabled`, `notifications_disabled`, `q`, `sort`) and single host detail |
| `GET /api/v1/hosts/export.csv` | `viewer`+ | Stream up to 50,000 filtered hosts as RFC 4180 formula-safe CSV in keyset chunks (honors contact scope, role redaction, and sets `X-Export-Truncated`) |
| `GET /api/v1/services`, `GET /api/v1/services/{host}/{service}` | `viewer`+ | Cursor-paginated service inventory (`state`, `host`, `realm`, `hostgroup`, `servicegroup`, `bp_only`, `problem`, `unhandled`, `flapping`, `in_downtime`, `acknowledged`, `state_type`, `checks_disabled`, `notifications_disabled`, `q`, `sort`) and single service detail |
| `GET /api/v1/services/export.csv` | `viewer`+ | Stream up to 50,000 filtered services as RFC 4180 formula-safe CSV in keyset chunks (honors `hostgroup` and runtime facets, contact scope, role redaction, and sets `X-Export-Truncated`) |
| `GET /api/v1/events` | `viewer`+ | Unified event console pinning open root problems above state changes and notifications |
| `GET /api/v1/weather` | `viewer`+ | Health weather summary grouped by realm, host group, service group or business impact |
| `GET /api/v1/downtimes`, `GET /api/v1/comments`, `GET /api/v1/acknowledgements`, `GET /api/v1/contact-downtimes` | `viewer`+ | Active and scheduled annotations (with DB-level contact-scope pushdown) and contact silences |
| `GET /api/v1/recurring-downtimes`, `POST /api/v1/recurring-downtimes/preview` | `viewer`+ | List contact-scoped recurring maintenance schedules (with `next_occurrences`) or preview up to 20 upcoming DST-safe windows (default 5) |
| `GET /api/v1/perfdata`, `POST /api/v1/perfdata/batch` | `viewer`+ | Single-series or multi-target (up to 16) performance measurements and hourly rollups. Accepts `from`, optional RFC3339 `to` (for brush zoom windows), and `points` |
| `GET /api/v1/history` | `viewer`+ | Keyset-paginated state changes, notifications and (for `admin`) audit log entries; filterable by `state`, `state_type` (`HARD`/`SOFT`), `from`, `to`, `host`, `service`, and `q` |
| `GET /api/v1/reports/availability`, `/summary`, `/histogram` | `viewer`+ | Nagios-compatible availability, top alert producers and transition histograms |
| `GET /api/v1/reports/sla-compliance`, `GET /api/v1/reports/sla-trend` | `viewer`+ | SLA target compliance, error budget burn-down, live multi-window `burn_rate` (`ok`/`slow_burn`/`fast_burn`/`exhausted`, `1h`/`6h`/`24h` multipliers & exhaustion forecast), and daily availability trends |
| `POST /api/v1/checks/inspect` | `viewer`+ (`command_override`: `admin` / delegated) | Resolve effective check command, active `checkmodulation`/`macromodulation` overrides, redacted argv, scheduling metadata, and macro provenance table under strict contact scope (enforced before existence checks; `$USERn$` and secret values redacted) |
| `POST /api/v1/notifications/simulate` | `viewer`+ | Dry-run alert notification routing, object suppression gates, escalations, contact downtimes, and notification ways under contact scope without mutating live state (command arguments redacted for non-admin) |
| `POST /api/v1/stream/ticket`, `GET /api/v1/stream` | `viewer`+ | Issue a short-lived SSE ticket and subscribe to the real-time event stream |

### Dashboards, topology and queries

| Method and path | Role | Use |
| --- | --- | --- |
| `GET /api/v1/views`, `POST /api/v1/views` | `viewer`+ | List visible [dashboards](https://cepalle.github.io/fushinban/docs/dashboards/) and saved filters, or create a new one |
| `GET /api/v1/views/default` | `viewer`+ | Resolve the default dashboard for the current user or their contact group |
| `GET /api/v1/views/{id}`, `PUT /api/v1/views/{id}`, `DELETE /api/v1/views/{id}` | `viewer`+ | Read, update (owner, shared editor or `admin`) or delete (owner or `admin`) a saved view |
| `GET /api/v1/topology` | `viewer`+ | Six-daemon cluster status, active/spare roles, `config_hash` sync, ingest lag, Poller `exec_p95_ms`/`exec_p95_5m_ms`/`timeouts_1m`/`max_slots`, Scheduler `latency_p95_ms`/`latency_p95_5m_ms`/`overdue_checks`, and satellite `needs_config_streak`/`last_push_error` |
| `POST /api/v1/topology/daemons/{name}/resync` | `admin` | Trigger an immediate targeted config push to one satellite daemon bypassing Arbiter backoff timers (`RESYNC_DAEMON` audit event) |
| `GET /api/v1/impact-graph` | `viewer`+ | Causal dependency and `bp_rule` DAG. Filterable by `root`, `radius`, `max_nodes`, `realm`, and `problems_only` |
| `POST /api/v1/bp-rules/preview` | `viewer`+ | Evaluate a `bp_rule` expression against live states and generate its `.cfg` block |
| `POST /api/v1/livestatus` | `viewer`+ | Execute a Livestatus LQL query under the caller's role and contact scope |

### Operator commands

| Method and path | Role | Use |
| --- | --- | --- |
| `POST /api/v1/commands/force-check` | `operator`+ | Schedule an immediate forced check on a host or service |
| `POST /api/v1/commands/acknowledge`, `POST /api/v1/commands/remove-ack` | `operator`+ | Acknowledge a problem (`sticky`, `persistent`, `notify`, optional RFC3339 `expire_time` for timed snoozes) or clear it |
| `POST /api/v1/commands/problems` | `operator`+ | Bulk `acknowledge`, `downtime`, or `force_check` across all matching root problems (up to 5,000 per call) |
| `POST /api/v1/commands/bulk` | `operator`+ | Execute `acknowledge`, `downtime`, `force_check`, `enable_notifications`, `disable_notifications`, `enable_checks`, or `disable_checks` across up to 500 explicit deduplicated targets in one batch (per-target contact scope, single `BULK_COMMAND` audit event) |
| `POST /api/v1/commands/downtime`, `DELETE /api/v1/commands/downtime/{id}` | `operator`+ | Schedule or cancel a host/service maintenance window |
| `POST /api/v1/downtimes/group` | `operator`+ | Schedule maintenance for all in-scope objects in a `hostgroup`, `servicegroup`, or `realm` (up to 5,000 targets) with optional `include_services` and cycle-safe parent→child `propagate` (`SCHEDULE_GROUP_DOWNTIME` audit event) |
| `POST /api/v1/recurring-downtimes`, `PUT /api/v1/recurring-downtimes/{id}`, `DELETE /api/v1/recurring-downtimes/{id}` | `operator`+ | Create, update, or delete first-class recurring maintenance schedules (`daily`/`weekly`/`monthly`, IANA timezone, fixed/flexible, strict contact-scope and 5,000-target ceiling validation on save, immediate 48h materialization, cancels no-longer-planned future materialized windows on update/pause/delete, `CREATE_`/`UPDATE_`/`DELETE_RECURRING_DOWNTIME` audit events) |
| `POST /api/v1/commands/contact-downtime`, `DELETE /api/v1/commands/contact-downtime/{id}` | `operator`+ | Silence or re-enable notifications for one contact |
| `POST /api/v1/commands/comment`, `DELETE /api/v1/commands/comment/{id}` | `operator`+ | Add or delete an operator comment |
| `POST /api/v1/commands/toggle` | `operator`+ | Enable or disable active checks, notifications, passive checks, event handlers or flap detection |
| `POST /api/v1/commands/raw` | `operator`+ | Dispatch any of the 172 classic `nagios.cmd` external commands (`CHANGE_*` and system commands require `admin`) |
| `POST /api/v1/passive` | `operator`+ | Submit a passive check result over HTTP |

### Configuration, drafts, packs and administration

| Method and path | Role | Use |
| --- | --- | --- |
| `GET /api/v1/config`, `/config/contacts`, `/config/filter-values` | `viewer`+ | Compiled object snapshot, contacts list and filter autocomplete values |
| `POST /api/v1/config/validate`, `POST /api/v1/config/migrate` | `viewer`+ (`overlay: true`: `admin` / delegated) | Dry-run `.cfg` validation (standalone sandbox or live bundle overlay) and Nagios/Shinken auto-converter |
| `POST /api/v1/config/reload` | `admin` | Trigger an Arbiter hot reload |
| `GET /api/v1/config/files`, `GET /api/v1/config/file`, `PUT /api/v1/config/file`, `DELETE /api/v1/config/file` | `admin` / delegated | Browse and edit `.cfg` files with `expected_sha256` optimistic locking and hot reload |
| `GET /api/v1/config/revisions`, `POST /api/v1/config/revisions/{id}/rollback` | `admin` (rollback: `admin` / delegated) | Inspect line-diff revision history and restore a prior revision |
| `GET /api/v1/config/object-schema`, `GET /api/v1/config/provenance`, `POST /api/v1/config/render-block` | `admin` / delegated | Structured form schema, template inheritance provenance and surgical block diff preview |
| `GET /api/v1/config/drafts`, `POST /api/v1/config/drafts`, `POST /api/v1/config/drafts/bulk` | `admin` / delegated | List or stage single-object and bulk-attribute [change drafts](https://cepalle.github.io/fushinban/docs/configuration/#change-drafts-and-structured-forms) |
| `GET / PUT / DELETE /api/v1/config/drafts/{id}` | `admin` / delegated | Read, edit or discard a staged change draft |
| `POST /api/v1/config/drafts/{id}/validate`, `/submit`, `/apply` | `admin` / delegated | Validate a draft, submit for admin review, or apply atomically and reload |
| `GET /api/v1/packs`, `POST /api/v1/packs/{name}/install` | `viewer`+ (`install`: `admin`) | List monitoring packs and install a pack into `packs/` |
| `POST /api/v1/discovery/scan`, `GET /api/v1/discovery/runs`, `GET /api/v1/discovery/rules` | `admin` | Run CIDR port scans, browse scan history and list compiled `discoveryrule` objects |
| `POST /api/v1/discovery/analyze`, `POST /api/v1/discovery/host-analyze` | `admin` | Analyze JSON inventories or probe a single host via SNMPv2c / WinRM |
| `GET /api/v1/sources`, `GET /api/v1/sources/runs`, `POST /api/v1/sources/{name}/run` | `admin` | Inspect scheduled `fushinban_source` collectors, run history and trigger an immediate sync |
| `GET /api/v1/admin/maintenance/stats`, `POST /api/v1/admin/maintenance/prune`, `DELETE /api/v1/admin/output-dictionaries/{id}` | `admin` | Inspect telemetry row counts (including `output_dictionary`) and server `effective_policy` TTLs, run hourly rollup and TTL pruning, or remove an output dictionary |
| `POST /api/v1/admin/notifications/test` | `admin` | Dispatch a synthetic `[FUSHINBAN TEST]` alert through a safe compiled built-in channel (`notify_log`, `notify_webhook`, `notify_smtp`, SSRF-filtered via `netguard.SafeDialer`; records `TEST_NOTIFICATION` audit event) |
| `POST /api/v1/admin/checks/test` | `admin` | Execute a non-mutating one-shot built-in `builtin://` check probe (`AllowExternal: false`, max-4 concurrency semaphore, `timeout_sec <= 15`, `netguard` SSRF policy governed by `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` for private CIDRs, Nagios perfdata threshold evaluation, zero state/history/notification writes, secret-free `TEST_CHECK` audit event) |
| `GET /healthz`, `GET /readyz`, `GET /metrics` | public (`/metrics` optional token) | Liveness, readiness and Prometheus metrics |
| `GET /cgi-bin/*json.cgi`, `GET /nagios/cgi-bin/*` | authenticated | Nagios 4 JSON CGIs and classic HTML CGIs governed by `cgi.cfg` |

## Variables

Variables that start with `SHINKEN_`, the former name of the project, [are no longer read](https://cepalle.github.io/fushinban/docs/migration/#coming-from-shinken-go).

> [!NOTE]
> Most variables also have a matching CLI flag (for example, `FUSHINBAN_CONFIG_DIR` maps to `--config-dir`). The following settings are **environment-only** (no CLI flag): `FUSHINBAN_SMTP_*`, `FUSHINBAN_AUTO_MEMLIMIT`, `FUSHINBAN_MEMLIMIT_RATIO`, `FUSHINBAN_DB_ENCRYPTION_KEY`, `FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS`, and `FUSHINBAN_DB_ENCRYPT_OUTPUTS`. Conversely, `--passive` (on `poller` and `reactionner`) and `--spool-dir` (on `poller`) are **CLI-only** and have no environment variable.

### Base

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_CONFIG_DIR` | Configuration directory | `./configs/demo` |
| `FUSHINBAN_DATABASE_URL` | Address of the [database](https://cepalle.github.io/fushinban/docs/storage/#choose-the-database). Empty: everything stays in memory | |
| `FUSHINBAN_DB_ENCRYPTION_KEY` | Optional 32-byte AES-256-GCM key (hex or base64) encrypting sensitive database fields at rest | |
| `FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS` | Comma-separated retired encryption keys kept for decryption during key rotation | |
| `FUSHINBAN_DB_ENCRYPT_OUTPUTS` | Optional (`true`/`false`, default `false`): also encrypt check output messages in database (disables substring search on outputs) | `false` |
| `FUSHINBAN_STATE_DIR` | Alerts sent during a database outage, for `all-in-one` | `.fushinban` in the configuration directory |
| `FUSHINBAN_PACKS_DIR` | Directory of your own packs | |
| `FUSHINBAN_API_ADDR` | Address of the API | `:8090` |
| `FUSHINBAN_ADMIN_USER`, `FUSHINBAN_ADMIN_PASSWORD` | First account | `admin`, `fushinban-admin` |
| `FUSHINBAN_JWT_SECRET` | Signs the sessions, 32 characters at least | |
| `FUSHINBAN_JWT_PREVIOUS_SECRET` | Old secret, still accepted during a change | |
| `FUSHINBAN_RPC_TOKEN` | Secret shared by the daemons | |
| `FUSHINBAN_DEV_MODE` | Relaxes the security checks. Never in production | `false` |
| `FUSHINBAN_LOG_LEVEL` | `debug`, `info`, `warn` or `error` | `info` |
| `FUSHINBAN_LOG_FORMAT` | `text` or `json` | `text` |
| `FUSHINBAN_OBJECTS_CACHE` | File written by `fushinban objects-cache` | |

### Database and storage

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_AUTO_MIGRATE` | Upgrade the tables at startup | `true` |
| `FUSHINBAN_FROM_DATABASE_URL`, `FUSHINBAN_TO_DATABASE_URL` | Source and destination databases for `fushinban db-copy` | |
| `FUSHINBAN_DB_MAX_CONNS`, `FUSHINBAN_DB_MIN_CONNS` | Connections of each daemon | By role |
| `FUSHINBAN_DB_PGBOUNCER_TX_POOL` | For PgBouncer in transaction mode | `false` |
| `FUSHINBAN_OUTPUT_MUTUALIZATION` | Compress long outputs together | `true` |
| `FUSHINBAN_RETENTION_PERFDATA_DAYS` | Detailed measurements, in days | `7` |
| `FUSHINBAN_RETENTION_ROLLUP_DAYS` | Hourly measurements | `90` |
| `FUSHINBAN_RETENTION_HISTORY_DAYS` | Changes of state | `90` |
| `FUSHINBAN_RETENTION_NOTIFICATION_DAYS` | Alerts sent | As `FUSHINBAN_RETENTION_HISTORY_DAYS` |
| `FUSHINBAN_RETENTION_COMMENTS_DAYS` | Expired comments | `90` |
| `FUSHINBAN_RETENTION_AUDIT_DAYS` | Audit log | `365` |
| `FUSHINBAN_RETENTION_OUTPUT_DICT_DAYS` | Unused compression dictionaries | `30` |
| `FUSHINBAN_RETENTION_INTERVAL` | Time between two clean-ups | `1h` |

### Roles

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_NAME` | Name of the daemon, as in the configuration | `arbiter-1`, `scheduler-1`... |
| `FUSHINBAN_LISTEN` | Address it listens on | [Port of the role](https://cepalle.github.io/fushinban/docs/high-availability/#set-up-a-cluster) |
| `FUSHINBAN_ADVERTISE_ADDR`, `FUSHINBAN_PORT` | Address and port given to the others | |
| `FUSHINBAN_REALM` | Its realm | `All` |
| `FUSHINBAN_ARBITER_URLS` | Addresses of the Arbiters, for the Broker | |
| `FUSHINBAN_ARBITER_URL` | The same with a single Arbiter | |
| `FUSHINBAN_BROKER_REALM_FILTER` | The Broker only stores its own realm | `false` |
| `FUSHINBAN_MAX_PLUGINS` | [External plugins run at the same time](https://cepalle.github.io/fushinban/docs/scaling/#checks-run-at-the-same-time). Its former name, `FUSHINBAN_POLLER_WORKERS`, still works | From the processors and the memory |
| `FUSHINBAN_MAX_ALERTS` | Alerts sent at the same time. Its former name, `FUSHINBAN_REACTIONNER_WORKERS`, still works | `16` |
| `FUSHINBAN_TAGS` | `poller_tag` or `reactionner_tag` served by the daemon | |
| `FUSHINBAN_POLLER_TAGS`, `FUSHINBAN_REACTIONNER_TAGS` | The same, for `all-in-one` | |
| `FUSHINBAN_RPC_BASE_PORT` | First internal port of `all-in-one` | `17770` |
| `FUSHINBAN_BROKER_MODULES`, `FUSHINBAN_BROKER_MODULE_CONFIGS` | [Files for other tools](https://cepalle.github.io/fushinban/docs/integrations/#files-for-other-tools) | |
| `FUSHINBAN_BROKER_JSON_FILE_PATH` | File of the `json-file` module | |

### Failover

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_SPARE` | This Arbiter is the spare | `false` |
| `FUSHINBAN_HEARTBEAT_INTERVAL` | Time between two heartbeats | `3s` |
| `FUSHINBAN_MAX_MISSED` | Missed heartbeats before a failover | `3` |
| `FUSHINBAN_LEASE_TTL`, `FUSHINBAN_INGEST_LEASE_TTL`, `FUSHINBAN_HEARTBEAT_LEASE_TTL` | Duration of the leases | By role |
| `FUSHINBAN_FAILOVER_DRAIN_DELAY`, `FUSHINBAN_DRAIN_TIMEOUT` | Time given to finish the work in progress | By role |
| `FUSHINBAN_READ_ONLY_CONFIG` | Refuse changes from the Web Console | `false` |
| `FUSHINBAN_SATELLITES_FILE` | Separate file describing the daemons | |
| `FUSHINBAN_EXCLUDE_CANONICAL_FILES` | Files that are not shared between the Arbiters | |

### Access and network

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_TRUSTED_PROXIES` | Addresses of your reverse proxies | |
| `FUSHINBAN_CORS_ORIGINS` | Other sites allowed to call the API | |
| `FUSHINBAN_ALLOW_INSECURE_COOKIES` | Sessions over plain HTTP | `false` |
| `FUSHINBAN_HTPASSWD_FILE`, `FUSHINBAN_HTPASSWD_DEFAULT_ROLE` | Accounts of an Apache file, and their role | `viewer` |
| `FUSHINBAN_METRICS_TOKEN`, `FUSHINBAN_PROTECT_METRICS` | Protect `/metrics` | |
| `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` | Private networks open to discovery and live check tests (`POST /api/v1/admin/checks/test`) | |
| `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS` | Private networks open to the alerts | |
| `FUSHINBAN_ALLOW_PRIVATE_NOTIFIERS` | Open all private networks to the alerts | `false` |
| `FUSHINBAN_ALLOW_LOOPBACK_PROBES` | Let the checks probe the Poller's machine | `false` |
| `FUSHINBAN_RPC_ROLE_TOKENS` | One secret per role | |
| `FUSHINBAN_RPC_ALLOW_LOOPBACK` | Accept daemons of the same machine without a secret, when none is set | `true` |
| `FUSHINBAN_ALLOW_INSECURE_RPC` | Accept other machines without a secret | `false` |
| `FUSHINBAN_MAX_SSE_PER_USER`, `FUSHINBAN_MAX_SSE_GLOBAL` | Open Web Console pages | |
| `FUSHINBAN_MAX_CONCURRENT_SCANS` | Discoveries at the same time | |

### Certificates

| Variable | Use |
| --- | --- |
| `FUSHINBAN_API_TLS_CERT`, `FUSHINBAN_API_TLS_KEY` | HTTPS for the API |
| `FUSHINBAN_RPC_TLS_CERT`, `FUSHINBAN_RPC_TLS_KEY`, `FUSHINBAN_RPC_TLS_CA` | Mutual TLS between the daemons |
| `FUSHINBAN_LIVESTATUS_TLS_CERT`, `FUSHINBAN_LIVESTATUS_TLS_KEY`, `FUSHINBAN_LIVESTATUS_TLS_CA` | Livestatus. With the last one, clients need a certificate |
| `FUSHINBAN_NSCA_TLS_CERT`, `FUSHINBAN_NSCA_TLS_KEY`, `FUSHINBAN_NSCA_TLS_CA` | NSCA, in the same way |

### Single sign-on variables

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_OIDC_ISSUER_URL` | Address of the provider | |
| `FUSHINBAN_OIDC_CLIENT_ID`, `FUSHINBAN_OIDC_CLIENT_SECRET` | Account of Fushinban at the provider | |
| `FUSHINBAN_OIDC_REDIRECT_URL` | Return address | |
| `FUSHINBAN_OIDC_ADMIN_GROUPS`, `FUSHINBAN_OIDC_OPERATOR_GROUPS` | Groups given these roles | |
| `FUSHINBAN_OIDC_DEFAULT_ROLE` | Role of the others | |
| `FUSHINBAN_OIDC_DISPLAY_NAME` | Text of the button | |
| `FUSHINBAN_OIDC_SCOPES` | Scopes requested | `openid profile email groups` |
| `FUSHINBAN_OIDC_ALLOWED_CIDRS` | Private networks where the provider may be | |
| `FUSHINBAN_OIDC_ALLOW_FORM_POST` | Accept a return by form | `false` |
| `FUSHINBAN_OIDC_ALLOW_HS256` | Accept tokens signed with the client secret | `false` |
| `FUSHINBAN_OIDC_ALLOW_INSECURE_HTTP` | Accept a provider without HTTPS | `false` |

### Protocols and plugins

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_LIVESTATUS_ADDR`, `FUSHINBAN_LIVESTATUS_SOCKET` | Where Livestatus listens | `127.0.0.1:6557` |
| `FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS` | Networks allowed to use it | |
| `FUSHINBAN_LIVESTATUS_ROLE` | Rights of the clients: `viewer`, `operator` or `admin` | `viewer` |
| `FUSHINBAN_ALLOW_INSECURE_LIVESTATUS` | Listen on the network without any restriction | `false` |
| `FUSHINBAN_NSCA_ADDR` | Where NSCA listens | `127.0.0.1:5667` |
| `FUSHINBAN_NSCA_PASSWORD`, `FUSHINBAN_NSCA_ENCRYPTION` | [Password and method](https://cepalle.github.io/fushinban/docs/integrations/#nsca) | |
| `FUSHINBAN_NSCA_ALLOWED_CIDRS` | Networks allowed to use it | |
| `FUSHINBAN_ALLOW_INSECURE_NSCA` | Listen on the network without TLS | `false` |
| `FUSHINBAN_NSCA_LEGACY_STATIC_XOR_IV` | For very old senders | `false` |
| `FUSHINBAN_SNMP_TRAP_ADDR` | Where [SNMP traps](https://cepalle.github.io/fushinban/docs/integrations/#snmp-traps) are received, on UDP | |
| `FUSHINBAN_SNMP_TRAP_COMMUNITY`, `FUSHINBAN_SNMP_TRAP_USERS_FILE` | Accepted communities, and SNMPv3 users | |
| `FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS` | Networks allowed to send traps | |
| `FUSHINBAN_COMMAND_FILE` | Path of `nagios.cmd` | |
| `FUSHINBAN_CHECK_RESULT_PATH` | Result directory of Nagios 4 | |
| `FUSHINBAN_QUERY_SOCKET` | Query Handler of Nagios 4 | |
| `FUSHINBAN_NAGIOS_FILES` | [Read and write the files that `nagios.cfg` names](https://cepalle.github.io/fushinban/docs/compatibility/#files-of-nagioscfg) | `false` |
| `FUSHINBAN_CGI_CONFIG_FILE` | `cgi.cfg` for the [pages of Nagios](https://cepalle.github.io/fushinban/docs/integrations/#pages-of-nagios) | The one of `--config-dir` |
| `FUSHINBAN_ALLOW_EXTERNAL_PLUGINS`, `FUSHINBAN_PLUGIN_DIR` | [Your own plugins](https://cepalle.github.io/fushinban/docs/checks/#your-own-plugins) | `false` |
| `FUSHINBAN_CREDENTIALS_DIR` | Directory of the cloud key files | |

### Mail

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_SMTP_HOST`, `FUSHINBAN_SMTP_PORT` | Mail server | |
| `FUSHINBAN_SMTP_FROM` | Sender | |
| `FUSHINBAN_SMTP_USER`, `FUSHINBAN_SMTP_PASSWORD` | Account | |
| `FUSHINBAN_SMTP_TLS_MODE` | `opportunistic`, `require` or `implicit` | `opportunistic` |

### Memory without a database

These limits apply only when `FUSHINBAN_DATABASE_URL` is empty. `-1` removes a limit.

| Variable | Default |
| --- | --- |
| `FUSHINBAN_MEMORY_MAX_PERFDATA_POINTS` | `500000` |
| `FUSHINBAN_MEMORY_MAX_HOURLY_BUCKETS` | `250000` |
| `FUSHINBAN_MEMORY_MAX_HISTORY_ROWS`, `FUSHINBAN_MEMORY_MAX_NOTIFICATION_ROWS`, `FUSHINBAN_MEMORY_MAX_AUDIT_ROWS` | `50000` |
| `FUSHINBAN_MEMORY_MAX_OUTBOX_ROWS` | `20000` |
| `FUSHINBAN_MEMORY_MAX_SNAPSHOTS` | `32` |
| `FUSHINBAN_MEMORY_MAX_CONFIG_REVISIONS` | `200` |
| `FUSHINBAN_MEMORY_MAX_DISCOVERY_RUNS` | `50` |
| `FUSHINBAN_MEMORY_AUTO_SCALE` | `true`: these limits are for 1 GiB, and follow the memory available |

### Memory and diagnostics

| Variable | Use | Default |
| --- | --- | --- |
| `FUSHINBAN_LATE_EVENTS_MEMORY` | Memory of a Scheduler for the results [the database has not received](https://cepalle.github.io/fushinban/docs/scaling/#when-the-database-stops), in MiB | A quarter of what it may use |
| `FUSHINBAN_AUTO_MEMLIMIT` | Set the memory limit of Go from that of the container, or from `FUSHINBAN_MEMLIMIT_RATIO` | `true` |
| `FUSHINBAN_MEMLIMIT_RATIO` | Part of the memory of the container, or of the machine, that a daemon [may use](https://cepalle.github.io/fushinban/docs/scaling/#limits-that-follow-the-machine) | `0.85` in a container, `0.25` on a machine |
| `FUSHINBAN_PPROF_ADDR` | Address of the Go profiler | |
| `FUSHINBAN_ALLOW_INSECURE_PPROF` | Let other machines use it | `false` |
