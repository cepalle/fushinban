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
    condition    exit_code == 2 && contains(output, "timeout")
    action       add_metric
    target       slo_breach
    value        1
    enabled      1
}
```

- **Variables**: `state` (`"UP"`, `"DOWN"`, `"OK"`, `"WARNING"`, `"CRITICAL"`, `"UNKNOWN"`), `exit_code` (`0..3`), `output`, `host`, `service`, `business_impact`.
- **Functions**: `metric("label")`, `has_metric("label")`, `contains(str, sub)`, `startswith(str, prefix)`, `matches(str, regex)`.
- **Value placeholders**: `$OUTPUT$`, `$HOST$`, `$SERVICE$`, `$STATE$`, `$EXIT_CODE$`.
- **Actions**: `set_exit_code` (`0..3`), `set_output`, `add_metric` (uses `target` as metric name), `set_business_impact` (`0..5`).

## 2. Pure-Go Built-In Plugins Matrix

| Command URI | Supported Flags | Output / Perfdata |
| --- | --- | --- |
| `builtin://check_http` | `-H <host>`, `-u <path/url>`, `-p <port>`, `-S` (HTTPS), `-k` (insecure), `-e <status>`, `-s <substr>`, `-w <sec>`, `-c <sec>` | `time=<ms>ms`, `size=<B>B` |
| `builtin://check_tcp` | `-H <host>`, `-p <port>`, `-w <ms>`, `-c <ms>` | `time=<ms>ms` |
| `builtin://check_dns` | `-H <domain>`, `-a <expected_ip_substr>` | `time=<ms>ms` |
| `builtin://check_tls` | `-H <host>`, `-p <port>`, `-w <days>`, `-c <days>`, `-k` | `days_left=<d>d` |
| `builtin://check_icmp` / `check_ping` | `-H <host>`, `-n <count>`, `-p <tcp_port>`, `-tcp-fallback`, `-w <rta,pl%>`, `-c <rta,pl%>`, `-t <sec>` | `rta=<ms>ms`, `pl=<pct>%` |
| `builtin://check_snmp` | `-H <host>`, `-p <udp_port>`, `-C <community>`, `-o <oid>`, `-w <num>`, `-c <num>`, `-s <substr>`, `-l <label>` | `<label>=<val>` |
| `builtin://check_nrpe` | `-H <host>`, `-p <port>`, `-c <cmd>`, `-a <args>`, `-n` (no-TLS), `-S` (TLS), `-k` | Upstream NRPE output + perfdata |
| `builtin://check_dummy` | `<exit_code> [message]` | Literal exit code & output |
| `builtin://check_self` | *(none)* | Go runtime goroutines & heap MB |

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
