# Shinken-Go

[![CI](https://github.com/cepalle/shinken-go/actions/workflows/ci.yml/badge.svg)](https://github.com/cepalle/shinken-go/actions/workflows/ci.yml)
[![Docs & Skills](https://img.shields.io/badge/Docs_%26_Skills-GitHub_Pages-10b981?logo=githubpages&logoColor=white)](https://cepalle.github.io/shinken-go/)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](./LICENSE)
[![Go 1.26](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![React 19](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)](https://react.dev/)
[![PostgreSQL 16](https://img.shields.io/badge/PostgreSQL-16-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)

A clean-room, production-grade rewrite of the **Shinken** distributed monitoring framework in **Go 1.26**, **React 19 + TypeScript**, and **PostgreSQL 16** — with **drop-in compatibility & automatic migration** for existing **Shinken 2.x** and **Nagios 3/4** client configurations.

Licensed under **GNU AGPL v3.0 or later (`AGPL-3.0-or-later`)** — see [LICENSE](./LICENSE).

---

## Key Advantages of Shinken-Go

Shinken-Go builds on Shinken's proven distributed monitoring design and brings concrete advantages for modern operations:

- **Single Static Binary & Native Go 1.26 Performance** — Compiles to one standalone binary with a low memory footprint, instant startup, native Linux and Windows execution, and race-tested multi-core goroutine concurrency (`go test -race`).
- **Epoch-Fenced 6-Daemon High Availability** — Coordinates Arbiter and Scheduler failover with PostgreSQL-backed leases and monotonic fencing epochs, 2-phase ordered failover draining, `BootID` fast-restart detection, consistent-hash dispatch, a durable `NotificationOutbox`, and graceful ordered shutdown.
- **High-Scale PostgreSQL 16 Storage** — Physically separates hot runtime state from cold object metadata (`host_metadata` / `service_metadata`), range-partitions `perfdata_points` by day, automates hourly rollups and batched TTL pruning, serves true keyset pagination, and runs checksummed, advisory-locked migrations (`0001..0006`).
- **Modern React 19 NOC Console & Multi-Broker HA SSE** — Ships a code-split React 19 + strict TypeScript + Tailwind v4 UI with virtualized tables, a Canvas2D root-cause impact graph, a live config editor with optimistic SHA-256 locking and 1-click rollback, an OpenAPI 3.1 contract, and Active-Active SSE fanout over PostgreSQL `LISTEN/NOTIFY` with instance-prefixed `Last-Event-ID` replay and DB-backed tickets.
- **Defense-in-Depth Security Built In** — Provides `HttpOnly` cookie sessions with CSRF protection, RBAC (`admin`/`operator`/`viewer`) with viewer secret redaction across REST/SSE/Livestatus, zero-dependency OIDC/OAuth2 SSO (PKCE S256 + JWKS), inter-daemon mTLS with per-role RPC ACLs, `netguard` SSRF/IMDS protection, process-group/Job-Object plugin isolation, and `os.OpenRoot` path confinement.
- **Safe Declarative Extensibility & Pure-Go Probes** — Offers AST-compiled declarative triggers (zero arbitrary code execution), a pluggable `BrokerModule` pipeline, built-in pure-Go probes (`http`, `tcp`, `dns`, `tls`, `icmp`, `snmp`, `nrpe`, `dummy`, `self`, `sim`), binary NSCA v3, dual Livestatus, and collision-free Monitoring Packs (`--packs-dir`).
- **Seamless Adoption & Zero-Loss Migration** — Loads existing Shinken 2.x and Nagios 3/4 `.cfg` topologies directly, converts configs automatically via CLI/REST/WebUI (`shinken migrate-config`), and idempotently imports historical state, logs, and perfdata (`shinken import-legacy-data`).

---

## Architecture

Shinken-Go implements Shinken's complete **6-daemon distributed HA architecture** — runnable as a **12-container full HA cluster** (`--profile cluster`) with **Arbiter Primary↔Spare failover**, **Scheduler Primary↔Spare failover + PostgreSQL retention hydration**, and **Active-Active multi-Broker SSE via PostgreSQL `LISTEN/NOTIFY`**, as well as `all-in-one` mode (all 6 real daemons wired over loopback RPC):

```mermaid
flowchart LR
    Arb1["Arbiter Primary\n(Config CRUD, Dispatch, Failover)"]
    Arb2["Arbiter Spare\n(Auto-Promote on Primary Loss)"]
    S1["Scheduler Primary\n(Min-Heap, Triggers, FSM, Modulations, bp_rule, Impact Graph)"]
    S2["Scheduler Spare\n(Auto-Failover + Retention Hydration)"]
    P["Poller Workers\n(http/tcp/dns/tls/icmp/snmp/nrpe/self/sim)"]
    R["Reactionner\n(NotificationWays, SMTP/Webhook/Log, Event Handlers)"]
    Rv["Receiver\n(Passive HTTP, Binary NSCA :5667, Raw nagios.cmd)"]
    B1["Broker-1\n(API, SSE, TCP Livestatus :6557, Retention Rollups)"]
    B2["Broker-2\n(Active-Active Peer via PG LISTEN/NOTIFY)"]
    PG[("PostgreSQL 16\n(States, Rollups, Revisions, LISTEN/NOTIFY)")]
    UI["React 19 NOC Console\n(Nginx + SSE + OIDC SSO)"]

    Arb1 <-->|Heartbeat / Failover| Arb2
    Arb1 -->|Push Config & Peers| S1
    Arb1 -.->|Standby / Promote| S2
    P -->|Lease & Results| S1
    R -->|Lease & Alerts/Handlers| S1
    Rv -->|NSCA / Raw Cmd| S1
    S1 -->|Brok Stream| B1
    S2 -.->|Hydrate Retention| B1
    B1 <--> PG
    B2 <--> PG
    UI <-->|REST + Livestatus + SSE| B1
    UI -.->|Live Cross-Broker SSE| B2
```

### Complete Feature Set
- **Full Nagios/Shinken `.cfg` Engine & Native Legacy Compatibility** (`internal/config`): `shinken.cfg` / `nagios.cfg` (`cfg_file`, `cfg_dir`, `resource_file`, `$USERn$`, `interval_length`), multi-line `\` continuations, multi-template inheritance (`register 0`, `use a,b`), additive `+` lists, `null` cancellations, `_CUSTOM_VARS`, wildcard `*` / `!exclude`, **Shinken 2.x host-template service attachment**, **`duplicate_foreach`** macro expansion, **`check_command bp_rule!...`**, legacy aliases (`criticity`, `normal_check_interval`, `retry_check_interval`), `hostextinfo`/`serviceextinfo`, cycle detection, and SHA-256 config hashing.
- **Automatic Legacy Migration Engine** (`shinken migrate-config`, `POST /api/v1/config/migrate` & WebUI Importer): converts client Shinken 2.x / Nagios 3/4 configs into clean, validated Shinken-Go `.cfg` files with an itemized conversion report.
- **All 4 Shinken Modulations**: `checkmodulation`, `resultmodulation`, `businessimpactmodulation`, and `macromodulation` evaluated dynamically per timeperiod.
- **Safe Declarative Triggers** (`internal/trigger`): AST-compiled declarative expressions (`state == CRITICAL && metric("http_ms") > 150` → `set_exit_code`, `set_output`, `add_metric`, `set_business_impact`) with bounded LRU caching and zero arbitrary code execution.
- **Notification Ways & Contact Downtimes**: multi-channel `notificationway` routing per contact (`min_business_impact`, timeperiods, options) and contact-level maintenance/vacation windows persisted across Scheduler failovers.
- **Event Handlers & Auto-Remediation**: `event_handler` / `event_handler_enabled` dispatched via `Reactionner` (`builtin://remediate_log`, `builtin://remediate_webhook`, or path-confined scripts).
- **Business Process Rules (`bp_rule`) & Root-Cause / Impact Graph** (`internal/bprule`, `internal/graph`): `&`, `|`, `!`, `N of: ...`, globs, `UNREACHABLE` reachability detection, Root Problem vs Impact noise reduction, and `EffectiveBusinessImpact` escalation.
- **Pure-Go Native Monitoring Plugins & Protocols** (`internal/plugins`, `internal/nsca`):
  - Active checks: `check_http`, `check_tcp`, `check_dns`, `check_tls`, `check_icmp`/`check_ping`, `check_snmp` (SNMPv2c UDP/BER), `check_nrpe` (binary NRPE v2 TCP/TLS), `check_dummy`, `check_self`, `check_sim`.
  - Passive & command ingestion: HTTP passive checks, **binary NSCA v3 TCP `:5667`** (XOR + CRC32 + replay window), **26 classic Nagios/Shinken external commands** (`POST /api/v1/commands/raw` & optional `--command-file` watcher).
- **6 Embedded Monitoring Packs** (`internal/packs`, `configs/packs/`): collision-free `linux`, `http`, `postgresql`, `redis`, `kubernetes`, and `snmp-network` packs installable via CLI, REST API, or WebUI.
- **Live Config File Editor & Revision Rollback**: staged atomic `.cfg` editing validated via `config.LoadDirectory` before touching disk (rejects invalid configs with HTTP 422), hot reload, line-diff viewer, and 1-click revision rollback stored in PostgreSQL (`config_revisions`).
- **PostgreSQL 16 Rollups, Retention & Multi-Broker `LISTEN/NOTIFY`**: hourly `perfdata_hourly` rollups (automatically queried for `>24h` windows), configurable TTL pruning, and real `LISTEN/NOTIFY shinken_broks` cross-Broker SSE fanout.
- **Dual Livestatus (HTTP + Native TCP `:6557`)** & **Network Discovery** (`internal/livestatus`, `internal/discovery`).
- **Enterprise Auth & Cloud Delivery**:
  - Local JWT/bcrypt RBAC (`admin`/`operator`/`viewer`) + User CRUD + per-IP login rate limiting (`429` + `Retry-After`).
  - Zero-dependency **OIDC / OAuth2 SSO** (Discovery + PKCE S256 + JWKS RS256/ES256 + HS256 + group→role mapping).
  - Optional TLS/mTLS on inter-daemon RPC (`--rpc-tls-*`) and public API HTTPS (`--api-tls-*`).
  - Production **Kubernetes Helm v3 Chart** (`deploy/helm/shinken-go`) and multi-arch **GHCR Docker + Helm Release Workflow** (`.github/workflows/release.yml`).

---

## Migrating Existing Shinken 2.x & Nagios 3/4 Client Configs

Existing client configurations work in **two ways**:

### 1. Direct Drop-In Loading (Zero Conversion Required)

Point `shinken check-config`, `shinken arbiter`, or `shinken all-in-one` directly at a legacy Shinken 2.x or Nagios 3/4 directory (`shinken.cfg` or `nagios.cfg`):

```bash
shinken check-config --config-dir /path/to/legacy-client-config
shinken all-in-one --config-dir /path/to/legacy-client-config --allow-external-plugins --plugin-dir /usr/lib/nagios/plugins
```

Natively supported legacy idioms:
- Entrypoints `shinken.cfg`, `nagios.cfg`, `resource.cfg`, `shinken-specific.cfg`, `\` multi-line continuations, and `define host\n{` brace-on-next-line syntax.
- `interval_length=60` automatic scaling for `check_interval`, `retry_interval`, `notification_interval`, and `first_notification_delay`.
- **Shinken 2.x host-template service attachment** (`define service { host_name linux-server }` propagates transitively to every host inheriting from `linux-server`).
- **Shinken 2.x `duplicate_foreach`** macro expansion (`$KEY$`, `$VALUE$`, `$VALUE1$`, `$VALUE2$`).
- **Classic `check_command bp_rule!...`** automatically extracted into `bp_rule`.
- Legacy directive aliases (`criticity`, `criticity_modulations`, `normal_check_interval`, `retry_check_interval`, `hostgroups`/`hostgroup_name`, `contactgroups`/`contact_groups`, `service_groups`/`servicegroups`) and multi-word Nagios holiday date exceptions (`january 1`, `monday 1 september`, `2026-12-25`).

### 2. Automatic Conversion (CLI, REST API & WebUI)

Convert a legacy directory into clean, modular, canonical Shinken-Go `.cfg` files with automatic pure-Go plugin rewrites and a structured migration report:

```bash
# Preview conversions & warnings without writing files
shinken migrate-config --from /path/to/legacy-client-config --dry-run

# Convert, write canonical Shinken-Go files, and validate output
shinken migrate-config --from /path/to/legacy-client-config --to /path/to/shinken-go-config --convert-plugins=true

# Zero-loss import of legacy runtime state, acks, downtimes, comments, logs & perfdata into PostgreSQL 16
shinken import-legacy-data \
  --database-url "${SHINKEN_DATABASE_URL}" \
  --retention-file /path/to/retention.dat \
  --log-files /path/to/nagios.log,/path/to/archives \
  --perfdata-files /path/to/perfdata \
  --run-rollups=true
```

You can also upload or paste legacy `.cfg` files directly in the **Web Console → Config & Validator → Legacy Auto-Converter & Importer** (backed by `POST /api/v1/config/migrate`) to preview conversions, download the converted `.cfg`, or **hot-import directly into the running Arbiter** with revision history & 1-click rollback.

| Legacy Shinken 2.x / Nagios Artifact | Automatic Conversion in Shinken-Go |
| --- | --- |
| `check_ping` / `check_icmp` | `builtin://check_icmp` (maps `check_ping -p` → `-n`) |
| `check_http` / `check_http -C <days>` / `check_ssl_cert` | `builtin://check_http` / `builtin://check_tls` |
| `check_tcp`, `check_dns`, `check_snmp`, `check_nrpe`, `check_dummy` | `builtin://check_tcp`, `check_dns`, `check_snmp`, `check_nrpe`, `check_dummy` |
| `printf ... \| /usr/bin/mail ...` | `builtin://notify_smtp` |
| Custom external plugin scripts (e.g. `check_custom_oracle.sh`) | Preserved unchanged with warning (`--allow-external-plugins --plugin-dir`) |
| `define module { module_type livestatus / webui2 / nsca / pickle-retention / named-pipe / graphite / ldap }` | Mapped cleanly in report to built-in Shinken-Go capabilities |
| `interval_length=60` + `normal_check_interval` / `retry_check_interval` | Normalized to explicit Go durations (`5m`, `1m`, `30m`) on `check_interval` / `retry_interval` |
| `criticity` / `check_command bp_rule!...` | Rewritten to canonical `business_impact` and `bp_rule` |

---

## Built-In AI Agent Plugin & Skills

This repository ships a ready-to-use **Antigravity Plugin** at [`.agents/plugins/shinken-go/`](./.agents/plugins/shinken-go/plugin.json) (automatically discovered when opening this repository, or shareable into any client infrastructure repository via `.agents/plugins.json`):

| Skill | Purpose |
| --- | --- |
| `shinken-configure` | Author, structure, validate, hot-reload, and roll back `.cfg` objects (templates, `bp_rule`, 4 modulations, `notificationway`, `extinfo`, realms, timeperiods) |
| `shinken-customize` | Write safe declarative triggers, custom Monitoring Packs, pure-Go or confined external plugins, Reactionner event handlers, and Network Discovery rules |
| `shinken-migrate-legacy` | **Zero-loss migration** from legacy Shinken 2.x / Nagios 3/4: immutable SHA-256 backup of original configs, `shinken migrate-config` parity audit, and `shinken import-legacy-data` (`retention.dat`/`status.dat`, `nagios.log` archives, `perfdata.log` → PostgreSQL 16) with Bash & PowerShell automation scripts |
| `shinken-ha-operations` | Operate 6-daemon HA clusters (Arbiter & Scheduler failover, Multi-Broker `LISTEN/NOTIFY`, NSCA v3 `:5667`, raw Nagios commands, Contact Downtimes, Livestatus, PG rollups/TTL) |
| `shinken-deploy-security` | Deploy on Docker Compose & Kubernetes (Helm v3), harden TLS/mTLS & API HTTPS, configure OIDC/OAuth2 SSO, RBAC, and Prometheus `/metrics` |

Bundled operational invariants live in [`.agents/plugins/shinken-go/rules/AGENTS.md`](./.agents/plugins/shinken-go/rules/AGENTS.md).

---

## Built-In Monitoring Packs

| Pack | Category | Included Checks, Triggers & Discovery |
| --- | --- | --- |
| `linux` | OS | ICMP reachability, SSH TCP probe, NRPE CPU/memory/disk checks, port 22 discovery rule |
| `http` | Web | HTTP/HTTPS latency & status probes, TLS certificate expiry, high-latency trigger, port 80/443 discovery |
| `postgresql` | Database | TCP port 5432 check, connection pool & replication lag checks, port 5432 discovery |
| `redis` | Cache | TCP latency check, memory & client utilization checks, port 6379 discovery |
| `kubernetes` | Cloud | `/healthz`, `/readyz`, `/livez` HTTPS probes, API server TLS cert expiry, port 6443 discovery |
| `snmp-network` | Network | Pure-Go `builtin://check_snmp` (SNMPv2c) uptime/interface/CPU checks, ICMP, port 161 discovery |

```bash
shinken packs list
shinken packs install redis --config-dir ./configs/demo
```

---

## Quickstart

### Option 1 — Docker Compose (All-in-One, Recommended)

```bash
docker compose up --build
```

- **Web Console:** http://localhost:8085
- **HTTP API / Metrics:** http://localhost:8090 (`GET /healthz`, `GET /readyz`, `GET /metrics`)
- **Native TCP Livestatus:** `localhost:6557`
- **Binary NSCA v3 Receiver:** `localhost:5667` (default dev password `shinken-nsca-dev`)
- **PostgreSQL 16:** `localhost:5433` (`shinken` / `shinken`)
- **Default local dev login:** `admin` / `shinken-admin` (override via `SHINKEN_ADMIN_USER` / `SHINKEN_ADMIN_PASSWORD`)

### Option 2 — Distributed 12-Container HA Cluster Mode

Starts `postgres`, `arbiter` + `arbiter-spare`, `scheduler-1` + `scheduler-spare`, `poller-1` + `poller-2`, `reactionner-1`, `receiver-1` (NSCA `:5668`), `broker-1` (`:8091`, Livestatus `:6558`), `broker-2` (`:8092`, PG `LISTEN/NOTIFY` peer), and `web-cluster` (`:8086`):

```bash
docker compose --profile cluster up -d --build postgres arbiter arbiter-spare scheduler-1 scheduler-spare poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
```

### Option 3 — Kubernetes (Helm v3)

```bash
helm lint --strict deploy/helm/shinken-go
helm install shinken deploy/helm/shinken-go --namespace monitoring --create-namespace
```

### Option 4 — Local CLI

```bash
# Validate demo, cluster, or legacy client configs
go run ./cmd/shinken check-config --config-dir ./configs/demo
go run ./cmd/shinken check-config --config-dir ./configs/cluster
go run ./cmd/shinken check-config --config-dir ./internal/config/testdata/legacy-shinken

# Auto-migrate a legacy client configuration
go run ./cmd/shinken migrate-config --from ./internal/config/testdata/legacy-shinken --to ./migrated-out

# Run network discovery scan from CLI
go run ./cmd/shinken discover --targets 127.0.0.1 --ports 5433,8085,8090 --config-dir ./configs/demo

# Run all-in-one backend
go run ./cmd/shinken all-in-one --config-dir ./configs/demo --api-addr :8090 --livestatus-addr :6557 --nsca-addr :5667
```

---

## Key Environment Variables

| Area | Variables |
| --- | --- |
| **Core & DB** | `SHINKEN_DATABASE_URL`, `SHINKEN_CONFIG_DIR`, `SHINKEN_RPC_TOKEN`, `SHINKEN_RPC_ROLE_TOKENS`, `SHINKEN_JWT_SECRET`, `SHINKEN_ADMIN_USER`, `SHINKEN_ADMIN_PASSWORD` |
| **HA & Failover** | `SHINKEN_SPARE`, `SHINKEN_PEER_ARBITER`, `SHINKEN_ARBITER_URLS` (comma-separated primary + spare URLs), `SHINKEN_BROKER_MODULES` |
| **Security & Reverse Proxy** | `SHINKEN_TRUSTED_PROXIES`, `SHINKEN_ALLOW_INSECURE_COOKIES`, `SHINKEN_METRICS_TOKEN`, `SHINKEN_PROTECT_METRICS`, `SHINKEN_DISCOVERY_ALLOWED_CIDRS`, `SHINKEN_ALLOW_LOOPBACK_PROBES` |
| **TLS / mTLS** | `SHINKEN_RPC_TLS_CERT`, `SHINKEN_RPC_TLS_KEY`, `SHINKEN_RPC_TLS_CA`, `SHINKEN_API_TLS_CERT`, `SHINKEN_API_TLS_KEY`, `SHINKEN_NSCA_TLS_CERT`, `SHINKEN_NSCA_TLS_KEY`, `SHINKEN_NSCA_TLS_CA` |
| **OIDC / OAuth2 SSO** | `SHINKEN_OIDC_ISSUER_URL`, `SHINKEN_OIDC_CLIENT_ID`, `SHINKEN_OIDC_CLIENT_SECRET`, `SHINKEN_OIDC_REDIRECT_URL`, `SHINKEN_OIDC_ALLOWED_CIDRS`, `SHINKEN_OIDC_ADMIN_GROUPS`, `SHINKEN_OIDC_OPERATOR_GROUPS`, `SHINKEN_OIDC_DISPLAY_NAME` |
| **NSCA & Commands** | `SHINKEN_NSCA_ADDR`, `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION` (`0`=none, `1`=XOR), `SHINKEN_COMMAND_FILE`, `SHINKEN_LIVESTATUS_ADDR` |
| **Notifications & Plugins** | `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT`, `SHINKEN_SMTP_USER`, `SHINKEN_SMTP_PASSWORD`, `SHINKEN_SMTP_FROM`, `SHINKEN_ALLOW_EXTERNAL_PLUGINS`, `SHINKEN_PLUGIN_DIR` |
| **PG Retention & Rollups** | `SHINKEN_RETENTION_PERFDATA_DAYS` (`7`), `SHINKEN_RETENTION_ROLLUP_DAYS` (`90`), `SHINKEN_RETENTION_HISTORY_DAYS` (`90`), `SHINKEN_RETENTION_AUDIT_DAYS` (`365`) |

---

## Testing & Verification

```bash
# Go formatting, vet & full race-enabled suite
gofmt -s -l .
go vet ./...
go test -race -count=1 ./...

# Include real PostgreSQL 16 integration, retention & LISTEN/NOTIFY tests
docker compose up -d postgres
SHINKEN_TEST_DATABASE_URL="postgres://shinken:shinken@127.0.0.1:5433/shinken?sslmode=disable" \
  go test -race -count=1 ./internal/store/postgres/... ./internal/daemon/cluster/...

# Frontend typecheck, Vitest unit tests & production build
cd web && npx tsc --noEmit && npm test -- --run && npm run build

# End-to-end Playwright browser suite against live Docker stack
docker compose up -d --build postgres shinken web
cd web && npm run test:e2e
```

GitHub Actions CI (`.github/workflows/ci.yml`) runs **6 parallel jobs** on every push/PR:
1. `backend` — `gofmt`, `go vet`, `golangci-lint v2.16.0`, `govulncheck`, `check-config` + `packs list`, `go test -race -count=1 ./...` against PostgreSQL 16, fuzz smoke tests, and benchmark sanity checks.
2. `backend-windows` — Windows native build and test suite.
3. `frontend` — ESLint, `tsc --noEmit`, Vitest suite, and Vite production build.
4. `helm` — `helm lint --strict`, `kubeconform` validation, and manifest/negative-secret rendering of `deploy/helm/shinken-go`.
5. `compose-cluster-smoke` — validates and smoke-checks the multi-daemon `--profile cluster` stack.
6. `e2e-playwright` — builds and boots the full Docker stack (`postgres` + `shinken` + `web`) and executes `web/e2e/shinken.spec.ts` in headless Chromium.

---

## Project Layout

```text
.agents/plugins/shinken-go/ Bundled AI Agent plugin (plugin.json, rules/AGENTS.md, 5 operational & migration skills + helper scripts)
cmd/shinken/             Single CLI binary (all-in-one, 6 daemon roles, check-config, migrate-config, import-legacy-data, discover, packs, migrate)
configs/demo/            Self-contained demo topology (HA storefront, root-cause outage, bp_rules, modulations, triggers, notificationways, extinfo)
configs/cluster/         12-container HA cluster config (arbiter primary+spare, scheduler primary+spare, 2 pollers, 2 brokers, reactionner, receiver)
configs/packs/           6 built-in Monitoring Packs (linux, http, postgresql, redis, kubernetes, snmp-network)
deploy/helm/shinken-go/  Production Kubernetes Helm v3 chart (Arbiter, Scheduler, Poller, Reactionner, Receiver, Broker, Web, PostgreSQL)
internal/
  clock/                 Clock interface & thread-safe FakeClock
  domain/                Immutable config structs, runtime status, triggers, notificationways, extinfo, packs, revisions, retention
  timeperiod/            Weekday, calendar date exception & exclusion evaluator
  macro/                 $MACRO$ resolver (with nested $ARGn$ expansion) & shell-free tokenizer
  perfdata/              Nagios perfdata parser
  bprule/                Recursive-descent bp_rule parser & evaluator
  trigger/               Safe declarative trigger expression AST & evaluator
  graph/                 Reachability, Root-Problem/Impact & Business Impact propagation
  fsm/                   Host/Service SOFT/HARD, flapping, downtime, escalation, event handlers & modulations
  config/                .cfg parser, inheritance, compatibility resolver, validator & compiled dispatch plan (incl. testdata/legacy-shinken)
  extcmd/                Pure parser for 26 classic Nagios/Shinken external commands
  migration/             Automated legacy Shinken 2.x / Nagios 3/4 config converter & idempotent state/log/perfdata importer
  netguard/              SSRF & cloud IMDS protection (SafeDialer, mandatory deny prefixes)
  textenc/               Cross-OS Windows/Linux string encoding normalization (UTF-8 / UTF-16 / CP1252 / Latin-1)
  packs/                 Embedded monitoring pack registry & collision-free renderer
  plugins/               Pure-Go checks (http/tcp/dns/tls/icmp/snmp/nrpe/dummy/self/sim) & SMTP/webhook/log/remediation notifiers
  nsca/                  Binary NSCA v3 TCP server & client (XOR + CRC32 + replay window)
  livestatus/            Shared Livestatus query engine (JSON/CSV/fixed16/KeepAlive) & native TCP :6557 server
  discovery/             Bounded TCP/HTTP network scanner, rule matcher & .cfg generator
  rpc/                   Token, per-role ACL & optional mTLS/TLS inter-daemon HTTP RPC protocol & client
  daemon/                arbiter (HA + config CRUD), scheduler, poller, reactionner, receiver (NSCA + raw cmd), broker (multi-Broker PG LISTEN/NOTIFY + BrokerModule), cluster
  store/                 Store interfaces, memory store, PostgreSQL 16 + migrations (0001..0006, HOT split, partitioned perfdata, keyset) + hourly rollups + TTL + EventBus
  api/                   REST API (OpenAPI 3.1 in api/openapi.yaml), JWT/RBAC, stdlib OIDC SSO (PKCE/JWKS), Config Editor/Rollback, Legacy Migrate API, Packs, Contact Downtimes, Retention, SSE, Livestatus, Metrics
api/                     OpenAPI 3.1 specification (api/openapi.yaml)
site/                    GitHub Pages presentation, searchable docs & downloadable AI skills generator (zero-dep Node builder)
web/                     React 19 + TypeScript + Tailwind v4 NOC Console (incl. Config File Editor, Legacy Auto-Converter, Packs, Operations) + Vitest + Playwright E2E
```
