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

Use this runbook to operate the 6-daemon distributed architecture (`arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker`) safely in production or local Docker Compose (`--profile cluster`).

## 1. Verify Cluster Topology & Failover Health

- **REST API**: `GET /api/v1/topology` (requires viewer+ Bearer token) shows all daemons, `healthy`, `active`, `spare`, `config_hash`, and heartbeat stats.
- **Native TCP Livestatus (`:6557` / `:6558`)**:
  ```text
  GET daemons
  Columns: name role healthy active config_hash
  OutputFormat: json
  ResponseHeader: fixed16

  ```
- **Arbiter Primary ↔ Spare HA**:
  - Primary runs normally (`--name arbiter-1`); spare runs with `--spare --peer-arbiter http://arbiter:7770`.
  - Brokers configure `--arbiter-urls http://arbiter:7770,http://arbiter-spare:7770` so topology, reload, and config CRUD automatically fail over when primary Arbiter stops and stand back down on recovery.
- **Scheduler Primary ↔ Spare HA + Retention Hydration**:
  - When primary Scheduler misses `max-missed` heartbeats, Arbiter promotes `scheduler-spare` in the same realm.
  - On promotion, `scheduler-spare` hydrates host/service state, 21-sample flapping history, active acknowledgements, host/service downtimes, **contact downtimes**, and comments from PostgreSQL via Broker (`POST /rpc/retention`).
- **Active-Active Multi-Broker SSE**:
  - Run 2+ Brokers against the same PostgreSQL 16 database; every Broker publishes brok stream events over PostgreSQL `LISTEN/NOTIFY shinken_broks` so SSE clients connected to `broker-2` see live mutations executed on `broker-1`.

## 2. Day-2 Operator Commands

- **Contact Downtimes** (silence alerts for an on-call person without silencing hosts):
  - `POST /api/v1/commands/contact-downtime` (`{contact_name, comment, start_time, end_time}`)
  - `DELETE /api/v1/commands/contact-downtime/{id}`
- **Classic Nagios/Shinken External Commands (26 supported)**:
  - API: `POST /api/v1/commands/raw` with `{"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;admin;Investigating"}`.
  - Receiver file pipe: start Receiver with `--command-file /var/run/shinken/nagios.cmd`.
- **Binary NSCA v3 Passive Ingestion (`:5667`)**:
  - Enabled by default on `receiver` and `all-in-one` (`--nsca-addr :5667`, `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION=1` for XOR + CRC32).

## 3. PostgreSQL Storage Rollups & TTL Pruning

- Broker runs periodic hourly perfdata rollups (`perfdata_hourly`) and TTL pruning (`SHINKEN_RETENTION_PERFDATA_DAYS=7`, `ROLLUP_DAYS=90`, `HISTORY_DAYS=90`, `AUDIT_DAYS=365`).
- Queries spanning `>24h` automatically read from `perfdata_hourly` for fast UI graphs.
- Inspect stats or trigger on-demand maintenance (admin):
  - `GET /api/v1/admin/maintenance/stats`
  - `POST /api/v1/admin/maintenance/prune` (accepts optional day overrides).

## 4. Health Verification Checklist

- `GET /healthz` and `GET /readyz` return `200 OK` on every Broker.
- `GET /metrics` exposes Prometheus gauges (`shinken_hosts_by_state`, `shinken_services_by_state`, `shinken_root_problems`, `shinken_daemons_healthy`).
- All active daemons share the identical `config_hash`.
