# Shinken-Go

A clean-room, production-grade rewrite of the **Shinken** distributed monitoring framework in **Go 1.26**, **React 19 + TypeScript**, and **PostgreSQL 16**.

Licensed under **GNU AGPL v3.0 or later (`AGPL-3.0-or-later`)** — see [LICENSE](./LICENSE).

---

## Why Rewrite Shinken?

| Legacy Shinken (Python) | Shinken-Go |
| --- | --- |
| Heavy mutable globals, `SafePickle`, dynamic monkey-patching | Strongly typed immutable configs, explicit DI, zero global mutable state |
| GIL-bound Python daemons & fragile Pyro3/4 IPC | Race-free Go concurrency (`go test -race`), token + optional mTLS RPC, graceful `errgroup` shutdown |
| Arbitrary `eval()` triggers & untyped dict bags | Safe declarative expression AST (`internal/trigger`), typed `domain` structs, injected `clock.Clock` |
| Single-node Bottle WebUI with polling | React 19 + strict TypeScript + Tailwind v4 NOC Console with Active-Active multi-Broker SSE (`LISTEN/NOTIFY`) |
| SQLite / fragile external modules | Advisory-locked PostgreSQL 16 migrations (`pgx/v5`), hourly perfdata rollups, TTL pruning, Scheduler retention |

---

## Architecture

Shinken-Go implements Shinken's complete **6-daemon distributed HA architecture** — runnable as a 12-container full HA cluster (`--profile cluster`) with **Arbiter Primary↔Spare failover**, **Scheduler Primary↔Spare failover + PostgreSQL retention hydration**, and **Active-Active multi-Broker SSE via PostgreSQL `LISTEN/NOTIFY`**, as well as `all-in-one` mode (all 6 real daemons wired over loopback RPC):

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
- **Full Nagios/Shinken `.cfg` Engine & Legacy Compatibility** (`internal/config`): `shinken.cfg` / `nagios.cfg` (`cfg_file`, `cfg_dir`, `resource_file`, `$USERn$`, `interval_length`), multi-line `\` continuations, multi-template inheritance (`register 0`, `use a,b`), additive `+` lists, `null` cancellations, `_CUSTOM_VARS`, wildcard `*` / `!exclude`, **Shinken 2.x host-template service attachment**, **`duplicate_foreach`** macro expansion, **`check_command bp_rule!...`**, legacy aliases (`criticity`, `normal_check_interval`, `retry_check_interval`), `hostextinfo`/`serviceextinfo`, cycle detection, and SHA-256 config hashing.
- **Automatic Legacy Migration Engine (`shinken migrate-config`, `POST /api/v1/config/migrate` & WebUI Importer)**: converts existing client Shinken 2.x / Nagios 3/4 configs into canonical Shinken-Go `.cfg` files (auto-rewriting `check_http`, `check_tcp`, `check_dns`, `check_ping`/`check_icmp`, `check_snmp`, `check_nrpe`, `check_ssl_cert`, `check_dummy`, and shell mail pipelines to pure-Go `builtin://` equivalents, mapping legacy Python `define module` blocks to native Shinken-Go capabilities, normalizing `interval_length=60` intervals, and validating the converted output).
- **All 4 Shinken Modulations**: `checkmodulation`, `resultmodulation`, `businessimpactmodulation`, and `macromodulation` evaluated dynamically per timeperiod.
- **Safe Declarative Triggers** (`internal/trigger`): AST-based replacement for legacy Python `eval()` triggers (`state == CRITICAL && metric("http_ms") > 150` → `set_exit_code`, `set_output`, `add_metric`, `set_business_impact`) with zero arbitrary code execution.
- **Notification Ways & Contact Downtimes**: multi-channel `notificationway` routing per contact (`min_business_impact`, timeperiods, options) and contact-level maintenance/vacation windows persisted across Scheduler failovers.
- **Event Handlers & Auto-Remediation**: `event_handler` / `event_handler_enabled` dispatched via `Reactionner` (`builtin://remediate_log`, `builtin://remediate_webhook`, or path-confined scripts).
- **Business Process Rules (`bp_rule`) & Root-Cause / Impact Graph** (`internal/bprule`, `internal/graph`): `&`, `|`, `!`, `N of: ...`, globs, `UNREACHABLE` reachability detection, Root Problem vs Impact noise reduction, and `EffectiveBusinessImpact` escalation.
- **Pure-Go Native Monitoring Plugins & Protocols** (`internal/plugins`, `internal/nsca`):
  - Active checks: `check_http`, `check_tcp`, `check_dns`, `check_tls`, `check_icmp`/`check_ping`, `check_snmp` (SNMPv2c UDP/BER), `check_nrpe` (binary NRPE v2 TCP/TLS), `check_dummy`, `check_self`, `check_sim`.
  - Passive & command ingestion: HTTP passive checks, **binary NSCA v3 TCP `:5667`** (XOR + CRC32 + replay window), **26 classic Nagios/Shinken external commands** (`POST /api/v1/commands/raw` & optional `--command-file` watcher).
- **6 Embedded Monitoring Packs** (`internal/packs`, `configs/packs/`): collision-free `linux`, `http`, `postgresql`, `redis`, `kubernetes`, and `snmp-network` packs installable via CLI (`shinken packs install`), API (`POST /api/v1/packs/{name}/install`), or the WebUI Packs Catalog.
- **Live Config File Editor & Revision Rollback**: staged atomic `.cfg` editing validated via `config.LoadDirectory` before touching disk (rejects invalid configs with HTTP 422), hot reload, diff viewer, and 1-click revision rollback stored in PostgreSQL (`config_revisions`).
- **PostgreSQL 16 Rollups, Retention & Multi-Broker `LISTEN/NOTIFY`**: hourly `perfdata_hourly` rollups (automatically queried for `>24h` windows), configurable TTL pruning, and real `LISTEN/NOTIFY shinken_broks` cross-Broker SSE fanout.
- **Dual Livestatus (HTTP + Native TCP `:6557`)** & **Network Discovery** (`internal/livestatus`, `internal/discovery`).
- **Enterprise Auth & Cloud Delivery**:
  - Local JWT/bcrypt RBAC (`admin`/`operator`/`viewer`) + User CRUD + per-IP login rate limiting (`429` + `Retry-After`).
  - Zero-dependency **OIDC / OAuth2 SSO** (Discovery + PKCE S256 + JWKS RS256/ES256 + HS256 + group→role mapping).
  - Optional TLS/mTLS on inter-daemon RPC (`--rpc-tls-*`) and public API HTTPS (`--api-tls-*`).
  - Production **Kubernetes Helm v3 Chart** (`deploy/helm/shinken-go`) and multi-arch **GHCR Docker + Helm Release Workflow** (`.github/workflows/release.yml`).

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
# Validate configs & browse monitoring packs
go run ./cmd/shinken check-config --config-dir ./configs/demo
go run ./cmd/shinken check-config --config-dir ./configs/cluster
go run ./cmd/shinken packs list
go run ./cmd/shinken packs install redis --config-dir ./configs/demo

# Auto-migrate an existing client Shinken 2.x / Nagios 3/4 configuration directory
go run ./cmd/shinken migrate-config --from ./internal/config/testdata/legacy-shinken --to ./migrated-out --convert-plugins=true

# Run network discovery scan from CLI
go run ./cmd/shinken discover --targets 127.0.0.1 --ports 5433,8085,8090 --config-dir ./configs/demo

# Run all-in-one backend
go run ./cmd/shinken all-in-one --config-dir ./configs/demo --api-addr :8090 --livestatus-addr :6557 --nsca-addr :5667
```

---

## Testing & Verification

```bash
# Go static checks, formatting & race-enabled test suite
gofmt -s -l .
go vet ./...
go test -race -count=1 ./...

# Include real PostgreSQL 16 integration, retention & LISTEN/NOTIFY tests
docker compose up -d postgres
SHINKEN_TEST_DATABASE_URL="postgres://shinken:shinken@127.0.0.1:5433/shinken?sslmode=disable" \
  go test -race -count=1 ./internal/store/postgres/... ./internal/daemon/cluster/...

# Frontend typecheck, Vitest unit tests & production build
cd web && npx tsc --noEmit && npm test -- --run && npm run build

# End-to-end Playwright browser tests against live Docker stack
docker compose up -d --build postgres shinken web
cd web && npm run test:e2e
```

---

## Project Layout

```text
cmd/shinken/             Single CLI binary (all-in-one + 6 daemon roles + check-config + discover + packs + migrate)
configs/demo/            Self-contained demo topology (HA storefront, root-cause outage, bp_rules, modulations, triggers, notificationways, extinfo)
configs/cluster/         12-container HA cluster config (arbiter primary+spare, scheduler primary+spare, 2 pollers, 2 brokers, reactionner, receiver)
configs/packs/           6 built-in Monitoring Packs (linux, http, postgresql, redis, kubernetes, snmp-network)
deploy/helm/shinken-go/  Production Kubernetes Helm v3 chart (Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker/Web/Postgres)
internal/
  clock/                 Clock interface & thread-safe FakeClock
  domain/                Immutable config structs, runtime status, triggers, notificationways, extinfo, packs, revisions, retention
  timeperiod/            Weekday/exception/exclusion evaluator
  macro/                 $MACRO$ resolver (with nested $ARGn$ expansion) & shell-free tokenizer
  perfdata/              Nagios perfdata parser
  bprule/                Recursive-descent bp_rule parser & evaluator
  trigger/               Safe declarative trigger expression AST & evaluator
  graph/                 Reachability, Root-Problem/Impact & Business Impact propagation
  fsm/                   Host/Service SOFT/HARD, flapping, downtime, escalation, event handlers & modulations
  config/                .cfg parser, inheritance, modulations/discovery/extinfo/triggers/notificationways, 26 classic extcmds
  packs/                 Embedded monitoring pack registry & collision-free renderer
  plugins/               Pure-Go checks (http/tcp/dns/tls/icmp/snmp/nrpe/dummy/self/sim) & SMTP/webhook/log/remediation notifiers
  nsca/                  Binary NSCA v3 TCP server & client (XOR + CRC32 + replay window)
  livestatus/            Shared Livestatus query engine (JSON/CSV/fixed16/KeepAlive) & native TCP :6557 server
  discovery/             Bounded TCP/HTTP network scanner, rule matcher & .cfg generator
  rpc/                   Token & optional mTLS/TLS inter-daemon HTTP RPC protocol & client
  daemon/                arbiter (HA + config CRUD), scheduler, poller, reactionner, receiver (NSCA + raw cmd), broker (multi-Broker PG LISTEN/NOTIFY), cluster
  store/                 Store interfaces, memory store, PostgreSQL 16 + migrations (0001..0003) + hourly rollups + TTL + EventBus
  api/                   REST API, JWT/RBAC, stdlib OIDC SSO (PKCE/JWKS), Config Editor/Rollback, Packs, Contact Downtimes, Retention, SSE, Livestatus, Metrics
web/                     React 19 + TypeScript + Tailwind v4 NOC Console + Vitest suite + Playwright E2E suite (web/e2e/shinken.spec.ts)
```
