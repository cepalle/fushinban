# Installer

Commencez avec Docker Compose pour essayer Fushinban. En production, utilisez un binaire avec systemd, ou le chart Helm sur Kubernetes.

## Docker Compose

Cette commande démarre le moteur, la Console web et la base de données, avec une configuration de démonstration :

```bash
git clone https://github.com/cepalle/fushinban.git
cd fushinban
docker compose up -d --build
```

| Adresse | Ce qui répond |
| --- | --- |
| `http://localhost:8085` | Console web, utilisateur `admin`, mot de passe `fushinban-admin` |
| `http://localhost:8090` | API, `/healthz`, `/readyz` et `/metrics` |
| `localhost:6557` | Livestatus |
| `localhost:5667` | NSCA |

La Console web est en français ou en anglais. Elle suit la langue du navigateur, et le menu en bas à gauche permet d'en changer. Les états, la sortie des plugins et les erreurs de l'API restent en anglais.

Les ports n'écoutent que sur votre machine. Avant de les ouvrir à d'autres, choisissez vos propres valeurs de `FUSHINBAN_ADMIN_PASSWORD`, `FUSHINBAN_JWT_SECRET`, `FUSHINBAN_RPC_TOKEN`, `FUSHINBAN_NSCA_PASSWORD` et `POSTGRES_PASSWORD`, et mettez `FUSHINBAN_DEV_MODE` à `false`.

## Un cluster sur une seule machine

Le même fichier peut lancer un cluster complet de 12 conteneurs, pour voir une bascule de vos propres yeux. Copiez d'abord `.env.example` en `.env`, et remplissez ses secrets.

```bash
docker compose --profile cluster up -d --build \
  postgres arbiter arbiter-spare scheduler-1 scheduler-spare \
  poller-1 poller-2 reactionner-1 receiver-1 broker-1 broker-2 web-cluster
```

La Console web est alors sur `http://localhost:8086`, et les deux Brokers répondent sur les ports `8091` et `8092`.

## Binaires

Chaque [version](https://github.com/cepalle/fushinban/releases) fournit un binaire pour Linux, Windows et macOS (`amd64` et `arm64`), les fichiers de la Console web (`fushinban-web-<tag>.tar.gz`) et des sommes de contrôle signées. Vérifiez ce que vous avez téléchargé :

```bash
sha256sum -c --ignore-missing SHA256SUMS.txt
cosign verify-blob --bundle SHA256SUMS.txt.bundle \
  --certificate-identity-regexp="^https://github.com/cepalle/fushinban/.github/workflows/release\.yml@" \
  --certificate-oidc-issuer="https://token.actions.githubusercontent.com" \
  SHA256SUMS.txt
```

Puis validez une configuration, et démarrez :

```bash
fushinban check-config --config-dir ./configs/demo
fushinban all-in-one --config-dir ./configs/demo --dev-mode
```

Sans `FUSHINBAN_DATABASE_URL`, tout reste en mémoire et disparaît à l'arrêt du processus. C'est suffisant pour un essai, pas pour la production. Pour tout garder sans installer de base, nommez un fichier : `FUSHINBAN_DATABASE_URL=sqlite:/var/lib/fushinban/fushinban.db`. Pour un serveur, [choisissez une base](./storage.md#choisir-la-base).

`--dev-mode` accepte le mot de passe par défaut et le HTTP non chiffré. Ne l'utilisez jamais sur un serveur que d'autres peuvent joindre.

## systemd

Les unités de [deploy/systemd](https://github.com/cepalle/fushinban/tree/main/deploy/systemd) lancent `all-in-one`, ou un rôle par serveur avec `fushinban@<role>`. Elles attendent :

- le binaire dans `/usr/local/bin/fushinban`, et un utilisateur `fushinban` ;
- la configuration dans `/etc/fushinban` ;
- les réglages dans `/etc/fushinban/fushinban.env`, et dans `/etc/fushinban/<role>.env` pour un rôle seul ;
- `/var/lib/fushinban`, accessible en écriture à l'utilisateur `fushinban`.

```ini
# /etc/fushinban/fushinban.env
FUSHINBAN_DATABASE_URL=postgres://fushinban:password@db.internal:5432/fushinban?sslmode=require
FUSHINBAN_JWT_SECRET=at-least-32-random-characters-here
FUSHINBAN_RPC_TOKEN=another-random-secret
FUSHINBAN_ADMIN_PASSWORD=your-password
```

```bash
systemctl enable --now fushinban-all-in-one
systemctl reload fushinban-all-in-one   # relit la configuration
```

## Kubernetes

```bash
helm install fushinban oci://ghcr.io/cepalle/fushinban/charts/fushinban \
  --namespace monitoring --create-namespace \
  --set security.strictSecrets=true \
  --set security.existingSecret=fushinban-prod-secrets
```

Le chart se trouve aussi dans `deploy/helm/fushinban`.

| Sujet | Ce que fait le chart | Valeur |
| --- | --- | --- |
| Secrets | Refuse les secrets d'exemple, et un secret JWT de moins de 32 octets | `security.strictSecrets=true` |
| Base de données | Démarre PostgreSQL, ou utilise [la vôtre](./storage.md#choisir-la-base), quelle qu'elle soit, depuis un Secret | `postgresql.enabled=false`, `postgresql.externalSecretRef.name` |
| Bascule | Une réserve pour l'Arbiter, et une commune aux Schedulers | `arbiter.spare.enabled`, `scheduler.spare.enabled` |
| Mises à jour | Le nouvel Arbiter ou Scheduler est prêt avant l'arrêt de l'ancien | `RollingUpdate`, `maxUnavailable: 0` |
| Satellites | Autant de Pollers, Reactionners, Receivers et Brokers que demandé | `poller.replicas`, `broker.replicas` |
| Configuration | En lecture seule par défaut. Pour la modifier depuis la Console web, gardez la base pour l'Arbiter | `arbiter.readOnlyConfig=false`, `arbiter.database.enabled=true` |
| Réseau | Règles entre les pods | `networkPolicy.enabled=true` |
| Chiffrement | TLS mutuel entre les rôles | `rpcTLS.enabled=true` |
| Surveillance | Cibles Prometheus | `serviceMonitor.enabled`, `serviceMonitor.daemons.enabled` |

Les conteneurs tournent sans droits root, sur un système de fichiers en lecture seule. NSCA est coupé tant que vous ne mettez pas `receiver.nsca.enabled=true`.

Le chart fait tourner un seul Scheduler actif. Au-delà d'environ 100 000 services, augmentez `scheduler.primary.replicas` : voyez [plusieurs Schedulers](./scaling.md#plusieurs-schedulers).

## Après l'installation

1. Connectez-vous à la Console web et changez le mot de passe de l'administrateur.
2. Donnez un compte à chaque personne, ou configurez la [connexion unique](./security.md#connexion-unique).
3. Indiquez le [serveur de messagerie](./extend.md#notifications) des alertes.
4. Faites [surveiller Fushinban lui-même](./high-availability.md#surveiller-fushinban) par un autre système.
