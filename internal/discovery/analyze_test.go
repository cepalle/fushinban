// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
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
