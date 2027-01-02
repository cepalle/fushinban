<!-- Copy of docs/en/compatibility.md. Change that file, then run: node site/scripts/references.mjs -->

# Compatibility

What Fushinban understands from Nagios 3/4 and Shinken 2.x. Both kinds of configuration are tested on every change.

`fushinban check-config` tells you, for your own files, which directives have no effect.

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

## Names of Fushinban

A directive keeps the name that Nagios or Shinken gave it. What only Fushinban does has a name that starts with `fushinban_`, so that you see at once what another program would not understand:

| Written in | Name | Use |
| --- | --- | --- |
| Hosts and services | `fushinban_sla_target` | Availability to reach, in percent: `99.9`. Creates a service `SLA`, which alerts below it |
| | `fushinban_sla_window` | Over which time: `24h`, `7d`, `30d`, `month`, `quarter`, `year` |
| | `fushinban_sla_period` | Time period that counts |
| | `fushinban_sla_warning_margin` | How far above the target the warning starts |
| | `fushinban_sla_burn_rate_alert` | `1`: escalate the passive `SLA` check on fast/slow burn rates (default `0`; burn-rate perfdata is always attached) |
| | `fushinban_check_timeout` | Longest time of a check, in seconds. For all the uses of a command, write `timeout` in the command, as in Shinken |
| | `fushinban_triggers` | The [triggers](https://cepalle.github.io/fushinban/docs/extend/#triggers) to apply |
| `checkmodulation` | `fushinban_check_interval`, `fushinban_retry_interval`, `fushinban_max_check_attempts` | Another pace during the period |
| `resultmodulation` | `fushinban_critical_is_warning` | `1`: a CRITICAL becomes a WARNING |
| | `fushinban_exit_codes_translate` | Several codes at once: `2:1,3:0` |
| `discoveryrule` | `fushinban_matches_*`, `fushinban_host_*`, `fushinban_add_*`, `fushinban_use_templates` | [Discovery](https://cepalle.github.io/fushinban/docs/extend/#discovery) |
| Objects | `fushinban_trigger`, `fushinban_snmptrap`, `fushinban_source` | [Triggers](https://cepalle.github.io/fushinban/docs/extend/#triggers), [SNMP traps](https://cepalle.github.io/fushinban/docs/integrations/#snmp-traps), [inventory sources](https://cepalle.github.io/fushinban/docs/extend/#scheduled-sources-and-host-analyzer) |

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
| Dependencies | `parents` of hosts and services, `hostdependency`, `servicedependency`, `soft_state_dependencies`. When a host changes state, its parents and children are checked at once; the objects that one depends on are checked before its contacts are notified |
| Results | Passive checks, `check_freshness`, `is_volatile`, `stalking_options`, flapping |
| Alerts | Escalations, `notification_options`, `first_notification_delay`, normal and sticky acknowledgements, maintenance windows |
| Shinken | `check_command bp_rule!...`, `business_impact`, realms and `manage_sub_realms`, `poller_tag` and `reactionner_tag`, the four modulations |
| Services of Shinken | Services of host templates, `service_excludes`, `service_includes`, `service_overrides`, `duplicate_foreach`, `definition_order`, expressions of groups |
| Business rules | On hosts and services, all the selectors, `business_rule_smart_notifications`, `business_rule_downtime_as_ack`, `business_rule_output_template` |
| Time | `escalation` objects based on time, `maintenance_period`, `maintenance_check_command`, snapshots (`snapshot_command`) |

## Plugins and protocols

| Area | Supported |
| --- | --- |
| Plugins | Exit codes, performance data and [thresholds](https://cepalle.github.io/fushinban/docs/checks/#thresholds) of Nagios. Your own scripts run unchanged |
| External commands | 172 external commands, through `nagios.cmd`, the API or Livestatus |
| Livestatus | 18 tables, including `statehist` and `log` |
| NRPE | v2, v3 and v4 |
| NSCA | v2 and v3 |
| SNMP traps | v1, v2c and v3, described by `fushinban_snmptrap` objects |
| Pages of Nagios | [The CGIs](https://cepalle.github.io/fushinban/docs/integrations/#pages-of-nagios), with `cgi.cfg` |
| Nagios 4 | JSON CGIs, Query Handler, workers, `check_result_path` |

[Integrations](https://cepalle.github.io/fushinban/docs/integrations/) describes how to connect each of them.

## Files of nagios.cfg

By default, Fushinban does not touch the files that `nagios.cfg` names: a Nagios still running may use them. With `--nagios-files`, or `FUSHINBAN_NAGIOS_FILES=true` on the Arbiter, it reads and writes them as Nagios does:

| Directive | Effect |
| --- | --- |
| `status_file`, `status_update_interval` | Present state of everything |
| `state_retention_file`, `retention_update_interval` | Saved state |
| `object_cache_file` | Configuration once compiled |
| `log_file`, `log_archive_path`, `log_rotation_method`, `use_syslog` | Log |
| `host_perfdata_file`, `service_perfdata_file` and their `_template`, `_mode`, `_processing_command`, `_processing_interval` | Performance data |
| `command_file` | External commands |
| `check_result_path` | Check results |
| `query_socket` | Query Handler |
| `lock_file` | Process number |

A relative path starts from the directory of `nagios.cfg`. The Broker writes, the Receiver reads: with separate daemons, each needs access to the directories. A `_processing_command` other than `mv` needs [`--allow-external-plugins`](https://cepalle.github.io/fushinban/docs/checks/#your-own-plugins) on the Broker.

## Programs of Nagios

`fushinban nagios` and `fushinban nagiostats` take the arguments of the two programs of Nagios. A link with their name is enough for your scripts to keep working:

```bash
ln -s /usr/local/bin/fushinban /usr/local/nagios/bin/nagios
ln -s /usr/local/bin/fushinban /usr/local/nagios/bin/nagiostats

nagios -v /usr/local/nagios/etc/nagios.cfg    # check the configuration
nagios -d /usr/local/nagios/etc/nagios.cfg    # run in the background, with the files of nagios.cfg
nagiostats -c /usr/local/nagios/etc/nagios.cfg
nagiostats -m -d NUMSVCOK,NUMSVCPROB,AVGACTSVCLAT    # for MRTG
```

The other settings come from the `FUSHINBAN_*` [variables](https://cepalle.github.io/fushinban/docs/reference/#variables). With `-d`, what the program prints goes to `fushinban.log`, next to `log_file`.

## What is not supported

| Subject | What to do |
| --- | --- |
| Python triggers (`triggers.d`) | Rewrite them as [triggers](https://cepalle.github.io/fushinban/docs/extend/#triggers) |
| Python modules of Shinken | Use the [built-in replacement](./migration.md#what-replaces-the-shinken-modules) |
| LDAP and Active Directory | Use [single sign-on](https://cepalle.github.io/fushinban/docs/security/#single-sign-on), or an `htpasswd` file |
| `satellitelinks` over several hops | Use `passive 1` DMZ Pollers and Reactionners with `--passive` and `--arbiter-url` |
| Modules of Nagios (`broker_module`) | They are C libraries tied to the memory of Nagios. Use [Livestatus](https://cepalle.github.io/fushinban/docs/integrations/#livestatus), the [files](#files-of-nagioscfg) or the [Query Handler](https://cepalle.github.io/fushinban/docs/integrations/#nagios-4-interfaces) |
| `nagios -W` (a worker on its own) | Add a [Poller](https://cepalle.github.io/fushinban/docs/scaling/) |
| Binary RRD files | Export them with `rrdtool dump` |
| NRPE without a certificate (ADH) | Use a certificate, or `-n` without encryption |

These directives are accepted so that your files load, but have no effect:

- `min_workers`, `max_workers`, `processes_by_worker` and `max_concurrent_checks`: a Poller [has no workers](https://cepalle.github.io/fushinban/docs/scaling/#checks-run-at-the-same-time);
- `manage_arbiters` and `max_check_age` of the daemons;
- `log_long_plugin_output` of Icinga 1, and `escape_html_tags=0` outside `cgi.cfg`;
- the directives of Shinken for what works in another way here, such as `time_to_orphanage` or `custom_views`.

`check-config` names each one that your files use, with the reason. It also reports the directives it does not know, which are often typos.

`keep_unknown_macros`, a setting of Icinga 1, is read too.

## What behaves differently

- When `interval_length` is not set, it is 60 seconds for files recognized as Nagios or Shinken ones, and one second for the others. See [intervals](./migration.md#intervals).
- Hours are in UTC unless `use_timezone` is set.
- Your plugins do not run until you [allow them](https://cepalle.github.io/fushinban/docs/checks/#your-own-plugins).
- An alert whose outcome is unknown is reported as unconfirmed, not sent again.
- `RESTART_PROGRAM` reads the configuration again, without a restart. `SHUTDOWN_PROGRAM` stops `all-in-one`; separate daemons are stopped with the service manager. Both are for administrators.
- A volatile service is in a HARD state from the first problem, as in Shinken.
- In `status.dat` and `nagios.log`, comments, maintenance windows, events and problems have large numbers, unique across Schedulers.
- `PROCESS_FILE` only reads files of the directory of the command file.
- In the pages and the JSON CGIs of Nagios, what follows is accepted and changes nothing, because states and history are kept across restarts: `assumestateretention`, `assumestatesduringnotrunning`, `assumestatesduringnagiosdowntime`, `backtrack`, `backtrackedarchives`, `initialstateslogged`. The filters `noflapping` and `nosystem` change nothing either.
- A maintenance window or a flapping object does not add a comment. The statistics of the process are given by `fushinban nagiostats`, not by `extinfo.cgi`.
- With `log_rotation_method=n`, the pages show the history by day.
