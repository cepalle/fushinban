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

- **All-in-One (6 real daemons over loopback RPC + Postgres 16 + Nginx WebUI)**:
  ```bash
  docker compose up -d --build postgres shinken web
  ```
- **12-Container Full HA Cluster**:
  ```bash
  docker compose --profile cluster up -d --build \
    postgres arbiter arbiter-spare scheduler-1 scheduler-spare \
    poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
  ```
- Always override default dev credentials (`SHINKEN_ADMIN_PASSWORD`, `SHINKEN_JWT_SECRET`, `SHINKEN_RPC_TOKEN`, `SHINKEN_NSCA_PASSWORD`, `POSTGRES_PASSWORD`) before exposing outside localhost.

## 2. Kubernetes Deployment (Helm v3)

Chart location: `deploy/helm/shinken-go/`

1. Lint and render before installing or upgrading:
   ```bash
   helm lint --strict deploy/helm/shinken-go
   helm template shinken deploy/helm/shinken-go -f custom-values.yaml > /tmp/shinken-manifests.yaml
   ```
2. Install / upgrade:
   ```bash
   helm upgrade --install shinken deploy/helm/shinken-go \
     --namespace monitoring --create-namespace \
     -f custom-values.yaml
   ```
3. For production, use an external managed PostgreSQL 16 instance (`postgres.enabled=false`, `secrets.databaseUrl=...`), scale `broker.replicas >= 2` (active-active `LISTEN/NOTIFY` SSE), and keep `arbiter.spare.enabled=true` and `scheduler.spare.enabled=true`.

## 3. OIDC / OAuth2 SSO Configuration

Shinken-Go includes a zero-dependency OIDC relying party (Discovery + PKCE S256 + JWKS RS256/ES256 + HS256):
- Set on Broker(s) / `all-in-one`:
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
- **RBAC & Rate Limiting**:
  - Roles: `admin`, `operator`, `viewer` (managed via `/api/v1/users` with last-admin protection).
  - `/api/v1/auth/login` enforces per-IP sliding-window rate limiting (`HTTP 429` + `Retry-After`).

## Verification Checklist

- `helm lint --strict deploy/helm/shinken-go` succeeds with 0 failures.
- `GET /readyz` returns `200`, `GET /api/v1/overview` without token returns `401`, and `GET /metrics` exposes Prometheus gauges.
- OIDC login redirects with PKCE `code_challenge_method=S256` and maps IdP groups to the expected Shinken-Go role.
