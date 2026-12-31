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

- **Drop-In Nagios 3/4.5 & Shinken 2.x Compatibility** — Load existing `.cfg` (or `objects.cache`) monitoring topologies directly (templates, nested groups, wildcards, regex RE2, `service.parents`, date exceptions, Nagios 4.5 macros, threshold ranges, 165 external commands (`nagios.cmd`), 18-table Livestatus with `statehist` / Unix socket / `StatsGroupBy` / `AuthUser` / `COMMAND` / `Wait*` / `python3`, NSCA v2/v3 with real CFB8 AES-128, NRPE v2/v3/v4, `nagios.qh` Query Handler, JSON CGIs, `check_result_path`, `ws-arbiter`), convert them automatically, and import legacy state, logs, and metrics. `shinken check-config` tells which directives have no effect.
- **One Lightweight Binary & Pre-Compiled Releases** — Fast startup, low memory footprint, no runtime interpreter needed, and ready-to-run downloads for Linux, Windows, and macOS (`amd64` / `arm64`).
- **Built-In High Availability** — Run everything on a single server or deploy an active/spare cluster with automatic failover, preserved acknowledgements and downtimes, durable alert delivery, and graceful restarts.
- **Modern NOC Web Console** — Real-time status updates, root-cause and business-impact visualization, global search (`Ctrl+K`/`/`), NOC Wall Mode, bulk actions (recheck/ack/downtime), `hostgroup`/`servicegroup`/`realm` filters, Hostgroups/Servicegroups browser tabs, `/reports` (SLA/Availability `avail.cgi`, Alert Summary `summary.cgi`, Histogram `histogram.cgi`), `/downtimes` (global Downtimes/Comments/Acks), `trends.cgi`-style state timeline SVG, `date_format` selector (`us`/`euro`/`iso8601`/`strict-iso8601`), perfdata zoom & CSV exports (History/Problems/Hosts/Services/SLA), `hostescalations` view, live `.cfg` editor with safe validation, diff preview, 1-click rollback, and Apply-to-Config from Discovery.
- **Ready-to-Use Probes, Packs & Discovery** — Built-in checks (`http`, `tcp`, `dns`, `tls`, `icmp`, `snmp` v1/v2c, `nrpe`, `smtp`, `ssh`), 12 embedded monitoring packs, network discovery rules, and safe declarative triggers.
- **Enterprise Security by Default** — Role-based access control (`admin` / `operator` / `viewer`) with optional contact-scoped visibility (`contact_name`; a user of an `htpasswd` file is the contact of the same name, or sees nothing) and secret hiding for viewers, OIDC/OAuth2 SSO, HTTPS/mTLS transport encryption, CSRF protection, and isolated plugin execution.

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

# Validate a config directory (-v / --verify-config, -s scheduling summary)
shinken check-config -v -s --config-dir ./configs/demo
shinken objects-cache --config-dir ./configs/demo
shinken status-dat --database-url "${SHINKEN_DATABASE_URL}"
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
- **NSCA v2/v3 Passive Receiver:** `localhost:5667`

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
- **All 4 Shinken Modulations** — Dynamically adjust monitoring behavior by timeperiod with `checkmodulation` (incl. `check_interval`, `retry_interval`, `max_check_attempts`), `resultmodulation` (incl. `exit_codes_translate`, `critical_is_warning`), `businessimpactmodulation`, and `macromodulation`.
- **Safe Declarative Triggers** — Transform check results, add metrics, or adjust business impact with simple declarative expressions — no arbitrary scripting required.
- **Flexible Alerting & Maintenance Windows** — Route notifications through multiple `notificationway` channels per contact (email with `PLAIN`/`LOGIN` + `--html` multipart, webhook with custom `--header` + HMAC-SHA256 `--secret`, log) filtered by timeperiod and minimum business impact, and silence alerts for an individual on-call contact with Contact Downtimes.
- **Auto-Remediation Event Handlers** — Trigger built-in webhook/log actions or approved external scripts automatically on state transitions and recoveries.
- **Live Config Editor & 1-Click Rollback** — Edit `.cfg` files directly in the Web Console. Every save is validated before replacing active files, conflict-protected when multiple admins work together, diffed line by line, and reversible in one click.
- **Built-In Checks & Standard Protocols** — Ready to use without any plugin to install: web pages, JSON APIs, ports, DNS, certificates, ping, SNMPv1/v2c/v3 USM, NRPE v2/v3/v4, mail and SSH servers, Redis, databases and status pages, plus your resources at AWS, Google Cloud, OVHcloud, Azure, Scaleway, and Cloudflare. Also receives passive results over HTTP, `ws-arbiter` (`/push_check_result`, `/push_host_status`), Nagios 4 `check_result_path` spool files, and NSCA v2/v3 (`:5667`, XOR/CRC32 and opt-in Rijndael/AES-CFB8 modes `14`/`15`/`16`), accepts 165 external commands (`nagios.cmd`), serves Nagios 4 Query Handler (`--query-socket` / `SHINKEN_QUERY_SOCKET`), Nagios 4 JSON CGIs (`/cgi-bin/statusjson.cgi`, `objectjson.cgi`, `archivejson.cgi`), answers Livestatus queries (18 tables incl. `statehist` over HTTP, TCP `:6557`, or Unix socket `--livestatus-socket`), integrates natively with Linux systemd (`sd_notify` + `deploy/systemd/`), and discovers the machines of a network.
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
| `snmp-network` | Network | SNMPv1/v2c/v3 USM uptime, interface & CPU checks, ICMP reachability, port 161 discovery |
| `cloud-aws` | Cloud | Account access, EC2 instances, RDS databases, CloudWatch metrics, and S3 buckets |
| `cloud-gcp` | Cloud | Google Cloud incidents, Compute Engine, Cloud SQL, Cloud Storage, and Cloud Monitoring metrics |
| `cloud-ovh` | Cloud | OVHcloud incidents, Public Cloud instances, managed databases and Kubernetes, dedicated servers, VPS, and domain expiry |
| `cloud-azure` | Cloud | Resource health, virtual machines, AKS clusters, and Azure Monitor metrics |
| `cloud-scaleway` | Cloud | Scaleway incidents, Instances, Managed Databases, and Kapsule clusters |
| `cloud-cloudflare` | Cloud | Cloudflare incidents, API token, zones, and Load Balancer pools |

```bash
shinken packs list
shinken packs search redis
shinken packs info redis
shinken packs install redis --config-dir ./configs/demo
shinken packs uninstall redis --config-dir ./configs/demo
```

The cloud packs read their credentials from environment variables: see [Cloud checks](https://cepalle.github.io/shinken-go/docs.html#cloud-checks).

---

## Nagios 3/4 & Shinken 2.x Compatibility

| Area | Supported Capabilities |
| --- | --- |
| **Config Files & Syntax** | `nagios.cfg`, `shinken.cfg`, `objects.cache`, multiple `resource_file=`, recursive `cfg_dir=`, `\` line continuations, brace-on-next-line syntax, `interval_length=60` scaling, `display_name`, `pager`, `initial_state`, `service.parents`, `importance`/`hourly_value`, `minimum_importance`/`minimum_value`, `stalk_on` + uppercase `'N'`, `contact.address1..6`, `contact.retain_*`, `hostgroup`/`servicegroup` `notes`/`notes_url`/`action_url`, plus the global directives (`allow_empty_hostgroup_assignment`, `host_down_disable_service_checks`, `soft_state_dependencies`, `service_check_timeout_state`, `*_skip_check_*_status`, `use_timezone`, `date_format`, `keep_unknown_macros`, `admin_email`/`admin_pager`, freshness intervals, `log_rotation_method`, `log_*`, `retained_*_attribute_mask`, `use_retained_*`, …); those without effect are listed below |
| **Inheritance & Targeting** | Multi-template `register 0` / `use a,b`, additive `+` lists (incl. key-prefix `+dir` and cross-alias merging), `null` cancellations, nested `hostgroup_members` / `servicegroup_members` / `contactgroup_members` with cycle detection, glob wildcards (`web-*`, `db-?`, `!staging-*`) & RE2 regex (`use_regexp_matching`, `use_true_regexp_matching`), `serviceescalation` `service_description` expansion, `servicegroup_name` on deps/escalations, implicit host→service `notification_period`/`notification_interval` inheritance, host-template service attachment, `duplicate_foreach` |
| **Timeperiods & Exceptions** | Exact dates (`2026-12-25`), calendar ranges, month-day ranges with year wrap-around, negative month-days (`february -1`), `day 1` / `day -1`, weekdays of a month (`monday 1`, `friday -1 november`), ranges of all of them (`july 10 - 15`, `monday 1 - friday 2`, `tuesday 1 april - friday 2 may`), `/ N` skip intervals, exceptions without hours, `use_timezone` (UTC by default), DST-safe transitions, `00:00-00:00` disabled ranges |
| **Macros** | Standard Nagios 4.5 macros (`$ADMINEMAIL$`, `$ADMINPAGER$`, `$CONTACTPAGER$`, `$CONTACTADDRESS1..6$`, `$TIMET$`, `$HOSTDURATION$`/`$SERVICEDURATION$`, `$HOSTNOTES*$`, `$SERVICENOTES*$`, `$*GROUPNOTES*$`, `$*GROUPACTIONURL$`, `$HOSTPERFDATA$`, `$SERVICEPERFDATA$`, `$LONG*OUTPUT$`, `$LAST*STATE*$`, `$LAST*HARDSTATE*$`, `$HOSTDISPLAYNAME$`, `$*CHECKCOMMAND$`, `$*CHECKTYPE$`, `$SERVICEISVOLATILE$`, `$*PERCENTCHANGE$`, `$*EVENTID$`, `$LAST*EVENTID$`, `$*PROBLEMID$`, `$LAST*PROBLEMID$`, `$HOSTVALUE$`, `$SERVICEVALUE$`, `$*ACKAUTHORNAME/ALIAS$`, `$NOTIFICATIONAUTHORNAME/ALIAS$`, `$NOTIFICATIONNUMBER$`, `$PROCESSSTARTTIME$`, `$EVENTSTARTTIME$`), summary macros (`$TOTALHOSTSUP$`, `$TOTAL*UNHANDLED$`, etc.), live on-demand macros (`$HOSTSTATE:other$`, `$SERVICESTATE:host:svc$`, `$_HOSTVAR:other$`, `$_SERVICEVAR:host:svc$`, group aggregation `$SERVICESTATE:group:svc$`, `$ISVALIDTIME:<tp>$`, `$NEXTVALIDTIME:<tp>$`), `date_format`, `use_timezone`, `keep_unknown_macros`, `illegal_macro_output_chars`, and environment macros (`enable_environment_macros`: `NAGIOS_*`/`SHINKEN_*`) |
| **Monitoring Engine** | `service.parents`, `soft_state_dependencies`, `host_down_disable_service_checks`, `*_skip_check_*_status`, `service_check_timeout_state`, `minimum_importance` of contacts, dependencies (`execution_failure_criteria` or `_options`, `notification_failure_criteria` or `_options`), `check_freshness` / `freshness_threshold`, `stalking_options` (incl. `'N'`), `flap_detection_options`, `notification_options` (`f`/`u`/`r`), `FLAPPING_DISABLED`, normal (`sticky=1`) and sticky (`sticky=2`) expiring acknowledgements, custom-date downtimes, `bp_rule`, all 4 modulations (incl. `exit_codes_translate`, `critical_is_warning`, check interval overrides), declarative triggers (incl. `contains()`, `lower()`, `upper()`, `abs()`), `data_timeout`, `manage_sub_realms`, `SIGHUP` hot reload (Unix), native Linux systemd `sd_notify` (`READY=1`/`RELOADING=1`/`STOPPING=1`/`WATCHDOG=1`) |
| **Plugins & Thresholds** | Standard Nagios range thresholds (`10`, `10:`, `~:10`, `10:20`, `@10:20`, floats, negatives), `check_http` (`-r`/`-R`/`-P`/`-T`/`-a`/`-H`/`-I`/`--sni`/`-j`/`--header`/`-N`/`-f follow\|ok\|warning\|critical`/`-M`/`--invert-regex`/`-b`/`-v`/`-4`/`-6`, `-e` status lists), `check_tcp` (`-s`/`-e`/`-q`/`-S`/`-k`/`-m`/`-D`/`-4`/`-6`), `check_dns` (`-s`/`-q`/`-A`/`-t`/`-4`/`-6`), `check_smtp` (`-A`/`-U`/`-P`/`-C`/`-f`/`-D`/`-n`), `check_ssh` (`-r`/`-4`/`-6`/`-t`), `check_icmp`/`check_ping` (`-4`/`-6`/`-I`/`-s`/`-i`/`-m`), pure-Go `check_snmp` (multi-OID, `-P 1\|2c\|3`, `-u`, `--regex`/`--eregex`, `-m`, `-r` retries, USM `noAuthNoPriv`/`authNoPriv`/`authPriv`, `MD5`/`SHA`/`SHA256`, `AES`/`DES`, `-E`, `-n`, `Counter64`), `check_nrpe` v2/v3/v4 (variable payload up to 64 KiB, `-2`, `-3`, auto v3→v2 fallback), and `U` perfdata values |
| **Protocols & Commands** | 165 external commands (`nagios.cmd`, REST, Livestatus `COMMAND`), Livestatus LQL (18 tables incl. `statehist`, `pnpgraph_present`, `OutputFormat: python3`, `WaitObject`/`WaitTrigger`/`WaitCondition`/`WaitTimeout`, `StatsGroupBy`, `sum`/`min`/`max`/`avg`, `AuthUser`, `COMMAND`, `Localtime`, `wrapped_json`, `~~`, `!~~`, `=~`, `!=~`, `Negate:`, `StatsNegate:`, `Sort:`, `Offset:`, `Separators:`, `custom_variables`, Unix socket `--livestatus-socket`), Nagios 4 Query Handler (`--query-socket` / `SHINKEN_QUERY_SOCKET`: `@echo`, `@core`, `@wproc`, `@nerd`), Nagios 4 JSON CGIs (`/cgi-bin/statusjson.cgi`, `objectjson.cgi`, `archivejson.cgi`, plus `/nagios/cgi-bin/*`; `?query=help` lists the queries, an unknown query or selector is refused), passive ingestion via HTTP / `ws-arbiter` (`/push_check_result`, `/push_host_status`) / Nagios 4 `check_result_path` (incl. `max_check_result_file_age`), binary NSCA v2/v3 (`:5667`, modes `0`/`1`, true CFB8 for `EncryptRijndael128 = 14` compatible with `send_nsca`/`libmcrypt`; note `libmcrypt` rijndael-192/256 use 24B/32B blocks vs standard 16B AES, opt-in `--nsca-legacy-static-xor-iv`, CIDR allowlist, TLS >= 1.2 recommended & replay protection) |
| **Zero-Loss Migration** | Automated config conversion (`shinken migrate-config`, Web Console importer, API) and idempotent import of `retention.dat`, `nagios.log` archives, `perfdata.log`, Graphite Whisper (`--whisper-files`), and RRDtool XML (`--rrd-xml-files` from `rrdtool dump`) via `shinken import-legacy-data` |

### Known Limitations & Deliberate Adaptations

- **No multi-hop `satellitelinks`** or **inbound-free `passive` satellite mode** (Arbiters initiate RPC HTTP/mTLS connections directly).
- **Directives without effect**, accepted so that existing configurations load, and announced by `shinken check-config`: `min_workers` / `max_workers` / `processes_by_worker` and `max_concurrent_checks` (use `--workers`), `passive`, `manage_arbiters` and `max_check_age` of daemons, `auto_reschedule_checks`, `enable_predictive_*_dependency_checks`, `log_long_plugin_output`, and `escape_html_tags=0`.
- **No arbitrary Python `triggers.d` runtime** (replaced by the safe declarative trigger DSL with `contains()`, `lower()`, `upper()`, and `abs()`).
- **No NRPE ADH ciphers** (blocked by Go `crypto/tls` for security; use TLS >= 1.2 X.509, `-k`, or `-n`).
- **No raw binary RRD import** (convert with `rrdtool dump` and pass `--rrd-xml-files`; Graphite Whisper `.wsp` imports directly via `--whisper-files`).
- **No native LDAP / Active Directory auth module** (replaced by local DB RBAC, legacy `htpasswd` via `--htpasswd-file` / `SHINKEN_HTPASSWD_FILE`, and OIDC/OAuth2 SSO).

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
  --whisper-files /path/to/whisper \
  --rrd-xml-files /path/to/rrd-dumps \
  --run-rollups=true
```

You can also upload or paste legacy `.cfg` files directly in **Web Console → Config & Validator → Legacy Auto-Converter & Importer** to preview the conversion, download the result, or apply it live with rollback history.

| Legacy Artifact | What Shinken-Go Does |
| --- | --- |
| `check_ping` / `check_icmp` | Converted to built-in ICMP/Ping check |
| `check_http` / `check_http -C` / `check_ssl_cert` | Converted to built-in HTTP or TLS expiry check (legacy `-k` custom header is mapped to `--header` so it never collides with skip-TLS `-k`; `-r`/`-R`/`-P`/`-T`/`-a`/`-I`/`--sni`/`-j` are preserved) |
| `check_tcp`, `check_dns`, `check_smtp`, `check_ssh`, `check_snmp`, `check_nrpe`, `check_dummy` | Converted to built-in native checks (`check_dns -s/-q/-A`, `check_tcp -s/-e/-q/-S`, `check_smtp -A/-U/-P/-C`, `check_ssh -r`, and pure-Go `check_snmp -P 1\|2c\|3` incl. USM `-U`/`-L`/`-a`/`-A`/`-x`/`-X`/`-E`/`-n` are converted cleanly with no blocking warning) |
| `mail` / `sendmail` notification commands | Converted to built-in SMTP notifier |
| Custom plugin scripts | Preserved unchanged with a warning (run with `--allow-external-plugins --plugin-dir`) |
| Legacy modules (`livestatus`, `webui`, `nsca`, `status-dat`, `objects-cache`, `retention-dat`, `nagios-log`, `perfdata-file`, `syslog`, `graphite`, `ldap`, …) | Mapped cleanly in the report to built-in Shinken-Go features and 11 `SHINKEN_BROKER_MODULES` (`audit-log`, `json-file`, `status-dat`, `nagios-log`/`simple-log`, `perfdata-file`/`service-perfdata`/`host-perfdata`, `syslog`, `objects-cache`, `retention-dat`) |
| Global directives (`nagios.cfg` / `shinken.cfg`) | Global directives are written to `shinken.cfg` (obsolete path directives like `status_file`/`log_file` are omitted) |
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
| **Core & Auth** | `SHINKEN_DATABASE_URL`, `SHINKEN_DB_MAX_CONNS`, `SHINKEN_DB_MIN_CONNS`, `SHINKEN_DB_PGBOUNCER_TX_POOL`, `SHINKEN_CONFIG_DIR`, `SHINKEN_STATE_DIR`, `SHINKEN_PACKS_DIR`, `SHINKEN_ADMIN_USER`, `SHINKEN_ADMIN_PASSWORD`, `SHINKEN_HTPASSWD_FILE` (`--htpasswd-file`, bcrypt / `$apr1$` / `{SHA}`), `SHINKEN_HTPASSWD_DEFAULT_ROLE` (`--htpasswd-default-role`), `SHINKEN_JWT_SECRET`, `SHINKEN_RPC_TOKEN`, `SHINKEN_RPC_ROLE_TOKENS`, `SHINKEN_LOG_LEVEL` |
| **High Availability** | `SHINKEN_SPARE` (`--spare`), `SHINKEN_ARBITER_URLS`, `SHINKEN_REALM`, `--tags` / `--poller-tags` / `--reactionner-tags`, `--broker-realm-filter`, `SHINKEN_POLLER_WORKERS`, `SHINKEN_REACTIONNER_WORKERS`, `SHINKEN_READ_ONLY_CONFIG`, `SHINKEN_BROKER_MODULES` (11 built-ins: `audit-log`, `json-file`, `status-dat`, `nagios-log`/`simple-log`, `perfdata-file`/`service-perfdata`/`host-perfdata`, `syslog`, `objects-cache`, `retention-dat`), `SHINKEN_BROKER_JSON_FILE_PATH`, `SIGHUP` hot reload (Unix) |
| **Security & TLS** | `SHINKEN_TRUSTED_PROXIES`, `SHINKEN_CORS_ORIGINS`, `SHINKEN_PROTECT_METRICS`, `SHINKEN_METRICS_TOKEN`, `SHINKEN_API_TLS_CERT`/`_KEY`, `SHINKEN_RPC_TLS_CERT`/`_KEY`/`_CA`, `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, `SHINKEN_DISCOVERY_ALLOWED_CIDRS` |
| **OIDC / OAuth2 SSO** | `SHINKEN_OIDC_ISSUER_URL`, `SHINKEN_OIDC_CLIENT_ID`, `SHINKEN_OIDC_CLIENT_SECRET`, `SHINKEN_OIDC_REDIRECT_URL`, `SHINKEN_OIDC_ADMIN_GROUPS`, `SHINKEN_OIDC_OPERATOR_GROUPS`, `SHINKEN_OIDC_DEFAULT_ROLE`, `SHINKEN_OIDC_DISPLAY_NAME` |
| **NSCA & Commands** | `SHINKEN_NSCA_ADDR`, `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION`, `--nsca-legacy-static-xor-iv`, `SHINKEN_NSCA_ALLOWED_CIDRS`, `SHINKEN_NSCA_TLS_CERT`/`_KEY`/`_CA`, `SHINKEN_COMMAND_FILE`, `SHINKEN_QUERY_SOCKET` (`--query-socket`), `--check-result-path`, `SHINKEN_LIVESTATUS_ADDR`, `--livestatus-socket` |
| **Notifications & Plugins** | `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT`, `SHINKEN_SMTP_USER`, `SHINKEN_SMTP_PASSWORD`, `SHINKEN_SMTP_FROM`, `SHINKEN_NOTIFIER_ALLOWED_CIDRS`, `SHINKEN_ALLOW_EXTERNAL_PLUGINS`, `SHINKEN_PLUGIN_DIR`, `SHINKEN_CREDENTIALS_DIR` |
| **Retention & Rollups** | `SHINKEN_RETENTION_PERFDATA_DAYS` (`7`, `1` in memory), `SHINKEN_RETENTION_ROLLUP_DAYS` (`90`, `7` in memory), `SHINKEN_RETENTION_HISTORY_DAYS` (`90`, `7` in memory), `SHINKEN_RETENTION_NOTIFICATION_DAYS` (`90`, `7` in memory), `SHINKEN_RETENTION_COMMENTS_DAYS` (`90`, `7` in memory), `SHINKEN_RETENTION_AUDIT_DAYS` (`365`, `30` in memory), `--retention-output-dict-days`, `SHINKEN_RETENTION_INTERVAL` (`1h`) |
| **In-Memory Store Caps** | When `SHINKEN_DATABASE_URL` is empty: `SHINKEN_MEMORY_AUTO_SCALE` (`true`, scales unset defaults proportionally when `GOMEMLIMIT` < 1 GiB), `SHINKEN_MEMORY_MAX_PERFDATA_POINTS` (`500000`), `SHINKEN_MEMORY_MAX_HOURLY_BUCKETS` (`250000`), `SHINKEN_MEMORY_MAX_HISTORY_ROWS` (`50000`), `SHINKEN_MEMORY_MAX_NOTIFICATION_ROWS` (`50000`), `SHINKEN_MEMORY_MAX_AUDIT_ROWS` (`50000`), `SHINKEN_MEMORY_MAX_OUTBOX_ROWS` (`20000`), `SHINKEN_MEMORY_MAX_SNAPSHOTS` (`32`), `SHINKEN_MEMORY_MAX_CONFIG_REVISIONS` (`200`), `SHINKEN_MEMORY_MAX_DISCOVERY_RUNS` (`50`) (`0`=default, `-1`=unlimited) |

For the complete reference of variables, CLI flags, API endpoints (OpenAPI 3.1), and deployment recipes, visit the **[Shinken-Go Documentation](https://cepalle.github.io/shinken-go/docs.html)**.

---

## Documentation, AI Skills & License

- **Online Documentation:** https://cepalle.github.io/shinken-go/docs.html
- **Pre-Compiled Releases & Checksums:** https://github.com/cepalle/shinken-go/releases
- **Downloadable AI Assistant Skills** (configuration, customization, zero-loss migration, HA operations, deployment & security): https://cepalle.github.io/shinken-go/skills.html
- **License:** GNU AGPL v3.0 or later — see [LICENSE](./LICENSE)
