<!-- Copy of docs/en/scaling.md. Change that file, then run: node site/scripts/references.mjs -->

# Scale

Fushinban targets **250,000 services in one cluster, checked every 5 minutes, or 100,000 checked every minute**. Beyond that, add Schedulers.

## Reference figures

| Load | Result | Processor | Memory |
| --- | --- | --- | --- |
| 250,125 services and 25,000 hosts, every 5 minutes | All checked on time, every measurement stored | About 1 core | About 5 GB |
| 100,050 services and 10,000 hosts, every minute | All checked on time, every measurement stored once started | About 1 core | About 3 GB |
| 250,125 services and 25,000 hosts, every minute | All checked on time, every measurement stored | About 3 cores | About 5 GB |

The processor and the memory are the total of all the daemons and PostgreSQL. **PostgreSQL is recommended for high-scale HA clusters (up to 250,000 services).** The [other databases](./storage.md#choose-the-database) (MySQL, MariaDB, Oracle, MongoDB, and SQLite) run on the shared `docstore` mirror, which keeps live state in RAM per Broker and serializes writes through a single writer: they are suited for small-to-medium installations and have not been measured at 250,000-service scale. Try yours with your own load first, or migrate to PostgreSQL with `fushinban db-copy` as you grow.

The very first round is slower, because the database creates every service. With 250,000 services, the Web Console was up to 6 minutes late, then caught up without losing anything.

### What the figures do not say

These figures cover the engine, not your checks. In reality, add:

- **the processor time of your checks**. Encrypted connections, and above all external plugins, cost far more than the engine. A plugin starts a program each time;
- **the waiting time of your checks**, which sets how many [run at the same time](#checks-run-at-the-same-time);
- **your history**, which grows the database over time.

Test with your own configuration before you rely on a figure. `builtin://check_sim` replaces your checks for a first try.

## Size your installation

`fushinban check-config -s` gives the number of checks per minute of your configuration.

### Checks run at the same time

There are no workers to count. A Poller starts each check as soon as it is due, and only limits two things:

| Checks | Limit of a Poller | Why |
| --- | --- | --- |
| [Built-in](https://cepalle.github.io/fushinban/docs/checks/) | 512 per processor, and 1 MiB of memory for each | They cost almost nothing while they wait for an answer |
| External plugins | 16 per processor, and 64 MiB of memory for each, but never less than 16 | Each one starts a program |

With built-in checks, there is nothing to set. A Poller writes its limits in its log when it starts: `checks run at the same time`.

If you have many external plugins, count how many must run at the same time:

> plugins = external plugins per second × duration of a plugin in seconds. Add 20%.

For example, 20,000 plugins of 1 second per minute need 400. If it is more than the limit, add Pollers. If your plugins use much less than 64 MiB, raise the limit instead: `--max-plugins`, `FUSHINBAN_MAX_PLUGINS`, or `poller.maxPlugins` with Helm.

### Several Schedulers

One Scheduler for 100,000 services is a good limit: count about 10 KB of memory per service. When it starts, the Arbiter needs about 8 KB per service of the whole configuration.

Declare more Schedulers in the same realm, and the hosts are shared among them. Hosts linked by `parents`, dependencies or `bp_rule` stay together. `check-config` warns when such a group is too big.

With Helm, set `scheduler.primary.replicas`. Raise the memory limits too: those of the chart suit about 50,000 services per Scheduler.

At startup, a Scheduler spreads the first checks at 2,000 per second, so 250,000 services take about two minutes.

### Disk

| Data | Space |
| --- | --- |
| One detailed measurement | 180 bytes |
| One hourly measurement | 260 bytes |

With the [default durations](./storage.md#how-long-data-is-kept) and one measurement per check, both targets need about 240 GB. A check that returns five measurements takes five times more.

## Limits that follow the machine

The default limits grow with the memory each daemon may use:

1. the value of `GOMEMLIMIT`, when you set it;
2. otherwise 85% of the memory limit of its container, or of its systemd service (`MemoryMax`);
3. otherwise a quarter of the memory of the machine, because the other daemons and the database need some too.

A machine with 512 GB therefore gives 128 GB to each daemon as a basis. Each one writes it in its log when it starts: `default limits follow this machine`. This is a ceiling: a daemon only takes the memory it needs.

**When a daemon has a server of its own**, give it more with a single setting, such as 85% of the machine:

```bash
FUSHINBAN_MEMLIMIT_RATIO=0.85
```

All the limits follow, and there is nothing else to set. On a server shared by several daemons, keep the default.

### When the database stops

The Schedulers keep the results until the database is back, in a quarter of the memory they may use. A check takes about 1.5 KB. For 250,000 services checked every 5 minutes by a single Scheduler:

| Memory of the machine | Outage covered by default | With `FUSHINBAN_MEMLIMIT_RATIO=0.85` |
| --- | --- | --- |
| 32 GB | About 25 minutes | About 1 hour 25 minutes |
| 128 GB | About 1 hour 40 minutes | About 5 hours 40 minutes |
| 512 GB | About 6 hours 30 minutes | About 22 hours |

With several Schedulers, each on its own machine, the duration is multiplied by their number. Beyond it, only the oldest measurements are lost. When the database is back, the Web Console catches up from the oldest result to the newest. To change this share, set `FUSHINBAN_LATE_EVENTS_MEMORY`, in MiB. These results are lost if the Scheduler itself stops.

## 250k-scale query and scoping fast paths

Eight read, streaming, command, and telemetry fast paths keep the API, Web Console, Livestatus, and SLA engine bounded when a cluster holds up to 250,000 services:

- **PostgreSQL `LastStateChanges` pushdown**: pushes object identity (`HostName`, `ServiceDesc`, `HostsOnly`) and contact-scope visibility predicates into both the `host_states` and `service_states` arms *before* `CROSS JOIN LATERAL` so targeted or contact-scoped availability and SLA queries probe only matching objects via the `(host_name, service_desc, occurred_at)` index instead of scanning the whole fleet.
- **Broker SLA batched evaluation & config-hash caching**: caches extracted `fushinban_sla_*` targets and compiled `timeperiod` evaluators keyed by `config_hash` (avoiding re-parsing 250,000 objects every 60 seconds while config is unchanged). Each lease-protected run rotates deterministically through targets in bounded 200-object chunks with coalesced history segments and scoped downtime queries, skipping any target whose segment load fails so transient store errors never emit false SLA breaches.
- **Zero-unmarshal SSE contact scoping**: extracts object and contact routing metadata (`sseEventTarget`) once when an event enters the SSE ring buffer, allowing per-client fan-out and replay to enforce contact scope in O(1) without running `json.Unmarshal` for every connected browser (failing closed on unknown or malformed events).
- **Livestatus `StatesOnly` and snapshot fast paths**: summary-safe queries on `hosts`, `services`, `*bygroup`, `hostgroups`, `servicegroups`, and `status` reuse the cached fleet `StateSummary` snapshot or lightweight `StatesOnly` reads (skipping long-output hydration) and evaluate `Filter:` and `Stats:` predicates directly against typed structs without per-row map allocations. Queries using `WaitCondition` bypass the snapshot cache so post-wait states are always fresh.
- **DB-level contact-scope pushdown on downtimes, comments, and acknowledgements**: `ListDowntimesFiltered`, `ListCommentsFiltered`, and `ListAcknowledgementsFiltered` push `AllowedHosts` and `AllowedServices` predicates into the store *before* `LIMIT` clamping, ensuring busy clusters never drop a scoped contact's annotations behind fleet-wide row caps.
- **6-DB rich inventory facet pushdown & streaming 50k CSV export**: all six runtime facets (`flapping`, `in_downtime`, `acknowledged`, `state_type`, `checks_disabled`, `notifications_disabled`) plus `hostgroup` on services execute natively across PostgreSQL and the shared `docstore` store. `GET /api/v1/hosts/export.csv` and `GET /api/v1/services/export.csv` stream up to **50,000** rows directly in 1,000-row keyset chunks with bounded memory, role-based secret redaction, CWE-1236 formula neutralization, and `X-Export-Truncated` header signaling.
- **Single-call bulk operator commands**: `POST /api/v1/commands/bulk` executes up to **500** deduplicated targets in one rate-limited HTTP call with bounded worker concurrency (8 workers), per-target contact-scope enforcement, and a single `BULK_COMMAND` audit entry.
- **Zero-allocation sliding-window daemon telemetry**: Pollers and Schedulers record 1m/5m execution p95 (`exec_p95_ms`, `exec_p95_5m_ms`), scheduling lag p95 (`latency_p95_ms`, `latency_p95_5m_ms`), 1-minute timeouts (`timeouts_1m`), and overdue counts (`overdue_checks`) in lock-free sliding histograms (`WindowStats`) with zero heap allocations per check.

## Known limits

The figures are for a daemon that may use 1 GiB. Those marked with a star grow in proportion: with 8 GiB, they are eight times higher.

| Limit | What happens | What to do |
| --- | --- | --- |
| Results faster than the database for a long time | The Scheduler [keeps the results](#when-the-database-stops), then loses the oldest measurements. States and alerts stay right | Give the database a faster disk. Watch the [events](./high-availability.md#watch-fushinban) |
| 100,000 rows per Livestatus query * | The query is refused | Give the Broker more memory, or filter the queries, on a group for example |
| 2,000,000 definitions, 200,000 files, 256 MiB per file * | The configuration is refused | Use templates and groups instead of generated definitions |
| 256 addresses per discovery | The scan is refused | Scan several smaller networks |

Two defaults do not follow the machine, because they protect others: the connections to the database (`FUSHINBAN_DB_MAX_CONNS`) and the alerts sent at the same time to your mail server (`FUSHINBAN_MAX_ALERTS`).

## Slow checks

A check is late when the last one is older than its interval. Then:

1. inspect `fushinban_check_latency_p95_ms`, `fushinban_check_latency_p95_5m_ms`, and `fushinban_overdue_checks` on the Schedulers (and compare `fushinban_checks_running` against `fushinban_poller_max_slots` alongside `fushinban_check_exec_p95_ms`, `fushinban_check_exec_p95_5m_ms`, and `fushinban_check_timeouts_1m` on the Pollers — also visible on *Topology & Graph* → *6 Daemons*). If Poller slots approach their [limits](#checks-run-at-the-same-time), add Pollers or raise `--max-plugins`;
2. replace the external plugins with [built-in checks](https://cepalle.github.io/fushinban/docs/checks/);
3. check the processor of the Pollers, and add one if it is full;
4. look at `fushinban_ingest_lag_seconds`. If it grows, the database is too slow: that is usually its disk.
