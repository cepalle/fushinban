<!-- Copy of docs/en/playbooks.md. Change that file, then run: node site/scripts/references.mjs -->

# Operator playbooks

Practical workflows for day-to-day operations: triaging an outage in five minutes, navigating the Web Console from the keyboard, and designing a low-noise alerting model with business impact and error budgets.

## 5-minute incident triage playbook

When a pager fires or the unhandled counter spikes, follow this repeatable sequence to isolate the root cause instead of chasing downstream symptoms:

### Minute 0–1: Measure the blast radius

1. Open *Overview* (or your team's *On call* dashboard) and check the top unhandled root problems alongside *Cluster Daemons* health.
2. If many hosts are affected, jump into *Explorer*, switch to *To handle*, and compare *Squares* (full fleet view) or *Cards* (realm / host group summary). Click *What is wrong here?* to inspect the worst-hit scope without leaving the grid.

### Minute 1–2: Collapse alert storms by symptom

1. Open *Root Problems* and keep the default *Group by* *Symptom* grouping, with *Only what nobody handles* enabled.
2. Shared failures (a stopped NTP daemon, an expired certificate, a stalled network link) collapse into one symptom line showing the count of affected hosts, suppressed downstream impacts, and common realms or host groups.

### Minute 2–3: Inspect the automated diagnosis

1. Click the highest-impact symptom or root cause to open the side *Details* panel.
2. Read the clues from top to bottom:
   - **Where it comes from**: checks whether an upstream parent host is down, whether sibling checks failed simultaneously, whether a metric crossed its threshold, or whether a `.cfg` file changed shortly before.
   - **From the cause to here**: verifies you are looking at the true cause rather than an impacted child.
   - **Around the start**: compares exact state transition timestamps against recent configuration revisions.
   - **Same symptom elsewhere**: reveals whether the issue is localized to one host or spread across a group.

### Minute 3–4: Stabilize and communicate

1. If you are taking ownership of a multi-host symptom, use the Symptom Inspector's *Acknowledge them all*, *Quick Snooze All*, *Force Recheck All*, or *Put them all in downtime* (with your ticket ID in the comment; set `sticky` so the acknowledgement clears automatically upon recovery). From any Explorer scope, the Group Inspector offers *Ack Unhandled*, *Force Recheck*, and *Schedule Group Downtime* directly. For a single transient item you are actively fixing, use 1-click *Snooze* (`30m` / `2h` / `8h`) or press `a` / `s` / `d` / `r` directly from the keyboard.
2. Open *Export Brief* inside the Object, Group, or Symptom Inspector (or the full-page *Diagnosis* card) to *Copy Markdown* (Slack/GitHub/Jira-ready), *Copy Plain Text*, or *Download Postmortem (.md)* with blast radius, findings, timeline, annotations, and follow-up checklist, or click *Copy link* in the *Details* header to share the exact panel state.
3. For complex outages, open *Topology & Graph* → *Impact DAG* and filter by *Root:*, *Realm:*, or *Problems only* to confirm which business services are impacted.

### Minute 4–5: Verify recovery and close the loop

1. After applying a fix on the affected server, click *Check now* (or *Force Check*) to verify recovery without waiting for the next `check_interval`.
2. Review *History & Audit* to confirm all alerts were delivered (and check for any unconfirmed notifications after a network blip).
3. Check *Reports & SLA* → *SLA Compliance* to inspect the remaining error budget burn-down, multi-window *Burn Rate* (`1h` / `6h` / `24h`), and exhaustion *Forecast* for the impacted service.

## Keyboard shortcuts

Move through the Web Console without leaving the keyboard:

| Context | Shortcut | Action |
| --- | --- | --- |
| Anywhere | `Ctrl+K` or `Cmd+K` | Open or toggle the *Operator Command Palette* (*Global quick search*) |
| Anywhere (outside inputs) | `/` | Open the *Operator Command Palette* |
| Anywhere (outside inputs) | `?` | Open the *Keyboard Shortcuts* cheat sheet |
| Anywhere | `Esc` | Close the active modal, *Details* panel, fullscreen widget, or *Wall Mode* |
| Command Palette | `>` | Filter *Quick Actions* (theme, *Wall Mode*, language, sidebar rail, *Refresh Data*) |
| Command Palette | `!` | Filter open *Unhandled Problems* |
| Command Palette | `g:` | Jump to *Groups & Realms* in *Explorer* |
| Command Palette | `d:` or `v:` | Jump directly to *Dashboards* (saved dashboards also match global searches) |
| Command Palette | `ArrowUp` / `ArrowDown` | Move through matching results and *Recent* items |
| Command Palette | `Enter` | Open the selected page, host, service, or dashboard |
| Command Palette | `Shift+Enter` | Open the matched object or group directly in the docked *Details* inspector |
| *Explorer* | `j` / `k` | Move active highlight across visible nodes (*Squares*, *Cards*, *Lines*) |
| *Explorer* | `Enter` / `i` | Drill into or open the active node (`Enter`), or inspect it in the *Details* panel (`i`) |
| *Root Problems*, *Event Console*, *Hosts* & *Services* | `j` / `k` | Move active triage highlight down or up |
| *Hosts* & *Services* | `Space` | Toggle bulk selection checkbox on the active row |
| *Root Problems*, *Event Console*, *Hosts* & *Services* | `Enter` | Open active item in the *Details* inspector |
| *Root Problems*, *Event Console*, *Hosts* & *Services* | `a` | Acknowledge active problem item (`operator`+) |
| *Event Console* | `s` | Open 1-click *Snooze* menu for the active problem row (`operator`+) |
| *Root Problems*, *Event Console*, *Hosts* & *Services* | `d` | Schedule downtime for active item (`operator`+) |
| *Root Problems*, *Event Console*, *Hosts* & *Services* | `r` | Force recheck on active item (`operator`+) |
| Details panel (resize handle) | `ArrowLeft` / `ArrowRight` | Resize the docked *Details* panel |
| Details panel (resize handle) | `Home` | Reset the docked *Details* panel width to default |
| Details panel / Explorer | Browser *Back* (`Alt+Left`) | Step back to the previous inspected object, symptom, or Explorer breadcrumb |
| SRE Performance Charts | Pointer drag | Brush drag-to-zoom into an exact time window (*Reset zoom* clears) |
| Perfdata, SLA trend & State History | `ArrowLeft` / `ArrowRight` / `Home` / `End` / `Esc` | Scrub samples, daily SLA bars, or roving *State transition timeline* segments |
| State History timeline | `Enter` or `Space` | Highlight and scroll straight to the focused transition row |
| Impact Graph (*Find node…*) | `Enter` / `Shift+Enter` | Pan to next or previous matching node |
| Impact Graph (node) | `Ctrl+Click` | Open the node's full host or service page instead of the *Details* panel |
| Dashboard editor | `Ctrl+Z` | Undo last layout change (up to 30 steps; `Cmd+Z` on macOS) |
| Dashboard editor | `Ctrl+Shift+Z` or `Ctrl+Y` | Redo layout change (`Cmd+Shift+Z` on macOS) |
| Dashboard editor (resize corner) | `ArrowLeft` / `ArrowRight` | Shrink or widen the focused widget by 1 column (`2`–`12`) |
| Dashboard editor (resize corner) | `ArrowUp` / `ArrowDown` | Shrink or grow widget height by 1 step (`80px`, `0` = auto) |
| Config file editor | `Ctrl+S` or `Cmd+S` | Trigger *Save & Hot Reload* |
| Config file editor | `Tab` | Insert 2 spaces at cursor |
| Config file editor | `Esc` | Exit the code editor textarea |
| *Livestatus* & *Operations* (*External Command Pipe*) | `Ctrl+Enter` | Execute the active LQL query or external command (`Cmd+Enter` on macOS) |

### Power-user tips

- **Share exact views by URL**: *Explorer*, *Root Problems*, *Hosts*, *Services*, *Downtimes & Comments*, *Service Weather*, *History & Audit*, *Topology & Graph*, *Reports & SLA*, *Config & Validator*, *Discovery*, and *Dashboards* (`?scope=...&range=...`) mirror their state in the URL. Send the address directly in chat.
- **Bookmark recurring queries**: Use *Saved filters* on list pages to store team-specific filters (for example `realm=Europe` + `unhandled=true`) with one click.
- **Pin any view to a board**: Click *Add to a dashboard* on *Explorer* or *Root Problems* to turn your current filter into a live dashboard card.
- **Dedicate a wall screen**: Toggle *Wall Mode* on *Explorer*, *Root Problems*, *Topology & Graph*, or any *Dashboard* to hide navigation chrome on NOC TVs.

## NOC Wall TV playlist

Turn any browser display into a hands-free rotating NOC screen without external scripts:

1. Create two or more boards on *Dashboards* (for example a *Control room* board, a *Team or realm* board, and an *SLA and performance* board).
2. On *All dashboards*, click *TV Playlist* to enter *Wall Mode* and cycle every visible board every 30 seconds (`/portals?playlist=all&every=30`), or bookmark a curated subset with a custom dwell time (`5`–`600` seconds):

```text
https://monitoring.example.com/portals?playlist=<view-id-1>,<view-id-2>&every=30
```

3. Move the pointer during an incident to reveal the auto-hiding bottom HUD and click *Pause playlist* (or jump with *Previous dashboard* / *Next dashboard*), then resume rotation once the bridge call ends. See [Dashboards](./dashboards.md#refresh-cadence-and-wall-mode-tv-playlists) for details.

## Alert-fatigue and business impact modeling

Default Nagios configurations often page operators dozens of times for a single outage. Combine six Fushinban features to cut noise down to one actionable alert per real incident:

### 1. Suppress downstream symptoms with topology

Link every host to its upstream router, switch, or hypervisor with `parents`, and declare cross-host application dependencies with `define servicedependency` (enable `soft_state_dependencies` where appropriate). When `core-router-eu` goes `DOWN`, every host behind it becomes a suppressed impact and sends zero alerts.

### 2. Rank incidents by `business_impact`

Assign `business_impact` from `0` (informational) to `5` (revenue-critical) on user-facing services and core infrastructure. Fushinban automatically escalates a root cause's effective business impact to the highest impact among everything it breaks, so a failing switch behind a `business_impact 5` checkout service immediately rises to the top of *Root Problems*.

### 3. Model redundancy with `bp_rule`

Do not page on-call engineers when one node out of a four-node stateless pool restarts. Aggregate redundant tiers with a `bp_rule` service using `N of:`, `50% of:`, or `-1 of:` thresholds, and enable `business_rule_smart_notifications` and `business_rule_downtime_as_ack`:

```cfg
define service {
    host_name                         business-services
    service_description               Web Frontend Pool
    check_command                     bp_rule!3,1,2 of: g:web-servers,HTTP
    business_impact                   5
    business_rule_smart_notifications 1
    business_rule_downtime_as_ack     1
    business_rule_output_template     $STATUS$: $($FULLNAME$ is $SHORTSTATUS$ )$
}
```

Test expressions interactively before saving on the *Business Indicators* page (`POST /api/v1/bp-rules/preview`): insert live hosts or services with *Insert host / service ref*, test failover quorum locally in the *Visual Logic Tree & What-If Simulator* (`LIVE → CRITICAL → WARNING → OK`), and stage the resulting block directly with *Stage to Draft*.

### 4. Route alerts by importance with `notificationway`

Split each contact's delivery channels so low-impact warnings go to e-mail during working hours while `min_business_impact 4` and `5` incidents wake the on-call rotation 24×7:

```cfg
define notificationway {
    notificationway_name          pager-urgent
    host_notification_period      24x7
    service_notification_period   24x7
    host_notification_options     d,u,r
    service_notification_options  c,r
    host_notification_commands    notify-chat
    service_notification_commands notify-chat
    min_business_impact           4
}

define notificationway {
    notificationway_name          email-daytime
    host_notification_period      workhours
    service_notification_period   workhours
    host_notification_options     d,u,r
    service_notification_options  w,c,u,r
    host_notification_commands    notify-mail
    service_notification_commands notify-mail
    min_business_impact           1
}
```

Pair this with time-based `define escalation` (`first_notification_time 30m`) to escalate unacknowledged high-impact incidents automatically.

### 5. Absorb planned noise with modulations and maintenance checks

- Use `define resultmodulation` (`fushinban_critical_is_warning 1`) or `define macromodulation` to relax thresholds during nightly batch windows instead of disabling monitoring completely.
- Use `define businessimpactmodulation` to raise `business_impact` during peak trading hours and lower it overnight.
- Use `maintenance_period` or `maintenance_check_command` in `.cfg` files (see [Configure](https://cepalle.github.io/fushinban/docs/configuration/#planned-maintenance)), or schedule group/propagating downtimes (`POST /api/v1/downtimes/group`) and DST-safe *Recurring Schedules* (*Downtimes & Comments* → *Recurring Schedules*, `/api/v1/recurring-downtimes`) directly from the Web Console or API without editing configuration files.

### 6. Alert on SLA error budgets instead of transient blips

For services with strict uptime commitments, declare `fushinban_sla_*` directives directly on the service or `bp_rule`:

```cfg
define service {
    use                          critical-service
    host_name                    business-services
    service_description          Checkout Revenue Flow
    check_command                bp_rule!payment-gw-01,Gateway Link & cache-01,Redis Hit Ratio
    fushinban_sla_target         99.9
    fushinban_sla_window         30d
    fushinban_sla_period         24x7
    fushinban_sla_warning_margin 0.05
}
```

Fushinban tracks availability continuously, generates a companion `SLA` check, and evaluates Google SRE Workbook Chapter 5 multi-window burn rates on live windows:

- **Fast Burn** (`fast_burn`: `1h` and `6h` >= `14.4x`) or **Budget Exhausted** (`exhausted`) escalates the companion `SLA` check to `CRITICAL` for immediate paging.
- **Slow Burn** (`slow_burn`: `6h` and `24h` >= `6.0x`) escalates the companion `SLA` check to `WARNING` for ticket-driven remediation.
- Performance data appends `burn_rate_1h`, `burn_rate_6h`, and `burn_rate_24h`, while *Reports & SLA* → *SLA Compliance* and the dashboard *SLA Compliance* widget (`sla_summary`) sort burning targets to the top with live exhaustion forecasts (*Exhausts in …*).

> [!TIP]
> You can test prospective SLA targets across your whole estate before editing `.cfg` files by enabling *Simulate default target for unconfigured objects* on the *Reports & SLA* → *SLA Compliance* tab.

## Troubleshooting missing alerts and satellite drift

When an expected alert never arrived — or an unexpected page woke someone — trace routing and cluster sync systematically before editing configuration files.

### 1. Dry-run routing with the Notification Routing Simulator

1. Open the host or service detail page and click *Simulate Alerts* (or open *Operations* → *Notification Routing Simulator & Live Delivery Diagnostics*).
2. Choose the *Simulated State*, *Notification Type*, *Notification # (Escalation)* (for example `2` or `3` to test escalation bands), and optionally set *At Time (optional — test off-hours or contact downtime)* to replay an off-hours incident or contact silence, then click *Simulate Routing*.
3. Inspect the verdict banner and *Object Suppression Gates*: check whether `notifications_disabled`, `in_downtime`, `acknowledged`, `flapping`, `is_impact`, `host_down`, `dependency_suppressed`, `outside_notification_period`, `first_notification_delay`, `state_option_not_enabled`, or `problems_held` blocked the alert.
4. Inspect *Matched Escalations:* and the per-contact table (*Eligible* vs *Blocked*) to see which contact-level gate (`contact_downtime`, `outside_contact_period`, `min_business_impact`, `option_mismatch`, `minimum_importance`, `contact_notifications_disabled`, or `no_matching_notification_way`) filtered a recipient and which *Notification Ways & Commands* matched.

### 2. Verify live delivery safely (admin)

Once a contact resolves as *Eligible*, administrators can click *Send Test Alert* directly on that contact's row (or fill the *Live Test-Alert Delivery* form) to send a synthetic `[FUSHINBAN TEST]` alert through the contact's compiled built-in notifier channel (`notify_log`, `notify_webhook`, or `notify_smtp`, protected by `netguard.SafeDialer`). Inspect the returned status, channel, latency, and redacted output or error without mutating live object state or risking shell execution.

### 3. Clear satellite config drift immediately (admin)

If changes applied to the Arbiter are not reflected on a Poller, Scheduler, Reactionner, Receiver, or Broker:

1. Open *Topology & Graph* → *6 Daemons* and look for amber `DRIFT` badges, *sync retry* counters (`needs_config_streak`), and any *Last config push error:* box (`last_push_error`).
2. Resolve the underlying cause (TLS certificate mismatch, firewall rule, or dead peer process).
3. Click *Resync Config* on the drifted satellite card to bypass Arbiter backoff timers and push the current configuration slice immediately (for passive DMZ satellites, the push is queued for the satellite's next pull).

```bash
# Simulate routing for a service at a specific off-hours timestamp
curl -s -X POST http://localhost:8090/api/v1/notifications/simulate \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"host_name":"web-01","service_desc":"HTTP Latency","state":"CRITICAL","notification_type":"PROBLEM","notification_number":1,"timestamp":"2026-04-15T02:30:00Z"}'

# Dispatch a safe synthetic test alert to an eligible contact (admin)
curl -s -X POST http://localhost:8090/api/v1/admin/notifications/test \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"contact_name":"oncall-sre","channel":"notify_webhook","message":"On-call delivery check"}'

# Force an immediate targeted config push to a drifted satellite (admin)
curl -s -X POST http://localhost:8090/api/v1/topology/daemons/poller-eu-01/resync \
  -H "Authorization: Bearer $TOKEN"
```

## Diagnosing checks and scheduling recurring maintenance

### 1. Inspect resolved check commands and macro provenance

When a check returns `UNKNOWN`, fails authentication, or uses an unexpected threshold:

1. Open the host or service detail page and click *Inspect Check* (jumping straight to *Operations* → `#check-diagnostics`), or call `POST /api/v1/checks/inspect`.
2. Review the active command name (including any active `checkmodulation` or `macromodulation` override), the copyable redacted command line, scheduling/retry/poller metadata, and the *Macro Provenance* table (`host`, `service`, `host_custom_var`, `service_custom_var`, `macro_modulation`, `arg`, `user_macro`, `on_demand`, `unresolved`). Secret values (`$USERn$`, secret custom variables, sensitive flags) stay masked as `[REDACTED]`.
3. Admins and delegated config editors can supply *Command Override (optional)* (`command_override`) to preview unsaved threshold or argument tweaks before editing `.cfg` files.

### 2. Run a non-mutating built-in probe live (admin)

If the effective check uses a built-in `builtin://` plugin, administrators can click *Run Live Test Check* (`POST /api/v1/admin/checks/test`) with a timeout between `1` and `15` seconds to execute a single non-mutating probe directly under the server's `netguard` SSRF policy (external OS binaries and shells remain disabled, concurrency is capped at 4, zero live state/history/perfdata/notifications are written, and a secret-free `TEST_CHECK` audit event is recorded). Inspect the exit code, latency, redacted output / *Long Output*, and parsed Nagios *Perfdata & Threshold Evaluation* table (`ok` / `warning` / `critical`).

### 3. Schedule group, propagating, and recurring maintenance windows

- **One-off group or propagating maintenance**: on *Downtimes & Comments*, click *Schedule Downtime* and select a `hostgroup`, `servicegroup`, or `realm` target (`POST /api/v1/downtimes/group`, up to 5,000 in-scope targets), optionally enabling *Include services on matching hosts* (`include_services`) and cycle-safe parent→child *Propagate to child hosts* (`propagate`).
- **First-class recurring schedules**: open *Downtimes & Comments* → *Recurring Schedules* (`?tab=recurring`) to define *Daily*, *Weekly*, or *Monthly* windows in an explicit IANA timezone (DST-safe, *Fixed* or *Flexible*), verify the *Next 5 Occurrences* preview (`POST /api/v1/recurring-downtimes/preview`), and save (`POST /api/v1/recurring-downtimes`). The active Broker auto-materializes windows 48 hours ahead under an HA lease without re-creating cancelled occurrences.

```bash
# Inspect effective command, modulations, and macro provenance (viewer+)
curl -s -X POST http://localhost:8090/api/v1/checks/inspect \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"host_name":"web-01","service_desc":"HTTP Latency"}'

# Run a non-mutating one-shot built-in probe with a 10s timeout (admin)
curl -s -X POST http://localhost:8090/api/v1/admin/checks/test \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"host_name":"web-01","service_desc":"HTTP Latency","timeout_sec":10}'

# Schedule a propagating hostgroup downtime including services (operator+)
curl -s -X POST http://localhost:8090/api/v1/downtimes/group \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"target_type":"hostgroup","target_name":"db-cluster","include_services":true,"propagate":true,"comment":"Planned storage patching"}'

# Preview and create a DST-safe weekly recurring maintenance schedule (operator+)
curl -s -X POST http://localhost:8090/api/v1/recurring-downtimes/preview \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"schedule_kind":"weekly","weekdays":[0],"start_hour":2,"start_minute":0,"duration_minutes":120,"timezone":"Europe/Paris","count":5}'

curl -s -X POST http://localhost:8090/api/v1/recurring-downtimes \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"Weekly DB Patching","target_type":"hostgroup","target_name":"db-cluster","include_services":true,"schedule_kind":"weekly","weekdays":[0],"start_hour":2,"start_minute":0,"duration_minutes":120,"timezone":"Europe/Paris","fixed":true,"comment":"Sunday patching window","enabled":true}'
```
