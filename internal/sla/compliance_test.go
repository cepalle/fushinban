// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestEvaluateCompliance_MetWarningBreached(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p := Period{From: now.Add(-1000 * time.Second), To: now}

	measured := []Availability{
		{
			ObjectType:      domain.ObjectService,
			HostName:        "web-01",
			ServiceDesc:     "HTTP",
			TotalSeconds:    1000,
			StateSeconds:    map[string]float64{"OK": 999, "CRITICAL": 1},
			AvailabilityPct: 99.9,
			Transitions:     1,
		},
		{
			ObjectType:      domain.ObjectService,
			HostName:        "api-01",
			ServiceDesc:     "HTTPS",
			TotalSeconds:    1000,
			StateSeconds:    map[string]float64{"OK": 992, "CRITICAL": 8},
			AvailabilityPct: 99.2,
			Transitions:     2,
		},
		{
			ObjectType:      domain.ObjectService,
			HostName:        "db-01",
			ServiceDesc:     "Postgres",
			TotalSeconds:    1000,
			StateSeconds:    map[string]float64{"OK": 950, "CRITICAL": 50},
			AvailabilityPct: 95.0,
			Transitions:     3,
		},
	}

	targets := map[Object]Target{
		{Type: domain.ObjectService, HostName: "db-01", ServiceDesc: "Postgres"}: {
			ObjectType:    domain.ObjectService,
			HostName:      "db-01",
			ServiceDesc:   "Postgres",
			TargetPct:     99.5,
			WarningMargin: 0.4,
			Window:        "30d",
		},
	}

	res := EvaluateCompliance(p, measured, targets, 99.0, 0.5)
	if res.Summary.Total != 3 || res.Summary.Breached != 1 || res.Summary.Warning != 1 || res.Summary.Met != 1 {
		t.Fatalf("unexpected summary: %+v", res.Summary)
	}
	if len(res.Alerts) != 2 {
		t.Fatalf("expected 2 alerts (1 breached + 1 warning), got %d", len(res.Alerts))
	}
	if res.Items[0].HostName != "db-01" || res.Items[0].Status != ComplianceBreached || !res.Items[0].Configured {
		t.Fatalf("expected db-01 breached first, got %+v", res.Items[0])
	}
	if res.Items[0].DowntimeBudgetRemainingSecs >= 0 {
		t.Fatalf("expected negative remaining error budget, got %v", res.Items[0].DowntimeBudgetRemainingSecs)
	}
	if res.Items[1].HostName != "api-01" || res.Items[1].Status != ComplianceWarning {
		t.Fatalf("expected api-01 warning second, got %+v", res.Items[1])
	}
	if res.Items[2].HostName != "web-01" || res.Items[2].Status != ComplianceMet {
		t.Fatalf("expected web-01 met third, got %+v", res.Items[2])
	}
}
