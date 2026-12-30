---
name: shinken-ha-operations
description: >-
  Operate, scale, and troubleshoot the Shinken-Go 6-daemon HA cluster: Arbiter Primary/Spare
  failover, Scheduler Primary/Spare failover and persistent retention hydration, Active-Active
  multi-Broker SSE live event fanout, Poller scaling, NSCA v2/v3 :5667 passive checks,
  classic Nagios raw commands, Contact Downtimes, TCP Livestatus :6557, and hourly
  rollups and TTL pruning. Use for operational tasks, failover drills, or cluster troubleshooting.
---

# Operate & Troubleshoot Shinken-Go HA Clusters

Use this runbook to operate the 6-daemon distributed architecture (`arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker`) safely in production Kubernetes (Helm StatefulSets) or local Docker Compose (`--profile cluster`).

## 1. Verify Cluster Topology & Failover Health

- **REST API**: `GET /api/v1/topology` (requires viewer+ Bearer token) shows all daemons, `healthy`, `active`, `spare`, `config_hash`, `leader_epoch`, and heartbeat stats.
- **Native TCP Livestatus (`:6557` / `:6558`)**:
  ```text
  GET daemons
  Columns: name role healthy active config_hash
  OutputFormat: json
  ResponseHeader: fixed16

  ```
- **Arbiter Primary ↔ Spare HA**:
  - Primary runs normally (`--name arbiter-1`); spare runs with `--spare` (env: `SHINKEN_SPARE=true`). Both Arbiters coordinate leadership via PostgreSQL `LeaseStore` (`SHINKEN_DATABASE_URL`) and replicate live config edits via canonical DB config sync, with separate local config volumes (`shinken_arbiter_config` / `shinken_arbiter_spare_config` in Compose; separate per-pod PVCs in Helm).
  - Brokers configure `--arbiter-urls http://arbiter:7770,http://arbiter-spare:7770` so topology, reload, and config CRUD automatically fail over when primary Arbiter stops and stand back down on recovery.
  - In Kubernetes, `arbiter` and `scheduler` Deployments use `RollingUpdate` (`maxUnavailable: 0, maxSurge: 1`) with `replicas <= 1` (`arbiter.spare.enabled=true` / `scheduler.spare.enabled=true` for HA failover) and peer-component pod anti-affinity so upgrades and secret rotations never simultaneously take down active and spare. `satellites.cfg` is mounted read-only from the ConfigMap so PVC upgrades immediately reflect scaled StatefulSet satellites. `arbiter.readOnlyConfig=true` enforces GitOps read-only config (`SHINKEN_READ_ONLY_CONFIG=true`); for live WebUI/API editing across failover, keep `arbiter.database.enabled=true` with optional separate per-pod PVCs (`arbiter.persistence.enabled=true`).
  - Schedulers **require** `SHINKEN_DATABASE_URL` (Helm and `docker-compose.yml --profile cluster` set it): it is where they agree on who sends each alert, so that none is sent twice.
- **Configuration files** may be changed on disk while Shinken-Go is stopped: they are merged with the database at startup. If a file changed on both sides, the Web Console version wins and the other one is kept in `<config-dir>/.shinken/backup` (the last 20).
- **During an outage** checks go on. Never "fix" missing alerts by running a second Scheduler or `all-in-one` on another database: that is how alerts get duplicated.
  - Database down, separate roles: alerts are held (`shinken_alerts_held`) and leave when it is back. Database down, `all-in-one`: alerts leave at once and are recorded in `--state-dir` (`SHINKEN_STATE_DIR`, default `<config-dir>/.shinken`). Do not delete this directory. Run one `all-in-one` per database.
  - Arbiter down: checks and alerts go on with the last configuration; there is no failover until an Arbiter is back.
  - An alert whose outcome is unknown is reported as *unconfirmed* (`shinken_alerts_unconfirmed_total`, notification history) and is not sent again.
- **Scheduler Primary ↔ Spare HA + Retention Hydration**:
  - When primary Scheduler misses `max-missed` heartbeats, Arbiter promotes `scheduler-spare` in the same realm.
  - On promotion, `scheduler-spare` hydrates host/service state, 21-sample flapping history, active acknowledgements, host/service downtimes, **contact downtimes**, and comments from persistent storage via Broker (`POST /rpc/retention`).
- **StatefulSet Multi-Replica Satellites & Active-Active Multi-Broker SSE**:
  - In Kubernetes, `poller`, `broker`, `reactionner`, and `receiver` run as StatefulSets behind headless Services (`<fullname>-<role>-headless`), with each pod advertising `<pod-name>.<fullname>-<role>-headless` and unique `--name $(POD_NAME)`.
  - Run 2+ Brokers against the same database; every Broker publishes brok stream events over cross-Broker live event fanout (`shinken_broks`) so SSE clients connected to `broker-1` see live mutations executed on `broker-0`.

## 2. Day-2 Operator Commands

- **Contact Downtimes** (silence alerts for an on-call person without silencing hosts):
  - `POST /api/v1/commands/contact-downtime` (`{contact_name, comment, start_time, end_time}`)
  - `DELETE /api/v1/commands/contact-downtime/{id}`
- **Classic Nagios/Shinken External Commands (160 supported)**:
  - API: `POST /api/v1/commands/raw` with `{"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;admin;Investigating"}`.
  - Receiver file pipe: start Receiver with `--command-file /var/run/shinken/nagios.cmd` (or `--check-result-path` for Nagios check-result spool files).
- **Nagios 4 Query Handler (`nagios.qh`)**:
  - Enable with `--query-socket` / `SHINKEN_QUERY_SOCKET` (`@echo`, `@core`, `@wproc`, `@nerd`).
- **Binary NSCA v2/v3 Passive Ingestion (`:5667`)**:
  - In Helm, NSCA is **disabled by default** (`receiver.nsca.enabled=false`, emitting `SHINKEN_NSCA_ADDR=""`). When enabled (`receiver.nsca.enabled=true` or `--nsca-addr :5667`), configure `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION=1` (XOR + CRC32) or opt-in Rijndael/AES-CFB8 modes `14`/`15`/`16` (mode `14` matches `send_nsca`/`libmcrypt` CFB8 16B blocks), optional `--nsca-legacy-static-xor-iv`, and TLS >= 1.2 recommended (`SHINKEN_NSCA_TLS_CERT`, `SHINKEN_NSCA_TLS_KEY`).
- **Operational Security & Observability Env Vars**:
  - Proxy/metrics: `SHINKEN_TRUSTED_PROXIES`, `SHINKEN_ALLOW_INSECURE_COOKIES`, `SHINKEN_PROTECT_METRICS`, `SHINKEN_METRICS_TOKEN`.
  - Livestatus security: `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, `SHINKEN_LIVESTATUS_TLS_CERT`, `SHINKEN_LIVESTATUS_TLS_KEY`, `SHINKEN_LIVESTATUS_TLS_CA`.
  - Discovery/OIDC/packs/logging: `SHINKEN_DISCOVERY_ALLOWED_CIDRS`, `SHINKEN_OIDC_ALLOWED_CIDRS`, `SHINKEN_PACKS_DIR`, `SHINKEN_LOG_LEVEL`, `SHINKEN_LOG_FORMAT`.

## 3. Storage Rollups & TTL Pruning

- Broker runs periodic hourly perfdata rollups (`perfdata_hourly`) and TTL pruning controlled by:
  - `SHINKEN_RETENTION_PERFDATA_DAYS=7`
  - `SHINKEN_RETENTION_ROLLUP_DAYS=90`
  - `SHINKEN_RETENTION_HISTORY_DAYS=90`
  - `SHINKEN_RETENTION_NOTIFICATION_DAYS=90`
  - `SHINKEN_RETENTION_AUDIT_DAYS=365`
  - `SHINKEN_RETENTION_INTERVAL=1h`
- Queries spanning `>24h` — including the **`7d`**, **`30d`**, and **`90d`** rollup ranges in the Web UI perfdata charts — automatically query `perfdata_hourly` rollups for fast rendering.
- Inspect stats or trigger on-demand maintenance (admin):
  - `GET /api/v1/admin/maintenance/stats`
  - `POST /api/v1/admin/maintenance/prune` (accepts optional day overrides).

## 4. Health Verification Checklist

- `GET /healthz` and `GET /readyz` return `200 OK` on every daemon RPC listener and Broker API; `GET /nginx-health` returns `200 OK` on Web pods.
- `shinken_ingest_lag_seconds` stays near 0: `/readyz` does not check it, since a late console is better than none.
- Every daemon serves `GET /metrics` on its RPC port, even without the database, to the bearer of `SHINKEN_METRICS_TOKEN` (Helm: `serviceMonitor.daemons.enabled=true`).
- `GET /metrics` (scraped internally on Broker `:8090`, e.g. via Prometheus `ServiceMonitor`) exposes Prometheus gauges (`shinken_hosts_by_state`, `shinken_services_by_state`, `shinken_root_problems`, `shinken_daemons_healthy`).
- All active daemons share the identical `config_hash`.
