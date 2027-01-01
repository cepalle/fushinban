---
name: fushinban-deploy-security
description: >-
  Install and secure Fushinban: Docker Compose, binaries with systemd, Kubernetes with the Helm
  chart, secrets, accounts and roles, OpenID Connect single sign-on (Keycloak, Okta, Entra ID,
  Authentik), HTTPS, mutual TLS between daemons, network rules, environment variables. Use
  whenever asked to deploy, upgrade, expose, harden or connect it to an identity provider.
---

# Deploy and secure Fushinban

| Need | Read |
| --- | --- |
| Docker Compose, binaries, systemd, Kubernetes | [install.md](./references/install.md) |
| Accounts, single sign-on, HTTPS, mutual TLS, network rules, rotation of secrets | [security.md](./references/security.md) |
| Every command, API address and environment variable | [reference.md](./references/reference.md) |

## Steps

1. **Choose.** Docker Compose for a trial, a binary with systemd or the Helm chart in production. One `all-in-one` per database; for several servers, use the separate roles.
2. **Prepare the secrets** before the first start: administrator, `FUSHINBAN_JWT_SECRET` (32 characters at least), `FUSHINBAN_RPC_TOKEN`, NSCA and database passwords. Never reuse those of the examples.
3. **Keep the state directory** of `all-in-one` (`FUSHINBAN_STATE_DIR`) on a persistent disk that the user of the process can write to.
4. **With Helm**, render before installing, with `security.strictSecrets=true`, which refuses weak secrets:

   ```bash
   helm lint --strict deploy/helm/fushinban
   helm template fushinban deploy/helm/fushinban -f values.yaml --set security.strictSecrets=true
   ```

   Read `deploy/helm/fushinban/values.yaml` for the values. Upgrade with `helm upgrade --install`.
5. **Open it to the network last**, once the list [before production](./references/security.md#before-production) is done.

## Done when

- `GET /readyz` answers `200`, and `GET /api/v1/overview` without a token answers `401`.
- The Web Console opens over HTTPS, and `/metrics` cannot be read from outside.
- `FUSHINBAN_DEV_MODE` is not `true`, and no example password works.
- With single sign-on, a user of each group gets the expected role.
