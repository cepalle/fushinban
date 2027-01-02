<!-- Copy of docs/en/checks.md. Change that file, then run: node site/scripts/references.mjs -->

# Checks

Fushinban has 25 checks built in: no plugin to install, no interpreter to start. Your own Nagios plugins also work.

## Use a check

A command that starts with `builtin://` runs a built-in check:

```cfg
define command {
    command_name check_site
    command_line builtin://check_http -H $HOSTADDRESS$ -S -u $ARG1$ -w 1 -c 5
}

define service {
    use                 generic-service
    host_name           web-01
    service_description Home page
    check_command       check_site!/health
}
```

Options are written with one or two dashes: `-mode` and `--mode` are the same.

By default, checks refuse to probe the loopback addresses. Set `--allow-loopback-probes` to monitor the Poller's own machine.

## Network and web

| Check | What it tests | Main options |
| --- | --- | --- |
| `check_http` | A web page: status, text, delay | `-H`, `-p`, `-u` path, `-S` HTTPS, `-e` status codes, `-s` text, `-r` or `-R` pattern, `--invert-regex`, `-j` method, `-P` body, `-T` type, `-a` user and password, `-b` the same for a proxy, `--header`, `-I` address, `--sni`, `-f` what to do with a redirect, `--follow-redirects`, `-M` or `--max-age`, `-N` or `--no-body`, `-4`, `-6`, `-v` |
| `check_json` | A value in a JSON answer | `-H`, `-p`, `-u`, `-S`, `-m` method, `-e`, `--header`, `--bearer`, `--path`, `--expect`, `--contains`, `-l` name, `--time-warn`, `--time-crit` |
| `check_tcp` | A port, and what it answers | `-H`, `-p`, `-s` send, `-e` expect, `-q` quit, `-m` bytes, `-S` TLS, `-D` certificate days, `-4`, `-6` |
| `check_tls` | The expiry of a certificate | `-H`, `-p` |
| `check_dns` | A name, on the server of your choice | `-H` name, `-s` server, `-q` type, `-a` expected answer, `-A` authority, `-t`, `-4`, `-6` |
| `check_icmp`, `check_ping` | Reachability, delay and losses | `-H`, `-n` packets, `-p` port to use TCP instead, `--tcp-fallback`, `-t`, `-s` size, `-i` interval, `-I` source, `-m` minimum answers, `-4`, `-6` |
| `check_smtp` | A mail server | `-H`, `-p`, `--starttls`, `--implicit-tls`, `-A`, `-U`, `-P` sign in, `-f` sender, `-C` command, `-e` greeting, `-n`, `-D`, `--cert-warn`, `--cert-crit` |
| `check_ssh` | An SSH server and its version | `-H`, `-p`, `-e` greeting, `-r` version, `-t`, `-4`, `-6` |

`-w` and `-c` set the [thresholds](#thresholds). `-k` accepts an invalid certificate.

`check_icmp` needs the right to send raw packets. Without it, `--tcp-fallback` tries ports 80 and 443 instead.

## Servers and equipment

| Check | What it tests | Main options |
| --- | --- | --- |
| `check_nrpe` | A command run by an NRPE agent | `-H`, `-p`, `-c` command, `-a` arguments, `-n` without encryption, `-S`, `-k`, `-2`, `-3` protocol version |
| `check_snmp` | A value read over SNMP | `-H`, `-p`, `-P` version `1`, `2c` or `3`, `-C` community, `-o` OIDs, `-s` text, `--regex`, `--eregex`, `-l` name, `-u` unit, `-r` retries, `-m` |
| `check_postgres` | A PostgreSQL server | `-H`, `-p`, `-d` or `--database`, `-U` or `--user`, `--password`, `--sslmode`, `--mode` |
| `check_mysql` | A MySQL or MariaDB server | `-H`, `-p`, `-d` or `--database`, `-U` or `--user`, `--password`, `--sslmode`, `--mode`, `--metric`, `--expect` |
| `check_redis` | A Redis server | `-H`, `-p`, `-S`, `-k`, `--user`, `--password`, `--mode`, `--metric`, `--expect` |
| `check_winrm` | A Windows server, without an agent | `-H`, `-p`, `-U` or `--user`, `--password`, `--auth`, `--plain`, `-k`, `--mode`, `--name`, `--exclude`, `--query`, `--metric`, `--namespace` |
| `check_vmware` | A vCenter, or a lone ESXi host | `-H`, `-p`, `-U` or `--user`, `--password`, `-k`, `--mode`, `--name` |

SNMPv3 also takes `-U` or `--username`, `-L` for the level (`noAuthNoPriv`, `authNoPriv` or `authPriv`), `-a` and `-A` for the authentication, `-x` and `-X` for the encryption, and `-E` and `-n` for the context.

### Databases

`check_postgres --mode` and `check_mysql --mode` are `ping`, `connections`, `replication-lag`, `database-size` or `tx-age`. `check_mysql --mode status` also reads one line of `SHOW GLOBAL STATUS`, named by `--metric`. `check_redis --mode` is `ping` or `info`.

All connect directly, without an agent. Create a user for the monitoring, and give it the rights below: without them, the long transactions of other users are invisible, and `tx-age` answers UNKNOWN.

PostgreSQL:

```sql
CREATE ROLE fushinban LOGIN PASSWORD '...';
GRANT pg_monitor TO fushinban;
```

MySQL and MariaDB:

```sql
CREATE USER fushinban IDENTIFIED BY '...';
GRANT PROCESS, REPLICATION CLIENT ON *.* TO fushinban;
```

### Windows

`check_winrm` reads the management data of Windows through its remote management service, WinRM. Its modes:

| Value of `--mode` | What it tests |
| --- | --- |
| `cpu` | The processor load |
| `memory` | The memory used |
| `disk` | Every local disk, or those in `--name` |
| `services` | The services in `--name` must run. Without it, no automatic service must have ended with an error |
| `uptime` | The time since the last start: `-w 600:` warns after a restart |
| `query` | A WQL query of yours in `--query`: the number of results, or the property in `--metric` |

`--exclude` ignores disks or services. On the server, open WinRM over HTTPS, and give the user the right to read:

```powershell
winrm quickconfig -transport:https
Add-LocalGroupMember -Group "Remote Management Users" -Member fushinban
```

Windows also asks for a right on the data itself: in `wmimgmt.msc`, give this user "Enable Account" and "Remote Enable" on `Root\CIMV2`. The list of services is only complete for an administrator.

The sign-in uses NTLM. `--auth basic` sends the password itself: only use it over HTTPS. Windows refuses `--plain`, which is HTTP, unless you allow unencrypted messages.

With NSClient++ on the server, use `check_nrpe` instead.

### VMware

`check_vmware` reads the API of vSphere, on a vCenter or on a lone ESXi host. Its modes:

| Value of `--mode` | What it tests |
| --- | --- |
| `host` | Each ESXi host is connected, out of maintenance, and in good health |
| `cpu`, `memory` | What each ESXi host uses |
| `datastore` | How full each datastore is |
| `vm` | The heartbeat of the virtual machines. Those named by `--name` must also be on |
| `snapshots` | The age of the snapshots |
| `alarms` | The alarms of vSphere that nobody has acknowledged |

`--name` restricts the check to the objects with this name, and accepts `*` and `?`. The read-only role on the whole inventory is enough for the user.

## Cloud

| Check | Values of `--mode` |
| --- | --- |
| `check_aws` | `sts`, `ec2`, `rds`, `cloudwatch`, `s3` |
| `check_gcp` | `status`, `api`, `monitoring`, `gce`, `cloudsql`, `gcs` |
| `check_ovh` | `status`, `api`, `me`, `instance`, `dbaas`, `kube`, `dedicated`, `vps`, `domain` |
| `check_azure` | `api`, `resource-health`, `vm`, `monitor`, `aks` |
| `check_scaleway` | `status`, `api`, `instance`, `rdb`, `kapsule` |
| `check_cloudflare` | `status`, `api`, `token`, `zone`, `pool` |
| `check_statuspage` | None: `-u` is the address of a status page, and `--component` filters it |

Two modes need no account: `status` gives the incidents published by the provider, and `api` tells whether its API answers. The others read your resources.

The [packs](./extend.md#monitoring-packs) `cloud-aws`, `cloud-gcp` and the others contain ready-made services. `fushinban packs info cloud-aws` lists them.

### What to name

Each mode needs the names of what it reads:

| Check | Needed, by mode | Other options |
| --- | --- | --- |
| `check_aws` | `ec2`: `--instance-id`. `rds`: `--db-instance`. `s3`: `--bucket`. `cloudwatch`: `--metric` | `--region`, `--key` object, `--namespace`, `--dimension` as `Name=Value`, `--stat`, `--period`, `--window` |
| `check_gcp` | `gce`: `--project`, `--zone`, `--instance`. `cloudsql`: `--project`, `--instance`. `gcs`: `--bucket`. `monitoring`: `--project`, `--metric-type` | `--object`, `--filter`, `--window`. For `status`: `--product`, `--region` |
| `check_ovh` | `instance`: `--project`, `--instance-id`. `dbaas`: `--project`, `--service-id`. `kube`: `--project`, `--cluster-id`. `dedicated`: `--server`. `vps`: `--vps`. `domain`: `--domain` | `--endpoint` (`ovh-eu`, `ovh-ca` or `ovh-us`), `--engine`. For `status`: `--page`, `--component` |
| `check_azure` | `resource-health`: `--resource-id`. `monitor`: `--resource-id`, `--metric`. `vm`: `--resource-group`, `--vm`. `aks`: `--resource-group`, `--cluster` | `--aggregation`, `--timespan` |
| `check_scaleway` | `instance`, `rdb`: `--instance-id`. `kapsule`: `--cluster-id` | `--zone`, `--region`. For `status`: `--component` |
| `check_cloudflare` | `zone`: `--zone-id`. `pool`: `--account-id`, `--pool-id` | For `token`: `--account-id`. For `status`: `--component` |

### Credentials

Set them in the environment of the `poller`, or of `all-in-one`. Give read-only rights: the checks never change anything.

| Provider | Variables | Rights |
| --- | --- | --- |
| AWS | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION`, and `AWS_SESSION_TOKEN` for a temporary key | `ec2:DescribeInstanceStatus`, `rds:DescribeDBInstances`, `cloudwatch:GetMetricStatistics`, `s3:ListBucket`, and `s3:GetObject` to read one object |
| Google Cloud | `GOOGLE_APPLICATION_CREDENTIALS` and `GOOGLE_CLOUD_PROJECT`, or `GOOGLE_OAUTH_ACCESS_TOKEN` | Compute Viewer, Cloud SQL Viewer, Monitoring Viewer, Storage Legacy Bucket Reader. Enable the Cloud SQL Admin API |
| OVHcloud | `OVH_APPLICATION_KEY`, `OVH_APPLICATION_SECRET` and `OVH_CONSUMER_KEY`, or `OVH_BEARER_TOKEN` | `GET` on `/me`, `/cloud/project/*`, `/dedicated/server/*`, `/vps/*` and `/domain/*` |
| Azure | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET` and `AZURE_SUBSCRIPTION_ID`, or `AZURE_ACCESS_TOKEN` | Reader |
| Scaleway | `SCW_SECRET_KEY` | `InstancesReadOnly`, `RelationalDatabasesReadOnly`, `KubernetesReadOnly` |
| Cloudflare | `CLOUDFLARE_API_TOKEN` | Zone: Read. Load Balancing: Monitors and Pools: Read |

- **Docker Compose**: write them in `.env.cloud`, next to `docker-compose.yml`.
- **Kubernetes**: put them in a Secret, and name it in `poller.extraEnvFrom`.
- **Google Cloud key file**: it must be in the directory given by `FUSHINBAN_CREDENTIALS_DIR`. On Kubernetes, mount it with `poller.extraVolumes` and `poller.extraVolumeMounts`.
- **Several accounts**: write one command per account, with options instead of variables: `--access-key`, `--secret-key` and `--session-token` for AWS; `--access-token` or `--credentials-file` for Google Cloud; `--app-key`, `--app-secret` and `--consumer-key`, or `--bearer-token`, for OVHcloud; `--tenant-id`, `--client-id`, `--client-secret` and `--subscription-id`, or `--access-token`, for Azure; `--secret-key` for Scaleway; `--api-token` for Cloudflare. Keep the values in `$USERn$` macros.

### What the states mean

A resource that is missing or stopped is CRITICAL. A refused key, a quota or an error of the provider is UNKNOWN: it says nothing about your resource. Only `sts`, `me` and `token`, which test the key itself, answer CRITICAL then.

Never use `--mode status` as the check of a host. An incident of the provider would mark the host DOWN and hide the alerts of its services.

## Tests and demonstrations

| Check | Use |
| --- | --- |
| `check_dummy` | Always gives the same state: `builtin://check_dummy 2 Broken` |
| `check_sim` | Simulated measurements, for a demonstration or a load test: `--mode`, `--metric`, `--base`, `--amp`, `--warn`, `--crit`, `--uom`, `--phase`, `--msg` |
| `check_repeat` | Gives again the state it is told: `builtin://check_repeat "$HOSTSTATE$" "$SERVICESTATE$" "$HOSTOUTPUT$" "$SERVICEOUTPUT$"`. It is the `_echo` command of Shinken |
| `check_self` | The memory of the Poller |

## Thresholds

`-w` and `-c` accept a number or a Nagios range:

| Range | Alert when the value is |
| --- | --- |
| `10` | below 0 or above 10 |
| `10:` | below 10 |
| `~:10` | above 10 |
| `10:20` | outside 10 to 20 |
| `@10:20` | inside 10 to 20 |

Units depend on the check:

| Check | Unit | Default warning and critical |
| --- | --- | --- |
| `check_http` | seconds | 1 and 5 |
| `check_smtp`, `check_ssh` | seconds | 2 and 5 |
| `check_dns`, `check_json --time-warn`, `check_cloudflare` | seconds | none |
| `check_tcp` | milliseconds | 200 and 1000 |
| `check_icmp` | milliseconds and losses | `200,20%` and `500,60%` |
| `check_redis --mode ping`, `check_postgres --mode ping`, `check_mysql --mode ping` | milliseconds | none |
| `check_tls`, `check_ovh --mode domain` | days left | 30 and 7 |
| `check_smtp --cert-warn` | days left | none |
| `check_postgres --mode connections`, `check_mysql --mode connections` | % of the maximum | 80 and 95 |
| `check_postgres --mode replication-lag`, `check_mysql --mode replication-lag` | seconds | 30 and 120 |
| `check_postgres --mode tx-age`, `check_mysql --mode tx-age` | seconds | 60 and 300 |
| `check_postgres --mode database-size`, `check_mysql --mode database-size` | bytes | none |
| `check_winrm --mode cpu`, `check_winrm --mode memory` | % used | 85 and 95 |
| `check_winrm --mode disk`, `check_vmware --mode cpu`, `check_vmware --mode memory`, `check_vmware --mode datastore` | % used | 80 and 90 |
| `check_winrm --mode uptime` | seconds | none |
| `check_vmware --mode snapshots` | days | 3 and 7 |
| `check_aws --mode cloudwatch`, `check_gcp --mode monitoring`, `check_azure --mode monitor` | those of the metric | none |

Days left are plain numbers, not ranges.

## Inspect and test checks live

Before editing configuration files, you can verify how Fushinban resolves any host or service check from the *Live Check & Plugin Diagnostics Workbench* (*Operations* → `#check-diagnostics`, or via the *Inspect Check* button on any host or service detail page):

- **Macro provenance & modulation resolution** (`POST /api/v1/checks/inspect`, `viewer`+): shows the effective command after active `checkmodulation` and `macromodulation` rules, the tokenized redacted argv, scheduling/retry metadata, and each expanded macro's provenance (`$USERn$` macros, secret custom variables, and sensitive flags remain `[REDACTED]`). Admins and delegated config editors may test unsaved `command_override` specs without editing `.cfg` files.
- **One-shot built-in probe testing** (`POST /api/v1/admin/checks/test`, `admin`): runs a single non-mutating `builtin://` probe (`AllowExternal: false`, max-4 concurrency, `<= 15s` timeout, `netguard` SSRF policy) and evaluates Nagios perfdata warn/crit thresholds without writing live state, history, perfdata, or notifications. See the [Operator playbooks](https://cepalle.github.io/fushinban/docs/playbooks/#diagnosing-checks-and-scheduling-recurring-maintenance).

## Your own plugins

Any program that follows the Nagios rules works: exit code `0` to `3`, one line of text, then `| name=value;warn;crit` for the measurements. For safety, they are refused until you name their directory:

```bash
fushinban poller --allow-external-plugins --plugin-dir /usr/lib/nagios/plugins
```

- Only the programs in this directory can run.
- They receive a clean environment, without the secrets of Fushinban.
- A plugin that takes too long is stopped with everything it started.
- Starting a program costs much more than a built-in check. See [scale](https://cepalle.github.io/fushinban/docs/scaling/#what-the-figures-do-not-say).
