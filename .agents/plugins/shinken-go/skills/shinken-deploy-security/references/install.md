<!-- Copy of docs/en/install.md. Change that file, then run: node site/scripts/references.mjs -->

# Install

Start with Docker Compose to try Shinken-Go. In production, use a binary with systemd, or the Helm chart on Kubernetes.

## Docker Compose

This starts the engine, the Web Console and the database, with a demonstration configuration:

```bash
git clone https://github.com/cepalle/shinken-go.git
cd shinken-go
docker compose up -d --build
```

| Address | What answers |
| --- | --- |
| `http://localhost:8085` | Web Console, user `admin`, password `shinken-admin` |
| `http://localhost:8090` | API, `/healthz`, `/readyz` and `/metrics` |
| `localhost:6557` | Livestatus |
| `localhost:5667` | NSCA |

The ports only listen on your machine. Before opening them to others, set your own `SHINKEN_ADMIN_PASSWORD`, `SHINKEN_JWT_SECRET`, `SHINKEN_RPC_TOKEN`, `SHINKEN_NSCA_PASSWORD` and `POSTGRES_PASSWORD`, and set `SHINKEN_DEV_MODE` to `false`.

## Cluster on one machine

The same file can start a full cluster of 12 containers, to see a failover for yourself. Copy `.env.example` to `.env` first, and fill in its secrets.

```bash
docker compose --profile cluster up -d --build \
  postgres arbiter arbiter-spare scheduler-1 scheduler-spare \
  poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
```

The Web Console is then at `http://localhost:8086`, and the two Brokers answer on ports `8091` and `8092`.

## Binaries

Each [release](https://github.com/cepalle/shinken-go/releases) has a binary for Linux, Windows and macOS (`amd64` and `arm64`), the files of the Web Console (`shinken-web-<tag>.tar.gz`), and signed checksums. Check what you downloaded:

```bash
sha256sum -c --ignore-missing SHA256SUMS.txt
cosign verify-blob --bundle SHA256SUMS.txt.bundle \
  --certificate-identity-regexp="^https://github.com/cepalle/shinken-go/.github/workflows/release\.yml@" \
  --certificate-oidc-issuer="https://token.actions.githubusercontent.com" \
  SHA256SUMS.txt
```

Then check a configuration, and start:

```bash
shinken check-config --config-dir ./configs/demo
shinken all-in-one --config-dir ./configs/demo --dev-mode
```

Without `SHINKEN_DATABASE_URL`, everything is kept in memory and lost when the process stops. That is enough for a trial, not for production. To keep it without installing a database, name a file: `SHINKEN_DATABASE_URL=sqlite:/var/lib/shinken/shinken.db`. For a server, [choose a database](https://cepalle.github.io/shinken-go/docs/storage/#choose-the-database).

`--dev-mode` accepts the default password and plain HTTP. Never use it on a server that others can reach.

## systemd

The units in [deploy/systemd](https://github.com/cepalle/shinken-go/tree/main/deploy/systemd) run `all-in-one`, or one role per server with `shinken@<role>`. They expect:

- the binary in `/usr/local/bin/shinken`, and a `shinken` user;
- the configuration in `/etc/shinken`;
- the settings in `/etc/shinken/shinken.env`, plus `/etc/shinken/<role>.env` for a single role;
- `/var/lib/shinken`, writable by the `shinken` user.

```ini
# /etc/shinken/shinken.env
SHINKEN_DATABASE_URL=postgres://shinken:password@db.internal:5432/shinken?sslmode=require
SHINKEN_JWT_SECRET=at-least-32-random-characters-here
SHINKEN_RPC_TOKEN=another-random-secret
SHINKEN_ADMIN_PASSWORD=your-password
```

```bash
systemctl enable --now shinken-all-in-one
systemctl reload shinken-all-in-one   # reads the configuration again
```

## Kubernetes

```bash
helm install shinken oci://ghcr.io/cepalle/shinken-go/charts/shinken-go \
  --namespace monitoring --create-namespace \
  --set security.strictSecrets=true \
  --set security.existingSecret=shinken-prod-secrets
```

The chart is also in `deploy/helm/shinken-go`.

| Subject | What the chart does | Value |
| --- | --- | --- |
| Secrets | Refuses example secrets, and a JWT secret shorter than 32 bytes | `security.strictSecrets=true` |
| Database | Starts PostgreSQL, or uses [yours](https://cepalle.github.io/shinken-go/docs/storage/#choose-the-database), of any kind, from a Secret | `postgresql.enabled=false`, `postgresql.externalSecretRef.name` |
| Failover | One spare for the Arbiter, and one shared by the Schedulers | `arbiter.spare.enabled`, `scheduler.spare.enabled` |
| Upgrades | The new Arbiter or Scheduler is ready before the old one stops | `RollingUpdate`, `maxUnavailable: 0` |
| Satellites | As many Pollers, Reactionners, Receivers and Brokers as you ask for | `poller.replicas`, `broker.replicas` |
| Configuration | Read-only by default. For changes from the Web Console, keep the database for the Arbiter | `arbiter.readOnlyConfig=false`, `arbiter.database.enabled=true` |
| Network | Rules between the pods | `networkPolicy.enabled=true` |
| Encryption | Mutual TLS between the roles | `rpcTLS.enabled=true` |
| Monitoring | Prometheus targets | `serviceMonitor.enabled`, `serviceMonitor.daemons.enabled` |

Containers run without root rights, on a read-only file system. NSCA is off until you set `receiver.nsca.enabled=true`.

The chart runs one active Scheduler. For more than about 100,000 services, raise `scheduler.primary.replicas`: see [several Schedulers](https://cepalle.github.io/shinken-go/docs/scaling/#several-schedulers).

## After the installation

1. Sign in to the Web Console and change the password of the administrator.
2. Give each person an account, or set up [single sign-on](./security.md#single-sign-on).
3. Set the [mail server](https://cepalle.github.io/shinken-go/docs/extend/#notifications) for the alerts.
4. Have another system [watch Shinken-Go itself](https://cepalle.github.io/shinken-go/docs/high-availability/#watch-shinken-go).
