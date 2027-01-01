// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestNormalizeWeatherGroupBy(t *testing.T) {
	tests := []struct {
		raw    string
		want   string
		wantOK bool
	}{
		{raw: "", want: "realm", wantOK: true},
		{raw: "   ", want: "realm", wantOK: true},
		{raw: "REALM", want: "realm", wantOK: true},
		{raw: "hostgroup", want: "hostgroup", wantOK: true},
		{raw: " ServiceGroup ", want: "servicegroup", wantOK: true},
		{raw: "business_impact", want: "business_impact", wantOK: true},
		{raw: "datacenter", want: "", wantOK: false},
	}
	for _, tc := range tests {
		got, ok := normalizeWeatherGroupBy(tc.raw)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("normalizeWeatherGroupBy(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestComputeWeatherTiles_AllGroupByModes(t *testing.T) {
	hosts := []domain.HostStatus{
		{
			Name: "web-01", Realm: "eu-west", HostGroups: []string{"web", "prod"},
			State: domain.HostUp, EffectiveBusinessImpact: 4,
		},
		{
			Name: "db-01", Realm: "us-east", HostGroups: []string{"db"},
			State: domain.HostDown, IsProblem: true, EffectiveBusinessImpact: 5,
		},
		{
			Name: "orphan-01", Realm: "", HostGroups: nil,
			State: domain.HostPending, EffectiveBusinessImpact: 1,
		},
	}
	services := []domain.ServiceStatus{
		{
			HostName: "web-01", Description: "HTTP", Realm: "eu-west", ServiceGroups: []string{"frontend", "edge"},
			State: domain.ServiceOK, EffectiveBusinessImpact: 3,
		},
		{
			HostName: "db-01", Description: "PG", Realm: "us-east", ServiceGroups: []string{"storage"},
			State: domain.ServiceCritical, IsProblem: true, Acknowledged: true, EffectiveBusinessImpact: 5,
		},
		{
			HostName: "orphan-01", Description: "Disk", Realm: "", ServiceGroups: nil,
			State: domain.ServiceWarning, IsProblem: true, EffectiveBusinessImpact: 2,
		},
	}

	tests := []struct {
		name     string
		opts     WeatherOptions
		wantKeys []string
		check    func(t *testing.T, byKey map[string]WeatherTile)
	}{
		{
			name:     "realm default mode",
			opts:     WeatherOptions{},
			wantKeys: []string{"us-east", "default", "eu-west"},
			check: func(t *testing.T, byKey map[string]WeatherTile) {
				us := byKey["us-east"]
				if us.Weather != "storm" || us.WorstState != "DOWN" || us.UnhandledCritical != 1 || us.HandledProblems != 1 || us.Acknowledged != 1 || us.RootProblems != 2 || us.HealthPct != 0 {
					t.Errorf("unexpected us-east tile: %+v", us)
				}
				def := byKey["default"]
				if def.Weather != "partly_cloudy" || def.WorstState != "WARNING" || def.HostsPending != 1 || def.UnhandledWarning != 1 || def.MaxImpact != 2 {
					t.Errorf("unexpected default tile: %+v", def)
				}
				eu := byKey["eu-west"]
				if eu.Weather != "sun" || eu.WorstState != "OK" || eu.HealthPct != 100 || eu.MaxImpact != 4 {
					t.Errorf("unexpected eu-west tile: %+v", eu)
				}
			},
		},
		{
			name:     "hostgroup mode fans out multi-group hosts and maps services via host",
			opts:     WeatherOptions{GroupBy: "hostgroup"},
			wantKeys: []string{"db", "ungrouped", "prod", "web"},
			check: func(t *testing.T, byKey map[string]WeatherTile) {
				if byKey["web"].HostsUp != 1 || byKey["web"].ServicesOK != 1 || byKey["prod"].ServicesOK != 1 {
					t.Errorf("expected web & prod tiles to include web-01 and HTTP: web=%+v prod=%+v", byKey["web"], byKey["prod"])
				}
				if byKey["ungrouped"].HostsPending != 1 || byKey["ungrouped"].ServicesWarn != 1 {
					t.Errorf("unexpected ungrouped hostgroup tile: %+v", byKey["ungrouped"])
				}
				if byKey["db"].Weather != "storm" || byKey["db"].ServicesCrit != 1 {
					t.Errorf("unexpected db hostgroup tile: %+v", byKey["db"])
				}
			},
		},
		{
			name:     "servicegroup mode groups services only",
			opts:     WeatherOptions{GroupBy: "servicegroup"},
			wantKeys: []string{"storage", "ungrouped", "edge", "frontend"},
			check: func(t *testing.T, byKey map[string]WeatherTile) {
				for _, tile := range byKey {
					if tile.HostsTotal != 0 {
						t.Errorf("servicegroup tile %q should not count hosts, got %d", tile.Key, tile.HostsTotal)
					}
				}
				if byKey["storage"].Weather != "partly_cloudy" || byKey["storage"].WorstState != "CRITICAL (HANDLED)" {
					t.Errorf("unexpected storage tile: %+v", byKey["storage"])
				}
				if byKey["ungrouped"].Weather != "partly_cloudy" || byKey["ungrouped"].WorstState != "WARNING" {
					t.Errorf("unexpected ungrouped servicegroup tile: %+v", byKey["ungrouped"])
				}
				if byKey["edge"].ServicesOK != 1 || byKey["frontend"].ServicesOK != 1 {
					t.Errorf("expected multi-group service in both edge and frontend")
				}
			},
		},
		{
			name:     "business_impact mode buckets by effective impact",
			opts:     WeatherOptions{GroupBy: "business_impact"},
			wantKeys: []string{"Impact 5", "Impact 2", "Impact 1", "Impact 3", "Impact 4"},
			check: func(t *testing.T, byKey map[string]WeatherTile) {
				if byKey["Impact 5"].Weather != "storm" || byKey["Impact 5"].HostsDown != 1 || byKey["Impact 5"].ServicesCrit != 1 {
					t.Errorf("unexpected Impact 5 tile: %+v", byKey["Impact 5"])
				}
				if byKey["Impact 1"].Weather != "pending" || byKey["Impact 1"].HealthPct != 100 {
					t.Errorf("unexpected Impact 1 tile: %+v", byKey["Impact 1"])
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tiles := ComputeWeatherTiles(hosts, services, tc.opts)
			if len(tiles) != len(tc.wantKeys) {
				t.Fatalf("got %d tiles (%+v), want %d (%v)", len(tiles), tiles, len(tc.wantKeys), tc.wantKeys)
			}
			byKey := make(map[string]WeatherTile, len(tiles))
			for i, tile := range tiles {
				if tile.Key != tc.wantKeys[i] {
					t.Errorf("tile[%d].Key = %q, want %q (all=%+v)", i, tile.Key, tc.wantKeys[i], tiles)
				}
				byKey[tile.Key] = tile
			}
			tc.check(t, byKey)
		})
	}
}

func TestComputeWeatherTiles_FilteringAndSeverityRanking(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "h-storm-down", Realm: "z-down", State: domain.HostDown},
		{Name: "h-storm-crit", Realm: "a-crit", State: domain.HostUp},
		{Name: "h-cloudy", Realm: "cloudy", State: domain.HostUp},
		{Name: "h-warn", Realm: "warn", State: domain.HostUp},
		{Name: "h-down-dt", Realm: "handled-down", State: domain.HostDown, InDowntime: true},
		{Name: "h-crit-ack", Realm: "handled-crit", State: domain.HostUp},
		{Name: "h-warn-ack", Realm: "handled-warn", State: domain.HostUp},
		{Name: "h-pending", Realm: "pending", State: domain.HostPending},
		{Name: "h-sun-b", Realm: "sun-b", State: domain.HostUp},
		{Name: "h-sun-a", Realm: "sun-a", State: domain.HostUp},
	}
	services := []domain.ServiceStatus{
		{HostName: "h-storm-crit", Description: "S1", Realm: "a-crit", State: domain.ServiceCritical},
		{HostName: "h-storm-crit", Description: "S2", Realm: "a-crit", State: domain.ServiceOK},
		{HostName: "h-cloudy", Description: "U1", Realm: "cloudy", State: domain.ServiceUnknown},
		{HostName: "h-warn", Description: "W1", Realm: "warn", State: domain.ServiceWarning},
		{HostName: "h-crit-ack", Description: "C1", Realm: "handled-crit", State: domain.ServiceCritical, Acknowledged: true},
		{HostName: "h-warn-ack", Description: "W2", Realm: "handled-warn", State: domain.ServiceWarning, InDowntime: true},
	}

	tiles := ComputeWeatherTiles(hosts, services, WeatherOptions{GroupBy: "realm"})
	type wantSummary struct {
		key        string
		weather    string
		worstState string
		healthPct  float64
	}
	want := []wantSummary{
		{"z-down", "storm", "DOWN", 0},
		{"a-crit", "storm", "CRITICAL", 66.67}, // 2 healthy (h-storm-crit + S2) / 3 checked
		{"cloudy", "cloudy", "UNKNOWN", 50},
		{"handled-down", "partly_cloudy", "DOWN (HANDLED)", 0},
		{"handled-crit", "partly_cloudy", "CRITICAL (HANDLED)", 50},
		{"handled-warn", "partly_cloudy", "WARNING (HANDLED)", 50},
		{"warn", "partly_cloudy", "WARNING", 50},
		{"pending", "pending", "PENDING", 100},
		{"sun-a", "sun", "OK", 100},
		{"sun-b", "sun", "OK", 100},
	}
	if len(tiles) != len(want) {
		t.Fatalf("got %d tiles, want %d", len(tiles), len(want))
	}
	for i, w := range want {
		g := tiles[i]
		if g.Key != w.key || g.Weather != w.weather || g.WorstState != w.worstState || g.HealthPct != w.healthPct {
			t.Errorf("tile[%d] = {%q, %q, %q, %.2f}, want {%q, %q, %q, %.2f}",
				i, g.Key, g.Weather, g.WorstState, g.HealthPct, w.key, w.weather, w.worstState, w.healthPct)
		}
	}

	// Realm filter (case-insensitive)
	realmOnly := ComputeWeatherTiles(hosts, services, WeatherOptions{GroupBy: "realm", FilterRealm: "A-CRIT"})
	if len(realmOnly) != 1 || realmOnly[0].Key != "a-crit" {
		t.Fatalf("FilterRealm expected only a-crit, got %+v", realmOnly)
	}

	// Query filter (case-insensitive substring on tile key)
	queryOnly := ComputeWeatherTiles(hosts, services, WeatherOptions{GroupBy: "realm", FilterQuery: "HANDLED"})
	if len(queryOnly) != 3 {
		t.Fatalf("FilterQuery expected 3 handled tiles, got %+v", queryOnly)
	}
}
