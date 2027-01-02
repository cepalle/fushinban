# Documentation

Fushinban surveille vos serveurs, votre réseau et vos services. Il charge les fichiers de configuration de Nagios 3/4 et de Shinken 2.x tels quels. Un seul binaire et la [base de données](./storage.md#choisir-la-base) de votre choix suffisent.

## Par où commencer

| Vous voulez | Lisez |
| --- | --- |
| L'essayer sur votre machine | [Installer](./install.md#docker-compose) |
| Quitter Nagios ou Shinken | [Migrer](./migration.md) |
| Savoir si vos fichiers sont pris en charge | [Compatibilité](./compatibility.md) |
| Savoir combien de services il peut vérifier | [Volumétrie](./scaling.md) |
| Utiliser l'Explorateur, l'Inspecteur et les Problèmes racines | [Console web](./console.md) |
| Créer et automatiser des tableaux de bord | [Tableaux de bord](./dashboards.md) |
| Trier un incident, utiliser les raccourcis, réduire le bruit d'alertes | [Guides opérateur](./playbooks.md) |
| Ajouter des hôtes et des services | [Configurer](./configuration.md) |
| Surveiller un site, une base de données ou un compte cloud | [Contrôles](./checks.md) |
| Survivre à la perte d'un serveur | [Haute disponibilité](./high-availability.md) |
| Brancher Thruk, NagVis, NSCA ou un script | [Intégrations](./integrations.md) |

## Comment ça marche

Six rôles se partagent le travail. Ils tournent ensemble dans un seul processus `all-in-one`, ou chacun sur son serveur.

<!-- diagram:architecture -->

| Rôle | Ce qu'il fait |
| --- | --- |
| `arbiter` | Lit la configuration, répartit les hôtes entre les Schedulers, et remplace un Scheduler qui s'arrête |
| `scheduler` | Décide quoi vérifier et quand, calcule les états, trouve les causes, et décide qui alerter |
| `poller` | Exécute les contrôles |
| `reactionner` | Envoie les alertes et lance les gestionnaires d'événements |
| `receiver` | Reçoit les résultats et les commandes de l'extérieur : NSCA, HTTP, `nagios.cmd` |
| `broker` | Enregistre tout dans la base, et sert l'API, la Console web et Livestatus |

Les Pollers et les Reactionners viennent chercher leur travail auprès des Schedulers, et les Brokers viennent y chercher les résultats à enregistrer.

## Les mots utilisés ici

- **Contrôle** : une exécution d'une commande, qui donne un état (OK, WARNING, CRITICAL ou UNKNOWN), un message et des mesures.
- **Cause et impact** : quand un routeur tombe, les serveurs placés derrière deviennent injoignables. Le routeur est la cause. Les serveurs sont son impact, et ne déclenchent aucune alerte.
- **Realm** : un groupe d'hôtes surveillé par ses propres Schedulers et Pollers, par exemple un centre de données.
- **Réserve** (*spare*) : un processus qui attend, prêt à en remplacer un autre.

## Aide

Signalez un problème ou posez une question dans les [tickets GitHub](https://github.com/cepalle/fushinban/issues). Un assistant IA peut aussi travailler avec Fushinban, une fois les [skills](https://cepalle.github.io/fushinban/fr/skills/) installés.
