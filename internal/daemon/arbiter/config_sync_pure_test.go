// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/cepalle/fushinban/internal/rpc"
)

func TestContentHash_NormalizesLineEndings(t *testing.T) {
	lf := "define host {\n  host_name a\n}\n"
	crlf := "define host {\r\n  host_name a\r\n}\r\n"
	other := "define host {\n  host_name b\n}\n"

	if contentHash(lf) != contentHash(crlf) {
		t.Fatalf("expected LF and CRLF to produce identical contentHash: %q vs %q", contentHash(lf), contentHash(crlf))
	}
	if contentHash(lf) == contentHash(other) {
		t.Fatalf("expected different content to produce different contentHash")
	}
}

func TestIsChangedOnDiskOnly(t *testing.T) {
	agreed := map[string]string{
		"shinken.cfg": contentHash("main-v1\n"),
		"hosts/a.cfg": contentHash("host-a-v1\n"),
		"hosts/b.cfg": contentHash("host-b-v1\n"),
	}

	tests := []struct {
		name        string
		file        string
		inDB        string
		isLocal     bool
		isCanonical bool
		agreed      map[string]string
		want        bool
	}{
		{
			name:        "nil agreed (never synchronized) always returns false",
			file:        "hosts/a.cfg",
			inDB:        "host-a-v1\n",
			isLocal:     true,
			isCanonical: true,
			agreed:      nil,
			want:        false,
		},
		{
			name:        "nil agreed with local-only file returns false",
			file:        "hosts/extra.cfg",
			isLocal:     true,
			isCanonical: false,
			agreed:      nil,
			want:        false,
		},
		{
			name:        "shinken.cfg deleted on disk is protected and returns false",
			file:        "shinken.cfg",
			inDB:        "main-v1\n",
			isLocal:     false,
			isCanonical: true,
			agreed:      agreed,
			want:        false,
		},
		{
			name:        "SHINKEN.CFG deleted on disk (case-insensitive) returns false",
			file:        "SHINKEN.CFG",
			inDB:        "main-v1\n",
			isLocal:     false,
			isCanonical: true,
			agreed:      map[string]string{"SHINKEN.CFG": contentHash("main-v1\n")},
			want:        false,
		},
		{
			name:        "shinken.cfg modified on disk while DB matches agreed returns true",
			file:        "shinken.cfg",
			inDB:        "main-v1\n",
			isLocal:     true,
			isCanonical: true,
			agreed:      agreed,
			want:        true,
		},
		{
			name:        "ordinary file deleted on disk while DB matches agreed returns true",
			file:        "hosts/b.cfg",
			inDB:        "host-b-v1\n",
			isLocal:     false,
			isCanonical: true,
			agreed:      agreed,
			want:        true,
		},
		{
			name:        "ordinary file modified on disk while DB matches agreed (with CRLF) returns true",
			file:        "hosts/a.cfg",
			inDB:        "host-a-v1\r\n",
			isLocal:     true,
			isCanonical: true,
			agreed:      agreed,
			want:        true,
		},
		{
			name:        "file modified in DB too returns false (conflict)",
			file:        "hosts/a.cfg",
			inDB:        "host-a-v2\n",
			isLocal:     true,
			isCanonical: true,
			agreed:      agreed,
			want:        false,
		},
		{
			name:        "new file added on disk while absent in DB and agreed returns true",
			file:        "hosts/new.cfg",
			isLocal:     true,
			isCanonical: false,
			agreed:      agreed,
			want:        true,
		},
		{
			name:        "file deleted in DB while previously agreed returns false",
			file:        "hosts/b.cfg",
			isLocal:     true,
			isCanonical: false,
			agreed:      agreed,
			want:        false,
		},
		{
			name:        "new file added only in DB returns false",
			file:        "hosts/from-db.cfg",
			inDB:        "db-new\n",
			isLocal:     false,
			isCanonical: true,
			agreed:      agreed,
			want:        false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isChangedOnDiskOnly(tc.file, tc.inDB, tc.isLocal, tc.isCanonical, tc.agreed); got != tc.want {
				t.Fatalf("isChangedOnDiskOnly(%q) = %v, want %v", tc.file, got, tc.want)
			}
		})
	}
}

func TestClassifyConfigSyncPull(t *testing.T) {
	tests := []struct {
		name      string
		local     map[string]string
		canonical map[string]string
		agreed    map[string]string
		want      configSyncPlan
	}{
		{
			name: "matching files including CRLF vs LF produce empty plan",
			local: map[string]string{
				"shinken.cfg": "main\r\n",
				"hosts/a.cfg": "host-a\r\n",
			},
			canonical: map[string]string{
				"shinken.cfg": "main\n",
				"hosts/a.cfg": "host-a\n",
			},
			agreed: map[string]string{
				"shinken.cfg": contentHash("main\n"),
				"hosts/a.cfg": contentHash("host-a\n"),
			},
			want: configSyncPlan{},
		},
		{
			name: "stale local files updated, added, and removed from DB",
			local: map[string]string{
				"hosts/modified-in-db.cfg": "v1\n",
				"hosts/deleted-in-db.cfg":  "v1\n",
			},
			canonical: map[string]string{
				"hosts/modified-in-db.cfg": "v2\n",
				"hosts/added-in-db.cfg":    "new\n",
			},
			agreed: map[string]string{
				"hosts/modified-in-db.cfg": contentHash("v1\n"),
				"hosts/deleted-in-db.cfg":  contentHash("v1\n"),
			},
			want: configSyncPlan{
				stale: []string{"hosts/added-in-db.cfg", "hosts/deleted-in-db.cfg", "hosts/modified-in-db.cfg"},
			},
		},
		{
			name: "disk-only edits, additions, and deletions are preserved as edits",
			local: map[string]string{
				"shinken.cfg":   "main\n",
				"hosts/a.cfg":   "disk-edit\n",
				"hosts/new.cfg": "disk-new\n",
			},
			canonical: map[string]string{
				"shinken.cfg": "main\n",
				"hosts/a.cfg": "v1\n",
				"hosts/b.cfg": "v1\n",
			},
			agreed: map[string]string{
				"shinken.cfg": contentHash("main\n"),
				"hosts/a.cfg": contentHash("v1\n"),
				"hosts/b.cfg": contentHash("v1\n"),
			},
			want: configSyncPlan{
				edits: []string{"hosts/a.cfg", "hosts/b.cfg", "hosts/new.cfg"},
			},
		},
		{
			name: "shinken.cfg deletion on disk is classified stale (restored) while normal deletion is edit",
			local: map[string]string{
				"hosts/a.cfg": "v1\n",
			},
			canonical: map[string]string{
				"shinken.cfg": "main\n",
				"hosts/a.cfg": "v1\n",
				"hosts/b.cfg": "v1\n",
			},
			agreed: map[string]string{
				"shinken.cfg": contentHash("main\n"),
				"hosts/a.cfg": contentHash("v1\n"),
				"hosts/b.cfg": contentHash("v1\n"),
			},
			want: configSyncPlan{
				stale: []string{"shinken.cfg"},
				edits: []string{"hosts/b.cfg"},
			},
		},
		{
			name: "conflicts when both sides edit, DB deletes edited file, or both add differing content",
			local: map[string]string{
				"hosts/both-edited.cfg":    "disk-v2\n",
				"hosts/db-del-disk-ed.cfg": "disk-v2\n",
				"hosts/both-added.cfg":     "disk-new\n",
			},
			canonical: map[string]string{
				"hosts/both-edited.cfg": "db-v2\n",
				"hosts/both-added.cfg":  "db-new\n",
			},
			agreed: map[string]string{
				"hosts/both-edited.cfg":    contentHash("v1\n"),
				"hosts/db-del-disk-ed.cfg": contentHash("v1\n"),
			},
			want: configSyncPlan{
				conflicts: []string{"hosts/both-added.cfg", "hosts/both-edited.cfg", "hosts/db-del-disk-ed.cfg"},
			},
		},
		{
			name: "first sync (agreed == nil) routes DB-only to stale, differing to conflicts, local-only to unknownLocal",
			local: map[string]string{
				"shinken.cfg":     "main\n",
				"hosts/a.cfg":     "image-a\n",
				"hosts/old.cfg":   "old-local\n",
				"hosts/extra.cfg": "extra-local\n",
			},
			canonical: map[string]string{
				"shinken.cfg": "main\n",
				"hosts/a.cfg": "db-a\n",
				"hosts/b.cfg": "db-b\n",
			},
			agreed: nil,
			want: configSyncPlan{
				stale:        []string{"hosts/b.cfg"},
				conflicts:    []string{"hosts/a.cfg"},
				unknownLocal: []string{"hosts/extra.cfg", "hosts/old.cfg"},
			},
		},
		{
			name:      "nil canonical with local files on first sync classifies all as unknownLocal",
			local:     map[string]string{"hosts/a.cfg": "a\n"},
			canonical: nil,
			agreed:    nil,
			want: configSyncPlan{
				unknownLocal: []string{"hosts/a.cfg"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyConfigSyncPull(tc.local, tc.canonical, tc.agreed)
			if !slices.Equal(got.stale, tc.want.stale) ||
				!slices.Equal(got.conflicts, tc.want.conflicts) ||
				!slices.Equal(got.edits, tc.want.edits) ||
				!slices.Equal(got.unknownLocal, tc.want.unknownLocal) {
				t.Fatalf("classifyConfigSyncPull = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestResolveUnknownLocals(t *testing.T) {
	base := configSyncPlan{
		stale:        []string{"hosts/d.cfg"},
		conflicts:    []string{"hosts/a.cfg", "hosts/z.cfg"},
		edits:        []string{"hosts/e.cfg"},
		unknownLocal: []string{"hosts/m.cfg", "hosts/b.cfg"},
	}

	tests := []struct {
		name                string
		plan                configSyncPlan
		canonicalLoadsAlone bool
		wantConflicts       []string
	}{
		{
			name:                "canonical loads alone merges unknownLocal into sorted conflicts",
			plan:                base,
			canonicalLoadsAlone: true,
			wantConflicts:       []string{"hosts/a.cfg", "hosts/b.cfg", "hosts/m.cfg", "hosts/z.cfg"},
		},
		{
			name:                "canonical does NOT load alone keeps unknownLocal out of conflicts",
			plan:                base,
			canonicalLoadsAlone: false,
			wantConflicts:       []string{"hosts/a.cfg", "hosts/z.cfg"},
		},
		{
			name:                "empty unknownLocal leaves conflicts unchanged",
			plan:                configSyncPlan{conflicts: []string{"hosts/a.cfg"}},
			canonicalLoadsAlone: true,
			wantConflicts:       []string{"hosts/a.cfg"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			origConflicts := slices.Clone(tc.plan.conflicts)
			got := resolveUnknownLocals(tc.plan, tc.canonicalLoadsAlone)
			if !slices.Equal(got.conflicts, tc.wantConflicts) {
				t.Fatalf("conflicts = %v, want %v", got.conflicts, tc.wantConflicts)
			}
			if !slices.Equal(got.stale, tc.plan.stale) || !slices.Equal(got.edits, tc.plan.edits) {
				t.Fatalf("stale/edits unexpectedly altered: got %+v", got)
			}
			if len(got.unknownLocal) != 0 {
				t.Fatalf("expected unknownLocal cleared after resolution, got %v", got.unknownLocal)
			}
			if !slices.Equal(tc.plan.conflicts, origConflicts) {
				t.Fatalf("input plan.conflicts mutated: %v vs %v", tc.plan.conflicts, origConflicts)
			}
		})
	}
}

func TestNextAgreedMap(t *testing.T) {
	tests := []struct {
		name        string
		agreed      map[string]string
		canonical   map[string]string
		keptEdits   []string
		want        map[string]string
		wantChanged bool
	}{
		{
			name:        "first sync populates agreed from canonical",
			agreed:      nil,
			canonical:   map[string]string{"shinken.cfg": "main\n", "hosts/a.cfg": "a\n"},
			want:        map[string]string{"shinken.cfg": contentHash("main\n"), "hosts/a.cfg": contentHash("a\n")},
			wantChanged: true,
		},
		{
			name:        "already in sync reports changed=false",
			agreed:      map[string]string{"shinken.cfg": contentHash("main\n"), "hosts/a.cfg": contentHash("a\n")},
			canonical:   map[string]string{"shinken.cfg": "main\r\n", "hosts/a.cfg": "a\n"},
			want:        map[string]string{"shinken.cfg": contentHash("main\n"), "hosts/a.cfg": contentHash("a\n")},
			wantChanged: false,
		},
		{
			name:        "kept edits preserve previous agreed entries and skip canonical overwrite",
			agreed:      map[string]string{"shinken.cfg": contentHash("main\n"), "hosts/a.cfg": contentHash("a-v1\n"), "hosts/del.cfg": contentHash("del\n")},
			canonical:   map[string]string{"shinken.cfg": "main\n", "hosts/a.cfg": "a-v1\n", "hosts/del.cfg": "del\n"},
			keptEdits:   []string{"hosts/a.cfg", "hosts/del.cfg", "hosts/new.cfg"},
			want:        map[string]string{"shinken.cfg": contentHash("main\n"), "hosts/a.cfg": contentHash("a-v1\n"), "hosts/del.cfg": contentHash("del\n")},
			wantChanged: false,
		},
		{
			name:        "rolled-back edits (keptEdits=nil) adopt updated canonical hashes and forget removed DB files",
			agreed:      map[string]string{"hosts/a.cfg": contentHash("a-v1\n"), "hosts/removed.cfg": contentHash("rm\n")},
			canonical:   map[string]string{"hosts/a.cfg": "a-v2\n", "hosts/added.cfg": "add\n"},
			keptEdits:   nil,
			want:        map[string]string{"hosts/a.cfg": contentHash("a-v2\n"), "hosts/added.cfg": contentHash("add\n")},
			wantChanged: true,
		},
		{
			name:        "rolled-back invalid disk-only edit with unchanged DB reports changed=false",
			agreed:      map[string]string{"hosts/a.cfg": contentHash("a-v1\n")},
			canonical:   map[string]string{"hosts/a.cfg": "a-v1\n"},
			keptEdits:   nil,
			want:        map[string]string{"hosts/a.cfg": contentHash("a-v1\n")},
			wantChanged: false,
		},
		{
			name:        "canonical deletion kept as edit is not forgotten yet",
			agreed:      map[string]string{"hosts/kept.cfg": contentHash("k\n"), "hosts/dropped.cfg": contentHash("d\n")},
			canonical:   map[string]string{},
			keptEdits:   []string{"hosts/kept.cfg"},
			want:        map[string]string{"hosts/kept.cfg": contentHash("k\n")},
			wantChanged: true,
		},
		{
			name:        "nil agreed with empty canonical stays nil with changed=false",
			agreed:      nil,
			canonical:   nil,
			keptEdits:   nil,
			want:        nil,
			wantChanged: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			origAgreed := maps.Clone(tc.agreed)
			got, changed := nextAgreedMap(tc.agreed, tc.canonical, tc.keptEdits)
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v (got=%v)", changed, tc.wantChanged, got)
			}
			if !maps.Equal(got, tc.want) {
				t.Fatalf("next = %v, want %v", got, tc.want)
			}
			if !maps.Equal(tc.agreed, origAgreed) {
				t.Fatalf("input agreed mutated: got %v, want %v", tc.agreed, origAgreed)
			}
		})
	}
}

func TestSelectOldBackupDirs(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		keep  int
		want  []string
	}{
		{
			name:  "nil slice returns nil",
			names: nil,
			keep:  20,
			want:  nil,
		},
		{
			name:  "count below keep returns nil",
			names: []string{"20261230T100000.000Z", "20261230T110000.000Z"},
			keep:  3,
			want:  nil,
		},
		{
			name:  "count equal to keep returns nil",
			names: []string{"20261230T100000.000Z", "20261230T110000.000Z"},
			keep:  2,
			want:  nil,
		},
		{
			name: "unsorted timestamps return oldest excess without mutating input",
			names: []string{
				"20261230T140000.000Z",
				"20261230T100000.000Z",
				"20261230T130000.000Z",
				"20261230T110000.000Z",
				"20261230T120000.000Z",
			},
			keep: 2,
			want: []string{
				"20261230T100000.000Z",
				"20261230T110000.000Z",
				"20261230T120000.000Z",
			},
		},
		{
			name:  "keep zero selects all sorted",
			names: []string{"b", "a"},
			keep:  0,
			want:  []string{"a", "b"},
		},
		{
			name:  "negative keep behaves like zero",
			names: []string{"b", "a"},
			keep:  -5,
			want:  []string{"a", "b"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := slices.Clone(tc.names)
			got := selectOldBackupDirs(tc.names, tc.keep)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("selectOldBackupDirs = %v, want %v", got, tc.want)
			}
			if !slices.Equal(tc.names, orig) {
				t.Fatalf("input names mutated: %v vs %v", tc.names, orig)
			}
		})
	}
}

func TestValidateBatchFileChanges(t *testing.T) {
	ex := buildCanonicalExclusions("satellites.cfg", []string{"local/secret.cfg", "ignored.cfg"})

	tests := []struct {
		name            string
		changes         []rpc.ConfigFileChange
		caseInsensitive bool
		wantErr         error
	}{
		{
			name:    "empty batch rejected",
			changes: nil,
			wantErr: errInvalidConfigPath,
		},
		{
			name: "valid multi-file batch with delete and update",
			changes: []rpc.ConfigFileChange{
				{Path: "shinken.cfg", Content: "cfg_dir=hosts\n"},
				{Path: "hosts/a.cfg", Content: "define host {}\n"},
				{Path: "hosts/old.cfg", Delete: true},
			},
			wantErr: nil,
		},
		{
			name: "empty path rejected",
			changes: []rpc.ConfigFileChange{
				{Path: "   ", Content: "x"},
			},
			wantErr: errInvalidConfigPath,
		},
		{
			name: "excluded basename rejected",
			changes: []rpc.ConfigFileChange{
				{Path: "hosts/a.cfg", Content: "x"},
				{Path: "sub/satellites.cfg", Content: "x"},
			},
			wantErr: errInvalidConfigPath,
		},
		{
			name: "excluded exact relative path rejected",
			changes: []rpc.ConfigFileChange{
				{Path: "local/secret.cfg", Content: "x"},
			},
			wantErr: errInvalidConfigPath,
		},
		{
			name: "deleting shinken.cfg rejected case-insensitively",
			changes: []rpc.ConfigFileChange{
				{Path: "SHINKEN.CFG", Delete: true},
			},
			wantErr: errInvalidConfigPath,
		},
		{
			name: "exact duplicate path rejected on case-sensitive fs",
			changes: []rpc.ConfigFileChange{
				{Path: "hosts/a.cfg", Content: "v1"},
				{Path: "hosts/a.cfg", Content: "v2"},
			},
			caseInsensitive: false,
			wantErr:         errInvalidConfigPath,
		},
		{
			name: "case-only duplicate allowed on case-sensitive fs",
			changes: []rpc.ConfigFileChange{
				{Path: "hosts/a.cfg", Content: "v1"},
				{Path: "hosts/A.cfg", Content: "v2"},
			},
			caseInsensitive: false,
			wantErr:         nil,
		},
		{
			name: "case-only duplicate rejected on case-insensitive fs",
			changes: []rpc.ConfigFileChange{
				{Path: "hosts/a.cfg", Content: "v1"},
				{Path: "hosts/A.cfg", Delete: true},
			},
			caseInsensitive: true,
			wantErr:         errInvalidConfigPath,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBatchFileChanges(tc.changes, ex, tc.caseInsensitive)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCheckExpectedSHA(t *testing.T) {
	sha := sha256Hex([]byte("hello"))

	tests := []struct {
		name      string
		expected  string
		existed   bool
		actualSHA string
		wantErr   error
	}{
		{
			name:      "empty expected skips check for existing file",
			expected:  "",
			existed:   true,
			actualSHA: sha,
		},
		{
			name:      "whitespace expected skips check for missing file",
			expected:  "   ",
			existed:   false,
			actualSHA: "",
		},
		{
			name:      "wildcard skips check",
			expected:  " * ",
			existed:   true,
			actualSHA: sha,
		},
		{
			name:      "NoFileSHA256 passes when file does not exist",
			expected:  rpc.NoFileSHA256,
			existed:   false,
			actualSHA: "",
		},
		{
			name:      "NoFileSHA256 conflicts when file already exists",
			expected:  rpc.NoFileSHA256,
			existed:   true,
			actualSHA: sha,
			wantErr:   ErrConflict,
		},
		{
			name:      "matching hex digest passes case-insensitively with trimmed spaces",
			expected:  "  " + sha + " ",
			existed:   true,
			actualSHA: sha,
		},
		{
			name:      "uppercase matching hex digest passes",
			expected:  "ABCDEF0123456789",
			existed:   true,
			actualSHA: "abcdef0123456789",
		},
		{
			name:      "mismatched hex digest conflicts",
			expected:  sha256Hex([]byte("other")),
			existed:   true,
			actualSHA: sha,
			wantErr:   ErrConflict,
		},
		{
			name:      "expected digest on missing file conflicts",
			expected:  sha,
			existed:   false,
			actualSHA: "",
			wantErr:   ErrConflict,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkExpectedSHA(tc.expected, tc.existed, tc.actualSHA, "hosts/a.cfg")
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
