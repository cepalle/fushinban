// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestAnalyzeInventoryAppliesRulesAndRendersCfg(t *testing.T) {
	run, err := AnalyzeInventory(AnalyzeRequest{
		Assets: []InventoryAsset{
			{
				HostName:  "web-prod-01",
				Address:   "10.0.1.10",
				OS:        "Ubuntu Linux",
				OpenPorts: []int{22, 443},
				HTTPTitle: "Customer Portal",
			},
			{
				HostName:  "db-prod-01",
				Address:   "10.0.2.20",
				OpenPorts: []int{22, 5432},
			},
		},
		Rules: []domain.DiscoveryRule{
			{
				Name:          "web-https",
				MatchesPorts:  []int{443},
				MatchesBanner: "Customer Portal",
				HostTemplate:  "linux-web",
				AddHostGroups: []string{"web-servers"},
				AddServices:   []string{"HTTPS"},
				Realm:         "eu-west",
			},
			{
				Name:          "postgres-db",
				MatchesPorts:  []int{5432},
				HostTemplate:  "linux-db",
				AddHostGroups: []string{"databases"},
				AddServices:   []string{"PostgreSQL"},
			},
		},
		TriggeredBy:  "collector-cmdb",
		OmitDefaults: true,
	})
	if err != nil {
		t.Fatalf("AnalyzeInventory: %v", err)
	}
	if run.HostsFound != 2 {
		t.Fatalf("HostsFound = %d, want 2", run.HostsFound)
	}
	if !strings.Contains(run.GeneratedCfg, "linux-web") || !strings.Contains(run.GeneratedCfg, "linux-db") {
		t.Fatalf("expected auto-assigned templates in cfg:\n%s", run.GeneratedCfg)
	}
	if !strings.Contains(run.GeneratedCfg, "eu-west") {
		t.Fatalf("expected realm in cfg:\n%s", run.GeneratedCfg)
	}
}

func TestAnalyzeInventoryAt_Deterministic(t *testing.T) {
	tz := time.FixedZone("UTC+2", 2*3600)
	now := time.Date(2027, 5, 10, 14, 30, 0, 0, tz)
	wantUTC := now.UTC()

	req := AnalyzeRequest{
		Assets: []InventoryAsset{
			{
				HostName:  "zeta-01",
				Address:   "10.0.0.2",
				OpenPorts: []int{443, 22, 443, 0, 70000},
				Realm:     "us-east",
				Groups:    []string{"prod", "prod"},
			},
			{
				HostName:  "alpha-01",
				Address:   "10.0.0.1",
				OpenPorts: []int{80},
				HTTPTitle: "Portal",
			},
			{
				// Empty host and address -> skipped.
			},
		},
		TriggeredBy:  "test-suite",
		OmitDefaults: true,
	}

	run1, err := AnalyzeInventoryAt(req, "inv-fixed-001", now)
	if err != nil {
		t.Fatalf("AnalyzeInventoryAt(1): %v", err)
	}
	run2, err := AnalyzeInventoryAt(req, "inv-fixed-001", now)
	if err != nil {
		t.Fatalf("AnalyzeInventoryAt(2): %v", err)
	}
	if !reflect.DeepEqual(run1, run2) {
		t.Fatalf("AnalyzeInventoryAt not deterministic:\nrun1=%+v\nrun2=%+v", run1, run2)
	}
	if run1.ID != "inv-fixed-001" {
		t.Fatalf("ID = %q, want inv-fixed-001", run1.ID)
	}
	if !run1.StartedAt.Equal(wantUTC) || run1.StartedAt.Location() != time.UTC {
		t.Fatalf("StartedAt = %v (%v), want UTC %v", run1.StartedAt, run1.StartedAt.Location(), wantUTC)
	}
	if !run1.CompletedAt.Equal(wantUTC) {
		t.Fatalf("CompletedAt = %v, want %v", run1.CompletedAt, wantUTC)
	}
	if run1.HostsFound != 2 {
		t.Fatalf("HostsFound = %d, want 2", run1.HostsFound)
	}
	if run1.Results[0].Hostname != "alpha-01" || run1.Results[1].Hostname != "zeta-01" {
		t.Fatalf("Results not sorted by hostname: %+v", run1.Results)
	}
	if !reflect.DeepEqual(run1.Ports, []int{22, 80, 443}) {
		t.Fatalf("Ports = %v, want [22 80 443]", run1.Ports)
	}

	if _, err := AnalyzeInventoryAt(AnalyzeRequest{}, "inv-empty", now); err == nil {
		t.Fatal("expected error for empty assets")
	}
	tooMany := make([]InventoryAsset, MaxTargets+1)
	if _, err := AnalyzeInventoryAt(AnalyzeRequest{Assets: tooMany}, "inv-many", now); err == nil {
		t.Fatal("expected error when asset count exceeds MaxTargets")
	}
}
