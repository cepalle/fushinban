---
name: fushinban-ha-operations
description: >-
  Operate a running Fushinban: failover of Arbiters and Schedulers, sizing for many services,
  slow or late checks, held or unconfirmed alerts, database outage, retention and pruning,
  metrics to watch, Livestatus, NSCA, external commands, contact downtimes. Use for incidents,
  capacity questions, failover drills and day-to-day operation.
---

# Operate Fushinban

| Need | Read |
| --- | --- |
| Failover, what stops when a part is down, metrics to watch | [high-availability.md](./references/high-availability.md) |
| How many services, checks at the same time, Schedulers, disk space, known limits | [scaling.md](./references/scaling.md) |
| Database, retention, backup | [storage.md](./references/storage.md) |
| Livestatus, NSCA, external commands, Prometheus, API | [integrations.md](./references/integrations.md) |

## Diagnose

Observe before you change anything:

1. `GET /api/v1/topology`: which daemons are healthy, active or spare, and do they share the same `config_hash`?
2. `/readyz` and `/metrics` on each daemon. They answer on its own port, even without the database.
3. The logs of the daemon in question.

| Symptom | Likely cause | Look at |
| --- | --- | --- |
| The Web Console shows old data | Results wait for the database | `fushinban_ingest_lag_seconds` |
| No alert leaves | The database is down, and separate roles hold them. They leave when it is back | `fushinban_alerts_held` |
| An alert is *unconfirmed* | The process stopped while sending. It is not sent again on purpose | `fushinban_alerts_unconfirmed_total` |
| Checks are late | Too many external plugins for the Pollers, or slow ones | [Slow checks](./references/scaling.md#slow-checks) |
| Holes in the charts | Bursts of results | [Known limits](./references/scaling.md#known-limits) |
| No check starts, `request body too large` | Too many services for one Scheduler | [Several Schedulers](./references/scaling.md#several-schedulers) |
| A stopped Scheduler is not replaced | No Arbiter is running, or no spare is in its realm | `GET /api/v1/topology` |

## Never do this

- Start a second Scheduler or `all-in-one` on another database to "bring the alerts back": people would be alerted twice.
- Delete `.fushinban` or `FUSHINBAN_STATE_DIR` during an outage.
- Announce a capacity from the published figures alone. They cover the engine only: measure with the user's own checks.

## Done when

- `/readyz` answers `200` everywhere, and the daemons share one `config_hash`.
- `fushinban_ingest_lag_seconds` is near 0, and `fushinban_alerts_held` is 0.
- The user knows which alerts are unconfirmed, if any.
