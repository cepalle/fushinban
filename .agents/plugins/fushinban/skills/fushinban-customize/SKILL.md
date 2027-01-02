---
name: fushinban-customize
description: >-
  Extend Fushinban: triggers, monitoring packs, built-in checks and their options, thresholds,
  live check inspection & macro provenance (/api/v1/checks/inspect) and non-mutating built-in
  probe testing (/api/v1/admin/checks/test), external Nagios plugins, cloud and database checks,
  event handlers, e-mail, webhook and script notifications, network discovery rules. Use whenever
  asked to monitor something new, write or debug a check, trigger, pack or remediation, or change
  how alerts are sent.
---

# Extend Fushinban

| Need | Read |
| --- | --- |
| Check something: which built-in check, options, thresholds, credentials, own plugins | [checks.md](./references/checks.md) |
| Triggers, packs, discovery, notifications, event handlers | [extend.md](./references/extend.md) |

## Choose the simplest way

1. A [monitoring pack](./references/extend.md#monitoring-packs) exists: install it, and use its template.
2. A [built-in check](./references/checks.md) exists: write a command with `builtin://`.
3. Only the result must change: write a [trigger](./references/extend.md#triggers).
4. Otherwise, use an [external plugin](./references/checks.md#your-own-plugins). It needs `--allow-external-plugins` and `--plugin-dir` on the Pollers, and costs more processor time.

## Traps

- With `check_http`, `-k` means "ignore the certificate". Use `--header` for a header.
- Private addresses are refused for notifications and discovery until you allow their network.
- A notification script sends once, then exits with `0`. It exits with `75` only when it is certain that nothing left. Any other code reports the alert as unconfirmed.
- Every object of a pack starts with `pack-<name>-`.

## Done when

- `fushinban check-config --config-dir <dir>` reports zero errors: it also checks the triggers and the discovery rules.
- Effective command resolution and macro provenance were verified via `POST /api/v1/checks/inspect` (and, for built-in `builtin://` checks, tested non-mutatingly with `POST /api/v1/admin/checks/test` or run once for real in normal and failed states).
- For a change in the Go code or the embedded packs, `go test ./internal/trigger/... ./internal/packs/... ./internal/plugins/...` passes.
