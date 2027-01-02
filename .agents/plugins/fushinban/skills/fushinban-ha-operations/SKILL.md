---
name: fushinban-ha-operations
description: >-
  Operate a running Fushinban: Web Console workflows, Explorer, Inspector diagnosis & postmortem
  brief export, Host/Service detail workbenches, Live Check & Plugin Diagnostics
  (/api/v1/checks/inspect, /api/v1/admin/checks/test), Notification Routing Simulator
  (/api/v1/notifications/simulate) and live test alerts (/api/v1/admin/notifications/test),
  group/propagating downtimes (/api/v1/downtimes/group) and first-class recurring maintenance
  schedules (/api/v1/recurring-downtimes), targeted satellite config resync
  (/api/v1/topology/daemons/{name}/resync), custom Dashboards JSON (/api/v1/views), incident
  triage playbooks, multi-window SLO burn-rate alerting, rich inventory facets, single-call bulk
  commands (/api/v1/commands/bulk, /api/v1/commands/problems), streaming 50k CSV export, failover
  of Arbiters and Schedulers, passive DMZ pollers (--passive, --spool-dir), database copy
  (db-copy) and encryption (db-encrypt), sizing, p95 latency/execution telemetry, slow or late
  checks, held or unconfirmed alerts, retention, Livestatus, NSCA, and contact downtimes. Use for
  incidents, check/plugin debugging, missing-alert diagnostics, recurring maintenance, dashboards,
  capacity questions, failover drills and day-to-day operation.
---

# Operate Fushinban

| Need | Read |
| --- | --- |
| Web Console pages, Explorer, Inspector Diagnosis & Brief Export, Detail Workbenches, Check & Notification Diagnostics, Group/Recurring Downtimes, Facets/Bulk/CSV, BP Simulator, Gantt & LQL Workbench | [console.md](./references/console.md) |
| Custom dashboards `version: 2` JSON schema, `SLASummaryWidget` burn-rate badges, templates, recipes, `/api/v1/views` | [dashboards.md](./references/dashboards.md) |
| 5-minute triage playbook, keyboard shortcuts, alert-fatigue, SLO burn-rate alerting, check/missing-alert/drift troubleshooting & recurring maintenance | [playbooks.md](./references/playbooks.md) |
| Failover, HA recurring downtime materializer lease, passive DMZ satellites (`--passive`, `--spool-dir`), targeted resync, p95 & slot metrics to watch | [high-availability.md](./references/high-availability.md) |
| 250k-service sizing, query/facet/bulk/CSV fast paths, Schedulers, disk space, known limits | [scaling.md](./references/scaling.md) |
| Database choice, retention, backup, `fushinban db-copy` | [storage.md](./references/storage.md) |
| Livestatus, NSCA, external commands, Prometheus, API | [integrations.md](./references/integrations.md) |

## Diagnose

Observe before you change anything:

1. `GET /api/v1/topology`: which daemons are healthy, active or spare, do they share the same `config_hash`, and are any showing `needs_config_streak`, `last_push_error`, high `exec_p95_ms`/`latency_p95_ms`, `timeouts_1m`, `overdue_checks`, or saturated `max_slots`?
2. `/readyz` and `/metrics` on each daemon. They answer on its own port, even without the database.
3. For a host or service outage, query `GET /api/v1/diagnosis` or `GET /api/v1/problems/groups?group_by=symptom` before running manual commands; use `POST /api/v1/commands/problems` for filtered group actions (up to 5,000 problems), `POST /api/v1/commands/bulk` for up to 500 explicit hosts/services (including toggling alerts/checks), or `POST /api/v1/downtimes/group` for group/realm/propagating maintenance windows (and `/api/v1/recurring-downtimes` for recurring schedules).
4. For failing or unexpected check results, inspect effective command resolution, active modulations, and macro provenance with `POST /api/v1/checks/inspect` (with secret redaction and optional `command_override` for admins/delegated editors), then (as `admin`) run a non-mutating one-shot `builtin://` probe via `POST /api/v1/admin/checks/test` (`<= 15s`, `netguard` SSRF policy governed by `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` for private CIDRs, perfdata threshold evaluation, zero live-state writes).
5. For missing or unexpected alerts, dry-run `POST /api/v1/notifications/simulate` to inspect object suppression gates, escalations, and contact-level blocking reasons, then (as `admin`) verify delivery over a safe built-in channel (`notify_log`, `notify_webhook`, `notify_smtp`) with `POST /api/v1/admin/notifications/test`.
6. The logs of the daemon in question.

| Symptom | Likely cause | Look at |
| --- | --- | --- |
| The Web Console shows old data | Results wait for the database | `fushinban_ingest_lag_seconds` |
| No alert leaves (cluster-wide) | The database is down, and separate roles hold them. They leave when it is back | `fushinban_alerts_held` |
| Check fails, returns `UNKNOWN`, or uses wrong thresholds | Unresolved macro, active `checkmodulation`/`macromodulation`, or bad plugin args | `POST /api/v1/checks/inspect` & `POST /api/v1/admin/checks/test` |
| Expected alert did not fire for a host/service | Suppressed by downtime, ack, flapping, impact, timeperiod, delay, or contact gate | `POST /api/v1/notifications/simulate` & `POST /api/v1/admin/notifications/test` |
| An alert is *unconfirmed* | The process stopped while sending. It is not sent again on purpose | `fushinban_alerts_unconfirmed_total` |
| Satellite shows `DRIFT` or `needs_config_streak` | Arbiter config push failed or is in backoff | `last_push_error` on `GET /api/v1/topology`, then `POST /api/v1/topology/daemons/{name}/resync` |
| Checks are late or queued | Poller slot saturation, slow/timing-out plugins, or Scheduler lag | `fushinban_check_exec_p95_ms`, `fushinban_check_timeouts_1m`, `fushinban_checks_running` vs `fushinban_poller_max_slots`, `fushinban_check_latency_p95_ms`, `fushinban_overdue_checks`, [Slow checks](./references/scaling.md#slow-checks) |
| SLO burning error budget rapidly | Sustained error rate (`fast_burn` >= 14.4x or `slow_burn` >= 6.0x) | `GET /api/v1/reports/sla-compliance` (`burn_rate`) |
| Holes in the charts | Bursts of results | [Known limits](./references/scaling.md#known-limits) |
| No check starts, `request body too large` | Too many services for one Scheduler | [Several Schedulers](./references/scaling.md#several-schedulers) |
| A stopped Scheduler is not replaced | No Arbiter is running, or no spare is in its realm | `GET /api/v1/topology` |
| DMZ Poller spool growing | Outbound WAN link to Arbiter/Scheduler disrupted | `fushinban_spool_pending_results` |

## Maintenance tools

- **Migrate between databases**: stop daemons and run `fushinban db-copy --from <src> --to <dst>`.
- **Encrypt or rotate database keys**: back up first, set `FUSHINBAN_DB_ENCRYPTION_KEY` (and `FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS`), then run `fushinban db-encrypt`.
- **Isolated DMZ networks**: run Pollers/Reactionners with `passive 1`, `--passive`, `--listen none`, `--arbiter-url`, and `--spool-dir`.

## Never do this

- Start a second Scheduler or `all-in-one` on another database to "bring the alerts back": people would be alerted twice.
- Delete `.fushinban` or `FUSHINBAN_STATE_DIR` during an outage.
- Announce a capacity from the published figures alone. They cover the engine only: measure with the user's own checks.

## Done when

- `/readyz` answers `200` everywhere, and the daemons share one `config_hash`.
- `fushinban_ingest_lag_seconds` is near 0, and `fushinban_alerts_held` is 0.
- The user knows which alerts are unconfirmed, if any.
