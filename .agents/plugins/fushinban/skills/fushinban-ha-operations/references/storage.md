<!-- Copy of docs/en/storage.md. Change that file, then run: node site/scripts/references.mjs -->

# Storage

Fushinban keeps states, history, measurements, accounts and configuration versions in a database of your choice. Old data is removed for you.

## Choose the database

| Database | Address in `FUSHINBAN_DATABASE_URL` | Tested version | Installation |
| --- | --- | --- | --- |
| PostgreSQL | `postgres://user:password@host:5432/fushinban` | 16 | All |
| MySQL | `mysql://user:password@host:3306/fushinban` | 8.0 and 8.4 | All |
| MariaDB | `mariadb://user:password@host:3306/fushinban` | 11.4 | All |
| MongoDB | `mongodb://user:password@host:27017/fushinban?replicaSet=rs0` | 8.0, as a replica set | All |
| Oracle | `oracle://user:password@host:1521/service` | 23ai | All |
| SQLite | `sqlite:/var/lib/fushinban/fushinban.db` | Built in | `all-in-one` only |

> [!TIP]
> **PostgreSQL is the recommended backend for high-scale and HA deployments (up to 250,000 services).** Its native schema, daily time-series partitions, and the [reference figures](./scaling.md#reference-figures) were built and measured for it. MySQL, MariaDB, Oracle, MongoDB, and SQLite use the shared `docstore` backend, which is suited for small-to-medium installations (and SQLite is `all-in-one` only when you do not want to run an external database).

The features and the guarantees are the same everywhere: an alert is never sent twice, and the same tests run on every database.

Redis, Memcached and CouchDB, which some Shinken modules used, are refused. They cannot write several records at once in a way that survives a crash, and an alert could then be sent twice.

## Prepare the database

Create an empty database and its user, who must be allowed to create tables. Then give the address to the daemons:

```bash
export FUSHINBAN_DATABASE_URL="postgres://fushinban:password@db.internal:5432/fushinban?sslmode=require"
```

In the address, write the special characters of the password as in a web address: `%40` for `@`, `%2F` for `/`.

| Database | What to know |
| --- | --- |
| MySQL, MariaDB | Add `?tls=true` to encrypt. Keep `innodb_flush_log_at_trx_commit=1`, the default value: otherwise a power cut could erase an alert that was sent |
| MongoDB | A replica set is required, even with a single member. Add `&tls=true` to encrypt |
| Oracle | The address names the service. The user needs `CREATE SESSION`, `CREATE TABLE` and a quota on its tablespace. Add `?SSL=true` to encrypt |
| SQLite | The file is created for you. Put it on a local disk, never on a network share |

> [!WARNING]
> If the database has replicas, make them synchronous. After a failover to a late replica, Fushinban could forget an alert that was sent.

The tables are created and upgraded at startup. To do it yourself, set `FUSHINBAN_AUTO_MIGRATE=false` and run `fushinban migrate` before each new version.

With PostgreSQL behind PgBouncer in transaction mode, set `FUSHINBAN_DB_PGBOUNCER_TX_POOL=true`.

## How long data is kept

| Data | Variable | Default |
| --- | --- | --- |
| Detailed measurements | `FUSHINBAN_RETENTION_PERFDATA_DAYS` | 7 days |
| Hourly measurements | `FUSHINBAN_RETENTION_ROLLUP_DAYS` | 90 days |
| Changes of state | `FUSHINBAN_RETENTION_HISTORY_DAYS` | 90 days |
| Alerts sent | `FUSHINBAN_RETENTION_NOTIFICATION_DAYS` | As changes of state |
| Expired comments | `FUSHINBAN_RETENTION_COMMENTS_DAYS` | 90 days |
| Audit log | `FUSHINBAN_RETENTION_AUDIT_DAYS` | 365 days |
| Output dictionaries (`output_dictionary`) | `FUSHINBAN_RETENTION_OUTPUT_DICT_DAYS` | 30 days |

Charts of more than a day use the hourly measurements. The clean-up runs every hour (`FUSHINBAN_RETENTION_INTERVAL`). An administrator can inspect table counts (including `output_dictionary`), the proportional *Storage Row Distribution* bar, and the server's active `effective_policy` with `GET /api/v1/admin/maintenance/stats` (or on *Operations*), and trigger a confirmed clean-up with `POST /api/v1/admin/maintenance/prune`.

[Scale](./scaling.md#disk) helps you estimate the space needed.

## Without a database

Without `FUSHINBAN_DATABASE_URL`, `all-in-one` keeps everything in memory, for a trial. A restart loses it all, and the durations are shorter: one day of detailed measurements, and seven days of history. The `FUSHINBAN_MEMORY_MAX_*` variables, listed in the [reference](https://cepalle.github.io/fushinban/docs/reference/#memory-without-a-database), limit the memory used.

## Back up

Back up two things:

- the database, with its usual tool, such as `pg_dump`, `mysqldump` or `mongodump`. For SQLite, use `sqlite3 fushinban.db ".backup copy.db"` rather than copying the file;
- the configuration directory, with its `.fushinban` subdirectory.

To change databases (for example from SQLite to PostgreSQL, or from MySQL to PostgreSQL), stop the daemons and copy everything with `fushinban db-copy`:

```bash
fushinban db-copy \
  --from sqlite:/var/lib/fushinban/fushinban.db \
  --to postgres://fushinban:password@db.example.com:5432/fushinban?sslmode=require
```

It transfers accounts (including password hashes and OIDC bindings), configuration files and revisions, live states, downtimes, recurring maintenance schedules, acknowledgements, comments, overrides, history, notifications, audit entries and performance data. Pass `--skip-history` or `--skip-perfdata` to move faster, and `--force` only to merge into a non-empty destination.

## Under the hood

<!-- diagram:storage -->

- With PostgreSQL, measurements are stored in one partition per day, so a day is removed at once, whatever its size. The current states are in compact tables, separate from the descriptions that rarely change.
- With the other databases (MySQL, MariaDB, Oracle, MongoDB, and SQLite), the shared `docstore` engine keeps an in-RAM mirror of live states in each Broker (count about 1 KB more per service) and serializes writes through a single-writer lock. This keeps small-to-medium installations simple and identical in behavior, while PostgreSQL remains the right choice once write concurrency or object counts grow large.
- These databases share one implementation of the rules. A new one only needs a [small adapter](https://github.com/cepalle/fushinban/blob/main/internal/store/docstore/engine.go), checked by a ready-made test suite.
- Long outputs that look alike are compressed together. `FUSHINBAN_OUTPUT_MUTUALIZATION=false` turns this off.
- Upgrades of the tables run one at a time, under a lock, and are verified by a checksum.
