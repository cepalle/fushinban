# Nezuban

[![CI](https://github.com/cepalle/nezuban/actions/workflows/ci.yml/badge.svg)](https://github.com/cepalle/nezuban/actions/workflows/ci.yml)
[![Releases](https://img.shields.io/github/v/release/cepalle/nezuban?include_prereleases&display_name=tag&label=Release)](https://github.com/cepalle/nezuban/releases)
[![Status: Beta](https://img.shields.io/badge/Status-Beta%20%28In%20Development%29-orange.svg)](https://github.com/cepalle/nezuban/releases)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](./LICENSE)

[Version française](./README.fr.md) · [Website](https://cepalle.github.io/nezuban/) · [Documentation](https://cepalle.github.io/nezuban/docs/) · [AI skills](https://cepalle.github.io/nezuban/skills/)

> [!WARNING]
> **Active development (Beta).** Nezuban is currently under active development and published as `v1.0.0-beta.x` pre-releases. Features, APIs, and database schemas may still change before `v1.0.0`. Test it side by side with your existing monitoring before using it in production.

**Keep your Nagios configuration. Change the engine.** Nezuban loads Nagios 3/4 and Shinken 2.x files as they are, shows the cause of an outage before its consequences, and keeps checking when a server goes down.

Formerly named Shinken-Go: [what changes for you](https://cepalle.github.io/nezuban/docs/migration/#coming-from-shinken-go).

<picture>
  <source media="(prefers-color-scheme: light)" srcset="./site/src/assets/console/problems-light.webp" />
  <img src="./site/src/assets/console/problems-dark.webp" alt="Root problems page of the Web Console: one line per cause, with the hosts and services it affects under it" />
</picture>

## Target scale

**250,000 services in one cluster, checked every 5 minutes, or 100,000 checked every minute.** Beyond that, add Schedulers. See [the limits and how to size an installation](https://cepalle.github.io/nezuban/docs/scaling/).

## What you get

- **Compatibility**: templates, groups, time periods, macros, Nagios plugins, 172 external commands, Livestatus, NSCA and NRPE. See [what is supported and what is not](https://cepalle.github.io/nezuban/docs/compatibility/).
- **One binary** for Linux, Windows and macOS, with PostgreSQL, MySQL, MariaDB, MongoDB, Oracle or SQLite. It runs everything on one server, or one role per server.
- **High availability**: checks go on when an Arbiter, a Scheduler or the database stops, and an alert is never sent twice.
- **A Web Console** with causes, impacts, charts, reports, and a configuration editor with validation and rollback.
- **Built-in checks**, 15 monitoring packs, network discovery, single sign-on, HTTPS and mutual TLS.

## Try it

```bash
git clone https://github.com/cepalle/nezuban.git
cd nezuban
docker compose up -d --build
```

Open <http://localhost:8085> and sign in with `admin` and `nezuban-admin`. For production, see [binaries, systemd and Kubernetes](https://cepalle.github.io/nezuban/docs/install/).

To see how Nezuban reads your own files, without changing them:

```bash
nezuban check-config -s --config-dir /etc/nagios
```

## Documentation

| | |
| --- | --- |
| Start | [Install](./docs/en/install.md) · [Migrate from Nagios or Shinken](./docs/en/migration.md) · [Compatibility](./docs/en/compatibility.md) |
| Use | [Configure](./docs/en/configuration.md) · [Checks](./docs/en/checks.md) · [Extend](./docs/en/extend.md) · [Integrations](./docs/en/integrations.md) |
| Operate | [High availability](./docs/en/high-availability.md) · [Scale](./docs/en/scaling.md) · [Storage](./docs/en/storage.md) · [Security](./docs/en/security.md) |
| Look up | [Commands, API and variables](./docs/en/reference.md) |

It is also [on the website](https://cepalle.github.io/nezuban/docs/), with a search field.

**AI skills** teach an assistant to configure, extend, migrate, operate and secure Nezuban. [Download them](https://cepalle.github.io/nezuban/skills/), or read them in [.agents/plugins/nezuban](./.agents/plugins/nezuban).

## Contribute

```bash
go test ./...                        # the engine
npm --prefix web ci && npm --prefix web test   # the Web Console
node site/scripts/build.mjs          # the website, and the checks of the documentation
```

The documentation is in `docs/en` and `docs/fr`: change both. Then run `node site/scripts/references.mjs`, which copies the English pages into the skills.

## License

[GNU AGPL v3.0 or later](./LICENSE).
