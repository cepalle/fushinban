// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func TestReconcileAssets_DeterministicAndPure(t *testing.T) {
	started := time.Date(2027, 4, 1, 10, 0, 0, 0, time.UTC)
	completed := started.Add(2 * time.Second)
	src := domain.CollectorSource{
		Name:       "cmdb-prod",
		SourceType: "http_json",
		OutputFile: "sources/cmdb-prod.cfg",
		Realm:      "eu-west",
		Rules:      []string{"linux-web"},
	}
	rules := []domain.DiscoveryRule{
		{
			Name:          "linux-web",
			OS:            "linux",
			MatchesPorts:  []int{443},
			HostTemplate:  "pack-linux-host",
			AddHostGroups: []string{"web"},
			AddServices:   []string{"HTTPS"},
		},
		{
			Name:         "ignored-rule",
			OS:           "linux",
			HostTemplate: "should-not-apply",
		},
	}
	currentFiles := map[string]string{
		"sources/cmdb-prod.cfg": `define host {
    host_name               keep-host
    address                 10.0.0.1
    _FUSHINBAN_SOURCE       cmdb-prod
    _FUSHINBAN_EXTERNAL_ID  ext-1
}

define host {
    host_name               gone-host
    address                 10.0.0.2
    _FUSHINBAN_SOURCE       cmdb-prod
}
`,
		"manual.cfg": `define host {
    host_name               manual-host
    address                 10.0.0.99
}
`,
	}
	origFiles := maps.Clone(currentFiles)
	in := ReconcileInput{
		Source: src,
		Assets: []CollectedAsset{
			{ExternalID: "ext-1", HostName: "renamed-ignored", Address: "10.0.0.10", OS: "Ubuntu Linux"},
			{HostName: "new-web-01", Address: "10.0.0.20", OS: "Ubuntu Linux", OpenPorts: []int{443}, Labels: map[string]string{"env": "prod"}},
			{HostName: "manual-host", Address: "10.0.0.100"},
			{Kind: "contact", HostName: "oncall", Alias: "On-Call", Email: "oncall@example.com", Groups: []string{"sre"}},
		},
		CurrentFiles: currentFiles,
		AllRules:     rules,
		Author:       "collector:cmdb-prod",
		RunID:        "crun-fixed",
		DraftID:      draftIDPrefix(src.Name) + "fixed",
		StartedAt:    started,
		CompletedAt:  completed,
	}

	out1, err := ReconcileAssets(in)
	if err != nil {
		t.Fatalf("ReconcileAssets(1): %v", err)
	}
	out2, err := ReconcileAssets(in)
	if err != nil {
		t.Fatalf("ReconcileAssets(2): %v", err)
	}
	if !maps.Equal(currentFiles, origFiles) {
		t.Fatal("ReconcileAssets mutated input CurrentFiles")
	}
	if !reflect.DeepEqual(out1, out2) {
		t.Fatalf("ReconcileAssets not deterministic:\n1=%+v\n2=%+v", out1, out2)
	}
	if out1.Run.ID != "crun-fixed" || !out1.Run.StartedAt.Equal(started) || !out1.Run.CompletedAt.Equal(completed) {
		t.Fatalf("run metadata unexpected: %+v", out1.Run)
	}
	if !slices.Equal(out1.AddedAssets, []string{"contact:oncall", "new-web-01"}) {
		t.Fatalf("AddedAssets = %v", out1.AddedAssets)
	}
	if !slices.Equal(out1.ChangedAssets, []string{"keep-host"}) {
		t.Fatalf("ChangedAssets = %v", out1.ChangedAssets)
	}
	if !slices.Equal(out1.MissingAssets, []string{"gone-host"}) {
		t.Fatalf("MissingAssets = %v", out1.MissingAssets)
	}
	if !strings.Contains(out1.ProposedCfg, "gone-host") {
		t.Fatalf("missing host must not be auto-deleted:\n%s", out1.ProposedCfg)
	}
	if strings.Contains(out1.ProposedCfg, "should-not-apply") {
		t.Fatalf("filtered-out rule should not apply:\n%s", out1.ProposedCfg)
	}
	if out1.Draft == nil || out1.Draft.ID != in.DraftID {
		t.Fatalf("Draft = %+v", out1.Draft)
	}
}

func TestPlanDraftSave(t *testing.T) {
	src := "vcenter-prod"
	pfx := draftIDPrefix(src)
	otherPfx := draftIDPrefix("other-source")
	baseTime := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)

	changesA := []store.ConfigDraftChange{
		{Path: "sources/vc.cfg", Action: "upsert", Content: "a", ExpectedSHA256: "sha1"},
	}
	changesB := []store.ConfigDraftChange{
		{Path: "sources/vc.cfg", Action: "upsert", Content: "b", ExpectedSHA256: "sha1"},
	}

	tests := []struct {
		name           string
		proposed       store.ConfigDraft
		openDrafts     []store.ConfigDraft
		wantReuseID    string
		wantSaveNew    bool
		wantDiscardIDs []string
	}{
		{
			name:        "no_open_drafts_saves_new",
			proposed:    store.ConfigDraft{ID: pfx + "new", Changes: changesA},
			wantSaveNew: true,
		},
		{
			name:     "identical_open_draft_reused",
			proposed: store.ConfigDraft{ID: pfx + "new", Changes: changesA},
			openDrafts: []store.ConfigDraft{
				{ID: pfx + "existing", Status: "draft", Changes: changesA, CreatedAt: baseTime, UpdatedAt: baseTime},
			},
			wantReuseID: pfx + "existing",
			wantSaveNew: false,
		},
		{
			name:     "identical_pending_review_reused_without_discarding_earlier_draft",
			proposed: store.ConfigDraft{ID: pfx + "new", Changes: changesA},
			openDrafts: []store.ConfigDraft{
				{ID: pfx + "untouched", Status: "draft", Changes: changesB, CreatedAt: baseTime, UpdatedAt: baseTime},
				{ID: pfx + "submitted", Status: "pending_review", Changes: changesA, CreatedAt: baseTime, UpdatedAt: baseTime.Add(5 * time.Second)},
			},
			wantReuseID: pfx + "submitted",
			wantSaveNew: false,
		},
		{
			name:     "changed_proposal_discards_only_untouched_same_source_drafts",
			proposed: store.ConfigDraft{ID: pfx + "new", Changes: changesB},
			openDrafts: []store.ConfigDraft{
				{ID: pfx + "untouched-1", Status: "draft", Changes: changesA, CreatedAt: baseTime, UpdatedAt: baseTime.Add(500 * time.Millisecond)},
				{ID: pfx + "user-edited", Status: "draft", Changes: changesA, CreatedAt: baseTime, UpdatedAt: baseTime.Add(2 * time.Second)},
				{ID: pfx + "pending", Status: "pending_review", Changes: changesA, CreatedAt: baseTime, UpdatedAt: baseTime},
				{ID: otherPfx + "other", Status: "draft", Changes: changesA, CreatedAt: baseTime, UpdatedAt: baseTime},
				{ID: pfx + "applied", Status: "applied", Changes: changesB, CreatedAt: baseTime, UpdatedAt: baseTime},
			},
			wantSaveNew:    true,
			wantDiscardIDs: []string{pfx + "untouched-1"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dec := PlanDraftSave(src, tc.proposed, tc.openDrafts)
			if tc.wantReuseID != "" {
				if dec.ReuseExisting == nil || dec.ReuseExisting.ID != tc.wantReuseID {
					t.Fatalf("ReuseExisting = %+v, want ID %q", dec.ReuseExisting, tc.wantReuseID)
				}
			} else if dec.ReuseExisting != nil {
				t.Fatalf("unexpected ReuseExisting = %+v", dec.ReuseExisting)
			}
			if dec.SaveNew != tc.wantSaveNew {
				t.Fatalf("SaveNew = %v, want %v", dec.SaveNew, tc.wantSaveNew)
			}
			var gotDiscards []string
			for _, d := range dec.ToDiscard {
				gotDiscards = append(gotDiscards, d.ID)
			}
			if !slices.Equal(gotDiscards, tc.wantDiscardIDs) {
				t.Fatalf("ToDiscard = %v, want %v", gotDiscards, tc.wantDiscardIDs)
			}
		})
	}
}

func TestParseCredentialsText(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want Credentials
	}{
		{name: "empty", raw: "  ", want: Credentials{}},
		{name: "json", raw: `{"username":"u","password":"p","token":"t"}`, want: Credentials{Username: "u", Password: "p", Token: "t", Raw: `{"username":"u","password":"p","token":"t"}`}},
		{name: "user_pass", raw: "alice:secret:with:colons", want: Credentials{Username: "alice", Password: "secret:with:colons", Raw: "alice:secret:with:colons"}},
		{name: "bearer_token", raw: "tok-abc-123", want: Credentials{Token: "tok-abc-123", Raw: "tok-abc-123"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseCredentialsText(tc.raw); got != tc.want {
				t.Fatalf("parseCredentialsText(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}
