<!-- Copy of docs/en/console.md. Change that file, then run: node site/scripts/references.mjs -->

# Web Console

From a figure on a wall to the line of output that explains it. Everything shown in the Web Console is clickable, updates live over Server-Sent Events (SSE), and obeys your role and contact scope.

## Global navigation and workspace tools

The top bar and sidebar footer stay available across all 19 pages:

- **Live SSE status pill** (`LIVE SSE` / `RECONNECTING` / `DISCONNECTED`): shows whether browser updates are streaming in real time or falling back to polling.
- **Unhandled problems badge**: red counter next to *Root Problems* (and in the browser tab title) showing how many root causes have not been acknowledged or placed in downtime yet.
- **Operator Command Palette** (`Ctrl+K`, `Cmd+K` or `/`): upgraded global launcher searching pages, hosts, services, dashboards, realms, groups, and live root problems, with a **Recent** history section when empty. Type a prefix to scope results immediately:
  - `>` — *Quick Actions* (toggle dark/light theme, toggle *Wall Mode*, switch EN/FR language, collapse/expand the sidebar rail, or *Refresh Data*).
  - `!` — *Unhandled Problems* (filter open unhandled root causes from anywhere).
  - `g:` — *Groups & Realms* (jump directly into *Explorer* for a realm, host group, or service group).
  - `d:` — *Dashboards* (jump straight to any visible dashboard).
  - Press `Enter` to open the full target page, or `Shift+Enter` to open a matched object or group directly in the docked *Details* inspector without leaving your current view.
- **Saved Filters** (*Saved filters*): bookmark the current search, scope, and sort settings on *Explorer*, *Root Problems*, *Hosts*, or *Services* for yourself, or share them with everyone (admins).
- **Wall Mode** (*Wall Mode*): hides the sidebar and top chrome for NOC displays and wall monitors.
- **Date Format, Theme and Language**: switch Nagios timestamp formatting (*Date format*), toggle dark/light theme, change between English and French, or open the classic *Nagios Classic UI* (`/nagios/cgi-bin/tac.cgi`) from the sidebar footer.

See the [Operator playbooks](./playbooks.md#keyboard-shortcuts) for the complete keyboard shortcut list.

## Sidebar groups and all 19 pages

The sidebar organizes the Web Console by task, from live incident response at the top to administration at the bottom. Each group can be collapsed and remembers its state.

### Monitor

| Page | Purpose |
| --- | --- |
| *Overview* | Tactical summary of hosts, services, root problems, suppressed impacts, cluster daemons, top symptoms, and the live SSE *Live Brok Stream* |
| *Root Problems* | Actionable root causes sorted by effective business impact, grouped by symptom/check/host/group/realm or listed *One by one*, with keyboard triage, 1-click *Snooze*, bulk actions, and CSV export |
| *Explorer* | Hierarchical drill-down across realms, host groups, service groups, business impacts, checks, hosts, and services in *Squares*, *Cards*, or *Lines* |
| *Event Console* | Unified operator tray pinning open root problems permanently at the top above paginated state transitions and notifications, with keyboard triage and deduplicated *Bulk Recheck*, *Bulk Ack*, and *Bulk Downtime* |
| *Hosts* | Paginated host inventory with reachability, realm, host group filters, and multi-select *Bulk Recheck*, *Bulk Ack*, and *Bulk Downtime* |
| *Services* | Paginated active, passive, and `bp_rule` service inventory with *BP Rules only* toggle and bulk actions |
| *Downtimes & Comments* | Global table of active/scheduled maintenance windows, operator comments, and active acknowledgements with one-click cancellation or removal |

### Analyze

| Page | Purpose |
| --- | --- |
| *Dashboards* | Free-form 12-column dashboards with 4 starter templates, 6 widget types, Undo/Redo, fullscreen focus, refresh cadence/pause, Wall-Mode TV playlists, JSON editor, URL overrides, and contact-group sharing. See [Dashboards](./dashboards.md) |
| *Service Weather* | At-a-glance weather tiles (*Storm*, *Overcast*, *Partly Cloudy*, healthy) grouped by realm, host group, service group, or business impact |
| *Business Indicators* | Live *Cluster Rule Builder* to write, normalize, preview (`POST /api/v1/bp-rules/preview`), and stage `bp_rule` services into a Change Draft, plus a table of active indicators |
| *Topology & Graph* | Two tabs: *6 Daemons* (live Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker health, `config_hash` sync with amber `DRIFT` badges, held/unconfirmed alert indicators) and *Impact DAG* (interactive pan/zoom causal graph with `realm` & `problems_only` filters, node finder, *Fit view*, overview minimap, and *Accessible Node List*) |
| *History & Audit* | Paginated *State Alerts*, *Notifications*, and (for admins) *Audit Log* with search across hosts, actors, actions, and outputs |
| *Reports & SLA* | Four URL-synced tabs: *Availability / SLA* (Nagios 4 breakdown, optional *Include SOFT states*), *Alert Summary*, *Histogram* (hourly/daily state transitions), and *SLA Compliance* (actual-vs-target daily bars, error budget burn-down, *Outages* → *History* drill-downs, CSV export, and default-target simulation) |

### Configure

| Page | Purpose |
| --- | --- |
| *Config & Validator* | Live configuration workbench with *Hot Reload Arbiter* and six tabs: *File Editor* (*Write* / *Diff Preview*, dry-run *Validate*, `Ctrl+S`, snippet inserter, click-to-line errors, confirmed *Rollback* with *Diff vs current*), *Object Forms* (schema forms, inheritance provenance, bulk attribute edit), *Change Drafts* (colorized diffs, validate, submit, approve & apply), *Validator Sandbox*, *Legacy Importer*, and *Compiled Objects* (provenance *Open source file* jump) |
| *Monitoring Packs* | Browse all 15 built-in packs (plus custom `--packs-dir` packs), preview every `.cfg` file before installing, and install or reinstall in one click (admins) |
| *Discovery* | Three panels for administrators: *Launch Discovery Scan* (CIDR/port scan + rule matching + `.cfg` preview & apply), *Scheduled Inventory Sources* (`define fushinban_source` status, delta counts, *Run Now*, and draft review), and *Host Analyzer* (single-host SNMPv2c / WinRM inspection) |

### Administer

| Page | Purpose |
| --- | --- |
| *Operations* | *Contact Downtimes* (silence alerts for one person on leave), *Nagios / Shinken External Command Pipe* (run raw external commands with quick templates), and *SQL Storage Retention & Hourly Rollup* (live row counts, TTL overrides, and on-demand rollup/prune for admins) |
| *Livestatus* | Interactive *Livestatus Query Console* with preset LQL queries (*Root Problem Hosts*, *Critical / Warning Services*, *BP Rule Services*, *Stats by Service State*, *Cluster Status*) and switchable *Table view* / *JSON view* |
| *Users & RBAC* | Admin-only account management: create/edit/delete users, assign `viewer`/`operator`/`admin` roles, bind `contact_name` visibility scopes, and grant delegated config editing |

## From the whole to the detail (Explorer)

The *Explorer* shows one level at a time: realms, host groups, service groups, business impacts, checks, hosts, and services. Click an element to drill into it, or click the corner inspector icon to view its details without leaving the current level. The breadcrumb trail at the top brings you back up, and the worst problems sort first.

![Scale Explorer page of the Web Console showing Host groups in Cards view with live health bars and unhandled problem counts](console:explorer "Explorer lets operators pivot across realms, host groups, service groups, business impacts, checks, hosts, and services in Squares, Cards, or Lines with live health bars.")

| To see | Choose |
| --- | --- |
| Hundreds of elements at once | *Squares*: one coloured square each, hover for state |
| What each of them holds | *Cards*: state bar, health percentage, unhandled count |
| Figures to compare | *Lines*: tabular counts and oldest problem timestamp |

Filter pills narrow the view to *Everything*, *With problems*, or *To handle*, alongside name search, state filter chips, and sort order (*Worst first*, *Most problems first*, *Largest first*, *By name*). Click *What is wrong here?* to open the Group Inspector for the current breadcrumb scope, or *Add to a dashboard* to pin the view as a status widget. The URL holds every selection and filter: share the link and another operator sees the exact same view.

## The details panel (Inspector) and Diagnosis

Clicking any group, symptom, host, or service opens the *Details* panel docked beside the page on wide screens (or as a slide-over drawer on narrow screens) without losing your scroll position or filters. Press `Esc` to close it, and use your browser's *Back* button to step back through previous targets inside the panel.

The Inspector adapts to three target kinds:

- **Group Inspector**: opens from *What is wrong here?* or any Explorer group card — shows totals (*to handle*, *Handled*, *Impacts*, *Hosts down*), top problem symptoms inside that scope, and links to *Open in the explorer* or *Its problems*.
- **Symptom Inspector**: opens from a grouped row in *Root Problems* — shows the shared check output, *First one* / *Latest one* timestamps, common host groups/realms (*In common:*), a *Where* distribution bar chart by host group, paginated affected objects, and group-wide *Acknowledge them all* / *Put them all in downtime* actions.
- **Object Inspector**: opens from any host or service — runs automated *Diagnosis* (`GET /api/v1/diagnosis`) and presents:
  - **Where it comes from**: ranked causes, clues, and facts (upstream failing parent/host, concurrent host check failures, crossed metric thresholds, missing plugin binary or permissions, recent configuration file edits with author, or recurring 7-day history).
  - **From the cause to here**: the causal chain linking the upstream root problem down to this object.
  - **Around the start**: chronological timeline of state transitions and config changes just before and after the failure began.
  - **What suffers from it**, **Same symptom elsewhere**, and **Began at the same time**.
  - Live output, SRE performance charts with warning/critical thresholds, and notes/links from [configuration](https://cepalle.github.io/fushinban/docs/configuration/#links-and-notes-for-operators).

From the Object Inspector you can trigger *Check now*, *Acknowledge*, 1-click *Snooze* (`30m` / `2h` / `8h`), *Downtime*, open the *Full page* detail view, or click *Copy the summary* to copy the state, diagnosis findings, and direct link as plain text for a ticket or incident chat.

> [!NOTE]
> Automated diagnosis findings are clues correlated from live states, recent events, thresholds, and configuration history. Always verify on the target system before running destructive remediation.

## SRE performance charts, Reports & SLA, and State History

Host and service detail pages, the docked Object Inspector, and *Reports & SLA* share consistent interactive telemetry controls built for incident investigation:

![Service detail page of the Web Console showing HTTP Latency, runtime toggles, operator actions, and an SRE performance chart with WARN and CRIT threshold bands](console:service "Full service detail page with current state, runtime toggles, operator command bar, and SRE performance chart showing WARN/CRIT shaded threshold bands, min/avg/p95/max/last stats, and zoom controls.")

- **Y-axis scale & threshold bands**: switch between *Data*, *Thresholds*, and *Zero* on any performance chart. When `WARN` or `CRIT` thresholds sit inside the viewport, shaded warning and critical bands highlight breach zones; when thresholds fall outside the current data range, clickable off-scale `WARN` / `CRIT` badges appear in the header — click one to jump straight to *Thresholds* scale.
- **SRE summary statistics & rollups**: every chart header computes live `min`, `avg`, `p95`, `max`, and `last` values alongside the `hourly min/max band` badge on rolled-up multi-day windows.
- **Brush drag-to-zoom & keyboard scrubbing**: drag horizontally across a chart to zoom into an exact `from` / `to` window (clear with *Reset zoom*), or focus the chart SVG and scrub point by point with `ArrowLeft`, `ArrowRight`, `Home`, `End`, and `Esc`.
- **Multi-metric overlay**: on host and service detail pages, check additional metric checkboxes to compare multiple series simultaneously — metrics are automatically split by unit so incompatible scales never collide. Click *Single metric* to return to the primary series.
- **Roving keyboard State History timeline**: the horizontal *State transition timeline* bar above recent transitions shows a floating popover with state, `HARD`/`SOFT` type, duration, timestamp, and check output. Move across segments with `ArrowLeft`, `ArrowRight`, `Home`, `End`, and `Esc`, and press `Enter` or `Space` (or click a segment) to highlight and scroll straight to that transition row.
- **URL-synced Reports & SLA**: every tab, `from` / `to` range, host and service filter, `include_soft`, histogram `bucket`, and simulated `sla_target` syncs to the URL. On *SLA Compliance*, the daily availability chart draws actual-vs-target bars against a dashed target line, formats remaining error budget in human durations, and provides a per-row *History* button under *Outages* to drill directly into *History & Audit* filtered to that object and period.

## Keyboard-first incident triage and bulk actions

*Root Problems* groups failures sharing the same symptom: the same check producing the same kind of output. An NTP server outage becomes one row instead of three hundred. You can also group by *Check*, *Host*, *Host group*, *Service group*, *Realm*, or switch to *One by one*.

![Root Problems page of the Web Console with the docked Details Diagnosis panel, quick-snooze menu, and packet-loss threshold chart](console:problems "Root Problems isolates each cause with keyboard triage hints, urgency borders, 1-click Quick-Snooze, and the docked Details Diagnosis inspector.")

- **Keyboard-first triage**: on both *Root Problems* and *Event Console*, press `j` and `k` to move the active highlight down and up, `Enter` to open the active row in the *Details* inspector, `a` to acknowledge, `d` to schedule downtime, and `r` to force a recheck (operator/admin roles only; disabled while typing or inside modals).
- **1-click Quick-Snooze**: click *Snooze* on any problem row or inside the Object Inspector to dispatch a `30m`, `2h`, or `8h` sticky expiring acknowledgement (`expire_time` via `POST /api/v1/commands/acknowledge`) without filling out a modal form.
- **Urgency borders & StateAge freshness cues**: unhandled `CRITICAL`/`DOWN`, `WARNING`, and `UNKNOWN` items carry distinct high-contrast left urgency borders while handled problems recede visually. `StateAge` highlights fresh outbreaks (`< 15m`) separately from recent (`15m` to `24h`) and chronic (`>= 24h`) states so new regressions stand out immediately.
- **Unified Event Console bulk actions**: select multiple rows across *Event Console* to run deduplicated *Bulk Recheck*, *Bulk Ack*, and *Bulk Downtime* actions without firing duplicate commands for the same host or service.
- **Group actions**: *Acknowledge them all* and *Put them all in downtime* dispatch `POST /api/v1/commands/problems` for the entire filtered group. Acknowledgements support `sticky`, `persistent`, `notify`, and `include_acknowledged` options; downtimes default to 2 hours or a custom window. Every affected object still receives its own audited command and alerts normally. Each bulk call handles up to **5,000** problems (narrow your filters if a group exceeds that cap).
- **CSV export & dashboard pinning**: *Export CSV* downloads up to 5,000 matching root problems, and *Add to a dashboard* saves the active grouping and scope directly into any dashboard you can edit.

## Interactive Impact Graph and cluster drift

*Topology & Graph* pairs real-time cluster health with an interactive causal dependency explorer backed by `GET /api/v1/impact-graph`:

![Interactive Impact DAG of the Web Console with realm and problems-only filters, node finder, overview minimap, and causal layers from root host to business service](console:impact "Topology & Graph → Impact DAG traces an outage through parent, service dependency, and bp_rule edges with realm/problems-only filters, node search, Fit view, and an overview minimap.")

- **Click-to-inspect & auto-fit**: clicking any node opens it in the docked *Details* panel with a canvas selection ring (`Ctrl+Click` opens the full host or service page). The graph automatically fits its bounding box on load; click *Fit view* at any time to recenter.
- **Node Finder & overview minimap**: type in *Find node…* and press `Enter` / `Shift+Enter` (or use the prev/next arrows) to pan and highlight matching nodes across large graphs. Toggle *Overview minimap* in the toolbar to drag or click across the entire topology at a glance.
- **URL-synced filters & edge legend**: narrow the subgraph by *Root:*, *Radius:*, *Max Nodes:*, *Realm:* (`realm`), or *Problems only* (`problems_only`) — every filter stays in the URL. The legend distinguishes parent edges, `bp_rule` edges, and dashed *Service Dependency* edges alongside *Accessible Node List* for keyboard navigation.
- **Cluster `DRIFT` badges**: on the *6 Daemons* tab, any daemon whose `config_hash` does not match the active Arbiter displays an amber `DRIFT` badge (plus a summary banner and tab counter) so rolling reload issues are spotted immediately.

## Dashboards

The *Dashboards* page lets every operator and team compose custom NOC views from 4 templates and 6 widget types (*Status*, *Problems*, *Measures*, *Events*, *SLA Compliance*, and *Note*), edit layouts visually with Undo/Redo or as `version: 2` JSON (*As text*), inspect any card in fullscreen focus, control view-mode refresh cadence or Wall-Mode TV playlists, override scope and time range via URL parameters, and share with contact groups.

![Global NOC Control Room free-form dashboard with fleet KPIs, active root causes, frontend HTTP latency chart with threshold badges, and realm health cards](console:dashboards "Free-form 12-column dashboard combining fleet KPIs, active symptom groups, multi-series HTTP latency with clickable off-scale threshold badges, and realm health cards.")

Read the dedicated [Dashboards guide](./dashboards.md) for editor workflows, Wall-Mode TV playlists, the complete JSON layout specification, copy-paste recipes, and `/api/v1/views` automation scripts.

## With a large installation

Cluster-wide counts and groupings are precomputed by the Broker and refreshed at most every 5 seconds (or less frequently when queries take longer). Dashboards and Explorer views open on dozens of NOC screens share that same cached computation. After dispatching a command, its effect appears within a few seconds.
