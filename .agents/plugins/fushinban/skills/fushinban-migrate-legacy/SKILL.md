---
name: fushinban-migrate-legacy
description: >-
  Migrate an existing Nagios 3/4 or Shinken 2.x (Python) installation to Fushinban without
  touching the original: backup, conversion of .cfg files, import of states, acknowledgements,
  downtimes, comments, history and measurements, side-by-side comparison, switch and rollback.
  Use whenever asked to migrate, convert legacy .cfg files or import legacy data.
---

# Migrate from Nagios or Shinken

| Need | Read |
| --- | --- |
| Every step with its commands, what the conversion changes, what replaces the modules | [migration.md](./references/migration.md) |
| What is supported, ignored or different | [compatibility.md](./references/compatibility.md) |

[zero-loss-migrate.sh](./scripts/zero-loss-migrate.sh) (Linux, macOS) and [zero-loss-migrate.ps1](./scripts/zero-loss-migrate.ps1) (Windows) do steps 1 to 3, and stop if a count differs. Run them with `--help` or `Get-Help` first.

## Steps

1. **Back up** the configuration, states, logs, measurements and plugins, with a list of SHA-256 checksums. Work on this copy only.
2. **Count.** Run `fushinban check-config -s` on the copy. Note the number of hosts, services, contacts, commands and time periods, and check the intervals: without `interval_length`, a warning says whether they were taken as minutes or seconds.
3. **Convert** into a new directory, first with `--dry-run --json` to get the warnings. Then count again: the numbers must be the same. Stop if they are not.
4. **Go through the warnings with the user**: external plugins to allow, Python triggers to rewrite, modules to replace.
5. **Import** the past before the first start: `fushinban migrate`, then `fushinban import-legacy-data` with `--dry-run`, then without.
6. **Compare side by side** for a few days, with the notification commands set to `builtin://notify_log`. The two installations do not know each other: both would send every alert.
7. **Switch** only when the user agrees. Stop the old notifications first, then enable the new ones.

## Never do this

- Change, delete or start Fushinban on the original directory.
- Put the database address on the command line: use `FUSHINBAN_DATABASE_URL`.
- Hide a difference in the counts, or a directive without effect.

## Done when

- The counts are the same, and `check-config` reports zero errors.
- `GET /api/v1/problems` shows the acknowledgements and downtimes of the old installation, and `GET /api/v1/history` its history.
- The user knows how to go back: stop Fushinban, start the old service.
