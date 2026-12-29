// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestLegacyNagiosFixture_FullParityLoad(t *testing.T) {
	legacyDir := filepath.Join("testdata", "legacy-nagios")
	raw, err := LoadRawDirectory(legacyDir)
	if err != nil {
		t.Fatalf("LoadRawDirectory: %v", err)
	}
	for _, key := range []string{
		"illegal_object_name_chars",
		"illegal_macro_output_chars",
		"host_check_timeout",
		"service_check_timeout",
		"notification_timeout",
		"event_handler_timeout",
		"check_host_freshness",
		"check_service_freshness",
		"use_regexp_matching",
		"enable_notifications",
		"enable_flap_detection",
		"enable_event_handlers",
		"execute_host_checks",
		"execute_service_checks",
		"object_cache_file",
		"status_file",
		"state_retention_file",
		"log_file",
		"command_file",
	} {
		if !IsKnownNagiosGlobalDirective(key) {
			t.Errorf("expected IsKnownNagiosGlobalDirective(%q) == true", key)
		}
		if _, ok := raw.GlobalSettings[key]; !ok {
			t.Errorf("expected nagios.cfg directive %q recorded in GlobalSettings", key)
		}
	}
	if got := raw.GlobalSettings["illegal_object_name_chars"]; got != "`~!$%^&*|'\"<>?,()=" {
		t.Errorf("unexpected illegal_object_name_chars: %q", got)
	}

	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile legacy-nagios failed: err=%v errors=%+v", err, res.Errors)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected zero warnings on legacy-nagios fixture, got %+v", res.Warnings)
	}

	// Verify nested hostgroups (2 levels deep: all-infra -> all-web -> prod-web,staging-web + db-servers).
	allWeb := cfg.HostGrp["all-web"]
	if !slices.Equal(allWeb.HostGroupMembers, []string{"prod-web", "staging-web"}) {
		t.Errorf("expected raw HostGroupMembers preserved on all-web, got %v", allWeb.HostGroupMembers)
	}
	if !slices.Equal(allWeb.Members, []string{"staging-01", "web-01", "web-02"}) {
		t.Errorf("expected all-web resolved Members=[staging-01 web-01 web-02], got %v", allWeb.Members)
	}
	allInfra := cfg.HostGrp["all-infra"]
	if !slices.Equal(allInfra.Members, []string{"db-1", "db-2", "staging-01", "web-01", "web-02"}) {
		t.Errorf("expected all-infra transitive Members=[db-1 db-2 staging-01 web-01 web-02], got %v", allInfra.Members)
	}
	if !slices.Contains(cfg.Hosts["web-01"].HostGroups, "all-infra") || !slices.Contains(cfg.Hosts["web-01"].HostGroups, "all-web") {
		t.Errorf("expected web-01.HostGroups to include parent groups all-web & all-infra, got %v", cfg.Hosts["web-01"].HostGroups)
	}

	// Verify nested contactgroups.
	allOncall := cfg.ContactGrp["all-oncall"]
	if !slices.Equal(allOncall.ContactGroupMembers, []string{"l1-oncall", "l2-oncall"}) {
		t.Errorf("expected raw ContactGroupMembers preserved, got %v", allOncall.ContactGroupMembers)
	}
	if !slices.Equal(allOncall.Members, []string{"oncall-lead", "oncall-primary"}) {
		t.Errorf("expected all-oncall Members=[oncall-lead oncall-primary], got %v", allOncall.Members)
	}
	if got := cfg.Contacts["oncall-primary"].Pager; got != "+1-555-0101" {
		t.Errorf("expected oncall-primary pager=+1-555-0101, got %q", got)
	}

	// Verify nested servicegroups.
	coreSvcs := cfg.ServiceGrp["core-svcs"]
	if !slices.Equal(coreSvcs.ServiceGroupMembers, []string{"web-http", "db-health"}) {
		t.Errorf("expected raw ServiceGroupMembers preserved, got %v", coreSvcs.ServiceGroupMembers)
	}
	wantCoreMembers := []domain.ServiceKey{
		{HostName: "db-1", Description: "PostgreSQL"},
		{HostName: "db-2", Description: "PostgreSQL"},
		{HostName: "web-01", Description: "HTTP"},
		{HostName: "web-02", Description: "HTTP"},
	}
	if !slices.Equal(coreSvcs.Members, wantCoreMembers) {
		t.Errorf("expected core-svcs Members=%+v, got %+v", wantCoreMembers, coreSvcs.Members)
	}

	// Verify Host Nagios 3/4 fields.
	w1 := cfg.Hosts["web-01"]
	if w1.DisplayName != "Frontend Web 01" {
		t.Errorf("web-01 DisplayName=%q, want Frontend Web 01", w1.DisplayName)
	}
	if !w1.CheckFreshness || w1.FreshnessThreshold != 600*time.Second {
		t.Errorf("web-01 freshness=%v/%s, want true/10m0s", w1.CheckFreshness, w1.FreshnessThreshold)
	}
	if !slices.Equal(w1.StalkingOptions, []string{"o", "d", "u"}) || !slices.Equal(w1.FlapDetectionOptions, []string{"o", "d", "u"}) || w1.InitialState != "o" {
		t.Errorf("web-01 options mismatch: stalk=%v flap=%v initial=%q", w1.StalkingOptions, w1.FlapDetectionOptions, w1.InitialState)
	}
	if w1.CheckInterval != 5*time.Minute || w1.RetryInterval != 1*time.Minute {
		t.Errorf("web-01 intervals mismatch: check=%s retry=%s", w1.CheckInterval, w1.RetryInterval)
	}
	if w1.Notes != "Primary edge web server" || w1.Coords2D != "120,240" {
		t.Errorf("web-01 hostextinfo not merged: notes=%q coords=%q", w1.Notes, w1.Coords2D)
	}

	// Verify Service Nagios 3/4 fields & wildcard/negation expansion.
	hb := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "Passive Heartbeat"}]
	if !hb.CheckFreshness || hb.FreshnessThreshold != 120*time.Second {
		t.Errorf("Passive Heartbeat freshness=%v/%s, want true/2m0s", hb.CheckFreshness, hb.FreshnessThreshold)
	}
	if !slices.Equal(hb.StalkingOptions, []string{"o", "w", "u", "c"}) || !slices.Equal(hb.FlapDetectionOptions, []string{"o", "w", "u", "c"}) || hb.InitialState != "o" {
		t.Errorf("Passive Heartbeat options mismatch: stalk=%v flap=%v initial=%q", hb.StalkingOptions, hb.FlapDetectionOptions, hb.InitialState)
	}
	for _, wantKey := range []domain.ServiceKey{
		{HostName: "web-01", Description: "HTTP"},
		{HostName: "web-02", Description: "HTTP"},
		{HostName: "web-01", Description: "SSH"},
		{HostName: "web-02", Description: "SSH"},
		{HostName: "db-1", Description: "SSH"},
		{HostName: "db-2", Description: "SSH"},
		{HostName: "db-1", Description: "PostgreSQL"},
		{HostName: "db-2", Description: "PostgreSQL"},
	} {
		if _, ok := cfg.Services[wantKey]; !ok {
			t.Errorf("expected expanded service %s to exist", wantKey)
		}
	}
	for _, unwanted := range []domain.ServiceKey{
		{HostName: "staging-01", Description: "HTTP"},
		{HostName: "staging-01", Description: "SSH"},
	} {
		if _, ok := cfg.Services[unwanted]; ok {
			t.Errorf("expected excluded service %s NOT to exist", unwanted)
		}
	}

	// Verify serviceextinfo merged on glob web-*.
	for _, h := range []string{"web-01", "web-02"} {
		s := cfg.Services[domain.ServiceKey{HostName: h, Description: "HTTP"}]
		if s.Notes != "Public HTTP health endpoint" || s.IconImage != "http.png" {
			t.Errorf("serviceextinfo not merged onto %s/HTTP: %+v", h, s)
		}
	}

	// Verify same-host servicedependencies & escalations.
	if len(cfg.ServiceDeps) != 2 {
		t.Fatalf("expected 2 same-host servicedependencies, got %+v", cfg.ServiceDeps)
	}
	for _, sd := range cfg.ServiceDeps {
		if sd.HostName != sd.DependentHostName || sd.ServiceDescription != "HTTP" || sd.DependentServiceDescription != "App API" {
			t.Errorf("unexpected servicedependency: %+v", sd)
		}
	}
	if len(cfg.HostEscs) != 2 || len(cfg.ServiceEscs) != 2 {
		t.Fatalf("expected 2 host escalations and 2 service escalations on web-*, got host=%d svc=%d", len(cfg.HostEscs), len(cfg.ServiceEscs))
	}

	// Verify holidays timeperiod date exceptions.
	if got := len(cfg.TimePeriod["us-holidays"].Exceptions); got != 3 {
		t.Errorf("expected 3 date exceptions in us-holidays, got %d", got)
	}
}

func TestNagios34_MultipleResourceFilesRecursiveCfgDirAndGroupGlobAndGoDuration(t *testing.T) {
	dir := t.TempDir()
	deepDir := filepath.Join(dir, "objects", "tier", "web")
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nagiosCfg := `
resource_file=res1.cfg
resource_file=res2.cfg
cfg_dir=objects
`
	if err := os.WriteFile(filepath.Join(dir, "nagios.cfg"), []byte(nagiosCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "res1.cfg"), []byte("$USER1$=first\n$USER2$=from-res1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "res2.cfg"), []byte("$USER2$=from-res2\n$USER3$=from-res2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deepCfg := `
define command {
    command_name check_ok
    command_line builtin://check_dummy 0 OK
}
define hostgroup {
    hostgroup_name web-prod
    alias Prod Web
}
define hostgroup {
    hostgroup_name web-staging
    alias Staging Web
}
define hostgroup {
    hostgroup_name db-prod
    alias Prod DB
}
define host {
    host_name           web-a
    address             10.0.0.1
    hostgroup_name      web-prod
    check_command       check_ok
    check_freshness     1
    freshness_threshold 2m
}
define host {
    host_name      web-b
    address        10.0.0.2
    hostgroup_name web-staging
    check_command  check_ok
}
define host {
    host_name      db-a
    address        10.0.0.3
    hostgroup_name db-prod
    check_command  check_ok
}
define service {
    hostgroup_name      web-*,!*-staging
    service_description GlobHTTP
    check_command       check_ok
    check_freshness     1
    freshness_threshold 90s
}
define host {
    name          tpl-base
    register      0
    check_command check_ok
}
define hostgroup {
    name             base-hg
    register         0
    hostgroup_members web-prod
}
define hostgroup {
    use               base-hg
    hostgroup_name    combined-hg
    hostgroup_members +db-prod
}
define servicegroup {
    name                 base-sg
    register             0
    servicegroup_members sg-a
}
define servicegroup {
    servicegroup_name sg-a
    members           web-a,GlobHTTP
}
define servicegroup {
    servicegroup_name sg-b
    members           web-a,GlobHTTP
}
define servicegroup {
    use                  base-sg
    servicegroup_name    combined-sg
    servicegroup_members +sg-b
}
define contact {
    contact_name c1
    pager        555-0100
}
define contact {
    contact_name c2
    pager        555-0200
}
define contactgroup {
    contactgroup_name cg-a
    members           c1
}
define contactgroup {
    contactgroup_name cg-b
    members           c2
}
define contactgroup {
    name                 base-cg
    register             0
    contactgroup_members cg-a
}
define contactgroup {
    use                  base-cg
    contactgroup_name    combined-cg
    contactgroup_members +cg-b
}
`
	if err := os.WriteFile(filepath.Join(deepDir, "deep.cfg"), []byte(deepCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, res, err := LoadDirectory(dir)
	if err != nil || !res.Valid {
		t.Fatalf("LoadDirectory failed: err=%v errors=%+v", err, res.Errors)
	}
	if cfg.UserMacros["$USER1$"] != "first" || cfg.UserMacros["$USER2$"] != "from-res2" || cfg.UserMacros["$USER3$"] != "from-res2" {
		t.Fatalf("unexpected merged UserMacros: %+v", cfg.UserMacros)
	}
	if cfg.Hosts["web-a"].FreshnessThreshold != 2*time.Minute {
		t.Errorf("expected Go duration freshness_threshold=2m, got %s", cfg.Hosts["web-a"].FreshnessThreshold)
	}
	if cfg.Services[domain.ServiceKey{HostName: "web-a", Description: "GlobHTTP"}].FreshnessThreshold != 90*time.Second {
		t.Errorf("expected Go duration freshness_threshold=90s on GlobHTTP")
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "web-b", Description: "GlobHTTP"}]; ok {
		t.Errorf("expected !*-staging on hostgroup_name to exclude web-b")
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "db-a", Description: "GlobHTTP"}]; ok {
		t.Errorf("expected db-a not matched by web-*")
	}

	// Verify additive "+" inheritance on *_members directives.
	if !slices.Equal(cfg.HostGrp["combined-hg"].HostGroupMembers, []string{"web-prod", "db-prod"}) {
		t.Errorf("additive hostgroup_members=%v, want [web-prod db-prod]", cfg.HostGrp["combined-hg"].HostGroupMembers)
	}
	if !slices.Equal(cfg.HostGrp["combined-hg"].Members, []string{"db-a", "web-a"}) {
		t.Errorf("combined-hg Members=%v, want [db-a web-a]", cfg.HostGrp["combined-hg"].Members)
	}
	if !slices.Equal(cfg.ServiceGrp["combined-sg"].ServiceGroupMembers, []string{"sg-a", "sg-b"}) {
		t.Errorf("additive servicegroup_members=%v, want [sg-a sg-b]", cfg.ServiceGrp["combined-sg"].ServiceGroupMembers)
	}
	if len(cfg.ServiceGrp["combined-sg"].Members) != 1 {
		t.Errorf("expected deduplicated combined-sg Members len=1, got %+v", cfg.ServiceGrp["combined-sg"].Members)
	}
	if !slices.Equal(cfg.ContactGrp["combined-cg"].ContactGroupMembers, []string{"cg-a", "cg-b"}) {
		t.Errorf("additive contactgroup_members=%v, want [cg-a cg-b]", cfg.ContactGrp["combined-cg"].ContactGroupMembers)
	}
	if !slices.Equal(cfg.ContactGrp["combined-cg"].Members, []string{"c1", "c2"}) {
		t.Errorf("combined-cg Members=%v, want [c1 c2]", cfg.ContactGrp["combined-cg"].Members)
	}
}

func TestValidator_NestedGroupCyclesAndUnknownReferencesAndHash(t *testing.T) {
	bad := `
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
    service_description S1
    check_command ok
}
define hostgroup {
    hostgroup_name hg-a
    hostgroup_members hg-b,hg-missing
}
define hostgroup {
    hostgroup_name hg-b
    hostgroup_members hg-a
}
define hostgroup {
    hostgroup_name hg-self
    hostgroup_members hg-self
}
define servicegroup {
    servicegroup_name sg-a
    servicegroup_members sg-b,sg-missing
}
define servicegroup {
    servicegroup_name sg-b
    servicegroup_members sg-a
}
define servicegroup {
    servicegroup_name sg-self
    servicegroup_members sg-self
}
define contactgroup {
    contactgroup_name cg-a
    contactgroup_members cg-b,cg-missing
}
define contactgroup {
    contactgroup_name cg-b
    contactgroup_members cg-a
}
define contactgroup {
    contactgroup_name cg-self
    contactgroup_members cg-self
}
`
	res := ValidateText("cycles.cfg", bad)
	if res.Valid {
		t.Fatal("expected nested group cycle/unknown validation failure")
	}
	joined := formatIssues(res.Errors)
	for _, want := range []string{
		`unknown hostgroup_members entry "hg-missing"`,
		"hostgroup cannot list itself in hostgroup_members",
		"circular hostgroup_members hierarchy: hg-a -> hg-b -> hg-a",
		`unknown servicegroup_members entry "sg-missing"`,
		"servicegroup cannot list itself in servicegroup_members",
		"circular servicegroup_members hierarchy: sg-a -> sg-b -> sg-a",
		`unknown contactgroup_members entry "cg-missing"`,
		"contactgroup cannot list itself in contactgroup_members",
		"circular contactgroup_members hierarchy: cg-a -> cg-b -> cg-a",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected validation error %q in:\n%s", want, joined)
		}
	}

	// Verify computeConfigHash is order-independent for *GroupMembers.
	makeCfg := func(sub []string) *CompiledConfig {
		return &CompiledConfig{
			DefaultRealm: "All",
			Realms:       map[string]domain.Realm{"All": {Name: "All", Default: true}},
			HostGrp:      map[string]domain.HostGroup{"g": {Name: "g", HostGroupMembers: sub}},
			ServiceGrp:   map[string]domain.ServiceGroup{"sg": {Name: "sg", ServiceGroupMembers: sub}},
			ContactGrp:   map[string]domain.ContactGroup{"cg": {Name: "cg", ContactGroupMembers: sub}},
		}
	}
	h1, err := computeConfigHash(makeCfg([]string{"a", "b"}))
	if err != nil {
		t.Fatal(err)
	}
	h2, err := computeConfigHash(makeCfg([]string{"b", "a"}))
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("ConfigHash depended on *GroupMembers order: %s vs %s", h1, h2)
	}
}

func TestMatchGlob_SlashAgnosticAndLiteralBrackets(t *testing.T) {
	cases := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"web-*", "web-01", true},
		{"web*", "web/01", true},
		{"web/*", "web/a/b", true},
		{"db-?", "db-1", true},
		{"db-?", "db-12", false},
		{"host-[a]", "host-[a]", true},
		{"host-[a]", "host-a", false},
		{"host-[unclosed", "host-[unclosed", true},
		{"*-staging", "web-staging", true},
		{"*-staging", "web-prod", false},
		{"*", "anything/at/all", true},
	}
	for _, tc := range cases {
		if got := bprule.MatchGlob(tc.pattern, tc.value); got != tc.want {
			t.Errorf("bprule.MatchGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}
