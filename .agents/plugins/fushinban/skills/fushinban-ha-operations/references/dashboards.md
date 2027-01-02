<!-- Copy of docs/en/dashboards.md. Change that file, then run: node site/scripts/references.mjs -->

# Dashboards

Build custom operational views on a 12-column grid, slice any shared board on the fly with URL parameters, rotate boards automatically on NOC wall screens, edit layouts visually or as `version: 2` JSON, and provision dashboards automatically through `/api/v1/views`.

![Global NOC Control Room free-form dashboard with fleet KPIs, active root causes, frontend HTTP latency chart with threshold badges, and realm health cards](console:dashboards "Free-form 12-column dashboard with fleet KPIs, active root causes, frontend HTTP latency chart with off-scale threshold badges, and realm health cards.")

## Starter templates

Open *Dashboards* (`/portals`) and click *New dashboard* to start from one of four built-in templates — each card displays an SVG wireframe preview of its grid layout before creation:

| Template | Best for | Pre-populated elements |
| --- | --- | --- |
| *Control room* | NOC wall screens covering the whole cluster | Full-width *Figures* summary, unhandled *Problems* by symptom, auto-level *Cards*, and a 500-host *Squares* mosaic |
| *One team or one site* | Dedicated portal scoped to a realm or host group | Summary *Figures*, host *Squares* mosaic, symptom *Problems*, check *Lines* table, and live *Events* stream |
| *On call* | Shift triage focused strictly on unacknowledged work | Unhandled KPIs (`unhandled`, `hosts_down`, `services_trouble`), unhandled symptom *Problems*, unhandled host *Lines*, and recent state changes |
| *Blank* | Custom boards built from scratch | Empty grid ready for individual elements or pasted JSON |

To see every dashboard and saved filter visible to your account — even when a default team board opens first — visit `/portals?view=all` or click *All dashboards*. Use *Duplicate* to fork any shared dashboard into a private copy you can customize freely.

## Visual editing, undo/redo and widget focus

Click *Edit* on any dashboard you own (or have shared `edit` access to) to rearrange, resize, and configure elements live on the 12-column grid:

- **Template & widget wireframe previews**: both the *New dashboard* picker and the *Add an element* gallery display wireframe layout thumbnails so you can preview card structure before adding it.
- **Undo / Redo history**: every layout edit is tracked in a bounded 30-step history. Use the toolbar *Undo* / *Redo* buttons or press `Ctrl+Z` and `Ctrl+Shift+Z` / `Ctrl+Y` (`Cmd` on macOS) outside text inputs.
- **Click-anywhere selection & grip-only drag**: click anywhere inside a card to select it and open its configuration in the side panel (inner links stay inert while editing). Reorder cards strictly from the top-left grip handle (*Drag to reorder*) so selecting text or clicking controls never drags a widget accidentally.
- **12-column snap guides & live resize pill**: dragging a widget's bottom-right corner displays dashed 12-column snap guides across the grid and a live column-by-row dimension badge (`2`–`12` cols, `Auto` or `1`–`12` rows). Focus the corner handle and use `ArrowLeft` / `ArrowRight` / `ArrowUp` / `ArrowDown` for exact keyboard resizing. On narrower screens, click *Collapse* / *Expand* to tuck the editor panel out of the way.
- **Batch Measure Picker**: inside a *Measures* (`multi_perfdata`) widget's settings, use the searchable host combobox, choose a service, and tick multiple metrics at once to add them in a single batch (up to 16 targets per card).
- **Fullscreen widget focus**: in view mode, click *Focus fullscreen* in any card header to expand a single chart, problem list, or mosaic into a full-viewport modal (`Esc` closes).

## Refresh cadence and Wall-Mode TV playlists

View mode includes live refresh controls and hands-free NOC rotation:

- **Refresh cadence & pause**: pick a view-mode polling cadence in the top toolbar (`Live`, `15s`, `30s`, `60s`, or `Paused`), click *Pause* / *Resume* to freeze all charts while investigating an incident, or click *Refresh All* to force an immediate refresh of every widget on screen.
- **Wall-Mode TV Playlist rotation**: when two or more dashboards are visible, click *TV Playlist* on the *All dashboards* page to enter *Wall Mode* and rotate through all dashboards every 30 seconds (`/portals?playlist=all&every=30`). You can also link a wall screen straight to a chosen subset and interval:
  - `?playlist=id1,id2&every=30` rotates only the listed dashboard IDs in order (unknown or unauthorized IDs are skipped automatically).
  - `?playlist=all&every=30` rotates every dashboard visible to the signed-in account.
  - `every` sets the dwell time in seconds (`5` to `600`, default `30`).
  - A floating bottom HUD shows the current slide index, countdown, and *Previous dashboard* / *Pause playlist* / *Next dashboard* / *Stop playlist* controls. It hides automatically after 4 seconds of pointer inactivity and reappears on pointer movement (or stays visible while paused).

## Layout JSON specification (`version: 2`)

Every dashboard is stored as a JSON document editable directly in the *As text* side panel of the dashboard editor or via the REST API.

```json
{
  "version": 2,
  "scope": { "realm": "Europe" },
  "range": "6h",
  "widgets": [
    {
      "id": "w-1",
      "type": "status",
      "title": "",
      "width": 12,
      "height": 0,
      "config": { "detail": "number" }
    }
  ]
}
```

### Top-level fields

| Field | Values | Meaning |
| --- | --- | --- |
| `version` | `2` | Current layout schema version. Earlier saved layouts (`counters`, `weather`, `span`) are upgraded automatically on read |
| `scope` | Object (`realm`, `hostgroup`, `servicegroup`, `business_impact`, `check`, `host`) | Default scope of the dashboard. Leave `{}` for the whole installation |
| `range` | `1h`, `6h`, `24h`, `7d`, `30d` | Default time range for performance charts (defaults to `6h`) |
| `widgets` | Array of widget objects | Ordered list of elements placed left-to-right on a 12-column grid |

### Common widget fields

| Field | Values | Meaning |
| --- | --- | --- |
| `id` | String (e.g. `w-1`) | Unique widget identifier within the dashboard |
| `type` | `status`, `problems`, `multi_perfdata`, `events`, `sla_summary`, `markdown_note` | Element type |
| `title` | String | Custom header title; leave `""` to auto-name the card from its data |
| `width` | Integer `2` to `12` | Column span on the 12-column desktop grid (clamped automatically) |
| `height` | Integer `0` to `12` | `0` sizes automatically to content; `1` to `12` fixes height in steps of `80px` (`height * 80px`) with internal scroll |
| `scope` | Optional selection object | Pins this widget to its own scope regardless of the dashboard or URL scope |
| `config` | Object | Widget-specific options documented below |

## Widget types and options

### `status` — Health rollups

Renders any level of the installation at five levels of detail:

| Key | Values | Default |
| --- | --- | --- |
| `detail` | `number` (*Figures*), `bar` (*Bar*), `mosaic` (*Squares*), `tiles` (*Cards*), `table` (*Lines*) | `tiles` |
| `level` | `auto` (level directly below scope), `realm`, `hostgroup`, `servicegroup`, `business_impact`, `check`, `host`, `service` | `auto` |
| `show` | `all`, `problems`, `unhandled` | `all` |
| `sort` | `severity`, `problems`, `size`, `name` | `severity` |
| `limit` | Integer `1` to `500` | `1` (`number`/`bar`), `500` (`mosaic`), `12` (`tiles`), `10` (`table`) |
| `figures` | Array of `unhandled`, `handled`, `impacts`, `hosts_down`, `services_trouble`, `health` (used when `detail` is `number`) | All 6 figures |

### `problems` — Root problems

| Key | Values | Default |
| --- | --- | --- |
| `group_by` | `symptom`, `check`, `host`, `hostgroup`, `servicegroup`, `realm`, `none` (*One by one*) | `none` |
| `unhandled` | Boolean (`true` shows only problems neither acknowledged nor in downtime) | `false` |
| `limit` | Integer `1` to `500` | `8` |

### `multi_perfdata` — Comparative measures

Plots up to 16 targets via `POST /api/v1/perfdata/batch`, grouping series by unit so incompatible scales never collide on one axis:

| Key | Values | Default |
| --- | --- | --- |
| `display` | `numbers` (latest values), `lines` (latest values + sparklines), `chart` (full multi-series curve) | `chart` |
| `from` | `""` (follows the dashboard range), or `1h`, `6h`, `24h`, `7d`, `30d` | `""` |
| `targets` | Newline- or comma-separated `host/service/metric` strings, or an array of `{ host, service, metric, label }` objects | `""` |

> [!TIP]
> When a service name itself contains a slash (for example `Disk /var`) and you omit the metric name, end the target string with a trailing slash: `db-01/Disk /var/`. Otherwise the last segment after `/` is parsed as the metric name.

### `events` — Live event feed

| Key | Values | Default |
| --- | --- | --- |
| `kind` | `""` (all), `problem`, `state_change`, `notification` | `""` |
| `state` | Optional state filter (`DOWN`, `CRITICAL`, `WARNING`, `UNKNOWN`, `OK`, `UP`) | `""` |
| `q` | Optional substring search across host, service, and message | `""` |
| `unhandled` | Boolean | `false` |
| `limit` | Integer `1` to `500` | `10` |

### `sla_summary` — Service levels

On live SLA windows, the *SLA Compliance* widget (`SLASummaryWidget`) surfaces a burning-SLO header banner whenever any target is in `exhausted`, `fast_burn`, or `slow_burn` state, floats burning SLOs to the top, and renders compact *Exhausted* / *Fast Burn* / *Slow Burn* badges alongside the *Exhausts in …* error-budget forecast.

| Key | Values | Default |
| --- | --- | --- |
| `window` | `""` (each object's `fushinban_sla_window`), or `24h`, `7d`, `30d`, `90d` | `""` |
| `limit` | Integer `1` to `500` | `4` |

### `markdown_note` — Operator runbook card

| Key | Values | Default |
| --- | --- | --- |
| `text` | Plain text where `# ` starts a heading, `- ` starts a bullet item, and `http://` or `https://` addresses become clickable links | `""` |

## Per-reader URL overrides

Any viewer can narrow a shared dashboard to a specific realm, host group, or time range using the top toolbar without saving or affecting anyone else. Choices are stored directly in the URL query parameters:

- `?scope=...`: URL-encoded selection pairs, for example `?scope=realm%3DEurope%26hostgroup%3Dweb-servers`.
- `?range=...`: one of `1h`, `6h`, `24h`, `7d`, `30d`.

Click *Back to its own settings* to clear temporary overrides. Note that widgets with an explicit `widget.scope`, `multi_perfdata` targets, and `sla_summary` lists keep their configured targets regardless of the reader scope.

## Copy-paste JSON recipes

Paste any of the following layouts into *Edit* → *As text* → *Apply*, or send them in the `layout` field of `POST /api/v1/views`.

### 1. NOC wallboard

```json
{
  "version": 2,
  "scope": {},
  "range": "6h",
  "widgets": [
    { "id": "w-1", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "number" } },
    { "id": "w-2", "type": "problems", "title": "", "width": 7, "height": 6, "config": { "group_by": "symptom", "unhandled": true, "limit": 12 } },
    { "id": "w-3", "type": "status", "title": "", "width": 5, "height": 6, "config": { "detail": "tiles", "level": "realm", "limit": 12 } },
    { "id": "w-4", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "mosaic", "level": "host", "limit": 500 } }
  ]
}
```

### 2. On-call triage board

```json
{
  "version": 2,
  "scope": {},
  "range": "6h",
  "widgets": [
    { "id": "w-1", "type": "status", "title": "", "width": 8, "height": 0, "config": { "detail": "number", "figures": ["unhandled", "hosts_down", "services_trouble"] } },
    { "id": "w-2", "type": "markdown_note", "title": "On-call links", "width": 4, "height": 0, "config": { "text": "# Incident bridge\n- Runbook: https://wiki.example.com/oncall\n- Escalation: #ops-escalation" } },
    { "id": "w-3", "type": "problems", "title": "", "width": 12, "height": 0, "config": { "group_by": "symptom", "unhandled": true, "limit": 20 } },
    { "id": "w-4", "type": "status", "title": "", "width": 6, "height": 5, "config": { "detail": "table", "level": "host", "show": "unhandled", "limit": 20 } },
    { "id": "w-5", "type": "events", "title": "", "width": 6, "height": 5, "config": { "kind": "state_change", "limit": 20 } }
  ]
}
```

### 3. Team or realm portal

```json
{
  "version": 2,
  "scope": { "realm": "Europe" },
  "range": "24h",
  "widgets": [
    { "id": "w-1", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "bar", "level": "auto" } },
    { "id": "w-2", "type": "status", "title": "", "width": 6, "height": 5, "config": { "detail": "mosaic", "level": "host", "limit": 500 } },
    { "id": "w-3", "type": "problems", "title": "", "width": 6, "height": 5, "config": { "group_by": "symptom", "limit": 10 } },
    { "id": "w-4", "type": "status", "title": "", "width": 6, "height": 5, "config": { "detail": "table", "level": "check", "limit": 15 } },
    { "id": "w-5", "type": "multi_perfdata", "title": "Web latency", "width": 6, "height": 5, "config": { "display": "chart", "from": "", "targets": "web-01/HTTP Latency/http_ms\nweb-02/HTTP Latency/http_ms" } }
  ]
}
```

### 4. SLA and performance board

```json
{
  "version": 2,
  "scope": {},
  "range": "7d",
  "widgets": [
    { "id": "w-1", "type": "sla_summary", "title": "", "width": 6, "height": 5, "config": { "window": "30d", "limit": 8 } },
    { "id": "w-2", "type": "multi_perfdata", "title": "Database & Cache", "width": 6, "height": 5, "config": { "display": "lines", "from": "24h", "targets": "db-primary/PostgreSQL Connections/connections\ndb-replica/Replication Lag/lag_ms\ncache-01/Redis Hit Ratio/evictions" } },
    { "id": "w-3", "type": "multi_perfdata", "title": "Frontend latency (7d)", "width": 12, "height": 5, "config": { "display": "chart", "from": "7d", "targets": "web-01/HTTP Latency/http_ms\nweb-02/HTTP Latency/http_ms" } }
  ]
}
```

## Sharing, permissions and RBAC

Open *Name and sharing* on any dashboard you own (or edit) to configure visibility. When sharing with contact groups, the *Contact groups* chip combobox suggests configured groups and lets you pick from suggestions or type a group name and press `Enter` to add removable chips:

| Field | Values | Rule |
| --- | --- | --- |
| `share_scope` | `private`, `groups`, `all` | Any user can create `private` boards or share with contact groups they belong to (`groups`); only `admin` can set `all` |
| `share_groups` | List of contact group names | Required when `share_scope` is `groups` |
| `share_access` | `view`, `edit` | Grants read-only access or collaborative layout editing to shared viewers |
| `default_for_team` | Boolean | Marks this dashboard as the default landing view when opening *Dashboards* (a group default takes precedence over a global default) |

> [!NOTE]
> Sharing a dashboard never widens monitoring permissions. Every widget queries the Broker under the signed-in reader's own `contact_name` scope, so restricted users only see the hosts and services they are already authorized to view.

## Automating dashboards via `/api/v1/views`

Manage dashboards as code from CI/CD or GitOps scripts using `GET`, `POST`, `PUT`, and `DELETE` on `/api/v1/views`:

```bash
# Authenticate
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "fushinban-admin"}' | jq -r .token)

# List all dashboards
curl -s -H "Authorization: Bearer $TOKEN" "http://localhost:8090/api/v1/views?kind=portal"

# Create a shared team dashboard
VIEW_ID=$(curl -s -X POST http://localhost:8090/api/v1/views \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "name": "Europe NOC",
    "description": "Primary Europe wallboard",
    "kind": "portal",
    "team": "sre-eu",
    "share_scope": "groups",
    "share_groups": ["ops-eu"],
    "share_access": "view",
    "default_for_team": true,
    "layout": {
      "version": 2,
      "scope": { "realm": "Europe" },
      "range": "6h",
      "widgets": [
        { "id": "w-1", "type": "status", "title": "", "width": 12, "height": 0, "config": { "detail": "number" } },
        { "id": "w-2", "type": "problems", "title": "", "width": 12, "height": 0, "config": { "group_by": "symptom", "unhandled": true, "limit": 10 } }
      ]
    }
  }' | jq -r .id)

# Update its layout
curl -s -X PUT "http://localhost:8090/api/v1/views/$VIEW_ID" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"description": "Updated Europe wallboard"}'

# Delete it
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" "http://localhost:8090/api/v1/views/$VIEW_ID"
```
