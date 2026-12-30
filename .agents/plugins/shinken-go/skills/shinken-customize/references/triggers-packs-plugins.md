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
| `builtin://check_json` | `-H`, `-u`, `-p`, `-S`, `-k`, `-m <GET\|HEAD\|POST>`, `-e <codes>`, `--header 'K: V'`, `--bearer <tok>`, `--path <dot.path>`, `--expect`, `--contains`, `-w`, `-c`, `-l`, `--time-warn`, `--time-crit` | `time=<ms>ms`, `<label>=<num>` |
| `builtin://check_smtp` | `-H <host>`, `-p <port>`, `--starttls`, `--implicit-tls`, `-k`, `-e <banner>`, `-w <sec>`, `-c <sec>`, `--cert-warn <days>`, `--cert-crit <days>` | `time=<ms>ms`, `cert_days_left=<days>` |
| `builtin://check_ssh` | `-H <host>`, `-p <port>`, `-e <prefix>`, `-w <sec>`, `-c <sec>` | `time=<ms>ms` |
| `builtin://check_redis` | `-H <host>`, `-p <port>`, `-S`, `-k`, `--user`, `--password`, `--mode <ping\|info>`, `--metric`, `--expect`, `-w`, `-c` | `time=<ms>ms`, `<metric>=<num>` |
| `builtin://check_postgres` | `-H <host>`, `-p <port>`, `-d <db>`, `-U <user>`, `--password`, `--sslmode`, `--mode <ping\|connections\|replication-lag\|database-size\|tx-age>`, `-w`, `-c` | `time`, `conn_pct`, `lag_s`, `db_size_bytes`, `max_tx_age_s` |
| `builtin://check_statuspage` | `-u <url>`, `--component <substr>`, `-k` | `components_total`, `degraded`, `outage`, `incidents`, `time` |
| `builtin://check_aws` | `--mode <sts\|ec2\|rds\|cloudwatch\|s3>`, `--region`, `--access-key`, `--secret-key`, `--session-token`, `--endpoint`, `--instance-id`, `--db-instance`, `--bucket`, `--key`, `--namespace`, `--metric`, `--stat`, `--dimension K=V`, `-w`, `-c`, `-k` | `time`, `events`, `allocated_gb`, `<metric>` |
| `builtin://check_gcp` | `--mode <status\|monitoring\|gce\|cloudsql\|gcs>`, `--project`, `--zone`, `--region`, `--instance`, `--bucket`, `--object`, `--metric-type`, `--filter`, `--product`, `--access-token`, `--credentials-file`, `--endpoint`, `--token-url`, `-w`, `-c`, `-k` | `incidents`, `time`, `<metric>` |
| `builtin://check_ovh` | `--mode <status\|me\|instance\|dbaas\|kube\|dedicated\|vps\|domain>`, `--endpoint <ovh-eu\|ovh-ca\|ovh-us\|url>`, `--app-key`, `--app-secret`, `--consumer-key`, `--bearer-token`, `--project`, `--instance-id`, `--engine`, `--service-id`, `--cluster-id`, `--server`, `--vps`, `--domain`, `--component`, `-w`, `-c`, `-k` | `time`, `days_left` (domain), statuspage metrics |
| `builtin://check_azure` | `--mode <resource-health\|vm\|monitor\|aks>`, `--tenant-id`, `--client-id`, `--client-secret`, `--subscription-id`, `--access-token`, `--resource-group`, `--resource-id`, `--vm`, `--cluster`, `--metric`, `--aggregation`, `--timespan`, `--endpoint`, `--auth-endpoint`, `-w`, `-c`, `-k` | `time`, `<metric>` |
| `builtin://check_scaleway` | `--mode <status\|instance\|rdb\|kapsule>`, `--secret-key`, `--zone`, `--region`, `--instance-id`, `--cluster-id`, `--component`, `--endpoint`, `-k` | `time`, statuspage metrics |
| `builtin://check_cloudflare` | `--mode <status\|token\|zone\|pool>`, `--api-token`, `--zone-id`, `--account-id`, `--pool-id`, `--component`, `--endpoint`, `-w`, `-c`, `-k` | `time`, `healthy_pops`, `total_pops`, statuspage metrics |
| `builtin://check_dummy` | `<exit_code> [message]` | Literal exit code & output |
| `builtin://check_self` | *(none)* | `goroutines=<n>`, `heap_mb=<MB>MB`, `gc_pause_ms=<ms>ms` |
| `builtin://check_sim` | `-mode <ok\|warn\|crit\|flaky\|wave>`, `-metric <name>`, `-base`, `-amp`, `-warn`, `-crit`, `-uom`, `-phase`, `-msg` | Simulated `<name>=<val>`, for demos and shadow tests |

The thresholds of `check_http`, `check_tcp`, `check_dns` and `check_snmp` accept Nagios ranges (`10`, `10:`, `~:10`, `@10:20`).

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

Place `commands.cfg`, `templates.cfg`, optional `triggers.cfg`, and `discovery.cfg` alongside `pack.json`. Always prefix all object names with `pack-my-service-`.

## 4. Network Discovery Rule Example

```cfg
define discoveryrule {
    discoveryrule_name web-https-nodes
    matches_ports      80,443
    matches_banner     (?i)nginx|storefront
    host_template      pack-http-host
    add_host_groups    web-servers
    add_services       HTTP Latency,TLS Expiry
    realm              All
}
```
