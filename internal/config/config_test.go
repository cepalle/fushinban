// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestCompile_InheritanceExpansionAndValidation(t *testing.T) {
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	alias           Always
	sunday          00:00-24:00
	monday          00:00-24:00
}

define command {
	command_name check_dummy
	command_line builtin://check_dummy $ARG1$ $ARG2$
}

define hostgroup {
	hostgroup_name web
	alias          Web Servers
}

define host {
	name                   generic-host
	register               0
	check_command          check_dummy!0!OK
	check_period           24x7
	notification_period    24x7
	hostgroups             base
	_TIER                  infra
}

define host {
	name                   linux-host
	use                    generic-host
	register               0
	hostgroups             +linux
	business_impact        4
}

define host {
	use                    linux-host
	host_name              web-01
	address                10.0.0.1
	hostgroups             +web
	_TIER                  edge
}

define host {
	use                    linux-host
	host_name              web-02
	address                10.0.0.2
	hostgroups             +web
	parents                web-01
}

define service {
	hostgroup_name         web
	host_name              !web-02
	service_description    HTTP
	check_command          check_dummy!0!HTTP OK
	check_period           24x7
	notification_period    24x7
}

define service {
	host_name              web-01
	service_description    Storefront BP
	bp_rule                (web-01,HTTP | web-02)
	check_period           24x7
	notification_period    24x7
}
`
	raw, err := ParseText("test.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}
	w1 := cfg.Hosts["web-01"]
	if w1.BusinessImpact != domain.ImpactTop {
		t.Fatalf("expected inherited BI=4, got %d", w1.BusinessImpact)
	}
	if w1.CustomVars["_TIER"] != "edge" {
		t.Fatalf("expected overridden _TIER=edge, got %q", w1.CustomVars["_TIER"])
	}
	if len(w1.HostGroups) != 3 {
		t.Fatalf("expected 3 additive hostgroups (base,linux,web), got %v", w1.HostGroups)
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}]; !ok {
		t.Fatal("expected HTTP service on web-01")
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "web-02", Description: "HTTP"}]; ok {
		t.Fatal("expected !web-02 exclusion to prevent HTTP service on web-02")
	}
	bp := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "Storefront BP"}]
	if bp.BPRule != "(web-01,HTTP | web-02)" {
		t.Fatalf("unexpected bp_rule: %q", bp.BPRule)
	}
	if len(cfg.Hash) != 16 {
		t.Fatalf("expected 16-char hash, got %q", cfg.Hash)
	}
}

func TestValidate_DetectsErrors(t *testing.T) {
	bad := `
define host {
	name     a
	use      b
	register 0
}
define host {
	name     b
	use      a
	register 0
}
define host {
	host_name bad
	use       a
}
`
	res := ValidateText("bad.cfg", bad)
	if res.Valid || len(res.Errors) == 0 {
		t.Fatalf("expected cycle error, got %+v", res)
	}
	if !strings.Contains(res.Errors[0].Message, "circular") {
		t.Fatalf("expected circular inheritance message, got %q", res.Errors[0].Message)
	}

	badBP := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	check_command ok
	check_period 24x7
	notification_period 24x7
	parents h2
}
define host {
	host_name h2
	check_command ok
	check_period 24x7
	notification_period 24x7
	parents h1
}
define service {
	host_name h1
	service_description badbp
	bp_rule (h1 &
	check_period 24x7
	notification_period 24x7
}
`
	res2 := ValidateText("badbp.cfg", badBP)
	if res2.Valid || len(res2.Errors) < 2 {
		t.Fatalf("expected parent cycle and bp_rule errors, got %+v", res2.Errors)
	}
}

func TestCompile_ModulationsEventHandlerAndDiscoveryRules(t *testing.T) {
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	sunday          00:00-24:00
	monday          00:00-24:00
	tuesday         00:00-24:00
	wednesday       00:00-24:00
	thursday        00:00-24:00
	friday          00:00-24:00
	saturday        00:00-24:00
}

define timeperiod {
	timeperiod_name nonworkhours
	monday          00:00-09:00,17:00-24:00
}

define realm {
	realm_name EU
}

define command {
	command_name check_http
	command_line builtin://check_http -H $HOSTADDRESS$ -w $_SERVICEWARN$
}

define command {
	command_name check_http_light
	command_line builtin://check_dummy 0 OK
}

define command {
	command_name restart_service
	command_line builtin://remediate_log restart $SERVICEDESC$
}

define checkmodulation {
	checkmodulation_name  night_light_check
	check_command         check_http_light
	check_period          nonworkhours
}

define resultmodulation {
	resultmodulation_name night_crit_to_warn
	exit_codes_match      2, 3
	exit_code_modulation  1
	modulation_period     nonworkhours
}

define businessimpactmodulation {
	businessimpactmodulation_name night_low_impact
	business_impact               1
	modulation_period             nonworkhours
}

define macromodulation {
	macromodulation_name  night_relaxed_thresholds
	modulation_period     nonworkhours
	_WARN                 250
	_CRIT                 500
}

define host {
	name                        linux-web-tpl
	register                    0
	check_command               check_http
	check_period                24x7
	notification_period         24x7
	event_handler               restart_service!host
	result_modulations          night_crit_to_warn
	business_impact_modulations night_low_impact
}

define host {
	use                         linux-web-tpl
	host_name                   web-eu-01
	address                     10.10.0.1
	realm                       EU
	check_modulations           night_light_check
	macro_modulations           night_relaxed_thresholds
}

define host {
	use                         linux-web-tpl
	host_name                   web-eu-02
	address                     10.10.0.2
	event_handler_enabled       0
}

define service {
	host_name                   web-eu-01
	service_description         HTTP
	check_command               check_http
	check_period                24x7
	notification_period         24x7
	event_handler               restart_service!nginx
	check_modulations           night_light_check
	result_modulations          night_crit_to_warn
	business_impact_modulations night_low_impact
	macro_modulations           night_relaxed_thresholds
}

define service {
	host_name                   web-eu-02
	service_description         Ping
	check_command               check_http_light
	check_period                24x7
	notification_period         24x7
}

define discoveryrule {
	discoveryrule_name  web_linux
	matches_ports       22, 80, 443
	matches_banner      nginx
	host_template       linux-web-tpl
	add_host_groups     web, linux
	add_services        HTTP, SSH
	realm               EU
}
`
	raw, err := ParseText("v2.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}

	// Verify Counts()
	counts := cfg.Counts()
	if counts["check_modulations"] != 1 ||
		counts["result_modulations"] != 1 ||
		counts["business_impact_modulations"] != 1 ||
		counts["macro_modulations"] != 1 ||
		counts["discovery_rules"] != 1 {
		t.Fatalf("unexpected counts: %+v", counts)
	}

	// Verify CheckModulation
	cm := cfg.CheckMods["night_light_check"]
	if cm.CheckCommand != "check_http_light" || cm.CheckPeriod != "nonworkhours" {
		t.Fatalf("unexpected CheckModulation: %+v", cm)
	}

	// Verify ResultModulation
	rm := cfg.ResultMods["night_crit_to_warn"]
	if len(rm.ExitCodesMatch) != 2 || rm.ExitCodesMatch[0] != 2 || rm.ExitCodesMatch[1] != 3 || rm.ExitCodeModulation != 1 || rm.ModulationPeriod != "nonworkhours" {
		t.Fatalf("unexpected ResultModulation: %+v", rm)
	}

	// Verify BusinessImpactModulation
	bm := cfg.BIMods["night_low_impact"]
	if bm.BusinessImpact != domain.ImpactLow || bm.ModulationPeriod != "nonworkhours" {
		t.Fatalf("unexpected BIModulation: %+v", bm)
	}

	// Verify MacroModulation
	mm := cfg.MacroMods["night_relaxed_thresholds"]
	if mm.ModulationPeriod != "nonworkhours" || mm.Macros["_WARN"] != "250" || mm.Macros["_CRIT"] != "500" {
		t.Fatalf("unexpected MacroModulation: %+v", mm)
	}

	// Verify DiscoveryRule
	if len(cfg.DiscoveryRules) != 1 {
		t.Fatalf("expected 1 discovery rule, got %d", len(cfg.DiscoveryRules))
	}
	dr := cfg.DiscoveryRules[0]
	if dr.Name != "web_linux" || len(dr.MatchesPorts) != 3 || dr.MatchesPorts[2] != 443 || dr.MatchesBanner != "nginx" || dr.HostTemplate != "linux-web-tpl" || len(dr.AddHostGroups) != 2 || len(dr.AddServices) != 2 || dr.Realm != "EU" {
		t.Fatalf("unexpected DiscoveryRule: %+v", dr)
	}

	// Verify Host directives & event_handler_enabled default + explicit override
	h1 := cfg.Hosts["web-eu-01"]
	if h1.EventHandler != "restart_service!host" || !h1.EventHandlerEnabled {
		t.Fatalf("expected inherited event_handler enabled=true on web-eu-01, got %q enabled=%v", h1.EventHandler, h1.EventHandlerEnabled)
	}
	if len(h1.CheckModulations) != 1 || len(h1.ResultModulations) != 1 || len(h1.BIModulations) != 1 || len(h1.MacroModulations) != 1 {
		t.Fatalf("unexpected host modulations on web-eu-01: %+v", h1)
	}
	h2 := cfg.Hosts["web-eu-02"]
	if h2.EventHandler != "restart_service!host" || h2.EventHandlerEnabled {
		t.Fatalf("expected explicit event_handler_enabled=false on web-eu-02, got %q enabled=%v", h2.EventHandler, h2.EventHandlerEnabled)
	}

	// Verify Service directives
	s1 := cfg.Services[domain.ServiceKey{HostName: "web-eu-01", Description: "HTTP"}]
	if s1.EventHandler != "restart_service!nginx" || !s1.EventHandlerEnabled {
		t.Fatalf("expected service event_handler enabled=true, got %q enabled=%v", s1.EventHandler, s1.EventHandlerEnabled)
	}
	if len(s1.CheckModulations) != 1 || len(s1.ResultModulations) != 1 || len(s1.BIModulations) != 1 || len(s1.MacroModulations) != 1 {
		t.Fatalf("unexpected service modulations: %+v", s1)
	}
	s2 := cfg.Services[domain.ServiceKey{HostName: "web-eu-02", Description: "Ping"}]
	if s2.EventHandler != "" || s2.EventHandlerEnabled {
		t.Fatalf("expected default event_handler_enabled=false when event_handler unset, got %q enabled=%v", s2.EventHandler, s2.EventHandlerEnabled)
	}

	// Verify BuildDispatchPlan includes modulations & discovery rules
	plan := cfg.BuildDispatchPlan([]domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All"},
	})
	slice, ok := plan["sched-1"]
	if !ok {
		t.Fatal("expected dispatch slice for sched-1")
	}
	if len(slice.CheckModulations) != 1 || len(slice.ResultModulations) != 1 || len(slice.BIModulations) != 1 || len(slice.MacroModulations) != 1 || len(slice.DiscoveryRules) != 1 {
		t.Fatalf("dispatch slice missing modulations/discovery rules: %+v", slice)
	}

	// Verify canonical hash changes when a modulation changes
	modified := strings.Replace(cfgText, "exit_code_modulation  1", "exit_code_modulation  0", 1)
	raw2, err := ParseText("v2-mod.cfg", modified)
	if err != nil {
		t.Fatalf("ParseText modified: %v", err)
	}
	cfg2, res2, err := Compile(raw2)
	if err != nil || !res2.Valid {
		t.Fatalf("Compile modified failed: %v %+v", err, res2.Errors)
	}
	if cfg2.Hash == cfg.Hash {
		t.Fatalf("expected canonical hash to change when resultmodulation changes, both=%q", cfg.Hash)
	}
}

func TestValidate_ModulationsEventHandlerAndDiscoveryErrors(t *testing.T) {
	badCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name check_ok
	command_line builtin://check_dummy 0 OK
}
define checkmodulation {
	checkmodulation_name  bad_cm
	check_command         no_such_cmd
	check_period          no_such_period
}
define resultmodulation {
	resultmodulation_name bad_rm_period
	exit_codes_match      2
	exit_code_modulation  1
	modulation_period     missing_tp
}
define resultmodulation {
	resultmodulation_name bad_rm_ints
	exit_codes_match      notanint
	exit_code_modulation  1
}
define businessimpactmodulation {
	businessimpactmodulation_name bad_bi_range
	business_impact               9
	modulation_period             24x7
}
define businessimpactmodulation {
	businessimpactmodulation_name bad_bi_period
	business_impact               4
	modulation_period             ghost_tp
}
define macromodulation {
	macromodulation_name  bad_mm_period
	modulation_period     ghost_tp
	_THRESHOLD            99
}
define discoveryrule {
	discoveryrule_name  bad_disc
	matches_ports       80
	host_template       missing_tpl
	realm               missing_realm
}
define discoveryrule {
	discoveryrule_name  bad_disc_port
	matches_ports       70000
}
define host {
	host_name                   h1
	check_command               check_ok
	check_period                24x7
	notification_period         24x7
	event_handler               missing_eh_cmd
	check_modulations           missing_cm
	result_modulations          missing_rm
	business_impact_modulations missing_bm
	macro_modulations           missing_mm
}
define service {
	host_name                   h1
	service_description         HTTP
	check_command               check_ok
	check_period                24x7
	notification_period         24x7
	event_handler               missing_svc_eh
	check_modulations           missing_cm
	result_modulations          missing_rm
	business_impact_modulations missing_bm
	macro_modulations           missing_mm
}
`
	res := ValidateText("bad_v2.cfg", badCfg)
	if res.Valid {
		t.Fatal("expected validation failure for broken modulations, event_handler, and discoveryrule")
	}

	var msgs []string
	for _, e := range res.Errors {
		msgs = append(msgs, e.Object+": "+e.Message)
	}
	joined := strings.Join(msgs, "\n")

	expectedSubstrings := []string{
		`unknown check_command "no_such_cmd"`,
		`unknown check_period "no_such_period"`,
		`unknown modulation_period "missing_tp"`,
		`invalid exit_codes_match`,
		`must be an integer between 0 and 5`,
		`unknown modulation_period "ghost_tp"`,
		`unknown host_template "missing_tpl"`,
		`unknown realm "missing_realm"`,
		`out of valid range 1..65535`,
		`unknown event_handler "missing_eh_cmd"`,
		`unknown event_handler "missing_svc_eh"`,
		`unknown check_modulation "missing_cm"`,
		`unknown result_modulation "missing_rm"`,
		`unknown business_impact_modulation "missing_bm"`,
		`unknown macro_modulation "missing_mm"`,
	}
	for _, sub := range expectedSubstrings {
		if !strings.Contains(joined, sub) {
			t.Errorf("expected validation error containing %q, got:\n%s", sub, joined)
		}
	}
}
