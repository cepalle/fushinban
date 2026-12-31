<!-- Copy of docs/en/integrations.md. Change that file, then run: node site/scripts/references.mjs -->

# Integrations

Connect the tools you already use: dashboards that read Livestatus, senders of passive results, scripts, and files that other programs expect.

## Livestatus

Thruk, NagVis and other tools can read Shinken-Go as if it were Nagios. The Broker, or `all-in-one`, serves 18 tables.

| Access | Setting | Rights |
| --- | --- | --- |
| Unix socket | `--livestatus-socket` | Everything, commands included. Protect the file |
| TCP | `--livestatus-addr`, by default `127.0.0.1:6557` | Those of `SHINKEN_LIVESTATUS_ROLE`, by default `viewer` |
| HTTP | `POST /api/v1/livestatus` | Those of the account |

- `viewer` reads the states and the outputs, without the secrets they may contain. Check commands and custom variables are hidden. This is enough for NagVis.
- `operator` also sends commands, such as an acknowledgement from Thruk.
- `admin` reads everything.

Over TCP, everyone who can connect has this role. Shinken-Go refuses `operator` and `admin` on the network without a list of allowed networks or client certificates.

```text
GET services
Columns: host_name description state plugin_output
Filter: state = 2
OutputFormat: json
```

- To listen on another address than the loopback, list the allowed networks in `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, or require client certificates with `SHINKEN_LIVESTATUS_TLS_CA`.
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
| Command file (`nagios.cmd`) | `--command-file /var/run/shinken/nagios.cmd` |
| Result directory of Nagios 4 | `--check-result-path` |

### NSCA

Set `SHINKEN_NSCA_PASSWORD`, and the same method as in `send_nsca.cfg` with `SHINKEN_NSCA_ENCRYPTION`:

| Value | Method |
| --- | --- |
| `0` | None |
| `1` | XOR, the default when there is a password. It hides, but does not protect |
| `14`, `15`, `16` | Rijndael (AES). Use `14` with `send_nsca` |

To listen on the network, use TLS (`SHINKEN_NSCA_TLS_CERT` and `SHINKEN_NSCA_TLS_KEY`), or accept plain traffic with `SHINKEN_ALLOW_INSECURE_NSCA=true` and limit the senders with `SHINKEN_NSCA_ALLOWED_CIDRS`.

## External commands

165 external commands are supported: acknowledge, plan a maintenance, force a check, send a result, and so on. Send them to the command file, through Livestatus, or with the API:

```bash
curl -X POST https://monitoring.example.com/api/v1/commands/raw \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;admin;Looking into it"}'
```

## Nagios 4 interfaces

| Interface | Address |
| --- | --- |
| JSON CGIs | `/cgi-bin/statusjson.cgi`, `/cgi-bin/objectjson.cgi`, `/cgi-bin/archivejson.cgi`, also under `/nagios`. `?query=help` lists the queries |
| Query Handler | `--query-socket`, with `@echo`, `@core`, `@wproc` and `@nerd` |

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
shinken broker \
  --modules status-dat,nagios-log \
  --module-config status-dat.path=/var/lib/shinken/status.dat \
  --module-config status-dat.interval=5s \
  --module-config nagios-log.path=/var/log/shinken/nagios.log
```

`status-dat` and `retention-dat` write every 10 seconds unless `interval` says otherwise. The variables are `SHINKEN_BROKER_MODULES` and `SHINKEN_BROKER_MODULE_CONFIGS`.

To write `objects.cache` once, without a Broker:

```bash
shinken objects-cache --config-dir /etc/shinken --output /tmp/objects.cache
```

## Prometheus

The API serves `/metrics`: states of the hosts and services, health of the cluster, and activity. The [metrics to watch](./high-availability.md#watch-shinken-go) are listed with high availability.

## REST API

Everything the Web Console does goes through the API, described in [openapi.yaml](https://cepalle.github.io/shinken-go/downloads/raw/openapi.yaml). See the [reference](https://cepalle.github.io/shinken-go/docs/reference/#api).
