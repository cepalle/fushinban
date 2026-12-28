// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

func TestServiceFSM_SoftHardRecoveryAndSuppression(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	cfg := domain.Service{
		HostName:             "web-01",
		Description:          "HTTP",
		MaxCheckAttempts:     3,
		NotificationsEnabled: true,
		NotificationInterval: 10 * time.Minute,
		NotificationOptions:  []string{"w", "c", "r"},
	}
	st := &domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "HTTP",
		State:                domain.ServicePending,
		LastHardState:        domain.ServicePending,
		MaxAttempts:          3,
		NotificationsEnabled: true,
	}

	// Initial OK -> HARD OK
	tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "OK", CheckTime: base}, nil, EvalContext{Now: base})
	if st.State != domain.ServiceOK || st.StateType != domain.StateHard || len(tr.Notifications) != 0 {
		t.Fatalf("expected HARD OK with no notif, got state=%s type=%s notifs=%d", st.State, st.StateType, len(tr.Notifications))
	}

	// Attempt 1 CRITICAL -> SOFT, no notif
	t1 := base.Add(time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "500", CheckTime: t1}, nil, EvalContext{Now: t1})
	if st.State != domain.ServiceCritical || st.StateType != domain.StateSoft || st.Attempt != 1 || len(tr.Notifications) != 0 {
		t.Fatalf("expected SOFT 1/3 no notif, got state=%s type=%s att=%d notifs=%d", st.State, st.StateType, st.Attempt, len(tr.Notifications))
	}

	// Attempt 2 CRITICAL -> SOFT 2/3
	t2 := base.Add(2 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "500", CheckTime: t2}, nil, EvalContext{Now: t2})
	if st.StateType != domain.StateSoft || st.Attempt != 2 || len(tr.Notifications) != 0 {
		t.Fatalf("expected SOFT 2/3 no notif, got type=%s att=%d", st.StateType, st.Attempt)
	}

	// Attempt 3 CRITICAL -> HARD 3/3 + PROBLEM notification
	t3 := base.Add(3 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "500", CheckTime: t3}, nil, EvalContext{Now: t3})
	if st.StateType != domain.StateHard || st.Attempt != 3 || len(tr.Notifications) != 1 || tr.Notifications[0].Type != "PROBLEM" {
		t.Fatalf("expected HARD 3/3 PROBLEM notif, got type=%s notifs=%+v", st.StateType, tr.Notifications)
	}

	// Recovery -> HARD OK + RECOVERY notification
	t4 := base.Add(4 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "200", CheckTime: t4}, nil, EvalContext{Now: t4})
	if st.State != domain.ServiceOK || st.StateType != domain.StateHard || len(tr.Notifications) != 1 || tr.Notifications[0].Type != "RECOVERY" {
		t.Fatalf("expected RECOVERY notif, got state=%s notifs=%+v", st.State, tr.Notifications)
	}
}

func TestServiceFSM_FlappingAndImpactSuppression(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	cfg := domain.Service{
		HostName:             "api-01",
		Description:          "Latency",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		FlapDetectionEnabled: true,
		LowFlapThreshold:     5,
		HighFlapThreshold:    20,
	}
	st := &domain.ServiceStatus{
		HostName:             "api-01",
		Description:          "Latency",
		State:                domain.ServiceOK,
		StateType:            domain.StateHard,
		LastHardState:        domain.ServiceOK,
		NotificationsEnabled: true,
	}

	var sawFlapStart bool
	for i := 0; i < 10; i++ {
		code := 2
		if i%2 == 0 {
			code = 0
		}
		tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: code, Output: "osc", CheckTime: base.Add(time.Duration(i) * time.Minute)}, nil, EvalContext{Now: base.Add(time.Duration(i) * time.Minute)})
		for _, n := range tr.Notifications {
			if n.Type == "FLAPPING_START" {
				sawFlapStart = true
			}
		}
	}
	if !sawFlapStart || !st.Flapping {
		t.Fatalf("expected flapping detection to trigger (saw=%v flapping=%v pct=%.2f)", sawFlapStart, st.Flapping, st.PercentStateChange)
	}

	// Impact suppression check
	st2 := &domain.ServiceStatus{
		HostName: "child", Description: "HTTP",
		State: domain.ServiceOK, StateType: domain.StateHard, LastHardState: domain.ServiceOK,
		NotificationsEnabled: true, IsImpact: true, IsProblem: false,
	}
	tr := EvaluateServiceCheck(st2, domain.Service{
		HostName: "child", Description: "HTTP", MaxCheckAttempts: 1, NotificationsEnabled: true,
	}, domain.CheckResult{ExitCode: 2, Output: "down", CheckTime: base}, nil, EvalContext{Now: base, SuppressImpactAlerts: true})
	if len(tr.Notifications) != 0 {
		t.Fatalf("expected impact alert to be suppressed, got %+v", tr.Notifications)
	}
}

func TestServiceFSM_EventHandlerTransitions(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	cfg := domain.Service{
		HostName:             "web-01",
		Description:          "Nginx",
		MaxCheckAttempts:     3,
		EventHandler:         "restart_nginx!$SERVICESTATE$!$SERVICESTATETYPE$",
		EventHandlerEnabled:  true,
		NotificationsEnabled: true,
	}
	st := &domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "Nginx",
		State:                domain.ServicePending,
		LastHardState:        domain.ServicePending,
		MaxAttempts:          3,
		NotificationsEnabled: true,
	}

	// PENDING -> OK should NOT trigger event handler.
	tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "OK", CheckTime: base}, nil, EvalContext{Now: base})
	if tr.EventHandler != nil {
		t.Fatalf("expected no event handler on PENDING->OK, got %+v", tr.EventHandler)
	}

	// OK -> CRITICAL SOFT 1/3 triggers event handler.
	t1 := base.Add(time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "502 Bad Gateway", CheckTime: t1}, nil, EvalContext{Now: t1})
	if tr.EventHandler == nil {
		t.Fatal("expected event handler on SOFT 1/3")
	}
	if tr.EventHandler.ObjectType != domain.ObjectService || tr.EventHandler.HostName != "web-01" || tr.EventHandler.ServiceDesc != "Nginx" ||
		tr.EventHandler.State != "CRITICAL" || tr.EventHandler.StateType != domain.StateSoft || tr.EventHandler.Attempt != 1 ||
		tr.EventHandler.CommandSpec != cfg.EventHandler {
		t.Fatalf("unexpected SOFT 1/3 event handler: %+v", tr.EventHandler)
	}

	// SOFT 1/3 -> SOFT 2/3 triggers event handler.
	t2 := base.Add(2 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "502 Bad Gateway", CheckTime: t2}, nil, EvalContext{Now: t2})
	if tr.EventHandler == nil || tr.EventHandler.StateType != domain.StateSoft || tr.EventHandler.Attempt != 2 {
		t.Fatalf("expected SOFT 2/3 event handler, got %+v", tr.EventHandler)
	}

	// SOFT 2/3 -> HARD 3/3 triggers event handler.
	t3 := base.Add(3 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "502 Bad Gateway", CheckTime: t3}, nil, EvalContext{Now: t3})
	if tr.EventHandler == nil || tr.EventHandler.StateType != domain.StateHard || tr.EventHandler.Attempt != 3 {
		t.Fatalf("expected HARD 3/3 event handler, got %+v", tr.EventHandler)
	}

	// Steady HARD CRITICAL -> HARD CRITICAL should NOT re-trigger event handler.
	t4 := base.Add(4 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "502 Bad Gateway", CheckTime: t4}, nil, EvalContext{Now: t4})
	if tr.EventHandler != nil {
		t.Fatalf("expected no event handler on steady HARD CRITICAL, got %+v", tr.EventHandler)
	}

	// HARD CRITICAL -> HARD WARNING triggers event handler.
	t5 := base.Add(5 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, Output: "slow", CheckTime: t5}, nil, EvalContext{Now: t5})
	if tr.EventHandler == nil || tr.EventHandler.State != "WARNING" || tr.EventHandler.StateType != domain.StateHard {
		t.Fatalf("expected HARD WARNING event handler, got %+v", tr.EventHandler)
	}

	// HARD WARNING -> HARD OK (HARD recovery) triggers event handler.
	t6 := base.Add(6 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "200 OK", CheckTime: t6}, nil, EvalContext{Now: t6})
	if tr.EventHandler == nil || tr.EventHandler.State != "OK" || tr.EventHandler.StateType != domain.StateHard {
		t.Fatalf("expected HARD recovery event handler, got %+v", tr.EventHandler)
	}

	// SOFT recovery should NOT trigger event handler.
	t7 := base.Add(7 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "blip", CheckTime: t7}, nil, EvalContext{Now: t7})
	if tr.EventHandler == nil || tr.EventHandler.StateType != domain.StateSoft {
		t.Fatalf("expected SOFT event handler on blip, got %+v", tr.EventHandler)
	}
	t8 := base.Add(8 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "recovered", CheckTime: t8}, nil, EvalContext{Now: t8})
	if tr.EventHandler != nil {
		t.Fatalf("expected no event handler on SOFT recovery, got %+v", tr.EventHandler)
	}

	// Disabled event handler should never fire.
	cfgDisabled := cfg
	cfgDisabled.EventHandlerEnabled = false
	t9 := base.Add(9 * time.Minute)
	tr = EvaluateServiceCheck(st, cfgDisabled, domain.CheckResult{ExitCode: 2, Output: "down", CheckTime: t9}, nil, EvalContext{Now: t9})
	if tr.EventHandler != nil {
		t.Fatalf("expected no event handler when disabled, got %+v", tr.EventHandler)
	}
}

func TestServiceFSM_ResultAndBIModulations(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
		{
			Name: "nonworkhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {
					{StartMin: 0, EndMin: 9 * 60},
					{StartMin: 17 * 60, EndMin: 24 * 60},
				},
			},
		},
	})

	resultMods := []domain.ResultModulation{
		{
			Name:               "night_crit_to_warn",
			ExitCodesMatch:     []int{2},
			ExitCodeModulation: 1,
			ModulationPeriod:   "nonworkhours",
		},
	}
	biMods := []domain.BusinessImpactModulation{
		{
			Name:             "workhours_critical_bi",
			BusinessImpact:   domain.ImpactCritical,
			ModulationPeriod: "workhours",
		},
		{
			Name:             "night_low_bi",
			BusinessImpact:   domain.ImpactLow,
			ModulationPeriod: "nonworkhours",
		},
	}

	cfg := domain.Service{
		HostName:          "billing-01",
		Description:       "BatchJob",
		MaxCheckAttempts:  1,
		BusinessImpact:    domain.ImpactMedium,
		ResultModulations: []string{"night_crit_to_warn"},
		BIModulations:     []string{"workhours_critical_bi", "night_low_bi"},
	}
	st := &domain.ServiceStatus{
		HostName:       "billing-01",
		Description:    "BatchJob",
		State:          domain.ServiceOK,
		StateType:      domain.StateHard,
		LastHardState:  domain.ServiceOK,
		BusinessImpact: domain.ImpactMedium,
	}

	// Wednesday 22:00 UTC -> nonworkhours: CRITICAL(2) remapped to WARNING(1), BI set to Low(1), both modulations active.
	nightTime := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC) // 2026-07-01 is Wednesday
	EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "batch failed", CheckTime: nightTime}, nil, EvalContext{
		Now:               nightTime,
		Periods:           periods,
		ResultModulations: resultMods,
		BIModulations:     biMods,
	})
	if st.State != domain.ServiceWarning {
		t.Fatalf("expected CRITICAL->WARNING during nonworkhours, got %s", st.State)
	}
	if st.BusinessImpact != domain.ImpactLow {
		t.Fatalf("expected BI=Low(1) during nonworkhours, got %d", st.BusinessImpact)
	}
	if len(st.ActiveModulations) != 2 || st.ActiveModulations[0] != "night_crit_to_warn" || st.ActiveModulations[1] != "night_low_bi" {
		t.Fatalf("expected active modulations [night_crit_to_warn night_low_bi], got %v", st.ActiveModulations)
	}

	// Wednesday 11:00 UTC -> workhours: CRITICAL(2) stays CRITICAL, BI boosted to Critical(5).
	dayTime := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "batch failed", CheckTime: dayTime}, nil, EvalContext{
		Now:               dayTime,
		Periods:           periods,
		ResultModulations: resultMods,
		BIModulations:     biMods,
	})
	if st.State != domain.ServiceCritical {
		t.Fatalf("expected CRITICAL during workhours, got %s", st.State)
	}
	if st.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected BI=Critical(5) during workhours, got %d", st.BusinessImpact)
	}
	if len(st.ActiveModulations) != 1 || st.ActiveModulations[0] != "workhours_critical_bi" {
		t.Fatalf("expected active modulations [workhours_critical_bi], got %v", st.ActiveModulations)
	}

	// Thursday 11:00 UTC -> neither period active: BI reverts to cfg.BusinessImpact (Medium=2), ActiveModulations cleared.
	thursday := time.Date(2026, 7, 2, 11, 0, 0, 0, time.UTC)
	EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "OK", CheckTime: thursday}, nil, EvalContext{
		Now:               thursday,
		Periods:           periods,
		ResultModulations: resultMods,
		BIModulations:     biMods,
	})
	if st.State != domain.ServiceOK {
		t.Fatalf("expected OK, got %s", st.State)
	}
	if st.BusinessImpact != domain.ImpactMedium {
		t.Fatalf("expected BI to revert to Medium(2), got %d", st.BusinessImpact)
	}
	if len(st.ActiveModulations) != 0 {
		t.Fatalf("expected no active modulations, got %v", st.ActiveModulations)
	}
}

func TestHostFSM_EventHandlerAndModulations(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "maint",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 2 * 60, EndMin: 4 * 60}},
			},
		},
	})
	cfg := domain.Host{
		Name:                "edge-01",
		MaxCheckAttempts:    2,
		BusinessImpact:      domain.ImpactHigh,
		EventHandler:        "remediate_host",
		EventHandlerEnabled: true,
		ResultModulations:   []string{"ignore_maint"},
		BIModulations:       []string{"maint_minimal"},
	}
	st := &domain.HostStatus{
		Name:           "edge-01",
		State:          domain.HostUp,
		StateType:      domain.StateHard,
		LastHardState:  domain.HostUp,
		BusinessImpact: domain.ImpactHigh,
	}
	rm := []domain.ResultModulation{
		{Name: "ignore_maint", ExitCodesMatch: []int{1, 2}, ExitCodeModulation: 0, ModulationPeriod: "maint"},
	}
	bm := []domain.BusinessImpactModulation{
		{Name: "maint_minimal", BusinessImpact: domain.ImpactMinimal, ModulationPeriod: "maint"},
	}

	// Inside maint (03:00): DOWN(2) remapped to UP(0), BI=Minimal(0), no event handler fired.
	maintTime := time.Date(2026, 7, 1, 3, 0, 0, 0, time.UTC)
	tr := EvaluateHostCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "rebooting", CheckTime: maintTime}, nil, EvalContext{
		Now:               maintTime,
		Periods:           periods,
		ResultModulations: rm,
		BIModulations:     bm,
	})
	if st.State != domain.HostUp || st.BusinessImpact != domain.ImpactMinimal || tr.EventHandler != nil {
		t.Fatalf("unexpected state during maint: state=%s bi=%d eh=%+v", st.State, st.BusinessImpact, tr.EventHandler)
	}
	if len(st.ActiveModulations) != 2 {
		t.Fatalf("expected 2 active modulations, got %v", st.ActiveModulations)
	}

	// Outside maint (10:00): DOWN(2) triggers SOFT 1/2 event handler, BI reverts to High(3).
	normalTime := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	tr = EvaluateHostCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "packet loss 100%", CheckTime: normalTime}, nil, EvalContext{
		Now:               normalTime,
		Periods:           periods,
		ResultModulations: rm,
		BIModulations:     bm,
	})
	if st.State != domain.HostDown || st.StateType != domain.StateSoft || st.BusinessImpact != domain.ImpactHigh {
		t.Fatalf("unexpected state outside maint: state=%s type=%s bi=%d", st.State, st.StateType, st.BusinessImpact)
	}
	if tr.EventHandler == nil || tr.EventHandler.ObjectType != domain.ObjectHost || tr.EventHandler.HostName != "edge-01" || tr.EventHandler.State != "DOWN" {
		t.Fatalf("expected host SOFT event handler, got %+v", tr.EventHandler)
	}

	// Second failure -> HARD DOWN triggers event handler.
	t2 := normalTime.Add(time.Minute)
	tr = EvaluateHostCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "packet loss 100%", CheckTime: t2}, nil, EvalContext{
		Now:               t2,
		Periods:           periods,
		ResultModulations: rm,
		BIModulations:     bm,
	})
	if tr.EventHandler == nil || tr.EventHandler.StateType != domain.StateHard {
		t.Fatalf("expected host HARD event handler, got %+v", tr.EventHandler)
	}

	// Recovery -> HARD UP triggers recovery event handler.
	t3 := normalTime.Add(2 * time.Minute)
	tr = EvaluateHostCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "ping ok", CheckTime: t3}, nil, EvalContext{
		Now:               t3,
		Periods:           periods,
		ResultModulations: rm,
		BIModulations:     bm,
	})
	if tr.EventHandler == nil || tr.EventHandler.State != "UP" || tr.EventHandler.StateType != domain.StateHard {
		t.Fatalf("expected host HARD recovery event handler, got %+v", tr.EventHandler)
	}
}
