# Référence

Commandes, API et variables d'environnement. `nezuban <command> --help` donne toujours les options de la version que vous avez.

## Commandes

| Commande | Usage |
| --- | --- |
| `nezuban all-in-one` | Tout lancer dans un seul processus |
| `nezuban arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker` | Lancer un seul rôle |
| `nezuban check-config` | Valider une configuration. `-s` ajoute un résumé de la charge. `nezuban -v` fait la même chose |
| `nezuban migrate-config` | [Convertir](./migration.md) des fichiers Nagios ou Shinken |
| `nezuban import-legacy-data` | [Importer](./migration.md#3-importer-le-passé) états, historique et mesures |
| `nezuban packs` | Lister, décrire, installer ou retirer des [packs de surveillance](./extend.md#packs-de-surveillance) |
| `nezuban discover` | [Analyser un réseau](./extend.md#découverte) |
| `nezuban migrate` | Créer ou mettre à jour les tables de la base |
| `nezuban db-copy` | [Copier les données](./storage.md#sauvegarder) d'une base prise en charge vers une autre |
| `nezuban db-encrypt` | [Chiffrer la base](./security.md#chiffrer-la-base), ou changer de clé |
| `nezuban objects-cache` | Écrire un fichier `objects.cache` |
| `nezuban nagios`, `nezuban nagiostats` | [Prendre la place](./compatibility.md#programmes-de-nagios) des programmes de Nagios |
| `nezuban status-dat` | Expliquer comment écrire un fichier `status.dat` |
| `nezuban version` | Afficher la version |

Sous Linux et macOS, `SIGHUP` fait relire la configuration à `arbiter` et à `all-in-one`. Sous Windows, le binaire fonctionne aussi nativement en tant que service Windows lorsqu'il est lancé par le gestionnaire de services (`sc.exe`).

## API

L'API écoute sur le port 8090. Elle est décrite dans [openapi.yaml](https://cepalle.github.io/nezuban/downloads/raw/openapi.yaml), vérifié à chaque modification.

```bash
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "nezuban-admin"}' | jq -r .token)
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

Les variables qui commencent par `SHINKEN_`, ancien nom du projet, [marchent encore](./migration.md#venir-de-shinken-go).

Sauf `NEZUBAN_SMTP_*`, `NEZUBAN_AUTO_MEMLIMIT` et `NEZUBAN_MEMLIMIT_RATIO`, chaque variable a une option de ligne de commande.

### Base

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_CONFIG_DIR` | Dossier de configuration | `./configs/demo` |
| `NEZUBAN_DATABASE_URL` | Adresse de la [base de données](./storage.md#choisir-la-base). Vide : tout reste en mémoire | |
| `NEZUBAN_DB_ENCRYPTION_KEY` | Clé AES-256-GCM optionnelle sur 32 octets (hex ou base64) chiffrant les champs sensibles en base au repos | |
| `NEZUBAN_DB_PREVIOUS_ENCRYPTION_KEYS` | Anciennes clés de chiffrement (séparées par des virgules) conservées pour le déchiffrement lors d'une rotation | |
| `NEZUBAN_DB_ENCRYPT_OUTPUTS` | Optionnel (`true`/`false`, par défaut `false`) : chiffre aussi les messages de sortie des contrôles en base (désactive la recherche texte dans les sorties) | `false` |
| `NEZUBAN_STATE_DIR` | Alertes envoyées pendant une panne de la base, pour `all-in-one` | `.nezuban` dans le dossier de configuration |
| `NEZUBAN_PACKS_DIR` | Dossier de vos propres packs | |
| `NEZUBAN_API_ADDR` | Adresse de l'API | `:8090` |
| `NEZUBAN_ADMIN_USER`, `NEZUBAN_ADMIN_PASSWORD` | Premier compte | `admin`, `nezuban-admin` |
| `NEZUBAN_JWT_SECRET` | Signe les sessions, 32 caractères au moins | |
| `NEZUBAN_JWT_PREVIOUS_SECRET` | Ancien secret, encore accepté pendant un changement | |
| `NEZUBAN_RPC_TOKEN` | Secret partagé par les démons | |
| `NEZUBAN_DEV_MODE` | Assouplit les contrôles de sécurité. Jamais en production | `false` |
| `NEZUBAN_LOG_LEVEL` | `debug`, `info`, `warn` ou `error` | `info` |
| `NEZUBAN_LOG_FORMAT` | `text` ou `json` | `text` |
| `NEZUBAN_OBJECTS_CACHE` | Fichier écrit par `nezuban objects-cache` | |

### Base de données et stockage

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_AUTO_MIGRATE` | Mettre à jour les tables au démarrage | `true` |
| `NEZUBAN_FROM_DATABASE_URL`, `NEZUBAN_TO_DATABASE_URL` | Bases source et destination pour `nezuban db-copy` | |
| `NEZUBAN_DB_MAX_CONNS`, `NEZUBAN_DB_MIN_CONNS` | Connexions de chaque démon | Selon le rôle |
| `NEZUBAN_DB_PGBOUNCER_TX_POOL` | Pour PgBouncer en mode transaction | `false` |
| `NEZUBAN_OUTPUT_MUTUALIZATION` | Compresser les longs messages ensemble | `true` |
| `NEZUBAN_RETENTION_PERFDATA_DAYS` | Mesures détaillées, en jours | `7` |
| `NEZUBAN_RETENTION_ROLLUP_DAYS` | Mesures horaires | `90` |
| `NEZUBAN_RETENTION_HISTORY_DAYS` | Changements d'état | `90` |
| `NEZUBAN_RETENTION_NOTIFICATION_DAYS` | Alertes envoyées | Comme `NEZUBAN_RETENTION_HISTORY_DAYS` |
| `NEZUBAN_RETENTION_COMMENTS_DAYS` | Commentaires expirés | `90` |
| `NEZUBAN_RETENTION_AUDIT_DAYS` | Journal d'audit | `365` |
| `NEZUBAN_RETENTION_OUTPUT_DICT_DAYS` | Dictionnaires de compression inutilisés | `30` |
| `NEZUBAN_RETENTION_INTERVAL` | Temps entre deux nettoyages | `1h` |

### Rôles

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_NAME` | Nom du démon, comme dans la configuration | `arbiter-1`, `scheduler-1`... |
| `NEZUBAN_LISTEN` | Adresse sur laquelle il écoute | [Port du rôle](./high-availability.md#monter-un-cluster) |
| `NEZUBAN_ADVERTISE_ADDR`, `NEZUBAN_PORT` | Adresse et port donnés aux autres | |
| `NEZUBAN_REALM` | Son royaume | `All` |
| `NEZUBAN_ARBITER_URLS` | Adresses des Arbiters, pour le Broker | |
| `NEZUBAN_ARBITER_URL` | La même chose avec un seul Arbiter | |
| `NEZUBAN_BROKER_REALM_FILTER` | Le Broker n'enregistre que son propre royaume | `false` |
| `NEZUBAN_MAX_PLUGINS` | [Plugins externes exécutés en même temps](./scaling.md#les-contrôles-exécutés-en-même-temps). Son ancien nom, `NEZUBAN_POLLER_WORKERS`, fonctionne encore | Selon les processeurs et la mémoire |
| `NEZUBAN_MAX_ALERTS` | Alertes envoyées en même temps. Son ancien nom, `NEZUBAN_REACTIONNER_WORKERS`, fonctionne encore | `16` |
| `NEZUBAN_TAGS` | `poller_tag` ou `reactionner_tag` servi par le démon | |
| `NEZUBAN_POLLER_TAGS`, `NEZUBAN_REACTIONNER_TAGS` | La même chose, pour `all-in-one` | |
| `NEZUBAN_RPC_BASE_PORT` | Premier port interne de `all-in-one` | `17770` |
| `NEZUBAN_BROKER_MODULES`, `NEZUBAN_BROKER_MODULE_CONFIGS` | [Fichiers pour d'autres outils](./integrations.md#fichiers-pour-dautres-outils) | |
| `NEZUBAN_BROKER_JSON_FILE_PATH` | Fichier du module `json-file` | |

### Bascule

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_SPARE` | Cet Arbiter est la réserve | `false` |
| `NEZUBAN_HEARTBEAT_INTERVAL` | Temps entre deux battements | `3s` |
| `NEZUBAN_MAX_MISSED` | Battements manqués avant une bascule | `3` |
| `NEZUBAN_LEASE_TTL`, `NEZUBAN_INGEST_LEASE_TTL`, `NEZUBAN_HEARTBEAT_LEASE_TTL` | Durée des baux | Selon le rôle |
| `NEZUBAN_FAILOVER_DRAIN_DELAY`, `NEZUBAN_DRAIN_TIMEOUT` | Temps laissé pour finir le travail en cours | Selon le rôle |
| `NEZUBAN_READ_ONLY_CONFIG` | Refuser les modifications depuis la Console web | `false` |
| `NEZUBAN_SATELLITES_FILE` | Fichier séparé qui décrit les démons | |
| `NEZUBAN_EXCLUDE_CANONICAL_FILES` | Fichiers que les Arbiters ne partagent pas | |

### Accès et réseau

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_TRUSTED_PROXIES` | Adresses de vos proxys inverses | |
| `NEZUBAN_CORS_ORIGINS` | Autres sites autorisés à appeler l'API | |
| `NEZUBAN_ALLOW_INSECURE_COOKIES` | Sessions en HTTP non chiffré | `false` |
| `NEZUBAN_HTPASSWD_FILE`, `NEZUBAN_HTPASSWD_DEFAULT_ROLE` | Comptes d'un fichier Apache, et leur rôle | `viewer` |
| `NEZUBAN_METRICS_TOKEN`, `NEZUBAN_PROTECT_METRICS` | Protéger `/metrics` | |
| `NEZUBAN_DISCOVERY_ALLOWED_CIDRS` | Réseaux privés ouverts à la découverte | |
| `NEZUBAN_NOTIFIER_ALLOWED_CIDRS` | Réseaux privés ouverts aux alertes | |
| `NEZUBAN_ALLOW_PRIVATE_NOTIFIERS` | Ouvrir tous les réseaux privés aux alertes | `false` |
| `NEZUBAN_ALLOW_LOOPBACK_PROBES` | Laisser les contrôles sonder la machine du Poller | `false` |
| `NEZUBAN_RPC_ROLE_TOKENS` | Un secret par rôle | |
| `NEZUBAN_RPC_ALLOW_LOOPBACK` | Accepter les démons de la même machine sans secret, quand aucun n'est défini | `true` |
| `NEZUBAN_ALLOW_INSECURE_RPC` | Accepter d'autres machines sans secret | `false` |
| `NEZUBAN_MAX_SSE_PER_USER`, `NEZUBAN_MAX_SSE_GLOBAL` | Pages de la Console web ouvertes | |
| `NEZUBAN_MAX_CONCURRENT_SCANS` | Découvertes en même temps | |

### Certificats

| Variable | Usage |
| --- | --- |
| `NEZUBAN_API_TLS_CERT`, `NEZUBAN_API_TLS_KEY` | HTTPS pour l'API |
| `NEZUBAN_RPC_TLS_CERT`, `NEZUBAN_RPC_TLS_KEY`, `NEZUBAN_RPC_TLS_CA` | TLS mutuel entre les démons |
| `NEZUBAN_LIVESTATUS_TLS_CERT`, `NEZUBAN_LIVESTATUS_TLS_KEY`, `NEZUBAN_LIVESTATUS_TLS_CA` | Livestatus. Avec la dernière, les clients ont besoin d'un certificat |
| `NEZUBAN_NSCA_TLS_CERT`, `NEZUBAN_NSCA_TLS_KEY`, `NEZUBAN_NSCA_TLS_CA` | NSCA, de la même façon |

### Variables de la connexion unique

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_OIDC_ISSUER_URL` | Adresse du fournisseur | |
| `NEZUBAN_OIDC_CLIENT_ID`, `NEZUBAN_OIDC_CLIENT_SECRET` | Compte de Nezuban chez le fournisseur | |
| `NEZUBAN_OIDC_REDIRECT_URL` | Adresse de retour | |
| `NEZUBAN_OIDC_ADMIN_GROUPS`, `NEZUBAN_OIDC_OPERATOR_GROUPS` | Groupes qui reçoivent ces rôles | |
| `NEZUBAN_OIDC_DEFAULT_ROLE` | Rôle des autres | |
| `NEZUBAN_OIDC_DISPLAY_NAME` | Texte du bouton | |
| `NEZUBAN_OIDC_SCOPES` | Portées demandées | `openid profile email groups` |
| `NEZUBAN_OIDC_ALLOWED_CIDRS` | Réseaux privés où peut se trouver le fournisseur | |
| `NEZUBAN_OIDC_ALLOW_FORM_POST` | Accepter un retour par formulaire | `false` |
| `NEZUBAN_OIDC_ALLOW_HS256` | Accepter les jetons signés avec le secret client | `false` |
| `NEZUBAN_OIDC_ALLOW_INSECURE_HTTP` | Accepter un fournisseur sans HTTPS | `false` |

### Protocoles et plugins

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_LIVESTATUS_ADDR`, `NEZUBAN_LIVESTATUS_SOCKET` | Où Livestatus écoute | `127.0.0.1:6557` |
| `NEZUBAN_LIVESTATUS_ALLOWED_CIDRS` | Réseaux autorisés à l'utiliser | |
| `NEZUBAN_LIVESTATUS_ROLE` | Droits des clients : `viewer`, `operator` ou `admin` | `viewer` |
| `NEZUBAN_ALLOW_INSECURE_LIVESTATUS` | Écouter sur le réseau sans aucune restriction | `false` |
| `NEZUBAN_NSCA_ADDR` | Où NSCA écoute | `127.0.0.1:5667` |
| `NEZUBAN_NSCA_PASSWORD`, `NEZUBAN_NSCA_ENCRYPTION` | [Mot de passe et méthode](./integrations.md#nsca) | |
| `NEZUBAN_NSCA_ALLOWED_CIDRS` | Réseaux autorisés à l'utiliser | |
| `NEZUBAN_ALLOW_INSECURE_NSCA` | Écouter sur le réseau sans TLS | `false` |
| `NEZUBAN_NSCA_LEGACY_STATIC_XOR_IV` | Pour de très vieux émetteurs | `false` |
| `NEZUBAN_SNMP_TRAP_ADDR` | Où les [traps SNMP](./integrations.md#traps-snmp) sont reçus, en UDP | |
| `NEZUBAN_SNMP_TRAP_COMMUNITY`, `NEZUBAN_SNMP_TRAP_USERS_FILE` | Communautés acceptées, et utilisateurs SNMPv3 | |
| `NEZUBAN_SNMP_TRAP_ALLOWED_CIDRS` | Réseaux autorisés à envoyer des traps | |
| `NEZUBAN_COMMAND_FILE` | Chemin de `nagios.cmd` | |
| `NEZUBAN_CHECK_RESULT_PATH` | Dossier de résultats de Nagios 4 | |
| `NEZUBAN_QUERY_SOCKET` | Query Handler de Nagios 4 | |
| `NEZUBAN_NAGIOS_FILES` | [Lire et écrire les fichiers que nomme `nagios.cfg`](./compatibility.md#fichiers-de-nagioscfg) | `false` |
| `NEZUBAN_CGI_CONFIG_FILE` | `cgi.cfg` pour les [pages de Nagios](./integrations.md#pages-de-nagios) | Celui de `--config-dir` |
| `NEZUBAN_ALLOW_EXTERNAL_PLUGINS`, `NEZUBAN_PLUGIN_DIR` | [Vos propres plugins](./checks.md#vos-propres-plugins) | `false` |
| `NEZUBAN_CREDENTIALS_DIR` | Dossier des fichiers de clé cloud | |

### Messagerie

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_SMTP_HOST`, `NEZUBAN_SMTP_PORT` | Serveur de messagerie | |
| `NEZUBAN_SMTP_FROM` | Expéditeur | |
| `NEZUBAN_SMTP_USER`, `NEZUBAN_SMTP_PASSWORD` | Compte | |
| `NEZUBAN_SMTP_TLS_MODE` | `opportunistic`, `require` ou `implicit` | `opportunistic` |

### Mémoire sans base de données

Ces limites ne s'appliquent que si `NEZUBAN_DATABASE_URL` est vide. `-1` retire une limite.

| Variable | Par défaut |
| --- | --- |
| `NEZUBAN_MEMORY_MAX_PERFDATA_POINTS` | `500000` |
| `NEZUBAN_MEMORY_MAX_HOURLY_BUCKETS` | `250000` |
| `NEZUBAN_MEMORY_MAX_HISTORY_ROWS`, `NEZUBAN_MEMORY_MAX_NOTIFICATION_ROWS`, `NEZUBAN_MEMORY_MAX_AUDIT_ROWS` | `50000` |
| `NEZUBAN_MEMORY_MAX_OUTBOX_ROWS` | `20000` |
| `NEZUBAN_MEMORY_MAX_SNAPSHOTS` | `32` |
| `NEZUBAN_MEMORY_MAX_CONFIG_REVISIONS` | `200` |
| `NEZUBAN_MEMORY_MAX_DISCOVERY_RUNS` | `50` |
| `NEZUBAN_MEMORY_AUTO_SCALE` | `true` : ces limites valent pour 1 Gio, et suivent la mémoire disponible |

### Mémoire et diagnostic

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `NEZUBAN_LATE_EVENTS_MEMORY` | Mémoire d'un Scheduler pour les résultats [que la base n'a pas reçus](./scaling.md#quand-la-base-sarrête), en Mio | Un quart de ce qu'il peut utiliser |
| `NEZUBAN_AUTO_MEMLIMIT` | Régler la limite de mémoire de Go d'après celle du conteneur, ou d'après `NEZUBAN_MEMLIMIT_RATIO` | `true` |
| `NEZUBAN_MEMLIMIT_RATIO` | Part de la mémoire du conteneur, ou de la machine, qu'un démon [peut utiliser](./scaling.md#les-limites-qui-suivent-la-machine) | `0.85` dans un conteneur, `0.25` sur une machine |
| `NEZUBAN_PPROF_ADDR` | Adresse du profileur Go | |
| `NEZUBAN_ALLOW_INSECURE_PPROF` | Laisser d'autres machines l'utiliser | `false` |
