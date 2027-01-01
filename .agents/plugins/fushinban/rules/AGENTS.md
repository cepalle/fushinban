---
description: Rules to respect when configuring, extending, operating, securing or migrating Fushinban.
---

# Rules for Fushinban

1. **Validate before you apply.** Run `fushinban check-config --config-dir <dir>` before every reload. Through the API, change files with `PUT /api/v1/config/file`, which validates first and can be rolled back. Never delete the main file (`shinken.cfg` or `nagios.cfg`).
2. **Never touch the original installation during a migration.** Work on a dated copy. Never start `all-in-one` or `arbiter` on the original directory: they write there.
3. **Never cause a duplicate alert.**
   - Give every Scheduler the same `FUSHINBAN_DATABASE_URL`, and run one `all-in-one` per database. Never start another one on another database to work around an outage.
   - Never delete `.fushinban` in the configuration directory, nor `FUSHINBAN_STATE_DIR`: it records the alerts sent while the database was down. Keep it out of version control.
   - An *unconfirmed* alert may have been received. Ask the recipient before sending it again.
4. **Keep secrets out of files under version control.** Use environment variables or Kubernetes Secrets, including for the database address, which must not be on a command line.
5. **Do not lower the protections to make something work.** `FUSHINBAN_DEV_MODE` and the `FUSHINBAN_ALLOW_INSECURE_*` variables are for a test machine only. Name the network that needs access in the matching `*_ALLOWED_CIDRS` variable instead.
6. **Prefer the built-in checks and triggers** to external scripts. Never bring back Python triggers that evaluate code.
7. **Do not guess an option or a variable.** The references of the skills and `fushinban <command> --help` list them all.
