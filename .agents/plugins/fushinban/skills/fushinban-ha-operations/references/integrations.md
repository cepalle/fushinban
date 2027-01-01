<!-- Copy of docs/en/integrations.md. Change that file, then run: node site/scripts/references.mjs -->

# Integrations

Connect the tools you already use: dashboards that read Livestatus, senders of passive results, scripts, and files that other programs expect.

## Livestatus

Thruk, NagVis and other tools can read Fushinban as if it were Nagios. The Broker, or `all-in-one`, serves 18 tables.

| Access | Setting | Rights |
| --- | --- | --- |
| Unix socket | `--livestatus-socket` | Everything, commands included. Protect the file |
| TCP | `--livestatus-addr`, by default `127.0.0.1:6557` | Those of `FUSHINBAN_LIVESTATUS_ROLE`, by default `viewer` |
| HTTP | `POST /api/v1/livestatus` | Those of the account |

- `viewer` reads the states and the outputs, without the secrets they may contain. Check commands and custom variables are hidden. This is enough for NagVis.
- `operator` also sends commands, such as an acknowledgement from Thruk.
- `admin` reads everything.

Over TCP, everyone who can connect has this role. Fushinban refuses `operator` and `admin` on the network without a list of allowed networks or client certificates.

```text
GET services
Columns: host_name description state plugin_output
Filter: state = 2
OutputFormat: json
```

- To listen on another address than the loopback, list the allowed networks in `FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS`, or require client certificates with `FUSHINBAN_LIVESTATUS_TLS_CA`.
- `AuthUser` limits the answer to what a contact looks after.
- `WaitTrigger`, `WaitCondition`, `StatsGroupBy` and the formats `json`, `python`, `python3`, `csv` and `wrapped_json` are supported.
- A query that would read too many rows is refused: 100,000 for a Broker that may use 1 GiB, and more in proportion. If it happens, give the Broker more memory, or add a filter, on a group for example. See [limits](./scaling.md#known-limits).

## Passive results

Other programs can send results instead of being checked. The Receiver, or `all-in-one`, accepts them in several ways:

| Way | How to enable it |
| --- | --- |
| HTTP API | Always on: `POST /api/v1/passive` |
| `ws-arbiter` of Shinken | Always on: `POST /push_check_result`, `POST /push_host_status` |
| NSCA v2 and v3 | `--nsca-addr`, by default `127.0.0.1:5667` |
| Command file (`nagios.cmd`) | `--command-file /var/run/fushinban/nagios.cmd` |
| Result directory of Nagios 4 | `--check-result-path` |
| SNMP traps v1, v2c and v3 | `--snmp-trap-addr`: see [SNMP traps](#snmp-traps) |

### NSCA

Set `FUSHINBAN_NSCA_PASSWORD`, and the same method as in `send_nsca.cfg` with `FUSHINBAN_NSCA_ENCRYPTION`:

| Value | Method |
| --- | --- |
| `0` | None |
| `1` | XOR, the default when there is a password. It hides, but does not protect |
| `14`, `15`, `16` | Rijndael (AES). Use `14` with `send_nsca` |

To listen on the network, use TLS (`FUSHINBAN_NSCA_TLS_CERT` and `FUSHINBAN_NSCA_TLS_KEY`), or accept plain traffic with `FUSHINBAN_ALLOW_INSECURE_NSCA=true` and limit the senders with `FUSHINBAN_NSCA_ALLOWED_CIDRS`.

### SNMP traps

A device can tell by itself that something happened. Choose where to listen, and who to believe:

```bash
FUSHINBAN_SNMP_TRAP_ADDR=:162
FUSHINBAN_SNMP_TRAP_COMMUNITY=my-community
FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS=10.0.0.0/8
```

Then say, in the configuration, what each trap means:

```cfg
define fushinban_snmptrap {
    snmptrap_name       link-down
    trap_oid            1.3.6.1.6.3.1.1.5.3
    service_description Network
    state               critical
    output              Port $1 is down
}
define fushinban_snmptrap {
    snmptrap_name       link-up
    trap_oid            1.3.6.1.6.3.1.1.5.4
    service_description Network
    state               ok
    output              Port $1 is up
}
```

| Directive | Meaning |
| --- | --- |
| `trap_oid` | OID of the trap. `1.3.6.1.4.1.9.*` covers everything below it, and `*` every trap. The most precise object wins |
| `state` | `ok`, `warning`, `critical` or `unknown`, or `up` and `down` for a host |
| `service_description` | Service that receives the result, with `passive_checks_enabled 1`. Without it, the result is that of the host |
| `host_name` | Host concerned. Without it, the one whose `address` is that of the device |
| `variable`, `variable_matches` | Only the traps in which a variable, given by its position or its OID, matches a regular expression |
| `output` | Text of the result: `$1` is the first variable, `$*` all of them, `$O` the OID and `$A` the address of the device |

- A trap that nothing is about is only counted. The log of the Receiver tells it, once a minute at most.
- For SNMPv3, `FUSHINBAN_SNMP_TRAP_USERS_FILE` names a file with the `createUser` lines of `snmptrapd.conf`: `createUser alice SHA256 "password" AES "password"`. Versions 1 and 2c send their community in plain text: prefer version 3 on a network you do not control.
- Inform requests are answered in version 2c. Version 3 only sends traps.
- Traps are lost when the network is. Keep a regular check for what matters, or set `check_freshness`.

## External commands

172 external commands are supported: acknowledge, plan a maintenance, force a check, send a result, and so on. Send them to the command file, through Livestatus, or with the API:

```bash
curl -X POST https://monitoring.example.com/api/v1/commands/raw \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;admin;Looking into it"}'
```

Acknowledging an object that has no problem is refused.

## Pages of Nagios

The web pages of Nagios answer under `/nagios/`, at the addresses that your links, dashboards and scripts already use: `status.cgi`, `extinfo.cgi`, `cmd.cgi`, `tac.cgi`, `avail.cgi`, `trends.cgi`, `histogram.cgi`, `history.cgi`, `summary.cgi`, `notifications.cgi`, `showlog.cgi`, `outages.cgi`, `config.cgi`, `statusmap.cgi`, `statuswml.cgi` and `statuswrl.cgi`. They take the same parameters, with the CSV, XML and JSON exports, and give the same classes to their HTML.

```bash
curl -u alice "https://monitoring.example.com/nagios/cgi-bin/avail.cgi?host=all&timeperiod=lastmonth&csvoutput"
```

A browser uses the session of the web interface, or asks for the user name and the password. A tool sends them with each request.

The `cgi.cfg` beside your configuration is read, and again when it changes. `--cgi-config-file` on the Broker, or `FUSHINBAN_CGI_CONFIG_FILE`, names another one:

| Directive | Effect |
| --- | --- |
| `authorized_for_*`, `authorized_contactgroup_for_*` | Rights on top of those of the [role](https://cepalle.github.io/fushinban/docs/security/#accounts-and-roles), for these pages only. `*` is everyone who is signed in |
| `authorized_for_read_only` | Takes the commands away |
| `refresh_rate`, `result_limit`, `tac_cgi_hard_only`, `navbar_search_*` | As in Nagios |
| `default_statusmap_layout`, `default_statuswrl_layout`, `statusmap_background_image`, `statuswrl_include` | The maps |
| `ack_no_sticky`, `ack_no_send`, `action_url_target`, `notes_url_target`, `*_sound`, `escape_html_tags` | The forms, the links and the sounds |
| `enable_splunk_integration`, `splunk_url` | Links to Splunk |
| `physical_html_path` | Your logos, style sheets and `ssi` files. An image in GD2 format is replaced by the PNG of the same name |

- The pages always ask who you are: `use_authentication=0` and `default_user_name` have no effect.
- `cmd.cgi` only sends a command when its form is posted, never from a link.
- Programs named `.cgi` in the `ssi` directory do not run, and scripts written inside a page are blocked.
- What a page shows is five seconds old at most, and the cache is invalidated immediately after a command.

## Nagios 4 interfaces

| Interface | Address |
| --- | --- |
| JSON CGIs | `/cgi-bin/statusjson.cgi`, `/cgi-bin/objectjson.cgi`, `/cgi-bin/archivejson.cgi`, also under `/nagios`. `?query=help` describes the queries and their options |
| Query Handler | `--query-socket`, with `@echo`, `@help`, `@core`, `@wproc` and `@nerd` |

On the Query Handler, `@nerd subscribe servicechecks` gives each check as it ends; `hostchecks` and `opathchecks` exist too. A worker of Nagios can register with `@wproc register`: it then runs checks that start a program, for the Poller of the same process. With separate daemons, give the Poller its own `--query-socket`. A worker that names its `plugin` only gets those.

The files that `nagios.cfg` names can also be [used as Nagios does](https://cepalle.github.io/fushinban/docs/compatibility/#files-of-nagioscfg).

## Files for other tools

Modules of the Broker write the files that Nagios and Shinken used to write:

| Module | File |
| --- | --- |
| `status-dat` | `status.dat` |
| `retention-dat` | `retention.dat` |
| `objects-cache` | `objects.cache` |
| `nagios-log`, `simple-log` | `nagios.log`, with its rotation |
| `perfdata-file`, `service-perfdata`, `host-perfdata` | Performance data, for PNP4Nagios for example |
| `syslog` | Events sent to syslog |
| `json-file` | Events, one JSON object per line. Its path is `--json-file-path` |
| `audit-log` | Events, in the log of the Broker |

```bash
fushinban broker \
  --modules status-dat,nagios-log \
  --module-config status-dat.path=/var/lib/fushinban/status.dat \
  --module-config status-dat.interval=5s \
  --module-config nagios-log.path=/var/log/fushinban/nagios.log
```

`status-dat` and `retention-dat` write every 10 seconds unless `interval` says otherwise. The variables are `FUSHINBAN_BROKER_MODULES` and `FUSHINBAN_BROKER_MODULE_CONFIGS`.

To write `objects.cache` once, without a Broker:

```bash
fushinban objects-cache --config-dir /etc/fushinban --output /tmp/objects.cache
```

## Graphite and InfluxDB

Two modules of the Broker send every measurement to a time-series database, in addition to the built-in charts:

```bash
fushinban broker \
  --modules graphite,influxdb \
  --module-config graphite.addr=graphite.example.com:2003 \
  --module-config influxdb.url=https://influxdb.example.com:8086 \
  --module-config influxdb.org=ops \
  --module-config influxdb.bucket=fushinban \
  --module-config influxdb.token_file=/run/secrets/influxdb-token
```

| Setting | Meaning |
| --- | --- |
| `graphite.addr` | Address of Carbon. The port is `2003` unless you give one |
| `graphite.network` | `tcp` (default) or `udp` |
| `graphite.prefix` | Text before every path. The paths are `prefix.host.service.metric`, with `__HOST__` as the service of host checks |
| `graphite.thresholds` | `true` also sends the thresholds, as `metric_warn`, `metric_crit`, `metric_min` and `metric_max` |
| `influxdb.url` | Address of InfluxDB, `http://127.0.0.1:8086` by default |
| `influxdb.bucket`, `influxdb.org`, `influxdb.token` | For InfluxDB 2 and 3 |
| `influxdb.database`, `influxdb.username`, `influxdb.password`, `influxdb.retention_policy` | For InfluxDB 1, VictoriaMetrics and others |
| `influxdb.measurement` | Name of the measurement, `perfdata` by default |
| `graphite.timeout`, `influxdb.timeout` | Longest wait for an answer, `5s` by default |

`token_file` and `password_file` read the secret from a file. When the server does not answer, the measurements wait in memory and leave as soon as it is back; the oldest are dropped if it takes too long. The checks and the alerts never wait for it.

## Prometheus

The API serves `/metrics`: states of the hosts and services, health of the cluster, and activity. The [metrics to watch](./high-availability.md#watch-fushinban) are listed with high availability.

## REST API

Everything the Web Console does goes through the API, described in [openapi.yaml](https://cepalle.github.io/fushinban/downloads/raw/openapi.yaml). See the [reference](https://cepalle.github.io/fushinban/docs/reference/#api).
