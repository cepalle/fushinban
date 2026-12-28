# Shinken-Go

A clean-room, production-grade rewrite of the **Shinken** distributed monitoring framework in **Go**, **React 19 + TypeScript**, and **PostgreSQL 16**.

Licensed under **GNU AGPL v3.0 or later (`AGPL-3.0-or-later`)** — see [LICENSE](./LICENSE).

---

## Why Rewrite Shinken?

| Legacy Shinken (Python) | Shinken-Go |
| --- | --- |
| Heavy mutable globals, `SafePickle`, dynamic monkey-patching | Strongly typed immutable configs, explicit DI, zero global mutable state |
| GIL-bound Python daemons & fragile Pyro3/4 IPC | Race-free Go concurrency (`go test -race`), token-authenticated JSON HTTP RPC, graceful `errgroup` shutdown |
| Untyped dict bags for objects & runtime state | Clean `domain` structs, injected `clock.Clock` for deterministic FSM/scheduling tests |
| Legacy Bottle/HTML WebUI with polling | React 19 + strict TypeScript + Tailwind v4 NOC console with live SSE streaming |
| SQLite / fragile external modules | Embedded advisory-locked PostgreSQL 16 migrations via `pgx/v5` |

---

## Architecture

Shinken-Go preserves Shinken's clean **6-daemon distributed architecture** — runnable both as separate containers (`--profile cluster`) and in `all-in-one` mode (all 6 real daemons wired over loopback RPC):

```mermaid
flowchart LR
    Arb["Arbiter\n(Config, Dispatch, Failover, Hot Reload)"]
    S1["Scheduler Primary\n(Min-Heap, FSM, bp_rule, Impact Graph)"]
    S2["Scheduler Spare\n(Auto-Failover)"]
    P["Poller Workers\n(check_http/tcp/dns/tls/self/sim)"]
    R["Reactionner\n(Log / Webhook Alerts)"]
    Rv["Receiver\n(Passive Checks & Commands)"]
    B["Broker\n(Brok Stream, SSE Hub, HTTP API)"]
    PG[("PostgreSQL 16")]
    UI["React 19 NOC UI\n(Nginx + SSE)"]

    Arb -->|Push Config & Failover| S1
    Arb -.->|Standby / Promote| S2
    Arb -->|Peer Directory| P
    Arb -->|Peer Directory| R
    Arb -->|Host Routes| Rv
    Arb -->|Topology| B
    P -->|Lease & Results| S1
    R -->|Lease & Alerts| S1
    Rv -->|Passive / Cmd| S1
    S1 -->|Brok Stream| B
    B --> PG
    UI <-->|REST + Livestatus + SSE| B
```

### Core Capabilities Preserved & Modernized
- **Nagios/Shinken `.cfg` engine** (`internal/config`): `shinken.cfg` (`cfg_file`, `cfg_dir`, `$USERn$`), multi-template inheritance (`register 0`, `use a,b`), additive `+` lists, `null` cancellations, `_CUSTOM_VARS`, wildcard `*` / `!exclude` expansion, cycle detection, and SHA-256 config hashing.
- **Business Process Rules (`bp_rule`)** (`internal/bprule`): recursive-descent parser & evaluator supporting `&`, `|`, `!`, `N of: ...`, parentheses, and host/service globs, linked directly into the causal impact graph.
- **Root-Cause / Impact & Business Impact Propagation** (`internal/graph`): automatic `UNREACHABLE` reachability detection, noise-reduced Root Problem vs Impact separation, and `EffectiveBusinessImpact` escalation from impacted critical services back up to their root cause.
- **Full Monitoring FSM** (`internal/fsm`): `PENDING`/`SOFT`/`HARD` retry loops, weighted 21-sample flapping detection, downtime & acknowledgement suppression, impact alert suppression, and escalation matching.
- **Timeperiods, Macros & Perfdata** (`internal/timeperiod`, `internal/macro`, `internal/perfdata`): full weekday/date/nth-weekday/exclude evaluation with cycle protection, quote-aware non-shell command tokenization, and Nagios perfdata guidelines parser.
- **REST API, RBAC, SSE, Livestatus & Prometheus**: JWT auth (`admin`/`operator`/`viewer`), audit log, `/api/v1/stream` live events, `/api/v1/livestatus` query console (`Filter:`, `Columns:`, `Stats:`), `/api/v1/config/validate` sandbox, and `/metrics`.

---

## Quickstart

### Option 1 — Docker Compose (All-in-One, Recommended)

```bash
docker compose up --build
```

- **Web Console:** http://localhost:8085
- **HTTP API / Metrics:** http://localhost:8090 (`GET /healthz`, `GET /readyz`, `GET /metrics`)
- **PostgreSQL 16:** `localhost:5433` (`shinken` / `shinken`)
- **Default local dev login:** `admin` / `shinken-admin` (override via `SHINKEN_ADMIN_USER` / `SHINKEN_ADMIN_PASSWORD`)

### Option 2 — Distributed 6-Daemon Cluster Mode

Starts `arbiter`, `scheduler-1`, `scheduler-spare` (automatic failover), `poller-1`, `poller-2`, `reactionner-1`, `receiver-1`, `broker-1`, `postgres`, and `web-cluster`:

```bash
docker compose --profile cluster up --build
```

- **Cluster Web Console:** http://localhost:8086

### Option 3 — Local Development

```bash
# Validate configs
go run ./cmd/shinken check-config --config-dir ./configs/demo
go run ./cmd/shinken check-config --config-dir ./configs/cluster

# Run backend (uses PostgreSQL if SHINKEN_DATABASE_URL is set, else ephemeral in-memory store)
go run ./cmd/shinken all-in-one --config-dir ./configs/demo --api-addr :8090

# Run frontend dev server (in another terminal)
cd web && npm install && npm run dev
```

---

## Testing

```bash
# Go static checks & race-enabled unit + 6-daemon cluster tests
gofmt -s -l .
go vet ./...
go test -race -count=1 ./...

# Include real PostgreSQL 16 integration tests
docker compose up -d postgres
SHINKEN_TEST_DATABASE_URL="postgres://shinken:shinken@127.0.0.1:5433/shinken?sslmode=disable" \
  go test -race -count=1 ./internal/store/postgres/... ./internal/daemon/cluster/...

# Frontend typecheck, unit tests & production build
cd web && npx tsc --noEmit && npm test -- --run && npm run build
```

---

## Project Layout

```text
cmd/shinken/             Single CLI binary (all-in-one + all 6 daemon subcommands + check-config + migrate)
configs/demo/            Self-contained demo topology (HA storefront, root-cause payment outage, bp_rules)
configs/cluster/         Multi-container 6-daemon satellite definitions with spare scheduler & 2 pollers
internal/
  clock/                 Clock interface & thread-safe FakeClock
  domain/                Immutable config structs, runtime status, broks, commands, daemon metadata
  timeperiod/            Weekday/exception/exclusion evaluator
  macro/                 $MACRO$ resolver & shell-free tokenizer
  perfdata/              Nagios perfdata parser
  bprule/                Recursive-descent bp_rule parser & evaluator
  graph/                 Reachability, Root-Problem/Impact & Business Impact propagation
  fsm/                   Host/Service SOFT/HARD, flapping, downtime, escalation FSM
  config/                .cfg parser, template inheritance, resolver, validator, dispatch planner
  plugins/               Built-in Go checks (http/tcp/dns/tls/dummy/self/sim) & notifiers
  rpc/                   Token-authenticated inter-daemon HTTP RPC protocol & client
  daemon/                arbiter, scheduler, poller, reactionner, receiver, broker, cluster
  store/                 Store interfaces, memory implementation, PostgreSQL 16 + embedded migrations
  api/                   REST API, JWT/RBAC, SSE hub, Livestatus engine, Prometheus metrics
web/                     React 19 + TypeScript + Tailwind v4 NOC Console
```
