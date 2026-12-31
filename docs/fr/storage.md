# Stockage

Shinken-Go garde les états, l'historique, les mesures, les comptes et les versions de la configuration dans PostgreSQL. Les anciennes données sont supprimées pour vous.

## Préparer la base

Les tests utilisent PostgreSQL 16. Créez une base et son utilisateur, puis donnez l'adresse aux démons :

```bash
export SHINKEN_DATABASE_URL="postgres://shinken:password@db.internal:5432/shinken?sslmode=require"
```

Les tables sont créées et mises à jour au démarrage. Pour le faire vous-même, mettez `SHINKEN_AUTO_MIGRATE=false` et lancez `shinken migrate` avant chaque nouvelle version.

Derrière PgBouncer en mode transaction, mettez `SHINKEN_DB_PGBOUNCER_TX_POOL=true`.

## Combien de temps les données sont gardées

| Données | Variable | Par défaut |
| --- | --- | --- |
| Mesures détaillées | `SHINKEN_RETENTION_PERFDATA_DAYS` | 7 jours |
| Mesures horaires | `SHINKEN_RETENTION_ROLLUP_DAYS` | 90 jours |
| Changements d'état | `SHINKEN_RETENTION_HISTORY_DAYS` | 90 jours |
| Alertes envoyées | `SHINKEN_RETENTION_NOTIFICATION_DAYS` | Comme les changements d'état |
| Commentaires expirés | `SHINKEN_RETENTION_COMMENTS_DAYS` | 90 jours |
| Journal d'audit | `SHINKEN_RETENTION_AUDIT_DAYS` | 365 jours |

Les graphiques de plus d'une journée utilisent les mesures horaires. Le nettoyage passe toutes les heures (`SHINKEN_RETENTION_INTERVAL`). Un administrateur peut voir les tailles avec `GET /api/v1/admin/maintenance/stats`, et lancer un nettoyage avec `POST /api/v1/admin/maintenance/prune`.

La [volumétrie](./scaling.md#disque) vous aide à estimer la place nécessaire.

## Sans base de données

Sans `SHINKEN_DATABASE_URL`, `all-in-one` garde tout en mémoire, pour un essai. Un redémarrage efface tout, et les durées sont plus courtes : un jour de mesures détaillées, et sept jours d'historique. Les variables `SHINKEN_MEMORY_MAX_*`, listées dans la [référence](./reference.md#mémoire-sans-base-de-données), limitent la mémoire utilisée.

## Sauvegarder

Sauvegardez deux choses :

- la base PostgreSQL, avec `pg_dump` ou votre outil habituel ;
- le dossier de configuration, avec son sous-dossier `.shinken`.

## Sous le capot

- Les mesures sont rangées dans une partition par jour : une journée se supprime d'un coup, quelle que soit sa taille.
- Les états actuels sont dans des tables compactes, séparées des descriptions qui changent rarement.
- Les longs messages qui se ressemblent sont compressés ensemble. `SHINKEN_OUTPUT_MUTUALIZATION=false` désactive cela.
- Les mises à jour des tables passent une à la fois, sous un verrou, et sont vérifiées par une somme de contrôle.
