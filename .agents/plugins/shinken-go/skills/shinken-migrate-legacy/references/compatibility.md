<!-- Copy of docs/en/compatibility.md. Change that file, then run: node site/scripts/references.mjs -->

# Compatibility

What Shinken-Go understands from Nagios 3/4 and Shinken 2.x. Both kinds of configuration are tested on every change.

`shinken check-config` tells you, for your own files, which directives have no effect.

## Files and objects

| Area | Supported |
| --- | --- |
| Main files | `nagios.cfg`, `shinken.cfg`, `objects.cache`, several `resource_file=`, `cfg_dir=` with its subdirectories |
| Syntax | Lines continued with `\`, brace on the next line, `interval_length` |
| Templates | `register 0`, `use a,b`, `+` to add, `null` to cancel |
| Groups | `hostgroup_members`, `servicegroup_members`, `contactgroup_members`, on several levels |
| Patterns | `web-*`, `db-?`, `!staging-*`, and regular expressions with `use_regexp_matching` or `use_true_regexp_matching` |
| Services on templates | `host_name` with the name of a host template, `duplicate_foreach` |
| Time periods | Exact dates, date ranges, days of the month, `monday 1`, `friday -1 november`, `/ N` intervals, `exclude`, `use_timezone` |
| Contacts | `pager`, `address1` to `address6`, `notificationway`, `minimum_importance` |
| Notes and links | `notes`, `notes_url`, `action_url`, `icon_image` on hosts, services and groups |

## Macros

| Kind | Examples |
| --- | --- |
| Standard macros of Nagios 4.5 | `$HOSTNAME$`, `$SERVICEOUTPUT$`, `$LONGSERVICEOUTPUT$`, `$HOSTPERFDATA$`, `$NOTIFICATIONNUMBER$` |
| Totals | `$TOTALHOSTSUP$`, `$TOTALHOSTPROBLEMSUNHANDLED$` |
| Another object | `$HOSTSTATE:other$`, `$SERVICESTATE:host:service$`, `$_HOSTVAR:other$` |
| Time periods | `$ISVALIDTIME:24x7$`, `$NEXTVALIDTIME:24x7$` |
| Your variables | `$_HOSTVAR$`, `$_SERVICEVAR$`, `$_CONTACTVAR$` |
| Environment of the plugins | `NAGIOS_*`, with `enable_environment_macros` |

## Engine

| Area | Supported |
| --- | --- |
| Dependencies | `parents` of hosts and services, `hostdependency`, `servicedependency`, `soft_state_dependencies` |
| Results | Passive checks, `check_freshness`, `is_volatile`, `stalking_options`, flapping |
| Alerts | Escalations, `notification_options`, `first_notification_delay`, normal and sticky acknowledgements, maintenance windows |
| Shinken | `bp_rule`, `business_impact`, realms and `manage_sub_realms`, `poller_tag` and `reactionner_tag`, the four modulations |
| Services of Shinken | Services of host templates, `service_excludes`, `service_includes`, `service_overrides`, `duplicate_foreach`, `definition_order`, expressions of groups |
| Business rules | On hosts and services, all the selectors, `business_rule_smart_notifications`, `business_rule_downtime_as_ack`, `business_rule_output_template` |
| Time | `escalation` objects based on time, `maintenance_period`, snapshots (`snapshot_command`) |

## Plugins and protocols

| Area | Supported |
| --- | --- |
| Plugins | Exit codes, performance data and [thresholds](https://cepalle.github.io/shinken-go/docs/checks/#thresholds) of Nagios. Your own scripts run unchanged |
| External commands | 165 external commands, through `nagios.cmd`, the API or Livestatus |
| Livestatus | 18 tables, including `statehist` and `log` |
| NRPE | v2, v3 and v4 |
| NSCA | v2 and v3 |
| Nagios 4 | JSON CGIs, Query Handler, `check_result_path` |

[Integrations](https://cepalle.github.io/shinken-go/docs/integrations/) describes how to connect each of them.

## What is not supported

| Subject | What to do |
| --- | --- |
| Python triggers (`triggers.d`) | Rewrite them as [triggers](https://cepalle.github.io/shinken-go/docs/extend/#triggers) |
| Python modules of Shinken | Use the [built-in replacement](./migration.md#what-replaces-the-shinken-modules) |
| LDAP and Active Directory | Use [single sign-on](https://cepalle.github.io/shinken-go/docs/security/#single-sign-on), or an `htpasswd` file |
| `satellitelinks` over several hops, `passive` satellites | The Arbiter must reach every daemon directly |
| Checks that open a downtime (`maintenance_check_command`) | Set `maintenance_period`, or call the [API](https://cepalle.github.io/shinken-go/docs/integrations/) |
| Binary RRD files | Export them with `rrdtool dump` |
| NRPE without a certificate (ADH) | Use a certificate, or `-n` without encryption |

These directives are accepted so that your files load, but have no effect:

- `min_workers`, `max_workers`, `processes_by_worker` and `max_concurrent_checks`: a Poller [has no workers](https://cepalle.github.io/shinken-go/docs/scaling/#checks-run-at-the-same-time);
- `passive`, `manage_arbiters` and `max_check_age` of the daemons;
- `auto_reschedule_checks`, `enable_predictive_host_dependency_checks` and `enable_predictive_service_dependency_checks`;
- `log_long_plugin_output` and `escape_html_tags=0`;
- the directives of Shinken for what works in another way here, such as `time_to_orphanage` or `custom_views`.

`check-config` names each one that your files use, with the reason. It also reports the directives it does not know, which are often typos.

## What behaves differently

- When `interval_length` is not set, it is 60 seconds for files recognized as Nagios or Shinken ones, and one second for the others. See [intervals](./migration.md#intervals).
- Hours are in UTC unless `use_timezone` is set.
- Your plugins do not run until you [allow them](https://cepalle.github.io/shinken-go/docs/checks/#your-own-plugins).
- An alert whose outcome is unknown is reported as unconfirmed, not sent again.
