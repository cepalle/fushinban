<!-- Copy of docs/en/console.md. Change that file, then run: node site/scripts/references.mjs -->

# Web Console

From a figure on a wall to the line of output that explains it. Everything shown in the Web Console is clickable, updates live over Server-Sent Events (SSE), and obeys your role and contact scope.

## Global navigation and workspace tools

The top bar and sidebar footer stay available across all 19 pages:

- **Live SSE status pill** (`LIVE SSE` / `RECONNECTING` / `DISCONNECTED`): shows whether browser updates are streaming in real time or falling back to polling.
- **Unhandled problems badge**: red counter next to *Root Problems* (and in the browser tab title) showing how many root causes have not been acknowledged or placed in downtime yet.
- **Global Quick Search** (`Ctrl+K`, `Cmd+K` or `/`): jump straight to any console page, host, or service using arrow keys and `Enter`.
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
| *Root Problems* | Actionable root causes sorted by effective business impact, grouped by symptom/check/host/group/realm or listed *One by one*, with bulk actions and CSV export |
| *Explorer* | Hierarchical drill-down across realms, host groups, service groups, business impacts, checks, hosts, and services in *Squares*, *Cards*, or *Lines* |
| *Event Console* | Unified operator tray pinning open root problems permanently at the top above paginated state transitions and notifications, with bulk acknowledge |
| *Hosts* | Paginated host inventory with reachability, realm, host group filters, and multi-select *Bulk Recheck*, *Bulk Ack*, and *Bulk Downtime* |
| *Services* | Paginated active, passive, and `bp_rule` service inventory with *BP Rules only* toggle and bulk actions |
| *Downtimes & Comments* | Global table of active/scheduled maintenance windows, operator comments, and active acknowledgements with one-click cancellation or removal |

### Analyze

| Page | Purpose |
| --- | --- |
| *Dashboards* | Free-form 12-column dashboards with 4 starter templates, 6 widget types, JSON editor, URL scope/range overrides, and contact-group sharing. See [Dashboards](./dashboards.md) |
| *Service Weather* | At-a-glance weather tiles (*Storm*, *Overcast*, *Partly Cloudy*, healthy) grouped by realm, host group, service group, or business impact |
| *Business Indicators* | Live *Cluster Rule Builder* to write, normalize, preview (`POST /api/v1/bp-rules/preview`), and stage `bp_rule` services into a Change Draft, plus a table of active indicators |
| *Topology & Graph* | Two tabs: *6 Daemons* (live Arbiter/Scheduler/Poller/Reactionner/Receiver/Broker health, `config_hash` sync, held/unconfirmed alert indicators) and *Impact DAG* (interactive pan/zoom causal graph plus *Accessible Node List* for keyboard navigation) |
| *History & Audit* | Paginated *State Alerts*, *Notifications*, and (for admins) *Audit Log* with search across hosts, actors, actions, and outputs |
| *Reports & SLA* | Four tabs: *Availability / SLA* (Nagios 4 breakdown, optional *Include SOFT states*), *Alert Summary*, *Histogram* (hourly/daily state transitions), and *SLA Compliance* (daily trend, error budget burn-down, CSV export, and default-target simulation for unconfigured objects) |

![Impact graph of the Web Console, from a failed payment gateway to the checkout service](console:impact "Topology & Graph → Impact DAG traces an outage from the failing root cause through suppressed impacts to the composite business service.")

### Configure

| Page | Purpose |
| --- | --- |
| *Config & Validator* | Live configuration workbench with *Hot Reload Arbiter* and six tabs: *File Editor* (optimistic SHA locking, line-diff revisions, 1-click rollback), *Object Forms* (schema forms, inheritance provenance, bulk attribute edit), *Change Drafts* (validate, submit for review, approve & apply), *Validator Sandbox*, *Legacy Importer*, and *Compiled Objects* |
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
  - Live output, performance charts with warning/critical thresholds, and notes/links from [configuration](https://cepalle.github.io/fushinban/docs/configuration/#links-and-notes-for-operators).

From the Object Inspector you can trigger *Check now*, *Acknowledge*, *Downtime*, open the *Full page* detail view, or click *Copy the summary* to copy the state, diagnosis findings, and direct link as plain text for a ticket or incident chat.

> [!NOTE]
> Automated diagnosis findings are clues correlated from live states, recent events, thresholds, and configuration history. Always verify on the target system before running destructive remediation.

![Service page of the Web Console, with its state, its actions and a latency chart](console:service "Full service detail page with current state, runtime toggles, operator command bar, and interactive performance chart with zoom and CSV export.")

## Answer many problems at once

*Root Problems* groups failures sharing the same symptom: the same check producing the same kind of output. An NTP server outage becomes one row instead of three hundred. You can also group by *Check*, *Host*, *Host group*, *Service group*, *Realm*, or switch to *One by one*.

![Root problems page of the Web Console: two causes, each with the hosts and services it affects](console:problems "Root Problems isolates each cause with its suppressed downstream impacts and lets operators open the side Details panel or act on entire symptom groups.")

- **Group actions**: *Acknowledge them all* and *Put them all in downtime* dispatch `POST /api/v1/commands/problems` for the entire filtered group. Acknowledgements support `sticky`, `persistent`, `notify`, and `include_acknowledged` options; downtimes default to 2 hours or a custom window. Every affected object still receives its own audited command and alerts normally. Each bulk call handles up to **5,000** problems (narrow your filters if a group exceeds that cap).
- **CSV export**: *Export CSV* downloads up to 5,000 matching root problems for offline reporting or incident post-mortems.
- **Pin to a dashboard**: *Add to a dashboard* saves the active grouping and scope directly into any dashboard you can edit.

## Dashboards

The *Dashboards* page lets every operator and team build custom views from 4 templates and 6 widget types (*Status*, *Problems*, *Measures*, *Events*, *SLA Compliance*, and *Note*), edit layouts visually or as `version: 2` JSON (*As text*), override scope and time range per reader via URL parameters, and share with contact groups.

Read the dedicated [Dashboards guide](./dashboards.md) for the complete JSON layout specification, copy-paste recipes, and `/api/v1/views` automation scripts.

## With a large installation

Cluster-wide counts and groupings are precomputed by the Broker and refreshed at most every 5 seconds (or less frequently when queries take longer). Dashboards and Explorer views open on dozens of NOC screens share that same cached computation. After dispatching a command, its effect appears within a few seconds.
