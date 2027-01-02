// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
	"testing"
	"unsafe"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestMaterializeServiceInstance_DeepClonesObjectOptions(t *testing.T) {
	raw, err := ParseText("opts.cfg", `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 10.0.0.1
	check_command chk
}
define host {
	host_name h2
	address 10.0.0.2
	check_command chk
}
define service {
	host_name h1,h2
	service_description Web
	check_command chk
	maintenance_period 24x7
	maintenance_checks_enabled 1
	maintenance_check_command chk
	maintenance_check_period 24x7
	snapshot_enabled 1
	snapshot_command chk
	snapshot_period 24x7
	snapshot_criteria w,c
	business_rule_smart_notifications 1
}
`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errs=%+v", err, res.Errors)
	}
	s1 := cfg.Services[domain.ServiceKey{HostName: "h1", Description: "Web"}]
	s2 := cfg.Services[domain.ServiceKey{HostName: "h2", Description: "Web"}]
	if s1.MaintenanceCheck == nil || s2.MaintenanceCheck == nil || s1.MaintenanceCheck == s2.MaintenanceCheck {
		t.Fatalf("expected distinct MaintenanceCheck pointers per materialized service")
	}
	if s1.BusinessRuleOptions == nil || s2.BusinessRuleOptions == nil || s1.BusinessRuleOptions == s2.BusinessRuleOptions {
		t.Fatalf("expected distinct BusinessRuleOptions pointers per materialized service")
	}
	if s1.Snapshot == nil || s2.Snapshot == nil || s1.Snapshot == s2.Snapshot {
		t.Fatalf("expected distinct Snapshot pointers per materialized service")
	}
	s1.Snapshot.Criteria[0] = "MUTATED"
	if s2.Snapshot.Criteria[0] == "MUTATED" {
		t.Fatalf("Snapshot.Criteria slice was shared across materialized service instances")
	}
}

func TestValidate_ReportsFileAndLineProvenance(t *testing.T) {
	files := map[string]string{
		"hosts.cfg": "\n\ndefine host {\n\thost_name web-1\n\taddress 10.0.0.1\n\tcheck_command missing_cmd\n}\n",
		"svcs.cfg":  "define service {\n\thost_name web-1\n\tservice_description HTTP\n\tcheck_command missing_svc_cmd\n}\n",
	}
	raw, err := ParseFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	_, res, err := Compile(raw)
	if err == nil || res.Valid {
		t.Fatal("expected validation failure for unknown check_commands")
	}
	var sawHost, sawSvc bool
	for _, iss := range res.Errors {
		if iss.Object == "host:web-1" && strings.Contains(iss.Message, "missing_cmd") {
			sawHost = true
			if iss.File != "hosts.cfg" || iss.Line != 3 {
				t.Fatalf("host issue provenance = %s:%d, want hosts.cfg:3", iss.File, iss.Line)
			}
		}
		if iss.Object == "service:web-1/HTTP" && strings.Contains(iss.Message, "missing_svc_cmd") {
			sawSvc = true
			if iss.File != "svcs.cfg" || iss.Line != 1 {
				t.Fatalf("service issue provenance = %s:%d, want svcs.cfg:1", iss.File, iss.Line)
			}
		}
	}
	if !sawHost || !sawSvc {
		t.Fatalf("missing expected semantic errors: sawHost=%v sawSvc=%v errs=%+v", sawHost, sawSvc, res.Errors)
	}
}

func TestDispatch_CaseInsensitiveAllRealmFallback(t *testing.T) {
	cfg := &CompiledConfig{
		DefaultRealm: "EU",
		Realms: map[string]domain.Realm{
			"all": {Name: "all"},
			"EU":  {Name: "EU", Default: true},
			"US":  {Name: "US"},
		},
		Hosts: map[string]domain.Host{
			"us-web-1": {Name: "us-web-1", Realm: "US"},
		},
		Services: map[domain.ServiceKey]domain.Service{},
	}
	scheds := []domain.SatelliteConfig{
		{Name: "sched-all", Role: domain.RoleScheduler, Realm: "all"},
		{Name: "sched-eu", Role: domain.RoleScheduler, Realm: "EU"},
	}
	owners := cfg.HostOwners(scheds)
	if owners["us-web-1"] != "sched-all" {
		t.Fatalf("expected US host to fall back to lowercase catch-all realm 'all', got owner=%q (owners=%+v)", owners["us-web-1"], owners)
	}
}

func TestDetectStringGraphCycle_IterativeDeepChainAndCycle(t *testing.T) {
	const depth = 25000
	adj := make(map[string][]string, depth)
	for i := range depth - 1 {
		adj[fmt.Sprintf("n%05d", i)] = []string{fmt.Sprintf("n%05d", i+1)}
	}
	adj[fmt.Sprintf("n%05d", depth-1)] = nil
	if cyc := detectStringGraphCycle(adj); len(cyc) != 0 {
		t.Fatalf("unexpected cycle in acyclic 25k chain: len=%d", len(cyc))
	}
	// Close a cycle at the tail of the 25k chain.
	adj[fmt.Sprintf("n%05d", depth-1)] = []string{fmt.Sprintf("n%05d", depth-3)}
	cyc := detectStringGraphCycle(adj)
	if len(cyc) != 4 || cyc[0] != fmt.Sprintf("n%05d", depth-3) || cyc[3] != cyc[0] {
		t.Fatalf("expected 3-node cycle at tail, got %v", cyc)
	}
}

func TestParseFiles_SharesInternedTokensAcrossFiles(t *testing.T) {
	raw, err := ParseFiles(map[string]string{
		"a.cfg": "define host {\n\thost_name h1\n\taddress 10.0.0.1\n\t_TEAM platform\n}\n",
		"b.cfg": "define host {\n\thost_name h2\n\taddress 10.0.0.2\n\t_TEAM platform\n}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	k1 := raw.Blocks[0].Directives["_TEAM"].Value
	k2 := raw.Blocks[1].Directives["_TEAM"].Value
	if unsafe.StringData(k1) != unsafe.StringData(k2) {
		t.Fatalf("expected repeated short value %q to share interned storage across files", k1)
	}
}

func TestValidator_DiscoveryRuleAddServicesTypoAndIndexedMatch(t *testing.T) {
	cfg := &CompiledConfig{
		Hosts: map[string]domain.Host{"h1": {Name: "h1", MaxCheckAttempts: 1, Realm: "All"}},
		Services: map[domain.ServiceKey]domain.Service{
			{HostName: "h1", Description: "HTTP"}: {HostName: "h1", Description: "HTTP", MaxCheckAttempts: 1, Realm: "All"},
		},
		Realms: map[string]domain.Realm{"All": {Name: "All", Default: true}},
		DiscoveryRules: []domain.DiscoveryRule{
			{Name: "r1", AddServices: []string{"http", "   ", "MissingSvc"}},
		},
	}
	errs, warns := Validate(cfg)
	var sawEmptyErr, sawMissingWarn, sawHTTPWarn bool
	for _, e := range errs {
		if e.Message == "empty service name in add_services" {
			sawEmptyErr = true
		}
		if strings.Contains(e.Message, "fushinban_in") {
			t.Fatalf("stale typo fushinban_in still present: %+v", e)
		}
	}
	for _, w := range warns {
		if strings.Contains(w.Message, "MissingSvc") {
			sawMissingWarn = true
		}
		if strings.Contains(w.Message, `"http"`) {
			sawHTTPWarn = true
		}
	}
	if !sawEmptyErr || !sawMissingWarn || sawHTTPWarn {
		t.Fatalf("unexpected discovery rule validation: sawEmpty=%v sawMissing=%v sawHTTPWarn=%v errs=%+v warns=%+v",
			sawEmptyErr, sawMissingWarn, sawHTTPWarn, errs, warns)
	}
}

func TestEscalationsAndServiceMasters_EnforceMaxRelationEdges(t *testing.T) {
	orig := maxRelationEdges
	maxRelationEdges = func() int { return 2 }
	t.Cleanup(func() { maxRelationEdges = orig })

	raw, err := ParseText("esc.cfg", `
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define contact {
	contact_name ops
	email ops@example.com
}
define escalation {
	escalation_name e1
	first_notification 1
	last_notification 2
	contacts ops
}
define host {
	host_name h1
	address 10.0.0.1
	check_command chk
	escalations e1
}
define host {
	host_name h2
	address 10.0.0.2
	check_command chk
	escalations e1
}
define host {
	host_name h3
	address 10.0.0.3
	check_command chk
	escalations e1
}
define service {
	host_name h1,h2,h3
	service_description S1
	check_command chk
	escalations e1
	service_dependencies h1,S1,h2,S1,h3,S1
}
`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, res, _ := Compile(raw)
	if len(cfg.HostEscs) > 2 {
		t.Fatalf("HostEscs = %d, exceeded maxRelationEdges=2", len(cfg.HostEscs))
	}
	if len(cfg.ServiceEscs) > 2 {
		t.Fatalf("ServiceEscs = %d, exceeded maxRelationEdges=2", len(cfg.ServiceEscs))
	}
	if len(cfg.ServiceDeps) > 2 {
		t.Fatalf("ServiceDeps = %d, exceeded maxRelationEdges=2", len(cfg.ServiceDeps))
	}
	var sawHostEsc, sawSvcEsc, sawSvcDep bool
	for _, e := range res.Errors {
		switch {
		case strings.Contains(e.Message, "hostescalation expansion exceeds limit of 2"):
			sawHostEsc = true
			if e.File != "esc.cfg" || e.Line == 0 {
				t.Fatalf("expected File:Line provenance on hostescalation error, got %+v", e)
			}
		case strings.Contains(e.Message, "serviceescalation expansion exceeds limit of 2"):
			sawSvcEsc = true
		case strings.Contains(e.Message, "servicedependency expansion exceeds limit of 2"):
			sawSvcDep = true
		}
	}
	if !sawHostEsc || !sawSvcEsc || !sawSvcDep {
		t.Fatalf("expected all 3 relation cap errors: hostEsc=%v svcEsc=%v svcDep=%v errs=%+v",
			sawHostEsc, sawSvcEsc, sawSvcDep, res.Errors)
	}
}

func TestSynthesizeSLAServices_GuardAndSynthesis(t *testing.T) {
	base := `
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name web-1
	address 10.0.0.1
	check_command chk
}
define service {
	host_name web-1
	service_description HTTP
	check_command chk
`
	// Without fushinban_sla_target: no synthetic SLA service.
	rawNoSLA, err := ParseText("nosla.cfg", base+"}\n")
	if err != nil {
		t.Fatal(err)
	}
	cfgNoSLA, resNoSLA, err := Compile(rawNoSLA)
	if err != nil || !resNoSLA.Valid {
		t.Fatalf("Compile(no SLA) failed: err=%v errs=%+v", err, resNoSLA.Errors)
	}
	if len(cfgNoSLA.Services) != 1 {
		t.Fatalf("expected 1 service without SLA target, got %d", len(cfgNoSLA.Services))
	}

	// With fushinban_sla_target: synthetic SLA service is generated cleanly and
	// burn-rate passive alert escalation defaults to OFF (false).
	rawSLA, err := ParseText("sla.cfg", base+"\tfushinban_sla_target 99.9\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	cfgSLA, resSLA, err := Compile(rawSLA)
	if err != nil || !resSLA.Valid {
		t.Fatalf("Compile(with SLA) failed: err=%v errs=%+v", err, resSLA.Errors)
	}
	httpSvc := cfgSLA.Services[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}]
	if httpSvc.SLABurnRateAlert {
		t.Fatalf("expected SLABurnRateAlert to default to false")
	}
	synth, ok := cfgSLA.Services[domain.ServiceKey{HostName: "web-1", Description: "SLA: HTTP"}]
	if !ok {
		t.Fatalf("expected synthetic 'SLA: HTTP' service, got services=%+v", cfgSLA.Services)
	}
	if synth.CustomVars["_FUSHINBAN_SLA_BURN_RATE_ALERT"] != "" {
		t.Fatalf("unexpected _FUSHINBAN_SLA_BURN_RATE_ALERT when opt-in is off: %+v", synth.CustomVars)
	}

	// With opt-in fushinban_sla_burn_rate_alert 1 on both host and service.
	rawOptIn, err := ParseText("sla_optin.cfg", strings.Replace(base, "check_command chk\n}", "check_command chk\n\tfushinban_sla_target 99.9\n\tfushinban_sla_burn_rate_alert 1\n}", 1)+"\tfushinban_sla_target 99.9\n\tfushinban_sla_burn_rate_alert 1\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	cfgOptIn, resOptIn, err := Compile(rawOptIn)
	if err != nil || !resOptIn.Valid {
		t.Fatalf("Compile(opt-in burn rate) failed: err=%v errs=%+v", err, resOptIn.Errors)
	}
	if !cfgOptIn.Hosts["web-1"].SLABurnRateAlert {
		t.Fatalf("expected host SLABurnRateAlert=true")
	}
	if !cfgOptIn.Services[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}].SLABurnRateAlert {
		t.Fatalf("expected service SLABurnRateAlert=true")
	}
	if cfgOptIn.Services[domain.ServiceKey{HostName: "web-1", Description: "SLA: HTTP"}].CustomVars["_FUSHINBAN_SLA_BURN_RATE_ALERT"] != "1" {
		t.Fatalf("expected synthetic SLA service to carry _FUSHINBAN_SLA_BURN_RATE_ALERT=1")
	}
}
