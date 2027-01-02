// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

func assertBurnRateFinite(t *testing.T, br BurnRateSummary) {
	t.Helper()
	fields := map[string]float64{
		"BurnRate1h":              br.BurnRate1h,
		"BurnRate6h":              br.BurnRate6h,
		"BurnRate24h":             br.BurnRate24h,
		"Avail1hPct":              br.Avail1hPct,
		"Avail6hPct":              br.Avail6hPct,
		"Avail24hPct":             br.Avail24hPct,
		"ErrorBudgetTotalSec":     br.ErrorBudgetTotalSec,
		"ErrorBudgetRemainingSec": br.ErrorBudgetRemainingSec,
		"ErrorBudgetConsumedPct":  br.ErrorBudgetConsumedPct,
	}
	for name, v := range fields {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Errorf("%s is non-finite: %v", name, v)
		}
	}
	if br.HoursToExhaustion != nil {
		if math.IsNaN(*br.HoursToExhaustion) || math.IsInf(*br.HoursToExhaustion, 0) {
			t.Errorf("HoursToExhaustion is non-finite: %v", *br.HoursToExhaustion)
		}
	}
	if _, err := json.Marshal(br); err != nil {
		t.Errorf("BurnRateSummary must marshal cleanly to JSON: %v", err)
	}
}

func TestComputeBurnRate_Table(t *testing.T) {
	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	const (
		win30d = 30 * 24 * 3600.0 // 2,592,000s (99.9% budget = 2,592s)
		sec1h  = 3600.0
		sec6h  = 6 * 3600.0
		sec24h = 24 * 3600.0
	)

	tests := []struct {
		name              string
		targetPct         float64
		knownSec          float64
		unplannedSec      float64
		windows           BurnWindowMeasurements
		wantStatus        string
		wantBR1h          float64
		wantBR6h          float64
		wantBR24h         float64
		wantAvail1h       float64
		wantAvail6h       float64
		wantAvail24h      float64
		wantBudgetTotal   float64
		wantBudgetRem     float64
		wantConsumedPct   float64
		wantHoursPresent  bool
		wantHoursApprox   float64
		wantETAPresent    bool
		wantETADeltaHours float64
	}{
		{
			name:         "healthy_zero_burn",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 0,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 0},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 0},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 0},
			},
			wantStatus:       BurnRateStatusOK,
			wantBR1h:         0,
			wantBR6h:         0,
			wantBR24h:        0,
			wantAvail1h:      100,
			wantAvail6h:      100,
			wantAvail24h:     100,
			wantBudgetTotal:  2592,
			wantBudgetRem:    2592,
			wantConsumedPct:  0,
			wantHoursPresent: false,
			wantETAPresent:   false,
		},
		{
			name:         "brief_1h_spike_not_fast_burn",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 60, // 1m outage in last hour only
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 60},  // 16.67x (>= 14.4)
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 60},  // 2.78x (< 14.4 and < 6.0)
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 60}, // 0.69x
			},
			wantStatus:        BurnRateStatusOK,
			wantBR1h:          16.67,
			wantBR6h:          2.78,
			wantBR24h:         0.69,
			wantAvail1h:       98.33,
			wantAvail6h:       99.72,
			wantAvail24h:      99.93,
			wantBudgetTotal:   2592,
			wantBudgetRem:     2532,
			wantConsumedPct:   2.31,
			wantHoursPresent:  true,
			wantHoursApprox:   253.2, // 2532 / (60/21600) / 3600 = 253.2h
			wantETAPresent:    true,
			wantETADeltaHours: 253.2,
		},
		{
			name:         "sustained_fast_burn_1h_and_6h_ge_14_4",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 360, // 6m total downtime across last 6h (still within 2592s 30d budget!)
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 60},   // 16.67x
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 360},  // 16.67x
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 360}, // 4.17x
			},
			wantStatus:        BurnRateStatusFastBurn,
			wantBR1h:          16.67,
			wantBR6h:          16.67,
			wantBR24h:         4.17,
			wantAvail1h:       98.33,
			wantAvail6h:       98.33,
			wantAvail24h:      99.58,
			wantBudgetTotal:   2592,
			wantBudgetRem:     2232,
			wantConsumedPct:   13.89,
			wantHoursPresent:  true,
			wantHoursApprox:   37.2, // 2232 / (360/21600) / 3600 = 37.2h
			wantETAPresent:    true,
			wantETADeltaHours: 37.2,
		},
		{
			name:         "exact_14_4_fast_burn_boundary_for_99_0_target",
			targetPct:    99.0,
			knownSec:     win30d, // budget = 25,920s
			unplannedSec: 3110.4,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 518.4},   // exact 14.4x
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 3110.4},  // exact 14.4x
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 3110.4}, // 3.6x
			},
			wantStatus:        BurnRateStatusFastBurn,
			wantBR1h:          14.4,
			wantBR6h:          14.4,
			wantBR24h:         3.6,
			wantAvail1h:       85.6,
			wantAvail6h:       85.6,
			wantAvail24h:      96.4,
			wantBudgetTotal:   25920,
			wantBudgetRem:     22809.6,
			wantConsumedPct:   12,
			wantHoursPresent:  true,
			wantHoursApprox:   44, // (25920-3110.4) / 0.144 / 3600 = 44.0h
			wantETAPresent:    true,
			wantETADeltaHours: 44,
		},
		{
			name:         "sustained_slow_burn_6h_and_24h_ge_6_0",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 600, // 10m across 24h, 3m across 6h, 0m in last 1h
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 0},    // 0x
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 180},  // 8.33x (>= 6.0)
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 600}, // 6.94x (>= 6.0)
			},
			wantStatus:        BurnRateStatusSlowBurn,
			wantBR1h:          0,
			wantBR6h:          8.33,
			wantBR24h:         6.94,
			wantAvail1h:       100,
			wantAvail6h:       99.17,
			wantAvail24h:      99.31,
			wantBudgetTotal:   2592,
			wantBudgetRem:     1992,
			wantConsumedPct:   23.15,
			wantHoursPresent:  true,
			wantHoursApprox:   66.4, // 1992 / (180/21600) / 3600 = 66.4h
			wantETAPresent:    true,
			wantETADeltaHours: 66.4,
		},
		{
			name:         "recovered_fast_burn_6h_high_1h_zero_falls_back_to_ok_when_24h_low",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 360,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 0},    // recovered!
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 360},  // 16.67x
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 360}, // 4.17x (< 6.0)
			},
			wantStatus:        BurnRateStatusOK,
			wantBR1h:          0,
			wantBR6h:          16.67,
			wantBR24h:         4.17,
			wantAvail1h:       100,
			wantAvail6h:       98.33,
			wantAvail24h:      99.58,
			wantBudgetTotal:   2592,
			wantBudgetRem:     2232,
			wantConsumedPct:   13.89,
			wantHoursPresent:  true,
			wantHoursApprox:   37.2,
			wantETAPresent:    true,
			wantETADeltaHours: 37.2,
		},
		{
			name:         "exhausted_budget_takes_precedence",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 3600, // exceeds 2592s budget!
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 600},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 3600},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 3600},
			},
			wantStatus:       BurnRateStatusExhausted,
			wantBR1h:         166.67,
			wantBR6h:         166.67,
			wantBR24h:        41.67,
			wantAvail1h:      83.33,
			wantAvail6h:      83.33,
			wantAvail24h:     95.83,
			wantBudgetTotal:  2592,
			wantBudgetRem:    0,
			wantConsumedPct:  100,
			wantHoursPresent: true,
			wantHoursApprox:  0,
			wantETAPresent:   false,
		},
		{
			name:         "forecast_falls_back_to_24h_when_6h_is_zero",
			targetPct:    99.9,
			knownSec:     win30d,
			unplannedSec: 864, // 864s down earlier in last 24h; 0 in last 6h
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 0},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 0},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 864}, // 1% error = 10x burn
			},
			wantStatus:        BurnRateStatusOK,
			wantBR1h:          0,
			wantBR6h:          0,
			wantBR24h:         10,
			wantAvail1h:       100,
			wantAvail6h:       100,
			wantAvail24h:      99,
			wantBudgetTotal:   2592,
			wantBudgetRem:     1728,
			wantConsumedPct:   33.33,
			wantHoursPresent:  true,
			wantHoursApprox:   48, // 1728 / 0.01 / 3600 = 48.0h
			wantETAPresent:    true,
			wantETADeltaHours: 48,
		},
		{
			name:         "forecast_omitted_when_over_365_days",
			targetPct:    99.0,
			knownSec:     win30d, // budget = 25,920s
			unplannedSec: 1,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 0},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 0},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 1}, // ~25919 / (1/86400) / 3600 = 622,056h >> 8760h
			},
			wantStatus:       BurnRateStatusOK,
			wantBR1h:         0,
			wantBR6h:         0,
			wantBR24h:        0, // rounds to 0.00, raw rate > 0 but > 365d -> omitted
			wantAvail1h:      100,
			wantAvail6h:      100,
			wantAvail24h:     100,
			wantBudgetTotal:  25920,
			wantBudgetRem:    25919,
			wantConsumedPct:  0,
			wantHoursPresent: false,
			wantETAPresent:   false,
		},
		{
			name:         "target_100_zero_downtime_is_ok_and_finite",
			targetPct:    100.0,
			knownSec:     win30d,
			unplannedSec: 0,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 0},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 0},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 0},
			},
			wantStatus:       BurnRateStatusOK,
			wantBR1h:         0,
			wantBR6h:         0,
			wantBR24h:        0,
			wantAvail1h:      100,
			wantAvail6h:      100,
			wantAvail24h:     100,
			wantBudgetTotal:  0,
			wantBudgetRem:    0,
			wantConsumedPct:  0,
			wantHoursPresent: false,
			wantETAPresent:   false,
		},
		{
			name:         "target_100_with_downtime_is_exhausted_without_inf_or_nan",
			targetPct:    100.0,
			knownSec:     win30d,
			unplannedSec: 60,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 60},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 60},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 60},
			},
			wantStatus:       BurnRateStatusExhausted,
			wantBR1h:         0,
			wantBR6h:         0,
			wantBR24h:        0,
			wantAvail1h:      98.33,
			wantAvail6h:      99.72,
			wantAvail24h:     99.93,
			wantBudgetTotal:  0,
			wantBudgetRem:    0,
			wantConsumedPct:  100,
			wantHoursPresent: true,
			wantHoursApprox:  0,
			wantETAPresent:   false,
		},
		{
			name:         "target_zero_or_negative_sanitized",
			targetPct:    -5,
			knownSec:     win30d,
			unplannedSec: 120,
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: sec1h, UnplannedDowntimeSeconds: 120},
				W6h:  WindowMeasurement{KnownSeconds: sec6h, UnplannedDowntimeSeconds: 120},
				W24h: WindowMeasurement{KnownSeconds: sec24h, UnplannedDowntimeSeconds: 120},
			},
			wantStatus:       BurnRateStatusOK,
			wantBR1h:         0,
			wantBR6h:         0,
			wantBR24h:        0,
			wantAvail1h:      96.67,
			wantAvail6h:      99.44,
			wantAvail24h:     99.86,
			wantBudgetTotal:  0,
			wantBudgetRem:    0,
			wantConsumedPct:  0,
			wantHoursPresent: false,
			wantETAPresent:   false,
		},
		{
			name:         "nan_and_inf_inputs_sanitized",
			targetPct:    math.NaN(),
			knownSec:     math.Inf(1),
			unplannedSec: math.Inf(-1),
			windows: BurnWindowMeasurements{
				W1h:  WindowMeasurement{KnownSeconds: math.NaN(), UnplannedDowntimeSeconds: math.Inf(1)},
				W6h:  WindowMeasurement{KnownSeconds: 0, UnplannedDowntimeSeconds: 0},
				W24h: WindowMeasurement{KnownSeconds: -10, UnplannedDowntimeSeconds: 5},
			},
			wantStatus:       BurnRateStatusOK,
			wantBR1h:         0,
			wantBR6h:         0,
			wantBR24h:        0,
			wantAvail1h:      100,
			wantAvail6h:      100,
			wantAvail24h:     100,
			wantBudgetTotal:  0,
			wantBudgetRem:    0,
			wantConsumedPct:  0,
			wantHoursPresent: false,
			wantETAPresent:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeBurnRate(tc.targetPct, tc.knownSec, tc.unplannedSec, tc.windows, now)
			assertBurnRateFinite(t, got)

			if got.Status != tc.wantStatus {
				t.Errorf("Status = %q, want %q", got.Status, tc.wantStatus)
			}
			if got.BurnRate1h != tc.wantBR1h {
				t.Errorf("BurnRate1h = %v, want %v", got.BurnRate1h, tc.wantBR1h)
			}
			if got.BurnRate6h != tc.wantBR6h {
				t.Errorf("BurnRate6h = %v, want %v", got.BurnRate6h, tc.wantBR6h)
			}
			if got.BurnRate24h != tc.wantBR24h {
				t.Errorf("BurnRate24h = %v, want %v", got.BurnRate24h, tc.wantBR24h)
			}
			if got.Avail1hPct != tc.wantAvail1h {
				t.Errorf("Avail1hPct = %v, want %v", got.Avail1hPct, tc.wantAvail1h)
			}
			if got.Avail6hPct != tc.wantAvail6h {
				t.Errorf("Avail6hPct = %v, want %v", got.Avail6hPct, tc.wantAvail6h)
			}
			if got.Avail24hPct != tc.wantAvail24h {
				t.Errorf("Avail24hPct = %v, want %v", got.Avail24hPct, tc.wantAvail24h)
			}
			if got.ErrorBudgetTotalSec != tc.wantBudgetTotal {
				t.Errorf("ErrorBudgetTotalSec = %v, want %v", got.ErrorBudgetTotalSec, tc.wantBudgetTotal)
			}
			if got.ErrorBudgetRemainingSec != tc.wantBudgetRem {
				t.Errorf("ErrorBudgetRemainingSec = %v, want %v", got.ErrorBudgetRemainingSec, tc.wantBudgetRem)
			}
			if got.ErrorBudgetConsumedPct != tc.wantConsumedPct {
				t.Errorf("ErrorBudgetConsumedPct = %v, want %v", got.ErrorBudgetConsumedPct, tc.wantConsumedPct)
			}
			if (got.HoursToExhaustion != nil) != tc.wantHoursPresent {
				t.Fatalf("HoursToExhaustion presence = %v (val=%v), want %v", got.HoursToExhaustion != nil, got.HoursToExhaustion, tc.wantHoursPresent)
			}
			if tc.wantHoursPresent && math.Abs(*got.HoursToExhaustion-tc.wantHoursApprox) > 0.05 {
				t.Errorf("HoursToExhaustion = %v, want ~%v", *got.HoursToExhaustion, tc.wantHoursApprox)
			}
			if (got.EstimatedExhaustionAt != nil) != tc.wantETAPresent {
				t.Fatalf("EstimatedExhaustionAt presence = %v (val=%v), want %v", got.EstimatedExhaustionAt != nil, got.EstimatedExhaustionAt, tc.wantETAPresent)
			}
			if tc.wantETAPresent {
				wantETA := now.Add(time.Duration(math.Round(tc.wantETADeltaHours*3600)) * time.Second)
				diff := got.EstimatedExhaustionAt.Sub(wantETA)
				if diff < -time.Second || diff > time.Second {
					t.Errorf("EstimatedExhaustionAt = %v, want %v (diff=%v)", got.EstimatedExhaustionAt, wantETA, diff)
				}
			}
		})
	}
}

func TestComputeBurnRateFromHistory_DowntimesAndTimePeriods(t *testing.T) {
	now := time.Date(2027, 4, 12, 18, 0, 0, 0, time.UTC) // Monday 18:00 UTC
	svc := Object{Type: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout"}
	prior := &domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "pay-01",
		ServiceDesc: "Checkout",
		State:       "OK",
		StateType:   domain.StateHard,
		OccurredAt:  now.Add(-48 * time.Hour),
	}

	t.Run("scheduled_downtime_excluded_from_last_24h", func(t *testing.T) {
		// 10m CRITICAL outage in last 1h + 30m CRITICAL outage 3h ago, BOTH completely inside
		// fixed/flexible scheduled downtimes -> 100% availability and 0 burn!
		transitions := []domain.StateHistoryEntry{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-3 * time.Hour)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-150 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-20 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-10 * time.Minute)},
		}
		flexStart := now.Add(-3 * time.Hour)
		downtimes := []domain.Downtime{
			// Flexible downtime covering the 3h-ago outage.
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, StartTime: now.Add(-4 * time.Hour), EndTime: now, Duration: 30 * time.Minute, StartedAt: &flexStart},
			// Fixed downtime covering the 1h outage.
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, Fixed: true, StartTime: now.Add(-25 * time.Minute), EndTime: now.Add(-5 * time.Minute)},
			// Cancelled downtime (ignored, but does not affect healthy time).
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, Fixed: true, StartTime: now.Add(-10 * time.Hour), EndTime: now.Add(-9 * time.Hour), Cancelled: true},
		}

		got := ComputeBurnRateFromHistory(svc, 99.9, 30*24*3600, 0, false, "OK", new(now.Add(-48*time.Hour)), prior, transitions, downtimes, nil, now)
		assertBurnRateFinite(t, got)
		if got.Status != BurnRateStatusOK || got.BurnRate1h != 0 || got.BurnRate6h != 0 || got.BurnRate24h != 0 {
			t.Fatalf("expected 0 burn when outages are inside scheduled downtimes, got %+v", got)
		}
		if got.Avail1hPct != 100 || got.Avail6hPct != 100 || got.Avail24hPct != 100 {
			t.Fatalf("expected 100%% availability across 1h/6h/24h, got %+v", got)
		}
	})

	t.Run("partial_downtime_leaves_only_unplanned_portion", func(t *testing.T) {
		// 10m CRITICAL outage in last 1h (now-20m..now-10m) with first 8m covered -> 2m (120s) unplanned in 1h (33.33x),
		// plus 10m CRITICAL outage 2h ago (now-2h..now-110m) with first 5m covered -> 5m (300s) unplanned.
		// Total 6h unplanned = 420s -> 420/21600/0.001 = 19.44x (>= 14.4) => fast_burn!
		// Total 24h unplanned = 420s -> 420/86400/0.001 = 4.86x.
		transitions := []domain.StateHistoryEntry{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-2 * time.Hour)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-110 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-20 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-10 * time.Minute)},
		}
		downtimes := []domain.Downtime{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, Fixed: true, StartTime: now.Add(-2 * time.Hour), EndTime: now.Add(-115 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, Fixed: true, StartTime: now.Add(-20 * time.Minute), EndTime: now.Add(-12 * time.Minute)},
		}
		got := ComputeBurnRateFromHistory(svc, 99.9, 30*24*3600, 420, false, "OK", new(now.Add(-48*time.Hour)), prior, transitions, downtimes, nil, now)
		assertBurnRateFinite(t, got)
		if got.Status != BurnRateStatusFastBurn {
			t.Fatalf("expected fast_burn from unplanned 2m/1h (33.33x) and 7m/6h (19.44x), got %+v", got)
		}
		if got.BurnRate1h != 33.33 || got.BurnRate6h != 19.44 || got.BurnRate24h != 4.86 {
			t.Errorf("unexpected burn rates: 1h=%v 6h=%v 24h=%v", got.BurnRate1h, got.BurnRate6h, got.BurnRate24h)
		}
	})

	t.Run("timeperiod_excludes_off_hours_outage", func(t *testing.T) {
		tpEval := timeperiod.NewEvaluator([]domain.TimePeriod{
			{
				Name: "workhours",
				Weekdays: map[time.Weekday][]domain.TimeRange{
					time.Monday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
				},
			},
		})
		within := Parts(tpEval, "workhours", Period{From: now.Add(-24 * time.Hour), To: now})
		// Night outage 02:00-06:00 Monday (outside 09:00-17:00 workhours).
		transitions := []domain.StateHistoryEntry{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 12, 2, 0, 0, 0, time.UTC)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 12, 6, 0, 0, 0, time.UTC)},
		}
		got := ComputeBurnRateFromHistory(svc, 99.5, 8*3600, 0, false, "OK", new(now.Add(-48*time.Hour)), prior, transitions, nil, within, now)
		assertBurnRateFinite(t, got)
		if got.Status != BurnRateStatusOK || got.BurnRate24h != 0 || got.Avail24hPct != 100 {
			t.Fatalf("off-hours outage must not affect workhours burn rate, got %+v", got)
		}
	})
}

func TestIsLiveBurnRateWindowAndReferenceTime(t *testing.T) {
	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		p        Period
		wantLive bool
		wantRef  time.Time
	}{
		{
			name:     "rolling_ending_at_now",
			p:        Period{From: now.Add(-30 * 24 * time.Hour), To: now},
			wantLive: true,
			wantRef:  now,
		},
		{
			name:     "ended_3m_ago_within_tolerance",
			p:        Period{From: now.Add(-24 * time.Hour), To: now.Add(-3 * time.Minute)},
			wantLive: true,
			wantRef:  now.Add(-3 * time.Minute),
		},
		{
			name:     "ended_5m_ago_exact_boundary",
			p:        Period{From: now.Add(-24 * time.Hour), To: now.Add(-5 * time.Minute)},
			wantLive: true,
			wantRef:  now.Add(-5 * time.Minute),
		},
		{
			name:     "ended_6m_ago_historical",
			p:        Period{From: now.Add(-24 * time.Hour), To: now.Add(-6 * time.Minute)},
			wantLive: false,
		},
		{
			name:     "six_months_ago_historical",
			p:        Period{From: now.Add(-180 * 24 * time.Hour), To: now.Add(-150 * 24 * time.Hour)},
			wantLive: false,
		},
		{
			name:     "calendar_month_spanning_now_clamps_ref_to_now",
			p:        Period{From: time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC)},
			wantLive: true,
			wantRef:  now,
		},
		{
			name:     "future_window",
			p:        Period{From: now.Add(time.Hour), To: now.Add(2 * time.Hour)},
			wantLive: false,
		},
		{
			name:     "empty_or_inverted_window",
			p:        Period{From: now, To: now},
			wantLive: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsLiveBurnRateWindow(tc.p, now); got != tc.wantLive {
				t.Errorf("IsLiveBurnRateWindow = %v, want %v", got, tc.wantLive)
			}
			ref, ok := BurnRateReferenceTime(tc.p, now)
			if ok != tc.wantLive {
				t.Fatalf("BurnRateReferenceTime ok = %v, want %v", ok, tc.wantLive)
			}
			if ok && !ref.Equal(tc.wantRef) {
				t.Errorf("BurnRateReferenceTime ref = %v, want %v", ref, tc.wantRef)
			}
		})
	}
}

func TestBurnRateHistoryPeriod(t *testing.T) {
	ref := time.Date(2027, 4, 10, 0, 5, 0, 0, time.UTC)
	shortLive := Period{From: time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC), To: ref}
	gotShort := BurnRateHistoryPeriod(shortLive, ref)
	wantFrom := ref.Add(-24 * time.Hour) // 2027-04-09 00:05 UTC
	if !gotShort.From.Equal(wantFrom) || !gotShort.To.Equal(ref) {
		t.Fatalf("short live BurnRateHistoryPeriod = %+v, want [%v, %v)", gotShort, wantFrom, ref)
	}

	longLive := Period{From: ref.Add(-30 * 24 * time.Hour), To: ref}
	gotLong := BurnRateHistoryPeriod(longLive, ref)
	if !gotLong.From.Equal(longLive.From) || !gotLong.To.Equal(ref) {
		t.Fatalf("long live BurnRateHistoryPeriod = %+v, want %+v", gotLong, longLive)
	}

	gotZero := BurnRateHistoryPeriod(shortLive, time.Time{})
	if !gotZero.From.Equal(shortLive.From) || !gotZero.To.Equal(shortLive.To) {
		t.Fatalf("zero refEnd BurnRateHistoryPeriod = %+v, want %+v", gotZero, shortLive)
	}
}

func TestBurnWindowMeter_MidnightExactScenarios(t *testing.T) {
	svc := Object{Type: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout"}

	t.Run("no_false_alarm_at_00_05_utc_after_yesterday_14_00_two_hour_outage", func(t *testing.T) {
		// Scenario (a): now = 00:05 UTC, yesterday had a 2h outage at 14:00-16:00 UTC.
		// LiveSegment is only 5m ([00:00, 00:05)), but BurnRateHistoryPeriod extends the
		// single history query back to 00:05 yesterday so 1h and 6h windows measure
		// strictly exact transitions (0x burn, NOT a prorated 22.98x false fast_burn!).
		now := time.Date(2027, 4, 10, 0, 5, 0, 0, time.UTC)
		liveSeg := Period{From: time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC), To: now}
		histSeg := BurnRateHistoryPeriod(liveSeg, now)
		if !histSeg.From.Equal(now.Add(-24 * time.Hour)) {
			t.Fatalf("expected extended history start %v, got %v", now.Add(-24*time.Hour), histSeg.From)
		}

		// Single history scan feeds BOTH availability Meter (today's 5m) and BurnWindowMeter (24h).
		availMeter := NewMeter(liveSeg, false)
		burnMeter := NewBurnWindowMeterWithCap(now, false, 1)
		started := now.Add(-48 * time.Hour)
		availMeter.Track(svc, "OK", &started, nil)
		burnMeter.Track(svc, "OK", &started, nil)

		events := []domain.StateHistoryEntry{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: started},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 14, 0, 0, 0, time.UTC)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 16, 0, 0, 0, time.UTC)},
		}
		for i := range events {
			availMeter.Observe(&events[i])
			burnMeter.Observe(&events[i])
		}

		// Primary Meter still measures ONLY [00:00, 00:05) -> 300s 100% OK, 0 transitions!
		avail := availMeter.Report()
		if len(avail) != 1 || avail[0].TotalSeconds != 300 || avail[0].AvailabilityPct != 100 || avail[0].Transitions != 0 {
			t.Fatalf("extended history read corrupted primary availability meter: %+v", avail)
		}

		// BurnWindowMeter gets exact 1h=0x, 6h=0x, 24h=7200s unplanned!
		win := burnMeter.Report()[svc]
		if win.W1h.UnplannedDowntimeSeconds != 0 || win.W6h.UnplannedDowntimeSeconds != 0 {
			t.Fatalf("1h/6h should have 0 unplanned downtime after 14:00 outage, got 1h=%+v 6h=%+v", win.W1h, win.W6h)
		}
		if win.W24h.KnownSeconds != 86400 || win.W24h.UnplannedDowntimeSeconds != 7200 {
			t.Fatalf("24h = %+v, want known=86400 unplanned=7200", win.W24h)
		}
		// 99.64% over 30d -> budget = 9331.2s, yesterday had 7200s down (still remaining 2131.2s).
		summary := ComputeBurnRate(99.64, 30*86400, 7200, win, now)
		if summary.Status != BurnRateStatusOK {
			t.Fatalf("expected status=ok at 00:05 UTC after yesterday 14:00 outage, got %q (%+v)", summary.Status, summary)
		}
		if summary.BurnRate1h != 0 || summary.BurnRate6h != 0 {
			t.Errorf("expected 1h=0x and 6h=0x, got 1h=%v 6h=%v", summary.BurnRate1h, summary.BurnRate6h)
		}
	})

	t.Run("no_missed_alarm_at_00_10_utc_when_outage_started_at_23_40_yesterday", func(t *testing.T) {
		// Scenario (b): now = 00:10 UTC, a fresh CRITICAL outage started at 23:40 yesterday
		// and is still ongoing (30m total outage: 20m yesterday + 10m today).
		// On a 99.5% 30d SLA (budget = 12,960s, allowedError = 0.005):
		//   1h:  1800 / 3600 / 0.005 = 100.0x (>= 14.4)
		//   6h:  1800 / 21600 / 0.005 = 16.67x (>= 14.4) -> MUST be fast_burn!
		//   24h: 1800 / 86400 / 0.005 = 4.17x
		// (Prorating yesterday's rollup diluted 6h to 8.26x -> missed fast_burn!)
		now := time.Date(2027, 4, 10, 0, 10, 0, 0, time.UTC)
		liveSeg := Period{From: time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC), To: now}
		availMeter := NewMeter(liveSeg, false)
		burnMeter := NewBurnWindowMeterWithCap(now, false, 1)
		started := now.Add(-48 * time.Hour)
		availMeter.Track(svc, "CRITICAL", new(time.Date(2027, 4, 9, 23, 40, 0, 0, time.UTC)), nil)
		burnMeter.Track(svc, "CRITICAL", new(time.Date(2027, 4, 9, 23, 40, 0, 0, time.UTC)), nil)

		events := []domain.StateHistoryEntry{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: started},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 23, 40, 0, 0, time.UTC)},
		}
		for i := range events {
			availMeter.Observe(&events[i])
			burnMeter.Observe(&events[i])
		}

		avail := availMeter.Report()
		if len(avail) != 1 || avail[0].TotalSeconds != 600 || avail[0].AvailabilityPct != 0 {
			t.Fatalf("today's 10m live segment should be 100%% down (600s), got %+v", avail)
		}

		win := burnMeter.Report()[svc]
		if win.W1h.UnplannedDowntimeSeconds != 1800 || win.W6h.UnplannedDowntimeSeconds != 1800 || win.W24h.UnplannedDowntimeSeconds != 1800 {
			t.Fatalf("expected 1800s unplanned across all 3 windows, got %+v", win)
		}
		summary := ComputeBurnRate(99.5, 30*86400, 1800, win, now)
		if summary.Status != BurnRateStatusFastBurn {
			t.Fatalf("expected fast_burn for fresh 23:40..00:10 outage, got %q (%+v)", summary.Status, summary)
		}
		if summary.BurnRate1h != 100 || summary.BurnRate6h != 16.67 || summary.BurnRate24h != 4.17 {
			t.Errorf("unexpected burn rates: 1h=%v 6h=%v 24h=%v", summary.BurnRate1h, summary.BurnRate6h, summary.BurnRate24h)
		}
	})

	t.Run("exact_utc_midnight_measures_raw_24h_without_rollup_proration", func(t *testing.T) {
		midnight := time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC)
		m := NewBurnWindowMeterWithCap(midnight, false, 1)
		started := midnight.Add(-48 * time.Hour)
		m.Track(svc, "OK", &started, nil)
		// 2h outage yesterday 10:00-12:00 UTC -> 1h and 6h ending at 00:00 MUST be 0x!
		m.Observe(&domain.StateHistoryEntry{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: started})
		m.Observe(&domain.StateHistoryEntry{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 10, 0, 0, 0, time.UTC)})
		m.Observe(&domain.StateHistoryEntry{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 12, 0, 0, 0, time.UTC)})

		res := ComplianceResult{
			From: midnight.Add(-30 * 24 * time.Hour),
			To:   midnight,
			Items: []Compliance{{
				ObjectType:               svc.Type,
				HostName:                 svc.HostName,
				ServiceDesc:              svc.ServiceDesc,
				TargetPct:                99.5,
				KnownSeconds:             30 * 86400,
				UnplannedDowntimeSeconds: 7200,
			}},
		}
		AttachBurnRates(&res, m.Report(), nil, midnight)
		if res.Items[0].BurnRate == nil {
			t.Fatal("expected BurnRate populated at exact UTC midnight")
		}
		br := res.Items[0].BurnRate
		if br.Status != BurnRateStatusOK || br.BurnRate1h != 0 || br.BurnRate6h != 0 || br.BurnRate24h != 16.67 {
			t.Fatalf("unexpected midnight burn rate: %+v", br)
		}
	})
}

func TestComputeBurnRateInPeriod_BusinessHoursExhaustionForecast(t *testing.T) {
	// 09:00-17:00 Mon-Fri business hours (UTC).
	tpEval := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Monday:    {{StartMin: 9 * 60, EndMin: 17 * 60}},
				time.Tuesday:   {{StartMin: 9 * 60, EndMin: 17 * 60}},
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
				time.Thursday:  {{StartMin: 9 * 60, EndMin: 17 * 60}},
				time.Friday:    {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
		{
			Name:     "never",
			Weekdays: map[time.Weekday][]domain.TimeRange{},
		},
	})

	t.Run("friday_16_00_advances_across_weekend_into_monday_business_hours", func(t *testing.T) {
		// 2027-04-09 is Friday. At 16:00 UTC only 1h remains in Friday's 09:00-17:00 span.
		// Target 99.0% over 20 business days (576,000s in-period -> budget = 5,760s).
		// Unplanned = 3,564s -> remaining = 2,196s.
		// 6h in-period window [10:00..16:00] = 21,600s with 3,240s unplanned -> err6h = 0.15 (15.0x).
		// Active burn time to exhaustion = 2,196 / 0.15 = 14,640s = 4h 4m.
		// Naive 24x7 math would predict Friday 20:04 UTC (WRONG: outside workhours!).
		// In-period math: 1h Friday [16:00..17:00] + skip 64h weekend + 3h 4m Monday [09:00..12:04]
		// -> Monday 2027-04-12 12:04:00 UTC (68.07 wall-clock hours)!
		fri1600 := time.Date(2027, 4, 9, 16, 0, 0, 0, time.UTC)
		windows := BurnWindowMeasurements{
			W1h:  WindowMeasurement{KnownSeconds: 3600, UnplannedDowntimeSeconds: 540},   // 15x
			W6h:  WindowMeasurement{KnownSeconds: 21600, UnplannedDowntimeSeconds: 3240}, // 15x
			W24h: WindowMeasurement{KnownSeconds: 28800, UnplannedDowntimeSeconds: 3240},
		}

		got := ComputeBurnRateInPeriod(99.0, 20*8*3600, 3564, windows, tpEval, "workhours", fri1600)
		assertBurnRateFinite(t, got)
		if got.Status != BurnRateStatusFastBurn {
			t.Fatalf("Status = %q, want fast_burn", got.Status)
		}
		if got.EstimatedExhaustionAt == nil || got.HoursToExhaustion == nil {
			t.Fatalf("expected exhaustion forecast populated, got %+v", got)
		}
		wantETA := time.Date(2027, 4, 12, 12, 4, 0, 0, time.UTC) // Monday 12:04 UTC
		if !got.EstimatedExhaustionAt.Equal(wantETA) {
			t.Errorf("EstimatedExhaustionAt = %v (%s), want %v (Monday business hours)",
				got.EstimatedExhaustionAt, got.EstimatedExhaustionAt.Weekday(), wantETA)
		}
		if !tpEval.IsActive("workhours", *got.EstimatedExhaustionAt) {
			t.Errorf("EstimatedExhaustionAt %v is outside workhours!", got.EstimatedExhaustionAt)
		}
		if math.Abs(*got.HoursToExhaustion-68.07) > 0.02 {
			t.Errorf("HoursToExhaustion = %v, want 68.07 (4h4m active + 64h weekend)", *got.HoursToExhaustion)
		}
	})

	t.Run("saturday_off_hours_lands_in_monday_morning", func(t *testing.T) {
		sat1000 := time.Date(2027, 4, 10, 10, 0, 0, 0, time.UTC)
		// Remaining = 720s, err24h = 0.10 -> 7200s = 2h active -> Monday 09:00 + 2h = Monday 11:00 (49h away).
		windows := BurnWindowMeasurements{
			W1h:  WindowMeasurement{KnownSeconds: 0, UnplannedDowntimeSeconds: 0},
			W6h:  WindowMeasurement{KnownSeconds: 0, UnplannedDowntimeSeconds: 0},
			W24h: WindowMeasurement{KnownSeconds: 28800, UnplannedDowntimeSeconds: 2880},
		}
		got := ComputeBurnRateInPeriod(99.0, 20*8*3600, 5040, windows, tpEval, "workhours", sat1000)
		assertBurnRateFinite(t, got)
		wantETA := time.Date(2027, 4, 12, 11, 0, 0, 0, time.UTC)
		if got.EstimatedExhaustionAt == nil || !got.EstimatedExhaustionAt.Equal(wantETA) {
			t.Fatalf("EstimatedExhaustionAt = %v, want %v", got.EstimatedExhaustionAt, wantETA)
		}
		if got.HoursToExhaustion == nil || *got.HoursToExhaustion != 49 {
			t.Fatalf("HoursToExhaustion = %v, want 49", got.HoursToExhaustion)
		}
	})

	t.Run("empty_inactive_timeperiod_omits_forecast", func(t *testing.T) {
		fri1600 := time.Date(2027, 4, 9, 16, 0, 0, 0, time.UTC)
		windows := BurnWindowMeasurements{
			W6h: WindowMeasurement{KnownSeconds: 21600, UnplannedDowntimeSeconds: 3240},
		}
		got := ComputeBurnRateInPeriod(99.0, 20*8*3600, 3564, windows, tpEval, "never", fri1600)
		assertBurnRateFinite(t, got)
		if got.EstimatedExhaustionAt != nil || got.HoursToExhaustion != nil {
			t.Fatalf("expected nil forecast for never-active timeperiod, got %+v", got)
		}
	})

	t.Run("attach_burn_rates_uses_item_timeperiod", func(t *testing.T) {
		fri1600 := time.Date(2027, 4, 9, 16, 0, 0, 0, time.UTC)
		svc := Object{Type: domain.ObjectService, HostName: "erp-01", ServiceDesc: "Orders"}
		res := ComplianceResult{
			From: fri1600.Add(-30 * 24 * time.Hour),
			To:   fri1600,
			Items: []Compliance{{
				ObjectType:               svc.Type,
				HostName:                 svc.HostName,
				ServiceDesc:              svc.ServiceDesc,
				TargetPct:                99.0,
				KnownSeconds:             20 * 8 * 3600,
				UnplannedDowntimeSeconds: 3564,
				Period:                   "workhours",
			}},
		}
		meas := map[Object]BurnWindowMeasurements{
			svc: {
				W1h:  WindowMeasurement{KnownSeconds: 3600, UnplannedDowntimeSeconds: 540},
				W6h:  WindowMeasurement{KnownSeconds: 21600, UnplannedDowntimeSeconds: 3240},
				W24h: WindowMeasurement{KnownSeconds: 28800, UnplannedDowntimeSeconds: 3240},
			},
		}
		AttachBurnRates(&res, meas, tpEval, fri1600)
		br := res.Items[0].BurnRate
		if br == nil || br.EstimatedExhaustionAt == nil {
			t.Fatalf("expected BurnRate with ETA, got %+v", br)
		}
		wantETA := time.Date(2027, 4, 12, 12, 4, 0, 0, time.UTC)
		if !br.EstimatedExhaustionAt.Equal(wantETA) {
			t.Errorf("AttachBurnRates ETA = %v, want %v", br.EstimatedExhaustionAt, wantETA)
		}
	})
}

func TestBurnWindowMeter_SinglePassParityAndLowAllocations(t *testing.T) {
	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)

	t.Run("exact_parity_with_three_independent_meters", func(t *testing.T) {
		svc := Object{Type: domain.ObjectService, HostName: "api-01", ServiceDesc: "Orders"}
		host := Object{Type: domain.ObjectHost, HostName: "edge-01"}

		// Downtime straddling start1h and another inside 6h.
		svcDTs := []domain.Downtime{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, Fixed: true, StartTime: now.Add(-70 * time.Minute), EndTime: now.Add(-50 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, Fixed: true, StartTime: now.Add(-7 * time.Hour), EndTime: now.Add(-5*time.Hour - 30*time.Minute)},
		}
		events := []domain.StateHistoryEntry{
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: started},
			{ObjectType: host.Type, HostName: host.HostName, State: "UP", StateType: domain.StateHard, OccurredAt: started},
			// Outage crossing start6h boundary (now-6h30m .. now-5h15m) partially covered by downtime.
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-390 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-315 * time.Minute)},
			// Outage crossing start1h boundary (now-80m .. now-40m) partially covered by downtime.
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "WARNING", StateType: domain.StateHard, OccurredAt: now.Add(-80 * time.Minute)},
			{ObjectType: svc.Type, HostName: svc.HostName, ServiceDesc: svc.ServiceDesc, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-40 * time.Minute)},
			// Host outage inside last 1h.
			{ObjectType: host.Type, HostName: host.HostName, State: "DOWN", StateType: domain.StateHard, OccurredAt: now.Add(-15 * time.Minute)},
			{ObjectType: host.Type, HostName: host.HostName, State: "UP", StateType: domain.StateHard, OccurredAt: now.Add(-5 * time.Minute)},
		}

		// Reference: 3 separate Meters.
		m1 := NewMeter(Period{From: now.Add(-time.Hour), To: now}, false)
		m6 := NewMeter(Period{From: now.Add(-6 * time.Hour), To: now}, false)
		m24 := NewMeter(Period{From: now.Add(-24 * time.Hour), To: now}, false)
		for _, m := range []*Meter{m1, m6, m24} {
			m.Track(svc, "OK", &started, svcDTs)
			m.Track(host, "UP", &started, nil)
		}
		// Single-pass BurnWindowMeter.
		bm := NewBurnWindowMeterWithCap(now, false, 2)
		bm.Track(svc, "OK", &started, svcDTs)
		bm.Track(host, "UP", &started, nil)

		for i := range events {
			m1.Observe(&events[i])
			m6.Observe(&events[i])
			m24.Observe(&events[i])
			bm.Observe(&events[i])
		}

		got := bm.Report()
		toMeas := func(a Availability) WindowMeasurement {
			known := max(0, a.TotalSeconds-a.IndeterminateSecs)
			okState := stateNames(a.ObjectType)[0]
			avail := min(known, a.StateSeconds[okState]+a.ScheduledDowntimeSecs)
			return WindowMeasurement{KnownSeconds: known, UnplannedDowntimeSeconds: max(0, known-avail)}
		}
		refMap := func(rep []Availability) map[Object]WindowMeasurement {
			out := make(map[Object]WindowMeasurement, len(rep))
			for _, a := range rep {
				out[Object{Type: a.ObjectType, HostName: a.HostName, ServiceDesc: a.ServiceDesc}] = toMeas(a)
			}
			return out
		}
		r1, r6, r24 := refMap(m1.Report()), refMap(m6.Report()), refMap(m24.Report())

		for _, obj := range []Object{svc, host} {
			want := BurnWindowMeasurements{W1h: r1[obj], W6h: r6[obj], W24h: r24[obj]}
			if got[obj] != want {
				t.Errorf("%+v single-pass = %+v, want %+v", obj, got[obj], want)
			}
		}
	})

	t.Run("bounded_allocations_at_1000_objects", func(t *testing.T) {
		const nObjs = 1000
		objs := make([]Object, nObjs)
		events := make([]domain.StateHistoryEntry, 0, nObjs*3)
		for i := range nObjs {
			h := "host-" + string(rune('a'+(i/26)%26)) + string(rune('a'+i%26))
			s := "svc-" + string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
			objs[i] = Object{Type: domain.ObjectService, HostName: h, ServiceDesc: s}
			events = append(events,
				domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: h, ServiceDesc: s, State: "OK", StateType: domain.StateHard, OccurredAt: started},
				domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: h, ServiceDesc: s, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-2 * time.Hour)},
				domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: h, ServiceDesc: s, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-115 * time.Minute)},
			)
		}

		// Single-pass BurnWindowMeter with capacity pre-sizing should allocate O(1)
		// containers instead of O(10*N) per-object maps/timelines!
		allocs := testing.AllocsPerRun(5, func() {
			bm := NewBurnWindowMeterWithCap(now, false, nObjs)
			for i := range objs {
				bm.Track(objs[i], "OK", &started, nil)
			}
			for i := range events {
				bm.Observe(&events[i])
			}
			rep := bm.Report()
			if len(rep) != nObjs {
				t.Fatalf("Report len = %d, want %d", len(rep), nObjs)
			}
		})
		// Previous 3-4 Meter design performed ~16,000+ allocs for 1,000 objects.
		// Single-pass compact meter should use < 200 total allocs (< 0.2 allocs/object)!
		if allocs > 200 {
			t.Fatalf("BurnWindowMeter allocated %.0f times for %d objects (want <= 200)", allocs, nObjs)
		}
	})
}

func BenchmarkBurnWindowMeter_SinglePass(b *testing.B) {
	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)
	const nObjs = 2000
	objs := make([]Object, nObjs)
	events := make([]domain.StateHistoryEntry, 0, nObjs*3)
	for i := range nObjs {
		h := "host-" + string(rune('a'+(i/26)%26)) + string(rune('a'+i%26))
		s := "svc-" + string(rune('0'+(i/1000)%10)) + string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		objs[i] = Object{Type: domain.ObjectService, HostName: h, ServiceDesc: s}
		events = append(events,
			domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: h, ServiceDesc: s, State: "OK", StateType: domain.StateHard, OccurredAt: started},
			domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: h, ServiceDesc: s, State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-2 * time.Hour)},
			domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: h, ServiceDesc: s, State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-115 * time.Minute)},
		)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		bm := NewBurnWindowMeterWithCap(now, false, nObjs)
		for i := range objs {
			bm.Track(objs[i], "OK", &started, nil)
		}
		for i := range events {
			bm.Observe(&events[i])
		}
		_ = bm.Report()
	}
}

func TestFormatPassiveCheck_WithBurnRate(t *testing.T) {
	defaultTgt := ConfiguredTarget{ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "API", Window: "30d"}
	optInTgt := ConfiguredTarget{ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "API", Window: "30d", BurnRateAlert: true}
	base := Compliance{
		Status:                      ComplianceMet,
		ActualPct:                   99.96,
		TargetPct:                   99.9,
		WarningThresholdPct:         100,
		DowntimeBudgetRemainingSecs: 1800,
		UnplannedDowntimeSeconds:    792,
	}

	t.Run("default_off_fast_burn_stays_ok_with_perfdata", func(t *testing.T) {
		c := base
		c.BurnRate = &BurnRateSummary{
			Status:      BurnRateStatusFastBurn,
			BurnRate1h:  18.5,
			BurnRate6h:  15.2,
			BurnRate24h: 4.1,
		}
		code, out, perf := FormatPassiveCheck(defaultTgt, c)
		if code != 0 || !strings.HasPrefix(out, "SLA OK") {
			t.Fatalf("default BurnRateAlert=false must NOT escalate Met SLA on fast_burn, got code=%d out=%q", code, out)
		}
		if !strings.Contains(perf, "burn_rate_1h=18.50;6.0;14.4;0") || !strings.Contains(perf, "burn_rate_6h=15.20;6.0;14.4;0") || !strings.Contains(perf, "burn_rate_24h=4.10;6.0;;0") {
			t.Errorf("expected burn_rate perfdata even when escalation is off, got %q", perf)
		}
	})

	t.Run("default_off_slow_burn_stays_ok_with_perfdata", func(t *testing.T) {
		c := base
		c.BurnRate = &BurnRateSummary{
			Status:      BurnRateStatusSlowBurn,
			BurnRate1h:  2.0,
			BurnRate6h:  7.5,
			BurnRate24h: 6.2,
		}
		code, out, perf := FormatPassiveCheck(defaultTgt, c)
		if code != 0 || !strings.HasPrefix(out, "SLA OK") {
			t.Fatalf("default BurnRateAlert=false must NOT escalate Met SLA on slow_burn, got code=%d out=%q", code, out)
		}
		if !strings.Contains(perf, "burn_rate_24h=6.20;6.0;;0") {
			t.Errorf("expected burn_rate perfdata, got %q", perf)
		}
	})

	t.Run("opt_in_fast_burn_escalates_met_to_critical", func(t *testing.T) {
		c := base
		c.BurnRate = &BurnRateSummary{
			Status:      BurnRateStatusFastBurn,
			BurnRate1h:  18.5,
			BurnRate6h:  15.2,
			BurnRate24h: 4.1,
		}
		code, out, perf := FormatPassiveCheck(optInTgt, c)
		if code != 2 || !strings.HasPrefix(out, "SLA CRITICAL") {
			t.Fatalf("opt-in fast_burn should escalate to exitCode 2 CRITICAL, got code=%d out=%q", code, out)
		}
		if !strings.Contains(out, "[burn: fast_burn") {
			t.Errorf("expected burn annotation in output, got %q", out)
		}
		if !strings.Contains(perf, "burn_rate_1h=18.50;6.0;14.4;0") || !strings.Contains(perf, "burn_rate_6h=15.20;6.0;14.4;0") {
			t.Errorf("expected burn_rate perfdata metrics, got %q", perf)
		}
	})

	t.Run("opt_in_slow_burn_escalates_met_to_warning", func(t *testing.T) {
		c := base
		c.BurnRate = &BurnRateSummary{
			Status:      BurnRateStatusSlowBurn,
			BurnRate1h:  2.0,
			BurnRate6h:  7.5,
			BurnRate24h: 6.2,
		}
		code, out, perf := FormatPassiveCheck(optInTgt, c)
		if code != 1 || !strings.HasPrefix(out, "SLA WARNING") {
			t.Fatalf("opt-in slow_burn should escalate to exitCode 1 WARNING, got code=%d out=%q", code, out)
		}
		if !strings.Contains(out, "[burn: slow_burn") || !strings.Contains(perf, "burn_rate_24h=6.20;6.0;;0") {
			t.Errorf("unexpected slow_burn output/perf: out=%q perf=%q", out, perf)
		}
	})

	t.Run("ok_burn_preserves_exit_code_and_appends_perfdata", func(t *testing.T) {
		c := base
		c.BurnRate = &BurnRateSummary{Status: BurnRateStatusOK}
		code, out, perf := FormatPassiveCheck(optInTgt, c)
		if code != 0 || !strings.HasPrefix(out, "SLA OK") || strings.Contains(out, "[burn:") {
			t.Fatalf("unexpected ok burn check: code=%d out=%q", code, out)
		}
		if !strings.Contains(perf, "burn_rate_1h=0.00;6.0;14.4;0") {
			t.Errorf("expected burn_rate perfdata metrics, got %q", perf)
		}
	})
}
