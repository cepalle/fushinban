# Legacy Shinken 2.x / Nagios 3/4 → Shinken-Go Mapping Guide

## 1. Configuration Entrypoints & Syntax

| Legacy Feature | Native Drop-In Support | Auto-Migration (`shinken migrate-config`) |
| --- | --- | --- |
| `shinken.cfg` / `nagios.cfg` | Supported directly | Emits clean `shinken.cfg` + modular `.cfg` files + `cfg_dir=packs` |
| `resource_file=resource.cfg` (`$USERn$`) | Loaded automatically | Inlines `$USERn$` cleanly at top of `shinken.cfg` |
| `interval_length=60` | Scales numeric intervals automatically | Converts to explicit Go durations (`5m`, `1m`, `30m`) |
| `\` line continuations & `define host\n{` | Parsed natively | Formatted cleanly onto single canonical directives |
| `host_name <host-template>` on services | Expands transitively onto matching hosts | Preserved & validated cleanly |
| `duplicate_foreach _MACRO` | Expands `$KEY$`, `$VALUE$`, `$VALUE1$`, `$VALUE2$` | Preserved & validated cleanly |
| `check_command bp_rule!<expr>` | Auto-extracted into `Service.BPRule` | Rewritten to canonical `bp_rule <expr>` |
| `criticity` / `criticity_modulations` | Supported directly | Renamed to `business_impact` / `business_impact_modulations` |
| `normal_check_interval` / `retry_check_interval` | Supported directly | Renamed to `check_interval` / `retry_interval` |
| `hostgroups` ↔ `hostgroup_name`, `contactgroups` ↔ `contact_groups`, `service_groups` ↔ `servicegroups` | Accepted interchangeably | Normalized to canonical directive per object type |
| Nagios holiday exceptions (`january 1`, `monday 1 september`, `2026-12-25`) | Parsed natively | Preserved cleanly |

## 2. Standard Nagios Plugins → Pure-Go Built-Ins

| Legacy Binary | Pure-Go Equivalent | Notes |
| --- | --- | --- |
| `check_ping` / `check_icmp` | `builtin://check_icmp` | Maps `check_ping -p <count>` → `-n <count>`; automatic TCP fallback when unprivileged |
| `check_http` | `builtin://check_http` | Supports `-H`, `-I`, `--sni`, `-u`, `-p`, `-j`, `-P`, `-T`, `-a`, `-e`, `-s`, `-r`, `-R`, `-w`, `-c`, `-S`, `--header` (rewrites legacy `-k` custom header to `--header`) |
| `check_http -C <w>[,<c>]` / `check_ssl_cert` | `builtin://check_tls` | Measures certificate expiry in days |
| `check_tcp` | `builtin://check_tcp` | Supports `-H`, `-p`, `-s`, `-e`, `-q`, `-S`, `-k`, `-w`, `-c` |
| `check_dns` | `builtin://check_dns` | Supports `-H`, `-a`, `-s`, `-q` (`A`/`AAAA`/`MX`/`TXT`/`SRV`/`CNAME`/`PTR`), `-A` |
| `check_smtp` | `builtin://check_smtp` | Supports `-H`, `-p`, `-S` (`--starttls`), `-A`, `-U`, `-P`, `-C`, `-e`, `-w`, `-c` |
| `check_ssh` | `builtin://check_ssh` | Supports `-H`, `-p`, `-e`, `-r`, `-w`, `-c` |
| `check_snmp` | `builtin://check_snmp` | Pure-Go SNMPv1/v2c/v3 USM UDP/BER (`-P 1\|2c\|3`, `-H`, `-p`, `-C`, `-U`, `-L noAuthNoPriv\|authNoPriv\|authPriv`, `-a MD5\|SHA\|SHA256`, `-A`, `-x AES\|DES`, `-X`, `-E`, `-n`, `-o`, `-w`, `-c`, `-s`, `-l`, `-r`) |
| `check_nrpe` | `builtin://check_nrpe` | Pure-Go binary NRPE v2/v3/v4 TCP/TLS >= 1.2 (variable payload up to 64 KiB, `-2`, `-3`, auto v3→v2 fallback, `-H`, `-p`, `-c`, `-a`, `-n`, `-S`, `-k`) |
| `check_dummy` | `builtin://check_dummy` | Literal exit code & output |
| `printf ... \| mail / sendmail` | `builtin://notify_smtp` | Configure `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT`, `SHINKEN_SMTP_FROM` (`PLAIN`/`LOGIN`, optional `--html`) |
| Custom scripts (`check_oracle.sh`, etc.) | Preserved unchanged | Stage inside `--plugin-dir` and enable `--allow-external-plugins` |

## 3. Legacy Shinken Python Modules → Native Shinken-Go Features

| Legacy `define module` | Shinken-Go Native Replacement |
| --- | --- |
| `livestatus` | Built-in Broker HTTP `POST /api/v1/livestatus`, TCP `:6557` (`--livestatus-addr`), or Unix socket (`--livestatus-socket`) — 18 tables incl. `statehist`, `python3`, `Wait*` |
| `webui` / `webui2` / `thruk` | Built-in NOC Web Console (`web` container `:8085`) |
| `pickle-retention-file` / `sqlitedb` / `mongodb` | Built-in persistent state + Scheduler retention hydration (`POST /rpc/retention`) |
| `nsca` / `nsca_server` | Built-in Receiver binary NSCA v2/v3 server (`--nsca-addr :5667`, `SHINKEN_NSCA_PASSWORD`, modes `0`/`1` + opt-in Rijndael/AES-CFB `14`/`15`/`16`, optional `--nsca-legacy-static-xor-iv`, TLS >= 1.2 recommended) |
| `named-pipe` / `commandfile` | Built-in Receiver `--command-file` watcher + `POST /api/v1/commands/raw` (165 external commands) + `--check-result-path` spool + `SHINKEN_QUERY_SOCKET` (`nagios.qh`) |
| `ws-arbiter` | Built-in Receiver `POST /push_check_result` & `POST /push_host_status` |
| `graphite` / `influxdb` / `npcdmod` / `pnp` | Built-in `perfdata_points` + `perfdata_hourly` rollups + Prometheus `/metrics` + `perfdata-file` / `service-perfdata` / `host-perfdata` Broker modules |
| `status-dat` / `objects-cache` / `retention-dat` / `nagios-log` / `simple-log` / `syslog` | Built-in Broker modules via `SHINKEN_BROKER_MODULES` (11 built-ins: `status-dat`, `objects-cache`, `retention-dat`, `nagios-log`/`simple-log`, `perfdata-file`/`service-perfdata`/`host-perfdata`, `syslog`, `audit-log`, `json-file`) |
| `ldap` / `active-directory-ui` / `auth-cfg-password` / `auth-htpasswd` | Built-in JWT/RBAC Users CRUD (with optional `contact_name` scoping), legacy `htpasswd` (`SHINKEN_HTPASSWD_FILE` / `--htpasswd-file`), and OIDC/OAuth2 SSO (`SHINKEN_OIDC_*`) |

## 4. Legacy Runtime & Historical Data Sources (`shinken import-legacy-data`)

| Legacy File / Directory | Shinken-Go Target Tables |
| --- | --- |
| `retention.dat` / `status.dat` (`host`/`hoststatus`, `service`/`servicestatus`) | `host_states`, `service_states`, `acknowledgements` |
| `retention.dat` / `status.dat` (`hostdowntime`, `servicedowntime`, `contactdowntime`) | `downtimes`, `contact_downtimes` |
| `retention.dat` / `status.dat` (`hostcomment`, `servicecomment`) | `comments` |
| `nagios.log`, `shinken.log`, `archives/*.log` (`HOST/SERVICE ALERT`, `HOST/SERVICE NOTIFICATION`) | `state_history`, `notifications` |
| `perfdata.log` / spool dir (`DATATYPE::SERVICEPERFDATA` / `HOSTPERFDATA`) | `perfdata_points` + automatic `perfdata_hourly` rollups |
| Graphite Whisper (`.wsp`) via `--whisper-files` | `perfdata_points` + automatic `perfdata_hourly` rollups (pure Go, idempotent) |
| RRDtool XML dumps (`rrdtool dump` → `.xml`) via `--rrd-xml-files` | `perfdata_points` + automatic `perfdata_hourly` rollups (pure Go, idempotent) |
