<!-- Copy of docs/en/scaling.md. Change that file, then run: node site/scripts/references.mjs -->

# Scale

Shinken-Go targets **250,000 services in one cluster, checked every 5 minutes, or 100,000 checked every minute**. Beyond that, add Schedulers.

The documentation of Shinken in Python [advises 60,000 services at most](https://shinken.readthedocs.io/en/latest/07_advanced/scaling-shinken.html) on fast servers. The target is four times that.

## What was measured

Development version after 1.5, on a laptop: Intel Core i7-12700H, 32 GB of memory, database included. 4 Schedulers, 1 Poller, 1 Broker, 1 Arbiter.

| Load | Result | Processor | Memory |
| --- | --- | --- | --- |
| 250,125 services and 25,000 hosts, every 5 minutes | All checked on time, every measurement stored | About 1 core | About 5 GB |
| 100,050 services and 10,000 hosts, every minute | All checked on time, every measurement stored once started | About 1 core | About 3 GB |
| 250,125 services and 25,000 hosts, every minute | All checked on time, every measurement stored | About 3 cores | About 5 GB |

The processor and the memory are the total of all the daemons and PostgreSQL. A single Scheduler also passed the first test.

The very first round is slower, because the database creates every service. With 250,000 services, the Web Console was up to 6 minutes late, then caught up without losing anything.

### What the figures do not say

These checks were simulated: they return at once and use no network. This measures the engine, not your checks. In reality, add:

- **the processor time of your checks**. Encrypted connections, and above all external plugins, cost far more than the engine. A plugin starts a program each time;
- **the waiting time of your checks**, which sets the [number of workers](#workers-of-the-pollers);
- **your history**: the tests lasted a few minutes, on an almost empty database.

Test with your own configuration before you rely on a figure. `builtin://check_sim` replaces your checks for a first try.

## Size your installation

`shinken check-config -s` gives the number of checks per minute of your configuration.

### Workers of the Pollers

A worker runs one check at a time, and starts 50 per second at most.

> workers = checks per second × duration of a check in seconds, and at least checks per second ÷ 50. Add 20%.

| Checks per minute | Checks of 0.1 s or less | Checks of 1 s |
| --- | --- | --- |
| 5,000 | 16 | 100 |
| 20,000 | 40 | 400 |
| 60,000 | 120 | 1,200 |
| 100,000 | 200 | 2,000 |

By default, a Poller has 16 workers per processor, as long as it may use 64 MiB of memory for each, and never less than 16. To choose, set `--workers`, `SHINKEN_POLLER_WORKERS`, or `poller.workers` with Helm, and divide the total between the Pollers.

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
SHINKEN_MEMLIMIT_RATIO=0.85
```

All the limits follow, and there is nothing else to set. On a server shared by several daemons, keep the default.

### When the database stops

The Schedulers keep the results until the database is back, in a quarter of the memory they may use. A check takes about 1.5 KB. For 250,000 services checked every 5 minutes by a single Scheduler:

| Memory of the machine | Outage covered by default | With `SHINKEN_MEMLIMIT_RATIO=0.85` |
| --- | --- | --- |
| 32 GB | About 25 minutes | About 1 hour 25 minutes |
| 128 GB | About 1 hour 40 minutes | About 5 hours 40 minutes |
| 512 GB | About 6 hours 30 minutes | About 22 hours |

With several Schedulers, each on its own machine, the duration is multiplied by their number. Beyond it, only the oldest measurements are lost. When the database is back, the Web Console catches up from the oldest result to the newest. To change this share, set `SHINKEN_LATE_EVENTS_MEMORY`, in MiB. These results are lost if the Scheduler itself stops.

## Known limits

The figures are for a daemon that may use 1 GiB. Those marked with a star grow in proportion: with 8 GiB, they are eight times higher.

| Limit | What happens | What to do |
| --- | --- | --- |
| Results faster than the database for a long time | The Scheduler [keeps the results](#when-the-database-stops), then loses the oldest measurements. States and alerts stay right | Give the database a faster disk. Watch the [events](./high-availability.md#watch-shinken-go) |
| 100,000 rows per Livestatus query * | The query is refused | Give the Broker more memory, or filter the queries, on a group for example |
| 2,000,000 definitions, 200,000 files, 256 MiB per file * | The configuration is refused | Use templates and groups instead of generated definitions |
| 256 addresses per discovery | The scan is refused | Scan several smaller networks |

Two defaults do not follow the machine, because they protect others: the connections to the database (`SHINKEN_DB_MAX_CONNS`) and the alerts sent at the same time to your mail server (`SHINKEN_REACTIONNER_WORKERS`).

## Slow checks

A check is late when the last one is older than its interval. Then:

1. compare `shinken_checks_running` with the number of workers. If they are equal, add workers or Pollers;
2. replace the external plugins with [built-in checks](https://cepalle.github.io/shinken-go/docs/checks/);
3. check the processor of the Pollers, and add one if it is full;
4. look at `shinken_ingest_lag_seconds`. If it grows, the database is too slow: that is usually its disk.
