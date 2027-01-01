# Intégrations

Branchez les outils que vous utilisez déjà : tableaux de bord qui lisent Livestatus, émetteurs de résultats passifs, scripts, et fichiers attendus par d'autres programmes.

## Livestatus

Thruk, NagVis et d'autres outils peuvent lire Fushinban comme si c'était Nagios. Le Broker, ou `all-in-one`, sert 18 tables.

| Accès | Réglage | Droits |
| --- | --- | --- |
| Socket Unix | `--livestatus-socket` | Tous, commandes comprises. Protégez le fichier |
| TCP | `--livestatus-addr`, par défaut `127.0.0.1:6557` | Ceux de `FUSHINBAN_LIVESTATUS_ROLE`, par défaut `viewer` |
| HTTP | `POST /api/v1/livestatus` | Ceux du compte |

- `viewer` lit les états et les messages, sans les secrets qu'ils peuvent contenir. Les commandes des contrôles et les variables personnalisées sont cachées. Cela suffit à NagVis.
- `operator` envoie aussi des commandes, comme un acquittement depuis Thruk.
- `admin` lit tout.

En TCP, tous ceux qui peuvent se connecter ont ce rôle. Fushinban refuse `operator` et `admin` sur le réseau sans liste de réseaux autorisés ni certificats clients.

```text
GET services
Columns: host_name description state plugin_output
Filter: state = 2
OutputFormat: json
```

- Pour écouter ailleurs que sur la boucle locale, listez les réseaux autorisés dans `FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS`, ou exigez des certificats clients avec `FUSHINBAN_LIVESTATUS_TLS_CA`.
- `AuthUser` limite la réponse à ce dont un contact s'occupe.
- `WaitTrigger`, `WaitCondition`, `StatsGroupBy` et les formats `json`, `python`, `python3`, `csv` et `wrapped_json` sont pris en charge.
- Une requête qui lirait trop de lignes est refusée : 100 000 pour un Broker qui peut utiliser 1 Gio, et plus en proportion. Si cela arrive, donnez plus de mémoire au Broker, ou ajoutez un filtre, par exemple sur un groupe. Voyez les [limites](./scaling.md#limites-connues).

## Résultats passifs

D'autres programmes peuvent envoyer des résultats au lieu d'être contrôlés. Le Receiver, ou `all-in-one`, les accepte de plusieurs façons :

| Moyen | Comment l'activer |
| --- | --- |
| API HTTP | Toujours actif : `POST /api/v1/passive` |
| `ws-arbiter` de Shinken | Toujours actif : `POST /push_check_result`, `POST /push_host_status` |
| NSCA v2 et v3 | `--nsca-addr`, par défaut `127.0.0.1:5667` |
| Fichier de commandes (`nagios.cmd`) | `--command-file /var/run/fushinban/nagios.cmd` |
| Dossier de résultats de Nagios 4 | `--check-result-path` |
| Traps SNMP v1, v2c et v3 | `--snmp-trap-addr` : voir [Traps SNMP](#traps-snmp) |

### NSCA

Définissez `FUSHINBAN_NSCA_PASSWORD`, et la même méthode que dans `send_nsca.cfg` avec `FUSHINBAN_NSCA_ENCRYPTION` :

| Valeur | Méthode |
| --- | --- |
| `0` | Aucune |
| `1` | XOR, la valeur par défaut avec un mot de passe. Elle masque, mais ne protège pas |
| `14`, `15`, `16` | Rijndael (AES). Prenez `14` avec `send_nsca` |

Pour écouter sur le réseau, utilisez TLS (`FUSHINBAN_NSCA_TLS_CERT` et `FUSHINBAN_NSCA_TLS_KEY`), ou acceptez le trafic en clair avec `FUSHINBAN_ALLOW_INSECURE_NSCA=true` et limitez les émetteurs avec `FUSHINBAN_NSCA_ALLOWED_CIDRS`.

### Traps SNMP

Un équipement peut signaler de lui-même qu'il s'est passé quelque chose. Choisissez où écouter, et qui croire :

```bash
FUSHINBAN_SNMP_TRAP_ADDR=:162
FUSHINBAN_SNMP_TRAP_COMMUNITY=my-community
FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS=10.0.0.0/8
```

Dites ensuite, dans la configuration, ce que chaque trap veut dire :

```cfg
define fushinban_snmptrap {
    snmptrap_name       link-down
    trap_oid            1.3.6.1.6.3.1.1.5.3
    service_description Network
    state               critical
    output              Port $1 is down
}
define fushinban_snmptrap {
    snmptrap_name       link-up
    trap_oid            1.3.6.1.6.3.1.1.5.4
    service_description Network
    state               ok
    output              Port $1 is up
}
```

| Directive | Sens |
| --- | --- |
| `trap_oid` | OID du trap. `1.3.6.1.4.1.9.*` couvre tout ce qui est en dessous, et `*` tous les traps. L'objet le plus précis l'emporte |
| `state` | `ok`, `warning`, `critical` ou `unknown`, ou bien `up` et `down` pour un hôte |
| `service_description` | Service qui reçoit le résultat, avec `passive_checks_enabled 1`. Sans elle, le résultat est celui de l'hôte |
| `host_name` | Hôte concerné. Sans elle, celui dont l'`address` est celle de l'équipement |
| `variable`, `variable_matches` | Seulement les traps dont une variable, donnée par sa position ou son OID, correspond à une expression régulière |
| `output` | Texte du résultat : `$1` est la première variable, `$*` toutes, `$O` l'OID et `$A` l'adresse de l'équipement |

- Un trap dont aucun objet ne parle est seulement compté. Le journal du Receiver le dit, une fois par minute au plus.
- Pour SNMPv3, `FUSHINBAN_SNMP_TRAP_USERS_FILE` nomme un fichier qui contient les lignes `createUser` de `snmptrapd.conf` : `createUser alice SHA256 "password" AES "password"`. Les versions 1 et 2c envoient leur communauté en clair : préférez la version 3 sur un réseau que vous ne maîtrisez pas.
- Les demandes « inform » reçoivent une réponse en version 2c. La version 3 n'accepte que les traps.
- Les traps se perdent quand le réseau tombe. Gardez un contrôle régulier pour ce qui compte, ou utilisez `check_freshness`.

## Commandes externes

172 commandes externes sont prises en charge : acquitter, planifier une maintenance, forcer un contrôle, envoyer un résultat, etc. Envoyez-les au fichier de commandes, par Livestatus, ou avec l'API :

```bash
curl -X POST https://monitoring.example.com/api/v1/commands/raw \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;admin;Looking into it"}'
```

Acquitter un objet qui n'a pas de problème est refusé.

## Pages de Nagios

Les pages web de Nagios répondent sous `/nagios/`, aux adresses que vos liens, vos tableaux de bord et vos scripts utilisent déjà : `status.cgi`, `extinfo.cgi`, `cmd.cgi`, `tac.cgi`, `avail.cgi`, `trends.cgi`, `histogram.cgi`, `history.cgi`, `summary.cgi`, `notifications.cgi`, `showlog.cgi`, `outages.cgi`, `config.cgi`, `statusmap.cgi`, `statuswml.cgi` et `statuswrl.cgi`. Elles prennent les mêmes paramètres, avec les exports CSV, XML et JSON, et donnent les mêmes classes à leur HTML.

```bash
curl -u alice "https://monitoring.example.com/nagios/cgi-bin/avail.cgi?host=all&timeperiod=lastmonth&csvoutput"
```

Un navigateur utilise la session de l'interface web, ou demande le nom d'utilisateur et le mot de passe. Un outil les envoie avec chaque requête.

Le `cgi.cfg` placé à côté de votre configuration est lu, puis relu quand il change. `--cgi-config-file` sur le Broker, ou `FUSHINBAN_CGI_CONFIG_FILE`, en désigne un autre :

| Directive | Effet |
| --- | --- |
| `authorized_for_*`, `authorized_contactgroup_for_*` | Droits en plus de ceux du [rôle](./security.md#comptes-et-rôles), pour ces pages seulement. `*` désigne toute personne connectée |
| `authorized_for_read_only` | Retire les commandes |
| `refresh_rate`, `result_limit`, `tac_cgi_hard_only`, `navbar_search_*` | Comme dans Nagios |
| `default_statusmap_layout`, `default_statuswrl_layout`, `statusmap_background_image`, `statuswrl_include` | Les cartes |
| `ack_no_sticky`, `ack_no_send`, `action_url_target`, `notes_url_target`, `*_sound`, `escape_html_tags` | Les formulaires, les liens et les sons |
| `enable_splunk_integration`, `splunk_url` | Liens vers Splunk |
| `physical_html_path` | Vos logos, feuilles de style et fichiers `ssi`. Une image au format GD2 est remplacée par le PNG du même nom |

- Les pages demandent toujours qui vous êtes : `use_authentication=0` et `default_user_name` n'ont pas d'effet.
- `cmd.cgi` n'envoie une commande que si son formulaire est posté, jamais depuis un lien.
- Les programmes en `.cgi` du dossier `ssi` ne tournent pas, et les scripts écrits dans une page sont bloqués.
- Ce qu'une page montre a cinq secondes au plus, et le cache est invalidé immédiatement après une commande.

## Interfaces de Nagios 4

| Interface | Adresse |
| --- | --- |
| CGI JSON | `/cgi-bin/statusjson.cgi`, `/cgi-bin/objectjson.cgi`, `/cgi-bin/archivejson.cgi`, aussi sous `/nagios`. `?query=help` décrit les requêtes et leurs options |
| Query Handler | `--query-socket`, avec `@echo`, `@help`, `@core`, `@wproc` et `@nerd` |

Sur le Query Handler, `@nerd subscribe servicechecks` donne chaque contrôle dès qu'il finit ; `hostchecks` et `opathchecks` existent aussi. Un worker de Nagios peut s'inscrire avec `@wproc register` : il exécute alors des contrôles qui lancent un programme, pour le Poller du même processus. Avec des démons séparés, donnez au Poller son propre `--query-socket`. Un worker qui nomme ses `plugin` ne reçoit que ceux-là.

Les fichiers que `nagios.cfg` désigne peuvent aussi être [utilisés comme le fait Nagios](./compatibility.md#fichiers-de-nagioscfg).

## Fichiers pour d'autres outils

Des modules du Broker écrivent les fichiers que Nagios et Shinken écrivaient :

| Module | Fichier |
| --- | --- |
| `status-dat` | `status.dat` |
| `retention-dat` | `retention.dat` |
| `objects-cache` | `objects.cache` |
| `nagios-log`, `simple-log` | `nagios.log`, avec sa rotation |
| `perfdata-file`, `service-perfdata`, `host-perfdata` | Données de performance, par exemple pour PNP4Nagios |
| `syslog` | Événements envoyés à syslog |
| `json-file` | Événements, un objet JSON par ligne. Son chemin est `--json-file-path` |
| `audit-log` | Événements, dans le journal du Broker |

```bash
fushinban broker \
  --modules status-dat,nagios-log \
  --module-config status-dat.path=/var/lib/fushinban/status.dat \
  --module-config status-dat.interval=5s \
  --module-config nagios-log.path=/var/log/fushinban/nagios.log
```

`status-dat` et `retention-dat` écrivent toutes les 10 secondes, sauf si `interval` dit autre chose. Les variables sont `FUSHINBAN_BROKER_MODULES` et `FUSHINBAN_BROKER_MODULE_CONFIGS`.

Pour écrire `objects.cache` une seule fois, sans Broker :

```bash
fushinban objects-cache --config-dir /etc/fushinban --output /tmp/objects.cache
```

## Graphite et InfluxDB

Deux modules du Broker envoient chaque mesure à une base de séries temporelles, en plus des graphiques intégrés :

```bash
fushinban broker \
  --modules graphite,influxdb \
  --module-config graphite.addr=graphite.example.com:2003 \
  --module-config influxdb.url=https://influxdb.example.com:8086 \
  --module-config influxdb.org=ops \
  --module-config influxdb.bucket=fushinban \
  --module-config influxdb.token_file=/run/secrets/influxdb-token
```

| Réglage | Sens |
| --- | --- |
| `graphite.addr` | Adresse de Carbon. Le port est `2003` si vous n'en donnez pas |
| `graphite.network` | `tcp` (par défaut) ou `udp` |
| `graphite.prefix` | Texte placé devant chaque chemin. Les chemins sont `prefix.host.service.metric`, avec `__HOST__` comme service pour les contrôles d'hôtes |
| `graphite.thresholds` | `true` envoie aussi les seuils : `metric_warn`, `metric_crit`, `metric_min` et `metric_max` |
| `influxdb.url` | Adresse d'InfluxDB, `http://127.0.0.1:8086` par défaut |
| `influxdb.bucket`, `influxdb.org`, `influxdb.token` | Pour InfluxDB 2 et 3 |
| `influxdb.database`, `influxdb.username`, `influxdb.password`, `influxdb.retention_policy` | Pour InfluxDB 1, VictoriaMetrics et d'autres |
| `influxdb.measurement` | Nom de la mesure, `perfdata` par défaut |
| `graphite.timeout`, `influxdb.timeout` | Attente maximale d'une réponse, `5s` par défaut |

`token_file` et `password_file` lisent le secret dans un fichier. Quand le serveur ne répond pas, les mesures attendent en mémoire et partent dès son retour ; les plus anciennes sont abandonnées si cela dure trop. Les contrôles et les alertes ne l'attendent jamais.

## Prometheus

L'API sert `/metrics` : états des hôtes et des services, santé du cluster, et activité. Les [métriques à surveiller](./high-availability.md#surveiller-fushinban) sont listées avec la haute disponibilité.

## API REST

Tout ce que fait la Console web passe par l'API, décrite dans [openapi.yaml](https://cepalle.github.io/fushinban/downloads/raw/openapi.yaml). Voyez la [référence](./reference.md#api).
