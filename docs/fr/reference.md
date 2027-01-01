# Référence

Commandes, API et variables d'environnement. `shinken <command> --help` donne toujours les options de la version que vous avez.

## Commandes

| Commande | Usage |
| --- | --- |
| `shinken all-in-one` | Tout lancer dans un seul processus |
| `shinken arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker` | Lancer un seul rôle |
| `shinken check-config` | Valider une configuration. `-s` ajoute un résumé de la charge. `shinken -v` fait la même chose |
| `shinken migrate-config` | [Convertir](./migration.md) des fichiers Nagios ou Shinken |
| `shinken import-legacy-data` | [Importer](./migration.md#3-importer-le-passé) états, historique et mesures |
| `shinken packs` | Lister, décrire, installer ou retirer des [packs de surveillance](./extend.md#packs-de-surveillance) |
| `shinken discover` | [Analyser un réseau](./extend.md#découverte) |
| `shinken migrate` | Créer ou mettre à jour les tables de la base |
| `shinken db-copy` | [Copier les données](./storage.md#sauvegarder) d'une base prise en charge vers une autre |
| `shinken db-encrypt` | [Chiffrer la base](./security.md#chiffrer-la-base), ou changer de clé |
| `shinken objects-cache` | Écrire un fichier `objects.cache` |
| `shinken nagios`, `shinken nagiostats` | [Prendre la place](./compatibility.md#programmes-de-nagios) des programmes de Nagios |
| `shinken status-dat` | Expliquer comment écrire un fichier `status.dat` |
| `shinken version` | Afficher la version |

Sous Linux et macOS, `SIGHUP` fait relire la configuration à `arbiter` et à `all-in-one`. Sous Windows, le binaire fonctionne aussi nativement en tant que service Windows lorsqu'il est lancé par le gestionnaire de services (`sc.exe`).

## API

L'API écoute sur le port 8090. Elle est décrite dans [openapi.yaml](https://cepalle.github.io/shinken-go/downloads/raw/openapi.yaml), vérifié à chaque modification.

```bash
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "shinken-admin"}' | jq -r .token)
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8090/api/v1/problems
```

| Adresse | Donne |
| --- | --- |
| `/api/v1/overview`, `/api/v1/problems` | Totaux, et problèmes ouverts par cause |
| `/api/v1/hosts`, `/api/v1/services` | États |
| `/api/v1/perfdata`, `/api/v1/history` | Mesures, et événements passés |
| `/api/v1/reports/availability` | Disponibilité sur une période. Aussi `/summary` et `/histogram` |
| `/api/v1/commands/...` | Acquitter, planifier une maintenance, forcer un contrôle |
| `/api/v1/config/...` | [La configuration](./configuration.md#modifier-un-système-en-marche) |
| `/api/v1/topology` | Les démons et leur santé |
| `/healthz`, `/readyz`, `/metrics` | Santé et métriques |

## Variables

Sauf `SHINKEN_SMTP_*`, `SHINKEN_AUTO_MEMLIMIT` et `SHINKEN_MEMLIMIT_RATIO`, chaque variable a une option de ligne de commande.

### Base

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_CONFIG_DIR` | Dossier de configuration | `./configs/demo` |
| `SHINKEN_DATABASE_URL` | Adresse de la [base de données](./storage.md#choisir-la-base). Vide : tout reste en mémoire | |
| `SHINKEN_DB_ENCRYPTION_KEY` | Clé AES-256-GCM optionnelle sur 32 octets (hex ou base64) chiffrant les champs sensibles en base au repos | |
| `SHINKEN_DB_PREVIOUS_ENCRYPTION_KEYS` | Anciennes clés de chiffrement (séparées par des virgules) conservées pour le déchiffrement lors d'une rotation | |
| `SHINKEN_DB_ENCRYPT_OUTPUTS` | Optionnel (`true`/`false`, par défaut `false`) : chiffre aussi les messages de sortie des contrôles en base (désactive la recherche texte dans les sorties) | `false` |
| `SHINKEN_STATE_DIR` | Alertes envoyées pendant une panne de la base, pour `all-in-one` | `.shinken` dans le dossier de configuration |
| `SHINKEN_PACKS_DIR` | Dossier de vos propres packs | |
| `SHINKEN_API_ADDR` | Adresse de l'API | `:8090` |
| `SHINKEN_ADMIN_USER`, `SHINKEN_ADMIN_PASSWORD` | Premier compte | `admin`, `shinken-admin` |
| `SHINKEN_JWT_SECRET` | Signe les sessions, 32 caractères au moins | |
| `SHINKEN_JWT_PREVIOUS_SECRET` | Ancien secret, encore accepté pendant un changement | |
| `SHINKEN_RPC_TOKEN` | Secret partagé par les démons | |
| `SHINKEN_DEV_MODE` | Assouplit les contrôles de sécurité. Jamais en production | `false` |
| `SHINKEN_LOG_LEVEL` | `debug`, `info`, `warn` ou `error` | `info` |
| `SHINKEN_LOG_FORMAT` | `text` ou `json` | `text` |
| `SHINKEN_OBJECTS_CACHE` | Fichier écrit par `shinken objects-cache` | |

### Base de données et stockage

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_AUTO_MIGRATE` | Mettre à jour les tables au démarrage | `true` |
| `SHINKEN_FROM_DATABASE_URL`, `SHINKEN_TO_DATABASE_URL` | Bases source et destination pour `shinken db-copy` | |
| `SHINKEN_DB_MAX_CONNS`, `SHINKEN_DB_MIN_CONNS` | Connexions de chaque démon | Selon le rôle |
| `SHINKEN_DB_PGBOUNCER_TX_POOL` | Pour PgBouncer en mode transaction | `false` |
| `SHINKEN_OUTPUT_MUTUALIZATION` | Compresser les longs messages ensemble | `true` |
| `SHINKEN_RETENTION_PERFDATA_DAYS` | Mesures détaillées, en jours | `7` |
| `SHINKEN_RETENTION_ROLLUP_DAYS` | Mesures horaires | `90` |
| `SHINKEN_RETENTION_HISTORY_DAYS` | Changements d'état | `90` |
| `SHINKEN_RETENTION_NOTIFICATION_DAYS` | Alertes envoyées | Comme `SHINKEN_RETENTION_HISTORY_DAYS` |
| `SHINKEN_RETENTION_COMMENTS_DAYS` | Commentaires expirés | `90` |
| `SHINKEN_RETENTION_AUDIT_DAYS` | Journal d'audit | `365` |
| `SHINKEN_RETENTION_OUTPUT_DICT_DAYS` | Dictionnaires de compression inutilisés | `30` |
| `SHINKEN_RETENTION_INTERVAL` | Temps entre deux nettoyages | `1h` |

### Rôles

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_NAME` | Nom du démon, comme dans la configuration | `arbiter-1`, `scheduler-1`... |
| `SHINKEN_LISTEN` | Adresse sur laquelle il écoute | [Port du rôle](./high-availability.md#monter-un-cluster) |
| `SHINKEN_ADVERTISE_ADDR`, `SHINKEN_PORT` | Adresse et port donnés aux autres | |
| `SHINKEN_REALM` | Son royaume | `All` |
| `SHINKEN_ARBITER_URLS` | Adresses des Arbiters, pour le Broker | |
| `SHINKEN_ARBITER_URL` | La même chose avec un seul Arbiter | |
| `SHINKEN_BROKER_REALM_FILTER` | Le Broker n'enregistre que son propre royaume | `false` |
| `SHINKEN_MAX_PLUGINS` | [Plugins externes exécutés en même temps](./scaling.md#les-contrôles-exécutés-en-même-temps). Son ancien nom, `SHINKEN_POLLER_WORKERS`, fonctionne encore | Selon les processeurs et la mémoire |
| `SHINKEN_MAX_ALERTS` | Alertes envoyées en même temps. Son ancien nom, `SHINKEN_REACTIONNER_WORKERS`, fonctionne encore | `16` |
| `SHINKEN_TAGS` | `poller_tag` ou `reactionner_tag` servi par le démon | |
| `SHINKEN_POLLER_TAGS`, `SHINKEN_REACTIONNER_TAGS` | La même chose, pour `all-in-one` | |
| `SHINKEN_RPC_BASE_PORT` | Premier port interne de `all-in-one` | `17770` |
| `SHINKEN_BROKER_MODULES`, `SHINKEN_BROKER_MODULE_CONFIGS` | [Fichiers pour d'autres outils](./integrations.md#fichiers-pour-dautres-outils) | |
| `SHINKEN_BROKER_JSON_FILE_PATH` | Fichier du module `json-file` | |

### Bascule

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_SPARE` | Cet Arbiter est la réserve | `false` |
| `SHINKEN_HEARTBEAT_INTERVAL` | Temps entre deux battements | `3s` |
| `SHINKEN_MAX_MISSED` | Battements manqués avant une bascule | `3` |
| `SHINKEN_LEASE_TTL`, `SHINKEN_INGEST_LEASE_TTL`, `SHINKEN_HEARTBEAT_LEASE_TTL` | Durée des baux | Selon le rôle |
| `SHINKEN_FAILOVER_DRAIN_DELAY`, `SHINKEN_DRAIN_TIMEOUT` | Temps laissé pour finir le travail en cours | Selon le rôle |
| `SHINKEN_READ_ONLY_CONFIG` | Refuser les modifications depuis la Console web | `false` |
| `SHINKEN_SATELLITES_FILE` | Fichier séparé qui décrit les démons | |
| `SHINKEN_EXCLUDE_CANONICAL_FILES` | Fichiers que les Arbiters ne partagent pas | |

### Accès et réseau

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_TRUSTED_PROXIES` | Adresses de vos proxys inverses | |
| `SHINKEN_CORS_ORIGINS` | Autres sites autorisés à appeler l'API | |
| `SHINKEN_ALLOW_INSECURE_COOKIES` | Sessions en HTTP non chiffré | `false` |
| `SHINKEN_HTPASSWD_FILE`, `SHINKEN_HTPASSWD_DEFAULT_ROLE` | Comptes d'un fichier Apache, et leur rôle | `viewer` |
| `SHINKEN_METRICS_TOKEN`, `SHINKEN_PROTECT_METRICS` | Protéger `/metrics` | |
| `SHINKEN_DISCOVERY_ALLOWED_CIDRS` | Réseaux privés ouverts à la découverte | |
| `SHINKEN_NOTIFIER_ALLOWED_CIDRS` | Réseaux privés ouverts aux alertes | |
| `SHINKEN_ALLOW_PRIVATE_NOTIFIERS` | Ouvrir tous les réseaux privés aux alertes | `false` |
| `SHINKEN_ALLOW_LOOPBACK_PROBES` | Laisser les contrôles sonder la machine du Poller | `false` |
| `SHINKEN_RPC_ROLE_TOKENS` | Un secret par rôle | |
| `SHINKEN_RPC_ALLOW_LOOPBACK` | Accepter les démons de la même machine sans secret, quand aucun n'est défini | `true` |
| `SHINKEN_ALLOW_INSECURE_RPC` | Accepter d'autres machines sans secret | `false` |
| `SHINKEN_MAX_SSE_PER_USER`, `SHINKEN_MAX_SSE_GLOBAL` | Pages de la Console web ouvertes | |
| `SHINKEN_MAX_CONCURRENT_SCANS` | Découvertes en même temps | |

### Certificats

| Variable | Usage |
| --- | --- |
| `SHINKEN_API_TLS_CERT`, `SHINKEN_API_TLS_KEY` | HTTPS pour l'API |
| `SHINKEN_RPC_TLS_CERT`, `SHINKEN_RPC_TLS_KEY`, `SHINKEN_RPC_TLS_CA` | TLS mutuel entre les démons |
| `SHINKEN_LIVESTATUS_TLS_CERT`, `SHINKEN_LIVESTATUS_TLS_KEY`, `SHINKEN_LIVESTATUS_TLS_CA` | Livestatus. Avec la dernière, les clients ont besoin d'un certificat |
| `SHINKEN_NSCA_TLS_CERT`, `SHINKEN_NSCA_TLS_KEY`, `SHINKEN_NSCA_TLS_CA` | NSCA, de la même façon |

### Variables de la connexion unique

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_OIDC_ISSUER_URL` | Adresse du fournisseur | |
| `SHINKEN_OIDC_CLIENT_ID`, `SHINKEN_OIDC_CLIENT_SECRET` | Compte de Shinken-Go chez le fournisseur | |
| `SHINKEN_OIDC_REDIRECT_URL` | Adresse de retour | |
| `SHINKEN_OIDC_ADMIN_GROUPS`, `SHINKEN_OIDC_OPERATOR_GROUPS` | Groupes qui reçoivent ces rôles | |
| `SHINKEN_OIDC_DEFAULT_ROLE` | Rôle des autres | |
| `SHINKEN_OIDC_DISPLAY_NAME` | Texte du bouton | |
| `SHINKEN_OIDC_SCOPES` | Portées demandées | `openid profile email groups` |
| `SHINKEN_OIDC_ALLOWED_CIDRS` | Réseaux privés où peut se trouver le fournisseur | |
| `SHINKEN_OIDC_ALLOW_FORM_POST` | Accepter un retour par formulaire | `false` |
| `SHINKEN_OIDC_ALLOW_HS256` | Accepter les jetons signés avec le secret client | `false` |
| `SHINKEN_OIDC_ALLOW_INSECURE_HTTP` | Accepter un fournisseur sans HTTPS | `false` |

### Protocoles et plugins

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_LIVESTATUS_ADDR`, `SHINKEN_LIVESTATUS_SOCKET` | Où Livestatus écoute | `127.0.0.1:6557` |
| `SHINKEN_LIVESTATUS_ALLOWED_CIDRS` | Réseaux autorisés à l'utiliser | |
| `SHINKEN_LIVESTATUS_ROLE` | Droits des clients : `viewer`, `operator` ou `admin` | `viewer` |
| `SHINKEN_ALLOW_INSECURE_LIVESTATUS` | Écouter sur le réseau sans aucune restriction | `false` |
| `SHINKEN_NSCA_ADDR` | Où NSCA écoute | `127.0.0.1:5667` |
| `SHINKEN_NSCA_PASSWORD`, `SHINKEN_NSCA_ENCRYPTION` | [Mot de passe et méthode](./integrations.md#nsca) | |
| `SHINKEN_NSCA_ALLOWED_CIDRS` | Réseaux autorisés à l'utiliser | |
| `SHINKEN_ALLOW_INSECURE_NSCA` | Écouter sur le réseau sans TLS | `false` |
| `SHINKEN_NSCA_LEGACY_STATIC_XOR_IV` | Pour de très vieux émetteurs | `false` |
| `SHINKEN_SNMP_TRAP_ADDR` | Où les [traps SNMP](./integrations.md#traps-snmp) sont reçus, en UDP | |
| `SHINKEN_SNMP_TRAP_COMMUNITY`, `SHINKEN_SNMP_TRAP_USERS_FILE` | Communautés acceptées, et utilisateurs SNMPv3 | |
| `SHINKEN_SNMP_TRAP_ALLOWED_CIDRS` | Réseaux autorisés à envoyer des traps | |
| `SHINKEN_COMMAND_FILE` | Chemin de `nagios.cmd` | |
| `SHINKEN_CHECK_RESULT_PATH` | Dossier de résultats de Nagios 4 | |
| `SHINKEN_QUERY_SOCKET` | Query Handler de Nagios 4 | |
| `SHINKEN_NAGIOS_FILES` | [Lire et écrire les fichiers que nomme `nagios.cfg`](./compatibility.md#fichiers-de-nagioscfg) | `false` |
| `SHINKEN_CGI_CONFIG_FILE` | `cgi.cfg` pour les [pages de Nagios](./integrations.md#pages-de-nagios) | Celui de `--config-dir` |
| `SHINKEN_ALLOW_EXTERNAL_PLUGINS`, `SHINKEN_PLUGIN_DIR` | [Vos propres plugins](./checks.md#vos-propres-plugins) | `false` |
| `SHINKEN_CREDENTIALS_DIR` | Dossier des fichiers de clé cloud | |

### Messagerie

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_SMTP_HOST`, `SHINKEN_SMTP_PORT` | Serveur de messagerie | |
| `SHINKEN_SMTP_FROM` | Expéditeur | |
| `SHINKEN_SMTP_USER`, `SHINKEN_SMTP_PASSWORD` | Compte | |
| `SHINKEN_SMTP_TLS_MODE` | `opportunistic`, `require` ou `implicit` | `opportunistic` |

### Mémoire sans base de données

Ces limites ne s'appliquent que si `SHINKEN_DATABASE_URL` est vide. `-1` retire une limite.

| Variable | Par défaut |
| --- | --- |
| `SHINKEN_MEMORY_MAX_PERFDATA_POINTS` | `500000` |
| `SHINKEN_MEMORY_MAX_HOURLY_BUCKETS` | `250000` |
| `SHINKEN_MEMORY_MAX_HISTORY_ROWS`, `SHINKEN_MEMORY_MAX_NOTIFICATION_ROWS`, `SHINKEN_MEMORY_MAX_AUDIT_ROWS` | `50000` |
| `SHINKEN_MEMORY_MAX_OUTBOX_ROWS` | `20000` |
| `SHINKEN_MEMORY_MAX_SNAPSHOTS` | `32` |
| `SHINKEN_MEMORY_MAX_CONFIG_REVISIONS` | `200` |
| `SHINKEN_MEMORY_MAX_DISCOVERY_RUNS` | `50` |
| `SHINKEN_MEMORY_AUTO_SCALE` | `true` : ces limites valent pour 1 Gio, et suivent la mémoire disponible |

### Mémoire et diagnostic

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `SHINKEN_LATE_EVENTS_MEMORY` | Mémoire d'un Scheduler pour les résultats [que la base n'a pas reçus](./scaling.md#quand-la-base-sarrête), en Mio | Un quart de ce qu'il peut utiliser |
| `SHINKEN_AUTO_MEMLIMIT` | Régler la limite de mémoire de Go d'après celle du conteneur, ou d'après `SHINKEN_MEMLIMIT_RATIO` | `true` |
| `SHINKEN_MEMLIMIT_RATIO` | Part de la mémoire du conteneur, ou de la machine, qu'un démon [peut utiliser](./scaling.md#les-limites-qui-suivent-la-machine) | `0.85` dans un conteneur, `0.25` sur une machine |
| `SHINKEN_PPROF_ADDR` | Adresse du profileur Go | |
| `SHINKEN_ALLOW_INSECURE_PPROF` | Laisser d'autres machines l'utiliser | `false` |
