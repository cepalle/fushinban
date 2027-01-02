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

The API listens on port 8090. It is described in [openapi.yaml](https://cepalle.github.io/fushinban/downloads/raw/openapi.yaml), checked on every change.

```bash
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "fushinban-admin"}' | jq -r .token)
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8090/api/v1/problems
```

| Address | Gives |
| --- | --- |
| `/api/v1/overview`, `/api/v1/problems` | Totals, and open problems by cause. Filter the problems with `q`, `realm`, `hostgroup`, `servicegroup`, `host`, `check`, `state` and `unhandled` |
| `/api/v1/problems/groups` | The same problems, grouped by symptom, check, host, group or realm |
| `/api/v1/explore` | One level of the installation within a selection: realms, groups, checks, hosts or services |
| `/api/v1/diagnosis` | What helps to repair a host or a service: causes, clues, events around the start |
| `/api/v1/hosts`, `/api/v1/services` | States |
| `/api/v1/perfdata`, `/api/v1/history` | Measurements, and past events |
| `/api/v1/reports/availability` | Availability over a period. Also `/summary` and `/histogram` |
| `/api/v1/commands/...` | Acknowledge, plan a maintenance, force a check. `/problems` does it for all the problems that a search finds |
| `/api/v1/config/...` | [The configuration](https://cepalle.github.io/fushinban/docs/configuration/#change-a-running-system) |
| `/api/v1/topology` | The daemons and their health |
| `/healthz`, `/readyz`, `/metrics` | Health and metrics |

## Variables

Variables that start with `SHINKEN_`, the former name of the project, [are no longer read](https://cepalle.github.io/fushinban/docs/migration/#coming-from-shinken-go).

Except for `FUSHINBAN_SMTP_*`, `FUSHINBAN_AUTO_MEMLIMIT` and `FUSHINBAN_MEMLIMIT_RATIO`, each variable has a command-line option.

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
| `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` | Private networks open to the discovery | |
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
