# Documentation

Fushinban monitors your servers, network and services. It loads Nagios 3/4 and Shinken 2.x configuration files as they are, and runs from a single binary with the [database](./storage.md#choose-the-database) of your choice.

## Where to start

| You want to | Read |
| --- | --- |
| Try it on your machine | [Install](./install.md#docker-compose) |
| Move from Nagios or Shinken | [Migrate](./migration.md) |
| Know if your files are supported | [Compatibility](./compatibility.md) |
| Know how many services it can check | [Scale](./scaling.md) |
| Use the Explorer, Inspector, and Root Problems | [Web Console](./console.md) |
| Build and automate custom dashboards | [Dashboards](./dashboards.md) |
| Triage an outage, use shortcuts, reduce alert fatigue | [Operator playbooks](./playbooks.md) |
| Add hosts and services | [Configure](./configuration.md) |
| Monitor a website, a database or a cloud account | [Checks](./checks.md) |
| Survive the loss of a server | [High availability](./high-availability.md) |
| Connect Thruk, NagVis, NSCA or a script | [Integrations](./integrations.md) |

## How it works

Six roles share the work. They run together in one `all-in-one` process, or each on its own server.

<!-- diagram:architecture -->

| Role | What it does |
| --- | --- |
| `arbiter` | Reads the configuration, shares the hosts among the Schedulers, and replaces a Scheduler that stops |
| `scheduler` | Decides what to check and when, computes states, finds causes, and decides who to alert |
| `poller` | Runs the checks |
| `reactionner` | Sends the alerts and runs the event handlers |
| `receiver` | Receives results and commands from outside: NSCA, HTTP, `nagios.cmd` |
| `broker` | Stores everything in the database, and serves the API, the Web Console and Livestatus |

Pollers and Reactionners fetch their work from the Schedulers, and Brokers fetch the results to store.

## Words used here

- **Check**: one run of a command that gives a state (OK, WARNING, CRITICAL or UNKNOWN), a message and measurements.
- **Cause and impact**: when a router fails, the servers behind it become unreachable. The router is the cause. The servers are its impact, and raise no alert of their own.
- **Realm**: a group of hosts monitored by its own Schedulers and Pollers, such as a data centre.
- **Spare**: a process that waits, ready to replace another one.

## Help

Report a problem or ask a question in the [GitHub issues](https://github.com/cepalle/fushinban/issues). An AI assistant can also work with Fushinban once it has the [skills](https://cepalle.github.io/fushinban/skills/).
