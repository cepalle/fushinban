# AGENTS.md — Fushinban Coding Agent Rules

Read [CONTRIBUTING.md](./CONTRIBUTING.md) for the full architecture contract and rationale. Every coding agent MUST obey these **10 non-negotiable rules** before modifying Go, TypeScript, OpenAPI, SQL migrations, Helm charts, or documentation.

---

## The 10 Non-Negotiable Rules

1. **Functional Core / Imperative Shell in Go (`*_pure.go`)**
   - Put all non-trivial state transitions, scheduling, HA failover, reconciliation, pagination/merging, filtering, eviction, parsing, and policy decisions in pure `*_pure.go` files or pure domain packages (`internal/sla`, `internal/config`, `internal/fsm`, `internal/graph`, `internal/bprule`, `internal/trigger`).
   - Inside pure files: **zero I/O, zero `sync.Mutex`, zero `time.Now()` (pass `now time.Time`), zero `uuid.New()`/`math/rand`, zero `slog`/metrics, zero HTTP/DB/RPC**.
   - Follow *snapshot under lock → pure off-lock computation → commit under lock / I/O outside lock* and add table-driven `*_pure_test.go` tests (plus `Fuzz*` for wire/text parsers).

2. **Respect Package Layering & Never Duplicate Domain Logic**
   - `internal/domain` has **zero external dependencies** (Go stdlib only).
   - `internal/collectors` keeps pure reconciliation/parsers/wire codecs (`*_pure.go`) free of I/O and never imports `internal/rpc` or database drivers.
   - `internal/api` stays thin—do not bury multi-step workflows in `handlers_*.go`, do not duplicate `internal/sla` math in Broker/API, do not mutate `satState` outside `arbiter/reconcile_pure.go`, and do not use runtime `any(s.store).(store.X)` assertions instead of typed `Server` fields.

3. **Preserve HA, Fencing, Lock Ordering & At-Most-Once Alerting**
   - Use database `NOW()` (never mixed local wall clocks) for leases/coordination.
   - Enforce monotonic `(leader_epoch, scheduler_epoch, term)` fencing and unique per-process `instanceID` lease holders.
   - In `internal/store/docstore`, ALWAYS acquire `lockLease` strictly **before** `lockState`.
   - Keep fatal exit on `allinone:singleton` loss, `maxAlertWait` alert ledger retention, atomic multi-file commits via `CanonicalConfigBatchStore`, and continuous lease renewal during slow config mutations.

4. **Protect 250k-Service Scale**
   - Zero O(N) scans or allocations under `scheduler.Daemon.mu`.
   - Zero synchronous N+1 DB lookups in Broker modules (implement `LongOutputNeeder` only when needed) or API handlers.
   - Stream `BrokInitialSync`, bound `Impacts[]` / `SourceProblems[]`, preserve PostgreSQL HOT updates, and respect `docstore` document boundaries.

5. **Enforce Every Security Boundary**
   - Dial ALL outbound sockets (HTTP, HTTPS, LDAP, SNMP, WinRM, webhooks) via `netguard.SafeDialer`.
   - Read files via `os.OpenRoot` with explicit byte caps.
   - Never invoke a shell (`sh -c` / `cmd /c`): use `exec.CommandContext` + `macro.ResolveArgs` (tokenize-before-expand).
   - Apply `internal/redact` on all viewer endpoints (including `/api/v1/events`), enforce `scope_delegation.go` + admin-only `CHANGE_*` parity, use `cryptobox` AAD + D1 literal escaping (`lit:v1:` / `{"_lit": ...}`), and sanitize URLs strictly via allowlists (never blocklists).

6. **Keep OpenAPI 3.1, 6-DB Parity & Immutable SQL Migrations Intact**
   - Return RFC 7807 errors via `internal/api/problem.go`.
   - Update `api/openapi.yaml` (no bare `type: object` stubs) and regenerate `web/src/api/openapi.generated.ts` (`npm --prefix web run generate:api`); validate with `openapi_contract_test.go` and Zod `z.looseObject` (`requestValidated`).
   - Maintain 6-DB parity via `internal/store/storetest`.
   - **NEVER edit released SQL migrations (`internal/store/postgres/migrations/0001..00NN_*.sql`)**—only append new expand-contract migrations.

7. **Use The Elm Architecture (TEA) & Pure Modules in the Frontend**
   - Model stateful flows (SSE, Auth, Editors, Builders, Wizards, multi-mode Modals) with an immutable `readonly` `Model`, discriminated `Msg`/`Effect` unions, pure `update(model, msg)` with `assertNever`, and a dumb imperative runner (`useReducer` + single effect executor).
   - Inside `*Machine.ts` and pure `.ts` modules: **zero `Date.now()`, zero `Math.random()`, zero DOM/React/fetch/QueryClient**, zero side effects in `setState(prev => ...)`, zero closures in state, and use `epoch` in `Model` instead of `reqIdRef`.
   - Extract algorithms (layout, chart geometry, diffs, command builders, parsers, SSE patching) into pure `.ts` files with `.test.ts` unit tests.

8. **Use Shared Frontend Primitives — Zero Unchecked Casts or XSS Sinks**
   - Zero unchecked `as` casts on JSON, `<select>` values, URL params, or dynamic config—write type guards and use `assertNever`.
   - Register every React Query key in `web/src/api/queryKeys.ts` and wire invalidation/SSE resync (`invalidateAfterCommand`, `invalidateAfterConfigChange`, `sseMachine.ts`, `ssePatch.ts`).
   - Reuse `QueryStateGuard` (no silent empty/false-green error states), `useUrlSyncedFilters`, `DataTable` (each column declared once, cards on narrow screens), `ObjectListPage` (the host and service lists, told apart by an `ObjectListDefinition`), `useVirtualList`, `useDebouncedValue`, `runBounded` (no sequential `for ... await` bulk loops), and `finiteMinMax` (no `Math.min(...arr)` / `Math.max(...arr)` spreads).
   - Show text through `t('…')` / `<Trans>` (`web/src/i18n/`), hold constants in `msg('…')`, and add the French text to `fr.ts` (the compiler and `catalog.test.ts` check it). Pure code whose result is kept (machines, validators, memoized layouts) returns `phrase('…')`, which the component displays with `show()`. Never translate states, plugin output, API errors or saved data.
   - Never persist tokens in `localStorage` (HttpOnly cookies only) and **never use `dangerouslySetInnerHTML`**.

9. **Keep Docs, Skills & Helm Charts in Lockstep**
   - Update BOTH `docs/en/` and `docs/fr/`, then run `node site/scripts/references.mjs` and `node site/scripts/build.mjs`.
   - Do not break `go test ./cmd/fushinban -run TestDocumented` (all backticked `--flags`, `fushinban <cmd>`, `FUSHINBAN_*` vars, `builtin://` checks, and pack counts in `docs/`, `.agents/`, and `README.md` are checked against code!).
   - In `deploy/helm/fushinban`: keep `strategy.type: Recreate` on RWO PVCs and zero-RBAC defaults.

10. **Verify Everything Before Reporting Done**
    - Never claim completion without running the relevant checks below and confirming zero warnings/errors.

---

## Verification Command Matrix

| Area Changed | Required Commands |
| --- | --- |
| Go engine / API / store | `gofmt -l .` · `go vet ./...` · `go test -race ./...` |
| OpenAPI (`api/openapi.yaml`) | `go test ./internal/api -run TestOpenAPI -v` · `npm --prefix web run generate:api` |
| Frontend (`web/`) | `npm --prefix web run lint` · `npm --prefix web run typecheck` · `npm --prefix web test` · `npm --prefix web run build` |
| Docs / CLI / env / packs / `README.md` | `go test ./cmd/fushinban -run TestDocumented -v` · `node site/scripts/references.mjs` · `node site/scripts/build.mjs` |
