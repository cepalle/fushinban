<!-- Copy of docs/en/configuration.md. Change that file, then run: node site/scripts/references.mjs -->

# Configure

Shinken-Go reads the `.cfg` files of Nagios and Shinken. If you know them, only [the validation](#check-before-you-apply) and [the live editor](#change-a-running-system) are new.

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

Keep `cfg_dir=packs`: that is where the [monitoring packs](https://cepalle.github.io/shinken-go/docs/extend/#monitoring-packs) are installed. Leave the `.shinken` directory alone, and out of version control: it belongs to Shinken-Go.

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
- Durations are written `60s` or `5m`. Always write the unit: a plain number is multiplied by `interval_length`, whose value [depends on where the files come from](https://cepalle.github.io/shinken-go/docs/migration/#intervals) when it is not set.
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

- `parents` on a host: the switch or router it is behind.
- `define servicedependency` and `define hostdependency`: a service that needs another one.
- `business_impact`, from `0` (minimal) to `5` (critical): how much it matters. A cause takes the highest impact of what it breaks.

Hosts linked this way are monitored by the same Scheduler. See [scale](https://cepalle.github.io/shinken-go/docs/scaling/#several-schedulers) if one group holds most of your hosts.

## Business services

`bp_rule` computes a state from others, with `&` (and), `|` (or), `!` (not), `N of:` and patterns:

```cfg
define service {
    host_name           business-services
    service_description Online shop
    bp_rule             (web-01,HTTP | web-02,HTTP) & db-primary,PostgreSQL
    business_impact     5
    check_interval      15s
}
```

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

The commands are described in [notifications](https://cepalle.github.io/shinken-go/docs/extend/#notifications). `serviceescalation` and `hostescalation` work as in Nagios.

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
    businessimpactmodulation_name daytime-critical
    business_impact               5
    modulation_period             workhours
}

define macromodulation {
    macromodulation_name night-thresholds
    modulation_period    nonworkhours
    _WARN_MS             400
    _CRIT_MS             1000
}
```

Attach them to a host or a service with `check_modulations`, `result_modulations`, `business_impact_modulations` and `macro_modulations`.

## Links and notes for operators

`notes`, `notes_url`, `action_url` and `icon_image` are shown in the Web Console. Put them on the object, or in `define hostextinfo` and `define serviceextinfo`. Only `http://` and `https://` addresses become links.

## Check before you apply

```bash
shinken check-config --config-dir /etc/shinken
shinken check-config -s --config-dir /etc/shinken
```

It only reads the files. It ends with `Configuration OK — zero errors.` and the exit code `0`, or lists the errors. Read its warnings too: they name the directives without effect, and the groups too big for one Scheduler. `-s` adds the number of checks per minute, which helps to [size your installation](https://cepalle.github.io/shinken-go/docs/scaling/#size-your-installation).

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

Files changed on disk and in the Web Console are merged at startup. If the same file changed on both sides, the Web Console version wins and the other one is kept in `.shinken/backup` (the last 20).
