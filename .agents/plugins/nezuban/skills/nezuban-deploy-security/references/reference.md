<!-- Copy of docs/en/reference.md. Change that file, then run: node site/scripts/references.mjs -->

# Reference

Commands, API and environment variables. `nezuban <command> --help` always gives the options of the version you have.

## Commands

| Command | Use |
| --- | --- |
| `nezuban all-in-one` | Run everything in one process |
| `nezuban arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker` | Run one role |
| `nezuban check-config` | Check a configuration. `-s` adds a summary of the load. `nezuban -v` does the same |
| `nezuban migrate-config` | [Convert](https://cepalle.github.io/nezuban/docs/migration/) Nagios or Shinken files |
| `nezuban import-legacy-data` | [Import](https://cepalle.github.io/nezuban/docs/migration/#3-import-the-past) states, history and measurements |
| `nezuban packs` | List, show, install or remove [monitoring packs](https://cepalle.github.io/nezuban/docs/extend/#monitoring-packs) |
| `nezuban discover` | [Scan a network](https://cepalle.github.io/nezuban/docs/extend/#discovery) |
| `nezuban migrate` | Create or upgrade the tables of the database |
| `nezuban db-copy` | [Copy data](https://cepalle.github.io/nezuban/docs/storage/#back-up) from one supported database to another |
| `nezuban db-encrypt` | [Encrypt the database](./security.md#encrypt-the-database), or change the key |
| `nezuban objects-cache` | Write an `objects.cache` file |
| `nezuban nagios`, `nezuban nagiostats` | [Take the place](https://cepalle.github.io/nezuban/docs/compatibility/#programs-of-nagios) of the programs of Nagios |
| `nezuban status-dat` | Explain how to write a `status.dat` file |
| `nezuban version` | Show the version |

On Linux and macOS, `SIGHUP` makes `arbiter` and `all-in-one` read the configuration again. On Windows, the binary also runs natively as a Windows Service when started by the Service Control Manager (`sc.exe`).

## API

The API listens on port 8090. It is described in [openapi.yaml](https://cepalle.github.io/nezuban/downloads/raw/openapi.yaml), checked on every change.

```bash
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "nezuban-admin"}' | jq -r .token)
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8090/api/v1/problems
```

| Address | Gives |
| --- | --- |
| `/api/v1/overview`, `/api/v1/problems` | Totals, and open problems by cause |
| `/api/v1/hosts`, `/api/v1/services` | States |
| `/api/v1/perfdata`, `/api/v1/history` | Measurements, and past events |
| `/api/v1/reports/availability` | Availability over a period. Also `/summary` and `/histogram` |
| `/api/v1/commands/...` | Acknowledge, plan a maintenance, force a check |
| `/api/v1/config/...` | [The configuration](https://cepalle.github.io/nezuban/docs/configuration/#change-a-running-system) |
| `/api/v1/topology` | The daemons and their health |
| `/healthz`, `/readyz`, `/metrics` | Health and metrics |

## Variables

Variables that start with `SHINKEN_`, the former name of the project, [still work](https://cepalle.github.io/nezuban/docs/migration/#coming-from-shinken-go).

Except for `NEZUBAN_SMTP_*`, `NEZUBAN_AUTO_MEMLIMIT` and `NEZUBAN_MEMLIMIT_RATIO`, each variable has a command-line option.

### Base

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_CONFIG_DIR` | Configuration directory | `./configs/demo` |
| `NEZUBAN_DATABASE_URL` | Address of the [database](https://cepalle.github.io/nezuban/docs/storage/#choose-the-database). Empty: everything stays in memory | |
| `NEZUBAN_DB_ENCRYPTION_KEY` | Optional 32-byte AES-256-GCM key (hex or base64) encrypting sensitive database fields at rest | |
| `NEZUBAN_DB_PREVIOUS_ENCRYPTION_KEYS` | Comma-separated retired encryption keys kept for decryption during key rotation | |
| `NEZUBAN_DB_ENCRYPT_OUTPUTS` | Optional (`true`/`false`, default `false`): also encrypt check output messages in database (disables substring search on outputs) | `false` |
| `NEZUBAN_STATE_DIR` | Alerts sent during a database outage, for `all-in-one` | `.nezuban` in the configuration directory |
| `NEZUBAN_PACKS_DIR` | Directory of your own packs | |
| `NEZUBAN_API_ADDR` | Address of the API | `:8090` |
| `NEZUBAN_ADMIN_USER`, `NEZUBAN_ADMIN_PASSWORD` | First account | `admin`, `nezuban-admin` |
| `NEZUBAN_JWT_SECRET` | Signs the sessions, 32 characters at least | |
| `NEZUBAN_JWT_PREVIOUS_SECRET` | Old secret, still accepted during a change | |
| `NEZUBAN_RPC_TOKEN` | Secret shared by the daemons | |
| `NEZUBAN_DEV_MODE` | Relaxes the security checks. Never in production | `false` |
| `NEZUBAN_LOG_LEVEL` | `debug`, `info`, `warn` or `error` | `info` |
| `NEZUBAN_LOG_FORMAT` | `text` or `json` | `text` |
| `NEZUBAN_OBJECTS_CACHE` | File written by `nezuban objects-cache` | |

### Database and storage

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_AUTO_MIGRATE` | Upgrade the tables at startup | `true` |
| `NEZUBAN_FROM_DATABASE_URL`, `NEZUBAN_TO_DATABASE_URL` | Source and destination databases for `nezuban db-copy` | |
| `NEZUBAN_DB_MAX_CONNS`, `NEZUBAN_DB_MIN_CONNS` | Connections of each daemon | By role |
| `NEZUBAN_DB_PGBOUNCER_TX_POOL` | For PgBouncer in transaction mode | `false` |
| `NEZUBAN_OUTPUT_MUTUALIZATION` | Compress long outputs together | `true` |
| `NEZUBAN_RETENTION_PERFDATA_DAYS` | Detailed measurements, in days | `7` |
| `NEZUBAN_RETENTION_ROLLUP_DAYS` | Hourly measurements | `90` |
| `NEZUBAN_RETENTION_HISTORY_DAYS` | Changes of state | `90` |
| `NEZUBAN_RETENTION_NOTIFICATION_DAYS` | Alerts sent | As `NEZUBAN_RETENTION_HISTORY_DAYS` |
| `NEZUBAN_RETENTION_COMMENTS_DAYS` | Expired comments | `90` |
| `NEZUBAN_RETENTION_AUDIT_DAYS` | Audit log | `365` |
| `NEZUBAN_RETENTION_OUTPUT_DICT_DAYS` | Unused compression dictionaries | `30` |
| `NEZUBAN_RETENTION_INTERVAL` | Time between two clean-ups | `1h` |

### Roles

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_NAME` | Name of the daemon, as in the configuration | `arbiter-1`, `scheduler-1`... |
| `NEZUBAN_LISTEN` | Address it listens on | [Port of the role](https://cepalle.github.io/nezuban/docs/high-availability/#set-up-a-cluster) |
| `NEZUBAN_ADVERTISE_ADDR`, `NEZUBAN_PORT` | Address and port given to the others | |
| `NEZUBAN_REALM` | Its realm | `All` |
| `NEZUBAN_ARBITER_URLS` | Addresses of the Arbiters, for the Broker | |
| `NEZUBAN_ARBITER_URL` | The same with a single Arbiter | |
| `NEZUBAN_BROKER_REALM_FILTER` | The Broker only stores its own realm | `false` |
| `NEZUBAN_MAX_PLUGINS` | [External plugins run at the same time](https://cepalle.github.io/nezuban/docs/scaling/#checks-run-at-the-same-time). Its former name, `NEZUBAN_POLLER_WORKERS`, still works | From the processors and the memory |
| `NEZUBAN_MAX_ALERTS` | Alerts sent at the same time. Its former name, `NEZUBAN_REACTIONNER_WORKERS`, still works | `16` |
| `NEZUBAN_TAGS` | `poller_tag` or `reactionner_tag` served by the daemon | |
| `NEZUBAN_POLLER_TAGS`, `NEZUBAN_REACTIONNER_TAGS` | The same, for `all-in-one` | |
| `NEZUBAN_RPC_BASE_PORT` | First internal port of `all-in-one` | `17770` |
| `NEZUBAN_BROKER_MODULES`, `NEZUBAN_BROKER_MODULE_CONFIGS` | [Files for other tools](https://cepalle.github.io/nezuban/docs/integrations/#files-for-other-tools) | |
| `NEZUBAN_BROKER_JSON_FILE_PATH` | File of the `json-file` module | |

### Failover

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_SPARE` | This Arbiter is the spare | `false` |
| `NEZUBAN_HEARTBEAT_INTERVAL` | Time between two heartbeats | `3s` |
| `NEZUBAN_MAX_MISSED` | Missed heartbeats before a failover | `3` |
| `NEZUBAN_LEASE_TTL`, `NEZUBAN_INGEST_LEASE_TTL`, `NEZUBAN_HEARTBEAT_LEASE_TTL` | Duration of the leases | By role |
| `NEZUBAN_FAILOVER_DRAIN_DELAY`, `NEZUBAN_DRAIN_TIMEOUT` | Time given to finish the work in progress | By role |
| `NEZUBAN_READ_ONLY_CONFIG` | Refuse changes from the Web Console | `false` |
| `NEZUBAN_SATELLITES_FILE` | Separate file describing the daemons | |
| `NEZUBAN_EXCLUDE_CANONICAL_FILES` | Files that are not shared between the Arbiters | |

### Access and network

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_TRUSTED_PROXIES` | Addresses of your reverse proxies | |
| `NEZUBAN_CORS_ORIGINS` | Other sites allowed to call the API | |
| `NEZUBAN_ALLOW_INSECURE_COOKIES` | Sessions over plain HTTP | `false` |
| `NEZUBAN_HTPASSWD_FILE`, `NEZUBAN_HTPASSWD_DEFAULT_ROLE` | Accounts of an Apache file, and their role | `viewer` |
| `NEZUBAN_METRICS_TOKEN`, `NEZUBAN_PROTECT_METRICS` | Protect `/metrics` | |
| `NEZUBAN_DISCOVERY_ALLOWED_CIDRS` | Private networks open to the discovery | |
| `NEZUBAN_NOTIFIER_ALLOWED_CIDRS` | Private networks open to the alerts | |
| `NEZUBAN_ALLOW_PRIVATE_NOTIFIERS` | Open all private networks to the alerts | `false` |
| `NEZUBAN_ALLOW_LOOPBACK_PROBES` | Let the checks probe the Poller's machine | `false` |
| `NEZUBAN_RPC_ROLE_TOKENS` | One secret per role | |
| `NEZUBAN_RPC_ALLOW_LOOPBACK` | Accept daemons of the same machine without a secret, when none is set | `true` |
| `NEZUBAN_ALLOW_INSECURE_RPC` | Accept other machines without a secret | `false` |
| `NEZUBAN_MAX_SSE_PER_USER`, `NEZUBAN_MAX_SSE_GLOBAL` | Open Web Console pages | |
| `NEZUBAN_MAX_CONCURRENT_SCANS` | Discoveries at the same time | |

### Certificates

| Variable | Use |
| --- | --- |
| `NEZUBAN_API_TLS_CERT`, `NEZUBAN_API_TLS_KEY` | HTTPS for the API |
| `NEZUBAN_RPC_TLS_CERT`, `NEZUBAN_RPC_TLS_KEY`, `NEZUBAN_RPC_TLS_CA` | Mutual TLS between the daemons |
| `NEZUBAN_LIVESTATUS_TLS_CERT`, `NEZUBAN_LIVESTATUS_TLS_KEY`, `NEZUBAN_LIVESTATUS_TLS_CA` | Livestatus. With the last one, clients need a certificate |
| `NEZUBAN_NSCA_TLS_CERT`, `NEZUBAN_NSCA_TLS_KEY`, `NEZUBAN_NSCA_TLS_CA` | NSCA, in the same way |

### Single sign-on variables

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_OIDC_ISSUER_URL` | Address of the provider | |
| `NEZUBAN_OIDC_CLIENT_ID`, `NEZUBAN_OIDC_CLIENT_SECRET` | Account of Nezuban at the provider | |
| `NEZUBAN_OIDC_REDIRECT_URL` | Return address | |
| `NEZUBAN_OIDC_ADMIN_GROUPS`, `NEZUBAN_OIDC_OPERATOR_GROUPS` | Groups given these roles | |
| `NEZUBAN_OIDC_DEFAULT_ROLE` | Role of the others | |
| `NEZUBAN_OIDC_DISPLAY_NAME` | Text of the button | |
| `NEZUBAN_OIDC_SCOPES` | Scopes requested | `openid profile email groups` |
| `NEZUBAN_OIDC_ALLOWED_CIDRS` | Private networks where the provider may be | |
| `NEZUBAN_OIDC_ALLOW_FORM_POST` | Accept a return by form | `false` |
| `NEZUBAN_OIDC_ALLOW_HS256` | Accept tokens signed with the client secret | `false` |
| `NEZUBAN_OIDC_ALLOW_INSECURE_HTTP` | Accept a provider without HTTPS | `false` |

### Protocols and plugins

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_LIVESTATUS_ADDR`, `NEZUBAN_LIVESTATUS_SOCKET` | Where Livestatus listens | `127.0.0.1:6557` |
| `NEZUBAN_LIVESTATUS_ALLOWED_CIDRS` | Networks allowed to use it | |
| `NEZUBAN_LIVESTATUS_ROLE` | Rights of the clients: `viewer`, `operator` or `admin` | `viewer` |
| `NEZUBAN_ALLOW_INSECURE_LIVESTATUS` | Listen on the network without any restriction | `false` |
| `NEZUBAN_NSCA_ADDR` | Where NSCA listens | `127.0.0.1:5667` |
| `NEZUBAN_NSCA_PASSWORD`, `NEZUBAN_NSCA_ENCRYPTION` | [Password and method](https://cepalle.github.io/nezuban/docs/integrations/#nsca) | |
| `NEZUBAN_NSCA_ALLOWED_CIDRS` | Networks allowed to use it | |
| `NEZUBAN_ALLOW_INSECURE_NSCA` | Listen on the network without TLS | `false` |
| `NEZUBAN_NSCA_LEGACY_STATIC_XOR_IV` | For very old senders | `false` |
| `NEZUBAN_SNMP_TRAP_ADDR` | Where [SNMP traps](https://cepalle.github.io/nezuban/docs/integrations/#snmp-traps) are received, on UDP | |
| `NEZUBAN_SNMP_TRAP_COMMUNITY`, `NEZUBAN_SNMP_TRAP_USERS_FILE` | Accepted communities, and SNMPv3 users | |
| `NEZUBAN_SNMP_TRAP_ALLOWED_CIDRS` | Networks allowed to send traps | |
| `NEZUBAN_COMMAND_FILE` | Path of `nagios.cmd` | |
| `NEZUBAN_CHECK_RESULT_PATH` | Result directory of Nagios 4 | |
| `NEZUBAN_QUERY_SOCKET` | Query Handler of Nagios 4 | |
| `NEZUBAN_NAGIOS_FILES` | [Read and write the files that `nagios.cfg` names](https://cepalle.github.io/nezuban/docs/compatibility/#files-of-nagioscfg) | `false` |
| `NEZUBAN_CGI_CONFIG_FILE` | `cgi.cfg` for the [pages of Nagios](https://cepalle.github.io/nezuban/docs/integrations/#pages-of-nagios) | The one of `--config-dir` |
| `NEZUBAN_ALLOW_EXTERNAL_PLUGINS`, `NEZUBAN_PLUGIN_DIR` | [Your own plugins](https://cepalle.github.io/nezuban/docs/checks/#your-own-plugins) | `false` |
| `NEZUBAN_CREDENTIALS_DIR` | Directory of the cloud key files | |

### Mail

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_SMTP_HOST`, `NEZUBAN_SMTP_PORT` | Mail server | |
| `NEZUBAN_SMTP_FROM` | Sender | |
| `NEZUBAN_SMTP_USER`, `NEZUBAN_SMTP_PASSWORD` | Account | |
| `NEZUBAN_SMTP_TLS_MODE` | `opportunistic`, `require` or `implicit` | `opportunistic` |

### Memory without a database

These limits apply only when `NEZUBAN_DATABASE_URL` is empty. `-1` removes a limit.

| Variable | Default |
| --- | --- |
| `NEZUBAN_MEMORY_MAX_PERFDATA_POINTS` | `500000` |
| `NEZUBAN_MEMORY_MAX_HOURLY_BUCKETS` | `250000` |
| `NEZUBAN_MEMORY_MAX_HISTORY_ROWS`, `NEZUBAN_MEMORY_MAX_NOTIFICATION_ROWS`, `NEZUBAN_MEMORY_MAX_AUDIT_ROWS` | `50000` |
| `NEZUBAN_MEMORY_MAX_OUTBOX_ROWS` | `20000` |
| `NEZUBAN_MEMORY_MAX_SNAPSHOTS` | `32` |
| `NEZUBAN_MEMORY_MAX_CONFIG_REVISIONS` | `200` |
| `NEZUBAN_MEMORY_MAX_DISCOVERY_RUNS` | `50` |
| `NEZUBAN_MEMORY_AUTO_SCALE` | `true`: these limits are for 1 GiB, and follow the memory available |

### Memory and diagnostics

| Variable | Use | Default |
| --- | --- | --- |
| `NEZUBAN_LATE_EVENTS_MEMORY` | Memory of a Scheduler for the results [the database has not received](https://cepalle.github.io/nezuban/docs/scaling/#when-the-database-stops), in MiB | A quarter of what it may use |
| `NEZUBAN_AUTO_MEMLIMIT` | Set the memory limit of Go from that of the container, or from `NEZUBAN_MEMLIMIT_RATIO` | `true` |
| `NEZUBAN_MEMLIMIT_RATIO` | Part of the memory of the container, or of the machine, that a daemon [may use](https://cepalle.github.io/nezuban/docs/scaling/#limits-that-follow-the-machine) | `0.85` in a container, `0.25` on a machine |
| `NEZUBAN_PPROF_ADDR` | Address of the Go profiler | |
| `NEZUBAN_ALLOW_INSECURE_PPROF` | Let other machines use it | `false` |
