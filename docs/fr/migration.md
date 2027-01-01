# Migrer

Quittez Nagios 3/4 ou Shinken 2.x sans toucher à l'installation d'origine. Elle continue de tourner jusqu'à ce que vous décidiez de basculer, et vous pouvez y revenir à tout moment.

## Essayez d'abord vos fichiers

Lancez `check-config` sur votre dossier actuel. La commande lit les fichiers et n'écrit rien :

```bash
fushinban check-config -s --config-dir /etc/nagios
```

Le nombre d'hôtes et de services doit être celui que vous attendez. Les erreurs et les avertissements citent les lignes à regarder. Ce qui est pris en charge est listé dans [compatibilité](./compatibility.md).

Ne lancez jamais `all-in-one` ni `arbiter` sur le dossier d'origine : ils y écrivent. Utilisez une copie, ou le dossier converti.

## Les intervalles

Nagios compte `check_interval 5` en minutes. Fushinban fait de même quand il reconnaît des fichiers écrits pour Nagios ou Shinken : un fichier principal nommé `nagios.cfg`, un `define module`, ou des réglages comme `modules_dir`. Un avertissement le signale alors. Pour lever le doute, ajoutez cette ligne au fichier principal :

```cfg
interval_length=60
```

Sans cette ligne, et quand rien n'indique d'où viennent les fichiers, un nombre sans unité compte en secondes, avec un avertissement aussi. `check-config -s` affiche les intervalles obtenus. `migrate-config` s'en occupe pour vous, et écrit `5m`.

## Les étapes

### 1. Sauvegarder

Gardez une copie datée de la configuration, des états, des journaux et des mesures, et travaillez sur cette copie.

```bash
BACKUP="/var/backups/fushinban-migration-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -p "$BACKUP"
cp -Rp /etc/nagios "$BACKUP/config"
cp -Rp /var/lib/nagios "$BACKUP/state"
cp -Rp /var/log/nagios "$BACKUP/logs"
```

Les dossiers changent d'un système à l'autre. Une installation de Shinken a souvent `/etc/shinken`, `/var/lib/shinken` et `/var/log/shinken`.

### 2. Convertir

La conversion est facultative, mais elle donne des fichiers plus propres et remplace les plugins courants par des contrôles intégrés.

```bash
fushinban migrate-config --from "$BACKUP/config" --dry-run
fushinban migrate-config --from "$BACKUP/config" --to /etc/fushinban
fushinban check-config -s --config-dir /etc/fushinban
```

Comparez le nombre d'hôtes, de services, de contacts et de commandes avec la première validation : ils doivent être identiques. Ajoutez `--convert-plugins=false` pour garder vos commandes de plugins, et `--target-mode=cluster` pour garder les définitions des démons.

Une petite configuration peut aussi être convertie dans la Console web, sur la page *Config & Validator*.

### 3. Importer le passé

Les états, acquittements, maintenances, commentaires, l'historique des alertes et les mesures vont dans la nouvelle base. Faites-le avant le premier démarrage, pour que les Schedulers les trouvent.

```bash
export FUSHINBAN_DATABASE_URL="postgres://fushinban:password@db.internal:5432/fushinban?sslmode=require"
fushinban migrate
fushinban import-legacy-data \
  --retention-file "$BACKUP/state/retention.dat" \
  --log-files "$BACKUP/logs/nagios.log,$BACKUP/logs/archives" \
  --perfdata-files "$BACKUP/state/perfdata" \
  --dry-run
```

`--dry-run` compte sans écrire. Relancez la même commande sans cette option pour importer. Importer deux fois ne crée pas de doublons.

| Source | Option | Ce qui est importé |
| --- | --- | --- |
| `retention.dat`, `status.dat` | `--retention-file` | États, acquittements, maintenances, commentaires |
| `nagios.log`, `shinken.log` et archives | `--log-files` | Historique des alertes et des notifications |
| Fichiers de données de performance | `--perfdata-files` | Mesures |
| Graphite Whisper (`.wsp`) | `--whisper-files` | Mesures |
| RRDtool, exporté avec `rrdtool dump` | `--rrd-xml-files` | Mesures |

Le format `pickle-retention-file` de Shinken ne peut pas être lu. Exportez les états vers `retention.dat` ou `status.dat` pendant que l'ancienne installation tourne encore.

Donnez l'adresse de la base dans `FUSHINBAN_DATABASE_URL` plutôt que sur la ligne de commande, où les autres utilisateurs du serveur pourraient lire le mot de passe.

### 4. Faire tourner les deux côte à côte

Démarrez Fushinban sur le nouveau dossier, avec `builtin://notify_log` comme commande de notification : les alertes vont dans le journal au lieu d'être envoyées. Les deux installations ne se connaissent pas, donc chacune enverrait toutes les alertes.

Comparez pendant quelques jours : nombre d'hôtes et de services, problèmes ouverts, acquittements, maintenances.

### 5. Basculer

1. Arrêtez les notifications de l'ancienne installation.
2. Mettez les vraies commandes de notification dans Fushinban, et rechargez.
3. Dirigez les émetteurs NSCA et les clients Livestatus vers la nouvelle adresse.
4. Arrêtez l'ancienne installation. Gardez ses fichiers un mois.

Pour revenir en arrière, arrêtez Fushinban et relancez l'ancien service : rien n'y a été changé.

## Ce que change la conversion

| Avant | Après |
| --- | --- |
| `check_http`, `check_tcp`, `check_dns`, `check_smtp`, `check_ssh`, `check_snmp`, `check_nrpe`, `check_dummy` | Le contrôle intégré du même nom |
| `check_ping`, `check_icmp` | `builtin://check_icmp` |
| `check_http -C`, `check_ssl_cert` | `builtin://check_tls` |
| `check_http -k "Header: value"` | `--header`, car `-k` signifie ici « ignorer le certificat » |
| Alertes envoyées avec `mail` ou `sendmail` | `builtin://notify_smtp` |
| Vos propres plugins | Conservés, avec un rappel pour les [autoriser](./checks.md#vos-propres-plugins) |
| `normal_check_interval`, `retry_check_interval` | `check_interval`, `retry_interval`, en durées explicites |
| `criticity` | `business_impact` |
| `check_command bp_rule!...` | `bp_rule` |
| `resource_file` | Macros `$USERn$` dans `shinken.cfg` |

## Ce qui remplace les modules de Shinken

| Module | Remplacement |
| --- | --- |
| `livestatus` | [Livestatus](./integrations.md#livestatus), intégré |
| `webui`, `webui2` | La Console web |
| `pickle-retention-file`, `mongodb`, `sqlitedb`, `ndodb-mysql`, `ndodb-oracle`, `merlindb` | La [base de données](./storage.md#choisir-la-base) : PostgreSQL, MySQL, MariaDB, MongoDB, Oracle ou SQLite. Ses tables sont nouvelles : `fushinban migrate` les crée |
| `redis-retention`, `memcache-retention`, `couchdb` | Une de ces bases : [pourquoi](./storage.md#choisir-la-base) |
| `nsca`, `named-pipe`, `ws-arbiter` | Les [résultats passifs](./integrations.md#résultats-passifs) |
| `graphite`, `influxdb` | [Modules du Broker](./integrations.md#graphite-et-influxdb) du même nom |
| `npcdmod`, `pnp` | Graphiques intégrés, `/metrics`, et [fichiers de données de performance](./integrations.md#fichiers-pour-dautres-outils) |
| `status-dat`, `objects-cache`, `retention-dat`, `nagios-log`, `simple-log`, `syslog` | [Modules du Broker](./integrations.md#fichiers-pour-dautres-outils) du même nom |
| `auth-htpasswd` | `--htpasswd-file` |
| `ldap`, `active-directory-ui`, `auth-cfg-password` | Comptes locaux, ou [connexion unique](./security.md#connexion-unique) |
| `triggers.d` en Python | [Triggers](./extend.md#triggers), à réécrire à la main |

## Les scripts

`zero-loss-migrate.sh` (Linux et macOS) et `zero-loss-migrate.ps1` (Windows) enchaînent les étapes 1 à 3, et s'arrêtent si un nombre diffère. Ils sont fournis avec le [skill de migration](https://cepalle.github.io/fushinban/fr/skills/).

## Venir de Shinken-Go

Fushinban est le nouveau nom de Shinken-Go. Vos fichiers de configuration, votre base et la trace des alertes déjà envoyées continuent de servir tels quels. Les rôles des deux noms travaillent ensemble : vous pouvez mettre à jour un serveur à la fois.

| Ce qui change | Avant | Maintenant | Si vous ne changez rien |
| --- | --- | --- | --- |
| Variables | `SHINKEN_*` | `FUSHINBAN_*` | Les anciens noms marchent, avec un avertissement au démarrage |
| Binaire | `shinken` | `fushinban` | Changez vos scripts et vos unités |
| Images | `ghcr.io/cepalle/shinken-go` | `ghcr.io/cepalle/fushinban` | Les anciennes images n'ont plus de nouvelle version |
| Métriques | `shinken_*` | `fushinban_*` | Les deux sont publiées |
| Signature des webhooks | `X-Shinken-Signature-256` | `X-Fushinban-Signature-256` | Les deux sont envoyées |
| Dossier d'état, dans celui de la configuration | `.shinken` | `.fushinban` | L'ancien sert quand il existe |
| Mot de passe de démonstration | `shinken-admin` | `fushinban-admin` | Les deux sont refusés hors de `--dev-mode` |
| Objet des mails, nom dans syslog | `Shinken` | `Fushinban` | Changez les filtres qui le cherchent |

Chacun doit se reconnecter à la Console web, une fois.

**systemd.** Vos unités marchent encore avec le nouveau binaire : changez le chemin dans `ExecStart`, et gardez les dossiers. Pour prendre plutôt les unités de Fushinban, arrêtez et désactivez d'abord l'ancienne, puis déplacez `/etc/shinken` vers `/etc/fushinban` et `/var/lib/shinken` vers `/var/lib/fushinban`, et donnez-les à l'utilisateur `fushinban`.

**Docker Compose.** Arrêtez les anciens conteneurs avant de mettre à jour les fichiers : l'ancien moteur et le nouveau enverraient tous deux les alertes. Les volumes restent. Gardez le même dossier, ou donnez son ancien nom à `COMPOSE_PROJECT_NAME`, car Compose nomme les volumes d'après lui.

```bash
docker compose --profile cluster down
git pull
docker compose up -d --build --remove-orphans
```

**Kubernetes.** Gardez l'ancien nom des ressources. Sans lui, le chart en crée de nouvelles, avec une base vide. Les fichiers que vous montez sous `/etc/shinken` vont sous `/etc/fushinban`.

```bash
helm upgrade my-release oci://ghcr.io/cepalle/fushinban/charts/fushinban --reset-then-reuse-values \
  --set nameOverride=shinken-go
```
