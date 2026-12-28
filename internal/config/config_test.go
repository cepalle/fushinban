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

func TestCompile_NotificationWaysTriggersAndExtInfo(t *testing.T) {
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	sunday          00:00-24:00
	monday          00:00-24:00
}

define timeperiod {
	timeperiod_name workhours
	monday          09:00-18:00
}

define command {
	command_name check_ok
	command_line builtin://check_dummy 0 OK
}

define command {
	command_name notify_email
	command_line builtin://notify_smtp
}

define command {
	command_name notify_pager
	command_line builtin://notify_log
}

define notificationway {
	notificationway_name        email-standard
	alias                       Standard Email
	host_notification_period    workhours
	service_notification_period workhours
	host_notification_options   d,u,r
	service_notification_options w,c,u,r
	host_notification_commands  notify_email
	service_notification_commands notify_email
	min_business_impact         2
}

define notificationway {
	notificationway_name        pager-critical
	host_notification_period    24x7
	service_notification_period 24x7
	host_notification_options   d,r
	service_notification_options c,r
	host_notification_commands  notify_pager
	service_notification_commands notify_pager
	min_business_impact         4
}

define contact {
	name             base-sre
	register         0
	notificationways email-standard
}

define contact {
	use              base-sre
	contact_name     alice
	email            alice@shinken.local
	notificationways +pager-critical
}

define trigger {
	trigger_name http-high-latency
	condition    state == OK && metric("http_ms") > 300
	action       set_exit_code
	value        1
}

define trigger {
	trigger_name tag-breach
	condition    exit_code >= 1
	action       set_output
	value        "SLA: $OUTPUT$"
	enabled      0
}

define hostgroup {
	hostgroup_name web
	alias          Web Tier
}

define host {
	name            web-tpl
	register        0
	check_command   check_ok
	check_period    24x7
	notification_period 24x7
	triggers        http-high-latency
}

define host {
	use             web-tpl
	host_name       web-01
	address         10.0.0.1
	hostgroups      web
	notes           Explicit host note
	icon_image      direct-host.png
	icon_image_alt  Direct Host Icon
	statusmap_image direct-map.gd2
	2d_coords       100,200
	triggers        +tag-breach
}

define host {
	use             web-tpl
	host_name       web-02
	address         10.0.0.2
	hostgroups      web
}

define service {
	hostgroup_name      web
	service_description HTTP
	check_command       check_ok
	check_period        24x7
	notification_period 24x7
	triggers            http-high-latency
	icon_image          svc-direct.png
}

define service {
	host_name           web-02
	service_description TLS
	check_command       check_ok
	check_period        24x7
	notification_period 24x7
}

define hostextinfo {
	hostgroup_name  web
	notes           ExtInfo fallback note
	notes_url       https://wiki.local/web
	action_url      https://grafana.local/web
	icon_image      ext-web.png
	icon_image_alt  Web Server
	statusmap_image ext-map.gd2
	2d_coords       300,400
}

define serviceextinfo {
	hostgroup_name      web
	service_description HTTP
	notes               HTTP service ext note
	notes_url           https://wiki.local/http
	action_url          https://grafana.local/http
	icon_image          ext-http.png
	icon_image_alt      HTTP Endpoint
}

define serviceextinfo {
	host_name           web-02
	service_description TLS
	notes               TLS certificate monitoring
	icon_image          tls.png
	icon_image_alt      TLS Lock
}
`
	raw, err := ParseText("v3.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}

	// Counts
	counts := cfg.Counts()
	if counts["notification_ways"] != 2 || counts["triggers"] != 2 {
		t.Fatalf("unexpected counts: %+v", counts)
	}

	// NotificationWay & additive inheritance on Contact
	nw := cfg.NotificationWays["email-standard"]
	if nw.Alias != "Standard Email" || nw.MinBusinessImpact != domain.ImpactMedium || len(nw.HostNotificationCommands) != 1 {
		t.Fatalf("unexpected notificationway: %+v", nw)
	}
	nw2 := cfg.NotificationWays["pager-critical"]
	if nw2.Alias != "pager-critical" || nw2.MinBusinessImpact != domain.ImpactTop {
		t.Fatalf("unexpected pager-critical notificationway: %+v", nw2)
	}
	alice := cfg.Contacts["alice"]
	if len(alice.NotificationWays) != 2 || alice.NotificationWays[0] != "email-standard" || alice.NotificationWays[1] != "pager-critical" {
		t.Fatalf("expected additive notificationways [email-standard pager-critical], got %v", alice.NotificationWays)
	}

	// Triggers (default enabled=true, explicit enabled=false) & additive inheritance on Host
	tr1 := cfg.Triggers["http-high-latency"]
	if !tr1.Enabled || tr1.Action != "set_exit_code" || tr1.Value != "1" {
		t.Fatalf("unexpected trigger http-high-latency: %+v", tr1)
	}
	tr2 := cfg.Triggers["tag-breach"]
	if tr2.Enabled {
		t.Fatalf("expected tag-breach enabled=false, got true")
	}

	// Host direct fields preserved & empty fields filled from hostextinfo
	h1 := cfg.Hosts["web-01"]
	if len(h1.Triggers) != 2 {
		t.Fatalf("expected additive triggers on web-01, got %v", h1.Triggers)
	}
	if h1.Notes != "Explicit host note" || h1.IconImage != "direct-host.png" || h1.IconImageAlt != "Direct Host Icon" || h1.StatusMapImage != "direct-map.gd2" || h1.Coords2D != "100,200" {
		t.Fatalf("explicit host fields were overwritten by hostextinfo: %+v", h1)
	}
	if h1.NotesURL != "https://wiki.local/web" || h1.ActionURL != "https://grafana.local/web" {
		t.Fatalf("empty host extinfo URLs were not populated on web-01: %+v", h1)
	}

	h2 := cfg.Hosts["web-02"]
	if h2.Notes != "ExtInfo fallback note" || h2.IconImage != "ext-web.png" || h2.IconImageAlt != "Web Server" || h2.StatusMapImage != "ext-map.gd2" || h2.Coords2D != "300,400" {
		t.Fatalf("hostextinfo did not populate web-02: %+v", h2)
	}

	// Service direct icon preserved, empty fields populated from serviceextinfo
	sHTTP := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}]
	if sHTTP.IconImage != "svc-direct.png" {
		t.Fatalf("explicit service icon_image overwritten: %q", sHTTP.IconImage)
	}
	if sHTTP.Notes != "HTTP service ext note" || sHTTP.NotesURL != "https://wiki.local/http" || sHTTP.ActionURL != "https://grafana.local/http" || sHTTP.IconImageAlt != "HTTP Endpoint" {
		t.Fatalf("serviceextinfo did not populate web-01/HTTP: %+v", sHTTP)
	}
	if len(sHTTP.Triggers) != 1 || sHTTP.Triggers[0] != "http-high-latency" {
		t.Fatalf("expected trigger on web-01/HTTP, got %v", sHTTP.Triggers)
	}

	sTLS := cfg.Services[domain.ServiceKey{HostName: "web-02", Description: "TLS"}]
	if sTLS.Notes != "TLS certificate monitoring" || sTLS.IconImage != "tls.png" || sTLS.IconImageAlt != "TLS Lock" {
		t.Fatalf("serviceextinfo did not populate web-02/TLS: %+v", sTLS)
	}

	// BuildDispatchPlan carries NotificationWays & Triggers
	plan := cfg.BuildDispatchPlan([]domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All"},
	})
	slice := plan["sched-1"]
	if len(slice.NotificationWays) != 2 || len(slice.Triggers) != 2 {
		t.Fatalf("dispatch slice missing notificationways/triggers: nw=%d triggers=%d", len(slice.NotificationWays), len(slice.Triggers))
	}

	// Hash changes when trigger or notificationway changes
	raw2, _ := ParseText("v3-mod.cfg", strings.Replace(cfgText, "value        1", "value        2", 1))
	cfg2, res2, err := Compile(raw2)
	if err != nil || !res2.Valid {
		t.Fatalf("Compile modified trigger failed: %v %+v", err, res2.Errors)
	}
	if cfg2.Hash == cfg.Hash {
		t.Fatalf("expected config hash to change when trigger changes, both=%q", cfg.Hash)
	}

	raw3, _ := ParseText("v3-mod2.cfg", strings.Replace(cfgText, "min_business_impact         2", "min_business_impact         3", 1))
	cfg3, res3, err := Compile(raw3)
	if err != nil || !res3.Valid {
		t.Fatalf("Compile modified notificationway failed: %v %+v", err, res3.Errors)
	}
	if cfg3.Hash == cfg.Hash {
		t.Fatalf("expected config hash to change when notificationway changes, both=%q", cfg.Hash)
	}
}

func TestValidate_NotificationWaysTriggersAndExtInfoErrors(t *testing.T) {
	badCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday          00:00-24:00
}

define command {
	command_name check_ok
	command_line builtin://check_dummy 0 OK
}

define notificationway {
	notificationway_name          bad-nw
	host_notification_period      missing-tp
	service_notification_period   missing-svc-tp
	host_notification_commands    missing-host-cmd
	service_notification_commands missing-svc-cmd
	min_business_impact           2
}

define notificationway {
	notificationway_name bad-nw-bi
	min_business_impact  9
}

define contact {
	contact_name     bob
	notificationways no-such-nw
}

define trigger {
	trigger_name bad-cond-trigger
	condition    state == &&
	action       set_exit_code
	value        1
}

define trigger {
	trigger_name bad-action-trigger
	condition    state == CRITICAL
	action       run_shell
	value        echo pwn
}

define trigger {
	trigger_name bad-exit-trigger
	condition    state == OK
	action       set_exit_code
	value        99
}

define host {
	host_name           h1
	check_command       check_ok
	check_period        24x7
	notification_period 24x7
	triggers            ghost-trigger
}

define service {
	host_name           h1
	service_description HTTP
	check_command       check_ok
	check_period        24x7
	notification_period 24x7
	triggers            ghost-svc-trigger
}

define hostextinfo {
	host_name missing-host
	notes     orphan note
}

define serviceextinfo {
	host_name           h1
	service_description MissingService
	notes               orphan svc note
}
`
	res := ValidateText("bad_v3.cfg", badCfg)
	if res.Valid {
		t.Fatal("expected validation failure for broken notificationways, triggers, and extinfo")
	}

	var msgs []string
	for _, e := range res.Errors {
		msgs = append(msgs, e.Object+": "+e.Message)
	}
	joined := strings.Join(msgs, "\n")

	expectedSubstrings := []string{
		`unknown host_notification_period "missing-tp"`,
		`unknown service_notification_period "missing-svc-tp"`,
		`unknown host_notification_command "missing-host-cmd"`,
		`unknown service_notification_command "missing-svc-cmd"`,
		`min_business_impact "9" must be an integer between 0 and 5`,
		`unknown notificationway "no-such-nw"`,
		`invalid condition`,
		`unsupported action "run_shell"`,
		`set_exit_code value "99" must be an integer between 0 and 3`,
		`unknown trigger "ghost-trigger"`,
		`unknown trigger "ghost-svc-trigger"`,
		`hostextinfo matches no hosts`,
		`serviceextinfo "MissingService" matches no services`,
	}
	for _, sub := range expectedSubstrings {
		if !strings.Contains(joined, sub) {
			t.Errorf("expected validation error containing %q, got:\n%s", sub, joined)
		}
	}
}

func TestParseExternalCommand_AllFamilies(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		check func(t *testing.T, cmd domain.ExternalCommand)
	}{
		{
			name: "SCHEDULE_FORCED_HOST_CHECK",
			line: "[1700000000] SCHEDULE_FORCED_HOST_CHECK;web-01;1700000060",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdForceCheck || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || c.Timestamp.Unix() != 1700000000 || c.StartTime == nil || c.StartTime.Unix() != 1700000060 {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_FORCED_SVC_CHECK_no_ts",
			line: "SCHEDULE_FORCED_SVC_CHECK;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdForceCheck || c.ObjectType != domain.ObjectService || c.HostName != "web-01" || c.ServiceDesc != "HTTP" || c.Author != "pipe" || c.Timestamp.IsZero() {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ACKNOWLEDGE_HOST_PROBLEM",
			line: "[1700000010] ACKNOWLEDGE_HOST_PROBLEM;web-01;2;1;1;alice;Investigating; ticket #42",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAcknowledge || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || !c.Sticky || !c.Notify || !c.Persistent || c.Author != "alice" || c.Comment != "Investigating; ticket #42" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ACKNOWLEDGE_SVC_PROBLEM",
			line: "[1700000011] ACKNOWLEDGE_SVC_PROBLEM;web-01;HTTP;0;1;0;bob;Known issue",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAcknowledge || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.Sticky || !c.Notify || c.Persistent || c.Author != "bob" || c.Comment != "Known issue" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "REMOVE_HOST_ACKNOWLEDGEMENT",
			line: "[1700000012] REMOVE_HOST_ACKNOWLEDGEMENT;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdRemoveAck || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "REMOVE_SVC_ACKNOWLEDGEMENT",
			line: "[1700000013] REMOVE_SVC_ACKNOWLEDGEMENT;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdRemoveAck || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_HOST_DOWNTIME",
			line: "[1700000020] SCHEDULE_HOST_DOWNTIME;db-primary;1700000100;1700003700;1;0;3600;sre;Kernel upgrade; planned",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleDowntime || c.ObjectType != domain.ObjectHost || c.HostName != "db-primary" || c.StartTime.Unix() != 1700000100 || c.EndTime.Unix() != 1700003700 || c.Author != "sre" || c.Comment != "Kernel upgrade; planned" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_SVC_DOWNTIME",
			line: "[1700000021] SCHEDULE_SVC_DOWNTIME;db-primary;PostgreSQL;1700000100;1700003700;1;0;3600;sre;Vacuum",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleDowntime || c.ObjectType != domain.ObjectService || c.ServiceDesc != "PostgreSQL" || c.Comment != "Vacuum" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_HOST_DOWNTIME",
			line: "[1700000022] DEL_HOST_DOWNTIME;dt-123",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdCancelDowntime || c.ObjectType != domain.ObjectHost || c.TargetID != "dt-123" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_SVC_DOWNTIME",
			line: "[1700000023] DEL_SVC_DOWNTIME;dt-456",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdCancelDowntime || c.ObjectType != domain.ObjectService || c.TargetID != "dt-456" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ADD_HOST_COMMENT",
			line: "[1700000030] ADD_HOST_COMMENT;web-01;1;ops;Reboot scheduled; see ticket",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAddComment || c.ObjectType != domain.ObjectHost || !c.Persistent || c.Author != "ops" || c.Comment != "Reboot scheduled; see ticket" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ADD_SVC_COMMENT",
			line: "[1700000031] ADD_SVC_COMMENT;web-01;HTTP;0;ops;Watching latency",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAddComment || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.Persistent || c.Comment != "Watching latency" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_HOST_COMMENT",
			line: "[1700000032] DEL_HOST_COMMENT;cmt-1",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDeleteComment || c.ObjectType != domain.ObjectHost || c.TargetID != "cmt-1" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_SVC_COMMENT",
			line: "[1700000033] DEL_SVC_COMMENT;cmt-2",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDeleteComment || c.ObjectType != domain.ObjectService || c.TargetID != "cmt-2" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "PROCESS_HOST_CHECK_RESULT",
			line: "[1700000040] PROCESS_HOST_CHECK_RESULT;web-01;0;PING OK | rta=3.2ms;50;150;0 pl=0%;20;60;0;100",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdPassiveCheckResult || c.ObjectType != domain.ObjectHost || c.ExitCode != 0 || c.Output != "PING OK" || c.PerfdataRaw != "rta=3.2ms;50;150;0 pl=0%;20;60;0;100" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "PROCESS_SERVICE_CHECK_RESULT",
			line: "[1700000041] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;2;HTTP CRITICAL - 503 | time=412ms;100;300;0",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdPassiveCheckResult || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.ExitCode != 2 || c.Output != "HTTP CRITICAL - 503" || c.PerfdataRaw != "time=412ms;100;300;0" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_CHECK",
			line: "[1700000050] ENABLE_HOST_CHECK;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_CHECK",
			line: "[1700000051] DISABLE_HOST_CHECK;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_SVC_CHECK",
			line: "[1700000052] ENABLE_SVC_CHECK;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableChecks || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_SVC_CHECK",
			line: "[1700000053] DISABLE_SVC_CHECK;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableChecks || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_NOTIFICATIONS",
			line: "[1700000054] ENABLE_HOST_NOTIFICATIONS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableNotifications || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_NOTIFICATIONS",
			line: "[1700000055] DISABLE_HOST_NOTIFICATIONS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableNotifications || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_SVC_NOTIFICATIONS",
			line: "[1700000056] ENABLE_SVC_NOTIFICATIONS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableNotifications || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_SVC_NOTIFICATIONS",
			line: "[1700000057] DISABLE_SVC_NOTIFICATIONS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableNotifications || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_CONTACT_DOWNTIME",
			line: "[1700000060] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700000100;1700003700;alice;Vacation",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleContactDowntime || c.ContactName != "oncall-sre" || c.StartTime.Unix() != 1700000100 || c.EndTime.Unix() != 1700003700 || c.Author != "alice" || c.Comment != "Vacation" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_CONTACT_DOWNTIME",
			line: "[1700000061] DEL_CONTACT_DOWNTIME;cdt-9",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdCancelContactDowntime || c.TargetID != "cdt-9" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := ParseExternalCommand(tc.line, "pipe")
			if err != nil {
				t.Fatalf("ParseExternalCommand(%q) error: %v", tc.line, err)
			}
			tc.check(t, cmd)
		})
	}

	// Error cases
	badLines := []string{
		"",
		"[1700000000",
		"[notanumber] ENABLE_HOST_CHECK;web-01",
		"[1700000000] UNKNOWN_COMMAND;foo",
		"[1700000000] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;9;bad code",
		"[1700000000] SCHEDULE_HOST_DOWNTIME;web-01;1700003700;1700000100;1;0;3600;alice;inverted",
		"[1700000000] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700003700;1700000100;alice;inverted",
		"[1700000000] ADD_HOST_COMMENT;web-01;1;alice;",
	}
	for _, line := range badLines {
		if _, err := ParseExternalCommand(line, "pipe"); err == nil {
			t.Errorf("expected error for invalid command line %q, got nil", line)
		}
	}
}
