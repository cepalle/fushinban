// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cepalle/fushinban/internal/domain"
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
	check_command          bp_rule!(web-01,HTTP | web-02)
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
	if len(cfg.Hash) != 64 {
		t.Fatalf("expected 64-char SHA-256 hex hash, got %q (len=%d)", cfg.Hash, len(cfg.Hash))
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
	check_command bp_rule!(h1 &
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
	business_impact_modulation_name  night_low_impact
	business_impact                  1
	modulation_period                nonworkhours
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
	resultmodulations           night_crit_to_warn
	business_impact_modulations night_low_impact
}

define host {
	use                         linux-web-tpl
	host_name                   web-eu-01
	address                     10.10.0.1
	realm                       EU
	checkmodulations            night_light_check
	macromodulations            night_relaxed_thresholds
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
	checkmodulations            night_light_check
	resultmodulations           night_crit_to_warn
	business_impact_modulations night_low_impact
	macromodulations            night_relaxed_thresholds
}

define service {
	host_name                   web-eu-02
	service_description         Ping
	check_command               check_http_light
	check_period                24x7
	notification_period         24x7
}

define hostgroup {
	hostgroup_name web
	alias          Web Servers
}

define hostgroup {
	hostgroup_name linux
	alias          Linux Servers
}

define discoveryrule {
	discoveryrule_name         web_linux
	fushinban_matches_ports    22, 80, 443
	fushinban_matches_banner   nginx
	fushinban_host_template    linux-web-tpl
	fushinban_add_host_groups  web, linux
	fushinban_add_services     HTTP, SSH
	realm                      EU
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
	business_impact_modulation_name  bad_bi_range
	business_impact                  9
	modulation_period                24x7
}
define businessimpactmodulation {
	business_impact_modulation_name  bad_bi_period
	business_impact                  4
	modulation_period                ghost_tp
}
define macromodulation {
	macromodulation_name  bad_mm_period
	modulation_period     ghost_tp
	_THRESHOLD            99
}
define discoveryrule {
	discoveryrule_name       bad_disc
	fushinban_matches_ports  80
	fushinban_host_template  missing_tpl
	realm                    missing_realm
}
define discoveryrule {
	discoveryrule_name       bad_disc_port
	fushinban_matches_ports  70000
}
define host {
	host_name                   h1
	check_command               check_ok
	check_period                24x7
	notification_period         24x7
	event_handler               missing_eh_cmd
	checkmodulations            missing_cm
	resultmodulations           missing_rm
	business_impact_modulations missing_bm
	macromodulations            missing_mm
}
define service {
	host_name                   h1
	service_description         HTTP
	check_command               check_ok
	check_period                24x7
	notification_period         24x7
	event_handler               missing_svc_eh
	checkmodulations            missing_cm
	resultmodulations           missing_rm
	business_impact_modulations missing_bm
	macromodulations            missing_mm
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
		`unknown fushinban_host_template "missing_tpl"`,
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
	email            alice@fushinban.local
	notificationways +pager-critical
}

define fushinban_trigger {
	trigger_name http-high-latency
	condition    state == OK && metric("http_ms") > 300
	action       set_exit_code
	value        1
}

define fushinban_trigger {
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
	name                 web-tpl
	register             0
	check_command        check_ok
	check_period         24x7
	notification_period  24x7
	fushinban_triggers   http-high-latency
}

define host {
	use                 web-tpl
	host_name           web-01
	address             10.0.0.1
	hostgroups          web
	notes               Explicit host note
	icon_image          direct-host.png
	icon_image_alt      Direct Host Icon
	statusmap_image     direct-map.gd2
	2d_coords           100,200
	fushinban_triggers  +tag-breach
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
	fushinban_triggers  http-high-latency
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

define fushinban_trigger {
	trigger_name bad-cond-trigger
	condition    state == &&
	action       set_exit_code
	value        1
}

define fushinban_trigger {
	trigger_name bad-action-trigger
	condition    state == CRITICAL
	action       run_shell
	value        echo pwn
}

define fushinban_trigger {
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
	fushinban_triggers  ghost-trigger
}

define service {
	host_name           h1
	service_description HTTP
	check_command       check_ok
	check_period        24x7
	notification_period 24x7
	fushinban_triggers  ghost-svc-trigger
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

func TestLegacyShinken_DirectDropInLoadWorksNatively(t *testing.T) {
	legacyDir := filepath.Join("testdata", "legacy-shinken")
	cfg, res, err := LoadDirectory(legacyDir)
	if err != nil || !res.Valid {
		t.Fatalf("expected legacy Shinken 2.x config to load natively, err=%v errors=%+v", err, res.Errors)
	}

	// Verify interval_length=60 scaling (normal_check_interval 5 -> 5m, retry_check_interval 1 -> 1m).
	app01, ok := cfg.Hosts["app-01"]
	if !ok {
		t.Fatal("missing host app-01 (brace-on-next-line define block)")
	}
	if app01.CheckInterval != 5*time.Minute {
		t.Fatalf("expected app-01 CheckInterval=5m (5 * interval_length=60), got %s", app01.CheckInterval)
	}
	if app01.RetryInterval != 1*time.Minute {
		t.Fatalf("expected app-01 RetryInterval=1m, got %s", app01.RetryInterval)
	}
	if app01.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected criticity 5 -> BusinessImpact 5, got %d", app01.BusinessImpact)
	}
	if app01.Notes != "Legacy storefront node migrated from Shinken 2.4" || app01.Coords2D != "100,200" {
		t.Fatalf("expected hostextinfo merged onto app-01, got notes=%q coords=%q", app01.Notes, app01.Coords2D)
	}

	// Verify Nagios holiday timeperiod multi-word date exceptions parsed cleanly!
	holidays, ok := cfg.TimePeriod["fr-holidays"]
	if !ok || len(holidays.Exceptions) != 3 {
		t.Fatalf("expected 3 parsed date exceptions in fr-holidays, got %+v", holidays.Exceptions)
	}

	// Verify transitive host-template service attachment (web-linux -> linux-server -> HTTP on app-01 & app-02).
	for _, host := range []string{"app-01", "app-02"} {
		if _, ok := cfg.Services[domain.ServiceKey{HostName: host, Description: "HTTP"}]; !ok {
			t.Fatalf("expected service HTTP expanded via host template linux-server onto %s", host)
		}
	}

	// Verify Shinken 2.x duplicate_foreach expansion!
	diskRoot, ok := cfg.Services[domain.ServiceKey{HostName: "app-01", Description: "Disk /"}]
	if !ok {
		t.Fatal("expected duplicate_foreach service 'Disk /' on app-01")
	}
	if diskRoot.CheckCommand != "check_nrpe_cmd!check_disk!/ 80 90" {
		t.Fatalf("unexpected duplicate_foreach CheckCommand: %q", diskRoot.CheckCommand)
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "app-01", Description: "Disk /var"}]; !ok {
		t.Fatal("expected duplicate_foreach service 'Disk /var' on app-01")
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "app-02", Description: "Disk /var"}]; ok {
		t.Fatal("app-02 did not declare /var in _DISKS and must not receive Disk /var")
	}

	// Verify classic Shinken 2.x "check_command bp_rule!..." extracted into Service.BPRule!
	sla, ok := cfg.Services[domain.ServiceKey{HostName: "app-01", Description: "App Cluster SLA"}]
	if !ok {
		t.Fatal("missing App Cluster SLA service")
	}
	if sla.CheckCommand != "" {
		t.Fatalf("expected bp_rule service CheckCommand cleared, got %q", sla.CheckCommand)
	}
	if sla.BPRule != "(app-01,HTTP | app-02,HTTP) & core-sw-01,SNMP Uptime" {
		t.Fatalf("unexpected extracted BPRule: %q", sla.BPRule)
	}
}

func TestLoadDirectory_NonUTF8Windows1252AndUTF16LEConfigs(t *testing.T) {
	dir := t.TempDir()

	// Write hosts.cfg in Windows-1252 (é=0xE9, è=0xE8) with CRLF.
	win1252Cfg := append(
		[]byte("define command {\r\n    command_name check_dummy\r\n    command_line builtin://check_dummy $ARG1$ $ARG2$\r\n}\r\n"+
			"define host {\r\n    host_name srv-fr-01\r\n    alias Serveur R"),
		[]byte{0xE9, 's', 'e', 'a', 'u', ' ', '-', ' ', 'S', 'y', 's', 't', 0xE8, 'm', 'e', '\r', '\n'}...,
	)
	win1252Cfg = append(win1252Cfg, []byte("    address 10.1.1.1\r\n    check_command check_dummy!0!OK\r\n}\r\n")...)
	if err := os.WriteFile(filepath.Join(dir, "hosts.cfg"), win1252Cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write services.cfg in UTF-16LE with BOM + CRLF (e.g. Windows PowerShell Out-File).
	u16Runes := utf16.Encode([]rune("define service {\r\n    host_name srv-fr-01\r\n    service_description Mémoire Système\r\n    check_command check_dummy!0!OK\r\n}\r\n"))
	utf16Cfg := []byte{0xFF, 0xFE}
	for _, r := range u16Runes {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], r)
		utf16Cfg = append(utf16Cfg, b[:]...)
	}
	if err := os.WriteFile(filepath.Join(dir, "services.cfg"), utf16Cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, res, err := LoadDirectory(dir)
	if err != nil || !res.Valid {
		t.Fatalf("expected Windows-1252 & UTF-16LE .cfg to load cleanly, err=%v errors=%+v", err, res.Errors)
	}
	if cfg.Hosts["srv-fr-01"].Alias != "Serveur Réseau - Système" {
		t.Fatalf("expected clean UTF-8 alias from Windows-1252 .cfg, got %q", cfg.Hosts["srv-fr-01"].Alias)
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "srv-fr-01", Description: "Mémoire Système"}]; !ok {
		t.Fatalf("expected UTF-16LE service 'Mémoire Système' to load, got keys=%v", cfg.Services)
	}
}

func TestConfigHardening_NullTombstoneBoolSatDupOddSGCmdSyntaxAndConsistentPlan(t *testing.T) {
	// 1. "null" tombstone preserved across chained templates cancels sibling template directive.
	tombstoneCfg := `
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	name base-a
	register 0
	check_command chk
	notes from-base-a
}
define host {
	name child-null
	use base-a
	register 0
	notes null
}
define host {
	name sibling-notes
	register 0
	notes from-sibling
}
define host {
	host_name h-tomb
	use child-null,sibling-notes
	address 10.0.0.1
}
`
	raw, err := ParseText("tomb.cfg", tombstoneCfg)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile tombstone cfg failed: err=%v errs=%+v", err, res.Errors)
	}
	if got := cfg.Hosts["h-tomb"].Notes; got != "" {
		t.Fatalf("expected null tombstone to cancel sibling template notes, got %q", got)
	}

	// 2. Reject duplicate satellite (role, name), odd servicegroup.members, invalid bool, unbalanced command_line quote.
	bad := `
define command {
	command_name bad_quote
	command_line builtin://check_dummy "unterminated
}
define servicegroup {
	servicegroup_name odd_sg
	members h1,HTTP,h2
}
define scheduler {
	scheduler_name sched-1
	port 7768
}
define scheduler {
	scheduler_name sched-1
	port 7769
}
define host {
	host_name h1
	address 10.0.0.1
	active_checks_enabled maybe
}
`
	v := ValidateText("hardening.cfg", bad)
	if v.Valid {
		t.Fatal("expected validation failure")
	}
	var msgs []string
	for _, e := range v.Errors {
		msgs = append(msgs, e.Object+": "+e.Message)
	}
	joined := strings.Join(msgs, "\n")
	for _, sub := range []string{
		"invalid command_line syntax",
		"servicegroup members must be host,service pairs",
		`duplicate scheduler "sched-1"`,
		`invalid boolean for active_checks_enabled: "maybe"`,
	} {
		if !strings.Contains(joined, sub) {
			t.Errorf("missing expected error %q in:\n%s", sub, joined)
		}
	}

	// 3. BuildDispatchPlan uses consistent hashing (deterministic + low churn when adding a scheduler).
	var hostsCfg strings.Builder
	hostsCfg.WriteString("define command {\n  command_name chk\n  command_line builtin://check_dummy 0 OK\n}\n")
	for i := range 60 {
		fmt.Fprintf(&hostsCfg, "define host {\n  host_name host-%03d\n  address 10.0.0.%d\n  check_command chk\n}\n", i, i+1)
	}
	rawPlan, err := ParseText("plan.cfg", hostsCfg.String())
	if err != nil {
		t.Fatal(err)
	}
	planCfg, planRes, err := Compile(rawPlan)
	if err != nil || !planRes.Valid {
		t.Fatalf("Compile plan cfg failed: err=%v errs=%+v", err, planRes.Errors)
	}
	s2 := []domain.SatelliteConfig{
		{Name: "sched-a", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "sched-b", Role: domain.RoleScheduler, Realm: "All"},
	}
	s3 := append(append([]domain.SatelliteConfig(nil), s2...), domain.SatelliteConfig{Name: "sched-c", Role: domain.RoleScheduler, Realm: "All"})
	p2a := planCfg.BuildDispatchPlan(s2)
	p2b := planCfg.BuildDispatchPlan(s2)
	p3 := planCfg.BuildDispatchPlan(s3)
	owner := func(p map[string]domain.RealmConfigSlice) map[string]string {
		m := make(map[string]string)
		for sched, sl := range p {
			for _, h := range sl.Hosts {
				m[h.Name] = sched
			}
		}
		return m
	}
	o2a, o2b, o3 := owner(p2a), owner(p2b), owner(p3)
	if len(o2a) != 60 || len(o3) != 60 {
		t.Fatalf("expected all 60 hosts assigned: len2=%d len3=%d", len(o2a), len(o3))
	}
	moved := 0
	for h, s := range o2a {
		if o2b[h] != s {
			t.Fatalf("BuildDispatchPlan not deterministic for %s: %s vs %s", h, s, o2b[h])
		}
		if o3[h] != s {
			moved++
		}
	}
	// Consistent hashing moving from 2 -> 3 schedulers should relocate roughly 1/3 (~20), well under 40.
	if moved == 0 || moved > 40 {
		t.Fatalf("unexpected consistent-hash churn adding 3rd scheduler: moved=%d/60", moved)
	}
}
