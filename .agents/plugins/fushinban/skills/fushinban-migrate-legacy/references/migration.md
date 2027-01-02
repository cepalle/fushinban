<!-- Copy of docs/en/migration.md. Change that file, then run: node site/scripts/references.mjs -->

# Migrate

Move from Nagios 3/4 or Shinken 2.x without touching the original installation. It keeps running until you decide to switch, and you can go back to it at any time.

## Choose your migration path

| Coming from | Loads directly | Automated conversion | Watch out for | Start here |
| --- | --- | --- | --- | --- |
| Nagios 3 / 4 | `nagios.cfg`, objects, templates, macros, `cgi.cfg`, `nagios.cmd` | Standard plugins to `builtin://`, explicit intervals | Allow custom plugins (`--plugin-dir`); C `broker_module` replaced by Livestatus / files | [Try your files first](#try-your-files-first) |
| Shinken 2.x (Python) | `shinken.cfg`, realms, `bp_rule`, modulations, `duplicate_foreach`, `business_impact` | `criticity` to `business_impact`, intervals, plugins | Rewrite Python `triggers.d` as [triggers](https://cepalle.github.io/fushinban/docs/extend/#triggers); export `pickle-retention-file` to `retention.dat` | [The steps](#the-steps) |
| Centreon / Icinga 1 | Exported Nagios-syntax `.cfg` objects, `keep_unknown_macros` | Same as Nagios 3/4 via `migrate-config` | Export object `.cfg` files from Centreon/Icinga first; skip Icinga 2 DSL files | [Try your files first](#try-your-files-first) |
| Shinken-Go | Existing database and alert ledger stay intact | `migrate-config` renames `fushinban_*` directives | Stop Shinken-Go on every server first; rename `SHINKEN_*` env vars to `FUSHINBAN_*` | [Coming from Shinken-Go](#coming-from-shinken-go) |

## Try your files first

Point `check-config` at your current directory. It reads the files and writes nothing:

```bash
fushinban check-config -s --config-dir /etc/nagios
```

The number of hosts and services must be the one you expect. Errors and warnings name the lines to look at. What is supported is listed in [compatibility](./compatibility.md).

Never start `all-in-one` or `arbiter` on the original directory: they write there. Use a copy, or the converted directory.

## Intervals

Nagios counts `check_interval 5` in minutes. Fushinban does the same when it recognizes files written for Nagios or Shinken: a main file named `nagios.cfg`, a `define module`, or settings such as `modules_dir`. A warning then says so. To remove any doubt, add this line to the main file:

```cfg
interval_length=60
```

Without this line, and when nothing tells where the files come from, a number without a unit counts in seconds, with a warning too. `check-config -s` shows the resulting intervals. `migrate-config` handles this for you, and writes `5m`.

## The steps

### 1. Back up

Keep a dated copy of the configuration, the states, the logs and the measurements, and work on that copy.

```bash
BACKUP="/var/backups/fushinban-migration-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -p "$BACKUP"
cp -Rp /etc/nagios "$BACKUP/config"
cp -Rp /var/lib/nagios "$BACKUP/state"
cp -Rp /var/log/nagios "$BACKUP/logs"
```

Directories change from one system to another. A Shinken installation usually has `/etc/shinken`, `/var/lib/shinken` and `/var/log/shinken`.

### 2. Convert

Converting is optional, but gives cleaner files and replaces the usual plugins with built-in checks.

```bash
fushinban migrate-config --from "$BACKUP/config" --dry-run
fushinban migrate-config --from "$BACKUP/config" --to /etc/fushinban
fushinban check-config -s --config-dir /etc/fushinban
```

Compare the number of hosts, services, contacts and commands with the first check: they must be the same. Add `--convert-plugins=false` to keep your plugin commands, and `--target-mode=cluster` to keep the daemon definitions.

Small configurations can also be converted in the Web Console, on the *Config & Validator* page.

### 3. Import the past

States, acknowledgements, downtimes, comments, alert history and measurements go into the new database. Do it before the first start, so that the Schedulers find them.

```bash
export FUSHINBAN_DATABASE_URL="postgres://fushinban:password@db.internal:5432/fushinban?sslmode=require"
fushinban migrate
fushinban import-legacy-data \
  --retention-file "$BACKUP/state/retention.dat" \
  --log-files "$BACKUP/logs/nagios.log,$BACKUP/logs/archives" \
  --perfdata-files "$BACKUP/state/perfdata" \
  --dry-run
```

`--dry-run` counts without writing. Run the same command without it to import. Importing twice does not create duplicates.

| Source | Option | What is imported |
| --- | --- | --- |
| `retention.dat`, `status.dat` | `--retention-file` | States, acknowledgements, downtimes, comments |
| `nagios.log`, `shinken.log` and archives | `--log-files` | Alert and notification history |
| Performance data files | `--perfdata-files` | Measurements |
| Graphite Whisper (`.wsp`) | `--whisper-files` | Measurements |
| RRDtool, exported with `rrdtool dump` | `--rrd-xml-files` | Measurements |

Shinken's `pickle-retention-file` format cannot be read. Export the states to `retention.dat` or `status.dat` while the old installation still runs.

Give the database address in `FUSHINBAN_DATABASE_URL` rather than on the command line, where other users of the server could read the password.

### 4. Run both side by side

Start Fushinban on the new directory, with its notification commands set to `builtin://notify_log`: alerts are written to the log instead of being sent. The two installations do not know each other, so both would send every alert.

Compare for a few days: number of hosts and services, open problems, acknowledgements, maintenance windows.

### 5. Switch

1. Stop the notifications of the old installation.
2. Put the real notification commands in Fushinban, and reload.
3. Move the NSCA senders and the Livestatus clients to the new address.
4. Stop the old installation. Keep its files for a month.

To go back, stop Fushinban and start the old service: nothing was changed there.

### Cutover and rollback checklist

- [ ] Dated backup of configuration, states, logs, measurements and plugins stored off-host with checksums.
- [ ] `fushinban check-config -s --config-dir /etc/fushinban` reports zero errors and matches host, service, contact, command and interval counts.
- [ ] Legacy states, acknowledgements, downtimes, history and perfdata imported with `fushinban import-legacy-data` and spot-checked in the Web Console.
- [ ] Side-by-side shadow run completed with `builtin://notify_log`; open root problems match the legacy system.
- [ ] Notifications disabled on the legacy engine before enabling real notification commands in Fushinban.
- [ ] NSCA senders, SNMP trap targets, Livestatus clients (Thruk/NagVis) and webhook consumers repointed and verified.
- [ ] Rollback plan verified: stop Fushinban, re-enable notifications and start the untouched legacy service if needed; keep legacy files for 30 days.

## What the conversion changes

| Before | After |
| --- | --- |
| `check_http`, `check_tcp`, `check_dns`, `check_smtp`, `check_ssh`, `check_snmp`, `check_nrpe`, `check_dummy` | The built-in check of the same name |
| `check_ping`, `check_icmp` | `builtin://check_icmp` |
| `check_http -C`, `check_ssl_cert` | `builtin://check_tls` |
| `check_http -k "Header: value"` | `--header`, because `-k` means "ignore the certificate" here |
| Alerts sent with `mail` or `sendmail` | `builtin://notify_smtp` |
| Your own plugins | Kept, with a reminder to [allow them](https://cepalle.github.io/fushinban/docs/checks/#your-own-plugins) |
| `normal_check_interval`, `retry_check_interval` | `check_interval`, `retry_interval`, in explicit durations |
| `criticity` | `business_impact` |
| `resource_file` | `$USERn$` macros in `shinken.cfg` |

## What replaces the Shinken modules

| Module | Replacement |
| --- | --- |
| `livestatus` | [Livestatus](https://cepalle.github.io/fushinban/docs/integrations/#livestatus), built in |
| `webui`, `webui2` | The Web Console |
| `pickle-retention-file`, `mongodb`, `sqlitedb`, `ndodb-mysql`, `ndodb-oracle`, `merlindb` | The [database](https://cepalle.github.io/fushinban/docs/storage/#choose-the-database): PostgreSQL, MySQL, MariaDB, MongoDB, Oracle or SQLite. Its tables are new: `fushinban migrate` creates them |
| `redis-retention`, `memcache-retention`, `couchdb` | One of these databases: [why](https://cepalle.github.io/fushinban/docs/storage/#choose-the-database) |
| `nsca`, `named-pipe`, `ws-arbiter` | [Passive results](https://cepalle.github.io/fushinban/docs/integrations/#passive-results) |
| `graphite`, `influxdb` | [Broker modules](https://cepalle.github.io/fushinban/docs/integrations/#graphite-and-influxdb) of the same name |
| `npcdmod`, `pnp` | Built-in charts, `/metrics`, and [performance data files](https://cepalle.github.io/fushinban/docs/integrations/#files-for-other-tools) |
| `status-dat`, `objects-cache`, `retention-dat`, `nagios-log`, `simple-log`, `syslog` | [Broker modules](https://cepalle.github.io/fushinban/docs/integrations/#files-for-other-tools) of the same name |
| `auth-htpasswd` | `--htpasswd-file` |
| `ldap`, `active-directory-ui`, `auth-cfg-password` | Local accounts, or [single sign-on](https://cepalle.github.io/fushinban/docs/security/#single-sign-on) |
| `triggers.d` in Python | [Triggers](https://cepalle.github.io/fushinban/docs/extend/#triggers), to rewrite by hand |

## Scripts

`zero-loss-migrate.sh` (Linux and macOS) and `zero-loss-migrate.ps1` (Windows) run steps 1 to 3, and stop if a count differs. They come with the [migration skill](https://cepalle.github.io/fushinban/skills/).

## Coming from Shinken-Go

Fushinban is the new name of Shinken-Go. Your database and the record of the alerts already sent are kept. The rest has to be renamed: a name of Shinken or Nagios is now only accepted for what Shinken or Nagios do with it.

1. Stop Shinken-Go on **every** server. Roles of the two versions refuse each other, and two engines at once would both send alerts.
2. Rename the variables. Fushinban names at startup those that are left, and does not start if the one of the database or of the state directory is among them.
3. Convert the configuration, and check it. `migrate-config` renames the directives below; `check-config` names those that are left.
4. Start Fushinban.

```bash
fushinban migrate-config --from /etc/shinken --to /etc/fushinban --convert-plugins=false --target-mode=cluster
fushinban check-config --config-dir /etc/fushinban
```

If you keep the same directory instead, rename the directives by hand, with the help of `check-config`.

| What changed | Before | Now | If you change nothing |
| --- | --- | --- | --- |
| Variables | `SHINKEN_*` | `FUSHINBAN_*` | The old names are not read |
| Binary | `shinken` | `fushinban` | Change your scripts and your units |
| Images | `ghcr.io/cepalle/shinken-go` | `ghcr.io/cepalle/fushinban` | The old images get no new version |
| Metrics | `shinken_*` | `fushinban_*` | Change your dashboards and alerts |
| Signature of webhooks | `X-Shinken-Signature-256` | `X-Fushinban-Signature-256` | Change the receivers that check it |
| Headers between roles | `X-Shinken-*` | `X-Fushinban-*` | Upgrade all the servers together |
| State directory, in that of the configuration | `.shinken` | `.fushinban` | The old one is used when it exists |
| Demonstration password | `shinken-admin` | `fushinban-admin` | Both are refused outside `--dev-mode` |
| Subject of mails, name in syslog | `Shinken` | `Fushinban` | Change the filters that look for it |

Directives and objects that neither Nagios nor Shinken has:

| Before | Now |
| --- | --- |
| `sla_target`, `sla_window`, `sla_period`, `sla_warning_margin`, `check_timeout`, `triggers` | The same, after [`fushinban_`](./compatibility.md#names-of-fushinban) |
| `check_interval`, `retry_interval`, `max_check_attempts` of a `checkmodulation` | The same, after `fushinban_` |
| `critical_is_warning`, `exit_codes_translate` of a `resultmodulation` | The same, after `fushinban_` |
| `matches_*`, `host_pattern`, `host_template`, `add_host_groups`, `add_services` of a `discoveryrule` | The same, after `fushinban_` |
| `define trigger`, `define snmptrap`, `define source` | `define fushinban_trigger`, `define fushinban_snmptrap`, `define fushinban_source` |
| `bp_rule ...` | `check_command bp_rule!...` |
| `check_modulations`, `result_modulations`, `macro_modulations`, `criticity_modulations` | `checkmodulations`, `resultmodulations`, `macromodulations`, `business_impact_modulations` |
| `contactgroups`, except on a contact | `contact_groups` |
| `hostgroup_name` on a host | `hostgroups` |
| `stalk_on`, `obsess_over`, `process_performance_data` on an object | `stalking_options`, `obsess_over_host` or `obsess_over_service`, `process_perf_data` |
| `businessimpactmodulation_name` | `business_impact_modulation_name` |
| `poller_tag`, `reactionner_tag` of a daemon | `poller_tags`, `reactionner_tags` |
| `realm` on a service | Nothing: a service is in the realm of its host |
| `$HOSTVALUE$`, `$SERVICEVALUE$`, `$HOSTLASTCHECK$`, `$SERVICELASTCHECK$` | `$HOSTIMPORTANCE$`, `$SERVICEIMPORTANCE$`, `$LASTHOSTCHECK$`, `$LASTSERVICECHECK$` |
| `$LASTHOSTHARDSTATE$`, `$LASTSERVICEHARDSTATE$`, and with `ID` | Nothing |

Everyone has to sign in to the Web Console again, once. What holds data keeps its name: the `shinken_` prefix of the tables, and the volumes of Docker Compose.

**systemd.** Your units still work with the new binary: change the path in `ExecStart` and the names of the variables, and keep the directories. To use the units of Fushinban instead, stop and disable the old one first, then move `/etc/shinken` to `/etc/fushinban` and `/var/lib/shinken` to `/var/lib/fushinban`, and give them to the `fushinban` user.

**Docker Compose.** Stop the old containers before you update the files: the old engine and the new one would both send alerts. The volumes stay. Keep the same directory, or set `COMPOSE_PROJECT_NAME` to its former name, because Compose names the volumes after it.

```bash
docker compose --profile cluster down
git pull
docker compose up -d --build --remove-orphans
```

**Kubernetes.** Keep the former name of the resources. Without it, the chart creates new ones, with an empty database. Files that you mount under `/etc/shinken` go under `/etc/fushinban`.

```bash
helm upgrade my-release oci://ghcr.io/cepalle/fushinban/charts/fushinban --reset-then-reuse-values \
  --set nameOverride=shinken-go
```
