// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

const testBaseCfg = `define command {
    command_name    check_icmp
    command_line    $PLUGINSDIR$/check_icmp -H $HOSTADDRESS$
}

define contact {
    contact_name    alice
    alias           Alice
    email           alice@example.com
}

define contact {
    contact_name    bob
    alias           Bob
    email           bob@example.com
}
`

const testAliceHostsCfg = `define host {
    host_name       web-01
    address         10.0.1.10
    check_command   check_icmp
    contacts        alice
}
`

const testBobHostsCfg = `define host {
    host_name       db-01
    address         10.0.2.20
    check_command   check_icmp
    contacts        bob
}
`

func TestValidateDraftOverlay(t *testing.T) {
	base := map[string]string{
		"base.cfg":  testBaseCfg,
		"alice.cfg": testAliceHostsCfg,
		"bob.cfg":   testBobHostsCfg,
	}

	tests := []struct {
		name             string
		changes          []DraftFileChange
		delegatedContact string
		canRead          func(path, content string) bool
		wantValid        bool
		wantErrContains  string
		wantDiffCount    int
	}{
		{
			name: "admin_valid_upsert_and_delete",
			changes: []DraftFileChange{
				{
					Path:   "alice.cfg",
					Action: "upsert",
					Content: `define host {
    host_name       web-01
    address         10.0.1.11
    check_command   check_icmp
    contacts        alice
}
`,
				},
				{Path: "bob.cfg", Action: "delete"},
				{Path: "   ", Action: "upsert", Content: "ignored"},
			},
			wantValid:     true,
			wantDiffCount: 2,
		},
		{
			name: "parse_error_in_draft",
			changes: []DraftFileChange{
				{Path: "alice.cfg", Action: "upsert", Content: "define host {\n    host_name broken\n"},
			},
			wantValid:       false,
			wantErrContains: "unclosed",
			wantDiffCount:   1,
		},
		{
			name: "delegated_valid_own_host_edit",
			changes: []DraftFileChange{
				{
					Path:   "alice.cfg",
					Action: "upsert",
					Content: `define host {
    host_name       web-01
    address         10.0.1.99
    check_command   check_icmp
    contacts        alice
}
`,
				},
			},
			delegatedContact: "alice",
			canRead:          func(p, _ string) bool { return p == "alice.cfg" },
			wantValid:        true,
			wantDiffCount:    1,
		},
		{
			name: "delegated_unreadable_file_rejected_early",
			changes: []DraftFileChange{
				{Path: "bob.cfg", Action: "upsert", Content: testBobHostsCfg},
			},
			delegatedContact: "alice",
			canRead:          func(p, _ string) bool { return p == "alice.cfg" },
			wantValid:        false,
			wantErrContains:  ErrDelegatedFileScope,
			wantDiffCount:    0,
		},
		{
			name: "delegated_removing_own_contact_rejected",
			changes: []DraftFileChange{
				{
					Path:   "alice.cfg",
					Action: "upsert",
					Content: `define host {
    host_name       web-01
    address         10.0.1.10
    check_command   check_icmp
    contacts        bob
}
`,
				},
			},
			delegatedContact: "alice",
			canRead:          func(p, _ string) bool { return p == "alice.cfg" },
			wantValid:        false,
			wantErrContains:  "delegation",
			wantDiffCount:    1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := maps.Clone(base)
			val, diffs := ValidateDraftOverlay(base, tc.changes, tc.delegatedContact, tc.canRead)
			if !maps.Equal(base, orig) {
				t.Fatal("ValidateDraftOverlay mutated baseFiles")
			}
			if val.Valid != tc.wantValid {
				t.Fatalf("Valid = %v, want %v (errors=%+v)", val.Valid, tc.wantValid, val.Errors)
			}
			if len(diffs) != tc.wantDiffCount {
				t.Fatalf("len(diffs) = %d, want %d (%+v)", len(diffs), tc.wantDiffCount, diffs)
			}
			if val.Errors == nil || val.Warnings == nil || val.Counts == nil {
				t.Fatalf("expected non-nil Errors/Warnings/Counts: %+v", val)
			}
			if tc.wantErrContains != "" {
				found := false
				for _, e := range val.Errors {
					if strings.Contains(strings.ToLower(e.Message), strings.ToLower(tc.wantErrContains)) ||
						strings.Contains(strings.ToLower(e.Object), strings.ToLower(tc.wantErrContains)) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected error containing %q, got %+v", tc.wantErrContains, val.Errors)
				}
			}
		})
	}
}

func TestBuildBulkBlockEdits(t *testing.T) {
	files := map[string]string{
		"alice.cfg": testAliceHostsCfg,
		"bob.cfg":   testBobHostsCfg,
	}
	shas := map[string]string{
		"alice.cfg": "sha-alice",
		"bob.cfg":   "sha-bob",
	}
	raw, err := ParseFiles(files)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name          string
		targets       []BlockKey
		setDirs       map[string]string
		removeKeys    []string
		fallbackPath  string
		canRead       func(path, content string) bool
		wantTouched   int
		wantPaths     []string
		wantForbidden bool
		wantErr       bool
	}{
		{
			name: "multi_file_sorted_edits",
			targets: []BlockKey{
				{Name: "db-01"},
				{Name: "web-01"},
			},
			setDirs:     map[string]string{"check_interval": "30s"},
			wantTouched: 2,
			wantPaths:   []string{"alice.cfg", "bob.cfg"},
		},
		{
			name:         "missing_target_without_fallback_returns_zero",
			targets:      []BlockKey{{Name: "ghost-01"}},
			setDirs:      map[string]string{"alias": "Ghost"},
			fallbackPath: "",
			wantTouched:  0,
		},
		{
			name:         "missing_target_uses_fallback_path",
			targets:      []BlockKey{{Name: "new-01"}},
			setDirs:      map[string]string{"host_name": "new-01", "address": "10.0.9.1"},
			fallbackPath: "extra.cfg",
			wantTouched:  1,
			wantPaths:    []string{"extra.cfg"},
		},
		{
			name:          "delegated_unreadable_file_forbidden",
			targets:       []BlockKey{{Name: "db-01"}},
			setDirs:       map[string]string{"check_interval": "30s"},
			canRead:       func(p, _ string) bool { return p == "alice.cfg" },
			wantForbidden: true,
		},
		{
			name:    "invalid_directive_key_errors",
			targets: []BlockKey{{Name: "web-01"}},
			setDirs: map[string]string{"bad key": "val"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			origFiles := maps.Clone(files)
			changes, touched, forbidden, err := BuildBulkBlockEdits(
				files, shas, raw, "host", tc.targets, tc.setDirs, tc.removeKeys, tc.fallbackPath, tc.canRead,
			)
			if !maps.Equal(files, origFiles) {
				t.Fatal("BuildBulkBlockEdits mutated files")
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
			if forbidden != tc.wantForbidden {
				t.Fatalf("forbidden = %v, want %v", forbidden, tc.wantForbidden)
			}
			if touched != tc.wantTouched {
				t.Fatalf("touched = %d, want %d", touched, tc.wantTouched)
			}
			gotPaths := make([]string, len(changes))
			for i, ch := range changes {
				gotPaths[i] = ch.Path
				if ch.ExpectedSHA256 != shas[ch.Path] {
					t.Errorf("change %s sha = %q, want %q", ch.Path, ch.ExpectedSHA256, shas[ch.Path])
				}
			}
			if !slices.Equal(gotPaths, tc.wantPaths) {
				t.Errorf("paths = %v, want %v", gotPaths, tc.wantPaths)
			}
		})
	}
}

func TestScopedTemplates(t *testing.T) {
	files := map[string]string{
		"global_templates.cfg": `
define host {
    name        base-host
    register    0
}
define host {
    name        linux-host
    use         base-host
    register    0
}
define host {
    name        secret-db-host
    use         base-host
    register    0
}
define host {
    name        cycle-a
    use         cycle-b
    register    0
}
define host {
    name        cycle-b
    use         cycle-a
    register    0
}
define service {
    name        generic-service
    register    0
}
define service {
    name        http-service
    use         generic-service,nonexistent-tpl
    register    0
}
`,
		"team_a.cfg": `
define host {
    name        team-a-tpl
    use         cycle-a
    register    0
}
define host {
    host_name   web-01
    use         linux-host
}
define service {
    host_name           web-01
    service_description HTTPS
    use                 http-service
}
`,
	}
	raw, err := ParseFiles(files)
	if err != nil {
		t.Fatal(err)
	}

	if got := ScopedTemplates(nil, files, "host", nil, nil, nil); got != nil {
		t.Fatalf("nil raw = %v, want nil", got)
	}

	canRead := func(path, _ string) bool { return path == "team_a.cfg" }
	allowsHost := func(h string) bool { return h == "web-01" }
	allowsService := func(h, s string) bool { return h == "web-01" && s == "HTTPS" }

	gotHost := ScopedTemplates(raw, files, "host", canRead, allowsHost, allowsService)
	wantHost := []string{"base-host", "cycle-a", "cycle-b", "linux-host", "team-a-tpl"}
	if !slices.Equal(gotHost, wantHost) {
		t.Fatalf("host ScopedTemplates = %v, want %v", gotHost, wantHost)
	}

	gotSvc := ScopedTemplates(raw, files, "service", canRead, allowsHost, allowsService)
	wantSvc := []string{"generic-service", "http-service"}
	if !slices.Equal(gotSvc, wantSvc) {
		t.Fatalf("service ScopedTemplates = %v, want %v", gotSvc, wantSvc)
	}
}

func TestObjectFormSchemasAndNormalizeDraftChanges(t *testing.T) {
	s1 := ObjectFormSchemas()
	for _, kind := range []string{"host", "service", "template", "hostgroup", "contact"} {
		if len(s1[kind]) == 0 {
			t.Fatalf("missing schema for %q", kind)
		}
	}
	// Mutate s1 and verify a second call returns clean unmutated data.
	s1["host"][0].Key = "MUTATED"
	s2 := ObjectFormSchemas()
	if s2["host"][0].Key != "host_name" {
		t.Fatalf("ObjectFormSchemas leaked mutable global state: got %q", s2["host"][0].Key)
	}

	norm := NormalizeDraftChanges([]DraftFileChange{
		{Path: "  ", Action: "upsert"},
		{Path: " a.cfg ", Action: "DELETE"},
		{Path: "b.cfg", Action: "anything"},
	})
	if len(norm) != 2 || norm[0].Path != "a.cfg" || norm[0].Action != "delete" || norm[1].Path != "b.cfg" || norm[1].Action != "upsert" {
		t.Fatalf("NormalizeDraftChanges = %+v", norm)
	}
}
