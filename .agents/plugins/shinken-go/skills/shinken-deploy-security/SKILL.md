---
name: shinken-deploy-security
description: >-
  Deploy and harden Shinken-Go in Docker Compose or Kubernetes (Helm v3 chart), configure
  OIDC/OAuth2 SSO (Keycloak, Okta, Entra ID, Authentik), TLS/mTLS inter-daemon RPC, public
  API HTTPS, JWT/RBAC users, login rate limiting, and Prometheus monitoring. Use whenever
  asked to deploy, package, secure, or integrate Shinken-Go with SSO or Kubernetes.
---

# Deploy & Secure Shinken-Go

Use this runbook to deploy Shinken-Go to Docker Compose or Kubernetes and apply production security hardening.

## 1. Docker Compose Deployments

- **All-in-One Local Dev (6 real daemons over loopback RPC + database + non-root Nginx WebUI)**:
  ```bash
  docker compose up -d --build postgres shinken web
  ```
  Host ports are bound strictly to `127.0.0.1` by default (`8085->8080` WebUI, `8090` Broker API, `6557` Livestatus, `5667` NSCA, `5433` database). The local dev service sets `SHINKEN_DEV_MODE=true` and `SHINKEN_ALLOW_INSECURE_RPC=true`.
- **12-Container Full HA Cluster**:
  ```bash
  docker compose --profile cluster up -d --build \
    postgres arbiter arbiter-spare scheduler-1 scheduler-spare \
    poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
  ```
  In cluster mode, `arbiter` and `arbiter-spare` use separate local volumes (`shinken_arbiter_config` and `shinken_arbiter_spare_config`) and synchronize canonical configuration and HA leader leases via PostgreSQL, `web-cluster` load-balances across `broker-1:8090` and `broker-2:8090`, and `SHINKEN_DEV_MODE=false` with strong cluster tokens (or per-role `SHINKEN_RPC_ROLE_TOKENS`) is enforced.
- `all-in-one` keeps in `SHINKEN_STATE_DIR` (volume `shinken_state` in `docker-compose.yml`) the alerts sent while the database is down. Keep that directory on a persistent volume, writable by the container user, or a restart during an outage could not tell which alerts already left.
- Run one `all-in-one` per database. For several servers, use the separate roles.
- Always override default credentials (`SHINKEN_ADMIN_PASSWORD`, `SHINKEN_JWT_SECRET`, `SHINKEN_RPC_TOKEN`, `SHINKEN_NSCA_PASSWORD`, `POSTGRES_PASSWORD`, and `SHINKEN_CLUSTER_*`) before exposing outside localhost.

## 2. Kubernetes Deployment (Helm v3)

Chart location: `deploy/helm/shinken-go/`

1. Lint and render with strict secret validation before installing or upgrading:
   ```bash
   helm lint --strict deploy/helm/shinken-go
   helm template shinken deploy/helm/shinken-go \
     -f custom-values.yaml \
     --set security.strictSecrets=true > /tmp/shinken-manifests.yaml
   ```
2. Install / upgrade:
   ```bash
   helm upgrade --install shinken deploy/helm/shinken-go \
     --namespace monitoring --create-namespace \
     -f custom-values.yaml \
     --set security.strictSecrets=true
   ```
3. **Production HA & Security Defaults**:
   - **External Managed Database**: set `postgresql.enabled=false` and reference a Kubernetes Secret via `postgresql.externalSecretRef.name=<secret>` + `postgresql.externalSecretRef.key=database-url` (avoid plaintext `postgresql.externalUrl` in production).
   - **StatefulSet Multi-Replica Satellites**: `poller`, `broker`, `reactionner`, and `receiver` deploy as **StatefulSets** backed by headless Services (`<fullname>-<role>-headless`) so every replica derives a unique `--name $(POD_NAME)` and stable DNS `--advertise $(POD_NAME).<fullname>-<role>-headless` matching dynamically generated `shinken.cfg` satellite definitions. `broker` and `receiver` also expose regular ClusterIP Services for API (`:8090`), Livestatus (`:6557`), and passive/NSCA traffic.
   - **Arbiter & Scheduler HA Strategy**: `arbiter` and `scheduler` Deployments use `RollingUpdate` (`maxUnavailable: 0, maxSurge: 1`) with `replicas <= 1` (`arbiter.spare.enabled=true` and `scheduler.spare.enabled=true` for HA failover) and peer-component pod anti-affinity so upgrades/secret rotations never simultaneously kill primary and spare. `satellites.cfg` is mounted read-only from ConfigMap so PVC upgrades immediately pick up scaled StatefulSet satellites. `arbiter.readOnlyConfig=true` (GitOps default) mounts `/etc/shinken/config` read-only with `SHINKEN_READ_ONLY_CONFIG=true` and `cfg_dir=packs`. For live WebUI/API editing across Arbiter failover, keep `arbiter.database.enabled=true` (required when `arbiter.spare.enabled=true` or when `!arbiter.readOnlyConfig && !arbiter.persistence.enabled`) and optionally enable separate per-pod PVCs (`arbiter.persistence.enabled=true`). Schedulers always receive `SHINKEN_DATABASE_URL`, which is how they make sure that no alert is sent twice: rendering fails without a database, and `scheduler.database.enabled` no longer exists (remove it from your values).
   - **JWT Secret Length Invariant**: `SHINKEN_JWT_SECRET` / `security.jwtSecret` **must be at least 32 bytes** in production (`SHINKEN_DEV_MODE=false`). Helm `security.strictSecrets=true` rejects both `change-me-*` placeholders and `jwtSecret` shorter than 32 bytes.
   - **High Availability Primitives**: keep `arbiter.spare.enabled=true`, `scheduler.spare.enabled=true`, `broker.replicas >= 2`, `poller.replicas >= 2`, `pdb.enabled=true` (PDBs also cover `reactionner` and `receiver` when scaled `> 1`), and `affinity.podAntiAffinity=soft` (or `hard`).
   - **Hardened Workloads**: all pods run non-root (`runAsNonRoot: true`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, `seccompProfile: RuntimeDefault`, `automountServiceAccountToken: false`), Web UI runs non-root `nginxinc/nginx-unprivileged` on `:8080` probing local `/nginx-health`, `config.includeDemoObjects=false`, and `receiver.nsca.enabled=false` (`SHINKEN_NSCA_ADDR=""`) by default.
   - **Zero-Trust & Observability**: enable `networkPolicy.enabled=true` (with optional `networkPolicy.brokerDiscoveryEgress=true` for API discovery scans and `networkPolicy.oidcPorts` default `[443]`), `rpcTLS.enabled=true`, `ingress.tls`, and `serviceMonitor.enabled=true` (Prometheus scrapes Broker `/metrics` internally; Nginx never proxies `/metrics` publicly). `serviceMonitor.daemons.enabled=true` also scrapes the RPC port of every daemon, which answers even when the database is down: set `security.metricsToken`, point `serviceMonitor.bearerTokenSecret` to the same token, and give `serviceMonitor.daemons.tlsConfig` a client certificate when `rpcTLS.enabled=true`.

## 3. OIDC / OAuth2 SSO Configuration

Shinken-Go includes a zero-dependency OIDC relying party (Discovery + PKCE S256 + JWKS RS256/ES256 + HS256):
- Set on Broker(s) / `all-in-one` (or via Helm `oidc.*` values):
  - `SHINKEN_OIDC_ISSUER_URL` (e.g. `https://auth.example.com/realms/ops`)
  - `SHINKEN_OIDC_CLIENT_ID`
  - `SHINKEN_OIDC_CLIENT_SECRET`
  - `SHINKEN_OIDC_REDIRECT_URL` (`https://monitoring.example.com/api/v1/auth/oidc/callback`)
  - `SHINKEN_OIDC_ADMIN_GROUPS` (comma-separated, e.g. `shinken-admins,sre-leads`)
  - `SHINKEN_OIDC_OPERATOR_GROUPS` (comma-separated, e.g. `sre-oncall,noc`)
  - `SHINKEN_OIDC_DEFAULT_ROLE` (`viewer`)
  - `SHINKEN_OIDC_DISPLAY_NAME` (e.g. `Keycloak SSO`)
- Verify via `GET /api/v1/auth/oidc/config` → `{"enabled": true, "provider_name": "...", "login_url": "/api/v1/auth/oidc/login"}`.

## 4. Transport Security (mTLS RPC + API HTTPS)

- **Inter-daemon mTLS RPC** (set on all 6 daemon roles):
  - `--rpc-tls-cert` (`SHINKEN_RPC_TLS_CERT`)
  - `--rpc-tls-key` (`SHINKEN_RPC_TLS_KEY`)
  - `--rpc-tls-ca` (`SHINKEN_RPC_TLS_CA`) — enables mutual TLS client certificate verification.
  - Keep `SHINKEN_RPC_TOKEN` enabled in addition to mTLS for defense in depth.
- **Public API HTTPS** (on `broker` / `all-in-one`):
  - `--api-tls-cert` (`SHINKEN_API_TLS_CERT`) and `--api-tls-key` (`SHINKEN_API_TLS_KEY`).
- **RBAC, Rate Limiting & Wave 1–4 Security Env Vars**:
  - Roles: `admin`, `operator`, `viewer` (managed via `/api/v1/users` with last-admin protection; network discovery scans require `admin`).
  - `/api/v1/auth/login` enforces per-IP sliding-window rate limiting (`HTTP 429` + `Retry-After`).
  - Broker HTTP/Proxy/Metrics/SSRF hardening env vars (also exposed under Helm `security.*`):
    - `SHINKEN_TRUSTED_PROXIES` (`security.trustedProxies`): comma-separated proxy CIDRs for `X-Forwarded-For` / `X-Forwarded-Proto`.
    - `SHINKEN_ALLOW_INSECURE_COOKIES` (`security.allowInsecureCookies`): allow non-`Secure` cookies over plain HTTP (local dev only).
    - `SHINKEN_PROTECT_METRICS` (`security.protectMetrics`) & `SHINKEN_METRICS_TOKEN` (`security.metricsToken`, stored in Secret key `metrics-token`): require Bearer token on `/metrics`. Give the same token to every daemon to scrape its RPC port too.
    - `SHINKEN_DISCOVERY_ALLOWED_CIDRS` (`security.discoveryAllowedCIDRs`): comma-separated CIDRs permitted for API-triggered network discovery (fail-closed on invalid CIDR).
    - `SHINKEN_OIDC_ALLOWED_CIDRS` (`security.oidcAllowedCIDRs`) & `SHINKEN_OIDC_ALLOW_INSECURE_HTTP`: control permitted IdP CIDRs and HTTP dev override.
    - `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, `SHINKEN_LIVESTATUS_TLS_CERT`, `SHINKEN_LIVESTATUS_TLS_KEY`, `SHINKEN_LIVESTATUS_TLS_CA`: restrict & encrypt TCP Livestatus `:6557`.
    - `SHINKEN_NOTIFIER_ALLOWED_CIDRS`, `SHINKEN_ALLOW_PRIVATE_NOTIFIERS`: let the Reactionner reach internal webhooks and mail relays (refused by default).
    - `SHINKEN_NSCA_TLS_CERT`, `SHINKEN_NSCA_TLS_KEY`: wrap Receiver NSCA `:5667` in TLS.
    - `SHINKEN_LOG_LEVEL` & `SHINKEN_LOG_FORMAT`: configure structured logging (`json`/`text`, level).
    - `SHINKEN_PACKS_DIR`: zero-rebuild custom monitoring pack overlay directory.

## Verification Checklist

- `helm lint --strict deploy/helm/shinken-go` and `helm template ... --set security.strictSecrets=true` (with real secrets or `security.existingSecret`) succeed with 0 failures.
- `GET /nginx-health` on Web returns `200`, `GET /readyz` returns `200`, `GET /api/v1/overview` without token returns `401`, and `/metrics` is reachable only on internal Broker `:8090` (NOT publicly through Nginx).
- OIDC login redirects with PKCE `code_challenge_method=S256` and maps IdP groups to the expected Shinken-Go role.
