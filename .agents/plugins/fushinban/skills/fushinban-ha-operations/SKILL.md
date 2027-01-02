---
name: fushinban-ha-operations
description: >-
  Operate a running Fushinban: Web Console workflows, Explorer, Inspector diagnosis, custom
  Dashboards JSON (/api/v1/views), incident triage playbooks, bulk problem commands
  (/api/v1/commands/problems), failover of Arbiters and Schedulers, passive DMZ pollers
  (--passive, --spool-dir), database copy (db-copy) and encryption (db-encrypt), sizing,
  slow or late checks, held or unconfirmed alerts, retention, Livestatus, NSCA, and contact
  downtimes. Use for incidents, dashboards, capacity questions, failover drills and day-to-day
  operation.
---

# Operate Fushinban

| Need | Read |
| --- | --- |
| Web Console pages, Explorer, Inspector Diagnosis, BP Simulator, Gantt & LQL Workbench | [console.md](./references/console.md) |
| Custom dashboards `version: 2` JSON schema, templates, recipes, `/api/v1/views` | [dashboards.md](./references/dashboards.md) |
| 5-minute triage playbook, keyboard shortcuts, alert-fatigue & SLA modeling | [playbooks.md](./references/playbooks.md) |
| Failover, passive DMZ satellites (`--passive`, `--spool-dir`), metrics to watch | [high-availability.md](./references/high-availability.md) |
| 250k-service sizing, query/scoping fast paths, Schedulers, disk space, known limits | [scaling.md](./references/scaling.md) |
| Database choice, retention, backup, `fushinban db-copy` | [storage.md](./references/storage.md) |
| Livestatus, NSCA, external commands, Prometheus, API | [integrations.md](./references/integrations.md) |

## Diagnose

Observe before you change anything:

1. `GET /api/v1/topology`: which daemons are healthy, active or spare, and do they share the same `config_hash`?
2. `/readyz` and `/metrics` on each daemon. They answer on its own port, even without the database.
3. For a host or service outage, query `GET /api/v1/diagnosis` or `GET /api/v1/problems/groups?group_by=symptom` before running manual commands; use `POST /api/v1/commands/problems` for bulk acknowledgement or downtime (up to 5,000 targets per call).
4. The logs of the daemon in question.

| Symptom | Likely cause | Look at |
| --- | --- | --- |
| The Web Console shows old data | Results wait for the database | `fushinban_ingest_lag_seconds` |
| No alert leaves | The database is down, and separate roles hold them. They leave when it is back | `fushinban_alerts_held` |
| An alert is *unconfirmed* | The process stopped while sending. It is not sent again on purpose | `fushinban_alerts_unconfirmed_total` |
| Checks are late | Too many external plugins for the Pollers, or slow ones | [Slow checks](./references/scaling.md#slow-checks) |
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
