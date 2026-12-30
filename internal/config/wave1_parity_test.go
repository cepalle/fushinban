// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave1_GlobalSettingsParsingAndDispatch(t *testing.T) {
	cfgText := `
interval_length=60
enable_notifications=0
enable_event_handlers=1
enable_flap_detection=0
execute_host_checks=1
execute_service_checks=0
accept_passive_host_checks=1
accept_passive_service_checks=0
check_host_freshness=1
check_service_freshness=1
process_performance_data=0
obsess_over_hosts=1
obsess_over_services=1
host_check_timeout=30
service_check_timeout=45
notification_timeout=20
event_handler_timeout=15
cached_host_check_horizon=10
illegal_object_name_chars=~!$%^&*
illegal_macro_output_chars=~$&|'"<>
use_regexp_matching=1
use_true_regexp_matching=0
enable_environment_macros=1
passive_host_checks_are_soft=1
translate_passive_host_checks=1
global_host_event_handler=notify-host
global_service_event_handler=notify-svc
ocsp_command=ocsp-cmd
ochp_command=ochp-cmd

define command {
    command_name ping
    command_line builtin://check_icmp -H $HOSTADDRESS$
}
define host {
    host_name     h1
    address       127.0.0.1
    check_command ping
}
`
	raw, err := ParseText("shinken.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	gs := cc.GlobalSettings
	if gs.EnableNotifications == nil || *gs.EnableNotifications {
		t.Errorf("EnableNotifications = %v, want false", gs.EnableNotifications)
	}
	if gs.EnableEventHandlers == nil || !*gs.EnableEventHandlers {
		t.Errorf("EnableEventHandlers = %v, want true", gs.EnableEventHandlers)
	}
	if gs.ExecuteServiceChecks == nil || *gs.ExecuteServiceChecks {
		t.Errorf("ExecuteServiceChecks = %v, want false", gs.ExecuteServiceChecks)
	}
	if gs.AcceptPassiveServiceChecks == nil || *gs.AcceptPassiveServiceChecks {
		t.Errorf("AcceptPassiveServiceChecks = %v, want false", gs.AcceptPassiveServiceChecks)
	}
	// Nagios *_timeout directives are always in seconds, never multiplied by interval_length=60.
	if gs.HostCheckTimeout != 30*time.Second || gs.ServiceCheckTimeout != 45*time.Second {
		t.Errorf("timeouts = (%s, %s), want (30s, 45s)", gs.HostCheckTimeout, gs.ServiceCheckTimeout)
	}
	if gs.NotificationTimeout != 20*time.Second || gs.EventHandlerTimeout != 15*time.Second || gs.CachedHostCheckHorizon != 10*time.Second {
		t.Errorf("other durations mismatch: %+v", gs)
	}
	if gs.IllegalObjectNameChars != "~!$%^&*" || gs.IllegalMacroOutputChars != "~$&|'\"<>" {
		t.Errorf("illegal chars mismatch: obj=%q macro=%q", gs.IllegalObjectNameChars, gs.IllegalMacroOutputChars)
	}
	if gs.UseRegexpMatching == nil || !*gs.UseRegexpMatching {
		t.Errorf("UseRegexpMatching = %v, want true", gs.UseRegexpMatching)
	}
	if gs.EnableEnvironmentMacros == nil || !*gs.EnableEnvironmentMacros {
		t.Errorf("EnableEnvironmentMacros = %v, want true", gs.EnableEnvironmentMacros)
	}
	if gs.GlobalHostEventHandler != "notify-host" || gs.GlobalServiceEventHandler != "notify-svc" || gs.OCSPCommand != "ocsp-cmd" || gs.OCHPCommand != "ochp-cmd" {
		t.Errorf("global commands mismatch: %+v", gs)
	}

	plan := cc.BuildDispatchPlan([]domain.SatelliteConfig{{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All"}})
	sl := plan["sched-1"]
	if sl.GlobalSettings.HostCheckTimeout != 30*time.Second || sl.GlobalSettings.EnableNotifications == nil || *sl.GlobalSettings.EnableNotifications {
		t.Errorf("GlobalSettings not propagated into dispatch slice: %+v", sl.GlobalSettings)
	}
}

func TestWave1_RegexTargetingAndErrors(t *testing.T) {
	cfgText := `
use_regexp_matching=1
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define host {
    host_name     web-01
    address       10.0.0.1
    check_command chk
}
define host {
    host_name     web-02
    address       10.0.0.2
    check_command chk
}
define host {
    host_name     db-01
    address       10.0.0.3
    check_command chk
}
define service {
    host_name           ^web-[0-9]+$
    service_description HTTP
    check_command       chk
}
`
	raw, err := ParseText("regex.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	if len(cc.Services) != 2 {
		t.Fatalf("expected 2 services matched by regex, got %d: %+v", len(cc.Services), cc.Services)
	}
	if _, ok := cc.Services[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}]; !ok {
		t.Errorf("missing web-01/HTTP")
	}
	if _, ok := cc.Services[domain.ServiceKey{HostName: "web-02", Description: "HTTP"}]; !ok {
		t.Errorf("missing web-02/HTTP")
	}

	// Invalid RE2 reports an error cleanly.
	bad := strings.ReplaceAll(cfgText, "^web-[0-9]+$", "[unclosed")
	badRes := ValidateText("bad-regex.cfg", bad)
	if badRes.Valid {
		t.Fatalf("expected validation error for invalid regex")
	}
}

func TestWave1_ServiceEscalationExpansionAndServiceGroups(t *testing.T) {
	cfgText := `
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define contact {
    contact_name oncall
    email        oncall@example.com
}
define host {
    host_name     app-1
    address       10.0.0.1
    check_command chk
}
define host {
    host_name     app-2
    address       10.0.0.2
    check_command chk
}
define service {
    host_name           app-1,app-2
    service_description HTTP-80
    check_command       chk
}
define service {
    host_name           app-1,app-2
    service_description HTTP-443
    check_command       chk
}
define service {
    host_name           app-1
    service_description DB
    check_command       chk
}
define servicegroup {
    servicegroup_name web-sg
    members           app-1,HTTP-80,app-2,HTTP-443
}
define servicegroup {
    servicegroup_name db-sg
    members           app-1,DB
}
define servicedependency {
    servicegroup_name           db-sg
    dependent_servicegroup_name web-sg
    execution_failure_criteria  c
}
define serviceescalation {
    host_name           app-1
    service_description HTTP-*,!HTTP-443
    first_notification  2
    contacts            oncall
}
define serviceescalation {
    servicegroup_name   web-sg
    first_notification  3
    contacts            oncall
}
`
	raw, err := ParseText("sg.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	if len(cc.ServiceDeps) != 2 {
		t.Fatalf("expected 2 servicegroup dependencies, got %d: %+v", len(cc.ServiceDeps), cc.ServiceDeps)
	}
	if len(cc.ServiceEscs) != 3 {
		t.Fatalf("expected 3 service escalations (1 wildcard+excl + 2 servicegroup), got %d: %+v", len(cc.ServiceEscs), cc.ServiceEscs)
	}
}

func TestWave1_ImplicitInheritanceAndAdditiveAliases(t *testing.T) {
	cfgText := `
define timeperiod {
    timeperiod_name workhours
    monday          09:00-17:00
}
define timeperiod {
    timeperiod_name 24x7
    monday          00:00-24:00
}
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define contactgroup {
    contactgroup_name cg-a
}
define contactgroup {
    contactgroup_name cg-b
}
define hostgroup {
    hostgroup_name hg-a
}
define hostgroup {
    hostgroup_name hg-b
}
define host {
    name           base-host
    register       0
    contact_groups cg-a
    hostgroup_name hg-a
}
define host {
    use                   base-host
    host_name             srv-1
    address               10.0.0.1
    check_command         chk
    +contactgroups        cg-b
    +hostgroups           hg-b
    notification_period   workhours
    notification_interval 0
}
define service {
    host_name           srv-1
    service_description CPU
    check_command       chk
}
`
	raw, err := ParseText("inh.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	h := cc.Hosts["srv-1"]
	if !slices.Contains(h.ContactGroups, "cg-a") || !slices.Contains(h.ContactGroups, "cg-b") {
		t.Errorf("additive alias contact_groups/+contactgroups failed: %v", h.ContactGroups)
	}
	if !slices.Contains(h.HostGroups, "hg-a") || !slices.Contains(h.HostGroups, "hg-b") {
		t.Errorf("additive alias hostgroup_name/+hostgroups failed: %v", h.HostGroups)
	}
	svc := cc.Services[domain.ServiceKey{HostName: "srv-1", Description: "CPU"}]
	if svc.NotificationPeriod != "workhours" {
		t.Errorf("service NotificationPeriod = %q, want inherited workhours", svc.NotificationPeriod)
	}
	if svc.NotificationInterval != 0 {
		t.Errorf("service NotificationInterval = %s, want inherited 0s", svc.NotificationInterval)
	}
}

func TestWave1_NewFieldsAndDiscoveryRuleShinken24(t *testing.T) {
	cfgText := `
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define host {
    name     linux-server
    register 0
}
define checkmodulation {
    checkmodulation_name fast-check
    check_command        chk
    check_interval       10
    retry_interval       5
    max_check_attempts   4
}
define resultmodulation {
    resultmodulation_name soft-crit
    exit_codes_translate  2:1,3:0
    critical_is_warning   1
}
define poller {
    poller_name         poller-1
    realm               All
    passive             1
    manage_sub_realms   1
    manage_arbiters     1
    data_timeout        30
    max_check_age       120
    min_workers         2
    max_workers         8
    processes_by_worker 4
    poller_tags         dmz,edge
}
define discoveryrule {
    discoveryrule_name linux-auto
    creation_type      host
    os                 linux
    isup               1
    openports          22,80
    +use               linux-server
}
define host {
    host_name                    web-1
    address                      10.0.0.1
    check_command                chk
    poller_tag                   dmz
    reactionner_tag              sms
    obsess_over_host             1
    process_performance_data     0
    retain_status_information    1
    retain_nonstatus_information 0
}
`
	raw, err := ParseText("fields.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	cm := cc.CheckMods["fast-check"]
	if cm.CheckInterval != 10*time.Second || cm.RetryInterval != 5*time.Second || cm.MaxCheckAttempts != 4 {
		t.Errorf("checkmodulation fields mismatch: %+v", cm)
	}
	rm := cc.ResultMods["soft-crit"]
	if !rm.CriticalIsWarning || rm.ExitCodesTranslate[2] != 1 || rm.ExitCodesTranslate[3] != 0 {
		t.Errorf("resultmodulation fields mismatch: %+v", rm)
	}
	if len(cc.Satellites) != 1 || !cc.Satellites[0].Passive || cc.Satellites[0].MinWorkers != 2 || cc.Satellites[0].MaxWorkers != 8 {
		t.Errorf("satellite fields mismatch: %+v", cc.Satellites)
	}
	if len(cc.DiscoveryRules) != 1 {
		t.Fatalf("expected 1 discoveryrule, got %d", len(cc.DiscoveryRules))
	}
	dr := cc.DiscoveryRules[0]
	if dr.CreationType != "host" || dr.OS != "linux" || dr.IsUp == nil || !*dr.IsUp || !slices.Equal(dr.MatchesPorts, []int{22, 80}) || !slices.Equal(dr.UseTemplates, []string{"linux-server"}) {
		t.Errorf("discoveryrule Shinken 2.4 fields mismatch: %+v", dr)
	}
	h := cc.Hosts["web-1"]
	if h.PollerTag != "dmz" || h.ReactionnerTag != "sms" || !h.ObsessOver || h.ProcessPerformanceData == nil || *h.ProcessPerformanceData {
		t.Errorf("host new fields mismatch: %+v", h)
	}
}

func TestWave1_ValidationChecksAndRepoConfigs(t *testing.T) {
	bad := `
define command {
    command_name chk
    command_line builtin://check_dummy 0 OK
}
define host {
    host_name              h1
    address                10.0.0.1
    check_command          chk
    initial_state          bogus
    stalking_options       z
    flap_detection_options q
}
define poller {
    poller_name p1
    realm       MissingRealm
}
`
	res := ValidateText("bad.cfg", bad)
	if res.Valid || len(res.Errors) < 4 {
		t.Fatalf("expected >=4 validation errors, got valid=%v errors=%+v", res.Valid, res.Errors)
	}

	// Ensure existing repo configs still pass validation cleanly.
	for _, dir := range []string{
		filepath.Join("..", "..", "configs", "demo"),
		filepath.Join("..", "..", "configs", "cluster"),
		filepath.Join("testdata", "legacy-nagios"),
		filepath.Join("testdata", "legacy-shinken"),
	} {
		if _, vres, err := LoadDirectory(dir); err != nil || !vres.Valid {
			t.Errorf("LoadDirectory(%s) failed: err=%v errs=%+v", dir, err, vres.Errors)
		}
	}
}

func TestWave1_EmptyRangeDateExceptions(t *testing.T) {
	cfgText := `
define timeperiod {
    timeperiod_name empty-excs
    monday          09:00-17:00
    day 1
    february -1
    december 20 - january 5
    monday 1
}
`
	raw, err := ParseText("tp.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cc, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	tp := cc.TimePeriod["empty-excs"]
	if len(tp.Exceptions) != 4 {
		t.Fatalf("expected 4 empty-range exceptions, got %d: %+v", len(tp.Exceptions), tp.Exceptions)
	}
}

func TestWave1_IllegalObjectNameChars(t *testing.T) {
	bad := `
illegal_object_name_chars=~$&|'\"<>
define timeperiod {
    timeperiod_name tp$bad
    monday          00:00-24:00
}
define realm {
    realm_name r<bad
}
define command {
    command_name cmd&bad
    command_line builtin://check_dummy 0 OK
}
define contact {
    contact_name bob~bad
    email        bob@example.com
}
define contactgroup {
    contactgroup_name cg|bad
}
define hostgroup {
    hostgroup_name hg>bad
}
define servicegroup {
    servicegroup_name sg'bad
}
define host {
    host_name     web$bad
    address       10.0.0.1
    check_command cmd&bad
}
define service {
    host_name           web$bad
    service_description svc~bad
    check_command       cmd&bad
}
`
	res := ValidateText("illegal.cfg", bad)
	if res.Valid {
		t.Fatalf("expected validation errors for illegal_object_name_chars, got valid config")
	}
	wantPrefixes := []string{
		"host:web$bad",
		"service:web$bad/svc~bad",
		"contact:bob~bad",
		"contactgroup:cg|bad",
		"hostgroup:hg>bad",
		"servicegroup:sg'bad",
		"command:cmd&bad",
		"timeperiod:tp$bad",
		"realm:r<bad",
	}
	for _, wantObj := range wantPrefixes {
		found := false
		for _, e := range res.Errors {
			if e.Object == wantObj && strings.Contains(e.Message, "illegal_object_name_chars") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected illegal_object_name_chars error for %q, got errors=%+v", wantObj, res.Errors)
		}
	}

	// Empty illegal_object_name_chars allows those characters cleanly.
	clean := strings.Replace(bad, "illegal_object_name_chars=~$&|'\\\"<>", "illegal_object_name_chars=", 1)
	resClean := ValidateText("allowed.cfg", clean)
	for _, e := range resClean.Errors {
		if strings.Contains(e.Message, "illegal_object_name_chars") {
			t.Errorf("unexpected illegal_object_name_chars error when directive is empty: %+v", e)
		}
	}
}
