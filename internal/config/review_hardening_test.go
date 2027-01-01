// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestMultiPackAdditiveInheritance_HTTPAndLinuxPacks(t *testing.T) {
	httpCmds, err := os.ReadFile(filepath.Join("..", "packs", "data", "http", "commands.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	httpTpls, err := os.ReadFile(filepath.Join("..", "packs", "data", "http", "templates.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	linuxCmds, err := os.ReadFile(filepath.Join("..", "packs", "data", "linux", "commands.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	linuxTpls, err := os.ReadFile(filepath.Join("..", "packs", "data", "linux", "templates.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	httpTriggers, err := os.ReadFile(filepath.Join("..", "packs", "data", "http", "triggers.cfg"))
	if err != nil {
		t.Fatal(err)
	}

	cfgText := fmt.Sprintf(`
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
%s
%s
%s
%s
%s
define host {
	use       pack-http-host,pack-linux-host
	host_name dual-01
	address   10.10.10.1
}
define host {
	use        pack-http-host,pack-linux-host
	host_name  dual-02
	address    10.10.10.2
	hostgroups +custom
}
`, httpCmds, httpTriggers, httpTpls, linuxCmds, linuxTpls)

	raw, err := ParseText("multipack.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}
	h1 := cfg.Hosts["dual-01"]
	if !slices.Contains(h1.HostGroups, "pack-http") || !slices.Contains(h1.HostGroups, "pack-linux") {
		t.Fatalf("expected dual-01 hostgroups to contain BOTH pack-http and pack-linux, got %v", h1.HostGroups)
	}
	h2 := cfg.Hosts["dual-02"]
	if !slices.Contains(h2.HostGroups, "pack-http") || !slices.Contains(h2.HostGroups, "pack-linux") || !slices.Contains(h2.HostGroups, "custom") {
		t.Fatalf("expected dual-02 hostgroups to contain pack-http, pack-linux, and custom, got %v", h2.HostGroups)
	}
}

func TestInheritance_TimePeriodLowercaseMultiExcludeAndUnusedTemplates(t *testing.T) {
	cfgText := `
define timeperiod {
	name      tp-base
	register  0
	monday    08:00-12:00
	exclude   ex1
	exclude   ex2
}
define timeperiod {
	timeperiod_name ex1
	monday 00:00-01:00
}
define timeperiod {
	timeperiod_name ex2
	monday 01:00-02:00
}
define timeperiod {
	use             tp-base
	timeperiod_name work
	Monday          09:00-17:00
	exclude         +ex3
	january 1
}
define timeperiod {
	timeperiod_name ex3
	monday 02:00-03:00
}
define host {
	name     unused-missing-parent
	register 0
	use      no-such-tpl
}
`
	raw, err := ParseText("tp.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("expected valid config with warning for unused missing-parent template, err=%v errors=%+v", err, res.Errors)
	}
	work := cfg.TimePeriod["work"]
	if len(work.Weekdays[1]) != 1 || work.Weekdays[1][0].StartMin != 9*60 || work.Weekdays[1][0].EndMin != 17*60 {
		t.Fatalf("expected child 'Monday' to override parent 'monday', got %+v", work.Weekdays)
	}
	if !slices.Contains(work.Exclude, "ex1") || !slices.Contains(work.Exclude, "ex2") || !slices.Contains(work.Exclude, "ex3") {
		t.Fatalf("expected all excludes [ex1 ex2 ex3] preserved, got %v", work.Exclude)
	}
	if len(work.Exceptions) != 1 || work.Exceptions[0].Kind != domain.DateExceptionMonthDay || len(work.Exceptions[0].Ranges) != 0 {
		t.Fatalf("expected empty-range january 1 exception preserved, got %+v", work.Exceptions)
	}
	foundUnusedWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w.Message, "no-such-tpl") {
			foundUnusedWarn = true
		}
	}
	if !foundUnusedWarn {
		t.Fatalf("expected warning for unused broken template, got warnings=%+v", res.Warnings)
	}

	// Unused circular template must be reported as an error.
	cycRes := ValidateText("cyc.cfg", `
define host {
	name     u1
	register 0
	use      u2
}
define host {
	name     u2
	register 0
	use      u1
}
`)
	if cycRes.Valid || len(cycRes.Errors) == 0 || !strings.Contains(cycRes.Errors[0].Message, "circular template inheritance") {
		t.Fatalf("expected error for unused cyclic templates, got %+v", cycRes)
	}
}

func TestParser_BracesBackslashesStrictIntAndUnknownType(t *testing.T) {
	cfgText := `
interval_length=60abc
define command {
	command_name json_cmd
	command_line echo {"ok": true}
}
define command {
	command_name cont_cmd
	command_line echo first \\\
	second
}
define command { command_line echo {"a":1} }
define bogus_type {
	foo bar
}
define host {
	host_name h1
	address   10.0.0.1
	check_command json_cmd
}
`
	raw, err := ParseText("edge.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText should not prematurely close block or fail continuation: %v", err)
	}
	if raw.IntervalLength != 0 {
		t.Fatalf("expected strict strconv.Atoi to reject 60abc, got IntervalLength=%d", raw.IntervalLength)
	}
	var foundJSON, foundCont, foundSingle bool
	for _, b := range raw.Blocks {
		if b.Type == "command" && b.Directives["command_name"].Value == "json_cmd" {
			foundJSON = b.Directives["command_line"].Value == `echo {"ok": true}`
		}
		if b.Type == "command" && b.Directives["command_name"].Value == "cont_cmd" {
			foundCont = strings.Contains(b.Directives["command_line"].Value, "second")
		}
		if b.Type == "command" && b.Directives["command_name"].Value == "" && b.Directives["command_line"].Value == `echo {"a":1}` {
			foundSingle = true
		}
	}
	if !foundJSON || !foundCont || !foundSingle {
		t.Fatalf("parser edge check failed: json=%v cont=%v single=%v", foundJSON, foundCont, foundSingle)
	}
	_, res, _ := Compile(raw)
	joined := formatIssues(res.Errors)
	if !strings.Contains(joined, `unknown object type "bogus_type"`) {
		t.Fatalf("expected error for unknown define block type, got:\n%s", joined)
	}
	if !strings.Contains(joined, "invalid interval_length") {
		t.Fatalf("expected error for invalid interval_length 60abc, got:\n%s", joined)
	}
}

func TestRelations_SameHostWildcardNegationEmptyWarnAndCap(t *testing.T) {
	cfgText := `
define command {
	command_name ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 10.0.0.1
	check_command ok
}
define service {
	host_name h1
	service_description DB
	check_command ok
}
define service {
	host_name h1
	service_description API
	check_command ok
}
define service {
	host_name h1
	service_description Worker
	check_command ok
}
define servicedependency {
	host_name                   h1
	service_description         DB
	dependent_service_description *,!DB,!Worker
	execution_failure_criteria  c
}
define hostdependency {
	host_name           missing-a
	dependent_host_name missing-b
}
define hostescalation {
	host_name missing-h
}
`
	raw, err := ParseText("rel.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}
	if len(cfg.ServiceDeps) != 1 || cfg.ServiceDeps[0].DependentHostName != "h1" || cfg.ServiceDeps[0].DependentServiceDescription != "API" {
		t.Fatalf("expected single same-host dependency h1/DB -> h1/API, got %+v", cfg.ServiceDeps)
	}
	warns := formatIssues(res.Warnings)
	if !strings.Contains(warns, "hostdependency matches no master or dependent hosts") || !strings.Contains(warns, "hostescalation matches no hosts") {
		t.Fatalf("expected zero-match relation warnings, got:\n%s", warns)
	}
}

func TestValidator_CyclesMembersFlapAndActiveInterval(t *testing.T) {
	bad := `
define realm {
	realm_name    r1
	default       1
	realm_members r2,ghost_realm
}
define realm {
	realm_name    r2
	realm_members r1
}
define command {
	command_name ok
	command_line builtin://check_dummy 0 OK
}
define contactgroup {
	contactgroup_name cg1
	members           ghost_contact
}
define hostgroup {
	hostgroup_name hg1
	members        ghost_host
}
define servicegroup {
	servicegroup_name sg1
	members           h1,ghost_svc
}
define host {
	host_name          h1
	address            10.0.0.1
	check_command      ok
	check_interval     0
	low_flap_threshold 30
	high_flap_threshold 10
}
define host {
	host_name     h2
	address       10.0.0.2
	check_command ok
}
define hostdependency {
	host_name           h1
	dependent_host_name h2
}
define hostdependency {
	host_name           h2
	dependent_host_name h1
}
define service {
	host_name           h1
	service_description S1
	check_command       bp_rule!h2,S2
}
define service {
	host_name           h2
	service_description S2
	check_command       bp_rule!h1,S1
}
define servicedependency {
	host_name                     h1
	service_description           S1
	dependent_host_name           h2
	dependent_service_description S2
}
define servicedependency {
	host_name                     h2
	service_description           S2
	dependent_host_name           h1
	dependent_service_description S1
}
`
	res := ValidateText("val.cfg", bad)
	if res.Valid {
		t.Fatal("expected validation failure")
	}
	joined := formatIssues(res.Errors)
	for _, want := range []string{
		`unknown realm_members entry "ghost_realm"`,
		"circular realm_members hierarchy",
		`unknown member contact "ghost_contact"`,
		`unknown member host "ghost_host"`,
		"unknown member service h1/ghost_svc",
		"check_interval must be > 0 when active_checks_enabled=1",
		"invalid flap thresholds",
		"circular hostdependency",
		"circular servicedependency",
		"circular bp_rule dependency",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected validation error %q in:\n%s", want, joined)
		}
	}
}

func TestCompiler_HashSortMultiLevelRealmFallbackAndConnectedComponents(t *testing.T) {
	// 1. HostGroup/ServiceGroup Member ordering must not alter ConfigHash.
	makeCfg := func(hgMembers []string, sgMembers []domain.ServiceKey) *CompiledConfig {
		return &CompiledConfig{
			DefaultRealm: "All",
			Realms:       map[string]domain.Realm{"All": {Name: "All", Default: true}},
			Hosts:        map[string]domain.Host{"h1": {Name: "h1", Realm: "All"}, "h2": {Name: "h2", Realm: "All"}},
			HostGrp:      map[string]domain.HostGroup{"g": {Name: "g", Members: hgMembers}},
			ServiceGrp:   map[string]domain.ServiceGroup{"sg": {Name: "sg", Members: sgMembers}},
		}
	}
	hA, err := computeConfigHash(makeCfg(
		[]string{"h1", "h2"},
		[]domain.ServiceKey{{HostName: "h1", Description: "A"}, {HostName: "h2", Description: "B"}},
	))
	if err != nil {
		t.Fatal(err)
	}
	hB, err := computeConfigHash(makeCfg(
		[]string{"h2", "h1"},
		[]domain.ServiceKey{{HostName: "h2", Description: "B"}, {HostName: "h1", Description: "A"}},
	))
	if err != nil {
		t.Fatal(err)
	}
	if hA != hB {
		t.Fatalf("ConfigHash depended on group member order: %s vs %s", hA, hB)
	}

	// 2. Multi-level parent realm fallback + empty scheduler Realm -> DefaultRealm + connected components.
	cfg := &CompiledConfig{
		DefaultRealm: "All",
		Realms: map[string]domain.Realm{
			"All":  {Name: "All", Default: true, RealmMembers: []string{"EU"}},
			"EU":   {Name: "EU", RealmMembers: []string{"FR"}},
			"FR":   {Name: "FR"},
			"Asia": {Name: "Asia"},
		},
		Hosts: map[string]domain.Host{
			"fr-a":   {Name: "fr-a", Realm: "FR"},
			"all-1":  {Name: "all-1", Realm: "All"},
			"all-2":  {Name: "all-2", Realm: "All"},
			"all-3":  {Name: "all-3", Realm: "All"},
			"all-4":  {Name: "all-4", Realm: "All"},
			"asia-1": {Name: "asia-1", Realm: "Asia"},
		},
		Services: map[domain.ServiceKey]domain.Service{
			{HostName: "all-3", Description: "BP"}: {HostName: "all-3", Description: "BP", BPRule: "all-4,HTTP"},
		},
		HostDeps: []domain.HostDependency{{HostName: "all-1", DependentHostName: "all-2"}},
	}
	scheds := []domain.SatelliteConfig{
		{Name: "eu-sched", Role: domain.RoleScheduler, Realm: "EU"},
		{Name: "all-sched-1", Role: domain.RoleScheduler, Realm: ""},
		{Name: "all-sched-2", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "all-sched-3", Role: domain.RoleScheduler, Realm: "All"},
	}
	plan := cfg.BuildDispatchPlan(scheds)
	if plan["all-sched-1"].Realm != "All" {
		t.Fatalf("expected empty scheduler Realm defaulted to All, got %q", plan["all-sched-1"].Realm)
	}
	ownerOf := func(host string) string {
		for s, sl := range plan {
			for _, h := range sl.Hosts {
				if h.Name == host {
					return s
				}
			}
		}
		return ""
	}
	if got := ownerOf("fr-a"); got != "eu-sched" {
		t.Fatalf("expected 2-hop parent realm fallback FR->EU to place fr-a on eu-sched, got %q", got)
	}
	if ownerOf("all-1") != ownerOf("all-2") {
		t.Fatalf("expected HostDep-coupled hosts on same scheduler: all-1=%s all-2=%s", ownerOf("all-1"), ownerOf("all-2"))
	}
	if ownerOf("all-3") != ownerOf("all-4") {
		t.Fatalf("expected BPRule-coupled hosts on same scheduler: all-3=%s all-4=%s", ownerOf("all-3"), ownerOf("all-4"))
	}
}

func TestBPRule_MatchGlobCycleDetectionAndDispatchColocation(t *testing.T) {
	// Cycle detection when host names contain '['/']' and service descriptions contain '/'.
	cyclicCfg := `
define command {
	command_name ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name     [prod] app-01
	address       10.0.0.1
	check_command ok
}
define host {
	host_name     [prod] app-02
	address       10.0.0.2
	check_command ok
}
define service {
	host_name           [prod] app-01
	service_description Disk /var
	check_command       bp_rule![prod] app-02,Disk /*
}
define service {
	host_name           [prod] app-02
	service_description Disk /data
	check_command       bp_rule![prod]*,Disk /var
}
`
	valRes := ValidateText("bp_glob_cycle.cfg", cyclicCfg)
	if valRes.Valid {
		t.Fatal("expected circular bp_rule dependency error for host/service names containing '['/']' and '/'")
	}
	if !strings.Contains(formatIssues(valRes.Errors), "circular bp_rule dependency") {
		t.Fatalf("expected circular bp_rule dependency error, got:\n%s", formatIssues(valRes.Errors))
	}

	// Dispatch co-location when bp_rule wildcard matches host names containing '['/']' and '/'.
	cfg := &CompiledConfig{
		DefaultRealm: "All",
		Realms:       map[string]domain.Realm{"All": {Name: "All", Default: true}},
		Hosts: map[string]domain.Host{
			"[prod]/a": {Name: "[prod]/a", Realm: "All"},
			"[prod]/b": {Name: "[prod]/b", Realm: "All"},
			"other-01": {Name: "other-01", Realm: "All"},
			"other-02": {Name: "other-02", Realm: "All"},
			"other-03": {Name: "other-03", Realm: "All"},
			"other-04": {Name: "other-04", Realm: "All"},
		},
		Services: map[domain.ServiceKey]domain.Service{
			{HostName: "[prod]/a", Description: "BP"}:   {HostName: "[prod]/a", Description: "BP", BPRule: "[prod]/*,HTTP"},
			{HostName: "[prod]/a", Description: "HTTP"}: {HostName: "[prod]/a", Description: "HTTP"},
			{HostName: "[prod]/b", Description: "HTTP"}: {HostName: "[prod]/b", Description: "HTTP"},
		},
	}
	scheds := []domain.SatelliteConfig{
		{Name: "s1", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "s2", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "s3", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "s4", Role: domain.RoleScheduler, Realm: "All"},
	}
	plan := cfg.BuildDispatchPlan(scheds)
	ownerOf := func(host string) string {
		for s, sl := range plan {
			for _, h := range sl.Hosts {
				if h.Name == host {
					return s
				}
			}
		}
		return ""
	}
	if ownerOf("[prod]/a") == "" || ownerOf("[prod]/a") != ownerOf("[prod]/b") {
		t.Fatalf("expected [prod]/a and [prod]/b co-located via bprule.MatchGlob: [prod]/a=%q [prod]/b=%q", ownerOf("[prod]/a"), ownerOf("[prod]/b"))
	}
}

func formatIssues(issues []ValidationIssue) string {
	lines := make([]string, len(issues))
	for i, iss := range issues {
		lines[i] = iss.Object + ": " + iss.Message
	}
	return strings.Join(lines, "\n")
}
