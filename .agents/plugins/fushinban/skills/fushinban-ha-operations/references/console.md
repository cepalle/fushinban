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
  - `d:` or `v:` — *Dashboards* (jump straight to any visible saved dashboard; saved dashboards are also matched automatically in unfiltered global queries).
  - Press `Enter` to open the full target page, or `Shift+Enter` to open a matched object or group directly in the docked *Details* inspector without leaving your current view.
- **Saved Filters** (*Saved filters*): bookmark the current search, scope, and sort settings on *Explorer*, *Root Problems*, *Hosts*, or *Services* for yourself, or share them with everyone (admins). The menu displays the active saved view name whenever one is applied.
- **Searchable filter comboboxes**: realm, host group, service group, host/service target, and contact fields use a theme-aware ARIA combobox with keyboard navigation (`ArrowUp` / `ArrowDown` / `Enter` / `Esc`), substring match highlighting, one-click clear, and *No matches* feedback.
- **Wall Mode** (*Wall Mode*): hides the sidebar and top chrome for NOC displays and wall monitors.
- **Date Format, Theme and Language**: switch Nagios timestamp formatting (*Date format*), toggle dark/light theme, change between English and French, or open the classic *Nagios Classic UI* (`/nagios/cgi-bin/tac.cgi`) from the sidebar footer.

See the [Operator playbooks](./playbooks.md#keyboard-shortcuts) for the complete keyboard shortcut list.

## Sidebar groups and all 19 pages

The sidebar organizes the Web Console by task, from live incident response at the top to administration at the bottom. Each group can be collapsed and remembers its state.

### Monitor

| Page | Purpose |
| --- | --- |
| *Overview* | Tactical summary of hosts, services, root problems, suppressed impacts, cluster daemons, top symptoms, and the live SSE *Live Brok Stream* with human-readable category badges, filter chips (*All*, *Checks*, *State Changes*, *Alerts*), tooltips, and *Pause*/*Resume* |
| *Root Problems* | Actionable root causes sorted by effective business impact, grouped by symptom/check/host/group/realm or listed *One by one*, with keyboard triage, 1-click *Snooze*, bulk actions, and CSV export |
| *Explorer* | Hierarchical drill-down across realms, host groups, service groups, business impacts, checks, hosts, and services in *Squares*, *Cards*, or *Lines*, with clickable KPI cards, clickable state-tone filter pills, 2-step touch preview, `j`/`k`/`Enter`/`i` keyboard navigation, and *Pause*/*Resume* auto-refresh |
| *Event Console* | Unified NOC operator tray pinning open root problems permanently at the top above paginated state transitions and notifications, with *Pause*/*Resume*, URL-synced `1h`–`7d` range, active filter chips, expandable messages, formula-safe CSV export, `j`/`k`/`Enter`/`a`/`s`/`d`/`r` triage, 1-click *Snooze*, and single-call `POST /api/v1/commands/bulk` actions |
| *Hosts* | Paginated host inventory with keyboard triage (`j`/`k`/`Space`/`Enter`/`a`/`d`/`r`), rich URL-synced facets (*Problems only*, *Unhandled only*, *Flapping*, *In Downtime*, *Acknowledged*, *Checks Off*, *Alerts Off*, *State type* `HARD`/`SOFT`), searchable comboboxes, *Compact*/*Comfortable* density, urgency stripes, hover actions, single-call bulk commands (`POST /api/v1/commands/bulk`), and streaming 50,000-row CSV export (`GET /api/v1/hosts/export.csv`) |
| *Services* | Paginated active, passive, and `bp_rule` service inventory with keyboard triage, *Hostgroup…* and *Servicegroup…* comboboxes, rich URL-synced facets (*Problems only*, *Unhandled only*, *BP Rules only*, *Flapping*, *In Downtime*, *Acknowledged*, *Checks Off*, *Alerts Off*, *State type* `HARD`/`SOFT`), *Compact*/*Comfortable* density, hover actions, single-call bulk commands (`POST /api/v1/commands/bulk`), and streaming 50,000-row CSV export (`GET /api/v1/services/export.csv`) |
| *Downtimes & Comments* | Global table of maintenance windows, operator comments, acknowledgements, and *Recurring Schedules* (`?tab=recurring`) with a `24h`/`7d` *Maintenance Timeline* Gantt bar, group/propagating *Schedule Downtime* (`POST /api/v1/downtimes/group`), recurring schedule CRUD with live *Next 5 Occurrences* preview, ack expiry badges, and confirmed bulk cancel/remove |

### Analyze

| Page | Purpose |
| --- | --- |
| *Dashboards* | Free-form 12-column dashboards with 4 starter templates, 6 widget types, Undo/Redo, fullscreen focus, refresh cadence/pause, Wall-Mode TV playlists, JSON editor, URL overrides, and contact-group sharing. See [Dashboards](./dashboards.md) |
| *Service Weather* | NOC-scale weather tiles with clickable condition summary strip (*Storm*, *Overcast*, *Partly Cloudy*, *Clear*), search, *Problems only*, sort, quick-inspect corner button, and *Compact*/*Comfortable* density |
| *Business Indicators* | Live *Cluster Rule Builder* with *Visual Logic Tree & What-If Simulator* (`LIVE → CRITICAL → WARNING → OK`), live host/service reference picker, `POST /api/v1/bp-rules/preview`, *Edit / Simulate*, and *Stage to Draft* |
| *Topology & Graph* | Two tabs: *6 Daemons* (live Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker health, `config_hash` sync with amber `DRIFT` badges, Poller `exec_p95_ms` / `timeouts_1m` / *Worker slots*, Scheduler `latency_p95_ms` / `overdue_checks`, satellite `needs_config_streak` & `last_push_error`, admin 1-click *Resync Config*, and held/unconfirmed alert indicators) and *Impact DAG* (interactive pan/zoom causal graph with `realm` & `problems_only` filters, node finder, *Fit view*, overview minimap, and *Accessible Node List*) |
| *History & Audit* | Paginated *State Alerts*, *Notifications*, and (for admins) *Audit Log* with `1h`–`30d` time presets, state & `HARD`/`SOFT` filters, delivery status (*Delivered*/*Failed*) & *Command*, and expandable output/JSON details |
| *Reports & SLA* | Four URL-synced tabs: *Availability / SLA* (Nagios 4 breakdown, optional *Include SOFT states*), *Alert Summary*, *Histogram* (hourly/daily state transitions), and *SLA Compliance* (actual-vs-target daily bars, error budget burn-down, multi-window *Burn Rate* & exhaustion *Forecast*, *Outages* → *History* drill-downs, CSV export, and default-target simulation) |

### Configure

| Page | Purpose |
| --- | --- |
| *Config & Validator* | Live configuration workbench with *Hot Reload Arbiter* and six tabs: *File Editor* (*Write* / *Diff Preview*, dry-run *Validate*, `Ctrl+S`, snippet inserter, click-to-line errors, confirmed *Rollback* with *Diff vs current*), *Object Forms* (schema forms, inheritance provenance, bulk attribute edit), *Change Drafts* (colorized diffs, validate, submit, approve & apply), *Validator Sandbox*, *Legacy Importer*, and *Compiled Objects* (provenance *Open source file* jump) |
| *Monitoring Packs* | Browse all 15 built-in packs (plus custom `--packs-dir` packs) with object breakdown badges, *Installed*/*Available* filter, `.cfg` preview, Diff-Before-Reinstall confirmation, and post-install links (admins) |
| *Discovery* | Four URL-synced tabs for administrators: *Network Scan* (TCP port profiles, per-host checkboxes, *Preview Diff*, *Stage to Change Draft*, and apply), *Scheduled Sources* (`define fushinban_source`), *Host Analyzer* (SNMPv2c / WinRM), and *Rules & JSON Import* |

### Administer

| Page | Purpose |
| --- | --- |
| *Operations* | *Contact Downtimes* (presets, contact combobox, *Active only*), *Nagios / Shinken External Command Pipe* (searchable 19-command *Command Catalog*, `Ctrl+Enter`, recent history), *SQL Storage Retention & Hourly Rollup* (`output_dictionary` card, *Storage Row Distribution* bar, and *Confirm Rollup & Prune* safety modal), *Notification Routing Simulator & Live Delivery Diagnostics* (`POST /api/v1/notifications/simulate` and admin `POST /api/v1/admin/notifications/test`), and *Live Check & Plugin Diagnostics Workbench* (`#check-diagnostics`, `POST /api/v1/checks/inspect`, and admin `POST /api/v1/admin/checks/test`) |
| *Livestatus* | Interactive *Livestatus Query Console* with `Ctrl+Enter`, preset queries, *LQL Schema Assist*, persistent *Query History*, CSV/JSON export, client filter/sort, clickable object inspection links, and *Table view* / *JSON view* |
| *Users & RBAC* | Admin-only account management with clickable role KPI filters, *Config Editing* column, search, contact-scope combobox, *Delegated config editing* guard, and live *Effective Scope* preview |

## From the whole to the detail (Explorer)

The *Explorer* shows one level at a time: realms, host groups, service groups, business impacts, checks, hosts, and services. Click an element to drill into it, or click the corner inspector icon to view its details without leaving the current level. The breadcrumb trail at the top brings you back up, and the worst problems sort first.

![Scale Explorer page of the Web Console showing Host groups in Cards view with live health bars and unhandled problem counts](console:explorer "Explorer lets operators pivot across realms, host groups, service groups, business impacts, checks, hosts, and services in Squares, Cards, or Lines with live health bars.")

| To see | Choose |
| --- | --- |
| Hundreds of elements at once | *Squares*: one coloured square each, hover for state |
| What each of them holds | *Cards*: state bar, health percentage, unhandled count |
| Figures to compare | *Lines*: tabular counts and oldest problem timestamp |

Filter pills narrow the view to *Everything*, *With problems*, or *To handle*, alongside name search, state filter chips, and sort order (*Worst first*, *Most problems first*, *Largest first*, *By name*). Click *What is wrong here?* to open the Group Inspector for the current breadcrumb scope, or *Add to a dashboard* to pin the view as a status widget. The URL holds every selection and filter: share the link and another operator sees the exact same view.

- **Clickable KPI cards & state-tone filter pills**: click any *Summary* metric (*to handle*, *Handled*, *Impacts*, *Hosts down*, *Services in trouble*) to jump straight to that filtered view or level. In *Squares* (`NodeMosaic`), the *ToneLegend* renders clickable state-tone filter pills with live counts and a *Clear filter* button.
- **2-step touch preview on Squares**: on touchscreens, tapping a square once pins its preview bar with direct *Open* and *Inspect* actions; tapping the same square a second time follows through without accidental navigation.
- **Keyboard triage & Pause/Resume**: move through visible nodes with `j` and `k`, press `Enter` to drill in or open the target, and press `i` to open it in the docked *Details* panel. Toggle *Pause* / *Resume* (available both normally and inside *Wall Mode*) to freeze SSE invalidations and periodic refreshes while investigating a changing outage.

## The details panel (Inspector) and Diagnosis

Clicking any group, symptom, host, or service opens the *Details* panel docked beside the page on wide screens (or as a slide-over drawer on narrow screens) without losing your scroll position or filters. The panel header tracks an in-panel `← Back` (*Back to …*) navigation history trail across inspected targets and provides a 1-click *Copy link* button for the exact deep-linked view. Press `Esc` to close the panel, or use your browser's *Back* button.

The Inspector adapts to three target kinds:

- **Group Inspector**: opens from *What is wrong here?* or any Explorer group card — shows totals (*to handle*, *Handled*, *Impacts*, *Hosts down*), top problem symptoms inside that scope, scope-wide operator actions (*Ack Unhandled*, *Force Recheck*, and *Schedule Group Downtime* via `POST /api/v1/downtimes/group` with `include_services: true` on single `hostgroup`, `servicegroup`, or `realm` scopes — or *Downtime Active Problems* via `POST /api/v1/commands/problems` on compound scopes), *Export Brief*, and links to *Open in the explorer* or *Its problems*.
- **Symptom Inspector**: opens from a grouped row in *Root Problems* — shows the shared check output, *First one* / *Latest one* timestamps, common host groups/realms (*In common:*), a *Where* distribution bar chart by host group, paginated affected objects, *Export Brief* (including sample root-cause diagnosis), and group-wide *Force Recheck All*, *Acknowledge them all*, *Quick Snooze All*, and *Put them all in downtime* actions.
- **Object Inspector**: opens from any host or service — runs automated *Diagnosis* (`GET /api/v1/diagnosis`) and presents:
  - **Where it comes from**: ranked causes, clues, and facts (upstream failing parent/host, concurrent host check failures, crossed metric thresholds, missing plugin binary or permissions, recent configuration file edits with author, or recurring 7-day history).
  - **From the cause to here**: the causal chain linking the upstream root problem down to this object.
  - **Around the start**: chronological timeline of state transitions and config changes just before and after the failure began.
  - **What suffers from it**, **Same symptom elsewhere**, and **Began at the same time**.
  - Live output, SRE performance charts with warning/critical thresholds, and notes/links from [configuration](https://cepalle.github.io/fushinban/docs/configuration/#links-and-notes-for-operators).

From the Object Inspector you can trigger *Check now*, *Acknowledge*, *Remove Ack* (when acknowledged), 1-click *Snooze* (`30m` / `2h` / `8h`), *Downtime*, *Add Comment*, jump straight to *Simulate Alerts*, open the *Full page* detail view, or open *Export Brief*. Across Object, Group, and Symptom Inspectors as well as the full-page *Diagnosis* card, *Export Brief* offers three collaboration formats: *Copy Markdown* (Slack, GitHub, and Jira ready), *Copy Plain Text*, and *Download Postmortem (.md)* (including blast radius, findings, timeline, annotations, and follow-up checklist).

> [!NOTE]
> Automated diagnosis findings are clues correlated from live states, recent events, thresholds, and configuration history. Always verify on the target system before running destructive remediation.

## Host & Service detail workbenches, SRE charts, Reports & SLA

Host and service detail pages, the docked Object Inspector, and *Reports & SLA* share consistent interactive telemetry and operator controls built for deep incident investigation:

![Service detail page of the Web Console showing HTTP Latency, runtime toggles, operator actions, and an SRE performance chart with WARN and CRIT threshold bands](console:service "Full service detail page with current state, runtime toggles, operator command bar, and SRE performance chart showing WARN/CRIT shaded threshold bands, min/avg/p95/max/last stats, and zoom controls.")

- **Severity headers, live `StateAge` & diagnostics deep-links**: detail page headers display a crisp state-colored left accent stripe (`border-l-4`) alongside a live `<StateAge>` duration pill, the full operator command bar (*Force Check*, *Ack*, conditional *Remove Ack*, 1-click *Snooze*, *Downtime*, *Comment*, *Custom Notify*, *Passive*), and one-click *Inspect Check* (`/operations?check_host=...&check_service=...#check-diagnostics`) and *Simulate Alerts* deep-links.
- **Extended output workbench & annotations**: multi-line plugin output renders in an interactive panel with one-click copy, *Wrap* / *No wrap* toggle, and a live case-insensitive line filter showing matched line counts. The *Acknowledgements*, *Downtimes*, and *Comments* cards surface ack expiry countdown badges (*Expires in …* / *Expired*) alongside inline *Schedule Downtime* and *Add Comment* header actions.
- **Host Services live triage & embedded `bp_rule` tree**: on host detail pages, the services panel filters live by state (*All* / *Problems* / *OK* with counts) and search text (sorted worst-first) with hover quick actions (*Recheck*, *Acknowledge*, *Open in inspector*). On `bp_rule` service detail pages, an embedded *Business Process Rule* card evaluates the live *Visual Logic Tree & What-If Simulator* inline (`LIVE → CRITICAL → WARNING → OK`) with an *Open in BP Simulator* deep-link.
- **Y-axis scale, threshold bands & state-transition markers**: switch between *Data*, *Thresholds*, and *Zero* on any performance chart. When `WARN` or `CRIT` thresholds sit inside the viewport, shaded warning and critical bands highlight breach zones; when thresholds fall outside the current data range, clickable off-scale `WARN` / `CRIT` badges appear in the header — click one to jump straight to *Thresholds* scale. Detail charts also project vertical state-transition markers from recent state history (`stateMarkers`) directly onto the timeline so metric spikes correlate visually with `HARD`/`SOFT` changes.
- **URL-synced charts, SRE stats & brush zoom**: selected `?metric=...&range=...` chart settings stay synced in the URL (without disturbing `?inspect=...`) for direct sharing. Every chart header computes live `min`, `avg`, `p95`, `max`, and `last` values alongside the `hourly min/max band` badge on rolled-up multi-day windows. Drag horizontally to zoom into an exact `from` / `to` window (clear with *Reset zoom*), or focus the chart SVG and scrub point by point with `ArrowLeft`, `ArrowRight`, `Home`, `End`, and `Esc`.
- **Multi-metric overlay, CSV export & dashboard pinning**: on host and service detail pages, check additional metric checkboxes to compare multiple series simultaneously — metrics are automatically split by unit so incompatible scales never collide. Click *Export CSV* to download either the single metric or all overlaid metrics in one file, click *Add to a dashboard* to pin the active metric selection to any dashboard, or click *Single metric* to return to the primary series.
- **Roving keyboard State History timeline**: the horizontal *State transition timeline* bar above recent transitions shows a floating popover with state, `HARD`/`SOFT` type, duration, timestamp, and check output. Move across segments with `ArrowLeft`, `ArrowRight`, `Home`, `End`, and `Esc`, and press `Enter` or `Space` (or click a segment) to highlight and scroll straight to that transition row.
- **URL-synced Reports & SLA**: every tab, `from` / `to` range, host and service filter, `include_soft`, histogram `bucket`, and simulated `sla_target` syncs to the URL. On *SLA Compliance*, the daily availability chart draws actual-vs-target bars against a dashed target line, formats remaining error budget in human durations, and provides a per-row *History* button under *Outages* to drill directly into *History & Audit* filtered to that object and period.
- **Multi-window SLO burn-rate alerting & error-budget forecast**: on live SLA windows (`GET /api/v1/reports/sla-compliance`), *SLA Compliance* adds *Burn Rate* and *Forecast* columns following Google SRE Workbook Chapter 5 thresholds — *Fast Burn* (`fast_burn`, tooltip *Fast Burn (Page)*: `1h` and `6h` >= `14.4x`), *Slow Burn* (`slow_burn`, tooltip *Slow Burn (Ticket)*: `6h` and `24h` >= `6.0x`), and *Budget Exhausted* (badge *Exhausted*, `exhausted`). Each row displays `1h` / `6h` / `24h` burn multipliers with per-window availability tooltips alongside the exhaustion forecast (*Exhausts in …* or *Budget exhausted*, omitted when burn is zero, exceeds 365 days, or on historical periods). Burning SLOs sort automatically to the top (`exhausted` → `fast_burn` → `slow_burn`), and a clickable *Burn Rate & Forecast* KPI card (*Filter burning SLOs*) isolates actively burning targets. The dashboard *SLA Compliance* widget (`sla_summary` / `SLASummaryWidget`) mirrors this ranking with a burning-SLO banner, compact burn badges, and live exhaustion forecasts.

## Keyboard-first incident triage and bulk actions

*Root Problems* groups failures sharing the same symptom: the same check producing the same kind of output. An NTP server outage becomes one row instead of three hundred. You can also group by *Check*, *Host*, *Host group*, *Service group*, *Realm*, or switch to *One by one*.

![Root Problems page of the Web Console with the docked Details Diagnosis panel, quick-snooze menu, and packet-loss threshold chart](console:problems "Root Problems isolates each cause with keyboard triage hints, urgency borders, 1-click Quick-Snooze, and the docked Details Diagnosis inspector.")

- **Keyboard-first triage**: on *Root Problems*, press `j` and `k` to move the active highlight down and up, `Enter` to open the active row in the *Details* inspector, `a` to acknowledge, `d` to schedule downtime, and `r` to force a recheck (operator/admin roles only; disabled while typing or inside modals). *Event Console* adds `s` to open the inline 1-click *Snooze* menu on active problem rows.
- **1-click Quick-Snooze**: click *Snooze* on any problem row, on an active *Event Console* problem, on a host or service detail page, or inside the Object Inspector to dispatch a `30m`, `2h`, or `8h` sticky expiring acknowledgement (`expire_time` via `POST /api/v1/commands/acknowledge`) without filling out a modal form.
- **Urgency borders & StateAge freshness cues**: unhandled `CRITICAL`/`DOWN`, `WARNING`, and `UNKNOWN` items carry distinct high-contrast left urgency borders while handled problems recede visually. `StateAge` highlights fresh outbreaks (`< 15m`) separately from recent (`15m` to `24h`) and chronic (`>= 24h`) states so new regressions stand out immediately.
- **Event Console NOC workflow & single-call bulk actions**: *Event Console* provides a *Pause* / *Resume* toggle (freezing live SSE updates and polling while investigating), a URL-synced time-range filter (*All*, `1h`, `6h`, `24h`, `7d` via `range`, sent as `from` to `GET /api/v1/events` so historical state changes and notifications filter server-side while open root problems stay permanently pinned), removable active filter chips with *Clear all*, inline expansion for long or multi-line messages, and formula-safe *Export CSV*. Selection checkboxes are automatically disabled on historical state-change and notification rows (*Historical event — not an active problem*) so bulk actions apply strictly to active problems via a single `POST /api/v1/commands/bulk` call (*Bulk Recheck*, *Bulk Ack*, *Bulk Downtime*).
- **Group actions**: *Acknowledge them all* and *Put them all in downtime* dispatch `POST /api/v1/commands/problems` for the entire filtered group. Acknowledgements support `sticky`, `persistent`, `notify`, and `include_acknowledged` options; downtimes default to 2 hours or a custom window. Every affected object still receives its own audited command and alerts normally. Each bulk call handles up to **5,000** problems (narrow your filters if a group exceeds that cap).
- **CSV export & dashboard pinning**: *Export CSV* downloads up to 5,000 matching root problems, and *Add to a dashboard* saves the active grouping and scope directly into any dashboard you can edit.

### Hosts and Services inventory triage

*Hosts* and *Services* share the same high-speed triage ergonomics across large cursor-paginated inventories:

- **Full keyboard triage**: press `j` and `k` to move the active row highlight (tracking objects by key across live refetches), `Space` to toggle bulk selection checkboxes, `Enter` to open the row in the docked *Details* inspector, `a` to acknowledge problem rows, `d` to schedule downtime, and `r` to force a recheck (operator/admin roles).
- **Rich URL-synced facets & searchable comboboxes**: combine *Problems only*, *Unhandled only*, and (on *Services*) *BP Rules only* with 7 rich facets persisted in URL params and *Saved filters* (and evaluated natively across all 6 database backends): *Flapping* (`flapping`), *In Downtime* (`in_downtime`), *Acknowledged* (`acknowledged`), *Checks Off* (`checks_disabled`), *Alerts Off* (`notifications_disabled`), the *State type* (`state_type`) segmented control (*All* / `HARD` / `SOFT`), and the *Hostgroup…* (`hostgroup`) combobox on *Services* right next to *Servicegroup…* (`servicegroup`). Active filters display a live counter badge (*1 filter active* / *N filters active*) beside *Reset filters*, and row flag pills surface `CHK OFF` and `MUTED` alongside `ACK`, `DT`, and `FLAP`.
- **Density, urgency stripes, and hover actions**: switch between *Compact* and *Comfortable* row density (persisted in `localStorage`). Non-OK rows carry a 3px left severity urgency stripe (muted once handled), full-output hover tooltips, and inline hover quick-action buttons (*Force check*, *Acknowledge*, *Schedule downtime*, and open in *Details*).
- **Single-call bulk commands**: selecting rows opens the bulk action bar backed by `POST /api/v1/commands/bulk` (up to **500** deduplicated targets per call, with per-target contact-scope enforcement and one `BULK_COMMAND` audit event): *Bulk Recheck*, *Bulk Ack*, *Bulk Downtime*, *Disable Alerts*, *Enable Alerts*, *Disable Checks*, and *Enable Checks*. Destructive disable actions prompt through *Confirm Bulk Disable Alerts* or *Confirm Bulk Disable Checks* before dispatching.
- **Server-side streaming formula-safe CSV export**: *Export CSV* streams directly from `GET /api/v1/hosts/export.csv` or `GET /api/v1/services/export.csv` in keyset chunks up to **50,000** rows, honoring every active facet, contact scope, role-based secret redaction, and CWE-1236 spreadsheet formula neutralization. When the 50,000-row safety cap is reached, the server sends `X-Export-Truncated: true` and the console displays a truncation notice advising narrower filters. Exports can be cancelled mid-flight or automatically on navigation.

## Business Indicators and Downtimes & Comments

### Business Indicators: Visual Logic Tree and What-If Simulator

The *Business Indicators* page turns `bp_rule` authoring into an interactive modeling workflow:

- **Visual Logic Tree & What-If Simulator**: after clicking *Evaluate Live Preview* (`POST /api/v1/bp-rules/preview`), *Visual Logic Tree & What-If Simulator* renders nested `AND`, `OR`, `NOT`, and threshold gates (`N of:`) with live `OK` quorum counts and clickable leaf links opening the *Details* panel.
- **Local What-If failover simulation**: click any leaf toggle (`LIVE` / *Simulated*) to cycle its local state through `LIVE → CRITICAL → WARNING → OK` and verify redundancy thresholds without touching live monitoring states. Active overrides highlight affected branches with *Simulated* badges and clear in one click with *Reset simulation*.
- **Live reference picker & staging**: click *Insert host / service ref* to search live hosts and services and insert references at the cursor, click *Edit / Simulate* on any row under *Active Business Indicators* to load it into the *Cluster Rule Builder*, and click *Stage to Draft* to stage the generated `.cfg` block directly into *Change Drafts* (`POST /api/v1/config/drafts`).

### Downtimes & Comments: Maintenance Gantt, group downtimes & recurring schedules

*Downtimes & Comments* pairs fleet-wide annotation tables with a visual maintenance schedule, group/propagating maintenance creation, and first-class recurring schedules:

- **24h / 7d Maintenance Gantt Timeline**: *Maintenance Timeline* renders overlapping maintenance windows across a switchable `24h` or `7d` horizon with a vertical *Now* marker, color-coded *Active*, *Scheduled*, and *Ended* bars, hover/focus tooltips, and click-to-inspect targets. Filter pills with live counts narrow rows by *All*, *Active*, *Scheduled*, *Ended*, or *Cancelled*.
- **Direct, group & propagating creation modals**: operators can click *Schedule Downtime* or *Add Comment* directly from the page header using live searchable comboboxes. *Schedule Downtime* supports single `host` and `service` targets as well as `hostgroup`, `servicegroup`, and `realm` scopes (`POST /api/v1/downtimes/group`, up to **5,000** in-scope targets per call), with *Include services on matching hosts* (`include_services`) and cycle-safe parent→child *Propagate to child hosts* (`propagate`) options.
- **First-class Recurring Maintenance Schedules**: open the 4th *Recurring Schedules* tab (`?tab=recurring`, backed by `/api/v1/recurring-downtimes`) to create, edit, pause/resume, or delete recurring maintenance windows persisted across all 6 database backends. Each schedule supports `host`, `service`, `hostgroup`, `servicegroup`, or `realm` targets (with optional `+services`, validating the **5,000**-target ceiling on save), *Daily*, *Weekly* (multi-weekday), or *Monthly* (day `1`–`31`, clamping shorter months to their last calendar day) cadences, explicit DST-safe IANA timezones (such as `UTC` or `Europe/Paris`), *Fixed* or *Flexible* window modes (`1`–`43200` minutes), and a live *Next 5 Occurrences* preview (`POST /api/v1/recurring-downtimes/preview`). Editing, pausing, or deleting a recurring schedule cancels its no-longer-planned future materialized windows, while the active Broker auto-materializes upcoming occurrences across a 48-hour horizon under the HA `broker-recurring-downtime-materializer` lease using deterministic `rec:` IDs so failover never duplicates or re-creates cancelled windows.
- **Acknowledgement expiry & confirmed bulk actions**: active acknowledgements surface *Sticky* and *Persistent* pills alongside countdown expiry badges (*Expires in …* / *Expired*). Multi-select rows to run confirmed *Bulk Cancel* (active/scheduled downtimes only) or *Bulk Remove* (comments and acknowledgements) with bounded concurrency.

## Forensics, Service Weather, and Livestatus Console

### History & Audit forensics

*History & Audit* provides keyset-paginated forensic search across *State Alerts*, *Notifications*, and (for admins) *Audit Log*:

- **Time presets & state filters**: narrow any tab with URL-synced presets (`1h`, `6h`, `24h`, `7d`, `30d`, *All*), filter *State Alerts* and *Notifications* by state (`CRITICAL`, `WARNING`, `DOWN`, `UNREACHABLE`, `UNKNOWN`, `OK`, `UP`), and isolate `HARD` vs `SOFT` transitions on *State Alerts*. Click any state output row to expand the full message and attempt number.
- **Notification delivery tracking**: *Notifications* highlights each delivery with a *Delivered* or *Failed* status badge alongside the state badge, contact, and *Command* executed by the Reactionner.
- **Expandable Audit JSON details**: on *Audit Log*, filter the current page by *Actor* or *Action* and click any details cell to inspect structured key/value fields and formatted JSON payloads.

### Service Weather at NOC scale

*Service Weather* groups fleet health by realm, host group, service group, or business impact tier (`BI 5`–`BI 0`) for high-density NOC visibility:

- **Clickable condition summary strip**: filter tiles in one click by *Storm*, *Overcast*, *Partly Cloudy*, or *Clear* (plus *Pending* when present), showing live counts per condition.
- **Search, sort, quick-inspect, and density**: combine URL-synced name search, the *Problems only* toggle, and sorting (*Worst first*, *Root causes*, *Health %*, *Name*). Every tile exposes a corner inspector button opening the Group Inspector without leaving the grid, and *Compact* / *Comfortable* density persists in `localStorage`.

### Livestatus Query Console workbench

The *Livestatus* page turns LQL queries into a full interactive workbench under your role and contact scope:

- **Fast execution & LQL Schema Assist**: press `Ctrl+Enter` (`Cmd+Enter` on macOS) to run the query, or open *LQL Schema Assist* to browse 8 tables (`hosts`, `services`, `hostgroups`, `servicegroups`, `contacts`, `downtimes`, `comments`, `status`) and click to insert columns and `Filter:` / `Stats:` / `Limit:` snippets.
- **Persistent Query History**: *Query History* records the last 15 queries in `localStorage` with row count, latency, and timestamp — click any run to reload it, or clear with *Clear history*.
- **Export, filter, sort, and inspect**: download results via formula-safe *Export CSV* or structured *Export JSON*, filter returned rows instantly client-side, sort any column (`aria-sort`), switch between *Table view* and *JSON view*, and click auto-detected host or service cells to open the docked *Details* panel.

## Packs, Discovery, Operations, and Users & RBAC

### Monitoring Packs

- **Object breakdown & status filters**: every pack card summarizes the `.cfg` objects it ships (commands, templates defined with `register 0`, services, hosts, discovery rules, and triggers) alongside an *All* / *Installed* / *Available* filter, category chips, and search.
- **Diff-Before-Reinstall & post-install links**: clicking *Reinstall Pack* opens *Reinstall Monitoring Pack*, loading the existing `packs/pack-<name>.cfg` file and rendering a colorized line diff with added/removed counts before overwriting and reloading the Arbiter. After installation, the status banner provides direct *Open in Config Editor* and *Go to Discovery* links.

### Network Discovery

- **Four URL-synced workflow tabs**: switch cleanly between *Network Scan*, *Scheduled Sources* (showing *Enabled*/*Disabled* badges, sync interval, and per-source running indicators), *Host Analyzer*, and *Rules & JSON Import* with tab selection stored in the URL.
- **Port presets & selective host staging**: choose one-click TCP *Port profiles:* (*Web*, *Linux / Infra*, *Databases*, *Windows*), then use per-host checkboxes in *Scan Results* to include only the hosts you want in the generated `.cfg` preview.
- **Diff preview & Change Drafts**: click *Preview Diff* to compare the generated `.cfg` against an existing target file, run *Validate in Sandbox*, stage safely with *Stage to Change Draft*, or write directly with *Apply to Config*.

### Operations & Maintenance

- **Contact Downtimes**: pick contacts from a searchable combobox fed by compiled config contacts, apply duration presets (`30m`, `2h`, `8h`, `24h`, or *Custom*), and filter the table with *Active only*.
- **External Command Pipe & Command Catalog**: open the searchable 19-command *Command Catalog* (covering host, service, contact, and notification commands), dispatch via `POST /api/v1/commands/raw` with `Ctrl+Enter`, use quick presets populated with real cluster hosts/services, or click any item under *Recent Pipe Commands* to reload it.
- **Storage distribution & safe Retention Prune**: *SQL Storage Retention & Hourly Rollup* displays live row counts across all six telemetry tables — including `output_dictionary` (*Output Dictionary*) — plus a proportional *Storage Row Distribution* bar (`perfdata_points`, `perfdata_hourly`, `state_history`, `notifications`, `audit_log`, `output_dictionary`). Clicking *Run Rollup & Prune Now* opens the *Confirm Rollup & Prune* modal showing the server's real `effective_policy` TTLs alongside any *TTL Overrides* and warning before deletion whenever an override is shorter than the server policy.
- **Notification Routing Simulator** (`POST /api/v1/notifications/simulate`): under *Notification Routing Simulator & Live Delivery Diagnostics* (also reachable in one click via the *Simulate Alerts* button on any host or service detail page), `viewer`+ users can dry-run any host or service target (*Target Type*, *Target Host*, *Target Service*, *Simulated State*, *Notification Type*, *Notification # (Escalation)*, and optional *At Time (optional — test off-hours or contact downtime)*) by clicking *Simulate Routing* without mutating live state. The result verdict explains every object-level suppression gate (`notifications_disabled`, `in_downtime`, `acknowledged`, `flapping`, `is_impact`, `host_down`, `dependency_suppressed`, `outside_notification_period`, `first_notification_delay`, `state_option_not_enabled`, `problems_held`, `no_eligible_contacts`), lists *Matched Escalations:*, and breaks down every resolved contact (*Eligible* / *Blocked*, *Reasons & Gates* such as `contact_downtime`, `outside_contact_period`, `min_business_impact`, `option_mismatch`, `minimum_importance`, plus *Notification Ways & Commands*, with command arguments redacted for non-admin callers).
- **Live Test-Alert Delivery** (`POST /api/v1/admin/notifications/test`): directly below the simulator, administrators can click *Send Test Alert* on any eligible simulated contact row or use the standalone form (*Target Contact*, *Channel (optional)*, *Custom Test Message (optional)*) to dispatch a synthetic `[FUSHINBAN TEST]` alert strictly through compiled SSRF-safe built-in notifier channels (`notify_log`, `notify_webhook`, or `notify_smtp`, routed via `netguard.SafeDialer` — arbitrary OS binaries and shells are never permitted). Every test is audited as `TEST_NOTIFICATION` and returns delivery status, resolved channel and command, measured latency, and redacted output or error text; non-admin accounts see a read-only notice while keeping full simulator access.
- **Live Check & Plugin Diagnostics Workbench** (`#check-diagnostics`, `POST /api/v1/checks/inspect` & `POST /api/v1/admin/checks/test`): also reachable in one click via *Inspect Check* on any host or service detail page (`/operations?check_host=...&check_service=...#check-diagnostics`).
  - **Effective check inspection & macro provenance (`POST /api/v1/checks/inspect`, `viewer`+)**: resolves the active check command (including active `checkmodulation` and `macromodulation` overrides), tokenized and redacted argv (with one-click copy), scheduling/retry/period/poller metadata, and a *Macro Provenance* table naming each token's source (`host`, `service`, `host_custom_var`, `service_custom_var`, `contact_custom_var`, `macro_modulation`, `arg`, `user_macro`, `global`, `hostgroup`, `servicegroup`, `contact`, `contactgroup`, `on_demand`, `unresolved`). Contact scope is enforced *before* any existence check (`403` on out-of-scope targets), `$USERn$` macros, secret custom variables, sensitive flags, and non-admin saved `!args` are replaced with `[REDACTED]`, and *Command Override (optional)* (`command_override`) is available exclusively to admins and delegated config editors.
  - **Live One-Shot Built-in Check Tester (`POST /api/v1/admin/checks/test`, `admin`)**: runs a single non-mutating built-in `builtin://` probe (external OS binaries and shells are strictly disabled with `AllowExternal: false`) under a max-4 concurrency semaphore, `timeout_sec` clamped to `1`–`15s`, and the server's `netguard` SSRF policy (private-network targets require allowlisting in `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS`). Returns exit code, state badge, execution duration, redacted single-line and expandable *Long Output*, and parsed Nagios *Perfdata & Threshold Evaluation* (`ok` / `warning` / `critical`), writes zero live state, history, perfdata, or notifications, and logs a secret-free `TEST_CHECK` audit entry. Non-admin users see a read-only notice while retaining full check inspection access.

### Users & RBAC

- **Clickable role KPI filters & search**: click the `admin`, `operator`, or `viewer` KPI cards to filter the user table by role, and combine with search across username, display name, and contact.
- **Config Editing visibility & Effective Scope preview**: the *Config Editing* column displays *Full (Admin)* or *Config Editor* badges at a glance. Inside the create/edit modal, *Contact scope (optional)* uses a searchable combobox of compiled config contacts (warning if a contact is not compiled), automatically disables *Delegated config editing* for `admin` or unrestricted accounts with an explanation, and previews the account's live *Effective Scope*.

## Interactive Impact Graph and cluster drift

*Topology & Graph* pairs real-time cluster health with an interactive causal dependency explorer backed by `GET /api/v1/impact-graph`:

![Interactive Impact DAG of the Web Console with realm and problems-only filters, node finder, overview minimap, and causal layers from root host to business service](console:impact "Topology & Graph → Impact DAG traces an outage through parent, service dependency, and bp_rule edges with realm/problems-only filters, node search, Fit view, and an overview minimap.")

- **Click-to-inspect & auto-fit**: clicking any node opens it in the docked *Details* panel with a canvas selection ring (`Ctrl+Click` opens the full host or service page). The graph automatically fits its bounding box on load; click *Fit view* at any time to recenter.
- **Node Finder & overview minimap**: type in *Find node…* and press `Enter` / `Shift+Enter` (or use the prev/next arrows) to pan and highlight matching nodes across large graphs. Toggle *Overview minimap* in the toolbar to drag or click across the entire topology at a glance.
- **URL-synced filters & edge legend**: narrow the subgraph by *Root:*, *Radius:*, *Max Nodes:*, *Realm:* (`realm`), or *Problems only* (`problems_only`) — every filter stays in the URL. The legend distinguishes parent edges, `bp_rule` edges, and dashed *Service Dependency* edges alongside *Accessible Node List* for keyboard navigation.
- **Cluster `DRIFT` badges, daemon p95 telemetry & 1-click Resync Config**: on the *6 Daemons* tab, every daemon card surfaces live sliding-window SRE telemetry and sync diagnostics:
  - **Pollers**: *exec p95* badge showing 1-minute and 5-minute check execution p95 (`exec_p95_ms`, `exec_p95_5m_ms`), *timeouts (1m)* badge (`timeouts_1m`), and a *Worker slots* utilization progress bar comparing running checks (`checks_in_flight`) against configured `max_slots`.
  - **Schedulers**: *lag p95* badge showing 1-minute and 5-minute scheduling lag p95 (`latency_p95_ms`, `latency_p95_5m_ms`) and an *overdue* badge (`overdue_checks`) for active checks past their scheduled execution time.
  - **Satellite sync drift & targeted resync**: daemons whose `config_hash` differs from the active Arbiter display an amber `DRIFT` badge (with summary banner and tab counter). Repeated Arbiter resync retries surface a *sync retry* badge (`needs_config_streak`) alongside a *Last config push error:* box (`last_push_error`). Administrators get a 1-click *Resync Config* button on every non-Arbiter daemon (`POST /api/v1/topology/daemons/{name}/resync`) that bypasses backoff timers to push the current configuration slice immediately (or queues an immediate sync for passive DMZ satellites) and records a `RESYNC_DAEMON` audit entry.

## Dashboards

The *Dashboards* page lets every operator and team compose custom NOC views from 4 templates and 6 widget types (*Status*, *Problems*, *Measures*, *Events*, *SLA Compliance*, and *Note*), edit layouts visually with Undo/Redo or as `version: 2` JSON (*As text*), inspect any card in fullscreen focus, control view-mode refresh cadence or Wall-Mode TV playlists, override scope and time range via URL parameters, and share with contact groups.

![Global NOC Control Room free-form dashboard with fleet KPIs, active root causes, frontend HTTP latency chart with threshold badges, and realm health cards](console:dashboards "Free-form 12-column dashboard combining fleet KPIs, active symptom groups, multi-series HTTP latency with clickable off-scale threshold badges, and realm health cards.")

Read the dedicated [Dashboards guide](./dashboards.md) for editor workflows, Wall-Mode TV playlists, the complete JSON layout specification, copy-paste recipes, and `/api/v1/views` automation scripts.

## With a large installation

Cluster-wide counts and groupings are precomputed by the Broker and refreshed at most every 5 seconds (or less frequently when queries take longer). Dashboards and Explorer views open on dozens of NOC screens share that same cached computation. At 250,000-service scale, PostgreSQL `LastStateChanges` pushdown, batched SLA evaluation with `config_hash` caching, zero-unmarshal SSE contact scoping, Livestatus `StatesOnly` + snapshot fast paths, and DB-level contact-scope pushdown on downtimes, comments, and acknowledgements keep interactive pages responsive. See [250k-scale query and scoping fast paths](./scaling.md#250k-scale-query-and-scoping-fast-paths) for architectural details. After dispatching a command, its effect appears within a few seconds.
