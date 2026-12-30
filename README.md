# Shinken-Go

[![CI](https://github.com/cepalle/shinken-go/actions/workflows/ci.yml/badge.svg)](https://github.com/cepalle/shinken-go/actions/workflows/ci.yml)
[![Nagios 3/4 & Shinken 2.x Compatible](https://img.shields.io/badge/Nagios_3%2F4_%26_Shinken_2.x-Compatible-10b981)](#nagios-34--shinken-2x-compatibility)
[![Releases](https://img.shields.io/github/v/release/cepalle/shinken-go?display_name=tag&label=Releases&color=06b6d4)](https://github.com/cepalle/shinken-go/releases)
[![Docs & Skills](https://img.shields.io/badge/Docs_%26_Skills-GitHub_Pages-10b981?logo=githubpages&logoColor=white)](https://cepalle.github.io/shinken-go/)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Go-00ADD8?logo=go&logoColor=white)](https://go.dev/)

Distributed infrastructure monitoring written in **Go** — drop-in compatible with **Nagios 3/4** and **Shinken 2.x**, with automatic migration, high availability, and pre-compiled multi-platform releases.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="./site/src/assets/console/problems-light.webp" />
  <img src="./site/src/assets/console/problems-dark.webp" alt="Root problems page of the Web Console: one line per cause, with the hosts and services it affects under it" />
</picture>

Licensed under **GNU AGPL v3.0 or later (`AGPL-3.0-or-later`)** — see [LICENSE](./LICENSE).

---

## Why Shinken-Go?

- **Drop-In Nagios 3/4 & Shinken 2.x Compatibility** — Load existing `.cfg` monitoring topologies directly (templates, nested groups, wildcards, date exceptions, macros, threshold ranges, 57 classic `nagios.cmd` commands, Livestatus, NSCA v3, NRPE v2), convert them automatically, and import legacy state, logs, and metrics without data loss.
- **One Lightweight Binary & Pre-Compiled Releases** — Fast startup, low memory footprint, no runtime interpreter needed, and ready-to-run downloads for Linux, Windows, and macOS (`amd64` / `arm64`).
- **Built-In High Availability** — Run everything on a single server or deploy an active/spare cluster with automatic failover, preserved acknowledgements and downtimes, durable alert delivery, and graceful restarts.
- **Modern NOC Web Console** — Real-time status updates, root-cause and business-impact visualization, a live `.cfg` editor with safe validation before applying changes, diff preview, and 1-click rollback.
- **Ready-to-Use Probes, Packs & Discovery** — Built-in checks (`http`, `tcp`, `dns`, `tls`, `icmp`, `snmp`, `nrpe`), 6 embedded monitoring packs, network discovery rules, and safe declarative triggers.
- **Enterprise Security by Default** — Role-based access control (`admin` / `operator` / `viewer`) with secret hiding for viewers, OIDC/OAuth2 SSO, HTTPS/mTLS transport encryption, CSRF protection, and isolated plugin execution.

---

## Quickstart

### Option 1 — Pre-Compiled Binaries (Fastest)

Download the archive for your platform from **[GitHub Releases](https://github.com/cepalle/shinken-go/releases)** (`linux`, `windows`, `darwin` — `amd64` and `arm64`), along with the optional web bundle (`shinken-web-<tag>.tar.gz`) and container images (`ghcr.io/cepalle/shinken-go`).

Verify checksums and signatures before running:

```bash
sha256sum -c --ignore-missing SHA256SUMS.txt
cosign verify-blob --bundle SHA256SUMS.txt.bundle \
  --certificate-identity-regexp="^https://github.com/cepalle/shinken-go/.github/workflows/release\.yml@" \
  --certificate-oidc-issuer="https://token.actions.githubusercontent.com" \
  SHA256SUMS.txt

# Validate a config directory, then start Shinken-Go
shinken check-config --config-dir ./configs/demo
shinken all-in-one --config-dir ./configs/demo --dev-mode --api-addr :8090 --livestatus-addr 127.0.0.1:6557 --nsca-addr 127.0.0.1:5667
```

### Option 2 — Docker Compose

Start a self-contained instance (monitoring engine, Web Console, API, Livestatus, NSCA, and database):

```bash
docker compose up -d
```

- **Web Console:** http://localhost:8085 (default local login: `admin` / `shinken-admin` — override with `SHINKEN_ADMIN_USER` / `SHINKEN_ADMIN_PASSWORD`)
- **API & Health:** http://localhost:8090 (`/healthz`, `/readyz`, `/metrics`)
- **Livestatus TCP:** `localhost:6557`
- **NSCA v3 Passive Receiver:** `localhost:5667`

To launch the full multi-node High Availability cluster instead:

```bash
docker compose --profile cluster up -d postgres arbiter arbiter-spare scheduler-1 scheduler-spare poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
```

### Option 3 — Kubernetes (Helm)

```bash
helm install shinken oci://ghcr.io/cepalle/shinken-go/charts/shinken-go \
  --namespace monitoring --create-namespace
```

You can also install from the bundled chart directory (`deploy/helm/shinken-go`). See the [online documentation](https://cepalle.github.io/shinken-go/docs.html#getting-started) for production secrets, TLS, Ingress, and external database options.

---

## Key Features

- **Root-Cause & Business Impact Analysis** — Distinguishes true root outages from downstream impacts using host `parents`, service dependencies, and `bp_rule` expressions (`&`, `|`, `!`, `N of: ...`, globs) to cut alert noise and escalate business criticality automatically.
- **All 4 Shinken Modulations** — Dynamically adjust monitoring behavior by timeperiod with `checkmodulation`, `resultmodulation`, `businessimpactmodulation`, and `macromodulation`.
- **Safe Declarative Triggers** — Transform check results, add metrics, or adjust business impact with simple declarative expressions — no arbitrary scripting required.
- **Flexible Alerting & Maintenance Windows** — Route notifications through multiple `notificationway` channels per contact (email, webhook, log) filtered by timeperiod and minimum business impact, and silence alerts for an individual on-call contact with Contact Downtimes.
- **Auto-Remediation Event Handlers** — Trigger built-in webhook/log actions or approved external scripts automatically on state transitions and recoveries.
- **Live Config Editor & 1-Click Rollback** — Edit `.cfg` files directly in the Web Console. Every save is validated before replacing active files, conflict-protected when multiple admins work together, diffed line by line, and reversible in one click.
- **Built-In Checks & Standard Protocols** — Ready to use without any plugin to install: web pages, JSON APIs, ports, DNS, certificates, ping, SNMP, NRPE, mail and SSH servers, Redis, databases and status pages, plus your resources at AWS, Google Cloud, OVHcloud, Azure, Scaleway, and Cloudflare. Also receives passive results over HTTP and encrypted NSCA (`:5667`), accepts 57 classic `nagios.cmd` commands, answers Livestatus queries (HTTP and TCP `:6557`), and discovers the machines of a network.
- **Automatic Metrics Rollups & Retention** — Keeps fine-grained recent metrics alongside automatic hourly rollups for fast multi-week/multi-month charts, with configurable retention periods for metrics, alert history, notifications, and audit logs.
- **SSO, Access Control & Encryption** — Local login with per-IP rate limiting, OIDC/OAuth2 Single Sign-On with group-to-role mapping, `admin` / `operator` / `viewer` roles, optional HTTPS and inter-node mTLS, and safe network restrictions for probes, webhooks, discovery, Livestatus, and NSCA.

---

## Built-In Monitoring Packs

Twelve ready-to-use packs are included and can be extended with custom packs via `--packs-dir`:

| Pack | Category | What It Monitors |
| --- | --- | --- |
| `linux` | OS | ICMP reachability, SSH TCP probe, NRPE CPU/memory/disk checks, port 22 discovery |
| `http` | Web | HTTP/HTTPS status & latency probes, TLS certificate expiry, high-latency trigger, port 80/443 discovery |
| `postgresql` | Database | Availability, connections, replication lag, long transactions (directly or through NRPE), port 5432 discovery |
| `redis` | Cache | Latency, connections, memory, persistence (directly or through NRPE), port 6379 discovery |
| `kubernetes` | Cloud | `/healthz`, `/readyz`, `/livez` HTTPS probes, API server TLS cert expiry, port 6443 discovery |
| `snmp-network` | Network | SNMPv2c uptime, interface & CPU checks, ICMP reachability, port 161 discovery |
| `cloud-aws` | Cloud | Account access, EC2 instances, RDS databases, CloudWatch metrics, and S3 buckets |
| `cloud-gcp` | Cloud | Google Cloud incidents, Compute Engine, Cloud SQL, Cloud Storage, and Cloud Monitoring metrics |
| `cloud-ovh` | Cloud | OVHcloud incidents, Public Cloud instances, managed databases and Kubernetes, dedicated servers, VPS, and domain expiry |
| `cloud-azure` | Cloud | Resource health, virtual machines, AKS clusters, and Azure Monitor metrics |
| `cloud-scaleway` | Cloud | Scaleway incidents, Instances, Managed Databases, and Kapsule clusters |
| `cloud-cloudflare` | Cloud | Cloudflare incidents, API token, zones, and Load Balancer pools |

```bash
shinken packs list
shinken packs install redis --config-dir ./configs/demo
```

The cloud packs read their credentials from environment variables: see [Cloud checks](https://cepalle.github.io/shinken-go/docs.html#cloud-checks).

---

## Nagios 3/4 & Shinken 2.x Compatibility

| Area | Supported Capabilities |
| --- | --- |
| **Config Files & Syntax** | `nagios.cfg`, `shinken.cfg`, multiple `resource_file=`, recursive `cfg_dir=`, `\` line continuations, brace-on-next-line syntax, `interval_length=60` scaling, `display_name`, `pager`, `initial_state`, plus 19 standard global directives |
| **Inheritance & Targeting** | Multi-template `register 0` / `use a,b`, additive `+` lists, `null` cancellations, nested `hostgroup_members` / `servicegroup_members` / `contactgroup_members` with cycle detection, wildcards (`web-*`, `db-?`, `!staging-*`), host-template service attachment, `duplicate_foreach` |
| **Timeperiods & Exceptions** | Exact dates (`2026-12-25`), calendar ranges, month-day ranges with year wrap-around, negative month-days (`february -1`), `day 1` / `day -1`, monthless nth weekdays (`monday 1`, `friday -1`), `/ N` skip intervals, DST-safe transitions, `00:00-00:00` disabled ranges |
| **Macros** | Standard macros (`$CONTACTPAGER$`, `$TIMET$`, `$HOSTDURATION$`/`$SERVICEDURATION$`, `$HOSTNOTES*$`, `$SERVICENOTES*$`, `$HOSTPERFDATA$`, `$SERVICEPERFDATA$`, `$LONG*OUTPUT$`, `$LAST*STATE*$`, `$HOSTDISPLAYNAME$`) and live on-demand macros (`$HOSTSTATE:other$`, `$SERVICESTATE:host:svc$`, `$_HOSTVAR:other$`, `$_SERVICEVAR:host:svc$`) |
| **Monitoring Engine** | `check_freshness` / `freshness_threshold`, `stalking_options`, `flap_detection_options`, `notification_options` (`f`/`u`/`r`), normal (`sticky=1`) and sticky (`sticky=2`) expiring acknowledgements, `bp_rule`, all 4 modulations, declarative triggers |
| **Plugins & Thresholds** | Standard Nagios range thresholds (`10`, `10:`, `~:10`, `10:20`, `@10:20`, floats, negatives), `check_http -e` status lists, `check_icmp`/`check_ping`, `check_snmp` (incl. `Counter64`), `check_nrpe` v2, and `U` perfdata values |
| **Protocols & Commands** | 57 classic `nagios.cmd` external commands, Livestatus LQL (`~~`, `!~~`, `=~`, `!=~`, `Negate:`, `StatsNegate:`, `Sort:`, `Offset:`, `Separators:`, `custom_variables`, `log`, `status`), binary NSCA v3 (`:5667`) with CIDR allowlist, optional TLS/mTLS & replay protection |
| **Zero-Loss Migration** | Automated config conversion (`shinken migrate-config`, Web Console importer, API) and idempotent import of `retention.dat`, `nagios.log` archives, and `perfdata.log` (`shinken import-legacy-data`) |

---

## Migrating from Nagios 3/4 or Shinken 2.x

### 1. Direct Drop-In Loading

Point Shinken-Go at a copy of your existing configuration directory, without converting a single file. `check-config` only reads it; `all-in-one` also writes there (Web Console changes and a `.shinken` directory):

```bash
shinken check-config --config-dir /path/to/legacy-config
cp -r /path/to/legacy-config /path/to/shinken-go-config
shinken all-in-one --config-dir /path/to/shinken-go-config --allow-external-plugins --plugin-dir /usr/lib/nagios/plugins
```

### 2. Automatic Conversion & Zero-Loss Data Import

Convert your legacy configuration into clean, modular `.cfg` files and import existing runtime state, acknowledgements, downtimes, comments, alert history, and performance metrics:

```bash
# Preview changes and warnings without writing files
shinken migrate-config --from /path/to/legacy-config --dry-run

# Write and validate the converted configuration
shinken migrate-config --from /path/to/legacy-config --to /path/to/shinken-go-config --convert-plugins=true

# Import runtime state, logs, and historical metrics (idempotent)
shinken import-legacy-data \
  --database-url "${SHINKEN_DATABASE_URL}" \
  --retention-file /path/to/retention.dat \
  --log-files /path/to/nagios.log,/path/to/archives \
  --perfdata-files /path/to/perfdata \
  --run-rollups=true
```

You can also upload or paste legacy `.cfg` files directly in **Web Console → Config & Validator → Legacy Auto-Converter & Importer** to preview the conversion, download the result, or apply it live with rollback history.

| Legacy Artifact | What Shinken-Go Does |
| --- | --- |
| `check_ping` / `check_icmp` | Converted to built-in ICMP/Ping check |
| `check_http` / `check_http -C` / `check_ssl_cert` | Converted to built-in HTTP or TLS expiry check (commands using `-k`/`--header` are preserved with a warning) |
| `check_tcp`, `check_dns`, `check_snmp`, `check_nrpe`, `check_dummy` | Converted to built-in native checks |
| `mail` / `sendmail` notification commands | Converted to built-in SMTP notifier |
| Custom plugin scripts | Preserved unchanged with a warning (run with `--allow-external-plugins --plugin-dir`) |
| Legacy modules (`livestatus`, `webui`, `nsca`, `graphite`, `ldap`, …) | Mapped cleanly in the report to built-in Shinken-Go features |
| `interval_length=60`, `normal_check_interval`, `retry_check_interval` | Normalized to explicit durations (`5m`, `1m`, `30m`) |
| `criticity`, `check_command bp_rule!...` | Normalized to `business_impact` and `bp_rule` |

---

## How It Works

Shinken-Go keeps Shinken's proven 6-role separation — running inside a single `all-in-one` process for simplicity, or distributed across multiple nodes for High Availability and horizontal scale:

```mermaid
flowchart LR
    Arb1["Arbiter\n(Config & Failover)"]
    Arb2["Arbiter Spare\n(Standby)"]
    S1["Scheduler\n(Checks, Rules & Impact)"]
    S2["Scheduler Spare\n(Standby)"]
    P["Pollers\n(Active Checks)"]
    R["Reactionner\n(Alerts & Remediation)"]
    Rv["Receiver\n(Passive, NSCA & nagios.cmd)"]
    B1["Broker 1\n(API, Live Events & Livestatus)"]
    B2["Broker 2\n(Active Peer)"]
    DB[("Database\n(State, History & Metrics)")]
    UI["NOC Web Console"]

    Arb1 <-->|Failover| Arb2
    Arb1 -->|Config & Dispatch| S1
    Arb1 -.->|Standby| S2
    P -->|Results| S1
    R -->|Alerts & Handlers| S1
    Rv -->|Passive & Commands| S1
    S1 -->|Updates| B1
    S2 -.->|Restore State| B1
    B1 <--> DB
    B2 <--> DB
    UI <-->|REST, Livestatus & SSE| B1
    UI -.->|Live Failover| B2
```

### When Something Breaks

Checks never stop because another part is down, and **an alert is never sent twice**: when Shinken-Go cannot tell whether an alert left, it reports it as *unconfirmed* instead of sending it again.

| What is down | Checks | Alerts | Web Console |
| --- | --- | --- | --- |
| **Database**, on a single server | Go on | Sent at once, and recorded on the local disk until the database is back | Unavailable, then catches up |
| **Database**, in a cluster | Go on | Held until the database is back: another node could send them too | Unavailable, then catches up |
| **Arbiter** | Go on with the last configuration | Sent | Works, without configuration changes |
| **Scheduler** | Its hosts go to the spare, or to the other Schedulers | Those it had not sent are sent by the new owner | Works |

- **Run one `all-in-one` per database.** To share the load or survive the loss of a server, use the separate roles: every Scheduler then needs `SHINKEN_DATABASE_URL`, which is where they agree on who sends what.
- **Configuration files** may be edited on disk or in the Web Console, even while Shinken-Go is stopped. Both sides are merged at startup. If the same file changed on both sides, the Web Console version wins and yours is saved in `.shinken/backup` in the configuration directory.
- **To be warned**, watch `shinken_ingest_lag_seconds` (how late the displayed data is), `shinken_alerts_held`, `shinken_alerts_unconfirmed_total`, and `shinken_database_up` on `/metrics`. Every daemon serves `/metrics` on its own port with `SHINKEN_METRICS_TOKEN`, even when the database is down. The Topology page shows the same warnings.

---

## Essential Configuration

Most settings can be passed as CLI flags or environment variables:

| Area | Common Variables |
| --- | --- |
| **Core & Auth** | `SHINKEN_DATABASE_URL`, `SHINKEN_DB_MAX_CONNS`, `SHINKEN_DB_MIN_CONNS`, `SHINKEN_DB_PGBOUNCER_TX_POOL`, `SHINKEN_CONFIG_DIR`, `SHINKEN_STATE_DIR`, `SHINKEN_PACKS_DIR`, `SHINKEN_ADMIN_USER`, `SHINKEN_ADMIN_PASSWORD`, `SHINKEN_JWT_SECRET`, `SHINKEN_RPC_TOKEN`, `SHINKEN_RPC_ROLE_TOKENS`, `SHINKEN_LOG_LEVEL` |
| **High Availability** | `SHINKEN_SPARE`, `SHINKEN_ARBITER_URLS`, `SHINKEN_REALM`, `SHINKEN_POLLER_WORKERS`, `SHINKEN_REACTIONNER_WORKERS`, `SHINKEN_READ_ONLY_CONFIG`, `SHINKEN_BROKER_MODULES`, `SHINKEN_BROKER_JSON_FILE_PATH` |
| **Security & TLS** | `SHINKEN_TRUSTED_PROXIES`, `SHINKEN_CORS_ORIGINS`, `SHINKEN_PROTECT_METRICS`, `SHINKEN_METRICS_TOKEN`, `SHINKEN_API_TLS_CERT`/`_KEY`, `SHINKEN_RPC_TLS_CERT`/`_KEY`/`_CA`, `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, `SHINKEN_DISCOVERY_ALLOWED_CIDRS` |
| **OIDC / OAuth2 SSO** | `SHINKEN_OIDC_ISSUER_URL`, `SHINKEN_OIDC_CLIENT_ID`, `SHINKEN_OIDC_CLIENT_SECRET`, `SHINKEN_OIDC_REDIRECT_URL`, `SHINKEN_OIDC_ADMIN_GROUPS`, `SHINKEN_OIDC_OPERATOR_GROUPS`, `SHINKEN_OIDC_DEFAULT_ROLE`, `SHINKEN_OIDC_DISPLAY_NAME` |
| **NSCA & Commands** | `SHINKEN_NSCA_ADDR`, `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION`, `SHINKEN_NSCA_ALLOWED_CIDRS`, `SHINKEN_NSCA_TLS_CERT`/`_KEY`/`_CA`, `SHINKEN_COMMAND_FILE`, `SHINKEN_LIVESTATUS_ADDR` |
| **Notifications & Plugins** | `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT`, `SHINKEN_SMTP_USER`, `SHINKEN_SMTP_PASSWORD`, `SHINKEN_SMTP_FROM`, `SHINKEN_NOTIFIER_ALLOWED_CIDRS`, `SHINKEN_ALLOW_EXTERNAL_PLUGINS`, `SHINKEN_PLUGIN_DIR`, `SHINKEN_CREDENTIALS_DIR` |
| **Retention & Rollups** | `SHINKEN_RETENTION_PERFDATA_DAYS` (`7`), `SHINKEN_RETENTION_ROLLUP_DAYS` (`90`), `SHINKEN_RETENTION_HISTORY_DAYS` (`90`), `SHINKEN_RETENTION_NOTIFICATION_DAYS` (`90`), `SHINKEN_RETENTION_COMMENTS_DAYS` (`90`), `SHINKEN_RETENTION_AUDIT_DAYS` (`365`), `SHINKEN_RETENTION_INTERVAL` (`1h`) |

For the complete reference of variables, CLI flags, API endpoints (OpenAPI 3.1), and deployment recipes, visit the **[Shinken-Go Documentation](https://cepalle.github.io/shinken-go/docs.html)**.

---

## Documentation, AI Skills & License

- **Online Documentation:** https://cepalle.github.io/shinken-go/docs.html
- **Pre-Compiled Releases & Checksums:** https://github.com/cepalle/shinken-go/releases
- **Downloadable AI Assistant Skills** (configuration, customization, zero-loss migration, HA operations, deployment & security): https://cepalle.github.io/shinken-go/skills.html
- **License:** GNU AGPL v3.0 or later — see [LICENSE](./LICENSE)
