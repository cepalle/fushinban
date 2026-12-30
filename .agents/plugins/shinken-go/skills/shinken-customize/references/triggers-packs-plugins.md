# Triggers, Monitoring Packs & Plugins Reference

## 1. Declarative Trigger Grammar (`define trigger`)

```cfg
define trigger {
    trigger_name high-latency-escalate
    condition    metric("http_ms") > 300 && state != "OK"
    action       set_business_impact
    value        5
    enabled      1
}

define trigger {
    trigger_name annotate-slow-api
    condition    metric("http_ms") > 150
    action       set_output
    value        $OUTPUT$ [slow-response]
    enabled      1
}

define trigger {
    trigger_name tag-slo-breach
    condition    exit_code == 2 && output =~ "(?i)timeout"
    action       add_metric
    target       slo_breach
    value        1
    enabled      1
}
```

- **Text fields**: `state` (`"UP"`, `"DOWN"`, `"UNREACHABLE"`, `"OK"`, `"WARNING"`, `"CRITICAL"`, `"UNKNOWN"`), `output`, `host`, `service`.
- **Numeric fields**: `exit_code` (`0..3`), `business_impact` (`0..5`), `metric("label")`. A comparison on a metric the check did not return is false.
- **Comparisons**: `field op literal`, with `==`, `!=`, `<`, `<=`, `>`, `>=`, and for text `=~` / `!~` (regular expression, 256 bytes at most). The field is always on the left.
- **Combinations**: `&&`, `||`, `!`, parentheses. There are no functions: use `output =~ "timeout"` for "contains" and `host =~ "^web-"` for "starts with".
- **Placeholder**: `$OUTPUT$`, in the value of `set_output` only.
- Triggers run in the order of the `triggers` list, and each one sees the changes of the previous ones.
- **Actions**: `set_exit_code` (`0..3`), `set_output`, `add_metric` (uses `target` as metric name), `set_business_impact` (`0..5`).

## 2. Pure-Go Built-In Plugins Matrix

| Command URI | Supported Flags | Output / Perfdata |
| --- | --- | --- |
| `builtin://check_http` | `-H <host>`, `-u <path/url>`, `-p <port>`, `-S` (HTTPS), `-k` (insecure), `-e <status>[,<status>]`, `-s <substr>`, `-w <sec>`, `-c <sec>`, `-f=false` (do not follow redirects) | `time=<ms>ms`, `size=<B>B` |
| `builtin://check_tcp` | `-H <host>`, `-p <port>`, `-w <ms>`, `-c <ms>` | `time=<ms>ms` |
| `builtin://check_dns` | `-H <domain>`, `-a <expected_ip>`, `-w <sec>`, `-c <sec>` | `time=<ms>ms` |
| `builtin://check_tls` | `-H <host>`, `-p <port>`, `-w <days>`, `-c <days>`, `-k` | `cert_days_left=<days>` |
| `builtin://check_icmp` / `check_ping` | `-H <host>`, `-n <count>`, `-p <tcp_port>`, `-tcp-fallback`, `-w <rta,pl%>`, `-c <rta,pl%>`, `-t <sec>` | `rta=<ms>ms`, `pl=<pct>%` |
| `builtin://check_snmp` | `-H <host>`, `-p <udp_port>`, `-C <community>`, `-o <oid>`, `-w <num>`, `-c <num>`, `-s <substr>`, `-l <label>`, `-r <retries>` | `<label>=<val>` |
| `builtin://check_nrpe` | `-H <host>`, `-p <port>`, `-c <cmd>`, `-a <args>`, `-n` (no-TLS), `-S` (TLS), `-k` | Upstream NRPE output + perfdata |
| `builtin://check_json` | `-H`, `-u`, `-p`, `-S`, `-k`, `-m <GET\|HEAD\|POST>`, `-e <codes>`, `--header 'K: V'`, `--bearer <tok>`, `--path <dot.path>` (whole document when absent), `--expect`, `--contains`, `-w`, `-c`, `-l`, `--time-warn <sec>`, `--time-crit <sec>` | `time=<ms>ms`, `<label>=<num>` |
| `builtin://check_smtp` | `-H <host>`, `-p <port>`, `--starttls`, `--implicit-tls`, `-k`, `-e <banner>`, `-w <sec>`, `-c <sec>`, `--cert-warn <days>`, `--cert-crit <days>` | `time=<ms>ms`, `cert_days_left=<days>` |
| `builtin://check_ssh` | `-H <host>`, `-p <port>`, `-e <prefix>`, `-w <sec>`, `-c <sec>` | `time=<ms>ms` |
| `builtin://check_redis` | `-H <host>`, `-p <port>`, `-S`, `-k`, `--user`, `--password`, `--mode <ping\|info>`, `--metric`, `--expect`, `-w`, `-c` (ms for `ping`, value for `info`) | `time=<ms>ms`, `<metric>=<num>` |
| `builtin://check_postgres` | `-H <host>`, `-p <port>`, `-d <db>` / `--database`, `-U <user>` / `--user`, `--password`, `--sslmode <disable\|prefer\|require\|verify-ca\|verify-full>`, `--mode <ping\|connections\|replication-lag\|database-size\|tx-age>`, `-w`, `-c` | `time`, `conn_pct`, `lag_s`, `db_size_bytes`, `max_tx_age_s` |
| `builtin://check_statuspage` | `-u <url>`, `--component <substr>` (compared with `group / component`), `-k` | `components_total`, `degraded`, `outage`, `maintenance`, `incidents`, `time` |
| `builtin://check_aws` | `--mode <sts\|ec2\|rds\|cloudwatch\|s3>`, `--region`, `--access-key`, `--secret-key`, `--session-token`, `--endpoint`, `--instance-id`, `--db-instance`, `--bucket`, `--key`, `--namespace`, `--metric`, `--stat`, `--dimension K=V`, `--period <sec>`, `--window <sec>`, `-w`, `-c`, `-k` | `time`, `events`, `allocated_gb`, `<metric>` |
| `builtin://check_gcp` | `--mode <status\|api\|monitoring\|gce\|cloudsql\|gcs>`, `--project`, `--zone`, `--region`, `--instance`, `--bucket`, `--object`, `--metric-type`, `--filter`, `--window <sec>`, `--product`, `--access-token`, `--credentials-file`, `--endpoint`, `--token-url`, `-w`, `-c`, `-k` | `incidents`, `series`, `time`, `<metric>` |
| `builtin://check_ovh` | `--mode <status\|api\|me\|instance\|dbaas\|kube\|dedicated\|vps\|domain>`, `--endpoint <ovh-eu\|ovh-ca\|ovh-us\|url>`, `--page <public-cloud\|bare-metal-servers\|hosted-private-cloud\|web-cloud\|network\|customer-service>`, `--component`, `--app-key`, `--app-secret`, `--consumer-key`, `--bearer-token`, `--project`, `--instance-id`, `--engine`, `--service-id`, `--cluster-id`, `--server`, `--vps`, `--domain`, `-w`, `-c`, `-k` | `time`, `days_left` (domain), statuspage metrics |
| `builtin://check_azure` | `--mode <api\|resource-health\|vm\|monitor\|aks>`, `--tenant-id`, `--client-id`, `--client-secret`, `--subscription-id`, `--access-token`, `--resource-group`, `--resource-id`, `--vm`, `--cluster`, `--metric`, `--aggregation`, `--timespan` (`PT15M` or start/end), `--endpoint`, `--auth-endpoint`, `-w`, `-c`, `-k` | `time`, `<metric>` |
| `builtin://check_scaleway` | `--mode <status\|api\|instance\|rdb\|kapsule>`, `--secret-key`, `--zone`, `--region`, `--instance-id`, `--cluster-id`, `--component`, `--endpoint`, `-k` | `time`, statuspage metrics |
| `builtin://check_cloudflare` | `--mode <status\|api\|token\|zone\|pool>`, `--api-token`, `--zone-id`, `--account-id` (with `token`: a token owned by the account), `--pool-id`, `--component`, `--endpoint`, `-w`, `-c`, `-k` | `time`, `healthy_pops`, `total_pops`, statuspage metrics |
| `builtin://check_dummy` | `<exit_code> [message]` | Literal exit code & output |
| `builtin://check_self` | *(none)* | `goroutines=<n>`, `heap_mb=<MB>MB`, `gc_pause_ms=<ms>ms` |
| `builtin://check_sim` | `-mode <ok\|warn\|crit\|flaky\|wave>`, `-metric <name>`, `-base`, `-amp`, `-warn`, `-crit`, `-uom`, `-phase`, `-msg` | Simulated `<name>=<val>`, for demos and shadow tests |

`-w` and `-c` accept a number or a Nagios range (`10`, `10:`, `~:10`, `@10:20`), except the numbers of days, which are plain numbers.

### Units and defaults of the thresholds

| Check | Unit of `-w` / `-c` | Defaults |
| --- | --- | --- |
| `check_http` | seconds | 1 / 5 |
| `check_smtp`, `check_ssh` | seconds | 2 / 5 |
| `check_dns`, `check_json --time-warn --time-crit`, `check_cloudflare` (API latency) | seconds | none |
| `check_tcp` | milliseconds | 200 / 1000 |
| `check_icmp` | milliseconds, packet loss | 200,20% / 500,60% |
| `check_redis --mode ping`, `check_postgres --mode ping` | milliseconds | none |
| `check_tls`, `check_ovh --mode domain` | days before expiry | 30 / 7 |
| `check_smtp --cert-warn --cert-crit` | days before expiry | none |
| `check_postgres --mode connections` | % of `max_connections` | 80 / 95 |
| `check_postgres --mode replication-lag` | seconds | 30 / 120 |
| `check_postgres --mode tx-age` | seconds | 60 / 300 |
| `check_postgres --mode database-size` | bytes | none |
| `check_aws --mode cloudwatch`, `check_gcp --mode monitoring`, `check_azure --mode monitor` | unit of the metric | none |

### Credentials of the cloud checks

Set them in the environment of the Poller (or `all-in-one`), never in a `.cfg` file under version control. Give read-only rights.

| Provider | Environment variables | Rights |
| --- | --- | --- |
| AWS | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_REGION` | `ec2:DescribeInstanceStatus`, `rds:DescribeDBInstances`, `cloudwatch:GetMetricStatistics`, `s3:ListBucket` (`s3:GetObject` with `--key`) |
| Google Cloud | `GOOGLE_APPLICATION_CREDENTIALS` (path of the JSON key), `GOOGLE_CLOUD_PROJECT`, or `GOOGLE_OAUTH_ACCESS_TOKEN` | Compute Viewer, Cloud SQL Viewer, Monitoring Viewer, Storage Legacy Bucket Reader; Cloud SQL Admin API enabled |
| OVHcloud | `OVH_APPLICATION_KEY`, `OVH_APPLICATION_SECRET`, `OVH_CONSUMER_KEY`, or `OVH_BEARER_TOKEN` | `GET` on `/me`, `/cloud/project/*`, `/dedicated/server/*`, `/vps/*`, `/domain/*` |
| Azure | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`, `AZURE_SUBSCRIPTION_ID`, or `AZURE_ACCESS_TOKEN` | Reader |
| Scaleway | `SCW_SECRET_KEY` | `InstancesReadOnly`, `RelationalDatabasesReadOnly`, `KubernetesReadOnly` |
| Cloudflare | `CLOUDFLARE_API_TOKEN` | Zone: Read; Load Balancing: Monitors and Pools: Read |

- Docker Compose: file `.env.cloud` next to `docker-compose.yml`. Helm: `poller.extraEnvFrom`, plus `poller.extraVolumes` / `poller.extraVolumeMounts` for the Google Cloud key.
- Several accounts: one command per account, with the options filled from `$USERn$` macros, for example `--access-key $USER5$ --secret-key $USER6$`.
- `--mode status` and `--mode api` need no credentials.
- A missing or stopped resource is CRITICAL. A refused key, a quota or a provider error is UNKNOWN, except for `sts`, `me` and `token`, whose purpose is to check the key.
- Never use `--mode status` as the check of a host: an incident of the provider would mark the host DOWN and hide the alerts of its services. The cloud packs use `--mode api` (`sts` for AWS).
- `check_postgres`: the user needs `GRANT pg_monitor`, otherwise `tx-age` answers UNKNOWN.

## 3. Monitoring Pack Manifest (`pack.json`)

```json
{
  "name": "my-service",
  "version": "1.0.0",
  "description": "Custom monitoring pack for MyService.",
  "category": "application",
  "tags": ["my-service", "http", "tls"]
}
```

Place `commands.cfg`, `templates.cfg`, optional `triggers.cfg`, and `discovery.cfg` alongside `pack.json`. Always prefix all object names with `pack-my-service-`. Give every `$_HOST...$` macro of a command a default value in the host template. The value may be left empty, for an optional password for example.

## 4. Network Discovery Rule Example

```cfg
define discoveryrule {
    discoveryrule_name web-https-nodes
    matches_ports      80,443
    matches_banner     nginx|storefront
    host_template      pack-http-host
    add_host_groups    web-servers
    add_services       HTTP Latency,TLS Expiry
    realm              All
}
```

`matches_banner` is compared with the page title and the `Server` header, ignoring case. It is plain text or a regular expression. A rule matches when one of the ports is open and the banner matches. Leave out `host_template` and `add_services` to only add the machine to a group: it then keeps the default checks of its open ports.
