---
name: fushinban-configure
description: >-
  Write, check and apply Fushinban configuration (.cfg files in Nagios and Shinken syntax):
  hosts, services, templates and inheritance, groups, time periods, contacts, notification ways,
  escalations, dependencies, business rules (bp_rule), modulations, structured forms, change
  drafts (/api/v1/config/drafts), scheduled inventory sources (define fushinban_source), and
  changes to a running system with rollback. Use whenever asked to add, edit, validate or debug
  monitored objects.
---

# Configure Fushinban

Syntax, examples and API requests are in [configuration.md](./references/configuration.md). Read it before writing a definition.

## Steps

1. **Look at what exists.** Read the main file (`shinken.cfg` or `nagios.cfg`), what it includes, and the templates. Follow the existing layout and names. On a running system, inspect template inheritance with `GET /api/v1/config/provenance`.
2. **Check `interval_length`.** Without it, `check_interval 5` means 5 seconds, or 5 minutes in files recognized as Nagios or Shinken ones; `check-config` warns about it. Use explicit durations (`5m`) in new files.
3. **Use templates** (`register 0`) and host groups instead of repeating definitions. Use `duplicate_foreach` for one service per disk or port, and `define fushinban_source` for scheduled cloud/CMDB/VMware inventory sync (which stages updates into Change Drafts and never auto-deletes missing hosts).
4. **Describe causes.** Set `parents` and dependencies, so that one failure gives one alert, and `business_impact` on what matters to users.
5. **Validate**, and read the warnings too:

   ```bash
   fushinban check-config -s --config-dir <dir>
   ```

6. **Apply.**
   - Files on disk: reload with `SIGHUP`, `systemctl reload` or `POST /api/v1/config/reload`.
   - Direct file edit via API: `PUT /api/v1/config/file` with the `expected_sha256` you read. On `409` or `412`, read the file again and redo your change; never force it.
   - Staged review workflow (structured forms, bulk attribute edits, or delegated editors): create a draft with `POST /api/v1/config/drafts` or `POST /api/v1/config/drafts/bulk`, check it with `POST /api/v1/config/drafts/{id}/validate`, submit for admin approval with `POST /api/v1/config/drafts/{id}/submit`, and apply atomically with `POST /api/v1/config/drafts/{id}/apply`.
7. **Confirm.** In `GET /api/v1/topology`, all the daemons have the same new `config_hash`. If something is wrong, roll back to the previous revision.

## Done when

- `check-config` ends with `Configuration OK — zero errors.` and the exit code `0`.
- The number of hosts and services, and the intervals shown by `-s`, are the expected ones.
- No warning is left about a group too big for one Scheduler, or about links between realms with different Schedulers.
