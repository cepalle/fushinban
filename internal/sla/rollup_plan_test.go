// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func utcDay(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func rollupFor(obj Object, tp string, day time.Time) DailyRollup {
	return DailyRollup{
		Day:              day,
		ObjectType:       obj.Type,
		HostName:         obj.HostName,
		ServiceDesc:      obj.ServiceDesc,
		TimePeriod:       tp,
		TotalSeconds:     86400,
		AvailableSeconds: 86400,
	}
}

// assertExactWindowPartition verifies that plan's segments and rollups (plus any
// in-window backfilled MissingRollupDays) partition [win.From, win.To) with zero
// gaps and zero overlaps.
func assertExactWindowPartition(t *testing.T, win Period, plan WindowPlan, includeBackfill bool) {
	t.Helper()
	var pieces []Period
	if plan.LeadSegment != nil {
		pieces = append(pieces, *plan.LeadSegment)
	}
	for _, r := range plan.CoveredRollups {
		pieces = append(pieces, Period{From: r.Day, To: r.Day.Add(24 * time.Hour)})
	}
	if includeBackfill {
		for _, d := range plan.MissingRollupDays {
			if !d.Before(plan.WindowFullStart) && d.Before(plan.WindowFullEnd) {
				pieces = append(pieces, Period{From: d, To: d.Add(24 * time.Hour)})
			}
		}
	}
	pieces = append(pieces, plan.GapSegments...)
	if plan.LiveSegment != nil {
		pieces = append(pieces, *plan.LiveSegment)
	}
	if !win.To.After(win.From) {
		if len(pieces) != 0 {
			t.Fatalf("empty/invalid window produced pieces: %+v", pieces)
		}
		return
	}
	slices.SortFunc(pieces, func(a, b Period) int {
		if c := a.From.Compare(b.From); c != 0 {
			return c
		}
		return a.To.Compare(b.To)
	})
	if len(pieces) == 0 {
		t.Fatalf("expected non-empty partition for %+v", win)
	}
	if !pieces[0].From.Equal(win.From.UTC()) {
		t.Fatalf("partition starts at %v, want %v (pieces=%+v)", pieces[0].From, win.From.UTC(), pieces)
	}
	for i := 0; i < len(pieces); i++ {
		if !pieces[i].To.After(pieces[i].From) {
			t.Fatalf("non-positive piece %+v", pieces[i])
		}
		if i > 0 && !pieces[i].From.Equal(pieces[i-1].To) {
			t.Fatalf("gap or overlap between %+v and %+v (all=%+v)", pieces[i-1], pieces[i], pieces)
		}
	}
	last := pieces[len(pieces)-1]
	if !last.To.Equal(win.To.UTC()) {
		t.Fatalf("partition ends at %v, want %v (pieces=%+v)", last.To, win.To.UTC(), pieces)
	}
}

func TestPlanWindowRollups(t *testing.T) {
	obj := Object{Type: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout"}
	otherObj := Object{Type: domain.ObjectService, HostName: "pay-02", ServiceDesc: "Checkout"}
	now := time.Date(2027, 3, 17, 14, 0, 0, 0, time.UTC)

	tests := []struct {
		name            string
		win             Period
		now             time.Time
		stored          []DailyRollup
		timePeriod      string
		includeBackfill bool
		wantCoveredDays []time.Time
		wantMissingDays []time.Time
		wantLead        *Period
		wantGaps        []Period
		wantLive        *Period
	}{
		{
			name:            "api_no_stored_rollups_full_live",
			win:             Period{From: time.Date(2027, 3, 10, 6, 0, 0, 0, time.UTC), To: now},
			now:             now,
			includeBackfill: false,
			wantLive:        &Period{From: time.Date(2027, 3, 10, 6, 0, 0, 0, time.UTC), To: now},
		},
		{
			name: "api_unsorted_duplicates_and_multiple_interior_gaps",
			win:  Period{From: time.Date(2027, 3, 10, 6, 0, 0, 0, time.UTC), To: now},
			now:  now,
			stored: []DailyRollup{
				rollupFor(obj, "workhours", utcDay(2027, 3, 15)),
				rollupFor(obj, "workhours", utcDay(2027, 3, 12)),
				rollupFor(obj, "workhours", utcDay(2027, 3, 12)), // duplicate
				rollupFor(otherObj, "workhours", utcDay(2027, 3, 13)),
				rollupFor(obj, "24x7", utcDay(2027, 3, 14)),      // wrong timeperiod
				rollupFor(obj, "workhours", utcDay(2027, 3, 17)), // today (incomplete) ignored
			},
			timePeriod:      "workhours",
			includeBackfill: false,
			wantCoveredDays: []time.Time{utcDay(2027, 3, 12), utcDay(2027, 3, 15)},
			wantLead:        &Period{From: time.Date(2027, 3, 10, 6, 0, 0, 0, time.UTC), To: utcDay(2027, 3, 12)},
			wantGaps:        []Period{{From: utcDay(2027, 3, 13), To: utcDay(2027, 3, 15)}},
			wantLive:        &Period{From: utcDay(2027, 3, 16), To: now},
		},
		{
			name: "api_two_separate_interior_gaps",
			win:  Period{From: utcDay(2027, 3, 10), To: utcDay(2027, 3, 16)},
			now:  now,
			stored: []DailyRollup{
				rollupFor(obj, "", utcDay(2027, 3, 15)),
				rollupFor(obj, "", utcDay(2027, 3, 13)),
				rollupFor(obj, "", utcDay(2027, 3, 10)),
			},
			includeBackfill: false,
			wantCoveredDays: []time.Time{utcDay(2027, 3, 10), utcDay(2027, 3, 13), utcDay(2027, 3, 15)},
			wantGaps: []Period{
				{From: utcDay(2027, 3, 11), To: utcDay(2027, 3, 13)},
				{From: utcDay(2027, 3, 14), To: utcDay(2027, 3, 15)},
			},
			wantLive: nil,
		},
		{
			name: "api_historical_fully_covered_no_lead_no_live",
			win:  Period{From: utcDay(2027, 3, 10), To: utcDay(2027, 3, 13)},
			now:  now,
			stored: []DailyRollup{
				rollupFor(obj, "", utcDay(2027, 3, 10)),
				rollupFor(obj, "", utcDay(2027, 3, 11)),
				rollupFor(obj, "", utcDay(2027, 3, 12)),
			},
			includeBackfill: false,
			wantCoveredDays: []time.Time{utcDay(2027, 3, 10), utcDay(2027, 3, 11), utcDay(2027, 3, 12)},
		},
		{
			name:            "api_24h_rolling_no_full_days",
			win:             Period{From: time.Date(2027, 3, 16, 14, 0, 0, 0, time.UTC), To: now},
			now:             now,
			stored:          []DailyRollup{rollupFor(obj, "", utcDay(2027, 3, 16))},
			includeBackfill: false,
			wantLive:        &Period{From: time.Date(2027, 3, 16, 14, 0, 0, 0, time.UTC), To: now},
		},
		{
			name:            "broker_24h_rolling_backfills_yesterday_and_splits_lead_live",
			win:             Period{From: time.Date(2027, 3, 16, 14, 0, 0, 0, time.UTC), To: now},
			now:             now,
			includeBackfill: true,
			wantMissingDays: []time.Time{utcDay(2027, 3, 16)},
			wantLead:        &Period{From: time.Date(2027, 3, 16, 14, 0, 0, 0, time.UTC), To: utcDay(2027, 3, 17)},
			wantLive:        &Period{From: utcDay(2027, 3, 17), To: now},
		},
		{
			name: "broker_5d_fills_interior_missing_day",
			win:  Period{From: time.Date(2027, 3, 12, 1, 0, 0, 0, time.UTC), To: time.Date(2027, 3, 17, 1, 0, 0, 0, time.UTC)},
			now:  time.Date(2027, 3, 17, 1, 0, 0, 0, time.UTC),
			stored: []DailyRollup{
				rollupFor(obj, "", utcDay(2027, 3, 16)),
				rollupFor(obj, "", utcDay(2027, 3, 15)),
				rollupFor(obj, "", utcDay(2027, 3, 13)),
			},
			includeBackfill: true,
			wantCoveredDays: []time.Time{utcDay(2027, 3, 13), utcDay(2027, 3, 15), utcDay(2027, 3, 16)},
			wantMissingDays: []time.Time{utcDay(2027, 3, 14)},
			wantLead:        &Period{From: time.Date(2027, 3, 12, 1, 0, 0, 0, time.UTC), To: utcDay(2027, 3, 13)},
			wantLive:        &Period{From: utcDay(2027, 3, 17), To: time.Date(2027, 3, 17, 1, 0, 0, 0, time.UTC)},
		},
		{
			name:            "broker_cold_start_5d_backfills_only_yesterday_and_leads_prior_days",
			win:             Period{From: time.Date(2027, 3, 12, 1, 0, 0, 0, time.UTC), To: time.Date(2027, 3, 17, 1, 0, 0, 0, time.UTC)},
			now:             time.Date(2027, 3, 17, 1, 0, 0, 0, time.UTC),
			includeBackfill: true,
			wantMissingDays: []time.Time{utcDay(2027, 3, 16)},
			wantLead:        &Period{From: time.Date(2027, 3, 12, 1, 0, 0, 0, time.UTC), To: utcDay(2027, 3, 16)},
			wantLive:        &Period{From: utcDay(2027, 3, 17), To: time.Date(2027, 3, 17, 1, 0, 0, 0, time.UTC)},
		},
		{
			name:            "broker_today_only_window_still_backfills_yesterday",
			win:             Period{From: time.Date(2027, 3, 17, 10, 0, 0, 0, time.UTC), To: now},
			now:             now,
			includeBackfill: true,
			wantMissingDays: []time.Time{utcDay(2027, 3, 16)},
			wantLive:        &Period{From: time.Date(2027, 3, 17, 10, 0, 0, 0, time.UTC), To: now},
		},
		{
			name:            "empty_window_returns_empty_plan",
			win:             Period{From: now, To: now},
			now:             now,
			includeBackfill: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan := PlanWindowRollups(tc.win, tc.now, tc.stored, obj, tc.timePeriod, tc.includeBackfill)

			gotCovered := make([]time.Time, len(plan.CoveredRollups))
			for i, r := range plan.CoveredRollups {
				gotCovered[i] = r.Day
			}
			if !slices.EqualFunc(gotCovered, tc.wantCoveredDays, time.Time.Equal) {
				t.Errorf("CoveredRollups days = %v, want %v", gotCovered, tc.wantCoveredDays)
			}
			if !slices.EqualFunc(plan.MissingRollupDays, tc.wantMissingDays, time.Time.Equal) {
				t.Errorf("MissingRollupDays = %v, want %v", plan.MissingRollupDays, tc.wantMissingDays)
			}
			if !equalPeriodPtr(plan.LeadSegment, tc.wantLead) {
				t.Errorf("LeadSegment = %+v, want %+v", plan.LeadSegment, tc.wantLead)
			}
			if !slices.EqualFunc(plan.GapSegments, tc.wantGaps, equalPeriod) {
				t.Errorf("GapSegments = %+v, want %+v", plan.GapSegments, tc.wantGaps)
			}
			if !equalPeriodPtr(plan.LiveSegment, tc.wantLive) {
				t.Errorf("LiveSegment = %+v, want %+v", plan.LiveSegment, tc.wantLive)
			}
			assertExactWindowPartition(t, tc.win, plan, tc.includeBackfill)
		})
	}
}

func equalPeriod(a, b Period) bool {
	return a.From.Equal(b.From) && a.To.Equal(b.To)
}

func equalPeriodPtr(a, b *Period) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return equalPeriod(*a, *b)
}

func TestMergeComplianceResults(t *testing.T) {
	from := utcDay(2027, 3, 1)
	to := utcDay(2027, 3, 15)

	empty := MergeComplianceResults(from, to, nil)
	if empty.Items == nil || empty.Alerts == nil || len(empty.Items) != 0 || len(empty.Alerts) != 0 || empty.Summary.Total != 0 {
		t.Fatalf("empty merge unexpected: %+v", empty)
	}

	parts := []ComplianceResult{
		{
			Items: []Compliance{
				{ObjectType: domain.ObjectHost, HostName: "web-02", Status: ComplianceMet, MarginPct: 0.5},
			},
		},
		{
			Items: []Compliance{
				{ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "API", Status: ComplianceWarning, MarginPct: 0.1},
				{ObjectType: domain.ObjectHost, HostName: "db-01", Status: ComplianceBreached, MarginPct: -0.2},
			},
			Alerts: []ComplianceAlert{
				{Severity: "warning", ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "API", MarginPct: 0.1},
				{Severity: "critical", ObjectType: domain.ObjectHost, HostName: "db-01", MarginPct: -0.2},
			},
		},
		{
			Items: []Compliance{
				{ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", Status: ComplianceBreached, MarginPct: -1.5},
			},
			Alerts: []ComplianceAlert{
				{Severity: "critical", ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", MarginPct: -1.5},
			},
		},
	}

	got := MergeComplianceResults(from, to, parts)
	if !got.From.Equal(from) || !got.To.Equal(to) {
		t.Fatalf("window = [%v, %v], want [%v, %v]", got.From, got.To, from, to)
	}
	wantSummary := ComplianceSummary{Total: 4, Met: 1, Warning: 1, Breached: 2}
	if got.Summary != wantSummary {
		t.Fatalf("Summary = %+v, want %+v", got.Summary, wantSummary)
	}

	wantOrder := []string{"pay-01/Checkout", "db-01/", "pay-01/API", "web-02/"}
	gotOrder := make([]string, len(got.Items))
	for i, it := range got.Items {
		gotOrder[i] = it.HostName + "/" + it.ServiceDesc
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("Items order = %v, want %v", gotOrder, wantOrder)
	}

	wantAlerts := []string{"critical:pay-01/Checkout", "critical:db-01/", "warning:pay-01/API"}
	gotAlerts := make([]string, len(got.Alerts))
	for i, al := range got.Alerts {
		gotAlerts[i] = al.Severity + ":" + al.HostName + "/" + al.ServiceDesc
	}
	if !slices.Equal(gotAlerts, wantAlerts) {
		t.Fatalf("Alerts order = %v, want %v", gotAlerts, wantAlerts)
	}
}

func TestFormatPassiveCheck(t *testing.T) {
	tests := []struct {
		name         string
		target       ConfiguredTarget
		comp         Compliance
		wantCode     int
		wantPrefix   string
		wantWindow   string
		wantPerfPart string
	}{
		{
			name:   "met_defaults_window_to_30d",
			target: ConfiguredTarget{HostName: "web-01"},
			comp: Compliance{
				Status:                      ComplianceMet,
				ActualPct:                   99.99,
				TargetPct:                   99.9,
				WarningThresholdPct:         100,
				DowntimeBudgetRemainingSecs: 2300,
				UnplannedDowntimeSeconds:    260,
			},
			wantCode:     0,
			wantPrefix:   "SLA OK - 99.99% availability vs 99.90% target (30d window, budget remaining: 2300s)",
			wantPerfPart: "availability=99.99%;100.00:;99.90:;0;100 budget_remaining=2300s;;; unplanned_downtime=260s;;;0",
		},
		{
			name:   "warning_uses_target_window",
			target: ConfiguredTarget{HostName: "pay-01", ServiceDesc: "API", Window: "7d"},
			comp: Compliance{
				Status:                      ComplianceWarning,
				ActualPct:                   99.60,
				TargetPct:                   99.5,
				WarningThresholdPct:         99.8,
				DowntimeBudgetRemainingSecs: 600,
				UnplannedDowntimeSeconds:    2400,
			},
			wantCode:     1,
			wantPrefix:   "SLA WARNING - 99.60% availability vs 99.50% target (7d window, budget remaining: 600s)",
			wantPerfPart: "availability=99.60%;99.80:;99.50:;0;100 budget_remaining=600s;;; unplanned_downtime=2400s;;;0",
		},
		{
			name:   "breached_critical",
			target: ConfiguredTarget{HostName: "pay-01", ServiceDesc: "Checkout", Window: "24h"},
			comp: Compliance{
				Status:                      ComplianceBreached,
				ActualPct:                   91.67,
				TargetPct:                   99.5,
				WarningThresholdPct:         99.8,
				DowntimeBudgetRemainingSecs: -6768,
				UnplannedDowntimeSeconds:    7200,
			},
			wantCode:     2,
			wantPrefix:   "SLA CRITICAL - 91.67% availability vs 99.50% target (24h window, budget remaining: -6768s)",
			wantPerfPart: "availability=91.67%;99.80:;99.50:;0;100 budget_remaining=-6768s;;; unplanned_downtime=7200s;;;0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out, perf := FormatPassiveCheck(tc.target, tc.comp)
			if code != tc.wantCode {
				t.Errorf("exitCode = %d, want %d", code, tc.wantCode)
			}
			if out != tc.wantPrefix {
				t.Errorf("output = %q, want %q", out, tc.wantPrefix)
			}
			if perf != tc.wantPerfPart {
				t.Errorf("perfdata = %q, want %q", perf, tc.wantPerfPart)
			}
		})
	}
}

func TestExtractConfiguredTargets(t *testing.T) {
	hosts := []domain.Host{
		{Name: "web-02", SLATarget: 99.9, SLAWarningMargin: 0.2, SLAWindow: "30d", SLAPeriod: "workhours", SLABurnRateAlert: true},
		{Name: "web-01", SLATarget: 0}, // no SLA
		{Name: "db-01", CustomVars: map[string]string{
			"_SLA_TARGET":       "99.95",
			"_SLA_WARNING":      "0.1",
			"_SLA_WINDOW":       "month",
			"_SLA_PERIOD":       "24x7",
			VarSLABurnRateAlert: "1",
		}},
	}
	services := []domain.Service{
		{HostName: "web-02", Description: "SLA", SLATarget: 99.9, CustomVars: map[string]string{VarSLAManaged: "1"}},
		{HostName: "web-02", Description: "SLA: HTTP", SLATarget: 99.9, CustomVars: map[string]string{strings.ToLower(VarSLAManaged): "1"}},
		{HostName: "web-02", Description: "HTTP", SLATarget: 99.5, SLAWindow: "7d"},
		{HostName: "web-01", Description: "SSH", SLATarget: 0},
	}

	got := ExtractConfiguredTargets(hosts, services, "_SLA_TARGET", "_SLA_WARNING", "_SLA_WINDOW", "_SLA_PERIOD", VarSLAManaged)
	if len(got) != 3 {
		t.Fatalf("len(targets) = %d, want 3: %+v", len(got), got)
	}
	// Deterministic order: db-01 (host), web-02 (host), web-02/HTTP (service).
	if got[0].HostName != "db-01" || got[0].TargetPct != 99.95 || got[0].WarningMargin != 0.1 || got[0].Window != "month" || got[0].Period != "24x7" || !got[0].BurnRateAlert {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1].HostName != "web-02" || got[1].ObjectType != domain.ObjectHost || got[1].Period != "workhours" || !got[1].BurnRateAlert {
		t.Errorf("got[1] = %+v", got[1])
	}
	if got[2].HostName != "web-02" || got[2].ServiceDesc != "HTTP" || got[2].ObjectType != domain.ObjectService || got[2].BurnRateAlert {
		t.Errorf("got[2] = %+v (expected default BurnRateAlert=false)", got[2])
	}

	m := TargetMap(got)
	if len(m) != 3 || m[Object{Type: domain.ObjectService, HostName: "web-02", ServiceDesc: "HTTP"}].TargetPct != 99.5 {
		t.Fatalf("TargetMap unexpected: %+v", m)
	}
}

func TestExecuteRollupPlan_StopsOnNilOrErrorSegment(t *testing.T) {
	obj := Object{Type: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout"}
	lead := Period{From: time.Date(2027, 3, 12, 12, 0, 0, 0, time.UTC), To: utcDay(2027, 3, 13)}
	gap := Period{From: utcDay(2027, 3, 14), To: utcDay(2027, 3, 15)}
	live := Period{From: utcDay(2027, 3, 16), To: time.Date(2027, 3, 16, 12, 0, 0, 0, time.UTC)}
	plan := WindowPlan{
		WindowFullStart: utcDay(2027, 3, 13),
		WindowFullEnd:   utcDay(2027, 3, 16),
		LeadSegment:     &lead,
		CoveredRollups:  []DailyRollup{rollupFor(obj, "", utcDay(2027, 3, 13)), rollupFor(obj, "", utcDay(2027, 3, 15))},
		GapSegments:     []Period{gap},
		LiveSegment:     &live,
	}

	okAvail := func(seg Period) *Availability {
		secs := seg.To.Sub(seg.From).Seconds()
		return &Availability{
			ObjectType:      obj.Type,
			HostName:        obj.HostName,
			ServiceDesc:     obj.ServiceDesc,
			TotalSeconds:    secs,
			StateSeconds:    map[string]float64{"OK": secs},
			AvailabilityPct: 100,
		}
	}

	for _, tc := range []struct {
		name    string
		missing Period
		retErr  error
	}{
		{"nil_lead_segment", lead, nil},
		{"err_lead_segment", lead, errors.New("lead store error")},
		{"nil_gap_segment", gap, nil},
		{"err_gap_segment", gap, errors.New("gap store error")},
		{"nil_live_segment", live, nil},
		{"err_live_segment", live, errors.New("live store error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			avail, _, err := ExecuteRollupPlan(obj, "", plan, func(seg Period) (*Availability, error) {
				if equalPeriod(seg, tc.missing) {
					return nil, tc.retErr
				}
				return okAvail(seg), nil
			})
			if tc.retErr != nil && !errors.Is(err, tc.retErr) {
				t.Fatalf("expected error %v, got %v", tc.retErr, err)
			}
			if tc.retErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if avail != nil {
				t.Fatalf("expected nil Availability when segment %v is missing/failed, got %+v", tc.missing, avail)
			}
		})
	}
}
