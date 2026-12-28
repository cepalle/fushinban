---
name: shinken-ha-operations
description: >-
  Operate, scale, and troubleshoot the Shinken-Go 6-daemon HA cluster: Arbiter Primary/Spare
  failover, Scheduler Primary/Spare failover and PostgreSQL retention hydration, Active-Active
  multi-Broker SSE via PostgreSQL LISTEN/NOTIFY, Poller scaling, NSCA v3 :5667 passive checks,
  classic Nagios raw commands, Contact Downtimes, TCP Livestatus :6557, and PostgreSQL hourly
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
  - Primary runs normally (`--name arbiter-1`); spare runs with `--spare --peer-arbiter http://arbiter:7770` (env: `SHINKEN_SPARE=true`, `SHINKEN_PEER_ARBITER=http://...`).
  - Brokers configure `--arbiter-urls http://arbiter:7770,http://arbiter-spare:7770` so topology, reload, and config CRUD automatically fail over when primary Arbiter stops and stand back down on recovery.
  - In Kubernetes, `arbiter` and `scheduler` Deployments run `strategy: Recreate` with `replicas <= 1` (`arbiter.spare.enabled=true` / `scheduler.spare.enabled=true` for HA failover). `satellites.cfg` is mounted read-only from the ConfigMap so PVC upgrades immediately reflect scaled StatefulSet satellites. `arbiter.readOnlyConfig=true` enforces GitOps read-only config (`SHINKEN_READ_ONLY_CONFIG=true`); for live WebUI/API editing across failover, set `arbiter.readOnlyConfig=false` with a shared RWX PVC (`arbiter.persistence.enabled=true`) or DB-backed config (`SHINKEN_DATABASE_URL`).
  - Schedulers also receive `SHINKEN_DATABASE_URL` (`scheduler.database.enabled=true` in Helm and configured in `docker-compose.yml --profile cluster`) so durable `NotificationOutbox` delivery runs across restarts/failovers.
- **Scheduler Primary ↔ Spare HA + Retention Hydration**:
  - When primary Scheduler misses `max-missed` heartbeats, Arbiter promotes `scheduler-spare` in the same realm.
  - On promotion, `scheduler-spare` hydrates host/service state, 21-sample flapping history, active acknowledgements, host/service downtimes, **contact downtimes**, and comments from PostgreSQL via Broker (`POST /rpc/retention`).
- **StatefulSet Multi-Replica Satellites & Active-Active Multi-Broker SSE**:
  - In Kubernetes, `poller`, `broker`, `reactionner`, and `receiver` run as StatefulSets behind headless Services (`<fullname>-<role>-headless`), with each pod advertising `<pod-name>.<fullname>-<role>-headless` and unique `--name $(POD_NAME)`.
  - Run 2+ Brokers against the same PostgreSQL 16 database; every Broker publishes brok stream events over PostgreSQL `LISTEN/NOTIFY shinken_broks` so SSE clients connected to `broker-1` see live mutations executed on `broker-0`.

## 2. Day-2 Operator Commands

- **Contact Downtimes** (silence alerts for an on-call person without silencing hosts):
  - `POST /api/v1/commands/contact-downtime` (`{contact_name, comment, start_time, end_time}`)
  - `DELETE /api/v1/commands/contact-downtime/{id}`
- **Classic Nagios/Shinken External Commands (26 supported)**:
  - API: `POST /api/v1/commands/raw` with `{"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;admin;Investigating"}`.
  - Receiver file pipe: start Receiver with `--command-file /var/run/shinken/nagios.cmd`.
- **Binary NSCA v3 Passive Ingestion (`:5667`)**:
  - In Helm, NSCA is **disabled by default** (`receiver.nsca.enabled=false`, emitting `SHINKEN_NSCA_ADDR=""`). When enabled (`receiver.nsca.enabled=true` or `--nsca-addr :5667`), configure `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION=1` (XOR + CRC32), and optional TLS (`SHINKEN_NSCA_TLS_CERT`, `SHINKEN_NSCA_TLS_KEY`).
- **Operational Security & Observability Env Vars**:
  - Proxy/metrics: `SHINKEN_TRUSTED_PROXIES`, `SHINKEN_ALLOW_INSECURE_COOKIES`, `SHINKEN_PROTECT_METRICS`, `SHINKEN_METRICS_TOKEN`.
  - Livestatus security: `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, `SHINKEN_LIVESTATUS_TLS_CERT`, `SHINKEN_LIVESTATUS_TLS_KEY`, `SHINKEN_LIVESTATUS_TLS_CA`.
  - Discovery/OIDC/packs/logging: `SHINKEN_DISCOVERY_ALLOWED_CIDRS`, `SHINKEN_OIDC_ALLOWED_CIDRS`, `SHINKEN_PACKS_DIR`, `SHINKEN_LOG_LEVEL`, `SHINKEN_LOG_FORMAT`.

## 3. PostgreSQL Storage Rollups & TTL Pruning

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

- `GET /healthz` and `GET /readyz` return `200 OK` on every Broker; `GET /nginx-health` returns `200 OK` on Web pods.
- `GET /metrics` (scraped internally on Broker `:8090`, e.g. via Prometheus `ServiceMonitor`) exposes Prometheus gauges (`shinken_hosts_by_state`, `shinken_services_by_state`, `shinken_root_problems`, `shinken_daemons_healthy`).
- All active daemons share the identical `config_hash`.
