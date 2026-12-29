---
name: shinken-configure
description: >-
  Configure Shinken-Go monitoring objects (.cfg files): hosts, services, multi-template
  inheritance, realms, timeperiods, contacts, notificationways, hostextinfo/serviceextinfo,
  bp_rule business processes, all 4 Shinken modulations, dependencies, escalations, and live
  Arbiter hot-reload/rollback. Use whenever asked to add, edit, validate, structure, or
  troubleshoot Shinken-Go .cfg monitoring configurations.
---

# Configure Shinken-Go Monitoring Objects

Use this workflow to safely author, validate, and deploy Nagios/Shinken `.cfg` definitions in Shinken-Go without breaking a running cluster.

## Full Directive Reference

Read [directives-reference.md](./references/directives-reference.md) when you need exact syntax for templates, `+`/`null` inheritance, `bp_rule`, all 4 modulations, `notificationway`, `hostextinfo`/`serviceextinfo`, `timeperiod` date exceptions, or `duplicate_foreach`.

## Step-by-Step Workflow

1. **Inspect current configuration layout**:
   - Check `shinken.cfg` (or legacy `nagios.cfg`) for `cfg_file`, `cfg_dir`, `resource_file`, `$USERn$`, and optional `interval_length`.
   - Keep objects cleanly separated by concern (`timeperiods.cfg`, `commands.cfg`, `contacts.cfg`, `realms.cfg`, `templates.cfg`, `hosts.cfg`, `services.cfg`, `dependencies.cfg`, `advanced.cfg`, `packs/`).
2. **Design reusable templates first (`register 0`)**:
   - Define base `generic-host` / `generic-service` templates and role templates (`linux-server`, `web-server`, `db-server`).
   - Attach shared services either via `hostgroup_name` OR Shinken-style host template names (`host_name linux-server`), and use `duplicate_foreach _MACRO` when generating repetitive per-disk/per-port checks.
   - Use `business_impact` (`0` minimal .. `5` critical) on business-facing hosts/services and `parents` / `hostdependency` / `servicedependency` so Root-Problem vs Impact propagation suppresses downstream noise automatically.
3. **Wire multi-channel alerting (`notificationway`) & operator context (`extinfo`)**:
   - Define `notificationway` blocks filtered by `min_business_impact` and timeperiods (`email-workhours`, `pager-critical-24x7`) and attach them to contacts via `notificationways`.
   - Add `notes`, `notes_url`, `action_url`, `icon_image`, and `2d_coords` directly on objects or via `define hostextinfo` / `define serviceextinfo` (only `http://` / `https://` URLs are rendered as clickable links in the NOC UI).
4. **Validate before applying**:
   - **Local / CLI**:
     ```bash
     shinken check-config --config-dir ./configs/demo
     ```
   - **Live API Sandbox (no disk write)**:
     `POST /api/v1/config/validate` with `{"filename": "snippet.cfg", "content": "..."}`.
5. **Apply atomically with rollback safety**:
   - **Live API / WebUI**: Save via `PUT /api/v1/config/file` (`{"path": "hosts.cfg", "content": "...", "message": "Add edge-lb-02", "expected_sha256": "<loaded-sha256>"}` — or send `If-Match: "<sha256>"`). Arbiter stages a copy, checks optimistic-lock concurrency (`HTTP 409 sha256_mismatch` / `HTTP 412 precondition_failed` on stale hash), validates the full config directory (`HTTP 422` on any error without touching disk), writes atomically, hot-reloads all satellites, and records a `ConfigRevision` in the database. Delete safely with `DELETE /api/v1/config/file?path=<path>&expected_sha256=<sha256>`.
   - **Rollback if needed**: `GET /api/v1/config/revisions` → `POST /api/v1/config/revisions/{id}/rollback` (or 1-click **Rollback** in WebUI → *Config & Validator*).

   - **Files edited by hand** (without the API) are read when the Arbiter starts and merged with the database. If the same file was also changed in the Web Console, that version wins and yours is kept in `<config-dir>/.shinken/backup`. Leave `.shinken` out of version control and never edit it.

## Verification Checklist

- `shinken check-config --config-dir <dir>` exits `0` with `Configuration OK — zero errors.`
- With several Schedulers, no dispatch warning is left. Hosts linked by `parents`, dependencies or `bp_rule` stay on the same Scheduler, so `check-config` warns about a linked group too big for one Scheduler (split it), and about links between realms monitored by different Schedulers (the two sides do not share their state: move the hosts to the same realm).
- No circular `parents` chains or template inheritance cycles.
- Every `check_command`, `event_handler`, `check_period`, `notification_period`, `contact`, `notificationway`, `trigger`, and modulation name resolves cleanly.
- After live reload, confirm the new `config_hash` propagated to all daemons via `GET /api/v1/topology`.
