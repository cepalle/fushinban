// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestObjectSpecs_RegistryInvariants(t *testing.T) {
	specs := AllObjectSpecs()
	if len(specs) == 0 {
		t.Fatal("AllObjectSpecs returned empty registry")
	}

	validCategories := map[ObjectCategory]bool{
		ObjectCategoryCore:       true,
		ObjectCategoryHost:       true,
		ObjectCategoryService:    true,
		ObjectCategoryRelation:   true,
		ObjectCategoryExtInfo:    true,
		ObjectCategorySatellite:  true,
		ObjectCategoryModulation: true,
		ObjectCategoryLegacy:     true,
	}

	seenTypes := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if spec.Type == "" || spec.Type != strings.ToLower(strings.TrimSpace(spec.Type)) {
			t.Errorf("invalid ObjectSpec.Type %q (must be non-empty trimmed lowercase)", spec.Type)
		}
		if seenTypes[spec.Type] {
			t.Errorf("duplicate ObjectSpec.Type %q", spec.Type)
		}
		seenTypes[spec.Type] = true

		if !validCategories[spec.Category] {
			t.Errorf("ObjectSpec %q has invalid category %q", spec.Type, spec.Category)
		}
		if spec.CanonicalFile == "" || !strings.HasSuffix(spec.CanonicalFile, ".cfg") {
			t.Errorf("ObjectSpec %q has invalid CanonicalFile %q", spec.Type, spec.CanonicalFile)
		}
		if spec.TemplateFile != "" && !strings.HasSuffix(spec.TemplateFile, ".cfg") {
			t.Errorf("ObjectSpec %q has invalid TemplateFile %q", spec.Type, spec.TemplateFile)
		}
		if len(spec.PrimaryKeys) == 0 {
			t.Errorf("ObjectSpec %q must declare at least one PrimaryKey directive", spec.Type)
		}
		seenPK := make(map[string]bool, len(spec.PrimaryKeys))
		for _, pk := range spec.PrimaryKeys {
			if pk == "" || pk != strings.ToLower(strings.TrimSpace(pk)) {
				t.Errorf("ObjectSpec %q has invalid primary key %q", spec.Type, pk)
			}
			if seenPK[pk] {
				t.Errorf("ObjectSpec %q has duplicate primary key %q", spec.Type, pk)
			}
			seenPK[pk] = true
		}

		seenAK := make(map[string]bool, len(spec.AdditiveKeys))
		for _, ak := range spec.AdditiveKeys {
			if ak == "" || ak != strings.ToLower(strings.TrimSpace(ak)) {
				t.Errorf("ObjectSpec %q has invalid additive key %q", spec.Type, ak)
			}
			if seenAK[ak] {
				t.Errorf("ObjectSpec %q has duplicate additive key %q", spec.Type, ak)
			}
			seenAK[ak] = true
		}

		if !spec.LegacyOnly && spec.CompiledField == "" {
			t.Errorf("compiled ObjectSpec %q must declare CompiledField", spec.Type)
		}
		if !spec.LegacyOnly && !spec.InConfigHash {
			t.Errorf("compiled ObjectSpec %q must set InConfigHash=true", spec.Type)
		}

		// Lookup round-trip (case-insensitive & padded) and defensive copy check.
		got, ok := LookupObjectSpec("  " + strings.ToUpper(spec.Type) + "  ")
		if !ok {
			t.Errorf("LookupObjectSpec(%q) returned false", spec.Type)
			continue
		}
		if got.Type != spec.Type || got.CanonicalFile != spec.CanonicalFile {
			t.Errorf("LookupObjectSpec(%q) mismatch: got %+v", spec.Type, got)
		}
		got.PrimaryKeys[0] = "MUTATED"
		if len(got.AdditiveKeys) > 0 {
			got.AdditiveKeys[0] = "MUTATED"
		}
		fresh, _ := LookupObjectSpec(spec.Type)
		if fresh.PrimaryKeys[0] == "MUTATED" {
			t.Errorf("LookupObjectSpec(%q) did not clone PrimaryKeys", spec.Type)
		}
		if len(fresh.AdditiveKeys) > 0 && fresh.AdditiveKeys[0] == "MUTATED" {
			t.Errorf("LookupObjectSpec(%q) did not clone AdditiveKeys", spec.Type)
		}

		// CanonicalFileFor check.
		cf, ok := CanonicalFileFor(spec.Type, false)
		if !ok || cf != spec.CanonicalFile {
			t.Errorf("CanonicalFileFor(%q, false) = (%q, %v), want (%q, true)", spec.Type, cf, ok, spec.CanonicalFile)
		}
		wantTpl := spec.CanonicalFile
		if spec.TemplateFile != "" {
			wantTpl = spec.TemplateFile
		}
		tf, ok := CanonicalFileFor(spec.Type, true)
		if !ok || tf != wantTpl {
			t.Errorf("CanonicalFileFor(%q, true) = (%q, %v), want (%q, true)", spec.Type, tf, ok, wantTpl)
		}
	}

	if _, ok := LookupObjectSpec("no_such_shinken_object"); ok {
		t.Error("LookupObjectSpec returned true for unknown object type")
	}
	if _, ok := CanonicalFileFor("no_such_shinken_object", false); ok {
		t.Error("CanonicalFileFor returned true for unknown object type")
	}
}

func TestObjectSpecs_CoversCompiledConfigFieldsAndCounts(t *testing.T) {
	// Non-object metadata fields on CompiledConfig that are not backed by a define block.
	metadataFields := map[string]bool{
		"Source":                 true,
		"Hash":                   true,
		"DefaultRealm":           true,
		"UserMacros":             true,
		"HostTemplates":          true,
		"HostInheritedTemplates": true,
	}

	ccType := reflect.TypeOf(CompiledConfig{})
	ccFields := make(map[string]bool, ccType.NumField())
	for i := range ccType.NumField() {
		f := ccType.Field(i)
		if f.IsExported() {
			ccFields[f.Name] = true
		}
	}

	specFields := make(map[string]bool)
	specCountKeys := make(map[string]bool)
	for _, spec := range AllObjectSpecs() {
		if spec.CompiledField != "" {
			if !ccFields[spec.CompiledField] {
				t.Errorf("ObjectSpec %q references unknown CompiledConfig field %q", spec.Type, spec.CompiledField)
			}
			specFields[spec.CompiledField] = true
		}
		if spec.CountKey != "" {
			specCountKeys[spec.CountKey] = true
		}
	}

	// Every CompiledConfig object collection field must be claimed by at least one ObjectSpec.
	for fieldName := range ccFields {
		if metadataFields[fieldName] {
			continue
		}
		if !specFields[fieldName] {
			t.Errorf("CompiledConfig.%s has no ObjectSpec entry (add an ObjectSpec in object_spec.go)", fieldName)
		}
	}

	// CompiledConfig.Counts() keys must match ObjectSpec.CountKey 1:1.
	counts := (&CompiledConfig{}).Counts()
	for countKey := range counts {
		if !specCountKeys[countKey] {
			t.Errorf("CompiledConfig.Counts() key %q has no ObjectSpec.CountKey", countKey)
		}
	}
	for countKey := range specCountKeys {
		if _, ok := counts[countKey]; !ok {
			t.Errorf("ObjectSpec.CountKey %q is missing from CompiledConfig.Counts()", countKey)
		}
	}
}

func TestObjectSpecs_CoversResolverAndMigratorSwitchCases(t *testing.T) {
	resolverTypes := extractBlockTypeSwitchCases(t, "resolver_objects.go", "buildCoreObjects")
	if len(resolverTypes) == 0 {
		t.Fatal("failed to extract any block type cases from resolver_objects.go:buildCoreObjects")
	}

	// Every type handled by resolver must have a non-legacy ObjectSpec.
	for typ := range resolverTypes {
		spec, ok := LookupObjectSpec(typ)
		if !ok {
			t.Errorf("resolver handles block type %q which has no ObjectSpec in object_spec.go", typ)
			continue
		}
		if spec.LegacyOnly {
			t.Errorf("resolver handles block type %q which is marked LegacyOnly=true in object_spec.go", typ)
		}
	}

	// Every non-legacy ObjectSpec must be handled by the resolver.
	for _, spec := range AllObjectSpecs() {
		if spec.LegacyOnly {
			continue
		}
		if !resolverTypes[spec.Type] {
			t.Errorf("ObjectSpec %q is not handled in resolver_objects.go:buildCoreObjects", spec.Type)
		}
	}

	// Cross-check migrate.go's switch b.Type cases so migration and ObjectSpec never drift.
	migratorTypes := extractBlockTypeSwitchCases(t, "migrate.go", "migrateRaw")
	for typ := range migratorTypes {
		if _, ok := LookupObjectSpec(typ); !ok {
			t.Errorf("migrate.go handles block type %q which has no ObjectSpec in object_spec.go", typ)
		}
	}
	for _, spec := range AllObjectSpecs() {
		if !migratorTypes[spec.Type] {
			t.Errorf("ObjectSpec %q is missing from migrate.go:migrateRaw", spec.Type)
		}
	}
}

func extractBlockTypeSwitchCases(t *testing.T, filename, funcName string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	found := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != funcName || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			sel, ok := sw.Tag.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Type" {
				return true
			}
			for _, stmt := range sw.Body.List {
				cc, ok := stmt.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, expr := range cc.List {
					lit, ok := expr.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					val, err := strconv.Unquote(lit.Value)
					if err == nil {
						found[val] = true
					}
				}
			}
			return true
		})
	}
	return found
}

func TestObjectSpecs_AdditiveKeysConsistentWithInheritance(t *testing.T) {
	union := make(map[string]bool)
	for _, spec := range AllObjectSpecs() {
		for _, k := range spec.AdditiveKeys {
			union[k] = true
			if !IsAdditiveDirective(k) {
				t.Errorf("ObjectSpec %q additive key %q is not recognized by IsAdditiveDirective", spec.Type, k)
			}
		}
	}
	if len(union) != len(additiveKeys) {
		t.Fatalf("additiveKeys map size (%d) differs from ObjectSpec union (%d)", len(additiveKeys), len(union))
	}
	for k := range additiveKeys {
		if !union[k] {
			t.Errorf("additiveKeys contains %q which is not declared in any ObjectSpec", k)
		}
	}

	// Verify additive "+" inheritance behavior through ResolveInheritance across key object types.
	raw, err := ParseText("additive.cfg", `
define timeperiod {
	name            base-tp
	register        0
	monday          09:00-17:00
	exclude         holidays-a
}
define timeperiod {
	use             base-tp
	timeperiod_name work-tp
	exclude         +holidays-b
}
define realm {
	name          base-realm
	register      0
	realm_members sub-a
}
define realm {
	use           base-realm
	realm_name    All
	default       1
	realm_members +sub-b
}
define scheduler {
	name     base-sched
	register 0
	modules  mod-a
}
define scheduler {
	use            base-sched
	scheduler_name sched-1
	modules        +mod-b
}
`)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	resolved, inhIssues := ResolveInheritance(raw.Blocks)
	if len(inhIssues) != 0 {
		t.Fatalf("ResolveInheritance issues: %+v", inhIssues)
	}
	byType := make(map[string]*RawBlock, len(resolved))
	for _, blk := range resolved {
		byType[blk.Type] = blk
	}
	if got := getStr(byType["timeperiod"], "exclude"); got != "holidays-a,holidays-b" {
		t.Errorf("timeperiod additive exclude = %q, want %q", got, "holidays-a,holidays-b")
	}
	if got := getStr(byType["realm"], "realm_members"); got != "sub-a,sub-b" {
		t.Errorf("realm additive realm_members = %q, want %q", got, "sub-a,sub-b")
	}
	if got := getStr(byType["scheduler"], "modules"); got != "mod-a,mod-b" {
		t.Errorf("scheduler additive modules = %q, want %q", got, "mod-a,mod-b")
	}
}

func TestObjectSpecs_DuplicateDetectionAndConfigHashCoverage(t *testing.T) {
	// Minimal valid base configuration shared as context for testing every compiled object type.
	baseCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name base_cmd
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name base-host-1
	address 10.0.0.1
	check_command base_cmd
	check_period 24x7
}
define host {
	host_name base-host-2
	address 10.0.0.2
	check_command base_cmd
	check_period 24x7
}
define service {
	host_name base-host-1
	service_description BaseSvc1
	check_command base_cmd
	check_period 24x7
}
define service {
	host_name base-host-2
	service_description BaseSvc2
	check_command base_cmd
	check_period 24x7
}
`
	baseRaw, err := ParseText("base.cfg", baseCfg)
	if err != nil {
		t.Fatalf("ParseText base: %v", err)
	}
	baseCompiled, baseRes, err := Compile(baseRaw)
	if err != nil || !baseRes.Valid {
		t.Fatalf("Compile base failed: err=%v errors=%+v", err, baseRes.Errors)
	}

	// One minimal valid snippet per compiled ObjectSpec type (verified exhaustively against AllObjectSpecs).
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
	businessimpactmodulation_name extra_bi
	business_impact 4
	modulation_period 24x7
}`,
		"macromodulation": `define macromodulation {
	macromodulation_name extra_mm
	modulation_period 24x7
	_EXTRA 1
}`,
		"trigger": `define trigger {
	trigger_name extra_trigger
	condition state == CRITICAL
	action set_exit_code
	value 1
}`,
		"discoveryrule": `define discoveryrule {
	discoveryrule_name extra_rule
	matches_ports 80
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
	}

	specs := AllObjectSpecs()
	sort.Slice(specs, func(i, j int) bool { return specs[i].Type < specs[j].Type })

	for _, spec := range specs {
		if spec.LegacyOnly {
			continue
		}
		snippet, ok := snippets[spec.Type]
		if !ok {
			t.Errorf("missing test snippet for compiled ObjectSpec %q (add it to TestObjectSpecs_DuplicateDetectionAndConfigHashCoverage)", spec.Type)
			continue
		}

		t.Run(spec.Type, func(t *testing.T) {
			// 1. Adding an object of this type must compile cleanly and change the config hash.
			raw, err := ParseText(spec.Type+".cfg", baseCfg+"\n"+snippet+"\n")
			if err != nil {
				t.Fatalf("ParseText(%s): %v", spec.Type, err)
			}
			compiled, res, err := Compile(raw)
			if err != nil || !res.Valid {
				t.Fatalf("Compile(%s) failed: err=%v errors=%+v", spec.Type, err, res.Errors)
			}
			if spec.InConfigHash && compiled.Hash == baseCompiled.Hash {
				t.Errorf("adding %q did not change config hash (still %q) — check computeConfigHash coverage", spec.Type, compiled.Hash)
			}

			// 2. If DeduplicateByKey is true, defining the same block twice must emit a duplicate error.
			if spec.DeduplicateByKey {
				dupRes := ValidateText(spec.Type+"_dup.cfg", baseCfg+"\n"+snippet+"\n"+snippet+"\n")
				if dupRes.Valid {
					t.Errorf("expected duplicate error for %q when declared twice, but validation passed", spec.Type)
					return
				}
				foundDup := false
				for _, e := range dupRes.Errors {
					if strings.Contains(strings.ToLower(e.Message), "duplicate") {
						foundDup = true
						break
					}
				}
				if !foundDup {
					t.Errorf("expected duplicate error message for %q, got errors=%+v", spec.Type, dupRes.Errors)
				}
			}
			// 3. Canonical output file bucket matches migrate.go layout.
			mOpts := DefaultMigrateOptions()
			mOpts.IncludeSatellites = true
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

			// 4. If TemplateFile is set, register=0 templates route into TemplateFile.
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
