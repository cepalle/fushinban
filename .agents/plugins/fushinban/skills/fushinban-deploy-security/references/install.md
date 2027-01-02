<!-- Copy of docs/en/install.md. Change that file, then run: node site/scripts/references.mjs -->

# Install

Start with Docker Compose to try Fushinban. In production, use a binary with systemd, or the Helm chart on Kubernetes.

## Docker Compose

This starts the engine, the Web Console and the database, with a demonstration configuration:

```bash
git clone https://github.com/cepalle/fushinban.git
cd fushinban
docker compose up -d --build
```

| Address | What answers |
| --- | --- |
| `http://localhost:8085` | Web Console, user `admin`, password `fushinban-admin` |
| `http://localhost:8090` | API, `/healthz`, `/readyz` and `/metrics` |
| `localhost:6557` | Livestatus |
| `localhost:5667` | NSCA |

The Web Console is in English or French. It follows the language of the browser, and the menu at the bottom left changes it. States, plugin output and API errors stay in English.

The ports only listen on your machine. Before opening them to others, set your own `FUSHINBAN_ADMIN_PASSWORD`, `FUSHINBAN_JWT_SECRET`, `FUSHINBAN_RPC_TOKEN`, `FUSHINBAN_NSCA_PASSWORD` and `POSTGRES_PASSWORD`, and set `FUSHINBAN_DEV_MODE` to `false`.

### Prebuilt container images (GHCR)

To start the demo immediately without cloning the repository or compiling from source, run the published multi-architecture images (`amd64` and `arm64`) from GitHub Container Registry:

```bash
docker network create fushinban
docker run -d --name fushinban --network fushinban -p 127.0.0.1:8090:8090 \
  -e FUSHINBAN_DEV_MODE=true ghcr.io/cepalle/fushinban:latest
docker run -d --name fushinban-web --network fushinban -p 127.0.0.1:8085:8080 \
  -e API_UPSTREAM=fushinban:8090 ghcr.io/cepalle/fushinban-web:latest
```

Open `http://localhost:8085` and sign in with `admin` and `fushinban-admin`. For persistence across restarts, pass `-e FUSHINBAN_DATABASE_URL=...` pointing at PostgreSQL or a mounted SQLite volume.

### First 5 minutes in the demo

Once signed in to `http://localhost:8085`, walk through Fushinban's flagship workflows on the built-in demo dataset:

1. **See causes instead of alert noise**: Open *Root Problems*. `payment-gw-01` (`Gateway Link`) appears at the top with `checkout-worker-01` (`Settlement Queue`) counted underneath as a suppressed downstream impact, alongside a warning on `cache-01` (`Redis Hit Ratio`).
2. **Inspect the causal diagnosis**: Click `payment-gw-01` to open the side *Details* panel without losing your place. Review *Where it comes from*, *Around the start*, and *What suffers from it*, then press `Esc` to close.
3. **Trace business impact visually**: Open *Topology & Graph* and switch to the *Impact DAG* tab to follow the failure path from `payment-gw-01` up to the `Checkout Revenue Flow` composite `bp_rule` service.
4. **Drill down at scale**: Open *Explorer* and toggle *Squares*, *Cards*, and *Lines* across realms, host groups, hosts, and services. Click any element to narrow the scope, or click *What is wrong here?* to inspect the group.
5. **Explore charts and dashboards**: Click `web-01 / HTTP Latency` or `cache-01 / Redis Hit Ratio` to view live performance charts and thresholds, then open *Dashboards* and click *New dashboard* to try the *Control room* or *On call* templates. See the [Web Console guide](https://cepalle.github.io/fushinban/docs/console/) and [Dashboards guide](https://cepalle.github.io/fushinban/docs/dashboards/) for more.

## Cluster on one machine

The same file can start a full cluster of 12 containers, to see a failover for yourself. Copy `.env.example` to `.env` first, and fill in its secrets.

```bash
docker compose --profile cluster up -d --build \
  postgres arbiter arbiter-spare scheduler-1 scheduler-spare \
  poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
```

The Web Console is then at `http://localhost:8086`, and the two Brokers answer on ports `8091` and `8092`.

## Binaries

Each [release](https://github.com/cepalle/fushinban/releases) has a binary for Linux, Windows and macOS (`amd64` and `arm64`), the files of the Web Console (`fushinban-web-<tag>.tar.gz`), and signed checksums. Check what you downloaded:

```bash
sha256sum -c --ignore-missing SHA256SUMS.txt
cosign verify-blob --bundle SHA256SUMS.txt.bundle \
  --certificate-identity-regexp="^https://github.com/cepalle/fushinban/.github/workflows/release\.yml@" \
  --certificate-oidc-issuer="https://token.actions.githubusercontent.com" \
  SHA256SUMS.txt
```

Then check a configuration, and start:

```bash
fushinban check-config --config-dir ./configs/demo
fushinban all-in-one --config-dir ./configs/demo --dev-mode
```

Without `FUSHINBAN_DATABASE_URL`, everything is kept in memory and lost when the process stops. That is enough for a trial, not for production. To keep it without installing a database, name a file: `FUSHINBAN_DATABASE_URL=sqlite:/var/lib/fushinban/fushinban.db`. For a server, [choose a database](https://cepalle.github.io/fushinban/docs/storage/#choose-the-database).

`--dev-mode` accepts the default password and plain HTTP. Never use it on a server that others can reach.

## systemd

The units in [deploy/systemd](https://github.com/cepalle/fushinban/tree/main/deploy/systemd) run `all-in-one`, or one role per server with `fushinban@<role>`. They expect:

- the binary in `/usr/local/bin/fushinban`, and a `fushinban` user;
- the configuration in `/etc/fushinban`;
- the settings in `/etc/fushinban/fushinban.env`, plus `/etc/fushinban/<role>.env` for a single role;
- `/var/lib/fushinban`, writable by the `fushinban` user.

```ini
# /etc/fushinban/fushinban.env
FUSHINBAN_DATABASE_URL=postgres://fushinban:password@db.internal:5432/fushinban?sslmode=require
FUSHINBAN_JWT_SECRET=at-least-32-random-characters-here
FUSHINBAN_RPC_TOKEN=another-random-secret
FUSHINBAN_ADMIN_PASSWORD=your-password
```

```bash
systemctl enable --now fushinban-all-in-one
systemctl reload fushinban-all-in-one   # reads the configuration again
```

## Windows Service

The Windows binary runs natively under the Windows Service Control Manager with no wrapper required. Place `fushinban.exe` in `C:\Program Files\Fushinban\`, place your configuration in `C:\ProgramData\Fushinban\etc\`, and set system environment variables (`FUSHINBAN_DATABASE_URL`, `FUSHINBAN_JWT_SECRET`, `FUSHINBAN_RPC_TOKEN`, `FUSHINBAN_ADMIN_PASSWORD`) before registering the service from an elevated PowerShell prompt:

```powershell
New-Service -Name Fushinban `
  -BinaryPathName '"C:\Program Files\Fushinban\fushinban.exe" all-in-one --config-dir "C:\ProgramData\Fushinban\etc"' `
  -DisplayName "Fushinban" `
  -Description "Fushinban distributed monitoring engine" `
  -StartupType Automatic
Start-Service Fushinban
```

To reload configuration on Windows without restarting the service, call `POST /api/v1/config/reload` or click *Hot Reload Arbiter* on the *Config & Validator* page. Stop or remove the service with `Stop-Service Fushinban` and `sc.exe delete Fushinban`.

## Kubernetes

```bash
helm install fushinban oci://ghcr.io/cepalle/fushinban/charts/fushinban \
  --namespace monitoring --create-namespace \
  --set security.strictSecrets=true \
  --set security.existingSecret=fushinban-prod-secrets
```

The chart is also in `deploy/helm/fushinban`.

| Subject | What the chart does | Value |
| --- | --- | --- |
| Secrets | Refuses example secrets, and a JWT secret shorter than 32 bytes | `security.strictSecrets=true` |
| Database | Starts PostgreSQL, or uses [yours](https://cepalle.github.io/fushinban/docs/storage/#choose-the-database), of any kind, from a Secret | `postgresql.enabled=false`, `postgresql.externalSecretRef.name` |
| Failover | One spare for the Arbiter, and one shared by the Schedulers | `arbiter.spare.enabled`, `scheduler.spare.enabled` |
| Upgrades | The new Arbiter or Scheduler is ready before the old one stops | `RollingUpdate`, `maxUnavailable: 0` |
| Satellites | As many Pollers, Reactionners, Receivers and Brokers as you ask for | `poller.replicas`, `broker.replicas` |
| Configuration | Read-only by default. For changes from the Web Console, keep the database for the Arbiter | `arbiter.readOnlyConfig=false`, `arbiter.database.enabled=true` |
| Network | Rules between the pods | `networkPolicy.enabled=true` |
| Encryption | Mutual TLS between the roles | `rpcTLS.enabled=true` |
| Monitoring | Prometheus targets | `serviceMonitor.enabled`, `serviceMonitor.daemons.enabled` |

Containers run without root rights, on a read-only file system. NSCA is off until you set `receiver.nsca.enabled=true`.

The chart runs one active Scheduler. For more than about 100,000 services, raise `scheduler.primary.replicas`: see [several Schedulers](https://cepalle.github.io/fushinban/docs/scaling/#several-schedulers).

## After the installation

1. Sign in to the Web Console and change the password of the administrator.
2. Give each person an account, or set up [single sign-on](./security.md#single-sign-on).
3. Set the [mail server](https://cepalle.github.io/fushinban/docs/extend/#notifications) for the alerts.
4. Have another system [watch Fushinban itself](https://cepalle.github.io/fushinban/docs/high-availability/#watch-fushinban).
