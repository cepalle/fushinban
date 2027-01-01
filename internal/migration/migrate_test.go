// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/macro"
)

func TestLegacyNagios_NagiosCfgEntrypoint(t *testing.T) {
	dir := t.TempDir()
	nagiosCfg := `
interval_length=60
cfg_file=objects.cfg
`
	objectsCfg := `
define command {
    command_name check_tcp_custom
    command_line /usr/lib/nagios/plugins/check_tcp -H $HOSTADDRESS$ -p $ARG1$
}
define host {
    host_name             db-legacy
    address               10.1.2.3
    check_command         check_tcp_custom!5432
    normal_check_interval 2
    retry_check_interval  1
    max_check_attempts    3
}
`
	if err := os.WriteFile(filepath.Join(dir, "nagios.cfg"), []byte(nagiosCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "objects.cfg"), []byte(objectsCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Direct load works even without a 24x7 timeperiod defined!
	cfg, res, err := config.LoadDirectory(dir)
	if err != nil || !res.Valid {
		t.Fatalf("expected nagios.cfg directory to compile cleanly, err=%v errors=%+v", err, res.Errors)
	}
	if cfg.Hosts["db-legacy"].CheckInterval != 2*time.Minute {
		t.Fatalf("expected 2m check interval, got %s", cfg.Hosts["db-legacy"].CheckInterval)
	}

	// Auto-migrate detects format=nagios and converts plugin to builtin://check_tcp.
	rep, err := MigrateLegacyDirectory(dir, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyDirectory failed: %v", err)
	}
	if rep.SourceFormat != "nagios" {
		t.Fatalf("expected SourceFormat=nagios, got %q", rep.SourceFormat)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected migrated Nagios config valid, errors=%+v", rep.Validation.Errors)
	}
	if !strings.Contains(rep.CombinedCfg, "builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$") {
		t.Fatalf("expected check_tcp rewritten to builtin://check_tcp, got:\n%s", rep.CombinedCfg)
	}
}

func TestMigrateLegacyDirectory_FullShinken2ConversionAndWrite(t *testing.T) {
	legacyDir := filepath.Join("..", "config", "testdata", "legacy-shinken")
	rep, err := MigrateLegacyDirectory(legacyDir, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyDirectory failed: %v", err)
	}
	if rep.SourceFormat != "shinken-2.x" {
		t.Fatalf("expected SourceFormat=shinken-2.x, got %q", rep.SourceFormat)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected migrated config valid, errors=%+v", rep.Validation.Errors)
	}

	// Verify built-in plugin conversions.
	for _, want := range []string{
		"builtin://check_icmp -H $HOSTADDRESS$ -w 3000.0,80% -c 5000.0,100% -n 3",
		"builtin://check_http -H $HOSTADDRESS$ -u $ARG1$ -S",
		"builtin://check_tls -H $HOSTADDRESS$ -p 443 -w 30 -c 7",
		"builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$",
		"builtin://check_snmp -H $HOSTADDRESS$ -P 2c -C $USER2$ -o 1.3.6.1.2.1.1.3.0 -l uptime",
		"builtin://check_nrpe -H $HOSTADDRESS$ -c $ARG1$ -a $ARG2$",
		"builtin://notify_smtp",
		"bp_rule!(app-01,HTTP | app-02,HTTP) & core-sw-01,SNMP Uptime",
		"check_interval",
		"5m",
		"business_impact",
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Errorf("expected migrated CombinedCfg to contain %q\n---\n%s", want, rep.CombinedCfg)
		}
	}

	// Verify custom external plugin was preserved & warned about.
	if !strings.Contains(rep.CombinedCfg, "/opt/company/plugins/check_custom_oracle.sh") {
		t.Fatal("custom external plugin should be preserved unchanged")
	}
	foundCustomWarn := false
	for _, w := range rep.Warnings {
		if strings.Contains(w.Message, "check_custom_oracle.sh") {
			foundCustomWarn = true
		}
	}
	if !foundCustomWarn {
		t.Fatalf("expected warning for custom external plugin, got warnings=%+v", rep.Warnings)
	}
	// poller_tag is now preserved as a supported directive instead of emitting a warning.
	if !strings.Contains(rep.CombinedCfg, "poller_tag") {
		t.Fatalf("expected legacy poller_tag preserved in CombinedCfg, got:\n%s", rep.CombinedCfg)
	}

	// Verify legacy modules were mapped in report (livestatus, webui2, pickle-retention-file, nsca).
	mappedModules := 0
	for _, c := range rep.Conversions {
		if c.Category == "module" && c.Severity == "mapped" {
			mappedModules++
		}
	}
	if mappedModules < 4 {
		t.Fatalf("expected at least 4 mapped legacy modules, got %d", mappedModules)
	}

	// Write migrated directory to disk and verify config.LoadDirectory compiles cleanly with exact intervals!
	outDir := t.TempDir()
	val, err := WriteMigratedDirectory(outDir, rep)
	if err != nil || !val.Valid {
		t.Fatalf("WriteMigratedDirectory validation failed: err=%v errors=%+v", err, val.Errors)
	}
	reloaded, _, err := config.LoadDirectory(outDir)
	if err != nil {
		t.Fatalf("reload migrated directory failed: %v", err)
	}
	if reloaded.Hosts["app-01"].CheckInterval != 5*time.Minute {
		t.Fatalf("expected reloaded migrated CheckInterval=5m, got %s", reloaded.Hosts["app-01"].CheckInterval)
	}
	if reloaded.Services[domain.ServiceKey{HostName: "app-01", Description: "App Cluster SLA"}].BPRule == "" {
		t.Fatal("expected migrated bp_rule preserved after disk round-trip")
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

func TestMigrate_CanonicalAndTemplateFileBucketsMatchObjectSpecs(t *testing.T) {
	snippets := map[string]string{
		"timeperiod": `define timeperiod {
	timeperiod_name extra_tp
	monday 09:00-17:00
}`,
		"command": `define command {
	command_name extra_cmd
	command_line builtin://check_dummy 0 OK
}`,
		"contact": `define contact {
	contact_name extra_contact
	email extra@example.com
}`,
		"contactgroup": `define contactgroup {
	contactgroup_name extra_cg
}`,
		"notificationway": `define notificationway {
	notificationway_name extra_nw
	host_notification_period 24x7
}`,
		"realm": `define realm {
	realm_name extra_realm
}`,
		"host": `define host {
	host_name extra_host
	address 10.0.0.99
	check_command base_cmd
	check_period 24x7
}`,
		"hostgroup": `define hostgroup {
	hostgroup_name extra_hg
}`,
		"service": `define service {
	host_name base-host-1
	service_description extra_svc
	check_command base_cmd
	check_period 24x7
}`,
		"servicegroup": `define servicegroup {
	servicegroup_name extra_sg
}`,
		"hostdependency": `define hostdependency {
	host_name base-host-1
	dependent_host_name base-host-2
	execution_failure_criteria d
}`,
		"servicedependency": `define servicedependency {
	host_name base-host-1
	service_description BaseSvc1
	dependent_host_name base-host-2
	dependent_service_description BaseSvc2
	execution_failure_criteria c
}`,
		"hostescalation": `define hostescalation {
	host_name base-host-1
	first_notification 1
	last_notification 2
	escalation_period 24x7
}`,
		"serviceescalation": `define serviceescalation {
	host_name base-host-1
	service_description BaseSvc1
	first_notification 1
	last_notification 2
	escalation_period 24x7
}`,
		"escalation": `define escalation {
	escalation_name late
	first_notification_time 60
	last_notification_time 0
	contacts base-contact
}`,
		"hostextinfo": `define hostextinfo {
	host_name base-host-1
	notes ext-host-note
}`,
		"serviceextinfo": `define serviceextinfo {
	host_name base-host-1
	service_description BaseSvc1
	notes ext-svc-note
}`,
		"checkmodulation": `define checkmodulation {
	checkmodulation_name extra_cm
	check_command base_cmd
	check_period 24x7
}`,
		"resultmodulation": `define resultmodulation {
	resultmodulation_name extra_rm
	exit_codes_match 2
	exit_code_modulation 1
	modulation_period 24x7
}`,
		"businessimpactmodulation": `define businessimpactmodulation {
	business_impact_modulation_name extra_bi
	business_impact 4
	modulation_period 24x7
}`,
		"macromodulation": `define macromodulation {
	macromodulation_name extra_mm
	modulation_period 24x7
	_EXTRA 1
}`,
		"fushinban_trigger": `define fushinban_trigger {
	trigger_name extra_trigger
	condition state == CRITICAL
	action set_exit_code
	value 1
}`,
		"discoveryrule": `define discoveryrule {
	discoveryrule_name extra_rule
	fushinban_matches_ports 80
}`,
		"fushinban_snmptrap": `define fushinban_snmptrap {
	snmptrap_name extra_trap
	trap_oid 1.3.6.1.6.3.1.1.5.3
	state critical
}`,
		"arbiter": `define arbiter {
	arbiter_name arb-1
	port 7770
}`,
		"scheduler": `define scheduler {
	scheduler_name sched-1
	port 7768
}`,
		"poller": `define poller {
	poller_name poller-1
	port 7771
}`,
		"reactionner": `define reactionner {
	reactionner_name react-1
	port 7769
}`,
		"broker": `define broker {
	broker_name broker-1
	port 7772
}`,
		"receiver": `define receiver {
	receiver_name recv-1
	port 7773
}`,
		"fushinban_source": `define fushinban_source {
	source_name cmdb-1
	source_type csv
	address https://cmdb.internal/hosts.csv
	interval 15m
}`,
	}

	specs := config.AllObjectSpecs()
	sort.Slice(specs, func(i, j int) bool { return specs[i].Type < specs[j].Type })

	mOpts := DefaultMigrateOptions()
	mOpts.IncludeSatellites = true

	for _, spec := range specs {
		if spec.LegacyOnly {
			continue
		}
		snippet, ok := snippets[spec.Type]
		if !ok {
			t.Errorf("missing migration test snippet for ObjectSpec %q", spec.Type)
			continue
		}
		t.Run(spec.Type, func(t *testing.T) {
			rep, err := MigrateLegacyText(spec.Type+".cfg", snippet+"\n", mOpts)
			if err != nil {
				t.Fatalf("MigrateLegacyText(%s): %v", spec.Type, err)
			}
			foundCanonical := false
			for _, f := range rep.Files {
				if f.Path == spec.CanonicalFile && strings.Contains(f.Content, "define "+spec.Type+" {") {
					foundCanonical = true
					break
				}
			}
			if !foundCanonical {
				t.Errorf("MigrateLegacyText(%s) did not place block in CanonicalFile %q (files=%v)", spec.Type, spec.CanonicalFile, migratedFilePaths(rep.Files))
			}

			if spec.TemplateFile != "" {
				tplSnippet := strings.Replace(snippet, "{", "{\n\tname tpl_"+spec.Type+"\n\tregister 0", 1)
				tplRep, err := MigrateLegacyText(spec.Type+"_tpl.cfg", tplSnippet+"\n", mOpts)
				if err != nil {
					t.Fatalf("MigrateLegacyText(%s template): %v", spec.Type, err)
				}
				foundTpl := false
				for _, f := range tplRep.Files {
					if f.Path == spec.TemplateFile && strings.Contains(f.Content, "define "+spec.Type+" {") {
						foundTpl = true
						break
					}
				}
				if !foundTpl {
					t.Errorf("MigrateLegacyText(%s template) did not place block in TemplateFile %q (files=%v)", spec.Type, spec.TemplateFile, migratedFilePaths(tplRep.Files))
				}
			}
		})
	}
}

func migratedFilePaths(files []MigratedFile) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

func TestMigrate_SkipDefaultTimePeriodAndArgBundleWarningAndPathConfinement(t *testing.T) {
	legacy := `
define command {
    command_name check_http_bundle
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ $ARG1$
}
define command {
    command_name check_http_clean
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -u $ARG1$ -S
}
define host {
    host_name h1
    address 10.0.0.1
    check_command check_http_bundle!-u /health
    check_period 24x7
}
`
	opts := DefaultMigrateOptions()
	opts.SkipDefaultTimePeriod = true
	rep, err := MigrateLegacyText("bundle.cfg", legacy, opts)
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected SkipDefaultTimePeriod validation to succeed via stub 24x7, got errors=%+v", rep.Validation.Errors)
	}
	for _, f := range rep.Files {
		if f.Path == "timeperiods.cfg" {
			t.Fatalf("SkipDefaultTimePeriod must not emit timeperiods.cfg, got files=%v", migratedFilePaths(rep.Files))
		}
	}

	bundleWarn := 0
	for _, w := range rep.Warnings {
		if w.Category == "macro" && strings.Contains(w.Object, "check_http_bundle") {
			bundleWarn++
		}
		if w.Category == "macro" && strings.Contains(w.Object, "check_http_clean") {
			t.Fatalf("unexpected standalone $ARGn$ warning on clean command: %+v", w)
		}
	}
	if bundleWarn != 1 {
		t.Fatalf("expected 1 standalone $ARGn$ warning for check_http_bundle, got %d (warnings=%+v)", bundleWarn, rep.Warnings)
	}

	outDir := t.TempDir()
	badRep := &MigrationReport{Files: []MigratedFile{{Path: "../escape.cfg", Content: "x"}}}
	if _, err := WriteMigratedDirectory(outDir, badRep); err == nil {
		t.Fatal("expected WriteMigratedDirectory to reject ../escape.cfg")
	}
	absPath := filepath.Join(t.TempDir(), "abs.cfg")
	badAbs := &MigrationReport{Files: []MigratedFile{{Path: absPath, Content: "x"}}}
	if _, err := WriteMigratedDirectory(outDir, badAbs); err == nil {
		t.Fatal("expected WriteMigratedDirectory to reject absolute path")
	}
}

func TestWriteMigratedDirectory_StagesAndValidatesAtomically(t *testing.T) {
	// 1. Invalid migration report fails validation in staging and leaves outDir completely untouched.
	outDir := filepath.Join(t.TempDir(), "not-created-yet")
	invalidRep := &MigrationReport{
		Files: []MigratedFile{
			{Path: "shinken.cfg", Content: "cfg_file=hosts.cfg\n"},
			{Path: "hosts.cfg", Content: `
define host {
	host_name broken-host
	address 10.0.0.1
	check_command nonexistent_cmd
}
`},
		},
	}
	val, err := WriteMigratedDirectory(outDir, invalidRep)
	if err == nil || val.Valid {
		t.Fatalf("expected invalid migration bundle to fail validation, got err=%v val=%+v", err, val)
	}
	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Fatalf("outDir must not be created or populated on validation failure: statErr=%v", statErr)
	}

	validRep := &MigrationReport{
		Files: []MigratedFile{
			{Path: "shinken.cfg", Content: "cfg_file=commands.cfg\ncfg_file=hosts.cfg\n"},
			{Path: "commands.cfg", Content: "define command {\n    command_name ok\n    command_line builtin://check_dummy 0 OK\n}\n"},
			{Path: "hosts.cfg", Content: "define host {\n    host_name h1\n    address 10.0.0.1\n    check_command ok\n}\n"},
		},
	}

	// 2. Pre-flight check rejects a conflicting directory target before writing ANY sibling files.
	t.Run("dir_collision_preflight", func(t *testing.T) {
		dirOut := t.TempDir()
		if err := os.Mkdir(filepath.Join(dirOut, "hosts.cfg"), 0o750); err != nil {
			t.Fatal(err)
		}
		if _, err := WriteMigratedDirectory(dirOut, validRep); err == nil {
			t.Fatal("expected valid report to reject directory destination hosts.cfg")
		}
		if _, statErr := os.Stat(filepath.Join(dirOut, "shinken.cfg")); !os.IsNotExist(statErr) {
			t.Fatalf("expected no sibling files written when pre-flight check fails: statErr=%v", statErr)
		}
	})

	// 3. Valid migration report rejects a symlink target in outDir before writing ANY sibling files.
	t.Run("symlink_preflight", func(t *testing.T) {
		symOut := t.TempDir()
		outside := filepath.Join(t.TempDir(), "victim.cfg")
		if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(symOut, "hosts.cfg")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := WriteMigratedDirectory(symOut, validRep); err == nil {
			t.Fatal("expected valid report to reject symlink destination hosts.cfg")
		}
		gotVictim, _ := os.ReadFile(outside)
		if string(gotVictim) != "untouched" {
			t.Fatalf("symlink victim was modified: %q", string(gotVictim))
		}
		if _, statErr := os.Stat(filepath.Join(symOut, "shinken.cfg")); !os.IsNotExist(statErr) {
			t.Fatalf("expected no sibling files written when pre-flight symlink check fails: statErr=%v", statErr)
		}
	})
}

func TestPluginRewrite_StandaloneArgBundleOnPreservedExternalPlugins(t *testing.T) {
	// 1. Custom external plugin with standalone $ARG1$ emits warning mentioning macro.ResolveArgs.
	after, conv, warn := convertLegacyCommandLine("command:custom_bundle", `/opt/plugins/check_custom -H $HOSTADDRESS$ $ARG1$`)
	if conv != nil || warn == nil || after != `/opt/plugins/check_custom -H $HOSTADDRESS$ $ARG1$` {
		t.Fatalf("expected custom plugin preserved+warned: after=%q conv=%+v warn=%+v", after, conv, warn)
	}
	if !strings.Contains(warn.Message, "$ARG1$") || !strings.Contains(warn.Message, "macro.ResolveArgs") {
		t.Fatalf("expected standalone $ARG1$ / macro.ResolveArgs warning, got %q", warn.Message)
	}

	// 2. Custom external plugin with $ARG1$ bound to a flag (-p $ARG1$) does NOT emit false-positive bundle warning.
	_, _, warnClean := convertLegacyCommandLine("command:custom_clean", `/opt/plugins/check_custom -H $HOSTADDRESS$ -p $ARG1$`)
	if warnClean == nil || strings.Contains(warnClean.Message, "flag bundle") {
		t.Fatalf("unexpected standalone flag bundle warning for -p $ARG1$: %+v", warnClean)
	}

	// 3. Known plugin with now-supported flag (-a) converts and still warns about standalone $ARG2$ bundle;
	// unsupported flag (--bogus-flag on check_snmp) preserves original command and warns about macro.ResolveArgs.
	_, convHTTP, warnHTTP := convertLegacyCommandLine("command:http_auth", `/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -a user:pass $ARG2$`)
	if convHTTP == nil || warnHTTP == nil || !strings.Contains(warnHTTP.Message, "$ARG2$") {
		t.Fatalf("expected check_http -a converted with standalone $ARG2$ warning, got conv=%+v warn=%+v", convHTTP, warnHTTP)
	}
	_, convSNMP, warnSNMP := convertLegacyCommandLine("command:snmp_unsup", `/usr/lib/nagios/plugins/check_snmp -H $HOSTADDRESS$ --bogus-flag x $ARG2$`)
	if convSNMP != nil || warnSNMP == nil || !strings.Contains(warnSNMP.Message, "$ARG2$") || !strings.Contains(warnSNMP.Message, "macro.ResolveArgs") {
		t.Fatalf("expected standalone $ARG2$ warning on preserved check_snmp, got conv=%+v warn=%+v", convSNMP, warnSNMP)
	}

	// 4. ConvertPlugins=false still warns about standalone $ARGn$ on external plugins.
	legacy := `
define command {
    command_name check_ext_raw
    command_line /opt/plugins/check_custom --host=$HOSTADDRESS$ $ARG1$
}
define host {
    host_name h1
    address 10.0.0.1
    check_command check_ext_raw!-w 80 -c 90
}
`
	opts := DefaultMigrateOptions()
	opts.ConvertPlugins = false
	rep, err := MigrateLegacyText("ext.cfg", legacy, opts)
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	found := false
	for _, w := range rep.Warnings {
		if strings.Contains(w.Object, "check_ext_raw") && strings.Contains(w.Message, "$ARG1$") && strings.Contains(w.Message, "macro.ResolveArgs") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected standalone $ARG1$ warning with ConvertPlugins=false, got warnings=%+v", rep.Warnings)
	}
}

func TestHandleLegacyModule_Databases(t *testing.T) {
	for module, want := range map[string]string{
		"mongodb_retention":     "mongodb://",
		"ndodb_mysql":           "mysql://",
		"ndodb_oracle":          "oracle://",
		"merlindb":              "mariadb://",
		"logstore_sqlite":       "sqlite:",
		"pickle_retention_file": "PostgreSQL",
		"redis_retention":       "PostgreSQL",
		"couchdb":               "PostgreSQL",
	} {
		var report MigrationReport
		handleLegacyModule(&config.RawBlock{Type: "module", Directives: map[string]config.Directive{"module_name": {Value: "m"}, "module_type": {Value: module}}}, &report)
		if len(report.Conversions) != 1 || !strings.Contains(report.Conversions[0].After, want) {
			t.Errorf("%s: %+v, want %q", module, report.Conversions, want)
		}
	}
}
