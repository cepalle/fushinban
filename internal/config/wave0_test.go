// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

func TestParser_PathConfinementAndNestedIncludes(t *testing.T) {
	parentDir := t.TempDir()
	cfgDir := filepath.Join(parentDir, "conf")
	subDir := filepath.Join(cfgDir, "sub")
	nestedDir := filepath.Join(subDir, "extra")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(parentDir, "secret.cfg")
	if err := os.WriteFile(outsideFile, []byte("$USER9$=SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Relative ../ traversal in cfg_file must be rejected.
	t.Run("reject_relative_cfg_file_escape", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_file=../secret.cfg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadRawDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), "escapes config root") {
			t.Fatalf("expected confinement error for ../secret.cfg, got %v", err)
		}
	})

	// 2. Absolute path outside baseDir in resource_file must be rejected.
	t.Run("reject_absolute_resource_file_escape", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("resource_file="+outsideFile+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadRawDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), "escapes config root") {
			t.Fatalf("expected confinement error for absolute resource_file escape, got %v", err)
		}
	})

	// 3. Relative ../ traversal in cfg_dir must be rejected.
	t.Run("reject_cfg_dir_escape", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_dir=..\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadRawDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), "escapes config root") {
			t.Fatalf("expected confinement error for cfg_dir=.., got %v", err)
		}
	})

	// 4. Nested include inside an included file trying to escape must be rejected.
	t.Run("reject_nested_include_escape", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_file=sub/inner.cfg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sub", "inner.cfg"), []byte("cfg_file=../../secret.cfg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadRawDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), "escapes config root") {
			t.Fatalf("expected confinement error for nested escape, got %v", err)
		}
	})

	// 5. Symlink escape inside cfg_dir must be rejected (when OS permits symlinks).
	t.Run("reject_symlink_escape", func(t *testing.T) {
		dir := t.TempDir()
		linkPath := filepath.Join(dir, "evil.cfg")
		if err := os.Symlink(outsideFile, linkPath); err != nil {
			t.Skipf("symlinks unavailable in this environment: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "shinken.cfg"), []byte("cfg_file=evil.cfg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadRawDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), "escapes config root") {
			t.Fatalf("expected confinement error for symlink escape, got %v", err)
		}
	})

	// 6. Legitimate nested cfg_file, cfg_dir, resource_file + cyclic includes terminate cleanly.
	t.Run("valid_nested_includes_and_cycle_safety", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(cfgDir, "shinken.cfg"), []byte("cfg_file=sub/a.cfg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "a.cfg"), []byte("cfg_file=b.cfg\nresource_file=res.cfg\ncfg_dir=extra\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// b.cfg cycles back to a.cfg and shinken.cfg.
		bCfg := "cfg_file=a.cfg\ncfg_file=../shinken.cfg\ndefine command {\n  command_name ok\n  command_line $USER1$check_dummy 0 OK\n}\n"
		if err := os.WriteFile(filepath.Join(subDir, "b.cfg"), []byte(bCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "res.cfg"), []byte("$USER1$=builtin://\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		hCfg := "define host {\n  host_name nested-host\n  address 10.0.0.1\n  check_command ok\n}\n"
		if err := os.WriteFile(filepath.Join(nestedDir, "host.cfg"), []byte(hCfg), 0o600); err != nil {
			t.Fatal(err)
		}

		cfg, res, err := LoadDirectory(cfgDir)
		if err != nil || !res.Valid {
			t.Fatalf("expected nested includes with cycle safety to compile cleanly, err=%v errors=%+v", err, res.Errors)
		}
		if cfg.UserMacros["$USER1$"] != "builtin://" {
			t.Fatalf("expected nested resource_file macro $USER1$=builtin://, got %q", cfg.UserMacros["$USER1$"])
		}
		if _, ok := cfg.Hosts["nested-host"]; !ok {
			t.Fatal("expected host from nested cfg_dir to be loaded")
		}
	})
}

func TestComputeConfigHash_CoversAllCollectionsDeterministically(t *testing.T) {
	baseCfg := func() *CompiledConfig {
		return &CompiledConfig{
			DefaultRealm: "All",
			Realms:       map[string]domain.Realm{"All": {Name: "All", Default: true}},
			Hosts:        map[string]domain.Host{"h1": {Name: "h1", Realm: "All"}, "h2": {Name: "h2", Realm: "All"}},
			Services:     map[domain.ServiceKey]domain.Service{{HostName: "h1", Description: "S1"}: {HostName: "h1", Description: "S1"}},
			Commands:     map[string]domain.Command{"c1": {Name: "c1", CommandLine: "builtin://check_dummy 0 OK"}},
			Contacts:     map[string]domain.Contact{"alice": {Name: "alice"}},
			ContactGrp:   map[string]domain.ContactGroup{"ops": {Name: "ops", Members: []string{"alice"}}},
			HostGrp:      map[string]domain.HostGroup{"web": {Name: "web", Members: []string{"h1"}}},
			ServiceGrp:   map[string]domain.ServiceGroup{"http": {Name: "http", Members: []domain.ServiceKey{{HostName: "h1", Description: "S1"}}}},
			TimePeriod:   map[string]domain.TimePeriod{"24x7": {Name: "24x7"}},
			HostDeps:     []domain.HostDependency{{HostName: "h1", DependentHostName: "h2"}},
			ServiceDeps:  []domain.ServiceDependency{{HostName: "h1", ServiceDescription: "S1", DependentHostName: "h2", DependentServiceDescription: "S2"}},
			HostEscs:     []domain.HostEscalation{{HostName: "h1", FirstNotification: 1}},
			ServiceEscs:  []domain.ServiceEscalation{{HostName: "h1", ServiceDescription: "S1", FirstNotification: 1}},
			Satellites:   []domain.SatelliteConfig{{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Port: 7768}},
		}
	}

	baseHash, err := computeConfigHash(baseCfg())
	if err != nil {
		t.Fatalf("computeConfigHash base: %v", err)
	}

	mutations := []struct {
		name   string
		mutate func(c *CompiledConfig)
	}{
		{"ContactGrp", func(c *CompiledConfig) { c.ContactGrp["ops"] = domain.ContactGroup{Name: "ops", Members: []string{"alice", "bob"}} }},
		{"HostGrp", func(c *CompiledConfig) { c.HostGrp["web"] = domain.HostGroup{Name: "web", Members: []string{"h1", "h2"}} }},
		{"ServiceGrp", func(c *CompiledConfig) { c.ServiceGrp["http"] = domain.ServiceGroup{Name: "http", Alias: "changed"} }},
		{"HostDeps", func(c *CompiledConfig) { c.HostDeps[0].InheritsParent = true }},
		{"ServiceDeps", func(c *CompiledConfig) { c.ServiceDeps[0].DependencyPeriod = "24x7" }},
		{"HostEscs", func(c *CompiledConfig) { c.HostEscs[0].FirstNotification = 2 }},
		{"ServiceEscs", func(c *CompiledConfig) { c.ServiceEscs[0].LastNotification = 5 }},
		{"Satellites", func(c *CompiledConfig) { c.Satellites[0].Port = 7799 }},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			c := baseCfg()
			tc.mutate(c)
			h, err := computeConfigHash(c)
			if err != nil {
				t.Fatalf("computeConfigHash(%s): %v", tc.name, err)
			}
			if h == baseHash {
				t.Fatalf("mutating %s did not change config hash (still %q)", tc.name, h)
			}
		})
	}

	// Reordering slice collections must produce the exact same hash.
	c1 := baseCfg()
	c1.Satellites = []domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Port: 7768},
		{Name: "sched-2", Role: domain.RoleScheduler, Port: 7769},
	}
	c2 := baseCfg()
	c2.Satellites = []domain.SatelliteConfig{
		{Name: "sched-2", Role: domain.RoleScheduler, Port: 7769},
		{Name: "sched-1", Role: domain.RoleScheduler, Port: 7768},
	}
	h1, _ := computeConfigHash(c1)
	h2, _ := computeConfigHash(c2)
	if h1 != h2 {
		t.Fatalf("satellite slice order changed hash: %q != %q", h1, h2)
	}
}

func TestImmutability_ServiceExpansionAndBuildDispatchPlan(t *testing.T) {
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name check_ok
	command_line builtin://check_dummy 0 OK
}
define contact {
	contact_name alice
	email alice@example.com
}
define contactgroup {
	contactgroup_name ops
	members alice
}
define host {
	host_name web-01
	address 10.0.0.1
	check_command check_ok
	check_period 24x7
	contacts alice
	contact_groups ops
	_ROLE web
}
define host {
	host_name web-02
	address 10.0.0.2
	check_command check_ok
	check_period 24x7
	contacts alice
	contact_groups ops
	_ROLE web
}
define service {
	host_name web-01,web-02
	service_description HTTP
	servicegroups web-svcs
	check_command check_ok
	check_period 24x7
	notification_options w,c,r
	contacts alice
	contact_groups ops
	_TIER edge
}
define hostdependency {
	host_name web-01
	dependent_host_name web-02
	execution_failure_criteria d,u
}
`
	raw, err := ParseText("immut.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile: err=%v errors=%+v", err, res.Errors)
	}

	// Mutating web-01/HTTP slices & maps must NOT affect web-02/HTTP.
	s1 := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}]
	s2 := cfg.Services[domain.ServiceKey{HostName: "web-02", Description: "HTTP"}]
	s1.ServiceGroups[0] = "MUTATED"
	s1.NotificationOptions[0] = "MUTATED"
	s1.Contacts[0] = "MUTATED"
	s1.ContactGroups[0] = "MUTATED"
	s1.CustomVars["_TIER"] = "MUTATED"
	if s2.ServiceGroups[0] != "web-svcs" || s2.NotificationOptions[0] != "w" ||
		s2.Contacts[0] != "alice" || s2.ContactGroups[0] != "ops" || s2.CustomVars["_TIER"] != "edge" {
		t.Fatalf("service expansion shared mutable slices/maps between hosts: s2=%+v", s2)
	}

	// Mutating scheduler-1 dispatch slice must NOT affect scheduler-2 or cfg.
	plan := cfg.BuildDispatchPlan([]domain.SatelliteConfig{
		{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All"},
		{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All"},
	})
	sl1 := plan["sched-1"]
	sl2 := plan["sched-2"]
	sl1.ContactGroups[0].Members[0] = "MUTATED"
	sl1.HostDependencies[0].ExecutionFailureCriteria[0] = "MUTATED"
	sl1.Hosts[0].CustomVars["_ROLE"] = "MUTATED"
	if sl2.ContactGroups[0].Members[0] != "alice" {
		t.Fatalf("BuildDispatchPlan shared ContactGroups between schedulers: %+v", sl2.ContactGroups)
	}
	if sl2.HostDependencies[0].ExecutionFailureCriteria[0] != "d" {
		t.Fatalf("BuildDispatchPlan shared HostDependencies between schedulers: %+v", sl2.HostDependencies)
	}
	if cfg.Hosts[sl1.Hosts[0].Name].CustomVars["_ROLE"] != "web" {
		t.Fatalf("BuildDispatchPlan shared Host CustomVars with CompiledConfig")
	}
}

func TestValidation_StrictChecksDuplicatesAndDeterministicSort(t *testing.T) {
	badCfg := `
interval_length=-5
define realm {
	realm_name R1
	default 1
}
define realm {
	realm_name R2
	default 1
}
define realm {
	realm_name R1
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define timeperiod {
	timeperiod_name tp_a
	monday 00:00-24:00
	exclude tp_b
}
define timeperiod {
	timeperiod_name tp_b
	monday 00:00-24:00
	exclude tp_a
}
define timeperiod {
	timeperiod_name tp_self
	monday 00:00-24:00
	exclude tp_self,missing_tp
}
define timeperiod {
	timeperiod_name tp_a
	monday 00:00-24:00
}
define contact {
	contact_name c1
	host_notification_options d,z
	service_notification_options w,q
}
define contact {
	contact_name c1
}
define contactgroup {
	contactgroup_name cg1
	members c1
}
define contactgroup {
	contactgroup_name cg1
}
define hostgroup {
	hostgroup_name hg1
}
define hostgroup {
	hostgroup_name hg1
}
define servicegroup {
	servicegroup_name sg1
}
define servicegroup {
	servicegroup_name sg1
}
define host {
	host_name h1
	check_command chk
	max_check_attempts 0
	check_interval notaduration
	low_flap_threshold notanumber
	notification_options d,x
}
define host {
	host_name h2
	check_command chk
	max_check_attempts notanint
}
define service {
	host_name h1
	service_description S1
	check_command chk
	realm missing_realm
	notification_options c,y
}
define hostdependency {
	host_name h1
	dependent_host_name h2
	dependency_period ghost_tp
	execution_failure_criteria d,z
}
define servicedependency {
	host_name h1
	service_description S1
	dependent_host_name h2
	dependent_service_description S2
	dependency_period ghost_tp
	notification_failure_criteria c,z
}
define hostescalation {
	host_name h1
	first_notification 0
	last_notification -1
	escalation_period ghost_tp
	contacts ghost_contact
	contact_groups ghost_cg
	escalation_options d,z
}
define serviceescalation {
	host_name h1
	service_description MissingSvc
	first_notification 3
	last_notification 1
	escalation_period ghost_tp
	contacts ghost_contact
	contact_groups ghost_cg
	escalation_options c,z
}
`
	res1 := ValidateText("strict.cfg", badCfg)
	res2 := ValidateText("strict.cfg", badCfg)
	if res1.Valid {
		t.Fatal("expected strict validation to fail")
	}

	// Verify deterministic ordering across repeated runs.
	if len(res1.Errors) != len(res2.Errors) {
		t.Fatalf("non-deterministic error count: %d vs %d", len(res1.Errors), len(res2.Errors))
	}
	for i := range res1.Errors {
		if res1.Errors[i] != res2.Errors[i] {
			t.Fatalf("non-deterministic error order at %d: %+v vs %+v", i, res1.Errors[i], res2.Errors[i])
		}
	}

	var msgs []string
	for _, e := range res1.Errors {
		msgs = append(msgs, e.Object+": "+e.Message)
	}
	joined := strings.Join(msgs, "\n")

	wantSubs := []string{
		"invalid interval_length",
		"multiple realms marked default=1: R1, R2",
		`duplicate realm "R1"`,
		`duplicate command "chk"`,
		`duplicate timeperiod "tp_a"`,
		`duplicate contact "c1"`,
		`duplicate contactgroup "cg1"`,
		`duplicate hostgroup "hg1"`,
		`duplicate servicegroup "sg1"`,
		"max_check_attempts must be >= 1",
		`invalid duration for check_interval: "notaduration"`,
		`invalid number for low_flap_threshold: "notanumber"`,
		`invalid integer for max_check_attempts: "notanint"`,
		`unknown realm "missing_realm"`,
		`invalid notification_options option "x"`,
		`invalid notification_options option "y"`,
		`invalid host_notification_options option "z"`,
		`invalid service_notification_options option "q"`,
		"timeperiod cannot exclude itself",
		`unknown excluded timeperiod "missing_tp"`,
		"circular timeperiod exclusion: tp_a -> tp_b -> tp_a",
		`unknown dependency_period "ghost_tp"`,
		`invalid execution_failure_criteria option "z"`,
		`invalid notification_failure_criteria option "z"`,
		"first_notification must be >= 1",
		"last_notification (1) must be 0 or >= first_notification (3)",
		`unknown escalation_period "ghost_tp"`,
		`unknown contact "ghost_contact"`,
		`unknown contact_group "ghost_cg"`,
		`invalid escalation_options option "z"`,
		"unknown service h1/MissingSvc",
	}
	for _, sub := range wantSubs {
		if !strings.Contains(joined, sub) {
			t.Errorf("missing expected validation error containing %q\ngot:\n%s", sub, joined)
		}
	}
}

func TestMigrate_UsesMacroSplitCommandLineWithQuotedArgs(t *testing.T) {
	legacy := `
define command {
    command_name check_welcome
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -s "Welcome Home" -e 200
}
define command {
    command_name check_broken_quote
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -s "unterminated
}
define host {
    host_name h1
    address 10.0.0.1
    check_command check_welcome
}
`
	rep, err := MigrateLegacyText("quoted.cfg", legacy, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if !strings.Contains(rep.CombinedCfg, `builtin://check_http -H $HOSTADDRESS$ -s "Welcome Home" -e 200`) {
		t.Fatalf("expected quoted arg preserved cleanly, got:\n%s", rep.CombinedCfg)
	}
	// Verify converted command tokenizes back cleanly via macro.SplitCommandLine.
	args, err := macro.SplitCommandLine(`builtin://check_http -H $HOSTADDRESS$ -s "Welcome Home" -e 200`)
	if err != nil || len(args) != 7 || args[4] != "Welcome Home" {
		t.Fatalf("converted command failed SplitCommandLine roundtrip: %v %#v", err, args)
	}
	foundQuoteWarn := false
	for _, w := range rep.Warnings {
		if strings.Contains(w.Message, "Could not tokenize") {
			foundQuoteWarn = true
		}
	}
	if !foundQuoteWarn {
		t.Fatalf("expected warning for unterminated quote command, got warnings=%+v", rep.Warnings)
	}
}

func TestParseExternalCommandWithTime(t *testing.T) {
	fixed := time.Date(2026, 8, 15, 12, 30, 0, 0, time.UTC)
	cmd, err := ParseExternalCommandWithTime("ENABLE_HOST_CHECK;web-01", "ops", fixed)
	if err != nil {
		t.Fatalf("ParseExternalCommandWithTime: %v", err)
	}
	if !cmd.Timestamp.Equal(fixed) {
		t.Fatalf("Timestamp = %v, want %v", cmd.Timestamp, fixed)
	}
}
