# Fushinban

[![CI](https://github.com/cepalle/fushinban/actions/workflows/ci.yml/badge.svg)](https://github.com/cepalle/fushinban/actions/workflows/ci.yml)
[![Releases](https://img.shields.io/github/v/release/cepalle/fushinban?include_prereleases&display_name=tag&label=Release)](https://github.com/cepalle/fushinban/releases)
[![Statut : Bêta](https://img.shields.io/badge/Statut-B%C3%AAta%20%28En%20d%C3%A9veloppement%29-orange.svg)](https://github.com/cepalle/fushinban/releases)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](./LICENSE)

[English version](./README.md) · [Site web](https://cepalle.github.io/fushinban/fr/) · [Documentation](https://cepalle.github.io/fushinban/fr/docs/) · [Skills IA](https://cepalle.github.io/fushinban/fr/skills/)

> [!WARNING]
> **En cours de développement (Bêta).** Fushinban est actuellement en développement actif et publié sous forme de pré-releases `v1.0.0-beta.x`. Les fonctionnalités, API et schémas de base de données peuvent encore évoluer avant la `v1.0.0`. Testez-le en parallèle de votre supervision actuelle avant toute mise en production.

**Gardez votre configuration Nagios. Changez le moteur.** Fushinban charge les fichiers de Nagios 3/4 et de Shinken 2.x tels quels, montre la cause d'une panne avant ses conséquences, et continue de surveiller quand un serveur tombe.

Anciennement Shinken-Go : [ce qui change pour vous](https://cepalle.github.io/fushinban/fr/docs/migration/#venir-de-shinken-go).

<picture>
  <source media="(prefers-color-scheme: light)" srcset="./site/src/assets/console/problems-light.webp" />
  <img src="./site/src/assets/console/problems-dark.webp" alt="Page des problèmes de la Console web : une ligne par cause, avec les hôtes et services touchés en dessous" />
</picture>

## Volumétrie visée

**250 000 services dans un cluster, contrôlés toutes les 5 minutes, ou 100 000 contrôlés chaque minute.** Au-delà, ajoutez des Schedulers. Voir [les limites et comment dimensionner une installation](https://cepalle.github.io/fushinban/fr/docs/scaling/).

## Ce que vous obtenez

- **Compatibilité** : modèles, groupes, plages horaires, macros, plugins Nagios, 165 commandes externes, Livestatus, NSCA et NRPE. Voir [ce qui est pris en charge et ce qui ne l'est pas](https://cepalle.github.io/fushinban/fr/docs/compatibility/).
- **Un seul binaire** pour Linux, Windows et macOS, avec PostgreSQL, MySQL, MariaDB, MongoDB, Oracle ou SQLite. Il fait tout tourner sur un serveur, ou un rôle par serveur.
- **Haute disponibilité** : les contrôles continuent quand un Arbiter, un Scheduler ou la base s'arrête, et une alerte n'est jamais envoyée deux fois.
- **Une Console web** avec causes, impacts, courbes, rapports, et un éditeur de configuration qui valide et sait revenir en arrière.
- **Des contrôles intégrés**, 15 packs de surveillance, découverte du réseau, connexion unique, HTTPS et TLS mutuel.

## L'essayer

```bash
git clone https://github.com/cepalle/fushinban.git
cd fushinban
docker compose up -d --build
```

Ouvrez <http://localhost:8085> et connectez-vous avec `admin` et `fushinban-admin`. Pour la production, voir [binaires, systemd et Kubernetes](https://cepalle.github.io/fushinban/fr/docs/install/).

Pour voir comment Fushinban lit vos propres fichiers, sans les modifier :

```bash
fushinban check-config -s --config-dir /etc/nagios
```

## Documentation

| | |
| --- | --- |
| Commencer | [Installer](./docs/fr/install.md) · [Migrer depuis Nagios ou Shinken](./docs/fr/migration.md) · [Compatibilité](./docs/fr/compatibility.md) |
| Utiliser | [Configurer](./docs/fr/configuration.md) · [Contrôles](./docs/fr/checks.md) · [Étendre](./docs/fr/extend.md) · [Intégrations](./docs/fr/integrations.md) |
| Exploiter | [Haute disponibilité](./docs/fr/high-availability.md) · [Volumétrie](./docs/fr/scaling.md) · [Stockage](./docs/fr/storage.md) · [Sécurité](./docs/fr/security.md) |
| Consulter | [Commandes, API et variables](./docs/fr/reference.md) |

Elle est aussi [sur le site](https://cepalle.github.io/fushinban/fr/docs/), avec un champ de recherche.

Les **skills IA** apprennent à un assistant à configurer, étendre, migrer, exploiter et sécuriser Fushinban. [Téléchargez-les](https://cepalle.github.io/fushinban/fr/skills/), ou lisez-les dans [.agents/plugins/fushinban](./.agents/plugins/fushinban).

## Licence

[GNU AGPL v3.0 ou ultérieure](./LICENSE).
