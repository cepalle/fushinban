// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"strings"
	"testing"
)

func TestGlobalDirectivesPreservedAndObsoletePathsOmitted(t *testing.T) {
	legacy := `
interval_length=60
enable_notifications=1
enable_flap_detection=0
host_check_timeout=30
service_check_timeout=45
use_regexp_matching=1
enable_environment_macros=1
illegal_macro_output_chars=~$&|'"<>
status_file=/var/log/nagios/status.dat
log_file=/var/log/nagios/nagios.log
$USER1$=/usr/lib/nagios/plugins

define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define host {
    host_name     h1
    address       10.0.0.1
    check_command chk
}
`
	rep, err := MigrateLegacyText("nagios.cfg", legacy, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	mainCfg := rep.Files[0].Content
	for _, want := range []string{
		"enable_notifications=1",
		"enable_flap_detection=0",
		"host_check_timeout=30",
		"service_check_timeout=45",
		"use_regexp_matching=1",
		"enable_environment_macros=1",
		"illegal_macro_output_chars=~$&|'\"<>",
		"$USER1$=/usr/lib/nagios/plugins",
	} {
		if !strings.Contains(mainCfg, want) {
			t.Errorf("expected migrated shinken.cfg to contain %q\n%s", want, mainCfg)
		}
	}
	for _, unwanted := range []string{"status_file=", "log_file="} {
		if strings.Contains(mainCfg, unwanted) {
			t.Errorf("did not expect obsolete path directive %q in migrated shinken.cfg\n%s", unwanted, mainCfg)
		}
	}
}

func TestSupportedDirectivesPreservedAndContactAuthWarned(t *testing.T) {
	legacy := `
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define contact {
    contact_name        admin1
    email               admin@example.com
    can_submit_commands 1
    is_admin            1
    password            secret
}
define host {
    name     linux-server
    register 0
}
define host {
    host_name                    h1
    address                      10.0.0.1
    check_command                chk
    poller_tag                   dmz
    reactionner_tag              sms
    obsess_over_host             1
    process_perf_data            0
    retain_status_information    1
    retain_nonstatus_information 0
}
define poller {
    poller_name         p1
    realm               All
    passive             1
    manage_sub_realms   1
    manage_arbiters     1
    data_timeout        30
    max_check_age       120
    min_workers         2
    max_workers         8
    processes_by_worker 4
}
define checkmodulation {
    checkmodulation_name          fast
    check_command                 chk
    fushinban_check_interval      1
    fushinban_retry_interval      0.5
    fushinban_max_check_attempts  4
}
define resultmodulation {
    resultmodulation_name           soft
    fushinban_exit_codes_translate  2:1,3:0
    fushinban_critical_is_warning   1
}
define discoveryrule {
    discoveryrule_name linux-auto
    creation_type      host
    os                 linux
    isup               1
    +use               linux-server
}
`
	opts := DefaultMigrateOptions()
	opts.IncludeSatellites = true
	rep, err := MigrateLegacyText("shinken.cfg", legacy, opts)
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected valid migrated config, errors=%+v", rep.Validation.Errors)
	}
	for _, want := range []string{
		"poller_tag", "dmz",
		"reactionner_tag", "sms",
		"obsess_over_host",
		"process_perf_data",
		"retain_status_information",
		"retain_nonstatus_information",
		"passive",
		"manage_sub_realms",
		"manage_arbiters",
		"data_timeout",
		"can_submit_commands",
		"max_check_age",
		"min_workers",
		"max_workers",
		"processes_by_worker",
		"exit_codes_translate", "2:1,3:0",
		"critical_is_warning",
		"creation_type", "host",
		"os", "linux",
		"isup",
		"+use", "linux-server",
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Errorf("expected preserved directive/value %q in CombinedCfg\n%s", want, rep.CombinedCfg)
		}
	}
	warnedAuth := map[string]bool{}
	for _, w := range rep.Warnings {
		for _, key := range []string{"is_admin", "password"} {
			if strings.Contains(w.Before, key) && strings.Contains(w.Message, "RBAC") {
				warnedAuth[key] = true
			}
		}
	}
	for _, key := range []string{"is_admin", "password"} {
		if !warnedAuth[key] {
			t.Errorf("expected RBAC warning for %s, got warnings=%+v", key, rep.Warnings)
		}
	}
}

func TestPluginRewritesAndBuiltinBrokerModules(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"http_full", `/usr/lib/nagios/plugins/check_http -H web.local -I 10.0.0.1 --sni -j POST -P '{"ok":true}' -T application/json -a u:p -r "ok" -R "OK" -k "X-Key: 1" --header "X-Two: 2"`, `builtin://check_http -H web.local -I 10.0.0.1 --sni -j POST -P "{\"ok\":true}" -T application/json -a u:p -r ok -R OK --header "X-Key: 1" --header "X-Two: 2"`},
		{"tcp_full", `/usr/lib/nagios/plugins/check_tcp -H 10.0.0.1 -p 443 -s "PING\r\n" -e "PONG" -q "QUIT\r\n" -S`, `builtin://check_tcp -H 10.0.0.1 -p 443 -s PING\r\n -e PONG -q QUIT\r\n -S`},
		{"dns_full", `/usr/lib/nagios/plugins/check_dns -H example.com -s 8.8.8.8 -q A -A -a 1.2.3.4`, `builtin://check_dns -H example.com -s 8.8.8.8 -q A -A -a 1.2.3.4`},
		{"smtp_full", `/usr/lib/nagios/plugins/check_smtp -H mail.local -p 587 -S -A PLAIN -U u -P p -C "NOOP"`, `builtin://check_smtp -H mail.local -p 587 --starttls -A PLAIN -U u -P p -C NOOP`},
		{"ssh_full", `/usr/lib/nagios/plugins/check_ssh -H 10.0.0.1 -p 22 -r OpenSSH_9.6`, `builtin://check_ssh -H 10.0.0.1 -p 22 -r OpenSSH_9.6`},
		{"snmp_v1", `/usr/lib/nagios/plugins/check_snmp -H 10.0.0.1 -P 1 -C public -o 1.3.6.1.2.1.1.3.0`, `builtin://check_snmp -H 10.0.0.1 -P 1 -C public -o 1.3.6.1.2.1.1.3.0`},
		{"snmp_v2c", `/usr/lib/nagios/plugins/check_snmp -H 10.0.0.1 -P 2c -C public -o 1.3.6.1.2.1.1.3.0`, `builtin://check_snmp -H 10.0.0.1 -P 2c -C public -o 1.3.6.1.2.1.1.3.0`},
	}
	for _, tc := range cases {
		after, conv, warn := convertLegacyCommandLine("command:"+tc.name, tc.in)
		if conv == nil || warn != nil {
			t.Errorf("%s: expected clean conversion without warning, conv=%+v warn=%+v", tc.name, conv, warn)
		}
		if after != tc.want {
			t.Errorf("%s:\n got: %q\nwant: %q", tc.name, after, tc.want)
		}
	}

	legacyMods := `
define module {
    module_name status-dat
    module_type status_dat
}
define module {
    module_name simple-log
    module_type simple_log
}
define module {
    module_name service-perfdata
    module_type service_perfdata
}
define module {
    module_name host-perfdata
    module_type host_perfdata
}
define module {
    module_name perfdata-file
    module_type perfdata_file
}
define module {
    module_name syslog-out
    module_type syslog
}
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define host {
    host_name     h1
    address       10.0.0.1
    check_command chk
}
`
	rep, err := MigrateLegacyText("mods.cfg", legacyMods, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	for _, want := range []string{
		"FUSHINBAN_BROKER_MODULES=status-dat",
		"FUSHINBAN_BROKER_MODULES=nagios-log",
		"FUSHINBAN_BROKER_MODULES=service-perfdata",
		"FUSHINBAN_BROKER_MODULES=host-perfdata",
		"FUSHINBAN_BROKER_MODULES=perfdata-file",
		"FUSHINBAN_BROKER_MODULES=syslog",
	} {
		found := false
		for _, c := range rep.Conversions {
			if c.Category == "module" && strings.Contains(c.After, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected module conversion mentioning %q, got conversions=%+v", want, rep.Conversions)
		}
	}
}
