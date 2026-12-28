# Shinken-Go

A clean-room, production-grade rewrite of the **Shinken** distributed monitoring framework in **Go**, **React 19 + TypeScript**, and **PostgreSQL 16**.

Licensed under **GNU AGPL v3.0 or later (`AGPL-3.0-or-later`)** — see [LICENSE](./LICENSE).

---

## Why Rewrite Shinken?

| Legacy Shinken (Python) | Shinken-Go |
| --- | --- |
| Heavy mutable globals, `SafePickle`, dynamic monkey-patching | Strongly typed immutable configs, explicit DI, zero global mutable state |
| GIL-bound Python daemons & fragile Pyro3/4 IPC | Race-free Go concurrency (`go test -race`), token & optional mTLS JSON HTTP RPC, graceful `errgroup` shutdown |
| Untyped dict bags for objects & runtime state | Clean `domain` structs, injected `clock.Clock` for deterministic FSM/scheduling tests |
| Legacy Bottle/HTML WebUI with polling | React 19 + strict TypeScript + Tailwind v4 NOC console with live SSE streaming |
| SQLite / fragile external modules | Embedded advisory-locked PostgreSQL 16 migrations via `pgx/v5`, Scheduler cold-restart retention |

---

## Architecture

Shinken-Go implements Shinken's **6-daemon distributed architecture** — runnable both as separate containers (`--profile cluster`) with automatic HA spare failover + PostgreSQL retention hydration, and in `all-in-one` mode (all 6 real daemons wired over loopback RPC):

```mermaid
flowchart LR
    Arb["Arbiter\n(Config, Dispatch, Failover, Hot Reload)"]
    S1["Scheduler Primary\n(Min-Heap, FSM, Modulations, bp_rule, Impact Graph)"]
    S2["Scheduler Spare\n(Auto-Failover + Retention Hydration)"]
    P["Poller Workers\n(check_http/tcp/dns/tls/self/sim)"]
    R["Reactionner\n(SMTP / Webhook / Log / Event Handlers)"]
    Rv["Receiver\n(Passive Checks & Commands)"]
    B["Broker\n(Brok Stream, Retention RPC, SSE Hub, HTTP API, TCP Livestatus :6557)"]
    PG[("PostgreSQL 16")]
    UI["React 19 NOC UI\n(Nginx + SSE)"]

    Arb -->|Push Config & Failover| S1
    Arb -.->|Standby / Promote| S2
    Arb -->|Peer Directory| P
    Arb -->|Peer Directory| R
    Arb -->|Host Routes| Rv
    Arb -->|Topology| B
    P -->|Lease & Results| S1
    R -->|Lease & Alerts/Handlers| S1
    Rv -->|Passive / Cmd| S1
    S1 -->|Brok Stream| B
    S2 -.->|Hydrate Retention| B
    B --> PG
    UI <-->|REST + Livestatus + SSE| B
```

### Full Feature Set
- **Nagios/Shinken `.cfg` engine** (`internal/config`): `shinken.cfg` (`cfg_file`, `cfg_dir`, `$USERn$`), multi-template inheritance (`register 0`, `use a,b`), additive `+` lists, `null` cancellations, `_CUSTOM_VARS`, wildcard `*` / `!exclude` expansion, cycle detection, and SHA-256 config hashing.
- **All 4 Shinken Modulations**:
  - `checkmodulation` — swap check commands per timeperiod (e.g., maintenance windows).
  - `resultmodulation` — remap check exit codes per timeperiod (e.g., off-hours downgrade).
  - `businessimpactmodulation` — dynamically adjust Business Impact (`0..5`) per timeperiod.
  - `macromodulation` — override custom `_MACRO` thresholds per timeperiod.
- **Event Handlers & Auto-Remediation**: `event_handler` / `event_handler_enabled` triggered on SOFT/HARD state transitions and recoveries, dispatched via `Reactionner` (`builtin://remediate_log`, `builtin://remediate_webhook`, or path-confined external scripts).
- **Business Process Rules (`bp_rule`)** (`internal/bprule`): recursive-descent parser & evaluator supporting `&`, `|`, `!`, `N of: ...`, parentheses, and host/service globs, wired directly into the causal impact graph.
- **Root-Cause / Impact & Business Impact Propagation** (`internal/graph`): automatic `UNREACHABLE` reachability detection, noise-reduced Root Problem vs Impact separation, and `EffectiveBusinessImpact` escalation up to root causes.
- **Scheduler Retention & Automatic HA Failover**: when a Scheduler cold-starts or `scheduler-spare` takes over from a failed primary, it hydrates host/service state, 21-sample flapping history, active downtimes, active acknowledgements, and comments from PostgreSQL via Broker (`POST /rpc/retention`).
- **Real Alert Notifications** (`internal/plugins/notifier.go`): stdlib `net/smtp` (`builtin://notify_smtp`), retrying HTTP webhooks (`builtin://notify_webhook`), structured logs (`builtin://notify_log`), and path-confined external scripts.
- **Network Discovery** (`internal/discovery`): bounded TCP/HTTP banner scanner matching `discoveryrule` definitions and generating valid Nagios/Shinken `.cfg` blocks via CLI (`shinken discover`), API (`POST /api/v1/discovery/scan`), and the Discovery UI page.
- **Dual Livestatus (HTTP + Native TCP `:6557`)** (`internal/livestatus`): shared query engine supporting `hosts`, `services`, `hostgroups`, `servicegroups`, `downtimes`, `comments`, `status`, `daemons`, RPN `And:`/`Or:`, `Stats:`, `json`/`csv`, `ResponseHeader: fixed16`, and `KeepAlive: on`.
- **Production Security Hardening**: JWT/bcrypt RBAC (`admin`/`operator`/`viewer`) with full User CRUD & last-admin protection, per-IP sliding-window login rate limiting (`429` + `Retry-After`), optional TLS/mTLS on inter-daemon RPC (`--rpc-tls-cert`, `--rpc-tls-key`, `--rpc-tls-ca`), and Prometheus `/metrics`.

---

## Quickstart

### Option 1 — Docker Compose (All-in-One, Recommended)

```bash
docker compose up --build
```

- **Web Console:** http://localhost:8085
- **HTTP API / Metrics:** http://localhost:8090 (`GET /healthz`, `GET /readyz`, `GET /metrics`)
- **Native TCP Livestatus:** `localhost:6557`
- **PostgreSQL 16:** `localhost:5433` (`shinken` / `shinken`)
- **Default local dev login:** `admin` / `shinken-admin` (override via `SHINKEN_ADMIN_USER` / `SHINKEN_ADMIN_PASSWORD`)

### Option 2 — Distributed 6-Daemon Cluster Mode (10 Containers + Auto-Failover)

Starts `arbiter`, `scheduler-1`, `scheduler-spare`, `poller-1`, `poller-2`, `reactionner-1`, `receiver-1`, `broker-1`, `postgres`, and `web-cluster`:

```bash
docker compose --profile cluster up --build
```

- **Cluster Web Console:** http://localhost:8086
- **Cluster TCP Livestatus:** `localhost:6558`

### Option 3 — Local Development & CLI

```bash
# Validate configs
go run ./cmd/shinken check-config --config-dir ./configs/demo
go run ./cmd/shinken check-config --config-dir ./configs/cluster

# Run network discovery scan from CLI
go run ./cmd/shinken discover --targets 127.0.0.1 --ports 5433,8085,8090 --config-dir ./configs/demo

# Run backend (uses PostgreSQL if SHINKEN_DATABASE_URL is set, else ephemeral in-memory store)
go run ./cmd/shinken all-in-one --config-dir ./configs/demo --api-addr :8090 --livestatus-addr :6557

# Run frontend dev server (in another terminal)
cd web && npm install && npm run dev
```

---

## Testing

```bash
# Go static checks & race-enabled unit + daemon + cluster tests
gofmt -s -l .
go vet ./...
go test -race -count=1 ./...

# Include real PostgreSQL 16 integration tests
docker compose up -d postgres
SHINKEN_TEST_DATABASE_URL="postgres://shinken:shinken@127.0.0.1:5433/shinken?sslmode=disable" \
  go test -race -count=1 ./internal/store/postgres/... ./internal/daemon/cluster/...

# Frontend typecheck, Vitest suite & production build
cd web && npx tsc --noEmit && npm test -- --run && npm run build
```

---

## Project Layout

```text
cmd/shinken/             Single CLI binary (all-in-one + 6 daemon roles + check-config + discover + migrate)
configs/demo/            Self-contained demo topology (HA storefront, root-cause outage, bp_rules, modulations, discovery rules)
configs/cluster/         Multi-container 6-daemon satellite definitions with spare scheduler & 2 pollers
internal/
  clock/                 Clock interface & thread-safe FakeClock
  domain/                Immutable config structs, runtime status, modulations, discovery, retention, broks
  timeperiod/            Weekday/exception/exclusion evaluator
  macro/                 $MACRO$ resolver (with nested $ARGn$ expansion) & shell-free tokenizer
  perfdata/              Nagios perfdata parser
  bprule/                Recursive-descent bp_rule parser & evaluator
  graph/                 Reachability, Root-Problem/Impact & Business Impact propagation
  fsm/                   Host/Service SOFT/HARD, flapping, downtime, escalation, event handlers & modulations
  config/                .cfg parser, template inheritance, modulations/discovery resolver, validator, dispatch planner
  plugins/               Built-in Go checks (http/tcp/dns/tls/dummy/self/sim) & SMTP/webhook/log/remediation notifiers
  livestatus/            Shared Livestatus query engine (JSON/CSV/fixed16/KeepAlive) & native TCP :6557 server
  discovery/             Bounded TCP/HTTP network scanner, rule matcher & .cfg generator
  rpc/                   Token & optional mTLS/TLS inter-daemon HTTP RPC protocol & client
  daemon/                arbiter, scheduler, poller, reactionner, receiver, broker, cluster (each with dedicated tests)
  store/                 Store interfaces, memory store, PostgreSQL 16 + embedded migrations (0001 + 0002)
  api/                   REST API, JWT/RBAC + User CRUD, login rate limiter, Discovery API, SSE hub, Livestatus, Prometheus metrics
web/                     React 19 + TypeScript + Tailwind v4 NOC Console (Overview, Root Problems, Hosts, Services, Topology & DAG, History, Config Browser & Validator, Livestatus, Discovery, Users & RBAC)
```
