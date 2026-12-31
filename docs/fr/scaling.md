# Volumétrie

Shinken-Go vise **250 000 services dans un cluster, vérifiés toutes les 5 minutes, ou 100 000 vérifiés chaque minute**. Au-delà, ajoutez des Schedulers.

La documentation de Shinken en Python [conseille 60 000 services au plus](https://shinken.readthedocs.io/en/latest/07_advanced/scaling-shinken.html) sur des serveurs rapides. L'objectif est quatre fois plus haut.

## Ce qui a été mesuré

Version 1.5, sur un ordinateur portable : Intel Core i7-12700H, 32 Go de mémoire, base de données comprise. 4 Schedulers, 1 Poller, 1 Broker, 1 Arbiter.

| Charge | Résultat | Processeur | Mémoire |
| --- | --- | --- | --- |
| 250 125 services et 25 000 hôtes, toutes les 5 minutes | Tous vérifiés à temps, toutes les mesures enregistrées | Environ 1 cœur | Environ 5 Go |
| 100 050 services et 10 000 hôtes, chaque minute | Tous vérifiés à temps, toutes les mesures enregistrées une fois le démarrage passé | Environ 1 cœur | Environ 3 Go |
| 250 125 services et 25 000 hôtes, chaque minute | Tous vérifiés à temps, mais [une partie seulement des mesures enregistrées](#limites-connues) | Non mesuré | Environ 8 Go |

Le processeur et la mémoire sont le total de tous les démons et de PostgreSQL.

### Ce que les chiffres ne disent pas

Ces contrôles étaient simulés : ils répondent aussitôt et n'utilisent pas le réseau. On mesure ainsi le moteur, pas vos contrôles. En réalité, ajoutez :

- **le temps de processeur de vos contrôles**. Les connexions chiffrées, et surtout les plugins externes, coûtent bien plus que le moteur. Un plugin démarre un programme à chaque fois ;
- **le temps d'attente de vos contrôles**, qui fixe le [nombre de workers](#les-workers-des-pollers) ;
- **votre historique** : les essais ont duré quelques minutes, sur une base presque vide.

Faites un essai avec votre propre configuration avant de compter sur un chiffre. `builtin://check_sim` remplace vos contrôles pour un premier essai.

## Dimensionner votre installation

`shinken check-config -s` donne le nombre de contrôles par minute de votre configuration.

### Les workers des Pollers

Un worker exécute un contrôle à la fois, et en commence 10 par seconde au plus.

> workers = contrôles par seconde × durée d'un contrôle en secondes, et au moins contrôles par seconde ÷ 10. Ajoutez 20 %.

| Contrôles par minute | Contrôles de 0,1 s ou moins | Contrôles de 1 s |
| --- | --- | --- |
| 5 000 | 16 (la valeur par défaut) | 100 |
| 20 000 | 40 | 400 |
| 60 000 | 120 | 1 200 |
| 100 000 | 200 | 2 000 |

Réglez `--workers`, `SHINKEN_POLLER_WORKERS`, ou `poller.workers` avec Helm, et divisez le total entre les Pollers. Avec les 16 workers par défaut, un Poller exécute 9 600 contrôles par minute au plus.

N'en mettez pas beaucoup plus que nécessaire : des workers trop rapides envoient les résultats par rafales, et [des mesures peuvent se perdre](#limites-connues).

### Plusieurs Schedulers

Un Scheduler pour 100 000 services est une bonne limite : comptez environ 10 Ko de mémoire par service. Au démarrage, l'Arbiter demande environ 8 Ko par service de toute la configuration.

Déclarez d'autres Schedulers dans le même royaume, et les hôtes sont répartis entre eux. Les hôtes liés par `parents`, des dépendances ou `bp_rule` restent ensemble. `check-config` prévient quand un tel groupe est trop gros.

Le chart Helm lance un seul Scheduler actif et sa réserve. Pour en avoir plus, lancez les autres vous-même, et déclarez-les dans `config.extraFiles`. Augmentez aussi les limites de mémoire : celles du chart conviennent à environ 50 000 services.

### Disque

| Donnée | Place |
| --- | --- |
| Une mesure détaillée | 180 octets |
| Une mesure horaire | 260 octets |

Avec les [durées par défaut](./storage.md#combien-de-temps-les-données-sont-gardées) et une mesure par contrôle, les deux objectifs demandent environ 240 Go. Un contrôle qui renvoie cinq mesures prend cinq fois plus de place.

## Limites connues

| Limite | Ce qui se passe | Que faire |
| --- | --- | --- |
| Environ 190 000 services simples par Scheduler, moins s'ils ont beaucoup de variables | Sa configuration dépasse 128 Mio et elle est refusée : ses contrôles ne démarrent pas, et l'Arbiter note `request body too large` dans son journal | Ajoutez des Schedulers |
| Rafales de résultats | Un Scheduler garde 65 536 événements pour le Broker. Au-delà, des mesures se perdent. Les états et les alertes restent justes | Réglez les workers juste au-dessus du besoin. Surveillez les [événements](./high-availability.md#surveiller-shinken-go) |
| 100 000 lignes par requête Livestatus | La requête est refusée | Filtrez les requêtes, sur un groupe par exemple |
| 200 000 définitions, 4 096 fichiers, 16 Mio par fichier | La configuration est refusée | Utilisez des modèles et des groupes plutôt que des définitions générées |
| 256 adresses par découverte | L'analyse est refusée | Analysez plusieurs réseaux plus petits |

## Des contrôles en retard

Un contrôle est en retard quand le dernier date de plus que son intervalle. Dans ce cas :

1. comparez `shinken_checks_running` au nombre de workers. S'ils sont égaux, ajoutez des workers ou des Pollers ;
2. remplacez les plugins externes par des [contrôles intégrés](./checks.md) ;
3. regardez le processeur des Pollers, et ajoutez-en un s'il est plein ;
4. regardez `shinken_ingest_lag_seconds`. S'il augmente, la base est trop lente : le plus souvent à cause de son disque.
