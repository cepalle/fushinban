// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestMigrateLegacyDirectory_FullNagios34FixturePreservesParityFields(t *testing.T) {
	legacyDir := filepath.Join("..", "config", "testdata", "legacy-nagios")
	rep, err := MigrateLegacyDirectory(legacyDir, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyDirectory failed: %v", err)
	}
	if rep.SourceFormat != "nagios" {
		t.Fatalf("expected SourceFormat=nagios, got %q", rep.SourceFormat)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected migrated legacy-nagios config valid, errors=%+v", rep.Validation.Errors)
	}

	// Verify renderer preserved all new Nagios 3/4 parity directives.
	for _, want := range []string{
		"display_name",
		"Frontend Web 01",
		"pager",
		"+1-555-0101",
		"check_freshness",
		"freshness_threshold",
		"600",
		"300",
		"120",
		"stalking_options",
		"flap_detection_options",
		"initial_state",
		"hostgroup_members",
		"prod-web,staging-web",
		"servicegroup_members",
		"web-http,db-health",
		"contactgroup_members",
		"l1-oncall,l2-oncall",
		"builtin://check_http -H $HOSTADDRESS$ -u $ARG1$",
		"builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$",
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Errorf("expected migrated CombinedCfg to contain %q\n---\n%s", want, rep.CombinedCfg)
		}
	}

	// Verify disk round-trip compiles cleanly and preserves parsed field values.
	outDir := t.TempDir()
	val, err := WriteMigratedDirectory(outDir, rep)
	if err != nil || !val.Valid {
		t.Fatalf("WriteMigratedDirectory failed: err=%v errors=%+v", err, val.Errors)
	}
	reloaded, reloadVal, err := config.LoadDirectory(outDir)
	if err != nil || !reloadVal.Valid {
		t.Fatalf("reload migrated directory failed: err=%v errors=%+v", err, reloadVal.Errors)
	}

	w1 := reloaded.Hosts["web-01"]
	if w1.DisplayName != "Frontend Web 01" || !w1.CheckFreshness || w1.FreshnessThreshold != 600*time.Second {
		t.Errorf("reloaded web-01 mismatch: display=%q fresh=%v thresh=%s", w1.DisplayName, w1.CheckFreshness, w1.FreshnessThreshold)
	}
	if !slices.Equal(w1.StalkingOptions, []string{"o", "d", "u"}) || !slices.Equal(w1.FlapDetectionOptions, []string{"o", "d", "u"}) || w1.InitialState != "o" {
		t.Errorf("reloaded web-01 options mismatch: stalk=%v flap=%v initial=%q", w1.StalkingOptions, w1.FlapDetectionOptions, w1.InitialState)
	}
	if reloaded.Contacts["oncall-primary"].Pager != "+1-555-0101" {
		t.Errorf("reloaded pager mismatch: %q", reloaded.Contacts["oncall-primary"].Pager)
	}
	hb := reloaded.Services[domain.ServiceKey{HostName: "web-01", Description: "Passive Heartbeat"}]
	if !hb.CheckFreshness || hb.FreshnessThreshold != 120*time.Second || hb.InitialState != "o" {
		t.Errorf("reloaded Passive Heartbeat mismatch: fresh=%v thresh=%s initial=%q", hb.CheckFreshness, hb.FreshnessThreshold, hb.InitialState)
	}
	if !slices.Equal(reloaded.HostGrp["all-infra"].Members, []string{"db-1", "db-2", "staging-01", "web-01", "web-02"}) {
		t.Errorf("reloaded all-infra Members mismatch: %v", reloaded.HostGrp["all-infra"].Members)
	}
	if !slices.Equal(reloaded.ContactGrp["all-oncall"].Members, []string{"oncall-lead", "oncall-primary"}) {
		t.Errorf("reloaded all-oncall Members mismatch: %v", reloaded.ContactGrp["all-oncall"].Members)
	}
	if len(reloaded.ServiceGrp["core-svcs"].Members) != 4 {
		t.Errorf("reloaded core-svcs Members len=%d, want 4", len(reloaded.ServiceGrp["core-svcs"].Members))
	}
}
