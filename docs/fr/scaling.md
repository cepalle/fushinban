# Volumétrie

Shinken-Go vise **250 000 services dans un cluster, vérifiés toutes les 5 minutes, ou 100 000 vérifiés chaque minute**. Au-delà, ajoutez des Schedulers.

La documentation de Shinken en Python [conseille 60 000 services au plus](https://shinken.readthedocs.io/en/latest/07_advanced/scaling-shinken.html) sur des serveurs rapides. L'objectif est quatre fois plus haut.

## Ce qui a été mesuré

Version de développement après la 1.5, sur un ordinateur portable : Intel Core i7-12700H, 32 Go de mémoire, base de données comprise. 4 Schedulers, 1 Poller, 1 Broker, 1 Arbiter.

| Charge | Résultat | Processeur | Mémoire |
| --- | --- | --- | --- |
| 250 125 services et 25 000 hôtes, toutes les 5 minutes | Tous vérifiés à temps, toutes les mesures enregistrées | Environ 1 cœur | Environ 5 Go |
| 100 050 services et 10 000 hôtes, chaque minute | Tous vérifiés à temps, toutes les mesures enregistrées une fois le démarrage passé | Environ 1 cœur | Environ 3 Go |
| 250 125 services et 25 000 hôtes, chaque minute | Tous vérifiés à temps, toutes les mesures enregistrées | Environ 3 cœurs | Environ 5 Go |

Le processeur et la mémoire sont le total de tous les démons et de PostgreSQL. Un seul Scheduler a aussi réussi le premier essai.

Le tout premier tour est plus lent, parce que la base crée chaque service. Avec 250 000 services, la Console web a eu jusqu'à 6 minutes de retard, puis l'a rattrapé sans rien perdre.

### Ce que les chiffres ne disent pas

Ces contrôles étaient simulés : ils répondent aussitôt et n'utilisent pas le réseau. On mesure ainsi le moteur, pas vos contrôles. En réalité, ajoutez :

- **le temps de processeur de vos contrôles**. Les connexions chiffrées, et surtout les plugins externes, coûtent bien plus que le moteur. Un plugin démarre un programme à chaque fois ;
- **le temps d'attente de vos contrôles**, qui fixe le [nombre de workers](#les-workers-des-pollers) ;
- **votre historique** : les essais ont duré quelques minutes, sur une base presque vide.

Faites un essai avec votre propre configuration avant de compter sur un chiffre. `builtin://check_sim` remplace vos contrôles pour un premier essai.

## Dimensionner votre installation

`shinken check-config -s` donne le nombre de contrôles par minute de votre configuration.

### Les workers des Pollers

Un worker exécute un contrôle à la fois, et en commence 50 par seconde au plus.

> workers = contrôles par seconde × durée d'un contrôle en secondes, et au moins contrôles par seconde ÷ 50. Ajoutez 20 %.

| Contrôles par minute | Contrôles de 0,1 s ou moins | Contrôles de 1 s |
| --- | --- | --- |
| 5 000 | 16 | 100 |
| 20 000 | 40 | 400 |
| 60 000 | 120 | 1 200 |
| 100 000 | 200 | 2 000 |

Par défaut, un Poller a 16 workers par processeur, tant qu'il peut utiliser 64 Mio de mémoire pour chacun, et jamais moins de 16. Pour choisir, réglez `--workers`, `SHINKEN_POLLER_WORKERS`, ou `poller.workers` avec Helm, et divisez le total entre les Pollers.

### Plusieurs Schedulers

Un Scheduler pour 100 000 services est une bonne limite : comptez environ 10 Ko de mémoire par service. Au démarrage, l'Arbiter demande environ 8 Ko par service de toute la configuration.

Déclarez d'autres Schedulers dans le même royaume, et les hôtes sont répartis entre eux. Les hôtes liés par `parents`, des dépendances ou `bp_rule` restent ensemble. `check-config` prévient quand un tel groupe est trop gros.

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
SHINKEN_MEMLIMIT_RATIO=0.85
```

Toutes les limites suivent, et il n'y a rien d'autre à régler. Sur un serveur partagé par plusieurs démons, gardez la valeur par défaut.

### Quand la base s'arrête

Les Schedulers gardent les résultats jusqu'au retour de la base, dans un quart de la mémoire qu'ils peuvent utiliser. Un contrôle prend environ 1,5 Ko. Pour 250 000 services contrôlés toutes les 5 minutes par un seul Scheduler :

| Mémoire de la machine | Panne couverte par défaut | Avec `SHINKEN_MEMLIMIT_RATIO=0.85` |
| --- | --- | --- |
| 32 Go | Environ 25 minutes | Environ 1 heure 25 |
| 128 Go | Environ 1 heure 40 | Environ 5 heures 40 |
| 512 Go | Environ 6 heures 30 | Environ 22 heures |

Avec plusieurs Schedulers, chacun sur sa machine, la durée est multipliée par leur nombre. Au-delà, seules les mesures les plus anciennes se perdent. Au retour de la base, la Console web rattrape son retard du plus ancien résultat au plus récent. Pour changer cette part, réglez `SHINKEN_LATE_EVENTS_MEMORY`, en Mio. Ces résultats se perdent si le Scheduler lui-même s'arrête.

## Limites connues

Les chiffres valent pour un démon qui peut utiliser 1 Gio. Ceux marqués d'une étoile grandissent en proportion : avec 8 Gio, ils sont huit fois plus hauts.

| Limite | Ce qui se passe | Que faire |
| --- | --- | --- |
| Des résultats plus rapides que la base pendant longtemps | Le Scheduler [garde les résultats](#quand-la-base-sarrête), puis perd les mesures les plus anciennes. Les états et les alertes restent justes | Donnez un disque plus rapide à la base. Surveillez les [événements](./high-availability.md#surveiller-shinken-go) |
| 100 000 lignes par requête Livestatus * | La requête est refusée | Donnez plus de mémoire au Broker, ou filtrez les requêtes, sur un groupe par exemple |
| 2 000 000 définitions, 200 000 fichiers, 256 Mio par fichier * | La configuration est refusée | Utilisez des modèles et des groupes plutôt que des définitions générées |
| 256 adresses par découverte | L'analyse est refusée | Analysez plusieurs réseaux plus petits |

Deux valeurs par défaut ne suivent pas la machine, parce qu'elles protègent les autres : les connexions à la base (`SHINKEN_DB_MAX_CONNS`) et les alertes envoyées en même temps à votre serveur de courrier (`SHINKEN_REACTIONNER_WORKERS`).

## Des contrôles en retard

Un contrôle est en retard quand le dernier date de plus que son intervalle. Dans ce cas :

1. comparez `shinken_checks_running` au nombre de workers. S'ils sont égaux, ajoutez des workers ou des Pollers ;
2. remplacez les plugins externes par des [contrôles intégrés](./checks.md) ;
3. regardez le processeur des Pollers, et ajoutez-en un s'il est plein ;
4. regardez `shinken_ingest_lag_seconds`. S'il augmente, la base est trop lente : le plus souvent à cause de son disque.
