# Volumétrie

Fushinban vise **250 000 services dans un cluster, vérifiés toutes les 5 minutes, ou 100 000 vérifiés chaque minute**. Au-delà, ajoutez des Schedulers.

## Chiffres de référence

| Charge | Résultat | Processeur | Mémoire |
| --- | --- | --- | --- |
| 250 125 services et 25 000 hôtes, toutes les 5 minutes | Tous vérifiés à temps, toutes les mesures enregistrées | Environ 1 cœur | Environ 5 Go |
| 100 050 services et 10 000 hôtes, chaque minute | Tous vérifiés à temps, toutes les mesures enregistrées une fois le démarrage passé | Environ 1 cœur | Environ 3 Go |
| 250 125 services et 25 000 hôtes, chaque minute | Tous vérifiés à temps, toutes les mesures enregistrées | Environ 3 cœurs | Environ 5 Go |

Le processeur et la mémoire sont le total de tous les démons et de PostgreSQL. **PostgreSQL est recommandé pour les clusters HA à grande échelle (jusqu'à 250 000 services).** Les [autres bases](./storage.md#choisir-la-base) (MySQL, MariaDB, Oracle, MongoDB et SQLite) fonctionnent sur le miroir partagé `docstore`, qui garde les états courants en RAM par Broker et sérialise les écritures via un écrivain unique : elles conviennent aux petites et moyennes installations et n'ont pas été mesurées à l'échelle de 250 000 services. Essayez d'abord la vôtre avec votre propre charge, ou migrez vers PostgreSQL avec `fushinban db-copy` quand votre parc grandit.

Le tout premier tour est plus lent, parce que la base crée chaque service. Avec 250 000 services, la Console web a eu jusqu'à 6 minutes de retard, puis l'a rattrapé sans rien perdre.

### Ce que les chiffres ne disent pas

Ces chiffres concernent le moteur, pas vos contrôles. En réalité, ajoutez :

- **le temps de processeur de vos contrôles**. Les connexions chiffrées, et surtout les plugins externes, coûtent bien plus que le moteur. Un plugin démarre un programme à chaque fois ;
- **le temps d'attente de vos contrôles**, qui fixe combien [tournent en même temps](#les-contrôles-exécutés-en-même-temps) ;
- **votre historique**, qui fait grandir la base au fil du temps.

Faites un essai avec votre propre configuration avant de compter sur un chiffre. `builtin://check_sim` remplace vos contrôles pour un premier essai.

## Dimensionner votre installation

`fushinban check-config -s` donne le nombre de contrôles par minute de votre configuration.

### Les contrôles exécutés en même temps

Il n'y a pas de workers à compter. Un Poller lance chaque contrôle dès son heure, et ne limite que deux choses :

| Contrôles | Limite d'un Poller | Pourquoi |
| --- | --- | --- |
| [Intégrés](./checks.md) | 512 par processeur, et 1 Mio de mémoire pour chacun | Ils ne coûtent presque rien pendant qu'ils attendent une réponse |
| Plugins externes | 16 par processeur, et 64 Mio de mémoire pour chacun, mais jamais moins de 16 | Chacun démarre un programme |

Avec les contrôles intégrés, il n'y a rien à régler. Un Poller écrit ses limites dans son journal quand il démarre : `checks run at the same time`.

Si vous avez beaucoup de plugins externes, comptez combien doivent tourner en même temps :

> plugins = plugins externes par seconde × durée d'un plugin en secondes. Ajoutez 20 %.

Par exemple, 20 000 plugins de 1 seconde par minute en demandent 400. Si c'est plus que la limite, ajoutez des Pollers. Si vos plugins utilisent bien moins de 64 Mio, augmentez plutôt la limite : `--max-plugins`, `FUSHINBAN_MAX_PLUGINS`, ou `poller.maxPlugins` avec Helm.

### Plusieurs Schedulers

Un Scheduler pour 100 000 services est une bonne limite : comptez environ 10 Ko de mémoire par service. Au démarrage, l'Arbiter demande environ 8 Ko par service de toute la configuration.

Déclarez d'autres Schedulers dans le même realm, et les hôtes sont répartis entre eux. Les hôtes liés par `parents`, des dépendances ou `bp_rule` restent ensemble. `check-config` prévient quand un tel groupe est trop gros.

Avec Helm, réglez `scheduler.primary.replicas`. Augmentez aussi les limites de mémoire : celles du chart conviennent à environ 50 000 services par Scheduler.

Au démarrage, un Scheduler étale les premiers contrôles à raison de 2 000 par seconde : 250 000 services prennent donc environ deux minutes.

### Disque

| Donnée | Place |
| --- | --- |
| Une mesure détaillée | 180 octets |
| Une mesure horaire | 260 octets |

Avec les [durées par défaut](./storage.md#combien-de-temps-les-données-sont-gardées) et une mesure par contrôle, les deux objectifs demandent environ 240 Go. Un contrôle qui renvoie cinq mesures prend cinq fois plus de place.

## Les limites qui suivent la machine

Les limites par défaut grandissent avec la mémoire que chaque démon peut utiliser :

1. la valeur de `GOMEMLIMIT`, si vous la réglez ;
2. sinon 85 % de la limite de mémoire de son conteneur, ou de son service systemd (`MemoryMax`) ;
3. sinon un quart de la mémoire de la machine, car les autres démons et la base en ont besoin aussi.

Une machine de 512 Go donne donc 128 Go comme base à chaque démon. Chacun l'écrit dans son journal au démarrage : `default limits follow this machine`. C'est un plafond : un démon ne prend que la mémoire dont il a besoin.

**Quand un démon a son propre serveur**, donnez-lui plus avec un seul réglage, par exemple 85 % de la machine :

```bash
FUSHINBAN_MEMLIMIT_RATIO=0.85
```

Toutes les limites suivent, et il n'y a rien d'autre à régler. Sur un serveur partagé par plusieurs démons, gardez la valeur par défaut.

### Quand la base s'arrête

Les Schedulers gardent les résultats jusqu'au retour de la base, dans un quart de la mémoire qu'ils peuvent utiliser. Un contrôle prend environ 1,5 Ko. Pour 250 000 services contrôlés toutes les 5 minutes par un seul Scheduler :

| Mémoire de la machine | Panne couverte par défaut | Avec `FUSHINBAN_MEMLIMIT_RATIO=0.85` |
| --- | --- | --- |
| 32 Go | Environ 25 minutes | Environ 1 heure 25 |
| 128 Go | Environ 1 heure 40 | Environ 5 heures 40 |
| 512 Go | Environ 6 heures 30 | Environ 22 heures |

Avec plusieurs Schedulers, chacun sur sa machine, la durée est multipliée par leur nombre. Au-delà, seules les mesures les plus anciennes se perdent. Au retour de la base, la Console web rattrape son retard du plus ancien résultat au plus récent. Pour changer cette part, réglez `FUSHINBAN_LATE_EVENTS_MEMORY`, en Mio. Ces résultats se perdent si le Scheduler lui-même s'arrête.

## Chemins rapides de requête et de périmètre à 250 000 services

Huit chemins rapides de lecture, de diffusion, de commande et de télémétrie maintiennent l'API, la Console web, Livestatus et le moteur SLA bornés lorsqu'un cluster atteint 250 000 services :

- **Descente de filtres PostgreSQL `LastStateChanges`** : pousse l'identité d'objet (`HostName`, `ServiceDesc`, `HostsOnly`) et les prédicats de périmètre contact dans les deux branches `host_states` et `service_states` *avant* le `CROSS JOIN LATERAL`, afin que les requêtes ciblées ou restreintes par contact ne sondent que les objets correspondants via l'index `(host_name, service_desc, occurred_at)` au lieu de parcourir tout le parc.
- **Évaluation SLA par lots et cache par hash de configuration sur le Broker** : met en cache les cibles `fushinban_sla_*` extraites et les évaluateurs `timeperiod` compilés indexés par `config_hash` (évitant de redésérialiser 250 000 objets toutes les 60 secondes tant que la configuration n'a pas changé). Chaque exécution sous bail tourne de manière déterministe sur des lots bornés de 200 cibles avec fusion des segments d'historique et chargement ciblé des maintenances, en ignorant toute cible dont un segment échoue afin qu'une erreur passagère ne provoque jamais de faux dépassement SLA.
- **Filtrage SSE par contact sans désérialisation** : extrait une seule fois les métadonnées de routage objet ou contact (`sseEventTarget`) lors de l'enregistrement d'un événement dans le tampon SSE, permettant à la diffusion et au rejeu par client de filtrer le périmètre en O(1) sans rappeler `json.Unmarshal` pour chaque navigateur connecté (avec refus par défaut sur tout événement inconnu ou malformé).
- **Chemins rapides Livestatus `StatesOnly` et instantané** : les requêtes limitées aux colonnes de synthèse sur `hosts`, `services`, `*bygroup`, `hostgroups`, `servicegroups` et `status` réutilisent l'instantané `StateSummary` en cache ou des lectures allégées `StatesOnly` (sans charger les sorties longues) et évaluent `Filter:` et `Stats:` directement sur les structures typées sans allouer de table par ligne. Les requêtes utilisant `WaitCondition` contournent le cache d'instantané afin de toujours renvoyer l'état à jour après attente.
- **Descente en base du périmètre contact sur les maintenances, commentaires et acquittements** : `ListDowntimesFiltered`, `ListCommentsFiltered` et `ListAcknowledgementsFiltered` poussent les prédicats `AllowedHosts` et `AllowedServices` dans le stockage *avant* le plafond `LIMIT`, empêchant un cluster chargé de masquer les annotations d'un contact derrière une limite globale de lignes.
- **Descente des filtres riches sur les 6 bases et export CSV 50k en flux** : les six filtres d'exécution (`flapping`, `in_downtime`, `acknowledged`, `state_type`, `checks_disabled`, `notifications_disabled`) ainsi que `hostgroup` sur les services s'exécutent nativement dans PostgreSQL et le miroir `docstore`. `GET /api/v1/hosts/export.csv` et `GET /api/v1/services/export.csv` diffusent jusqu'à **50 000** lignes directement par blocs curseur de 1 000 lignes avec mémoire bornée, masquage des secrets par rôle, neutralisation CWE-1236 des formules et en-tête `X-Export-Truncated`.
- **Commandes opérateur groupées en un seul appel** : `POST /api/v1/commands/bulk` exécute jusqu'à **500** cibles dédupliquées en un appel HTTP soumis à la limite de débit avec concurrence bornée (8 workers), contrôle de périmètre contact par cible et une seule entrée d'audit `BULK_COMMAND`.
- **Télémétrie démon en fenêtre glissante sans allocation** : Pollers et Schedulers suivent le p95 d'exécution 1 min / 5 min (`exec_p95_ms`, `exec_p95_5m_ms`), le p95 de retard d'ordonnancement (`latency_p95_ms`, `latency_p95_5m_ms`), les timeouts sur 1 minute (`timeouts_1m`) et les contrôles en retard (`overdue_checks`) dans des histogrammes glissants sans verrou (`WindowStats`) sans allocation sur le tas par contrôle.

## Limites connues

Les chiffres valent pour un démon qui peut utiliser 1 Gio. Ceux marqués d'une étoile grandissent en proportion : avec 8 Gio, ils sont huit fois plus hauts.

| Limite | Ce qui se passe | Que faire |
| --- | --- | --- |
| Des résultats plus rapides que la base pendant longtemps | Le Scheduler [garde les résultats](#quand-la-base-sarrête), puis perd les mesures les plus anciennes. Les états et les alertes restent justes | Donnez un disque plus rapide à la base. Surveillez les [événements](./high-availability.md#surveiller-fushinban) |
| 100 000 lignes par requête Livestatus * | La requête est refusée | Donnez plus de mémoire au Broker, ou filtrez les requêtes, sur un groupe par exemple |
| 2 000 000 définitions, 200 000 fichiers, 256 Mio par fichier * | La configuration est refusée | Utilisez des modèles et des groupes plutôt que des définitions générées |
| 256 adresses par découverte | L'analyse est refusée | Analysez plusieurs réseaux plus petits |

Deux valeurs par défaut ne suivent pas la machine, parce qu'elles protègent les autres : les connexions à la base (`FUSHINBAN_DB_MAX_CONNS`) et les alertes envoyées en même temps à votre serveur de courrier (`FUSHINBAN_MAX_ALERTS`).

## Des contrôles en retard

Un contrôle est en retard quand le dernier date de plus que son intervalle. Dans ce cas :

1. vérifiez `fushinban_check_latency_p95_ms`, `fushinban_check_latency_p95_5m_ms` et `fushinban_overdue_checks` sur les Schedulers (et comparez `fushinban_checks_running` à `fushinban_poller_max_slots` avec `fushinban_check_exec_p95_ms`, `fushinban_check_exec_p95_5m_ms` et `fushinban_check_timeouts_1m` sur les Pollers — également visibles dans *Topologie et graphe* → *6 démons*). Si les emplacements d'un Poller approchent de leurs [limites](#les-contrôles-exécutés-en-même-temps), ajoutez des Pollers ou augmentez `--max-plugins` ;
2. remplacez les plugins externes par des [contrôles intégrés](./checks.md) ;
3. regardez le processeur des Pollers, et ajoutez-en un s'il est plein ;
4. regardez `fushinban_ingest_lag_seconds`. S'il augmente, la base est trop lente : le plus souvent à cause de son disque.
