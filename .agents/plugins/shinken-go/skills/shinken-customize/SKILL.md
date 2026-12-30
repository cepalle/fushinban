---
name: shinken-customize
description: >-
  Customize and extend Shinken-Go with safe declarative triggers, custom Monitoring Packs,
  built-in pure-Go or path-confined external Poller plugins, Reactionner event handlers and
  webhooks/SMTP notifiers, and Network Discovery rules. Use whenever the user asks to extend
  Shinken-Go behavior, write custom checks/triggers/remediations, or package reusable monitoring packs.
---

# Customize & Extend Shinken-Go

Use this skill to tailor Shinken-Go cleanly without reintroducing unsafe legacy Python monkey-patching or `eval()` triggers.

## Detailed Reference

Read [triggers-packs-plugins.md](./references/triggers-packs-plugins.md) for the full trigger expression grammar, built-in plugin flag matrices, pack manifest schema, and external plugin confinement rules.

## Customization Workflows

### 1. Write Safe Declarative Triggers (`define trigger`)
Replace legacy Python `.trig` scripts with AST-evaluated triggers evaluated before the FSM:
- Supported actions: `set_exit_code`, `set_output`, `add_metric`, `set_business_impact`.
- A condition compares a field with a literal: `state`, `exit_code`, `output`, `host`, `service`, `business_impact` or `metric("name")`, then `==`, `!=`, `<`, `<=`, `>`, `>=`, `=~` (regex) or `!~`. Combine with `&&`, `||`, `!` and parentheses. There are no functions such as `contains()`: write `output =~ "timeout"`.
- Attach via `triggers my-trigger-1,my-trigger-2` on any host or service.

### 2. Create or Install Reusable Monitoring Packs
- List built-in packs: `shinken packs list` (or WebUI → *Monitoring Packs*).
- Install a pack safely (validates + rolls back automatically on failure):
  ```bash
  shinken packs install postgresql --config-dir ./configs/demo
  ```
- Author a custom pack:
  1. Create a folder under `configs/packs/<pack-name>/` (or an external overlay directory mounted via `--packs-dir <dir>` / `SHINKEN_PACKS_DIR=<dir>` for zero-rebuild custom packs; mirror to `internal/packs/data/<pack-name>/` if embedding into the binary) with `pack.json`, `commands.cfg`, `templates.cfg`, optional `triggers.cfg`, and `discovery.cfg`.
  2. Prefix every object name with `pack-<pack-name>-` so packs never collide when installed together.
  3. Run `shinken packs list --packs-dir <dir>` or `go test -race -count=1 ./internal/packs/...` to prove standalone + combined compilation.

### 3. Configure Built-In vs External Poller Plugins
- Prefer built-in pure-Go plugins (`builtin://check_http`, `check_json`, `check_tcp`, `check_dns`, `check_tls`, `check_icmp`, `check_snmp`, `check_nrpe`, `check_smtp`, `check_ssh`, `check_redis`, `check_postgres`, `check_statuspage`, `check_aws`, `check_gcp`, `check_ovh`, `check_azure`, `check_scaleway`, `check_cloudflare`, `check_dummy`, `check_self`).
- When a client requires custom Nagios scripts/binaries:
  1. Place scripts inside a dedicated read-only directory (e.g. `/opt/shinken/plugins`).
  2. Start `poller` / `all-in-one` with `--allow-external-plugins --plugin-dir /opt/shinken/plugins` (path traversal outside `--plugin-dir` is rejected at runtime).
  3. Ensure plugins emit standard Nagios exit codes (`0=OK, 1=WARN, 2=CRIT, 3=UNKNOWN`) and optional `| label=value[UOM];warn;crit;min;max` perfdata.

### 4. Auto-Remediation Event Handlers & Custom Notifications
- Built-in notifiers/remediators on Reactionner:
  - `builtin://notify_smtp` (uses `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT`, `SHINKEN_SMTP_USER`, `SHINKEN_SMTP_PASSWORD`, `SHINKEN_SMTP_FROM`)
  - `builtin://notify_webhook <url>` (JSON payload, tried again only when it is certain that nothing was delivered)
  - `builtin://notify_log`
  - `builtin://remediate_webhook <url>` / `builtin://remediate_log`
- Private addresses are refused by default. To reach an internal mail relay or webhook, set `SHINKEN_NOTIFIER_ALLOWED_CIDRS` (preferred) or `SHINKEN_ALLOW_PRIVATE_NOTIFIERS=true`.
- An external notification script sends the alert once, then exits `0`. Exit `75` only when it is certain that nothing was sent: Shinken-Go then tries again later. With any other code, or a timeout, the alert may have left: it is reported as *unconfirmed* and not sent again.
- Wire `event_handler <command>` and `event_handler_enabled 1` on hosts/services; Reactionner executes on SOFT/HARD transitions and recoveries.

### 5. Author Network Discovery Rules (`define discoveryrule`)
- Map open TCP ports (`matches_ports`) and HTTP title/banner regex (`matches_banner`) to `host_template`, `add_host_groups`, `add_services`, and `realm`.
- Test live via `shinken discover --targets <cidr> --ports <list> --config-dir <dir>` or WebUI → *Discovery*.

## Verification Checklist

- `shinken check-config --config-dir <dir>` passes with zero errors (validates trigger AST syntax, discovery rule `host_template` references, and command references).
- If modifying Go packages or embedded packs: run `go test -race -count=1 ./internal/trigger/... ./internal/packs/... ./internal/plugins/...`.
