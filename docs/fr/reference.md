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

L'API écoute sur le port 8090 (`FUSHINBAN_API_ADDR`). Chaque route, corps de requête et erreur RFC 7807 est décrit dans [openapi.yaml](https://cepalle.github.io/fushinban/downloads/raw/openapi.yaml), vérifié à chaque modification.

### Authentification et exemples

Les sessions navigateur utilisent un cookie `HttpOnly` posé par `POST /api/v1/auth/login` ou par connexion unique OpenID Connect. Les scripts peuvent transmettre le JWT renvoyé dans `.token` via `Authorization: Bearer $TOKEN`, ou conserver le cookie avec `curl -c cookies.txt` / `-b cookies.txt` :

```bash
# Authentification par jeton Bearer
TOKEN=$(curl -s -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "fushinban-admin"}' | jq -r .token)

# Lister les problèmes racines non traités
curl -s -H "Authorization: Bearer $TOKEN" "http://localhost:8090/api/v1/problems?unhandled=true"

# Acquitter en lot les problèmes correspondants (5 000 max par appel)
curl -s -X POST http://localhost:8090/api/v1/commands/problems \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"action":"acknowledge","hostgroup":"web-servers","sticky":true,"notify":false,"comment":"Investigating #INC-42"}'

# Ouvrir le flux SSE en direct avec un ticket à durée courte
TICKET=$(curl -s -X POST http://localhost:8090/api/v1/stream/ticket \
  -H "Authorization: Bearer $TOKEN" | jq -r .ticket)
curl -s --no-buffer "http://localhost:8090/api/v1/stream?ticket=$TICKET"
```

### Authentification et utilisateurs

| Méthode et chemin | Rôle | Usage |
| --- | --- | --- |
| `POST /api/v1/auth/login`, `POST /api/v1/auth/logout` | public | Se connecter (renvoie un JWT et pose un cookie `HttpOnly`) ou révoquer la session |
| `GET /api/v1/auth/oidc/config`, `GET /api/v1/auth/oidc/login`, `GET /api/v1/auth/oidc/callback` | public | Découverte OpenID Connect, redirection et retour (`POST` si le retour par formulaire est activé) |
| `GET /api/v1/auth/session` | public | Vérifier la session sans bruit `401` |
| `GET /api/v1/auth/me` | `viewer`+ | Profil de l'utilisateur courant, rôle, périmètre contact et délégation de configuration |
| `GET /api/v1/users`, `POST /api/v1/users` | `admin` | Lister ou créer des comptes locaux |
| `PUT /api/v1/users/{id}`, `PATCH /api/v1/users/{id}`, `DELETE /api/v1/users/{id}` | `admin` | Modifier le rôle, mot de passe, contact ou délégation ; supprimer le compte |

### Supervision, triage et télémétrie

Toutes les routes de lecture respectent le périmètre de contact et masquent les champs sensibles pour le rôle `viewer`.

| Méthode et chemin | Rôle | Usage |
| --- | --- | --- |
| `GET /api/v1/overview` | `viewer`+ | Totaux du cluster, problèmes non traités, santé des démons et moteur de stockage |
| `GET /api/v1/problems` | `viewer`+ | Problèmes racines ouverts triés par impact. Filtres : `q`, `realm`, `hostgroup`, `servicegroup`, `host`, `check`, `business_impact`, `symptom`, `state`, `unhandled` |
| `GET /api/v1/problems/groups` | `viewer`+ | Problèmes racines groupés par `symptom`, `check`, `host`, `hostgroup`, `servicegroup` ou `realm` |
| `GET /api/v1/explore` | `viewer`+ | Agrégations hiérarchiques à chaque niveau (`realm`, `hostgroup`, `servicegroup`, `business_impact`, `check`, `host`, `service`) |
| `GET /api/v1/diagnosis` | `viewer`+ | Indices automatiques, chaîne causale, pannes simultanées, modifications récentes et chronologie d'un hôte ou service |
| `GET /api/v1/hosts`, `GET /api/v1/hosts/{name}` | `viewer`+ | Inventaire paginé par curseur des hôtes (`state`, `realm`, `hostgroup`, `problem`, `unhandled`, `flapping`, `in_downtime`, `acknowledged`, `state_type`, `checks_disabled`, `notifications_disabled`, `q`, `sort`) et fiche d'un hôte |
| `GET /api/v1/hosts/export.csv` | `viewer`+ | Diffuser jusqu'à 50 000 hôtes filtrés en CSV RFC 4180 protégé contre les formules par blocs paginés (respecte le périmètre contact, le masquage par rôle et renseigne `X-Export-Truncated`) |
| `GET /api/v1/services`, `GET /api/v1/services/{host}/{service}` | `viewer`+ | Inventaire paginé par curseur des services (`state`, `host`, `realm`, `hostgroup`, `servicegroup`, `bp_only`, `problem`, `unhandled`, `flapping`, `in_downtime`, `acknowledged`, `state_type`, `checks_disabled`, `notifications_disabled`, `q`, `sort`) et fiche d'un service |
| `GET /api/v1/services/export.csv` | `viewer`+ | Diffuser jusqu'à 50 000 services filtrés en CSV RFC 4180 protégé contre les formules par blocs paginés (respecte `hostgroup` et les filtres d'exécution, le périmètre contact, le masquage par rôle et renseigne `X-Export-Truncated`) |
| `GET /api/v1/events` | `viewer`+ | Console d'événements épinglant les problèmes racines en tête devant les changements d'état et notifications |
| `GET /api/v1/weather` | `viewer`+ | Météo de santé regroupée par realm, groupe d'hôtes, groupe de services ou impact métier |
| `GET /api/v1/downtimes`, `GET /api/v1/comments`, `GET /api/v1/acknowledgements`, `GET /api/v1/contact-downtimes` | `viewer`+ | Annotations actives ou planifiées (avec descente en base du périmètre contact) et absences de contacts |
| `GET /api/v1/recurring-downtimes`, `POST /api/v1/recurring-downtimes/preview` | `viewer`+ | Lister les maintenances récurrentes dans le périmètre contact (avec `next_occurrences`) ou prévisualiser jusqu'à 20 prochaines fenêtres sûres face aux changements d'heure (5 par défaut) |
| `GET /api/v1/perfdata`, `POST /api/v1/perfdata/batch` | `viewer`+ | Mesures de performance d'une série ou d'un lot (jusqu'à 16 cibles) et agrégats horaires. Accepte `from`, `to` optionnel en RFC3339 (pour le zoom par glisser) et `points` |
| `GET /api/v1/history` | `viewer`+ | Changements d'état, notifications et (pour `admin`) entrées d'audit avec pagination par curseur ; filtrables par `state`, `state_type` (`HARD`/`SOFT`), `from`, `to`, `host`, `service` et `q` |
| `GET /api/v1/reports/availability`, `/summary`, `/histogram` | `viewer`+ | Disponibilité façon Nagios, principaux émetteurs d'alertes et histogrammes de transitions |
| `GET /api/v1/reports/sla-compliance`, `GET /api/v1/reports/sla-trend` | `viewer`+ | Respect des SLA, consommation du budget d'erreur, `burn_rate` multi-fenêtres en direct (`ok`/`slow_burn`/`fast_burn`/`exhausted`, multiplicateurs `1h`/`6h`/`24h` et prévision d'épuisement) et tendance quotidienne |
| `POST /api/v1/checks/inspect` | `viewer`+ (`command_override` : `admin` / délégué) | Résoudre la commande de contrôle effective, les surcharges actives `checkmodulation`/`macromodulation`, le vecteur d'arguments masqué, les métadonnées d'ordonnancement et le tableau de provenance des macros sous contrôle strict du périmètre contact (vérifié avant l'existence ; `$USERn$` et secrets masqués) |
| `POST /api/v1/notifications/simulate` | `viewer`+ | Simuler le routage des notifications, les filtres de suppression, les escalades, les absences de contacts et les voies de notification sous le périmètre contact sans modifier l'état réel (arguments de commande masqués hors admin) |
| `POST /api/v1/stream/ticket`, `GET /api/v1/stream` | `viewer`+ | Émettre un ticket SSE à durée courte et s'abonner au flux d'événements en direct |

### Tableaux de bord, topologie et requêtes

| Méthode et chemin | Rôle | Usage |
| --- | --- | --- |
| `GET /api/v1/views`, `POST /api/v1/views` | `viewer`+ | Lister les [tableaux de bord](./dashboards.md) et filtres enregistrés visibles, ou en créer un |
| `GET /api/v1/views/default` | `viewer`+ | Résoudre le tableau de bord ouvert par défaut pour l'utilisateur ou son groupe de contacts |
| `GET /api/v1/views/{id}`, `PUT /api/v1/views/{id}`, `DELETE /api/v1/views/{id}` | `viewer`+ | Lire, modifier (propriétaire, éditeur partagé ou `admin`) ou supprimer (propriétaire ou `admin`) une vue |
| `GET /api/v1/topology` | `viewer`+ | Santé des six démons, rôles actifs ou réserve, synchronisation `config_hash`, retard d'ingestion, `exec_p95_ms`/`exec_p95_5m_ms`/`timeouts_1m`/`max_slots` des Pollers, `latency_p95_ms`/`latency_p95_5m_ms`/`overdue_checks` des Schedulers et `needs_config_streak`/`last_push_error` satellites |
| `POST /api/v1/topology/daemons/{name}/resync` | `admin` | Déclencher une diffusion de configuration ciblée immédiate vers un démon satellite en contournant les délais de backoff de l'Arbiter (entrée d'audit `RESYNC_DAEMON`) |
| `GET /api/v1/impact-graph` | `viewer`+ | Graphe causal des dépendances et `bp_rule`. Filtrable par `root`, `radius`, `max_nodes`, `realm` et `problems_only` |
| `POST /api/v1/bp-rules/preview` | `viewer`+ | Évaluer une expression `bp_rule` sur les états en direct et générer son bloc `.cfg` |
| `POST /api/v1/livestatus` | `viewer`+ | Exécuter une requête Livestatus LQL sous le rôle et le périmètre contact de l'appelant |

### Commandes opérateur

| Méthode et chemin | Rôle | Usage |
| --- | --- | --- |
| `POST /api/v1/commands/force-check` | `operator`+ | Planifier un contrôle forcé immédiat sur un hôte ou un service |
| `POST /api/v1/commands/acknowledge`, `POST /api/v1/commands/remove-ack` | `operator`+ | Acquitter un problème (`sticky`, `persistent`, `notify`, `expire_time` optionnel en RFC3339 pour les sourdines temporaires) ou retirer l'acquittement |
| `POST /api/v1/commands/problems` | `operator`+ | Action groupée `acknowledge`, `downtime` ou `force_check` sur tous les problèmes racines correspondants (5 000 max par appel) |
| `POST /api/v1/commands/bulk` | `operator`+ | Exécuter `acknowledge`, `downtime`, `force_check`, `enable_notifications`, `disable_notifications`, `enable_checks` ou `disable_checks` sur jusqu'à 500 cibles explicites dédupliquées en un lot (contrôle de périmètre cible par cible, une entrée d'audit `BULK_COMMAND`) |
| `POST /api/v1/commands/downtime`, `DELETE /api/v1/commands/downtime/{id}` | `operator`+ | Planifier ou annuler une maintenance d'hôte ou de service |
| `POST /api/v1/downtimes/group` | `operator`+ | Planifier une maintenance pour tous les objets dans le périmètre d'un `hostgroup`, `servicegroup` ou `realm` (5 000 cibles max) avec `include_services` et propagation parent→enfant protégée contre les cycles `propagate` (audit `SCHEDULE_GROUP_DOWNTIME`) |
| `POST /api/v1/recurring-downtimes`, `PUT /api/v1/recurring-downtimes/{id}`, `DELETE /api/v1/recurring-downtimes/{id}` | `operator`+ | Créer, modifier ou supprimer des maintenances récurrentes natives (`daily`/`weekly`/`monthly`, fuseau IANA, fixe/flexible, contrôle strict du périmètre contact et validation du plafond de 5 000 cibles à l'enregistrement, matérialisation immédiate sur 48 h, annulation des fenêtres futures matérialisées qui ne sont plus planifiées lors d'une modification/pause/suppression, entrées d'audit `CREATE_`/`UPDATE_`/`DELETE_RECURRING_DOWNTIME`) |
| `POST /api/v1/commands/contact-downtime`, `DELETE /api/v1/commands/contact-downtime/{id}` | `operator`+ | Suspendre ou réactiver les alertes d'un contact |
| `POST /api/v1/commands/comment`, `DELETE /api/v1/commands/comment/{id}` | `operator`+ | Ajouter ou supprimer un commentaire opérateur |
| `POST /api/v1/commands/toggle` | `operator`+ | Activer ou couper contrôles actifs, notifications, contrôles passifs, gestionnaires d'événements ou détection d'oscillation |
| `POST /api/v1/commands/raw` | `operator`+ | Envoyer n'importe laquelle des 172 commandes externes `nagios.cmd` (`CHANGE_*` et commandes système réservées à `admin`) |
| `POST /api/v1/passive` | `operator`+ | Soumettre un résultat de contrôle passif par HTTP |

### Configuration, brouillons, packs et administration

| Méthode et chemin | Rôle | Usage |
| --- | --- | --- |
| `GET /api/v1/config`, `/config/contacts`, `/config/filter-values` | `viewer`+ | Instantané compilé des objets, liste des contacts et valeurs de filtre |
| `POST /api/v1/config/validate`, `POST /api/v1/config/migrate` | `viewer`+ (`overlay: true` : `admin` / délégué) | Validation d'essai `.cfg` (bac à sable isolé ou superposition sur la configuration active) et convertisseur Nagios/Shinken |
| `POST /api/v1/config/reload` | `admin` | Déclencher un rechargement à chaud de l'Arbiter |
| `GET /api/v1/config/files`, `GET /api/v1/config/file`, `PUT /api/v1/config/file`, `DELETE /api/v1/config/file` | `admin` / délégué | Parcourir et éditer les fichiers `.cfg` avec verrou optimiste `expected_sha256` et rechargement à chaud |
| `GET /api/v1/config/revisions`, `POST /api/v1/config/revisions/{id}/rollback` | `admin` (retour arrière : `admin` / délégué) | Consulter l'historique des révisions en diff et restaurer une version |
| `GET /api/v1/config/object-schema`, `GET /api/v1/config/provenance`, `POST /api/v1/config/render-block` | `admin` / délégué | Schéma des formulaires, origine d'héritage des modèles et aperçu chirurgical de diff |
| `GET /api/v1/config/drafts`, `POST /api/v1/config/drafts`, `POST /api/v1/config/drafts/bulk` | `admin` / délégué | Lister ou préparer des [brouillons de modification](./configuration.md#brouillons-de-modification-et-formulaires) unitaires ou groupés |
| `GET / PUT / DELETE /api/v1/config/drafts/{id}` | `admin` / délégué | Lire, modifier ou supprimer un brouillon |
| `POST /api/v1/config/drafts/{id}/validate`, `/submit`, `/apply` | `admin` / délégué | Valider un brouillon, le soumettre à un administrateur ou l'appliquer atomiquement et recharger |
| `GET /api/v1/packs`, `POST /api/v1/packs/{name}/install` | `viewer`+ (`install` : `admin`) | Lister les packs de surveillance et installer un pack dans `packs/` |
| `POST /api/v1/discovery/scan`, `GET /api/v1/discovery/runs`, `GET /api/v1/discovery/rules` | `admin` | Lancer une analyse CIDR, consulter l'historique et lister les règles `discoveryrule` compilées |
| `POST /api/v1/discovery/analyze`, `POST /api/v1/discovery/host-analyze` | `admin` | Analyser un inventaire JSON ou sonder un hôte unique via SNMPv2c / WinRM |
| `GET /api/v1/sources`, `GET /api/v1/sources/runs`, `POST /api/v1/sources/{name}/run` | `admin` | Inspecter les collecteurs planifiés `fushinban_source`, leur historique et lancer une synchronisation |
| `GET /api/v1/admin/maintenance/stats`, `POST /api/v1/admin/maintenance/prune`, `DELETE /api/v1/admin/output-dictionaries/{id}` | `admin` | Consulter les compteurs de télémétrie (dont `output_dictionary`) et les durées effectives `effective_policy` du serveur, lancer l'agrégation horaire et la purge TTL, ou supprimer un dictionnaire |
| `POST /api/v1/admin/notifications/test` | `admin` | Envoyer une alerte synthétique `[FUSHINBAN TEST]` via un canal intégré sûr compilé (`notify_log`, `notify_webhook`, `notify_smtp`, filtré contre SSRF par `netguard.SafeDialer` ; consigne une entrée d'audit `TEST_NOTIFICATION`) |
| `POST /api/v1/admin/checks/test` | `admin` | Exécuter une sonde intégrée `builtin://` ponctuelle sans effet de bord (`AllowExternal: false`, sémaphore max 4 simultané, `timeout_sec <= 15`, politique SSRF `netguard` régie par `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` pour les CIDR privés, évaluation des seuils perfdata Nagios, aucune écriture d'état/historique/notification, entrée d'audit `TEST_CHECK` sans secret) |
| `GET /healthz`, `GET /readyz`, `GET /metrics` | public (`/metrics` jeton optionnel) | Santé, disponibilité et métriques Prometheus |
| `GET /cgi-bin/*json.cgi`, `GET /nagios/cgi-bin/*` | authentifié | CGI JSON Nagios 4 et CGI HTML classiques régis par `cgi.cfg` |

## Variables

Les variables qui commencent par `SHINKEN_`, ancien nom du projet, [ne sont plus lues](./migration.md#venir-de-shinken-go).

> [!NOTE]
> La plupart des variables ont aussi une option CLI correspondante (par exemple `FUSHINBAN_CONFIG_DIR` correspond à `--config-dir`). Les réglages suivants existent **uniquement par variable d'environnement** (sans option CLI) : `FUSHINBAN_SMTP_*`, `FUSHINBAN_AUTO_MEMLIMIT`, `FUSHINBAN_MEMLIMIT_RATIO`, `FUSHINBAN_DB_ENCRYPTION_KEY`, `FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS` et `FUSHINBAN_DB_ENCRYPT_OUTPUTS`. À l'inverse, `--passive` (sur `poller` et `reactionner`) et `--spool-dir` (sur `poller`) existent **uniquement en ligne de commande** et n'ont pas de variable d'environnement.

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
| `FUSHINBAN_REALM` | Son realm | `All` |
| `FUSHINBAN_ARBITER_URLS` | Adresses des Arbiters, pour le Broker | |
| `FUSHINBAN_ARBITER_URL` | La même chose avec un seul Arbiter | |
| `FUSHINBAN_BROKER_REALM_FILTER` | Le Broker n'enregistre que son propre realm | `false` |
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
| `FUSHINBAN_DISCOVERY_ALLOWED_CIDRS` | Réseaux privés ouverts à la découverte et aux tests de contrôle en direct (`POST /api/v1/admin/checks/test`) | |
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
