<!-- Copy of docs/en/extend.md. Change that file, then run: node site/scripts/references.mjs -->

# Extend

Correct results with triggers, package your checks, discover a network, and choose how alerts are sent.

## Triggers

A trigger changes a result before Fushinban decides on the state. It replaces the Python triggers of Shinken with simple conditions that cannot run code.

```cfg
define fushinban_trigger {
    trigger_name slow-is-serious
    condition    metric("time") > 300 && state != "OK"
    action       set_business_impact
    value        5
}

define fushinban_trigger {
    trigger_name mark-timeouts
    condition    exit_code == 2 && contains(lower(output), "timeout")
    action       set_output
    value        $OUTPUT$ [network]
}
```

Attach them to a host or a service with `fushinban_triggers slow-is-serious,mark-timeouts`. They run in this order, and each one sees the changes of the previous one.

| Element | Values |
| --- | --- |
| Texts | `state`, `output`, `host`, `service` |
| Numbers | `exit_code`, `business_impact`, `metric("name")` |
| Functions | `contains(a, b)`, `lower(text)`, `upper(text)`, `abs(number)` |
| Comparisons | `==`, `!=`, `<`, `<=`, `>`, `>=`, and `=~` or `!~` with a regular expression |
| Combinations | `&&`, `\|\|`, `!` and parentheses |
| Actions | `set_exit_code`, `set_output`, `add_metric` (its name in `target`), `set_business_impact` |

The field is on the left, the fixed value on the right. A comparison on a measurement that the check did not return is false. In the Web Console's *Compiled Objects* browser, triggers appear under *Triggers*.

## Monitoring packs

A pack contains commands, templates and services ready for one technology.

| Pack | What it monitors |
| --- | --- |
| `linux` | Reachability, SSH, processor, memory and disks through NRPE |
| `windows` | Processor, memory, disks, services and restarts, through WinRM or NSClient++ |
| `vmware` | ESXi hosts, datastores, virtual machines, snapshots and alarms |
| `http` | Status and delay of a site, expiry of its certificate |
| `postgresql` | Availability, connections, replication lag, long transactions |
| `mysql` | Availability, connections, replication lag, long transactions, Galera |
| `redis` | Delay, connections, memory, persistence |
| `kubernetes` | Health of the API server, expiry of its certificate |
| `snmp-network` | Uptime, interfaces and processor of network equipment |
| `cloud-aws` | Account, EC2, RDS, S3 and CloudWatch |
| `cloud-gcp` | Incidents, Compute Engine, Cloud SQL, Cloud Storage and metrics |
| `cloud-ovh` | Incidents, Public Cloud, dedicated servers, VPS and domains |
| `cloud-azure` | Resource health, virtual machines, AKS and metrics |
| `cloud-scaleway` | Incidents, Instances, databases and Kapsule |
| `cloud-cloudflare` | Incidents, token, zones and Load Balancer pools |

```bash
fushinban packs list
fushinban packs info postgresql
fushinban packs install postgresql --config-dir /etc/fushinban
fushinban packs uninstall postgresql --config-dir /etc/fushinban
```

Then use the template of the pack on your hosts:

```cfg
define host {
    use       pack-postgresql-host
    host_name db-01
    address   10.10.1.30
}
```

An installation that would break the configuration is cancelled. Packs can also be installed from the Web Console's *Monitoring Packs* page, which shows per-pack `.cfg` object breakdown badges, filters by *Installed* / *Available*, previews a line diff against `packs/pack-<name>.cfg` before reinstalling, and links straight to *Config & Validator* or *Discovery*.

### Write your own pack

A pack is a directory with a `pack.json`, a `commands.cfg` and a `templates.cfg`, and optionally a `triggers.cfg` and a `discovery.cfg`:

```json
{
  "name": "my-service",
  "version": "1.0.0",
  "description": "Checks of MyService.",
  "category": "application",
  "tags": ["my-service", "http"]
}
```

- Start every object name with `pack-my-service-`, so that packs never collide.
- Give a default value to every `$_HOST...$` macro in the host template.
- Put the directory in the one named by `--packs-dir`, or `FUSHINBAN_PACKS_DIR`. `fushinban packs list --packs-dir <directory>` must show it.

## Discovery

Fushinban scans a network and proposes a configuration for what answers:

```bash
fushinban discover --targets 10.0.0.0/24 --allowed-cidrs 10.0.0.0/8 \
  --ports 22,80,443,5432 --config-dir /etc/fushinban
```

Private addresses are refused until `--allowed-cidrs` names them.

One scan covers 256 addresses at most. The *Discovery* page of the Web Console organizes the workflow into four URL-synced tabs (*Network Scan*, *Scheduled Sources*, *Host Analyzer*, and *Rules & JSON Import*) for administrators on the networks listed in `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS`, with TCP *Port profiles:*, per-host selection checkboxes, *Preview Diff*, and *Stage to Change Draft*.

Rules decide which template goes to which machine:

```cfg
define discoveryrule {
    discoveryrule_name         web-servers
    fushinban_matches_ports    80,443
    fushinban_matches_banner   nginx|apache
    fushinban_matches_labels   env=prod
    fushinban_matches_folder   Production/Web
    fushinban_host_pattern     web-*
    fushinban_host_template    pack-http-host
    fushinban_add_host_groups  web-servers
    realm                      All
}
```

A rule applies when one of the ports is open and the text matches the page title or the `Server` header.

### Scheduled sources and Host Analyzer

Declare scheduled inventory collectors with `define fushinban_source` (`vmware`, `aws`, `azure`, `gcp`, `ovh`, `scaleway`, `kubernetes`, `csv`, `http_json`, `network`, or `ldap` for inventory only):

```cfg
define fushinban_source {
    source_name     vcenter-prod
    source_type     vmware
    address         https://vcenter.internal
    credentials_env VCENTER_CREDS
    interval        15m
    output_file     sources/vcenter-prod.cfg
    realm           All
}
```

Collectors match assets by stable identity, apply discovery rules, stage additions or updates as Change Drafts in the Web Console, and flag missing hosts without ever auto-deleting them.

- A source changes its own objects only: those that carry its `_FUSHINBAN_SOURCE` variable, or that are in its `output_file` without another `_FUSHINBAN_SOURCE`. A host already written elsewhere stays as it is.
- A source has one open draft at a time. A new proposal replaces the previous one, unless someone edited or submitted it. A draft whose file changed in the meantime is refused when you apply it.
- The services of `fushinban_add_services` are proposed with a new host, not for a host already known.
- An incomplete or unreadable answer is an error, never an empty inventory: no host is then reported as missing.
- Private addresses are refused unless they are in `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS`. Set this variable on the `broker`, or on `all-in-one`.

Use the *Host Analyzer* (`POST /api/v1/discovery/host-analyze`) to inspect a single server via SNMPv2c or WinRM and propose disks, services, and monitoring packs.

> [!NOTE]
> Private networks (RFC 1918 and loopback) are blocked by default for discovery scans, scheduled sources, and notifications. Explicitly allow your internal ranges with `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` and `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS`.

## Notifications

| Command | What it does |
| --- | --- |
| `builtin://notify_smtp` | Sends an e-mail: `-t` recipient, `-s` subject, `--html`, and `-H`, `-p`, `-f`, `-u`, `-P`, `-A`, `--tls-mode` to use another server |
| `builtin://notify_webhook` | Posts JSON to an address: `--url`, `--header`, `--secret` to sign it |
| `builtin://notify_log` | Writes in the log, for tests |

```cfg
define command {
    command_name notify-mail
    command_line builtin://notify_smtp -t $CONTACTEMAIL$ -s "$NOTIFICATIONTYPE$ $HOSTNAME$" --html
}

define command {
    command_name notify-chat
    command_line builtin://notify_webhook --url https://chat.example.com/hooks/monitoring --header "X-Team: ops"
}
```

Set the mail server in the environment of the `reactionner`, or of `all-in-one`: `FUSHINBAN_SMTP_HOST`, `FUSHINBAN_SMTP_PORT`, `FUSHINBAN_SMTP_FROM`, `FUSHINBAN_SMTP_USER`, `FUSHINBAN_SMTP_PASSWORD`, and `FUSHINBAN_SMTP_TLS_MODE` (`opportunistic`, `require` or `implicit`).

Private addresses are refused by default. List your internal servers in `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS`.

### Your own notification script

It follows the same rules as [your own plugins](./checks.md#your-own-plugins), on the `reactionner`. Its exit code matters:

| Exit code | Meaning |
| --- | --- |
| `0` | The alert was sent |
| `75` | Certain that nothing was sent: Fushinban tries again later |
| Any other, or a timeout | The alert may have left. It is reported as unconfirmed, and not sent again |

## Event handlers

An event handler runs when a state changes, to restart a service for example. Use `builtin://remediate_webhook`, `builtin://remediate_log` or a script of yours:

```cfg
define service {
    use                   generic-service
    host_name             app-01
    service_description   Queue
    check_command         check_queue
    event_handler         restart-queue
    event_handler_enabled 1
}
```
