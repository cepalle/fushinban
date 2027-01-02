# Compatibilité

Ce que Fushinban comprend de Nagios 3/4 et de Shinken 2.x. Les deux sortes de configuration sont testées à chaque modification.

`fushinban check-config` vous dit, pour vos propres fichiers, quelles directives n'ont aucun effet.

## Fichiers et objets

| Domaine | Pris en charge |
| --- | --- |
| Fichiers principaux | `nagios.cfg`, `shinken.cfg`, `objects.cache`, plusieurs `resource_file=`, `cfg_dir=` avec ses sous-dossiers |
| Syntaxe | Lignes prolongées par `\`, accolade à la ligne suivante, `interval_length` |
| Modèles | `register 0`, `use a,b`, `+` pour ajouter, `null` pour annuler |
| Groupes | `hostgroup_members`, `servicegroup_members`, `contactgroup_members`, sur plusieurs niveaux |
| Motifs | `web-*`, `db-?`, `!staging-*`, et expressions régulières avec `use_regexp_matching` ou `use_true_regexp_matching` |
| Services sur des modèles | `host_name` avec le nom d'un modèle d'hôte, `duplicate_foreach` |
| Plages horaires | Dates exactes, intervalles de dates, jours du mois, `monday 1`, `friday -1 november`, pas `/ N`, `exclude`, `use_timezone` |
| Contacts | `pager`, `address1` à `address6`, `notificationway`, `minimum_importance` |
| Notes et liens | `notes`, `notes_url`, `action_url`, `icon_image` sur les hôtes, services et groupes |

## Noms propres à Fushinban

Une directive garde le nom que Nagios ou Shinken lui a donné. Ce que seul Fushinban sait faire porte un nom qui commence par `fushinban_` : vous voyez tout de suite ce qu'un autre programme ne comprendrait pas.

| Écrit dans | Nom | Usage |
| --- | --- | --- |
| Hôtes et services | `fushinban_sla_target` | Disponibilité à atteindre, en pourcentage : `99.9`. Crée un service `SLA`, qui alerte en dessous |
| | `fushinban_sla_window` | Sur quelle durée : `24h`, `7d`, `30d`, `month`, `quarter`, `year` |
| | `fushinban_sla_period` | Période de temps qui compte |
| | `fushinban_sla_warning_margin` | À quelle distance au-dessus de l'objectif l'avertissement commence |
| | `fushinban_sla_burn_rate_alert` | `1` : escalade le contrôle passif `SLA` en cas de consommation rapide ou lente (par défaut `0` ; les métriques de consommation sont toujours jointes) |
| | `fushinban_check_timeout` | Durée maximale d'un contrôle, en secondes. Pour tous les usages d'une commande, écrivez `timeout` dans la commande, comme dans Shinken |
| | `fushinban_triggers` | Les [triggers](./extend.md#triggers) à appliquer |
| `checkmodulation` | `fushinban_check_interval`, `fushinban_retry_interval`, `fushinban_max_check_attempts` | Un autre rythme pendant la période |
| `resultmodulation` | `fushinban_critical_is_warning` | `1` : un CRITICAL devient un WARNING |
| | `fushinban_exit_codes_translate` | Plusieurs codes à la fois : `2:1,3:0` |
| `discoveryrule` | `fushinban_matches_*`, `fushinban_host_*`, `fushinban_add_*`, `fushinban_use_templates` | [Découverte](./extend.md#découverte) |
| Objets | `fushinban_trigger`, `fushinban_snmptrap`, `fushinban_source` | [Triggers](./extend.md#triggers), [traps SNMP](./integrations.md#traps-snmp), [sources d'inventaire](./extend.md#sources-planifiées-et-analyseur-dhôte) |

## Macros

| Sorte | Exemples |
| --- | --- |
| Macros standard de Nagios 4.5 | `$HOSTNAME$`, `$SERVICEOUTPUT$`, `$LONGSERVICEOUTPUT$`, `$HOSTPERFDATA$`, `$NOTIFICATIONNUMBER$` |
| Totaux | `$TOTALHOSTSUP$`, `$TOTALHOSTPROBLEMSUNHANDLED$` |
| Un autre objet | `$HOSTSTATE:other$`, `$SERVICESTATE:host:service$`, `$_HOSTVAR:other$` |
| Plages horaires | `$ISVALIDTIME:24x7$`, `$NEXTVALIDTIME:24x7$` |
| Vos variables | `$_HOSTVAR$`, `$_SERVICEVAR$`, `$_CONTACTVAR$` |
| Environnement des plugins | `NAGIOS_*`, avec `enable_environment_macros` |

## Moteur

| Domaine | Pris en charge |
| --- | --- |
| Dépendances | `parents` des hôtes et des services, `hostdependency`, `servicedependency`, `soft_state_dependencies`. Quand un hôte change d'état, ses parents et ses enfants sont contrôlés aussitôt ; les objets dont un autre dépend le sont avant que ses contacts soient prévenus |
| Résultats | Contrôles passifs, `check_freshness`, `is_volatile`, `stalking_options`, oscillations |
| Alertes | Escalades, `notification_options`, `first_notification_delay`, acquittements normaux et persistants, maintenances |
| Shinken | `check_command bp_rule!...`, `business_impact`, realms et `manage_sub_realms`, `poller_tag` et `reactionner_tag`, les quatre modulations |
| Services de Shinken | Services des modèles d'hôte, `service_excludes`, `service_includes`, `service_overrides`, `duplicate_foreach`, `definition_order`, expressions de groupes |
| Règles métier | Sur les hôtes et les services, tous les sélecteurs, `business_rule_smart_notifications`, `business_rule_downtime_as_ack`, `business_rule_output_template` |
| Temps | Objets `escalation` fondés sur la durée, `maintenance_period`, `maintenance_check_command`, captures (`snapshot_command`) |

## Plugins et protocoles

| Domaine | Pris en charge |
| --- | --- |
| Plugins | Codes de sortie, données de performance et [seuils](./checks.md#seuils) de Nagios. Vos scripts tournent sans changement |
| Commandes externes | 172 commandes externes, par `nagios.cmd`, l'API ou Livestatus |
| Livestatus | 18 tables, dont `statehist` et `log` |
| NRPE | v2, v3 et v4 |
| NSCA | v2 et v3 |
| Traps SNMP | v1, v2c et v3, décrits par des objets `fushinban_snmptrap` |
| Pages de Nagios | [Les CGI](./integrations.md#pages-de-nagios), avec `cgi.cfg` |
| Nagios 4 | CGI JSON, Query Handler, workers, `check_result_path` |

[Intégrations](./integrations.md) explique comment brancher chacun d'eux.

## Fichiers de nagios.cfg

Par défaut, Fushinban ne touche pas aux fichiers que `nagios.cfg` désigne : un Nagios encore en marche peut s'en servir. Avec `--nagios-files`, ou `FUSHINBAN_NAGIOS_FILES=true` sur l'Arbiter, il les lit et les écrit comme Nagios :

| Directive | Effet |
| --- | --- |
| `status_file`, `status_update_interval` | État présent de tout |
| `state_retention_file`, `retention_update_interval` | État sauvegardé |
| `object_cache_file` | Configuration une fois compilée |
| `log_file`, `log_archive_path`, `log_rotation_method`, `use_syslog` | Journal |
| `host_perfdata_file`, `service_perfdata_file` et leurs `_template`, `_mode`, `_processing_command`, `_processing_interval` | Données de performance |
| `command_file` | Commandes externes |
| `check_result_path` | Résultats de contrôles |
| `query_socket` | Query Handler |
| `lock_file` | Numéro du processus |

Un chemin relatif part du dossier de `nagios.cfg`. Le Broker écrit, le Receiver lit : avec des démons séparés, chacun doit avoir accès aux dossiers. Une `_processing_command` autre que `mv` demande [`--allow-external-plugins`](./checks.md#vos-propres-plugins) sur le Broker.

## Programmes de Nagios

`fushinban nagios` et `fushinban nagiostats` prennent les arguments des deux programmes de Nagios. Un lien à leur nom suffit pour que vos scripts continuent de marcher :

```bash
ln -s /usr/local/bin/fushinban /usr/local/nagios/bin/nagios
ln -s /usr/local/bin/fushinban /usr/local/nagios/bin/nagiostats

nagios -v /usr/local/nagios/etc/nagios.cfg    # valider la configuration
nagios -d /usr/local/nagios/etc/nagios.cfg    # tourner en arrière-plan, avec les fichiers de nagios.cfg
nagiostats -c /usr/local/nagios/etc/nagios.cfg
nagiostats -m -d NUMSVCOK,NUMSVCPROB,AVGACTSVCLAT    # pour MRTG
```

Les autres réglages viennent des [variables](./reference.md#variables) `FUSHINBAN_*`. Avec `-d`, ce que le programme affiche va dans `fushinban.log`, à côté de `log_file`.

## Ce qui n'est pas pris en charge

| Sujet | Que faire |
| --- | --- |
| Triggers Python (`triggers.d`) | Réécrivez-les en [triggers](./extend.md#triggers) |
| Modules Python de Shinken | Utilisez le [remplacement intégré](./migration.md#ce-qui-remplace-les-modules-de-shinken) |
| LDAP et Active Directory | Utilisez la [connexion unique](./security.md#connexion-unique), ou un fichier `htpasswd` |
| `satellitelinks` à plusieurs sauts | Utilisez des Pollers et Reactionners DMZ avec `passive 1`, `--passive` et `--arbiter-url` |
| Modules de Nagios (`broker_module`) | Ce sont des bibliothèques C liées à la mémoire de Nagios. Utilisez [Livestatus](./integrations.md#livestatus), les [fichiers](#fichiers-de-nagioscfg) ou le [Query Handler](./integrations.md#interfaces-de-nagios-4) |
| `nagios -W` (un worker seul) | Ajoutez un [Poller](./scaling.md) |
| Fichiers RRD binaires | Exportez-les avec `rrdtool dump` |
| NRPE sans certificat (ADH) | Utilisez un certificat, ou `-n` sans chiffrement |

Ces directives sont acceptées pour que vos fichiers se chargent, mais n'ont aucun effet :

- `min_workers`, `max_workers`, `processes_by_worker` et `max_concurrent_checks` : un Poller [n'a pas de workers](./scaling.md#les-contrôles-exécutés-en-même-temps) ;
- `manage_arbiters` et `max_check_age` des démons ;
- `log_long_plugin_output` d'Icinga 1, et `escape_html_tags=0` hors de `cgi.cfg` ;
- les directives de Shinken pour ce qui marche autrement ici, comme `time_to_orphanage` ou `custom_views`.

`check-config` cite chacune de celles que vos fichiers utilisent, avec la raison. Il signale aussi les directives qu'il ne connaît pas, souvent des fautes de frappe.

`keep_unknown_macros`, un réglage d'Icinga 1, est lu aussi.

## Ce qui se comporte autrement

- Quand `interval_length` est absent, il vaut 60 secondes pour les fichiers reconnus comme venant de Nagios ou de Shinken, et une seconde pour les autres. Voyez [les intervalles](./migration.md#les-intervalles).
- Les heures sont en UTC, sauf si `use_timezone` est défini.
- Vos plugins ne tournent pas tant que vous ne les [autorisez pas](./checks.md#vos-propres-plugins).
- Une alerte dont le sort est inconnu est signalée comme non confirmée, et n'est pas renvoyée.
- `RESTART_PROGRAM` relit la configuration, sans redémarrage. `SHUTDOWN_PROGRAM` arrête `all-in-one` ; des démons séparés s'arrêtent avec le gestionnaire de services. Les deux sont réservées aux administrateurs.
- Un service volatil est dans un état HARD dès le premier problème, comme dans Shinken.
- Dans `status.dat` et `nagios.log`, les commentaires, les maintenances, les événements et les problèmes ont de grands numéros, uniques entre les Schedulers.
- `PROCESS_FILE` ne lit que des fichiers du dossier du fichier de commandes.
- Dans les pages et les CGI JSON de Nagios, ce qui suit est accepté et ne change rien, car les états et l'historique survivent aux redémarrages : `assumestateretention`, `assumestatesduringnotrunning`, `assumestatesduringnagiosdowntime`, `backtrack`, `backtrackedarchives`, `initialstateslogged`. Les filtres `noflapping` et `nosystem` ne changent rien non plus.
- Une maintenance ou un objet qui oscille n'ajoute pas de commentaire. Les statistiques du processus sont données par `fushinban nagiostats`, pas par `extinfo.cgi`.
- Avec `log_rotation_method=n`, les pages montrent l'historique par jour.
