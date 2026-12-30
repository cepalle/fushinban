// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestMigrateNagios45ConfigAndGlobals(t *testing.T) {
	legacy := `
interval_length=60
service_check_timeout_state=u
host_down_disable_service_checks=1
service_skip_check_dependency_status=2
service_skip_check_parent_status=3
service_skip_check_host_down_status=-1
host_skip_check_dependency_status=2
allow_empty_hostgroup_assignment=1
soft_state_dependencies=1
use_timezone=Europe/Paris
date_format=iso8601
keep_unknown_macros=0
admin_email=admin@example.com
admin_pager=+33100000000
host_freshness_check_interval=60
service_freshness_check_interval=30
additional_freshness_latency=15
auto_reschedule_checks=1
auto_rescheduling_interval=30
auto_rescheduling_window=180
enable_predictive_host_dependency_checks=1
enable_predictive_service_dependency_checks=1
max_concurrent_checks=200
max_check_result_file_age=3600
use_retained_program_state=1
use_retained_scheduling_info=1
retained_host_attribute_mask=7
retained_service_attribute_mask=15
log_rotation_method=d
log_notifications=1
log_service_retries=0
log_host_retries=0
log_event_handlers=1
log_initial_states=1
log_external_commands=1
log_passive_checks=1
log_long_plugin_output=1
escape_html_tags=1

define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define contact {
    contact_name                 oncall
    email                        oncall@example.com
    address1                     +33600000001
    address2                     +33600000002
    address3                     +33600000003
    address4                     +33600000004
    address5                     +33600000005
    address6                     +33600000006
    minimum_value                3
    retain_status_information    1
    retain_nonstatus_information 0
}
define hostgroup {
    hostgroup_name empty-hg
    alias          Empty Group
    notes          hg notes
    notes_url      https://docs/hg
    action_url     https://runbook/hg
}
define servicegroup {
    servicegroup_name api-sg
    alias             API SG
    notes             sg notes
    notes_url         https://docs/sg
    action_url        https://runbook/sg
}
define host {
    host_name     app-1
    address       10.0.0.1
    check_command chk
    importance    5
    stalk_on      o,d,N
}
define service {
    host_name           app-1
    service_description DB
    check_command       chk
    hourly_value        4
    stalk_on            w,c,N
}
define service {
    host_name           app-1
    service_description API
    parents             DB
    servicegroups       api-sg
    check_command       chk
}
define service {
    hostgroup_name      empty-hg
    service_description OrphanAllowed
    check_command       chk
}
`
	rep, err := MigrateLegacyText("nagios.cfg", legacy, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected valid migrated Nagios 4.5 config, errors=%+v", rep.Validation.Errors)
	}

	mainCfg := rep.Files[0].Content
	for _, want := range []string{
		"service_check_timeout_state=u",
		"host_down_disable_service_checks=1",
		"service_skip_check_dependency_status=2",
		"service_skip_check_parent_status=3",
		"service_skip_check_host_down_status=-1",
		"host_skip_check_dependency_status=2",
		"allow_empty_hostgroup_assignment=1",
		"soft_state_dependencies=1",
		"use_timezone=Europe/Paris",
		"date_format=iso8601",
		"keep_unknown_macros=0",
		"admin_email=admin@example.com",
		"admin_pager=+33100000000",
		"host_freshness_check_interval=60",
		"service_freshness_check_interval=30",
		"additional_freshness_latency=15",
		"auto_reschedule_checks=1",
		"auto_rescheduling_interval=30",
		"auto_rescheduling_window=180",
		"enable_predictive_host_dependency_checks=1",
		"enable_predictive_service_dependency_checks=1",
		"max_concurrent_checks=200",
		"max_check_result_file_age=3600",
		"use_retained_program_state=1",
		"use_retained_scheduling_info=1",
		"retained_host_attribute_mask=7",
		"retained_service_attribute_mask=15",
		"log_rotation_method=d",
		"log_notifications=1",
		"log_long_plugin_output=1",
		"escape_html_tags=1",
	} {
		if !strings.Contains(mainCfg, want) {
			t.Errorf("expected %q in migrated shinken.cfg:\n%s", want, mainCfg)
		}
	}

	for _, want := range []string{
		"importance",
		"minimum_importance",
		"stalking_options",
		"o,d,N",
		"w,c,N",
		"parents",
		"DB",
		"address1",
		"address6",
		"notes_url",
		"https://docs/hg",
		"https://docs/sg",
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Errorf("expected %q in CombinedCfg:\n%s", want, rep.CombinedCfg)
		}
	}

	// Verify round-trip write + reload preserves Nagios 4.5 fields & uppercase 'N'.
	outDir := t.TempDir()
	val, err := WriteMigratedDirectory(outDir, rep)
	if err != nil || !val.Valid {
		t.Fatalf("WriteMigratedDirectory failed: err=%v errs=%+v", err, val.Errors)
	}
	reloaded, rval, err := config.LoadDirectory(outDir)
	if err != nil || !rval.Valid {
		t.Fatalf("LoadDirectory failed: err=%v errs=%+v", err, rval.Errors)
	}
	if got := reloaded.Hosts["app-1"]; got.Importance != 5 || !domain.StalkingOptionAllowed(got.StalkingOptions, "N") {
		t.Errorf("reloaded host mismatch: imp=%d stalk=%v", got.Importance, got.StalkingOptions)
	}
	if got := reloaded.Services[domain.ServiceKey{HostName: "app-1", Description: "API"}]; !slices.Equal(got.Parents, []domain.ServiceKey{{HostName: "app-1", Description: "DB"}}) {
		t.Errorf("reloaded service.parents = %v, want [DB]", got.Parents)
	}
	if got := reloaded.Services[domain.ServiceKey{HostName: "app-1", Description: "DB"}]; got.Importance != 4 {
		t.Errorf("reloaded service hourly_value->importance = %d, want 4", got.Importance)
	}
	if got := reloaded.Contacts["oncall"]; len(got.Addresses) != 6 || got.MinimumImportance != 3 {
		t.Errorf("reloaded contact mismatch: %+v", got)
	}
	if got := reloaded.HostGrp["empty-hg"]; got.NotesURL != "https://docs/hg" {
		t.Errorf("reloaded hostgroup mismatch: %+v", got)
	}
}

func TestLoadSyntheticObjectsCache(t *testing.T) {
	cache := `########################################
#       NAGIOS OBJECT CACHE FILE
########################################
define timeperiod {
	timeperiod_name	24x7
	alias	24 Hours
	sunday	00:00-24:00
	monday	00:00-24:00
	tuesday	00:00-24:00
	wednesday	00:00-24:00
	thursday	00:00-24:00
	friday	00:00-24:00
	saturday	00:00-24:00
}
define command {
	command_name	check_ping
	command_line	/usr/lib/nagios/plugins/check_ping -H $HOSTADDRESS$ -w 100.0,20% -c 500.0,60% -p 3
}
define host {
	host_name	web-01
	alias	Web 01
	address	10.1.0.1
	check_command	check_ping
	check_period	24x7
	check_interval	5.000000
	retry_interval	1.000000
	max_check_attempts	3
	notification_interval	30.000000
	notification_period	24x7
	importance	2
}
define service {
	host_name	web-01
	service_description	HTTP
	check_command	check_ping
	check_period	24x7
	check_interval	5.000000
	retry_interval	1.000000
	max_check_attempts	3
	notification_interval	30.000000
	notification_period	24x7
	parents	HTTP
}
`
	// Fix self-parent in synthetic objects.cache with a real parent service.
	cache = strings.Replace(cache, "\tparents\tHTTP\n", "", 1)

	rep, err := MigrateLegacyText("objects.cache", cache, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText(objects.cache): %v", err)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected valid migrated objects.cache, errors=%+v", rep.Validation.Errors)
	}
	if rep.ObjectCounts["hosts"] != 1 || rep.ObjectCounts["services"] != 1 {
		t.Fatalf("unexpected counts from objects.cache: %+v", rep.ObjectCounts)
	}
	if !strings.Contains(rep.CombinedCfg, "builtin://check_icmp") {
		t.Errorf("expected check_ping rewritten to builtin://check_icmp in objects.cache:\n%s", rep.CombinedCfg)
	}
}
