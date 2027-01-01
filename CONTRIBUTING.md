# Contributing to Fushinban

This guide is the authoritative architecture and engineering contract for human contributors and AI coding agents working on Fushinban. For a concise quick-reference checklist targeted at automated agents, see [AGENTS.md](./AGENTS.md).

---

## 1. Core Architecture Overview

### 6-Role Shinken / Nagios Distributed Model

Fushinban is compiled into a single binary (`cmd/fushinban`) that runs either as a loopback `all-in-one` server or as independent, horizontally scalable daemons:

| Role | Package | Responsibility |
| --- | --- | --- |
| **Arbiter** | `internal/daemon/arbiter` | Parses, validates, compiles, and hot-reloads Nagios/Shinken `.cfg` files; leads HA reconciliation and dispatches realm shards to Schedulers, Pollers, Reactionners, Receivers, and Brokers. |
| **Scheduler** | `internal/daemon/scheduler` | Owns the check scheduling queue, HARD/SOFT FSM transitions, causal root-cause/impact propagation, Business Process (BP) rules, downtimes, acknowledgements, and the at-most-once alert outbox. |
| **Poller** | `internal/daemon/poller` | Executes active checks (pure-Go `builtin://` probes and external Nagios plugins) and streams results back to its Scheduler. |
| **Reactionner** | `internal/daemon/reactionner` | Executes notifications and event handlers claimed from Schedulers, enforcing at-most-once delivery handoffs. |
| **Receiver** | `internal/daemon/receiver` | Accepts passive check results over NSCA, NRPE, and HTTP passive endpoints and routes them to the owning Scheduler. |
| **Broker** | `internal/daemon/broker` | Ingests broks from Schedulers, persists state/history/perfdata/rollups, runs pluggable modules (`Livestatus`, `NERD`, Nagios status/log/perfdata files, Graphite, InfluxDB, syslog), evaluates SLA compliance, and serves the REST/SSE API + Web Console (`internal/api`, `web/`). |
| **All-in-One** | `cmd/fushinban` | Runs all six roles in-process over loopback with a fatal singleton lease (`allinone:singleton`) to prevent split-brain deployments. |

### Zero-Bloat Stack Discipline

- **Backend (Go)**: Prefer the Go standard library (`net/http`, `log/slog`, `database/sql`, `os.OpenRoot`, `crypto/*`, `testing`). Do not introduce ORMs, web frameworks, reflection-heavy DI containers, or third-party packages where stdlib suffices.
- **Frontend (React 19 + TypeScript strict)**: Lean stack built on React 19, TypeScript (`strict`, `noUncheckedIndexedAccess`, `verbatimModuleSyntax`), TanStack Query v5, TanStack Virtual, React Router v7, Zod v4, Tailwind CSS, and Lucide icons. Avoid heavyweight state libraries or charting bundles when pure TS + SVG/Canvas modules suffice.

### Strict Package Layering

Dependencies must flow strictly downward toward pure domain packages:

```text
cmd/fushinban
  ├── internal/api          (thin HTTP/SSE/Livestatus/CGI adapter)
  ├── internal/daemon/*     (imperative daemon shells + *_pure.go cores)
  │     ├── internal/rpc    (wire framing, TLS/mTLS, auth)
  │     ├── internal/store  (6-backend storage interfaces & adapters)
  │     └── internal/collectors (inventory/asset collectors)
  └── Pure Core Packages    (internal/sla, internal/config, internal/fsm,
                             internal/graph, internal/bprule, internal/trigger,
                             internal/perfdata, internal/timeperiod, internal/macro,
                             internal/extcmd, internal/redact, internal/netguard,
                             internal/cryptobox)
        └── internal/domain (ZERO external dependencies — Go stdlib only)
```

Non-negotiable layering rules:

1. **`internal/domain` MUST have zero external dependencies** (Go standard library only). No database drivers, HTTP types, RPC types, or third-party imports.
2. **Keep `internal/collectors` pure cores decoupled from I/O and transport**. Pure reconciliation, parsers, and wire codecs (`reconcile_pure.go`, `parsers_pure.go`, `wire_pure.go`, `analyzer_pure.go`) must perform zero network/file/DB I/O, and production code in `internal/collectors` must not import `internal/rpc` or concrete database drivers.
3. **`internal/api` MUST remain a thin transport adapter**. Authentication, RBAC/scope enforcement, request parsing, RFC 7807 error translation, and response encoding belong in `internal/api`. Domain rules, multi-step orchestration, SLA calculations, and config validation belong in pure domain packages or service helpers—never buried inside HTTP handlers.

---

## 2. Go Pattern — Functional Core / Imperative Shell (`*_pure.go`)

### Mandatory Rule

All non-trivial state transitions, check scheduling, HA failover & satellite reconciliation, cursor pagination/merging, filtering, ring/cache eviction, wire/config parsing, and policy decisions **MUST** live in pure `*_pure.go` files alongside their daemon/package (for example `arbiter/reconcile_pure.go`, `arbiter/config_sync_pure.go`, `scheduler/scheduler_pure.go`, `scheduler/alerts_pure.go`, `scheduler/downtimes_pure.go`, `scheduler/overrides_pure.go`, `broker/eventbus_pure.go`, `broker/ingestor_pure.go`, `receiver/receiver_pure.go`) or in pure domain packages (`internal/sla`, `internal/config`, `internal/fsm`, `internal/graph`, `internal/bprule`, `internal/trigger`).

### Strict Purity Contract for `*_pure.go` and Pure Domain Packages

Inside any `*_pure.go` file or pure domain package:

- **ZERO I/O**: no filesystem, network, database, environment variable, or stdin/stdout access.
- **ZERO concurrency primitives**: no `sync.Mutex`, `sync.RWMutex`, `sync/atomic`, goroutines, or channel coordination.
- **ZERO `time.Now()`**: accept `now time.Time` explicitly as a parameter.
- **ZERO `uuid.New()` / `math/rand` / global randomness**: accept IDs, seeds, or deterministic generators as parameters.
- **ZERO logging (`slog`) or Prometheus metric mutations**: return structured decision/plan/event values and let the imperative shell log and increment counters.
- **ZERO HTTP, SQL/DB, or RPC calls**.

### Mandatory Lock-Free Execution Pattern

Every stateful daemon loop or RPC handler follows a 3-phase cycle:

```text
1. Snapshot under lock  ──►  2. Pure off-lock computation  ──►  3. Commit under lock / I/O outside lock
   (copy minimal inputs         (*_pure.go planner returns          (apply pure delta under lock;
    under mu.Lock())             next state + explicit effects)      run DB/RPC/exec outside mu)
```

Never hold a mutex across network RPCs, database queries, disk writes, or O(N) computations.

### Required Testing Discipline

- Every `*_pure.go` file MUST have a sibling table-driven `*_pure_test.go` covering happy paths, edge cases, tie-breaking, failover races, and boundary limits with deterministic clocks (`time.Date(...)`).
- Every wire, text, macro, Nagios config, perfdata, Livestatus, and external-command parser MUST ship Go native fuzz targets (`Fuzz*` in `*_fuzz_test.go`).

### Explicitly Forbidden Anti-Patterns

- **Mutating satellite state inline outside `reconcile_pure.go`**: All Arbiter satellite health, spare promotion, and realm reassignment transitions must go through `internal/daemon/arbiter/reconcile_pure.go` so HA failover decisions remain deterministic and exhaustively tested.
- **Duplicating SLA rollup or availability math between Broker and API**: Both `internal/daemon/broker/sla_evaluator.go` and `internal/api/handlers_sla.go` MUST delegate windowing, availability, and compliance calculations to the shared `internal/sla` package.
- **Burying 500-line multi-step workflows inside `internal/api/handlers_*.go`**: Extract pure planning/validation/rendering steps into domain packages or pure helper files so handlers stay readable and unit-testable without spinning up full HTTP servers.
- **Runtime capability assertions like `any(s.store).(store.X)` inside handlers**: Wire optional store capabilities once at `api.Server` construction into typed struct fields (or explicit narrow interfaces on `Server`) rather than repeating unchecked type assertions per request.

---

## 3. Go Backend Engineering Invariants

### HA & At-Most-Once Alerting

- **Database clock authority (`NOW()`)**: All lease acquisitions, renewals, expirations, and coordination deadlines MUST compare against the database server's clock (`NOW()` / DB engine timestamp)—never compare local daemon wall clocks across hosts.
- **Monotonic fencing tuples**: Guard config distribution, brok ingestion, and state persistence with monotonic `(leader_epoch, scheduler_epoch, term)` tuples so a paused or partitioned node can never overwrite state written by a newer leader/scheduler.
- **Strict lock ordering in `internal/store/docstore`**: Whenever a transaction touches both a lease and state, ALWAYS acquire `lockLease + key` strictly **before** `lockState` (see `changeWithLock` in `internal/store/docstore/mirror.go`). Inverting lock order causes deadlocks.
- **Unique lease holders**: Every daemon process generates a unique per-process `instanceID` for lease ownership. Never reuse a static hostname or role name as the sole lease holder identifier.
- **Fatal loss of `allinone:singleton`**: If an `all-in-one` process loses its `allinone:singleton` lease, it MUST terminate fatally so two instances cannot execute overlapping checks or duplicate alerts.
- **Alert ledger retention (`maxAlertWait`)**: Keep handed-off alert records in the alert ledger for at least `maxAlertWait` (`internal/daemon/scheduler/alerts_pure.go`) so a failing-over Scheduler never re-dispatches an alert that a Reactionner is still delivering.
- **Atomic multi-file canonical commits**: Multi-file configuration changes (draft applies, pack installs, legacy migrations) MUST commit atomically via `store.CanonicalConfigBatchStore` so readers never observe half-applied config revisions.
- **Continuous lease renewal during slow config mutations**: Long-running config validations, batch writes, or hot reloads MUST renew the active leader lease continuously in the background rather than letting the lease expire mid-mutation.

### 250k-Service Scale Discipline

Fushinban targets **250,000 services in one cluster (5-minute interval)** or **100,000 services (1-minute interval)**:

- **No O(N) scans or allocations under `scheduler.Daemon.mu`**: Use indexed maps/heaps, pre-sized buffers, or snapshot-and-compute off-lock.
- **No synchronous N+1 DB lookups in Broker modules or API handlers**: Batch reads/writes and implement the optional `broker.LongOutputNeeder` interface only on modules that genuinely require materialized `LongOutput` so other modules skip hydration entirely.
- **Stream `BrokInitialSync`**: Transmit initial state synchronization in bounded batches/chunks rather than assembling a monolithic 250k-object payload in RAM.
- **Bound `Impacts[]` and `SourceProblems[]`**: Always cap propagated impact/root-problem slices to prevent quadratic memory and JSON payload blowups during core network outages.
- **Preserve PostgreSQL HOT updates & `docstore` boundaries**: Avoid adding secondary indexes on high-churn volatile columns (e.g., `output`, `last_check`, `execution_time_ms`) that defeat PostgreSQL Heap-Only Tuple (HOT) updates, and keep `internal/store/docstore` unit/mirror keys cleanly partitioned so hot status writes do not bloat infrequently-changed config or audit documents.

### Security Invariants

- **`netguard.SafeDialer` on EVERY outbound socket**: Every outbound TCP/UDP/TLS connection—HTTP, HTTPS, webhooks, LDAP, SNMP, WinRM, OIDC discovery, and network collectors—MUST dial through `internal/netguard` (`SafeDialer`) to block SSRF to loopback, link-local, metadata, or disallowed private CIDRs.
- **Confined filesystem reads (`os.OpenRoot` + byte caps)**: Never read user-influenced paths with raw `os.ReadFile`. Open relative paths through `os.OpenRoot` and wrap reads with explicit `io.LimitReader` byte caps.
- **Zero-shell command execution**: Never invoke `sh -c`, `bash -c`, or `cmd /c`. Execute plugins and notifications directly with `exec.CommandContext` and expand Nagios macros strictly via `macro.ResolveArgs` (**tokenize before expand**) so untrusted macro values can never split arguments or inject flags.
- **Viewer redaction everywhere (`internal/redact`)**: Apply `internal/redact` across **every** viewer-facing endpoint—including `/api/v1/events`, history, Livestatus, config previews, and error details—so passwords, tokens, SNMP communities, and `$USERn$` secrets are never exposed.
- **Delegated config scope & `CHANGE_*` admin parity**: Enforce `internal/api/scope_delegation.go` (`can_manage_config` + contact scope) on every delegated config read/write/draft path, and keep all `CHANGE_*` Nagios external commands strictly admin-only with identical authorization across the REST API, raw command pipe, and Livestatus.
- **Authenticated encryption at rest (`internal/cryptobox`)**: Always encrypt sensitive columns/blobs with `EncryptWithAAD` / `EncryptJSONWithAAD` bound to table/row/field AAD, preserving D1 literal escaping (`lit:v1:` / `{"_lit": ...}`) so user-controlled plaintext starting with `enc:v2:` can never spoof ciphertext or poison decryption.
- **Allowlist URL sanitization**: Validate clickable links (`notes_url`, `action_url`, OIDC redirects) with strict scheme allowlists (`http:`, `https:`, or relative `/` paths)—never fragile blocklists (`!startsWith("javascript:")`).

### API, Storage & Migrations

- **RFC 7807 errors**: Return structured `application/problem+json` responses via `internal/api/problem.go` (`type`, `title`, `status`, `detail`, `code`, `request_id`, and `errors[]` for 422 validation failures).
- **OpenAPI 3.1 contract parity**: Every HTTP route, query parameter, request body, and response DTO MUST be declared in `api/openapi.yaml` and verified by `internal/api/openapi_contract_test.go`. Never introduce bare `type: object` stubs without properties (except explicitly documented open-extension schemas such as compiled custom macros).
- **6-DB parity (`internal/store/storetest`)**: Every storage behavior MUST pass the shared `internal/store/storetest` conformance suite across all supported backends: PostgreSQL, MySQL/MariaDB, MongoDB, Oracle, SQLite, and in-memory.
- **Expand-contract SQL migrations**: Migrations live in `internal/store/postgres/migrations/`. **NEVER modify an already-released `0001..00NN_*.sql` migration file.** Always append a new monotonically numbered migration written in expand-contract style (additive columns/indexes compatible with rolling upgrades).

---

## 4. Frontend Pattern — The Elm Architecture (TEA) (`*Machine.ts` + Pure Modules)

### Mandatory Rule for Stateful Flows

Every non-trivial stateful UI workflow—including real-time SSE streaming (`web/src/api/sseMachine.ts`), authentication/session lifecycles, the Config File Editor, Draft & Portal Builders, Discovery/Migration Wizards, and multi-mode CRUD modals (e.g., `UsersPage.tsx`)—MUST follow **The Elm Architecture (TEA)**:

1. **Immutable `readonly` `Model`**: Represent mutually exclusive UI modes as discriminated unions (`{ readonly tag: 'closed' } | { readonly tag: 'create'; ... } | { readonly tag: 'edit'; ... }`) so impossible states (two modals open at once, stale error leaking from a closed modal) are unrepresentable at compile time.
2. **Discriminated `Msg` and `Effect` unions**: Every user interaction, timer fire, and async completion is a typed `Msg`. Every side effect (HTTP request, timer, toast, cache invalidation) is returned as a plain data `Effect` value (or executed by the thin shell around `useReducer`).
3. **Pure deterministic `update(model, msg)`**: Exhaustive `switch` statements guarded by `assertNever(msg, '...')`.
4. **Dumb imperative effect runner**: A thin React/store shell (`useReducer` + a single effect executor or non-re-entrant dispatch queue) performs I/O and dispatches completion messages back into `update`.

### Strict Purity Contract for `*Machine.ts` and Pure Utility Modules

Inside any `*Machine.ts` state machine or pure module:

- **ZERO `Date.now()` / `new Date()` with implicit current time**: pass `nowMs: number` explicitly (see `web/src/utils/commandBuilder.ts`).
- **ZERO `Math.random()`**: pass `rng: () => number` explicitly (see `web/src/api/sseMachine.ts`).
- **ZERO DOM, React, `fetch`, `QueryClient`, `localStorage`, or `setTimeout` calls**.
- **ZERO side effects inside React `setState(prev => ...)` updaters** (React StrictMode invokes updaters twice).
- **ZERO function closures stored in state/model** (store serializable discriminated intents instead).
- **ZERO ad-hoc `reqIdRef` race-guards** when a monotonic `epoch: number` counter in `Model` solves out-of-order async responses deterministically and testably.

### Pure Extraction Rule for Algorithms

Keep algorithmic, geometric, formatting, and parsing logic out of `.tsx` components. Extract it into standalone `.ts` modules with co-located Vitest `.test.ts` suites:

- Topology & impact graph layout, O(1) grid hit-testing, frustum culling, pan/zoom math: `web/src/components/impactGraphMath.ts`, `web/src/components/impactGraphLayout.ts`
- Chart bounds, SVG path geometry, SLA trend rollups: `web/src/utils/chartGeometry.ts`
- Downtime validation & Nagios external command formatting: `web/src/utils/commandBuilder.ts`
- Formula-safe RFC 4180 CSV builders & bounded concurrency: `web/src/utils/bulkActions.ts`
- SSE stream coalescing & React Query cache patching: `web/src/api/sseMachine.ts`, `web/src/api/ssePatch.ts` (and `web/src/api/sse.ts`)
- Diffs, URL sanitization, and parsers: `web/src/utils/*`

---

## 5. Frontend Engineering Invariants

### Single Contract Pipeline (OpenAPI → Types → Zod)

```text
api/openapi.yaml
  ──(npm --prefix web run generate:api)──► web/src/api/openapi.generated.ts
                                              ├── web/src/api/types.ts    (compile-time DTO aliases)
                                              └── web/src/api/schemas.ts  (Zod z.looseObject runtime schemas)
                                                     └── requestValidated() in client.ts / enterprise.ts
```

- Always regenerate `openapi.generated.ts` after changing `api/openapi.yaml`.
- Validate API responses at runtime with Zod `z.looseObject(...)` via `requestValidated` so forward-compatible additive backend fields never break older clients while structural drift fails loudly.
- **Zero unchecked `as` casts** on parsed JSON, `<select>` event values, URL query parameters, or dynamic config records. Write explicit type-guard predicates (`isUserRole`, `isWeatherGroupBy`, `isHistogramBucketSize`, etc.) instead.

### Centralized Query Keys & Cache Invalidation

Register every React Query key in `web/src/api/queryKeys.ts`. Whenever you add a new query key:

1. Declare it in `web/src/api/queryKeys.ts`.
2. Wire it into `invalidateAfterCommand` and/or `invalidateAfterConfigChange` as appropriate.
3. Register it in `RESYNC_QUERY_KEYS` in `web/src/api/sseMachine.ts` and handle live incremental updates in SSE cache patching (`ssePatch.ts` / `sse.ts`).

### Mandatory Shared Primitives & Security Rules

- **Two-way URL filter sync**: Use `useUrlSyncedFilters` so filterable pages stay bookmarkable, shareable, and responsive to browser back/forward navigation.
- **Single-source responsive tables & object lists**: Use `DataTable` (`web/src/components/DataTable.tsx`) so each column header and mobile card `data-label` is declared once with stable locale-independent column keys, and `ObjectListPage` (`web/src/components/objects/ObjectListPage.tsx`) parameterized by an `ObjectListDefinition` for the shared host and service inventory lists.
- **No false-green or silent-empty errors**: Wrap data views in `QueryStateGuard` so HTTP 500/503/network errors render an explicit error alert with retry—never "0 problems detected" or an empty table.
- **250k-scale UI responsiveness**: Virtualize large tables, lists, and diffs with `useVirtualList`, debounce live search inputs with `useDebouncedValue` (250ms), and use `finiteMinMax` from `web/src/utils/chartGeometry.ts` (never `Math.min(...arr)` / `Math.max(...arr)` spreads that overflow the JS call stack on large series).
- **Bounded bulk operations**: Execute multi-target operator actions with `runBounded` from `web/src/utils/bulkActions.ts` (bounded concurrency + partial-failure summary)—never sequential `for ... await` loops.
- **Exhaustiveness**: Guard every discriminated union and enum `switch` with `assertNever` (`web/src/utils/assertNever.ts`).
- **Internationalization (`web/src/i18n/`)**: Render console UI copy through `t('…')` / `<Trans>` and store static message keys via `msg('…')`, keeping `web/src/i18n/fr.ts` in lockstep (verified at compile time and by `catalog.test.ts`). Pure modules and stored UI state (machines, validators, memoized layouts, notices) return `phrase('…')` values that components translate at display time with `show()`. Never translate monitoring states (`DOWN`, `CRITICAL`), plugin output, API errors, or persisted user data.
- **RBAC parity**: Gate UI controls with `user.role` and `user.can_manage_config` matching backend checks (UI gating is UX only; the backend enforces every permission).
- **Session & XSS hygiene**: Sessions use **HttpOnly cookies** (never persist JWTs or credentials in `localStorage`). **`dangerouslySetInnerHTML` is strictly forbidden.** Sanitize all user-configured external links and redirects through allowlist helpers (`web/src/utils/actionLinks.ts`, `web/src/utils/safeRedirect.ts`).

---

## 6. Docs, Skills, Ops & Pre-PR Verification Checklist

### Bilingual Documentation & AI Skills Lockstep

User documentation lives in both `docs/en/` and `docs/fr/`:

1. Every user-facing feature, CLI flag, environment variable (`FUSHINBAN_*`), built-in check (`builtin://check_*`), monitoring pack, or API endpoint change MUST update **both** `docs/en/` and `docs/fr/` in the same PR.
2. Run `node site/scripts/references.mjs` to synchronize the English documentation pages into the bundled AI skills under `.agents/plugins/fushinban/`.
3. Run `node site/scripts/build.mjs` to verify the documentation website build and cross-language/link consistency checks.
4. Executable documentation tests (`go test ./cmd/fushinban -run TestDocumented -v`) verify that every documented CLI flag, subcommand, `FUSHINBAN_*` variable, built-in check, and monitoring pack count matches the live Go codebase.

### Helm & Kubernetes Operational Rules (`deploy/helm/fushinban`)

- Any Deployment mounting a `ReadWriteOnce` (RWO) PersistentVolumeClaim MUST use `strategy.type: Recreate` so rolling updates do not deadlock on multi-attach volume errors.
- Keep **zero-RBAC defaults**: do not grant Kubernetes API roles/ClusterRoles to Fushinban pods by default.
- Preserve `NetworkPolicy`, `PodDisruptionBudget`, and non-root security context defaults across chart changes.

### Pre-PR Verification Commands

Run the full relevant suite before opening or updating a pull request:

```bash
# 1. Go formatting, static analysis, race detector, OpenAPI contract & executable doc tests
gofmt -l .
go vet ./...
go test -race ./...
go test ./cmd/fushinban -run TestDocumented -v
go test ./internal/api -run TestOpenAPI -v

# 2. Frontend OpenAPI types (if api/openapi.yaml changed), lint, typecheck, tests & production build
npm --prefix web run generate:api
npm --prefix web run lint
npm --prefix web run typecheck
npm --prefix web test
npm --prefix web run build

# 3. Bilingual documentation sync & site checks (if docs or CLI/env/packs changed)
node site/scripts/references.mjs
node site/scripts/build.mjs
```

All checks must pass with zero warnings (`eslint --max-warnings 0`, zero race reports, zero `gofmt` diffs).
