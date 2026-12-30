// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave6_Nagios4ObjectsAndGlobals(t *testing.T) {
	cfgText := `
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
max_concurrent_checks=250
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
    address2                     sip:oncall@pbx
    minimum_importance           3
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
    servicegroup_name web-sg
    alias             Web SG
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
    servicegroups       web-sg
    check_command       chk
}
define service {
    hostgroup_name      empty-hg
    service_description OrphanAllowed
    check_command       chk
}
`
	raw, err := ParseText("nagios4.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}

	gs := cc.GlobalSettings
	if gs.ServiceCheckTimeoutState != "u" || gs.UseTimezone != "Europe/Paris" || gs.DateFormat != "iso8601" {
		t.Errorf("string globals mismatch: %+v", gs)
	}
	if gs.AdminEmail != "admin@example.com" || gs.AdminPager != "+33100000000" || gs.LogRotationMethod != "d" {
		t.Errorf("admin/log globals mismatch: %+v", gs)
	}
	if gs.HostFreshnessCheckInterval != 60*time.Second || gs.ServiceFreshnessCheckInterval != 30*time.Second || gs.AdditionalFreshnessLatency != 15*time.Second {
		t.Errorf("freshness durations mismatch: %+v", gs)
	}
	if gs.AutoReschedulingInterval != 30*time.Second || gs.AutoReschedulingWindow != 180*time.Second || gs.MaxCheckResultFileAge != 3600*time.Second {
		t.Errorf("reschedule/age durations mismatch: %+v", gs)
	}
	if gs.ServiceSkipCheckDependencyStatus == nil || *gs.ServiceSkipCheckDependencyStatus != 2 || gs.ServiceSkipCheckHostDownStatus == nil || *gs.ServiceSkipCheckHostDownStatus != -1 {
		t.Errorf("skip check status mismatch: %+v", gs)
	}
	if gs.KeepUnknownMacros == nil || *gs.KeepUnknownMacros {
		t.Errorf("KeepUnknownMacros = %v, want false", gs.KeepUnknownMacros)
	}
	if gs.MaxConcurrentChecks != 250 || gs.RetainedHostAttributeMask != 7 || gs.RetainedServiceAttributeMask != 15 {
		t.Errorf("int globals mismatch: %+v", gs)
	}

	c := cc.Contacts["oncall"]
	if !slices.Equal(c.Addresses, []string{"+33600000001", "sip:oncall@pbx"}) || c.MinimumImportance != 3 {
		t.Errorf("contact fields mismatch: %+v", c)
	}
	if c.RetainStatusInformation == nil || !*c.RetainStatusInformation || c.RetainNonStatusInformation == nil || *c.RetainNonStatusInformation {
		t.Errorf("contact retain flags mismatch: %+v", c)
	}

	hg := cc.HostGrp["empty-hg"]
	if hg.Notes != "hg notes" || hg.NotesURL != "https://docs/hg" || hg.ActionURL != "https://runbook/hg" {
		t.Errorf("hostgroup metadata mismatch: %+v", hg)
	}
	sg := cc.ServiceGrp["web-sg"]
	if sg.Notes != "sg notes" || sg.NotesURL != "https://docs/sg" || sg.ActionURL != "https://runbook/sg" {
		t.Errorf("servicegroup metadata mismatch: %+v", sg)
	}

	h := cc.Hosts["app-1"]
	if h.Importance != 5 || !domain.StalkingOptionAllowed(h.StalkingOptions, "N") || !domain.StalkingOptionAllowed(h.StalkingOptions, "o") || domain.StalkingOptionAllowed(h.StalkingOptions, "u") {
		t.Errorf("host importance/stalk_on mismatch: imp=%d stalk=%v", h.Importance, h.StalkingOptions)
	}
	if domain.StalkingOptionAllowed([]string{"n"}, "N") {
		t.Errorf("lowercase 'n' must disable stalking including uppercase 'N'")
	}

	apiSvc := cc.Services[domain.ServiceKey{HostName: "app-1", Description: "API"}]
	if !slices.Equal(apiSvc.Parents, []string{"DB"}) {
		t.Errorf("service.parents = %v, want [DB]", apiSvc.Parents)
	}
	dbSvc := cc.Services[domain.ServiceKey{HostName: "app-1", Description: "DB"}]
	if dbSvc.Importance != 4 || !domain.StalkingOptionAllowed(dbSvc.StalkingOptions, "N") {
		t.Errorf("service hourly_value/stalk_on mismatch: imp=%d stalk=%v", dbSvc.Importance, dbSvc.StalkingOptions)
	}

	// Detect circular service.parents!
	cyc := `
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define host {
    host_name     app-1
    address       10.0.0.1
    check_command chk
}
define service {
    host_name           app-1
    service_description A
    parents             B
    check_command       chk
}
define service {
    host_name           app-1
    service_description B
    parents             A
    check_command       chk
}
`
	cycRes := ValidateText("cycle.cfg", cyc)
	foundCycle := false
	for _, e := range cycRes.Errors {
		if strings.Contains(e.Message, "circular service parent") {
			foundCycle = true
			break
		}
	}
	if cycRes.Valid || !foundCycle {
		t.Fatalf("expected circular service parent error, got valid=%v errors=%+v", cycRes.Valid, cycRes.Errors)
	}
}
