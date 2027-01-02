<!-- Copy of docs/en/high-availability.md. Change that file, then run: node site/scripts/references.mjs -->

# High availability

Checks go on when a server stops, and an alert is never sent twice. This page says what happens for each outage, and how to be warned.

## Choose your installation

| Installation | Survives | Good for |
| --- | --- | --- |
| One `all-in-one` | A database outage | A single server, a site you can restart by hand |
| Separate roles, with spares | The loss of any daemon | Production without interruption |

> [!CAUTION]
> Run **one `all-in-one` per database**. Two of them would both send the alerts. To share the load or survive the loss of a server, use the separate roles.

The [database](./storage.md#choose-the-database) is yours to make reliable, with a synchronous replica or a managed service. SQLite only suits `all-in-one`.

## When something stops

| What stops | Checks | Alerts | Web Console |
| --- | --- | --- | --- |
| The database, with `all-in-one` | Go on | Sent at once, and noted on the local disk | Unavailable, then catches up |
| The database, with separate roles | Go on | Held until it is back, because another Scheduler could send them too | Unavailable, then catches up |
| The Arbiter | Go on with the last configuration | Sent. No Scheduler is replaced until an Arbiter is back | Works, without configuration changes |
| A Scheduler | Its hosts go to the spare, or to the other Schedulers | The new owner sends those that had not left | Works |
| A Poller, a Reactionner or a Broker | The others take over | The others take over | Works, on another Broker |

While the database is stopped, the Schedulers keep the results in memory. How long depends on their server: see [when the database stops](./scaling.md#when-the-database-stops).

Automated tests stop each part, with a real database, and verify that no alert is sent twice.

### Unconfirmed alerts

Sometimes nobody can tell whether an alert left, for example when a server stops while sending it. Fushinban reports it as **unconfirmed** instead of sending it again. Ask the recipient before sending it by hand.

### The state directory

`all-in-one` notes the alerts sent during a database outage in `FUSHINBAN_STATE_DIR` (by default `.fushinban`, in the configuration directory). Keep it on a permanent disk and never delete it: after a restart, it is the only way to know which alerts left.

## Set up a cluster

1. Prepare a [database](./storage.md#choose-the-database) that every Arbiter, Scheduler and Broker can reach. A Scheduler refuses to start without `FUSHINBAN_DATABASE_URL`.
2. Give all daemons the same `FUSHINBAN_RPC_TOKEN`, and [mutual TLS](https://cepalle.github.io/fushinban/docs/security/#between-the-daemons) if the network is not yours alone.
3. Describe the daemons in the configuration:

```cfg
define arbiter {
    arbiter_name arbiter-1
    address      arbiter-1.internal
    port         7770
}

define arbiter {
    arbiter_name arbiter-spare
    address      arbiter-2.internal
    port         7770
    spare        1
}

define scheduler {
    scheduler_name scheduler-1
    address        scheduler-1.internal
    port           7768
    realm          All
}

define scheduler {
    scheduler_name scheduler-spare
    address        scheduler-2.internal
    port           7768
    realm          All
    spare          1
}

define poller {
    poller_name poller-1
    address     poller-1.internal
    port        7771
    realm       All
}
```

4. Add a `define reactionner`, `define receiver` and `define broker` in the same way.
5. Start each daemon with its name, and the second Arbiter with `--spare`:

```bash
fushinban arbiter --name arbiter-spare --spare --config-dir /etc/fushinban --advertise arbiter-2.internal
fushinban scheduler --name scheduler-1 --advertise scheduler-1.internal
fushinban broker --name broker-1 --arbiter-urls http://arbiter-1.internal:7770,http://arbiter-2.internal:7770
```

The Helm chart and `docker compose --profile cluster` do all this for you. See [install](https://cepalle.github.io/fushinban/docs/install/).

| Role | Port |
| --- | --- |
| `scheduler` | 7768 |
| `reactionner` | 7769 |
| `arbiter` | 7770 |
| `poller` | 7771 |
| `broker` | 7772, and 8090 for the API |
| `receiver` | 7773 |

## How a failover works

<!-- diagram:failover -->

- The Arbiters elect a leader in the database. Each change of owner gets a higher number, checked by every write: a former owner that wakes up can no longer change anything.
- An Arbiter that misses three heartbeats of a Scheduler, 3 seconds apart, first tells it to stop, then gives its hosts to the spare.
- The new Scheduler reads the states, acknowledgements, downtimes and comments from the database before it starts.
- One Broker at a time stores the results of a Scheduler. Another one takes over if it stops.
- One Broker at a time holds the `broker-recurring-downtime-materializer` lease to materialize enabled recurring maintenance schedules (`/api/v1/recurring-downtimes`, validated against the 5,000-target ceiling on save) 48 hours ahead every 60 seconds (and immediately on create/update) using deterministic `rec:` occurrence IDs, so Broker failover never duplicates or re-creates cancelled windows. Editing, pausing, or deleting a recurring schedule automatically cancels its no-longer-planned future materialized windows.
- A Scheduler records an alert in the database before handing it over, and only the owner of the host can do so.

The *Topology & Graph* page of the Web Console and `GET /api/v1/topology` show who is active. All the daemons must have the same `config_hash`. When a satellite drifts or fails to sync, *Topology & Graph* highlights `DRIFT`, *sync retry* (`needs_config_streak`), and *Last config push error:* (`last_push_error`), and administrators can click *Resync Config* (`POST /api/v1/topology/daemons/{name}/resync`) to bypass Arbiter backoff timers and push the active configuration immediately.

## Test it

Stop a Scheduler, then look at the *Topology & Graph* page: the spare must become active in about ten seconds. Do it before you need it.

```bash
docker compose --profile cluster stop scheduler-1
docker compose --profile cluster start scheduler-1
```

## Watch Fushinban

Something else must warn you if Fushinban itself stops. Each daemon serves `/metrics` on its own port, even when the database is down, to whoever has the `FUSHINBAN_METRICS_TOKEN`.

| Metric | Warn when |
| --- | --- |
| `fushinban_ingest_lag_seconds` | It stays above 60: the Web Console shows old data |
| `fushinban_alerts_held` | It is not 0: alerts wait for the database |
| `fushinban_alerts_unconfirmed_total` | It increases: someone may not have been told |
| `fushinban_database_up` | It is 0 |
| `fushinban_daemons_healthy` | It is below `fushinban_daemons_total` |
| `fushinban_events_emitted_total` | It grows faster than `fushinban_events_stored_total`: [measurements are being lost](./scaling.md#known-limits) |
| `fushinban_check_exec_p95_ms`, `fushinban_check_exec_p95_5m_ms` | Poller 1m/5m check execution p95 stays above `1000` ms (or spikes above `5000` ms): plugins are slow or hanging |
| `fushinban_check_timeouts_1m` | Poller check timeouts over the last minute are above `0` (also aggregated on API `/metrics` as `fushinban_daemon_timeouts_1m`) |
| `fushinban_poller_max_slots` | `fushinban_checks_running` stays above 75–90% of `fushinban_poller_max_slots`: add Pollers or raise `--max-plugins` |
| `fushinban_check_latency_p95_ms`, `fushinban_check_latency_p95_5m_ms` | Scheduler 1m/5m check scheduling lag p95 stays above `1000` ms: checks are queued behind capacity limits |
| `fushinban_overdue_checks` | Scheduler active checks past their scheduled execution time stay above `0` (also aggregated on API `/metrics` as `fushinban_daemon_overdue_checks`) |

`/healthz` and `/readyz` answer `200` when a daemon is alive and ready. A late Web Console stays ready: old data is better than none.

With Helm, set `serviceMonitor.enabled=true` and `serviceMonitor.daemons.enabled=true`.

## Silence someone, not a host

A contact downtime stops the alerts of one person, on leave for example, without silencing the hosts for the others. Plan it from the Web Console, or with `POST /api/v1/commands/contact-downtime`.

## Remote sites and DMZ (passive pull satellites)

To monitor an isolated network or DMZ without opening inbound ports from the center, set `passive 1` on the Poller or Reactionner definition and start the satellite with `--passive`, `--arbiter-url`, and (for a Poller) `--spool-dir`:

```bash
fushinban poller --name poller-dmz --realm DMZ --passive --listen none \
  --arbiter-url https://arbiter-1.internal:7770 --spool-dir /var/lib/fushinban/spool
```

The satellite opens only outbound HTTPS/mTLS connections to pull configuration and work. During a WAN outage, a Poller stores the results it could not send and replays them in order when the link recovers. The Scheduler then keeps their performance data, at the time of the check. It ignores the state of a result that comes too late, because it already asked for that check again: a problem that is over raises no alert. During the outage the Poller gets no new check, so this data only covers the checks that were already running; `fushinban_rpc_bytes_sent_total`, `fushinban_rpc_bytes_received_total`, and `fushinban_spool_pending_results` expose per-site traffic and spool backlog on `/metrics`.
