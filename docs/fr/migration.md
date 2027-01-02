# Migrer

Quittez Nagios 3/4 ou Shinken 2.x sans toucher à l'installation d'origine. Elle continue de tourner jusqu'à ce que vous décidiez de basculer, et vous pouvez y revenir à tout moment.

## Choisir votre parcours de migration

| Origine | Chargé directement | Conversion automatique | Points d'attention | Commencer ici |
| --- | --- | --- | --- | --- |
| Nagios 3 / 4 | `nagios.cfg`, objets, modèles, macros, `cgi.cfg`, `nagios.cmd` | Plugins courants en `builtin://`, durées explicites | Autorisez vos plugins (`--plugin-dir`) ; les `broker_module` C passent par Livestatus / fichiers | [Essayez d'abord vos fichiers](#essayez-dabord-vos-fichiers) |
| Shinken 2.x (Python) | `shinken.cfg`, realms, `bp_rule`, modulations, `duplicate_foreach`, `business_impact` | `criticity` en `business_impact`, intervalles, plugins | Réécrivez les `triggers.d` Python en [triggers](./extend.md#triggers) ; exportez `pickle-retention-file` en `retention.dat` | [Les étapes](#les-étapes) |
| Centreon / Icinga 1 | Fichiers `.cfg` au format Nagios, `keep_unknown_macros` | Identique à Nagios 3/4 via `migrate-config` | Exportez d'abord les `.cfg` d'objets depuis Centreon/Icinga ; les fichiers DSL Icinga 2 ne sont pas lus | [Essayez d'abord vos fichiers](#essayez-dabord-vos-fichiers) |
| Shinken-Go | La base et le journal des alertes envoyées restent intacts | `migrate-config` renomme les directives `fushinban_*` | Arrêtez Shinken-Go partout d'abord ; renommez `SHINKEN_*` en `FUSHINBAN_*` | [Venir de Shinken-Go](#venir-de-shinken-go) |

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

Une petite configuration peut aussi être convertie dans la Console web, sur la page *Configuration*.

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

### Liste de vérification avant et après bascule

- [ ] Sauvegarde datée de la configuration, des états, journaux, mesures et plugins conservée hors serveur avec sommes de contrôle.
- [ ] `fushinban check-config -s --config-dir /etc/fushinban` renvoie zéro erreur et les mêmes compteurs d'hôtes, services, contacts, commandes et intervalles.
- [ ] États, acquittements, maintenances, historique et mesures importés avec `fushinban import-legacy-data` et vérifiés dans la Console web.
- [ ] Essai côte à côte terminé avec `builtin://notify_log` ; les problèmes racines ouverts concordent avec l'ancien moteur.
- [ ] Notifications coupées sur l'ancien moteur avant d'activer les vraies commandes de notification dans Fushinban.
- [ ] Émetteurs NSCA, cibles traps SNMP, clients Livestatus (Thruk/NagVis) et webhooks redirigés et vérifiés.
- [ ] Plan de retour arrière prêt : arrêter Fushinban, réactiver les notifications et relancer l'ancien service intact ; garder les anciens fichiers 30 jours.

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

Fushinban est le nouveau nom de Shinken-Go. Votre base et la trace des alertes déjà envoyées sont gardées. Le reste est à renommer : un nom de Shinken ou de Nagios n'est plus accepté que pour ce que Shinken ou Nagios en font.

1. Arrêtez Shinken-Go sur **tous** les serveurs. Les rôles des deux versions se refusent, et deux moteurs à la fois enverraient tous deux les alertes.
2. Renommez les variables. Fushinban nomme au démarrage celles qui restent, et ne démarre pas si celle de la base ou du dossier d'état en fait partie.
3. Convertissez la configuration, et vérifiez-la. `migrate-config` renomme les directives ci-dessous ; `check-config` nomme celles qui restent.
4. Démarrez Fushinban.

```bash
fushinban migrate-config --from /etc/shinken --to /etc/fushinban --convert-plugins=false --target-mode=cluster
fushinban check-config --config-dir /etc/fushinban
```

Si vous gardez plutôt le même dossier, renommez les directives à la main, avec l'aide de `check-config`.

| Ce qui change | Avant | Maintenant | Si vous ne changez rien |
| --- | --- | --- | --- |
| Variables | `SHINKEN_*` | `FUSHINBAN_*` | Les anciens noms ne sont pas lus |
| Binaire | `shinken` | `fushinban` | Changez vos scripts et vos unités |
| Images | `ghcr.io/cepalle/shinken-go` | `ghcr.io/cepalle/fushinban` | Les anciennes images n'ont plus de nouvelle version |
| Métriques | `shinken_*` | `fushinban_*` | Changez vos tableaux de bord et vos alertes |
| Signature des webhooks | `X-Shinken-Signature-256` | `X-Fushinban-Signature-256` | Changez les récepteurs qui la vérifient |
| En-têtes entre les rôles | `X-Shinken-*` | `X-Fushinban-*` | Mettez à jour tous les serveurs ensemble |
| Dossier d'état, dans celui de la configuration | `.shinken` | `.fushinban` | L'ancien sert quand il existe |
| Mot de passe de démonstration | `shinken-admin` | `fushinban-admin` | Les deux sont refusés hors de `--dev-mode` |
| Objet des mails, nom dans syslog | `Shinken` | `Fushinban` | Changez les filtres qui le cherchent |

Directives et objets que ni Nagios ni Shinken n'ont :

| Avant | Maintenant |
| --- | --- |
| `sla_target`, `sla_window`, `sla_period`, `sla_warning_margin`, `check_timeout`, `triggers` | Les mêmes, après [`fushinban_`](./compatibility.md#noms-propres-à-fushinban) |
| `check_interval`, `retry_interval`, `max_check_attempts` d'un `checkmodulation` | Les mêmes, après `fushinban_` |
| `critical_is_warning`, `exit_codes_translate` d'un `resultmodulation` | Les mêmes, après `fushinban_` |
| `matches_*`, `host_pattern`, `host_template`, `add_host_groups`, `add_services` d'un `discoveryrule` | Les mêmes, après `fushinban_` |
| `define trigger`, `define snmptrap`, `define source` | `define fushinban_trigger`, `define fushinban_snmptrap`, `define fushinban_source` |
| `bp_rule ...` | `check_command bp_rule!...` |
| `check_modulations`, `result_modulations`, `macro_modulations`, `criticity_modulations` | `checkmodulations`, `resultmodulations`, `macromodulations`, `business_impact_modulations` |
| `contactgroups`, sauf sur un contact | `contact_groups` |
| `hostgroup_name` sur un hôte | `hostgroups` |
| `stalk_on`, `obsess_over`, `process_performance_data` sur un objet | `stalking_options`, `obsess_over_host` ou `obsess_over_service`, `process_perf_data` |
| `businessimpactmodulation_name` | `business_impact_modulation_name` |
| `poller_tag`, `reactionner_tag` d'un démon | `poller_tags`, `reactionner_tags` |
| `realm` sur un service | Rien : un service est dans le realm de son hôte |
| `$HOSTVALUE$`, `$SERVICEVALUE$`, `$HOSTLASTCHECK$`, `$SERVICELASTCHECK$` | `$HOSTIMPORTANCE$`, `$SERVICEIMPORTANCE$`, `$LASTHOSTCHECK$`, `$LASTSERVICECHECK$` |
| `$LASTHOSTHARDSTATE$`, `$LASTSERVICEHARDSTATE$`, et avec `ID` | Rien |

Chacun doit se reconnecter à la Console web, une fois. Ce qui contient des données garde son nom : le préfixe `shinken_` des tables, et les volumes de Docker Compose.

**systemd.** Vos unités marchent encore avec le nouveau binaire : changez le chemin dans `ExecStart` et le nom des variables, et gardez les dossiers. Pour prendre plutôt les unités de Fushinban, arrêtez et désactivez d'abord l'ancienne, puis déplacez `/etc/shinken` vers `/etc/fushinban` et `/var/lib/shinken` vers `/var/lib/fushinban`, et donnez-les à l'utilisateur `fushinban`.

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
