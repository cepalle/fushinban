<!-- Copy of docs/en/storage.md. Change that file, then run: node site/scripts/references.mjs -->

# Storage

Shinken-Go keeps states, history, measurements, accounts and configuration versions in PostgreSQL. Old data is removed for you.

## Prepare the database

PostgreSQL 16 is the version used in the tests. Create a database and its user, then give the address to the daemons:

```bash
export SHINKEN_DATABASE_URL="postgres://shinken:password@db.internal:5432/shinken?sslmode=require"
```

The tables are created and upgraded at startup. To do it yourself, set `SHINKEN_AUTO_MIGRATE=false` and run `shinken migrate` before each new version.

Behind PgBouncer in transaction mode, set `SHINKEN_DB_PGBOUNCER_TX_POOL=true`.

## How long data is kept

| Data | Variable | Default |
| --- | --- | --- |
| Detailed measurements | `SHINKEN_RETENTION_PERFDATA_DAYS` | 7 days |
| Hourly measurements | `SHINKEN_RETENTION_ROLLUP_DAYS` | 90 days |
| Changes of state | `SHINKEN_RETENTION_HISTORY_DAYS` | 90 days |
| Alerts sent | `SHINKEN_RETENTION_NOTIFICATION_DAYS` | As changes of state |
| Expired comments | `SHINKEN_RETENTION_COMMENTS_DAYS` | 90 days |
| Audit log | `SHINKEN_RETENTION_AUDIT_DAYS` | 365 days |

Charts of more than a day use the hourly measurements. The clean-up runs every hour (`SHINKEN_RETENTION_INTERVAL`). An administrator can see the sizes with `GET /api/v1/admin/maintenance/stats`, and start a clean-up with `POST /api/v1/admin/maintenance/prune`.

[Scale](./scaling.md#disk) helps you estimate the space needed.

## Without a database

Without `SHINKEN_DATABASE_URL`, `all-in-one` keeps everything in memory, for a trial. A restart loses it all, and the durations are shorter: one day of detailed measurements, and seven days of history. The `SHINKEN_MEMORY_MAX_*` variables, listed in the [reference](https://cepalle.github.io/shinken-go/docs/reference/#memory-without-a-database), limit the memory used.

## Back up

Back up two things:

- the PostgreSQL database, with `pg_dump` or your usual tool;
- the configuration directory, with its `.shinken` subdirectory.

## Under the hood

- Measurements are stored in one partition per day, so a day is removed at once, whatever its size.
- The current states are in compact tables, separate from the descriptions that rarely change.
- Long outputs that look alike are compressed together. `SHINKEN_OUTPUT_MUTUALIZATION=false` turns this off.
- Upgrades of the tables run one at a time, under a lock, and are verified by a checksum.
