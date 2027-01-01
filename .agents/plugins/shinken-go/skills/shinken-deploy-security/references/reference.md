<!-- Copy of docs/en/reference.md. Change that file, then run: node site/scripts/references.mjs -->

# Reference

Commands, API and environment variables. `shinken <command> --help` always gives the options of the version you have.

## Commands

| Command | Use |
| --- | --- |
| `shinken all-in-one` | Run everything in one process |
| `shinken arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker` | Run one role |
| `shinken check-config` | Check a configuration. `-s` adds a summary of the load. `shinken -v` does the same |
| `shinken migrate-config` | [Convert](https://cepalle.github.io/shinken-go/docs/migration/) Nagios or Shinken files |
| `shinken import-legacy-data` | [Import](https://cepalle.github.io/shinken-go/docs/migration/#3-import-the-past) states, history and measurements |
| `shinken packs` | List, show, install or remove [monitoring packs](https://cepalle.github.io/shinken-go/docs/extend/#monitoring-packs) |
| `shinken discover` | [Scan a network](https://cepalle.github.io/shinken-go/docs/extend/#discovery) |
| `shinken migrate` | Create or upgrade the tables of the database |
| `shinken db-copy` | [Copy data](https://cepalle.github.io/shinken-go/docs/storage/#back-up) from one supported database to another |
| `shinken db-encrypt` | [Encrypt the database](./security.md#encrypt-the-database), or change the key |
| `shinken objects-cache` | Write an `objects.cache` file |
| `shinken nagios`, `shinken nagiostats` | [Take the place](https://cepalle.github.io/shinken-go/docs/compatibility/#programs-of-nagios) of the programs of Nagios |
| `shinken status-dat` | Explain how to write a `status.dat` file |
| `shinken version` | Show the version |

On Linux and macOS, `SIGHUP` makes `arbiter` and `all-in-one` read the configuration again. On Windows, the binary also runs natively as a Windows Service when started by the Service Control Manager (`sc.exe`).

## API

The API listens on port 8090. It is described in [openapi.yaml](https://cepalle.github.io/shinken-go/downloads/raw/openapi.yaml), checked on every change.

```bash
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "shinken-admin"}' | jq -r .token)
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8090/api/v1/problems
```

| Address | Gives |
| --- | --- |
| `/api/v1/overview`, `/api/v1/problems` | Totals, and open problems by cause |
| `/api/v1/hosts`, `/api/v1/services` | States |
| `/api/v1/perfdata`, `/api/v1/history` | Measurements, and past events |
| `/api/v1/reports/availability` | Availability over a period. Also `/summary` and `/histogram` |
| `/api/v1/commands/...` | Acknowledge, plan a maintenance, force a check |
| `/api/v1/config/...` | [The configuration](https://cepalle.github.io/shinken-go/docs/configuration/#change-a-running-system) |
| `/api/v1/topology` | The daemons and their health |
| `/healthz`, `/readyz`, `/metrics` | Health and metrics |

## Variables

Except for `SHINKEN_SMTP_*`, `SHINKEN_AUTO_MEMLIMIT` and `SHINKEN_MEMLIMIT_RATIO`, each variable has a command-line option.

### Base

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_CONFIG_DIR` | Configuration directory | `./configs/demo` |
| `SHINKEN_DATABASE_URL` | Address of the [database](https://cepalle.github.io/shinken-go/docs/storage/#choose-the-database). Empty: everything stays in memory | |
| `SHINKEN_DB_ENCRYPTION_KEY` | Optional 32-byte AES-256-GCM key (hex or base64) encrypting sensitive database fields at rest | |
| `SHINKEN_DB_PREVIOUS_ENCRYPTION_KEYS` | Comma-separated retired encryption keys kept for decryption during key rotation | |
| `SHINKEN_DB_ENCRYPT_OUTPUTS` | Optional (`true`/`false`, default `false`): also encrypt check output messages in database (disables substring search on outputs) | `false` |
| `SHINKEN_STATE_DIR` | Alerts sent during a database outage, for `all-in-one` | `.shinken` in the configuration directory |
| `SHINKEN_PACKS_DIR` | Directory of your own packs | |
| `SHINKEN_API_ADDR` | Address of the API | `:8090` |
| `SHINKEN_ADMIN_USER`, `SHINKEN_ADMIN_PASSWORD` | First account | `admin`, `shinken-admin` |
| `SHINKEN_JWT_SECRET` | Signs the sessions, 32 characters at least | |
| `SHINKEN_JWT_PREVIOUS_SECRET` | Old secret, still accepted during a change | |
| `SHINKEN_RPC_TOKEN` | Secret shared by the daemons | |
| `SHINKEN_DEV_MODE` | Relaxes the security checks. Never in production | `false` |
| `SHINKEN_LOG_LEVEL` | `debug`, `info`, `warn` or `error` | `info` |
| `SHINKEN_LOG_FORMAT` | `text` or `json` | `text` |
| `SHINKEN_OBJECTS_CACHE` | File written by `shinken objects-cache` | |

### Database and storage

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_AUTO_MIGRATE` | Upgrade the tables at startup | `true` |
| `SHINKEN_FROM_DATABASE_URL`, `SHINKEN_TO_DATABASE_URL` | Source and destination databases for `shinken db-copy` | |
| `SHINKEN_DB_MAX_CONNS`, `SHINKEN_DB_MIN_CONNS` | Connections of each daemon | By role |
| `SHINKEN_DB_PGBOUNCER_TX_POOL` | For PgBouncer in transaction mode | `false` |
| `SHINKEN_OUTPUT_MUTUALIZATION` | Compress long outputs together | `true` |
| `SHINKEN_RETENTION_PERFDATA_DAYS` | Detailed measurements, in days | `7` |
| `SHINKEN_RETENTION_ROLLUP_DAYS` | Hourly measurements | `90` |
| `SHINKEN_RETENTION_HISTORY_DAYS` | Changes of state | `90` |
| `SHINKEN_RETENTION_NOTIFICATION_DAYS` | Alerts sent | As `SHINKEN_RETENTION_HISTORY_DAYS` |
| `SHINKEN_RETENTION_COMMENTS_DAYS` | Expired comments | `90` |
| `SHINKEN_RETENTION_AUDIT_DAYS` | Audit log | `365` |
| `SHINKEN_RETENTION_OUTPUT_DICT_DAYS` | Unused compression dictionaries | `30` |
| `SHINKEN_RETENTION_INTERVAL` | Time between two clean-ups | `1h` |

### Roles

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_NAME` | Name of the daemon, as in the configuration | `arbiter-1`, `scheduler-1`... |
| `SHINKEN_LISTEN` | Address it listens on | [Port of the role](https://cepalle.github.io/shinken-go/docs/high-availability/#set-up-a-cluster) |
| `SHINKEN_ADVERTISE_ADDR`, `SHINKEN_PORT` | Address and port given to the others | |
| `SHINKEN_REALM` | Its realm | `All` |
| `SHINKEN_ARBITER_URLS` | Addresses of the Arbiters, for the Broker | |
| `SHINKEN_ARBITER_URL` | The same with a single Arbiter | |
| `SHINKEN_BROKER_REALM_FILTER` | The Broker only stores its own realm | `false` |
| `SHINKEN_MAX_PLUGINS` | [External plugins run at the same time](https://cepalle.github.io/shinken-go/docs/scaling/#checks-run-at-the-same-time). Its former name, `SHINKEN_POLLER_WORKERS`, still works | From the processors and the memory |
| `SHINKEN_MAX_ALERTS` | Alerts sent at the same time. Its former name, `SHINKEN_REACTIONNER_WORKERS`, still works | `16` |
| `SHINKEN_TAGS` | `poller_tag` or `reactionner_tag` served by the daemon | |
| `SHINKEN_POLLER_TAGS`, `SHINKEN_REACTIONNER_TAGS` | The same, for `all-in-one` | |
| `SHINKEN_RPC_BASE_PORT` | First internal port of `all-in-one` | `17770` |
| `SHINKEN_BROKER_MODULES`, `SHINKEN_BROKER_MODULE_CONFIGS` | [Files for other tools](https://cepalle.github.io/shinken-go/docs/integrations/#files-for-other-tools) | |
| `SHINKEN_BROKER_JSON_FILE_PATH` | File of the `json-file` module | |

### Failover

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_SPARE` | This Arbiter is the spare | `false` |
| `SHINKEN_HEARTBEAT_INTERVAL` | Time between two heartbeats | `3s` |
| `SHINKEN_MAX_MISSED` | Missed heartbeats before a failover | `3` |
| `SHINKEN_LEASE_TTL`, `SHINKEN_INGEST_LEASE_TTL`, `SHINKEN_HEARTBEAT_LEASE_TTL` | Duration of the leases | By role |
| `SHINKEN_FAILOVER_DRAIN_DELAY`, `SHINKEN_DRAIN_TIMEOUT` | Time given to finish the work in progress | By role |
| `SHINKEN_READ_ONLY_CONFIG` | Refuse changes from the Web Console | `false` |
| `SHINKEN_SATELLITES_FILE` | Separate file describing the daemons | |
| `SHINKEN_EXCLUDE_CANONICAL_FILES` | Files that are not shared between the Arbiters | |

### Access and network

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_TRUSTED_PROXIES` | Addresses of your reverse proxies | |
| `SHINKEN_CORS_ORIGINS` | Other sites allowed to call the API | |
| `SHINKEN_ALLOW_INSECURE_COOKIES` | Sessions over plain HTTP | `false` |
| `SHINKEN_HTPASSWD_FILE`, `SHINKEN_HTPASSWD_DEFAULT_ROLE` | Accounts of an Apache file, and their role | `viewer` |
| `SHINKEN_METRICS_TOKEN`, `SHINKEN_PROTECT_METRICS` | Protect `/metrics` | |
| `SHINKEN_DISCOVERY_ALLOWED_CIDRS` | Private networks open to the discovery | |
| `SHINKEN_NOTIFIER_ALLOWED_CIDRS` | Private networks open to the alerts | |
| `SHINKEN_ALLOW_PRIVATE_NOTIFIERS` | Open all private networks to the alerts | `false` |
| `SHINKEN_ALLOW_LOOPBACK_PROBES` | Let the checks probe the Poller's machine | `false` |
| `SHINKEN_RPC_ROLE_TOKENS` | One secret per role | |
| `SHINKEN_RPC_ALLOW_LOOPBACK` | Accept daemons of the same machine without a secret, when none is set | `true` |
| `SHINKEN_ALLOW_INSECURE_RPC` | Accept other machines without a secret | `false` |
| `SHINKEN_MAX_SSE_PER_USER`, `SHINKEN_MAX_SSE_GLOBAL` | Open Web Console pages | |
| `SHINKEN_MAX_CONCURRENT_SCANS` | Discoveries at the same time | |

### Certificates

| Variable | Use |
| --- | --- |
| `SHINKEN_API_TLS_CERT`, `SHINKEN_API_TLS_KEY` | HTTPS for the API |
| `SHINKEN_RPC_TLS_CERT`, `SHINKEN_RPC_TLS_KEY`, `SHINKEN_RPC_TLS_CA` | Mutual TLS between the daemons |
| `SHINKEN_LIVESTATUS_TLS_CERT`, `SHINKEN_LIVESTATUS_TLS_KEY`, `SHINKEN_LIVESTATUS_TLS_CA` | Livestatus. With the last one, clients need a certificate |
| `SHINKEN_NSCA_TLS_CERT`, `SHINKEN_NSCA_TLS_KEY`, `SHINKEN_NSCA_TLS_CA` | NSCA, in the same way |

### Single sign-on variables

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_OIDC_ISSUER_URL` | Address of the provider | |
| `SHINKEN_OIDC_CLIENT_ID`, `SHINKEN_OIDC_CLIENT_SECRET` | Account of Shinken-Go at the provider | |
| `SHINKEN_OIDC_REDIRECT_URL` | Return address | |
| `SHINKEN_OIDC_ADMIN_GROUPS`, `SHINKEN_OIDC_OPERATOR_GROUPS` | Groups given these roles | |
| `SHINKEN_OIDC_DEFAULT_ROLE` | Role of the others | |
| `SHINKEN_OIDC_DISPLAY_NAME` | Text of the button | |
| `SHINKEN_OIDC_SCOPES` | Scopes requested | `openid profile email groups` |
| `SHINKEN_OIDC_ALLOWED_CIDRS` | Private networks where the provider may be | |
| `SHINKEN_OIDC_ALLOW_FORM_POST` | Accept a return by form | `false` |
| `SHINKEN_OIDC_ALLOW_HS256` | Accept tokens signed with the client secret | `false` |
| `SHINKEN_OIDC_ALLOW_INSECURE_HTTP` | Accept a provider without HTTPS | `false` |

### Protocols and plugins

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_LIVESTATUS_ADDR`, `SHINKEN_LIVESTATUS_SOCKET` | Where Livestatus listens | `127.0.0.1:6557` |
| `SHINKEN_LIVESTATUS_ALLOWED_CIDRS` | Networks allowed to use it | |
| `SHINKEN_LIVESTATUS_ROLE` | Rights of the clients: `viewer`, `operator` or `admin` | `viewer` |
| `SHINKEN_ALLOW_INSECURE_LIVESTATUS` | Listen on the network without any restriction | `false` |
| `SHINKEN_NSCA_ADDR` | Where NSCA listens | `127.0.0.1:5667` |
| `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION` | [Password and method](https://cepalle.github.io/shinken-go/docs/integrations/#nsca) | |
| `SHINKEN_NSCA_ALLOWED_CIDRS` | Networks allowed to use it | |
| `SHINKEN_ALLOW_INSECURE_NSCA` | Listen on the network without TLS | `false` |
| `SHINKEN_NSCA_LEGACY_STATIC_XOR_IV` | For very old senders | `false` |
| `SHINKEN_SNMP_TRAP_ADDR` | Where [SNMP traps](https://cepalle.github.io/shinken-go/docs/integrations/#snmp-traps) are received, on UDP | |
| `SHINKEN_SNMP_TRAP_COMMUNITY`, `SHINKEN_SNMP_TRAP_USERS_FILE` | Accepted communities, and SNMPv3 users | |
| `SHINKEN_SNMP_TRAP_ALLOWED_CIDRS` | Networks allowed to send traps | |
| `SHINKEN_COMMAND_FILE` | Path of `nagios.cmd` | |
| `SHINKEN_CHECK_RESULT_PATH` | Result directory of Nagios 4 | |
| `SHINKEN_QUERY_SOCKET` | Query Handler of Nagios 4 | |
| `SHINKEN_NAGIOS_FILES` | [Read and write the files that `nagios.cfg` names](https://cepalle.github.io/shinken-go/docs/compatibility/#files-of-nagioscfg) | `false` |
| `SHINKEN_CGI_CONFIG_FILE` | `cgi.cfg` for the [pages of Nagios](https://cepalle.github.io/shinken-go/docs/integrations/#pages-of-nagios) | The one of `--config-dir` |
| `SHINKEN_ALLOW_EXTERNAL_PLUGINS`, `SHINKEN_PLUGIN_DIR` | [Your own plugins](https://cepalle.github.io/shinken-go/docs/checks/#your-own-plugins) | `false` |
| `SHINKEN_CREDENTIALS_DIR` | Directory of the cloud key files | |

### Mail

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT` | Mail server | |
| `SHINKEN_SMTP_FROM` | Sender | |
| `SHINKEN_SMTP_USER`, `SHINKEN_SMTP_PASSWORD` | Account | |
| `SHINKEN_SMTP_TLS_MODE` | `opportunistic`, `require` or `implicit` | `opportunistic` |

### Memory without a database

These limits apply only when `SHINKEN_DATABASE_URL` is empty. `-1` removes a limit.

| Variable | Default |
| --- | --- |
| `SHINKEN_MEMORY_MAX_PERFDATA_POINTS` | `500000` |
| `SHINKEN_MEMORY_MAX_HOURLY_BUCKETS` | `250000` |
| `SHINKEN_MEMORY_MAX_HISTORY_ROWS`, `SHINKEN_MEMORY_MAX_NOTIFICATION_ROWS`, `SHINKEN_MEMORY_MAX_AUDIT_ROWS` | `50000` |
| `SHINKEN_MEMORY_MAX_OUTBOX_ROWS` | `20000` |
| `SHINKEN_MEMORY_MAX_SNAPSHOTS` | `32` |
| `SHINKEN_MEMORY_MAX_CONFIG_REVISIONS` | `200` |
| `SHINKEN_MEMORY_MAX_DISCOVERY_RUNS` | `50` |
| `SHINKEN_MEMORY_AUTO_SCALE` | `true`: these limits are for 1 GiB, and follow the memory available |

### Memory and diagnostics

| Variable | Use | Default |
| --- | --- | --- |
| `SHINKEN_LATE_EVENTS_MEMORY` | Memory of a Scheduler for the results [the database has not received](https://cepalle.github.io/shinken-go/docs/scaling/#when-the-database-stops), in MiB | A quarter of what it may use |
| `SHINKEN_AUTO_MEMLIMIT` | Set the memory limit of Go from that of the container, or from `SHINKEN_MEMLIMIT_RATIO` | `true` |
| `SHINKEN_MEMLIMIT_RATIO` | Part of the memory of the container, or of the machine, that a daemon [may use](https://cepalle.github.io/shinken-go/docs/scaling/#limits-that-follow-the-machine) | `0.85` in a container, `0.25` on a machine |
| `SHINKEN_PPROF_ADDR` | Address of the Go profiler | |
| `SHINKEN_ALLOW_INSECURE_PPROF` | Let other machines use it | `false` |
