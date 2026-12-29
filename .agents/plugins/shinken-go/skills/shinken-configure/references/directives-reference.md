# Shinken-Go `.cfg` Directives Quick Reference

The examples are fragments: the commands, timeperiods, contacts and hosts they name must exist in your configuration.

## 1. Template Inheritance (`register 0`, `use`, `+`, `null`, `_CUSTOM_VARS`)

- Leftmost template in `use a,b` wins on directive conflict.
- Prefix list values with `+` to append instead of overriding (`hostgroups +web-servers`, `triggers +high-latency-annotate`).
- Set any inherited directive to `null` to cancel it.
- Custom variables start with `_` (`_HTTP_PORT 8443`), accessed in commands via `$_HOSTHTTP_PORT$` or `$_SERVICEHTTP_PORT$`.

```cfg
define host {
    name                  linux-base
    check_command         check_icmp
    check_interval        60s
    retry_interval        15s
    max_check_attempts    3
    check_period          24x7
    notification_period   24x7
    business_impact       3
    _SNMP_COMMUNITY       public
    register              0
}

define host {
    use        linux-base
    host_name  app-eu-01
    address    10.10.1.21
    parents    core-router-eu
    hostgroups +web-servers
    realm      Europe
    _DISKS     / (80,90), /var (85,95)
}
```

## 2. Host-Template Service Attachment & `duplicate_foreach`

Services referencing a host template name automatically expand onto all concrete hosts inheriting from that template (directly or transitively):

```cfg
define service {
    host_name           linux-base
    service_description Disk $KEY$
    check_command       check_nrpe!check_disk!$KEY$ $VALUE1$ $VALUE2$
    duplicate_foreach   _disks
    check_interval      60s
}
```

## 3. Business Process Rules (`bp_rule`)

Supports `&` (AND), `|` (OR), `!` (NOT), `N of: ...`, parentheses, and host/service globs. Both `bp_rule` and legacy `check_command bp_rule!...` work:

```cfg
define service {
    host_name           business-services
    service_description E-Commerce Storefront
    bp_rule             (web-01,HTTP Latency | web-02,HTTP Latency) & db-primary,PostgreSQL Connections
    business_impact     5
    check_interval      15s
}
```

## 4. All 4 Shinken Modulations

```cfg
define checkmodulation {
    checkmodulation_name maint-dummy-check
    check_command        check_dummy!0!Scheduled maintenance window
    check_period         maintenance-window
}

define resultmodulation {
    resultmodulation_name offhours-downgrade
    exit_codes_match      2
    exit_code_modulation  1
    modulation_period     nonworkhours
}

define businessimpactmodulation {
    businessimpactmodulation_name peak-hours-critical
    business_impact               5
    modulation_period             workhours
}

define macromodulation {
    macromodulation_name relaxed-night-thresholds
    modulation_period    nonworkhours
    _WARN_MS             400
    _CRIT_MS             1000
}
```

Attach on host/service with `check_modulations`, `result_modulations`, `business_impact_modulations`, `macro_modulations`.

## 5. Multi-Channel Notification Ways & Extended Info

```cfg
define notificationway {
    notificationway_name          pager-critical-24x7
    host_notification_period      24x7
    service_notification_period   24x7
    host_notification_options     d,u,r
    service_notification_options  c,r
    host_notification_commands    notify-webhook
    service_notification_commands notify-webhook
    min_business_impact           4
}

define contact {
    contact_name     oncall-sre
    email            sre@example.com
    notificationways email-workhours,pager-critical-24x7
}

define hostextinfo {
    host_name      app-eu-01
    notes          Primary EU storefront ingress
    notes_url      https://runbooks.example.com/app-eu-01
    action_url     https://grafana.example.com/d/app-eu-01
    icon_image     server.svg
    2d_coords      320,220
}
```

## 6. TimePeriods & Calendar Exceptions

```cfg
define timeperiod {
    timeperiod_name workhours-fr
    monday          08:00-19:00
    tuesday         08:00-19:00
    wednesday       08:00-19:00
    thursday        08:00-19:00
    friday          08:00-19:00
    exclude         fr-holidays
}

define timeperiod {
    timeperiod_name    fr-holidays
    january 1          00:00-24:00
    monday 1 september 00:00-24:00
    2026-12-25         00:00-24:00
}
```
