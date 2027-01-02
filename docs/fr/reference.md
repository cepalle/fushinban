# Référence

Commandes, API et variables d'environnement. `fushinban <command> --help` donne toujours les options de la version que vous avez.

## Commandes

| Commande | Usage |
| --- | --- |
| `fushinban all-in-one` | Tout lancer dans un seul processus |
| `fushinban arbiter`, `scheduler`, `poller`, `reactionner`, `receiver`, `broker` | Lancer un seul rôle |
| `fushinban check-config` | Valider une configuration. `-s` ajoute un résumé de la charge. `fushinban -v` fait la même chose |
| `fushinban migrate-config` | [Convertir](./migration.md) des fichiers Nagios ou Shinken |
| `fushinban import-legacy-data` | [Importer](./migration.md#3-importer-le-passé) états, historique et mesures |
| `fushinban packs` | Lister, décrire, installer ou retirer des [packs de surveillance](./extend.md#packs-de-surveillance) |
| `fushinban discover` | [Analyser un réseau](./extend.md#découverte) |
| `fushinban migrate` | Créer ou mettre à jour les tables de la base |
| `fushinban db-copy` | [Copier les données](./storage.md#sauvegarder) d'une base prise en charge vers une autre |
| `fushinban db-encrypt` | [Chiffrer la base](./security.md#chiffrer-la-base), ou changer de clé |
| `fushinban objects-cache` | Écrire un fichier `objects.cache` |
| `fushinban nagios`, `fushinban nagiostats` | [Prendre la place](./compatibility.md#programmes-de-nagios) des programmes de Nagios |
| `fushinban status-dat` | Expliquer comment écrire un fichier `status.dat` |
| `fushinban version` | Afficher la version |

Sous Linux et macOS, `SIGHUP` fait relire la configuration à `arbiter` et à `all-in-one`. Sous Windows, le binaire fonctionne aussi nativement en tant que service Windows lorsqu'il est lancé par le gestionnaire de services (`sc.exe`).

## API

L'API écoute sur le port 8090. Elle est décrite dans [openapi.yaml](https://cepalle.github.io/fushinban/downloads/raw/openapi.yaml), vérifié à chaque modification.

```bash
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "fushinban-admin"}' | jq -r .token)
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8090/api/v1/problems
```

| Adresse | Donne |
| --- | --- |
| `/api/v1/overview`, `/api/v1/problems` | Totaux, et problèmes ouverts par cause. Filtrer les problèmes avec `q`, `realm`, `hostgroup`, `servicegroup`, `host`, `check`, `state` et `unhandled` |
| `/api/v1/problems/groups` | Les mêmes problèmes, groupés par symptôme, contrôle, hôte, groupe ou realm |
| `/api/v1/explore` | Un niveau de l'installation dans une sélection : realms, groupes, contrôles, hôtes ou services |
| `/api/v1/diagnosis` | Ce qui aide à réparer un hôte ou un service : causes, indices, événements autour du début |
| `/api/v1/hosts`, `/api/v1/services` | États |
| `/api/v1/perfdata`, `/api/v1/history` | Mesures, et événements passés |
| `/api/v1/reports/availability` | Disponibilité sur une période. Aussi `/summary` et `/histogram` |
| `/api/v1/commands/...` | Acquitter, planifier une maintenance, forcer un contrôle. `/problems` le fait pour tous les problèmes qu'une recherche trouve |
| `/api/v1/config/...` | [La configuration](./configuration.md#modifier-un-système-en-marche) |
| `/api/v1/topology` | Les démons et leur santé |
| `/healthz`, `/readyz`, `/metrics` | Santé et métriques |

## Variables

Les variables qui commencent par `SHINKEN_`, ancien nom du projet, [ne sont plus lues](./migration.md#venir-de-shinken-go).

Sauf `FUSHINBAN_SMTP_*`, `FUSHINBAN_AUTO_MEMLIMIT` et `FUSHINBAN_MEMLIMIT_RATIO`, chaque variable a une option de ligne de commande.

### Base

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_CONFIG_DIR` | Dossier de configuration | `./configs/demo` |
| `FUSHINBAN_DATABASE_URL` | Adresse de la [base de données](./storage.md#choisir-la-base). Vide : tout reste en mémoire | |
| `FUSHINBAN_DB_ENCRYPTION_KEY` | Clé AES-256-GCM optionnelle sur 32 octets (hex ou base64) chiffrant les champs sensibles en base au repos | |
| `FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS` | Anciennes clés de chiffrement (séparées par des virgules) conservées pour le déchiffrement lors d'une rotation | |
| `FUSHINBAN_DB_ENCRYPT_OUTPUTS` | Optionnel (`true`/`false`, par défaut `false`) : chiffre aussi les messages de sortie des contrôles en base (désactive la recherche texte dans les sorties) | `false` |
| `FUSHINBAN_STATE_DIR` | Alertes envoyées pendant une panne de la base, pour `all-in-one` | `.fushinban` dans le dossier de configuration |
| `FUSHINBAN_PACKS_DIR` | Dossier de vos propres packs | |
| `FUSHINBAN_API_ADDR` | Adresse de l'API | `:8090` |
| `FUSHINBAN_ADMIN_USER`, `FUSHINBAN_ADMIN_PASSWORD` | Premier compte | `admin`, `fushinban-admin` |
| `FUSHINBAN_JWT_SECRET` | Signe les sessions, 32 caractères au moins | |
| `FUSHINBAN_JWT_PREVIOUS_SECRET` | Ancien secret, encore accepté pendant un changement | |
| `FUSHINBAN_RPC_TOKEN` | Secret partagé par les démons | |
| `FUSHINBAN_DEV_MODE` | Assouplit les contrôles de sécurité. Jamais en production | `false` |
| `FUSHINBAN_LOG_LEVEL` | `debug`, `info`, `warn` ou `error` | `info` |
| `FUSHINBAN_LOG_FORMAT` | `text` ou `json` | `text` |
| `FUSHINBAN_OBJECTS_CACHE` | Fichier écrit par `fushinban objects-cache` | |

### Base de données et stockage

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_AUTO_MIGRATE` | Mettre à jour les tables au démarrage | `true` |
| `FUSHINBAN_FROM_DATABASE_URL`, `FUSHINBAN_TO_DATABASE_URL` | Bases source et destination pour `fushinban db-copy` | |
| `FUSHINBAN_DB_MAX_CONNS`, `FUSHINBAN_DB_MIN_CONNS` | Connexions de chaque démon | Selon le rôle |
| `FUSHINBAN_DB_PGBOUNCER_TX_POOL` | Pour PgBouncer en mode transaction | `false` |
| `FUSHINBAN_OUTPUT_MUTUALIZATION` | Compresser les longs messages ensemble | `true` |
| `FUSHINBAN_RETENTION_PERFDATA_DAYS` | Mesures détaillées, en jours | `7` |
| `FUSHINBAN_RETENTION_ROLLUP_DAYS` | Mesures horaires | `90` |
| `FUSHINBAN_RETENTION_HISTORY_DAYS` | Changements d'état | `90` |
| `FUSHINBAN_RETENTION_NOTIFICATION_DAYS` | Alertes envoyées | Comme `FUSHINBAN_RETENTION_HISTORY_DAYS` |
| `FUSHINBAN_RETENTION_COMMENTS_DAYS` | Commentaires expirés | `90` |
| `FUSHINBAN_RETENTION_AUDIT_DAYS` | Journal d'audit | `365` |
| `FUSHINBAN_RETENTION_OUTPUT_DICT_DAYS` | Dictionnaires de compression inutilisés | `30` |
| `FUSHINBAN_RETENTION_INTERVAL` | Temps entre deux nettoyages | `1h` |

### Rôles

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_NAME` | Nom du démon, comme dans la configuration | `arbiter-1`, `scheduler-1`... |
| `FUSHINBAN_LISTEN` | Adresse sur laquelle il écoute | [Port du rôle](./high-availability.md#monter-un-cluster) |
| `FUSHINBAN_ADVERTISE_ADDR`, `FUSHINBAN_PORT` | Adresse et port donnés aux autres | |
| `FUSHINBAN_REALM` | Son royaume | `All` |
| `FUSHINBAN_ARBITER_URLS` | Adresses des Arbiters, pour le Broker | |
| `FUSHINBAN_ARBITER_URL` | La même chose avec un seul Arbiter | |
| `FUSHINBAN_BROKER_REALM_FILTER` | Le Broker n'enregistre que son propre royaume | `false` |
| `FUSHINBAN_MAX_PLUGINS` | [Plugins externes exécutés en même temps](./scaling.md#les-contrôles-exécutés-en-même-temps). Son ancien nom, `FUSHINBAN_POLLER_WORKERS`, fonctionne encore | Selon les processeurs et la mémoire |
| `FUSHINBAN_MAX_ALERTS` | Alertes envoyées en même temps. Son ancien nom, `FUSHINBAN_REACTIONNER_WORKERS`, fonctionne encore | `16` |
| `FUSHINBAN_TAGS` | `poller_tag` ou `reactionner_tag` servi par le démon | |
| `FUSHINBAN_POLLER_TAGS`, `FUSHINBAN_REACTIONNER_TAGS` | La même chose, pour `all-in-one` | |
| `FUSHINBAN_RPC_BASE_PORT` | Premier port interne de `all-in-one` | `17770` |
| `FUSHINBAN_BROKER_MODULES`, `FUSHINBAN_BROKER_MODULE_CONFIGS` | [Fichiers pour d'autres outils](./integrations.md#fichiers-pour-dautres-outils) | |
| `FUSHINBAN_BROKER_JSON_FILE_PATH` | Fichier du module `json-file` | |

### Bascule

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_SPARE` | Cet Arbiter est la réserve | `false` |
| `FUSHINBAN_HEARTBEAT_INTERVAL` | Temps entre deux battements | `3s` |
| `FUSHINBAN_MAX_MISSED` | Battements manqués avant une bascule | `3` |
| `FUSHINBAN_LEASE_TTL`, `FUSHINBAN_INGEST_LEASE_TTL`, `FUSHINBAN_HEARTBEAT_LEASE_TTL` | Durée des baux | Selon le rôle |
| `FUSHINBAN_FAILOVER_DRAIN_DELAY`, `FUSHINBAN_DRAIN_TIMEOUT` | Temps laissé pour finir le travail en cours | Selon le rôle |
| `FUSHINBAN_READ_ONLY_CONFIG` | Refuser les modifications depuis la Console web | `false` |
| `FUSHINBAN_SATELLITES_FILE` | Fichier séparé qui décrit les démons | |
| `FUSHINBAN_EXCLUDE_CANONICAL_FILES` | Fichiers que les Arbiters ne partagent pas | |

### Accès et réseau

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_TRUSTED_PROXIES` | Adresses de vos proxys inverses | |
| `FUSHINBAN_CORS_ORIGINS` | Autres sites autorisés à appeler l'API | |
| `FUSHINBAN_ALLOW_INSECURE_COOKIES` | Sessions en HTTP non chiffré | `false` |
| `FUSHINBAN_HTPASSWD_FILE`, `FUSHINBAN_HTPASSWD_DEFAULT_ROLE` | Comptes d'un fichier Apache, et leur rôle | `viewer` |
| `FUSHINBAN_METRICS_TOKEN`, `FUSHINBAN_PROTECT_METRICS` | Protéger `/metrics` | |
| `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` | Réseaux privés ouverts à la découverte | |
| `FUSHINBAN_NOTIFIER_ALLOWED_CIDRS` | Réseaux privés ouverts aux alertes | |
| `FUSHINBAN_ALLOW_PRIVATE_NOTIFIERS` | Ouvrir tous les réseaux privés aux alertes | `false` |
| `FUSHINBAN_ALLOW_LOOPBACK_PROBES` | Laisser les contrôles sonder la machine du Poller | `false` |
| `FUSHINBAN_RPC_ROLE_TOKENS` | Un secret par rôle | |
| `FUSHINBAN_RPC_ALLOW_LOOPBACK` | Accepter les démons de la même machine sans secret, quand aucun n'est défini | `true` |
| `FUSHINBAN_ALLOW_INSECURE_RPC` | Accepter d'autres machines sans secret | `false` |
| `FUSHINBAN_MAX_SSE_PER_USER`, `FUSHINBAN_MAX_SSE_GLOBAL` | Pages de la Console web ouvertes | |
| `FUSHINBAN_MAX_CONCURRENT_SCANS` | Découvertes en même temps | |

### Certificats

| Variable | Usage |
| --- | --- |
| `FUSHINBAN_API_TLS_CERT`, `FUSHINBAN_API_TLS_KEY` | HTTPS pour l'API |
| `FUSHINBAN_RPC_TLS_CERT`, `FUSHINBAN_RPC_TLS_KEY`, `FUSHINBAN_RPC_TLS_CA` | TLS mutuel entre les démons |
| `FUSHINBAN_LIVESTATUS_TLS_CERT`, `FUSHINBAN_LIVESTATUS_TLS_KEY`, `FUSHINBAN_LIVESTATUS_TLS_CA` | Livestatus. Avec la dernière, les clients ont besoin d'un certificat |
| `FUSHINBAN_NSCA_TLS_CERT`, `FUSHINBAN_NSCA_TLS_KEY`, `FUSHINBAN_NSCA_TLS_CA` | NSCA, de la même façon |

### Variables de la connexion unique

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_OIDC_ISSUER_URL` | Adresse du fournisseur | |
| `FUSHINBAN_OIDC_CLIENT_ID`, `FUSHINBAN_OIDC_CLIENT_SECRET` | Compte de Fushinban chez le fournisseur | |
| `FUSHINBAN_OIDC_REDIRECT_URL` | Adresse de retour | |
| `FUSHINBAN_OIDC_ADMIN_GROUPS`, `FUSHINBAN_OIDC_OPERATOR_GROUPS` | Groupes qui reçoivent ces rôles | |
| `FUSHINBAN_OIDC_DEFAULT_ROLE` | Rôle des autres | |
| `FUSHINBAN_OIDC_DISPLAY_NAME` | Texte du bouton | |
| `FUSHINBAN_OIDC_SCOPES` | Portées demandées | `openid profile email groups` |
| `FUSHINBAN_OIDC_ALLOWED_CIDRS` | Réseaux privés où peut se trouver le fournisseur | |
| `FUSHINBAN_OIDC_ALLOW_FORM_POST` | Accepter un retour par formulaire | `false` |
| `FUSHINBAN_OIDC_ALLOW_HS256` | Accepter les jetons signés avec le secret client | `false` |
| `FUSHINBAN_OIDC_ALLOW_INSECURE_HTTP` | Accepter un fournisseur sans HTTPS | `false` |

### Protocoles et plugins

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_LIVESTATUS_ADDR`, `FUSHINBAN_LIVESTATUS_SOCKET` | Où Livestatus écoute | `127.0.0.1:6557` |
| `FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS` | Réseaux autorisés à l'utiliser | |
| `FUSHINBAN_LIVESTATUS_ROLE` | Droits des clients : `viewer`, `operator` ou `admin` | `viewer` |
| `FUSHINBAN_ALLOW_INSECURE_LIVESTATUS` | Écouter sur le réseau sans aucune restriction | `false` |
| `FUSHINBAN_NSCA_ADDR` | Où NSCA écoute | `127.0.0.1:5667` |
| `FUSHINBAN_NSCA_PASSWORD`, `FUSHINBAN_NSCA_ENCRYPTION` | [Mot de passe et méthode](./integrations.md#nsca) | |
| `FUSHINBAN_NSCA_ALLOWED_CIDRS` | Réseaux autorisés à l'utiliser | |
| `FUSHINBAN_ALLOW_INSECURE_NSCA` | Écouter sur le réseau sans TLS | `false` |
| `FUSHINBAN_NSCA_LEGACY_STATIC_XOR_IV` | Pour de très vieux émetteurs | `false` |
| `FUSHINBAN_SNMP_TRAP_ADDR` | Où les [traps SNMP](./integrations.md#traps-snmp) sont reçus, en UDP | |
| `FUSHINBAN_SNMP_TRAP_COMMUNITY`, `FUSHINBAN_SNMP_TRAP_USERS_FILE` | Communautés acceptées, et utilisateurs SNMPv3 | |
| `FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS` | Réseaux autorisés à envoyer des traps | |
| `FUSHINBAN_COMMAND_FILE` | Chemin de `nagios.cmd` | |
| `FUSHINBAN_CHECK_RESULT_PATH` | Dossier de résultats de Nagios 4 | |
| `FUSHINBAN_QUERY_SOCKET` | Query Handler de Nagios 4 | |
| `FUSHINBAN_NAGIOS_FILES` | [Lire et écrire les fichiers que nomme `nagios.cfg`](./compatibility.md#fichiers-de-nagioscfg) | `false` |
| `FUSHINBAN_CGI_CONFIG_FILE` | `cgi.cfg` pour les [pages de Nagios](./integrations.md#pages-de-nagios) | Celui de `--config-dir` |
| `FUSHINBAN_ALLOW_EXTERNAL_PLUGINS`, `FUSHINBAN_PLUGIN_DIR` | [Vos propres plugins](./checks.md#vos-propres-plugins) | `false` |
| `FUSHINBAN_CREDENTIALS_DIR` | Dossier des fichiers de clé cloud | |

### Messagerie

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_SMTP_HOST`, `FUSHINBAN_SMTP_PORT` | Serveur de messagerie | |
| `FUSHINBAN_SMTP_FROM` | Expéditeur | |
| `FUSHINBAN_SMTP_USER`, `FUSHINBAN_SMTP_PASSWORD` | Compte | |
| `FUSHINBAN_SMTP_TLS_MODE` | `opportunistic`, `require` ou `implicit` | `opportunistic` |

### Mémoire sans base de données

Ces limites ne s'appliquent que si `FUSHINBAN_DATABASE_URL` est vide. `-1` retire une limite.

| Variable | Par défaut |
| --- | --- |
| `FUSHINBAN_MEMORY_MAX_PERFDATA_POINTS` | `500000` |
| `FUSHINBAN_MEMORY_MAX_HOURLY_BUCKETS` | `250000` |
| `FUSHINBAN_MEMORY_MAX_HISTORY_ROWS`, `FUSHINBAN_MEMORY_MAX_NOTIFICATION_ROWS`, `FUSHINBAN_MEMORY_MAX_AUDIT_ROWS` | `50000` |
| `FUSHINBAN_MEMORY_MAX_OUTBOX_ROWS` | `20000` |
| `FUSHINBAN_MEMORY_MAX_SNAPSHOTS` | `32` |
| `FUSHINBAN_MEMORY_MAX_CONFIG_REVISIONS` | `200` |
| `FUSHINBAN_MEMORY_MAX_DISCOVERY_RUNS` | `50` |
| `FUSHINBAN_MEMORY_AUTO_SCALE` | `true` : ces limites valent pour 1 Gio, et suivent la mémoire disponible |

### Mémoire et diagnostic

| Variable | Usage | Par défaut |
| --- | --- | --- |
| `FUSHINBAN_LATE_EVENTS_MEMORY` | Mémoire d'un Scheduler pour les résultats [que la base n'a pas reçus](./scaling.md#quand-la-base-sarrête), en Mio | Un quart de ce qu'il peut utiliser |
| `FUSHINBAN_AUTO_MEMLIMIT` | Régler la limite de mémoire de Go d'après celle du conteneur, ou d'après `FUSHINBAN_MEMLIMIT_RATIO` | `true` |
| `FUSHINBAN_MEMLIMIT_RATIO` | Part de la mémoire du conteneur, ou de la machine, qu'un démon [peut utiliser](./scaling.md#les-limites-qui-suivent-la-machine) | `0.85` dans un conteneur, `0.25` sur une machine |
| `FUSHINBAN_PPROF_ADDR` | Adresse du profileur Go | |
| `FUSHINBAN_ALLOW_INSECURE_PPROF` | Laisser d'autres machines l'utiliser | `false` |
