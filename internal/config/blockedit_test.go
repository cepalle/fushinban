// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

func TestSurgicalBlockEditPreservesCommentsAndFormatting(t *testing.T) {
	orig := `# Production web tier
define host {
    use                     linux-base
    host_name               web-01 ; primary web
    address                 10.0.1.10
    contacts                web-lead
}

# Database host stays untouched
define host {
    use                     linux-base
    host_name               db-01
    address                 10.0.2.10
}
`
	updated, replaced, err := UpsertBlock(orig, BlockKey{Type: "host", Name: "web-01"}, map[string]string{
		"address":    "10.0.1.11",
		"sla_target": "99.95",
	}, nil)
	if err != nil || !replaced {
		t.Fatalf("UpsertBlock update: replaced=%v err=%v", replaced, err)
	}
	if !strings.Contains(updated, "# Production web tier") || !strings.Contains(updated, "# Database host stays untouched") {
		t.Fatalf("expected comments preserved, got:\n%s", updated)
	}
	if !strings.Contains(updated, "; primary web") {
		t.Fatalf("expected inline comment preserved, got:\n%s", updated)
	}
	if !strings.Contains(updated, "10.0.1.11") || !strings.Contains(updated, "sla_target") || !strings.Contains(updated, "10.0.2.10") {
		t.Fatalf("expected updated address, added sla_target, and untouched db-01, got:\n%s", updated)
	}

	// Append a brand new host block.
	withNew, replaced2, err := UpsertBlock(updated, BlockKey{Type: "host", Name: "web-02"}, map[string]string{
		"use":       "linux-base",
		"host_name": "web-02",
		"address":   "10.0.1.12",
	}, nil)
	if err != nil || replaced2 {
		t.Fatalf("UpsertBlock append: replaced=%v err=%v", replaced2, err)
	}
	if !strings.Contains(withNew, "host_name               web-02") {
		t.Fatalf("expected appended web-02 block, got:\n%s", withNew)
	}

	// Delete web-02 surgically without disturbing db-01 or comments.
	deleted, existed, err := DeleteBlock(withNew, BlockKey{Type: "host", Name: "web-02"})
	if err != nil || !existed {
		t.Fatalf("DeleteBlock: existed=%v err=%v", existed, err)
	}
	if strings.Contains(deleted, "web-02") || !strings.Contains(deleted, "db-01") {
		t.Fatalf("expected web-02 deleted and db-01 intact, got:\n%s", deleted)
	}

	diff := UnifiedDiff("hosts.cfg", orig, updated)
	if !strings.Contains(diff, "-    address") || !strings.Contains(diff, "+    address") {
		t.Fatalf("expected unified diff hunk, got:\n%s", diff)
	}
}

func TestComputeProvenanceShowsTemplateOrigins(t *testing.T) {
	raw, err := ParseFiles(map[string]string{
		"templates.cfg": `
define host {
    name                    generic-host
    register                0
    check_command           check_icmp
    check_interval          60s
    max_check_attempts      3
}
define host {
    name                    linux-prod
    use                     generic-host
    register                0
    check_interval          30s
    realm                   eu-west
}
`,
		"hosts.cfg": `
define host {
    use                     linux-prod
    host_name               app-01
    address                 10.1.2.3
}
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	prov, err := ComputeProvenance(raw, BlockKey{Type: "host", Name: "app-01"})
	if err != nil {
		t.Fatal(err)
	}
	byKey := make(map[string]FieldProvenance)
	for _, f := range prov.Fields {
		byKey[f.Key] = f
	}
	if byKey["address"].SourceType != "local" {
		t.Fatalf("expected address local, got %+v", byKey["address"])
	}
	if byKey["check_interval"].SourceType != "template" || byKey["check_interval"].SourceName != "linux-prod" || byKey["check_interval"].Value != "30s" {
		t.Fatalf("expected check_interval inherited from linux-prod (30s), got %+v", byKey["check_interval"])
	}
	if byKey["check_command"].SourceType != "template" || byKey["check_command"].SourceName != "generic-host" {
		t.Fatalf("expected check_command inherited from generic-host, got %+v", byKey["check_command"])
	}
	tpls := ListTemplates(raw, "host")
	if len(tpls) != 2 {
		t.Fatalf("expected 2 host templates, got %v", tpls)
	}
}
