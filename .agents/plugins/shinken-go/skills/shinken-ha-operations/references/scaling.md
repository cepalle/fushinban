<!-- Copy of docs/en/scaling.md. Change that file, then run: node site/scripts/references.mjs -->

# Scale

Shinken-Go targets **250,000 services in one cluster, checked every 5 minutes, or 100,000 checked every minute**. Beyond that, add Schedulers.

The documentation of Shinken in Python [advises 60,000 services at most](https://shinken.readthedocs.io/en/latest/07_advanced/scaling-shinken.html) on fast servers. The target is four times that.

## What was measured

Version 1.5, on a laptop: Intel Core i7-12700H, 32 GB of memory, database included. 4 Schedulers, 1 Poller, 1 Broker, 1 Arbiter.

| Load | Result | Processor | Memory |
| --- | --- | --- | --- |
| 250,125 services and 25,000 hosts, every 5 minutes | All checked on time, every measurement stored | About 1 core | About 5 GB |
| 100,050 services and 10,000 hosts, every minute | All checked on time, every measurement stored once started | About 1 core | About 3 GB |
| 250,125 services and 25,000 hosts, every minute | All checked on time, but [only part of the measurements stored](#known-limits) | Not measured | About 8 GB |

The processor and the memory are the total of all the daemons and PostgreSQL.

### What the figures do not say

These checks were simulated: they return at once and use no network. This measures the engine, not your checks. In reality, add:

- **the processor time of your checks**. Encrypted connections, and above all external plugins, cost far more than the engine. A plugin starts a program each time;
- **the waiting time of your checks**, which sets the [number of workers](#workers-of-the-pollers);
- **your history**: the tests lasted a few minutes, on an almost empty database.

Test with your own configuration before you rely on a figure. `builtin://check_sim` replaces your checks for a first try.

## Size your installation

`shinken check-config -s` gives the number of checks per minute of your configuration.

### Workers of the Pollers

A worker runs one check at a time, and starts 10 per second at most.

> workers = checks per second × duration of a check in seconds, and at least checks per second ÷ 10. Add 20%.

| Checks per minute | Checks of 0.1 s or less | Checks of 1 s |
| --- | --- | --- |
| 5,000 | 16 (the default) | 100 |
| 20,000 | 40 | 400 |
| 60,000 | 120 | 1,200 |
| 100,000 | 200 | 2,000 |

Set `--workers`, `SHINKEN_POLLER_WORKERS`, or `poller.workers` with Helm, and divide the total between the Pollers. With the default of 16 workers, a Poller runs 9,600 checks per minute at most.

Do not set far more than needed: workers that are too fast send the results in bursts, and [measurements can be lost](#known-limits).

### Several Schedulers

One Scheduler for 100,000 services is a good limit: count about 10 KB of memory per service. When it starts, the Arbiter needs about 8 KB per service of the whole configuration.

Declare more Schedulers in the same realm, and the hosts are shared among them. Hosts linked by `parents`, dependencies or `bp_rule` stay together. `check-config` warns when such a group is too big.

The Helm chart starts one active Scheduler and its spare. For more, run the others yourself, and declare them in `config.extraFiles`. Raise the memory limits too: those of the chart suit about 50,000 services.

### Disk

| Data | Space |
| --- | --- |
| One detailed measurement | 180 bytes |
| One hourly measurement | 260 bytes |

With the [default durations](./storage.md#how-long-data-is-kept) and one measurement per check, both targets need about 240 GB. A check that returns five measurements takes five times more.

## Known limits

| Limit | What happens | What to do |
| --- | --- | --- |
| About 190,000 simple services per Scheduler, fewer if they have many variables | Its configuration exceeds 128 MiB and is refused: its checks do not start, and the Arbiter logs `request body too large` | Add Schedulers |
| Bursts of results | A Scheduler keeps 65,536 events for the Broker. Beyond that, measurements are lost. States and alerts stay right | Set the workers just above the need. Watch the [events](./high-availability.md#watch-shinken-go) |
| 100,000 rows per Livestatus query | The query is refused | Filter the queries, on a group for example |
| 200,000 definitions, 4,096 files, 16 MiB per file | The configuration is refused | Use templates and groups instead of generated definitions |
| 256 addresses per discovery | The scan is refused | Scan several smaller networks |

## Slow checks

A check is late when the last one is older than its interval. Then:

1. compare `shinken_checks_running` with the number of workers. If they are equal, add workers or Pollers;
2. replace the external plugins with [built-in checks](https://cepalle.github.io/shinken-go/docs/checks/);
3. check the processor of the Pollers, and add one if it is full;
4. look at `shinken_ingest_lag_seconds`. If it grows, the database is too slow: that is usually its disk.
