# Compatibilité

Ce que Shinken-Go comprend de Nagios 3/4 et de Shinken 2.x. Les deux sortes de configuration sont testées à chaque modification.

`shinken check-config` vous dit, pour vos propres fichiers, quelles directives n'ont aucun effet.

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
| Dépendances | `parents` des hôtes et des services, `hostdependency`, `servicedependency`, `soft_state_dependencies` |
| Résultats | Contrôles passifs, `check_freshness`, `is_volatile`, `stalking_options`, oscillations |
| Alertes | Escalades, `notification_options`, `first_notification_delay`, acquittements normaux et persistants, maintenances |
| Shinken | `bp_rule`, `business_impact`, royaumes et `manage_sub_realms`, `poller_tag` et `reactionner_tag`, les quatre modulations |
| Services de Shinken | Services des modèles d'hôte, `service_excludes`, `service_includes`, `service_overrides`, `duplicate_foreach`, `definition_order`, expressions de groupes |
| Règles métier | Sur les hôtes et les services, tous les sélecteurs, `business_rule_smart_notifications`, `business_rule_downtime_as_ack`, `business_rule_output_template` |
| Temps | Objets `escalation` fondés sur la durée, `maintenance_period`, captures (`snapshot_command`) |

## Plugins et protocoles

| Domaine | Pris en charge |
| --- | --- |
| Plugins | Codes de sortie, données de performance et [seuils](./checks.md#seuils) de Nagios. Vos scripts tournent sans changement |
| Commandes externes | 165 commandes externes, par `nagios.cmd`, l'API ou Livestatus |
| Livestatus | 18 tables, dont `statehist` et `log` |
| NRPE | v2, v3 et v4 |
| NSCA | v2 et v3 |
| Nagios 4 | CGI JSON, Query Handler, `check_result_path` |

[Intégrations](./integrations.md) explique comment brancher chacun d'eux.

## Ce qui n'est pas pris en charge

| Sujet | Que faire |
| --- | --- |
| Triggers Python (`triggers.d`) | Réécrivez-les en [triggers](./extend.md#triggers) |
| Modules Python de Shinken | Utilisez le [remplacement intégré](./migration.md#ce-qui-remplace-les-modules-de-shinken) |
| LDAP et Active Directory | Utilisez la [connexion unique](./security.md#connexion-unique), ou un fichier `htpasswd` |
| `satellitelinks` à plusieurs sauts, satellites `passive` | L'Arbiter doit joindre directement chaque démon |
| Contrôles qui ouvrent une maintenance (`maintenance_check_command`) | Utilisez `maintenance_period`, ou l'[API](./integrations.md) |
| Fichiers RRD binaires | Exportez-les avec `rrdtool dump` |
| NRPE sans certificat (ADH) | Utilisez un certificat, ou `-n` sans chiffrement |

Ces directives sont acceptées pour que vos fichiers se chargent, mais n'ont aucun effet :

- `min_workers`, `max_workers`, `processes_by_worker` et `max_concurrent_checks` : un Poller [n'a pas de workers](./scaling.md#les-contrôles-exécutés-en-même-temps) ;
- `passive`, `manage_arbiters` et `max_check_age` des démons ;
- `auto_reschedule_checks`, `enable_predictive_host_dependency_checks` et `enable_predictive_service_dependency_checks` ;
- `log_long_plugin_output` et `escape_html_tags=0` ;
- les directives de Shinken pour ce qui marche autrement ici, comme `time_to_orphanage` ou `custom_views`.

`check-config` cite chacune de celles que vos fichiers utilisent, avec la raison. Il signale aussi les directives qu'il ne connaît pas, souvent des fautes de frappe.

## Ce qui se comporte autrement

- Quand `interval_length` est absent, il vaut 60 secondes pour les fichiers reconnus comme venant de Nagios ou de Shinken, et une seconde pour les autres. Voyez [les intervalles](./migration.md#les-intervalles).
- Les heures sont en UTC, sauf si `use_timezone` est défini.
- Vos plugins ne tournent pas tant que vous ne les [autorisez pas](./checks.md#vos-propres-plugins).
- Une alerte dont le sort est inconnu est signalée comme non confirmée, et n'est pas renvoyée.
