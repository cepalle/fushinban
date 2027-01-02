<!-- Copy of docs/en/configuration.md. Change that file, then run: node site/scripts/references.mjs -->

# Configure

Fushinban reads the `.cfg` files of Nagios and Shinken. If you know them, only [the validation](#check-before-you-apply) and [the live editor](#change-a-running-system) are new.

The examples below are fragments: the commands, time periods and contacts they name must exist in your configuration.

## Files

Everything starts from `shinken.cfg` or `nagios.cfg`, which lists the other files:

```cfg
$USER1$=builtin://

cfg_file=timeperiods.cfg
cfg_file=contacts.cfg
cfg_file=commands.cfg
cfg_file=templates.cfg
cfg_file=hosts.cfg
cfg_file=services.cfg
cfg_dir=packs
```

Keep `cfg_dir=packs`: that is where the [monitoring packs](https://cepalle.github.io/fushinban/docs/extend/#monitoring-packs) are installed. Leave the `.fushinban` directory alone, and out of version control: it belongs to Fushinban.

## Hosts, services and templates

A template has a `name` and `register 0`. Others take its values with `use`.

```cfg
define host {
    name                  linux-base
    check_command         check_icmp
    check_interval        60s
    retry_interval        15s
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
    register              0
}

define host {
    use        linux-base
    host_name  app-eu-01
    address    10.10.1.21
    parents    core-router-eu
    hostgroups +web-servers
    _HTTP_PORT 8443
}
```

- With `use a,b`, the first template wins.
- `+` adds to the inherited list instead of replacing it. `null` cancels an inherited value.
- A name that starts with `_` is a variable of yours, read in commands as `$_HOSTHTTP_PORT$` or `$_SERVICEHTTP_PORT$`.
- Durations are written `60s` or `5m`. Always write the unit: a plain number is multiplied by `interval_length`, whose value [depends on where the files come from](https://cepalle.github.io/fushinban/docs/migration/#intervals) when it is not set.
- `host_name` accepts patterns: `web-*`, `!staging-*`.

## One service for many hosts

Attach a service to a group with `hostgroup_name`, or to a template: every host that uses the template gets the service. `duplicate_foreach` creates one service per entry of a variable. The form of Shinken, `/$(80)$$(90)$`, and ranges such as `port [1-24]` work too.

```cfg
define host {
    use       linux-base
    host_name db-01
    address   10.10.1.30
    _DISKS    / (80,90), /var (85,95)
}

define service {
    host_name           linux-base
    service_description Disk $KEY$
    check_command       check_nrpe!check_disk!$KEY$ $VALUE1$ $VALUE2$
    duplicate_foreach   _disks
    check_interval      60s
}
```

## Causes and impacts

Declare what depends on what, and an outage raises one alert instead of a hundred:

<!-- diagram:impact-dag -->

- `parents` on a host: the switch or router it is behind.
- `define servicedependency` and `define hostdependency`: a service that needs another one.
- `business_impact`, from `0` (minimal) to `5` (critical): how much it matters. A cause takes the highest impact of what it breaks.

Hosts linked this way are monitored by the same Scheduler. See [scale](https://cepalle.github.io/fushinban/docs/scaling/#several-schedulers) if one group holds most of your hosts.

## Business services

`check_command bp_rule!...` computes a state from others, with `&` (and), `|` (or), `!` (not), `N of:` and patterns:

```cfg
define service {
    host_name           business-services
    service_description Online shop
    check_command       bp_rule!(web-01,HTTP | web-02,HTTP) & db-primary,PostgreSQL
    business_impact     5
    check_interval      15s
}
```

A rule can also be given to a host, which is then DOWN when the rule is not OK. Instead of a name, a rule accepts:

| Written | Selects |
| --- | --- |
| `web*,HTTP` | A pattern |
| `g:web-servers`, `g:web-servers,HTTP` | The hosts of a group, or a service on each of them |
| `*,g:databases` | The services of a service group |
| `t:linux` | The hosts that use a template |
| `l:shop` | The objects whose `labels` has this word |
| `r:^web-[0-9]+$` | A regular expression |

`2 of:`, `50% of:` and `-1 of:` (all but one) say how many must be OK. `3,1,2 of:` gives three numbers: how many OK, how many problems for WARNING, how many CRITICAL for CRITICAL.

```cfg
define service {
    host_name                         business-services
    service_description               Web farm
    check_command                     bp_rule!-1 of: g:web-servers,HTTP
    business_rule_smart_notifications 1
    business_rule_output_template     $STATUS$: $($FULLNAME$ is $SHORTSTATUS$ )$
}
```

A rule only counts a problem once it is certain, after `max_check_attempts`. It alerts its own contacts, even when the contacts of the failing service were alerted. With `business_rule_smart_notifications`, it stays silent while all the causes are acknowledged. Add `business_rule_downtime_as_ack` to count maintenance windows too.

In `business_rule_output_template`, what is between `$(` and `)$` is repeated for each object that is not OK.

## Services given by templates and groups

A service with `register 0` whose `host_name` is a host template goes to every host that uses the template. `hostgroup_name` accepts `&`, `|`, `!` and parentheses: `linux&!test`.

A host can refuse a service, or change it:

```cfg
define host {
    host_name         web-03
    use               linux,web
    hostgroups        web-servers
    service_excludes  Swap
    service_overrides HTTP,max_check_attempts 5
    service_overrides r:Disk.*,notification_period workhours
}
```

`service_includes` does the opposite of `service_excludes`: the host only keeps the services it names.

## Time periods

```cfg
define timeperiod {
    timeperiod_name workhours
    monday          08:00-19:00
    tuesday         08:00-19:00
    wednesday       08:00-19:00
    thursday        08:00-19:00
    friday          08:00-19:00
    exclude         holidays
}

define timeperiod {
    timeperiod_name    holidays
    january 1          00:00-24:00
    monday 1 september 00:00-24:00
    2026-12-25         00:00-24:00
}
```

Hours are in UTC unless `use_timezone` says otherwise in `shinken.cfg`.

## Who is alerted, and how

A contact can have several ways to be reached, each with its hours and its minimum importance:

```cfg
define notificationway {
    notificationway_name          pager-critical
    host_notification_period      24x7
    service_notification_period   24x7
    host_notification_options     d,u,r
    service_notification_options  c,r
    host_notification_commands    notify-webhook
    service_notification_commands notify-webhook
    min_business_impact           4
}

define contact {
    contact_name     oncall
    email            oncall@example.com
    notificationways email-workhours,pager-critical
}
```

The commands are described in [notifications](https://cepalle.github.io/fushinban/docs/extend/#notifications). `serviceescalation` and `hostescalation` work as in Nagios.

To alert someone else when a problem lasts, name an escalation in the host or the service:

```cfg
define escalation {
    escalation_name         to-manager
    first_notification_time 1h
    contacts                manager
}

define service {
    host_name           web-01
    service_description HTTP
    check_command       check_http
    escalations         to-manager
}
```

Without `notification_interval`, reminders keep the pace of the host or service.

## Planned maintenance

`maintenance_period` puts a host or a service in maintenance during a time period, every time it comes back:

```cfg
define host {
    host_name          db-primary
    maintenance_period sunday-night
}
```

The services of a host in maintenance send no alert. If you cancel a maintenance window, it does not come back before the next period.

A command can also decide, for example by asking your deployment tool whether a release is running:

```cfg
define service {
    host_name                  web-01
    service_description        Front
    check_command              check_http
    maintenance_checks_enabled 1
    maintenance_check_command  check_release
    maintenance_check_interval 1
}
```

| Exit code | Meaning |
| --- | --- |
| `2` | In maintenance: the window opens, or is prolonged by three times `maintenance_check_interval` |
| `0` | In production: the window ends |
| Other | In production, with a warning in the log: a broken command never silences your alerts |

`maintenance_retry_interval` changes the pace during a maintenance, and `maintenance_check_period` limits when the command runs.

For dynamic maintenance windows that operators manage without editing `.cfg` files, use *Downtimes & Comments* (or the API) to schedule one-off group and child-propagating downtimes (`POST /api/v1/downtimes/group`) or first-class *Recurring Schedules* (`/api/v1/recurring-downtimes`, supporting `daily`, `weekly`, and `monthly` cadences, DST-safe IANA timezones, and `fixed`/flexible modes auto-materialized 48 hours ahead by the active Broker across all 6 database backends). See the [Web Console](https://cepalle.github.io/fushinban/docs/console/#downtimes--comments-maintenance-gantt-group-downtimes--recurring-schedules).

## Snapshots

`snapshot_command` runs a command when an object is in trouble, for example to record what was running:

```cfg
define service {
    host_name           db-primary
    service_description Load
    check_command       check_load
    snapshot_enabled    1
    snapshot_command    record-processes
    snapshot_criteria   c
    snapshot_interval   10m
}
```

It runs again at most once per `snapshot_interval`, only in the states of `snapshot_criteria`, and during `snapshot_period` if there is one.

## Behaviour that changes with the hour

Four kinds of modulation apply during a time period:

```cfg
define checkmodulation {
    checkmodulation_name maintenance-check
    check_command        check_dummy!0!Maintenance
    check_period         maintenance-window
}

define resultmodulation {
    resultmodulation_name night-downgrade
    exit_codes_match      2
    exit_code_modulation  1
    modulation_period     nonworkhours
}

define businessimpactmodulation {
    business_impact_modulation_name  daytime-critical
    business_impact                  5
    modulation_period                workhours
}

define macromodulation {
    macromodulation_name night-thresholds
    modulation_period    nonworkhours
    _WARN_MS             400
    _CRIT_MS             1000
}
```

Attach them to a host or a service with `checkmodulations`, `resultmodulations`, `business_impact_modulations` and `macromodulations`.

## Links and notes for operators

`notes`, `notes_url`, `action_url` and `icon_image` are shown in the Web Console. Put them on the object, or in `define hostextinfo` and `define serviceextinfo`. Only `http://` and `https://` addresses become links. `action_url` can hold several: `URL,ICON,TEXT|URL,ICON,TEXT`.

## Check before you apply

```bash
fushinban check-config --config-dir /etc/fushinban
fushinban check-config -s --config-dir /etc/fushinban
```

It only reads the files. It ends with `Configuration OK — zero errors.` and the exit code `0`, or lists the errors. Read its warnings too: they name the directives without effect, and the groups too big for one Scheduler. `-s` adds the number of checks per minute, which helps to [size your installation](https://cepalle.github.io/fushinban/docs/scaling/#size-your-installation).

## Change a running system

- **In the Web Console**, on the *Config & Validator* page. A change is checked before it replaces a file, compared line by line, and undone in one click. If someone else changed the same file meanwhile, yours is refused rather than overwriting theirs.
- **On disk**: edit the files, check them, then reload with `systemctl reload`, a `SIGHUP`, or `POST /api/v1/config/reload`. On Windows, use the API.
- **From a script**, with the API:

| Request | Use |
| --- | --- |
| `POST /api/v1/config/validate` | Check a fragment, without writing anything |
| `PUT /api/v1/config/file` | Replace a file, then reload. Send the hash you read in `expected_sha256` |
| `DELETE /api/v1/config/file` | Remove a file |
| `GET /api/v1/config/revisions` | List the previous versions |
| `POST /api/v1/config/revisions/{id}/rollback` | Restore one |

An invalid file is refused with the code `422`, and a file changed by someone else with `409` or `412`. Nothing is written in either case.

Files changed on disk and in the Web Console are merged at startup. If the same file changed on both sides, the Web Console version wins and the other one is kept in `.fushinban/backup` (the last 20).

### Safer live config workbench

The *File Editor*, *Change Drafts*, and *Compiled Objects* tabs of *Config & Validator* guard every edit before touching live monitoring:

- **Write | Diff Preview**: switch between the line-numbered *Write* editor and a live colorized *Diff Preview* (with `+N/-M` line counters) comparing your unsaved edits against the currently saved file.
- **Dry-run Validate & keyboard save**: click *Validate* (`POST /api/v1/config/validate`) to check syntax, object counts, errors, and warnings without writing to disk or reloading the Arbiter. Press `Ctrl+S` (`Cmd+S` on macOS) to trigger *Save & Hot Reload*.
- **Click-to-line error jumping**: validation and save errors that report a line number include a *Line* button that switches back to *Write*, scrolls directly to the offending line, and selects it for immediate editing.
- **Nagios/Shinken block snippet inserter**: click *Insert snippet* to drop a clean, properly spaced template block (`host`, `service`, `command`, `contact`, `timeperiod`, `servicedependency`, or `bp_rule`) right at the cursor.
- **Confirmed Rollback with Diff vs current**: in *Revision History*, expand any revision's *Diff* and switch between *Diff vs parent* and *Diff vs current* to inspect exactly what restoring would change against the live file. Clicking *Rollback* opens a confirmation dialog (*Confirm Rollback*) showing revision metadata before restoring and hot-reloading.
- **Colorized Change Drafts diffs**: staged file diffs in *Change Drafts* render with syntax-colorized headers, hunk markers, additions, and deletions for clear peer review.
- **Compiled Objects provenance jump**: from *Compiled Objects*, click *Open source file* on any compiled host, service, group, command, time period, or contact to look up its definition via `GET /api/v1/config/provenance` and open the exact `.cfg` file and line inside *File Editor*.

### Change drafts and structured forms

Besides editing raw `.cfg` files in *File Editor*, the *Config & Validator* page provides structured workflows backed by validated, multi-file **Change Drafts**:

- **Structured Object Forms** (*Object Forms* tab): Create or update a `host`, `service`, template (`register 0`), `hostgroup`, or `contact` from a schema-driven form (`GET /api/v1/config/object-schema`). Preview the line-by-line surgical diff (`POST /api/v1/config/render-block`) — surrounding comments and formatting are preserved — then stage it into a draft instead of writing live immediately.
- **Inheritance Provenance** (*Inspect Inheritance Provenance*): Load any compiled host or service (`GET /api/v1/config/provenance`) to see which template in the `use` chain supplies each effective directive, or whether it is set locally.
- **Bulk Attribute Edit**: Update one directive across many hosts at once inside a single validated draft (`POST /api/v1/config/drafts/bulk`).
- **Draft Review Lifecycle** (*Change Drafts* tab): Drafts can be staged from *Object Forms*, the *Business Indicators* `bp_rule` builder, *Host Analyzer*, or scheduled inventory sources (`define fushinban_source`). Validate any draft against the live configuration (`POST /api/v1/config/drafts/{id}/validate`). Delegated editors submit drafts for admin approval (`POST /api/v1/config/drafts/{id}/submit`), and administrators review the diff and click *Approve & Apply* (`POST /api/v1/config/drafts/{id}/apply`) to commit atomically with optimistic SHA locking and hot-reload the Arbiter.

> [!TIP]
> Delegated configuration editors see only objects owned by their assigned contact, cannot alter shared templates or global commands, and must submit drafts for administrator approval before they apply. See [Delegate part of the configuration](https://cepalle.github.io/fushinban/docs/security/#delegate-part-of-the-configuration).
