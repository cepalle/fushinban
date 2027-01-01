# Stockage

Fushinban garde les états, l'historique, les mesures, les comptes et les versions de la configuration dans la base de données de votre choix. Les anciennes données sont supprimées pour vous.

## Choisir la base

| Base | Adresse dans `FUSHINBAN_DATABASE_URL` | Version testée | Installation |
| --- | --- | --- | --- |
| PostgreSQL | `postgres://user:password@host:5432/fushinban` | 16 | Toutes |
| MySQL | `mysql://user:password@host:3306/fushinban` | 8.0 et 8.4 | Toutes |
| MariaDB | `mariadb://user:password@host:3306/fushinban` | 11.4 | Toutes |
| MongoDB | `mongodb://user:password@host:27017/fushinban?replicaSet=rs0` | 8.0, en replica set | Toutes |
| Oracle | `oracle://user:password@host:1521/service` | 23ai | Toutes |
| SQLite | `sqlite:/var/lib/fushinban/fushinban.db` | Intégrée | `all-in-one` seulement |

**Sans préférence, prenez PostgreSQL.** Les [chiffres de référence](./scaling.md#chiffres-de-référence) ont été mesurés avec elle. Prenez SQLite pour un serveur unique auquel vous ne voulez pas ajouter de base.

Les fonctions et les garanties sont les mêmes partout : une alerte n'est jamais envoyée deux fois, et les mêmes tests passent sur chaque base.

Redis, Memcached et CouchDB, qu'utilisaient certains modules de Shinken, sont refusées. Elles ne savent pas écrire plusieurs données d'un coup de façon à survivre à une panne, et une alerte pourrait alors partir deux fois.

## Préparer la base

Créez une base vide et son utilisateur, qui doit avoir le droit de créer des tables. Donnez ensuite l'adresse aux démons :

```bash
export FUSHINBAN_DATABASE_URL="postgres://fushinban:password@db.internal:5432/fushinban?sslmode=require"
```

Dans l'adresse, écrivez les caractères spéciaux du mot de passe comme dans une adresse web : `%40` pour `@`, `%2F` pour `/`.

| Base | Ce qu'il faut savoir |
| --- | --- |
| MySQL, MariaDB | Ajoutez `?tls=true` pour chiffrer. Gardez `innodb_flush_log_at_trx_commit=1`, la valeur par défaut : sinon, une coupure de courant pourrait effacer une alerte envoyée |
| MongoDB | Un replica set est obligatoire, même avec un seul membre. Ajoutez `&tls=true` pour chiffrer |
| Oracle | L'adresse nomme le service. L'utilisateur a besoin de `CREATE SESSION`, de `CREATE TABLE` et d'un quota sur son tablespace. Ajoutez `?SSL=true` pour chiffrer |
| SQLite | Le fichier est créé pour vous. Mettez-le sur un disque local, jamais sur un partage réseau |

Si la base a des réplicas, rendez-les synchrones. Après une bascule vers un réplica en retard, Fushinban pourrait oublier une alerte envoyée.

Les tables sont créées et mises à jour au démarrage. Pour le faire vous-même, mettez `FUSHINBAN_AUTO_MIGRATE=false` et lancez `fushinban migrate` avant chaque nouvelle version.

Avec PostgreSQL derrière PgBouncer en mode transaction, mettez `FUSHINBAN_DB_PGBOUNCER_TX_POOL=true`.

## Combien de temps les données sont gardées

| Données | Variable | Par défaut |
| --- | --- | --- |
| Mesures détaillées | `FUSHINBAN_RETENTION_PERFDATA_DAYS` | 7 jours |
| Mesures horaires | `FUSHINBAN_RETENTION_ROLLUP_DAYS` | 90 jours |
| Changements d'état | `FUSHINBAN_RETENTION_HISTORY_DAYS` | 90 jours |
| Alertes envoyées | `FUSHINBAN_RETENTION_NOTIFICATION_DAYS` | Comme les changements d'état |
| Commentaires expirés | `FUSHINBAN_RETENTION_COMMENTS_DAYS` | 90 jours |
| Journal d'audit | `FUSHINBAN_RETENTION_AUDIT_DAYS` | 365 jours |

Les graphiques de plus d'une journée utilisent les mesures horaires. Le nettoyage passe toutes les heures (`FUSHINBAN_RETENTION_INTERVAL`). Un administrateur peut voir les tailles avec `GET /api/v1/admin/maintenance/stats`, et lancer un nettoyage avec `POST /api/v1/admin/maintenance/prune`.

La [volumétrie](./scaling.md#disque) vous aide à estimer la place nécessaire.

## Sans base de données

Sans `FUSHINBAN_DATABASE_URL`, `all-in-one` garde tout en mémoire, pour un essai. Un redémarrage efface tout, et les durées sont plus courtes : un jour de mesures détaillées, et sept jours d'historique. Les variables `FUSHINBAN_MEMORY_MAX_*`, listées dans la [référence](./reference.md#mémoire-sans-base-de-données), limitent la mémoire utilisée.

## Sauvegarder

Sauvegardez deux choses :

- la base, avec son outil habituel, comme `pg_dump`, `mysqldump` ou `mongodump`. Pour SQLite, utilisez `sqlite3 fushinban.db ".backup copy.db"` plutôt que de copier le fichier ;
- le dossier de configuration, avec son sous-dossier `.fushinban`.

Pour changer de base (par exemple passer de SQLite à PostgreSQL, ou de MySQL à PostgreSQL), arrêtez les démons et copiez les données avec `fushinban db-copy` :

```bash
fushinban db-copy \
  --from sqlite:/var/lib/fushinban/fushinban.db \
  --to postgres://fushinban:password@db.example.com:5432/fushinban?sslmode=require
```

La commande transfère les comptes (mots de passe hachés et liaisons OIDC compris), les fichiers de configuration et révisions, les états courants, maintenances, acquittements, commentaires, réglages modifiés, l'historique, les notifications, le journal d'audit et les mesures. Ajoutez `--skip-history` ou `--skip-perfdata` pour aller plus vite, et `--force` uniquement pour fusionner dans une base déjà remplie.

## Sous le capot

- Avec PostgreSQL, les mesures sont rangées dans une partition par jour : une journée se supprime d'un coup, quelle que soit sa taille. Les états actuels sont dans des tables compactes, séparées des descriptions qui changent rarement.
- Avec les autres bases, chaque Broker garde aussi les états actuels en mémoire : comptez environ 1 Ko de plus par service.
- Ces bases partagent une seule écriture des règles. Une nouvelle base ne demande qu'un [petit adaptateur](https://github.com/cepalle/fushinban/blob/main/internal/store/docstore/engine.go), vérifié par une suite de tests déjà prête.
- Les longs messages qui se ressemblent sont compressés ensemble. `FUSHINBAN_OUTPUT_MUTUALIZATION=false` désactive cela.
- Les mises à jour des tables passent une à la fois, sous un verrou, et sont vérifiées par une somme de contrôle.
