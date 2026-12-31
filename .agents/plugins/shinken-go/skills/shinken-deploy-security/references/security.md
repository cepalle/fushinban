<!-- Copy of docs/en/security.md. Change that file, then run: node site/scripts/references.mjs -->

# Security

What to set before opening Shinken-Go to others, and how accounts, encryption and network rules work.

## Before production

- [ ] Change the password of `admin`, or set `SHINKEN_ADMIN_PASSWORD`.
- [ ] Set `SHINKEN_JWT_SECRET` (32 characters at least) and `SHINKEN_RPC_TOKEN` to random values: `openssl rand -hex 32`.
- [ ] Check that `SHINKEN_DEV_MODE` is not `true`.
- [ ] Serve the Web Console and the API over HTTPS.
- [ ] Protect the traffic [between the daemons](#between-the-daemons) if they are on several machines.
- [ ] Put the secrets in environment variables or Kubernetes Secrets, never in a `.cfg` file under version control.

## Accounts and roles

| Role | Can |
| --- | --- |
| `viewer` | See. Commands, event handlers and sensitive variables are hidden |
| `operator` | Also acknowledge, plan maintenance, force a check, comment |
| `admin` | Also change the configuration and the accounts, run a discovery, read the audit log |

An account linked to a contact (`contact_name`) only sees the hosts and services of this contact.

For the [pages of Nagios](https://cepalle.github.io/shinken-go/docs/integrations/#pages-of-nagios), `cgi.cfg` can give more. `authorized_for_system_commands` even lets an account stop the program: check these lists before you reuse a file.

Repeated sign-in failures from one address are slowed down.

## Single sign-on

Shinken-Go works with OpenID Connect providers such as Keycloak, Okta, Entra ID or Authentik. Set these on the `broker`, or on `all-in-one`:

```ini
SHINKEN_OIDC_ISSUER_URL=https://auth.example.com/realms/ops
SHINKEN_OIDC_CLIENT_ID=shinken
SHINKEN_OIDC_CLIENT_SECRET=...
SHINKEN_OIDC_REDIRECT_URL=https://monitoring.example.com/api/v1/auth/oidc/callback
SHINKEN_OIDC_ADMIN_GROUPS=monitoring-admins
SHINKEN_OIDC_OPERATOR_GROUPS=on-call,noc
SHINKEN_OIDC_DEFAULT_ROLE=viewer
SHINKEN_OIDC_DISPLAY_NAME=Company account
```

If the provider has a private address, add it to `SHINKEN_OIDC_ALLOWED_CIDRS`. With Helm, use the `oidc.*` values.

## Existing htpasswd file

`--htpasswd-file` accepts the accounts of an Apache file (bcrypt, `$apr1$` or `{SHA}`). Each user is the contact of the same name. A user without such a contact sees nothing, unless `--htpasswd-default-role` is `admin`.

## HTTPS

Either let a reverse proxy handle HTTPS, or give a certificate to the API with `SHINKEN_API_TLS_CERT` and `SHINKEN_API_TLS_KEY`.

Behind a proxy, list its addresses in `SHINKEN_TRUSTED_PROXIES`, so that the real addresses of the users are known.

## Between the daemons

`SHINKEN_RPC_TOKEN` is shared by all the daemons. For more protection:

- **Mutual TLS**: `SHINKEN_RPC_TLS_CERT`, `SHINKEN_RPC_TLS_KEY` and `SHINKEN_RPC_TLS_CA` on each daemon. Certificates are read again when they change.
- **One token per role**: `SHINKEN_RPC_ROLE_TOKENS=arbiter=...,scheduler=...`, so that a stolen token only gives one role.

## Network rules

| What | Default | Setting |
| --- | --- | --- |
| Livestatus | This machine only | `SHINKEN_LIVESTATUS_ALLOWED_CIDRS`, or certificates with `SHINKEN_LIVESTATUS_TLS_CA` |
| NSCA | This machine only | `SHINKEN_NSCA_ALLOWED_CIDRS`, `SHINKEN_NSCA_TLS_CERT` |
| SNMP traps | Not received | `SHINKEN_SNMP_TRAP_ADDR`, `SHINKEN_SNMP_TRAP_ALLOWED_CIDRS` |
| Alerts to private addresses | Refused | `SHINKEN_NOTIFIER_ALLOWED_CIDRS` |
| Discovery of private addresses | Refused | `SHINKEN_DISCOVERY_ALLOWED_CIDRS` |
| Checks of the Poller's own machine | Refused | `SHINKEN_ALLOW_LOOPBACK_PROBES` |
| `/metrics` of the API | Open | `SHINKEN_PROTECT_METRICS`, `SHINKEN_METRICS_TOKEN` |

Checks can never reach the metadata address of the cloud providers, which gives credentials.

## Your plugins

External programs are refused until you name their directory. See [your own plugins](https://cepalle.github.io/shinken-go/docs/checks/#your-own-plugins).

## Change a secret

- **JWT**: put the old value in `SHINKEN_JWT_PREVIOUS_SECRET` and the new one in `SHINKEN_JWT_SECRET`. Sessions stay open. Remove the old one later.
- **RPC token**: change it on every daemon, then restart them.

## Verify what you install

Binaries come with checksums signed by the release workflow: see [binaries](./install.md#binaries). Images are scanned before they are published.
