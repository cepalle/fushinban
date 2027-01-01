// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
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
	for i := range 10 {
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
		EventHandlerEnabled:  true,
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

	// SOFT recovery SHOULD trigger event handler.
	t7 := base.Add(7 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "blip", CheckTime: t7}, nil, EvalContext{Now: t7})
	if tr.EventHandler == nil || tr.EventHandler.StateType != domain.StateSoft {
		t.Fatalf("expected SOFT event handler on blip, got %+v", tr.EventHandler)
	}
	t8 := base.Add(8 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, Output: "recovered", CheckTime: t8}, nil, EvalContext{Now: t8})
	if tr.EventHandler == nil || tr.EventHandler.State != "OK" || tr.EventHandler.StateType != domain.StateHard {
		t.Fatalf("expected event handler on SOFT recovery, got %+v", tr.EventHandler)
	}

	// Mutable status.EventHandlerEnabled == false disables event handler even when cfg.EventHandlerEnabled is true.
	st.EventHandlerEnabled = false
	t9 := base.Add(9 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "down", CheckTime: t9}, nil, EvalContext{Now: t9})
	if tr.EventHandler != nil {
		t.Fatalf("expected no event handler when status.EventHandlerEnabled is false, got %+v", tr.EventHandler)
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
		Name:                "edge-01",
		State:               domain.HostUp,
		StateType:           domain.StateHard,
		LastHardState:       domain.HostUp,
		BusinessImpact:      domain.ImpactHigh,
		EventHandlerEnabled: true,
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

func TestFSM_EscalationContactGroupsResolution(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	cgs := map[string]*domain.ContactGroup{
		"tier2": {Name: "tier2", Members: []string{"bob", "carol"}},
		"execs": {Name: "execs", Members: []string{"carol", "dave"}},
	}

	// Host escalation resolving both Contacts and ContactGroups with dedup.
	hCfg := domain.Host{
		Name:                 "db-01",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		NotificationInterval: 10 * time.Minute,
	}
	hSt := &domain.HostStatus{
		Name:                 "db-01",
		State:                domain.HostUp,
		StateType:            domain.StateHard,
		LastHardState:        domain.HostUp,
		NotificationsEnabled: true,
	}
	hEscs := []domain.HostEscalation{
		{
			HostName:             "db-01",
			FirstNotification:    1,
			LastNotification:     2,
			NotificationInterval: 5 * time.Minute,
			Contacts:             []string{"alice"},
			ContactGroups:        []string{"tier2", "execs", "missing-group"},
		},
	}
	tr := EvaluateHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 2, Output: "DOWN", CheckTime: base}, hEscs, EvalContext{
		Now:           base,
		ContactGroups: cgs,
	})
	if len(tr.Notifications) != 1 || !tr.Notifications[0].UseEsc {
		t.Fatalf("expected escalated host notification, got %+v", tr.Notifications)
	}
	wantTargets := []string{"alice", "bob", "carol", "dave"}
	if len(tr.Notifications[0].Targets) != len(wantTargets) {
		t.Fatalf("host escalation targets = %v, want %v", tr.Notifications[0].Targets, wantTargets)
	}
	for i, w := range wantTargets {
		if tr.Notifications[0].Targets[i] != w {
			t.Fatalf("host escalation target[%d] = %q, want %q", i, tr.Notifications[0].Targets[i], w)
		}
	}

	// Service escalation resolving ContactGroups only (Contacts empty), and backward compat when ContactGroups map is nil.
	sCfg := domain.Service{
		HostName:             "db-01",
		Description:          "PG",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
	}
	sSt := &domain.ServiceStatus{
		HostName:             "db-01",
		Description:          "PG",
		State:                domain.ServiceOK,
		StateType:            domain.StateHard,
		LastHardState:        domain.ServiceOK,
		NotificationsEnabled: true,
	}
	sEscs := []domain.ServiceEscalation{
		{
			HostName:           "db-01",
			ServiceDescription: "PG",
			FirstNotification:  1,
			LastNotification:   0,
			ContactGroups:      []string{"tier2"},
		},
	}
	trSvc := EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "CRIT", CheckTime: base}, sEscs, EvalContext{
		Now:           base,
		ContactGroups: cgs,
	})
	if len(trSvc.Notifications) != 1 || !trSvc.Notifications[0].UseEsc || len(trSvc.Notifications[0].Targets) != 2 ||
		trSvc.Notifications[0].Targets[0] != "bob" || trSvc.Notifications[0].Targets[1] != "carol" {
		t.Fatalf("unexpected service escalation targets: %+v", trSvc.Notifications)
	}

	// Nil ContactGroups map must remain safe and backward-compatible.
	sSt2 := &domain.ServiceStatus{
		HostName: "db-01", Description: "PG", State: domain.ServiceOK, StateType: domain.StateHard,
		LastHardState: domain.ServiceOK, NotificationsEnabled: true,
	}
	trNil := EvaluateServiceCheck(sSt2, sCfg, domain.CheckResult{ExitCode: 2, Output: "CRIT", CheckTime: base}, sEscs, EvalContext{Now: base})
	if len(trNil.Notifications) != 1 || !trNil.Notifications[0].UseEsc || len(trNil.Notifications[0].Targets) != 0 {
		t.Fatalf("unexpected nil-ContactGroups escalation result: %+v", trNil.Notifications)
	}
}

func TestFSM_DependencySuppressionExecutionAndNotification(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
	})
	workTime := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)  // Wednesday 11:00
	nightTime := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC) // Wednesday 22:00

	hostStates := map[string]*domain.HostStatus{
		"router": {Name: "router", State: domain.HostDown},
		"switch": {Name: "switch", State: domain.HostUp},
		"web-01": {Name: "web-01", State: domain.HostUp, StateType: domain.StateHard, LastHardState: domain.HostUp, NotificationsEnabled: true},
	}
	svcStates := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "db-01", Description: "PG"}:    {HostName: "db-01", Description: "PG", State: domain.ServiceCritical},
		{HostName: "web-01", Description: "HTTP"}: {HostName: "web-01", Description: "HTTP", State: domain.ServiceOK, StateType: domain.StateHard, LastHardState: domain.ServiceOK, NotificationsEnabled: true},
	}

	ctx := EvalContext{
		Now:     workTime,
		Periods: periods,
		HostDependencies: []domain.HostDependency{
			{
				HostName:                    "router",
				DependentHostName:           "switch",
				ExecutionFailureCriteria:    []string{"d", "u"},
				NotificationFailureCriteria: []string{"d", "u"},
				DependencyPeriod:            "workhours",
			},
			{
				HostName:                    "switch",
				DependentHostName:           "web-01",
				ExecutionFailureCriteria:    []string{"d"},
				NotificationFailureCriteria: []string{"d"},
				DependencyPeriod:            "workhours",
				InheritsParent:              true,
			},
		},
		ServiceDependencies: []domain.ServiceDependency{
			{
				HostName:                    "db-01",
				ServiceDescription:          "PG",
				DependentHostName:           "web-01",
				DependentServiceDescription: "HTTP",
				ExecutionFailureCriteria:    []string{"c", "u"},
				NotificationFailureCriteria: []string{"c", "w"},
				DependencyPeriod:            "workhours",
			},
		},
		HostStates:    hostStates,
		ServiceStates: svcStates,
	}

	// During workhours: switch is suppressed by router=DOWN; web-01 is transitively suppressed via InheritsParent!
	if !ctx.IsExecutionSuppressed(domain.ObjectHost, "switch", "", workTime) {
		t.Fatal("expected switch execution suppressed when router is DOWN")
	}
	if !ctx.IsNotificationSuppressed(domain.ObjectHost, "web-01", "", workTime) {
		t.Fatal("expected web-01 notification transitively suppressed via InheritsParent")
	}
	// Outside workhours: dependency period is inactive -> NOT suppressed!
	if ctx.IsExecutionSuppressed(domain.ObjectHost, "switch", "", nightTime) {
		t.Fatal("expected switch NOT suppressed outside DependencyPeriod")
	}
	if ctx.IsNotificationSuppressed(domain.ObjectService, "web-01", "HTTP", nightTime) {
		t.Fatal("expected web-01/HTTP NOT suppressed outside DependencyPeriod")
	}

	// Integration into EvaluateServiceCheck: web-01/HTTP goes HARD CRITICAL during workhours -> notification suppressed!
	sCfg := domain.Service{
		HostName:             "web-01",
		Description:          "HTTP",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
	}
	trSuppressed := EvaluateServiceCheck(svcStates[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}], sCfg,
		domain.CheckResult{ExitCode: 2, Output: "500", CheckTime: workTime}, nil, ctx)
	if len(trSuppressed.Notifications) != 0 {
		t.Fatalf("expected service notification suppressed by ServiceDependency, got %+v", trSuppressed.Notifications)
	}

	// Integration into EvaluateHostCheck: web-01 goes HARD DOWN during workhours -> notification suppressed!
	hCfg := domain.Host{
		Name:                 "web-01",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
	}
	trHostSuppressed := EvaluateHostCheck(hostStates["web-01"], hCfg,
		domain.CheckResult{ExitCode: 2, Output: "DOWN", CheckTime: workTime}, nil, ctx)
	if len(trHostSuppressed.Notifications) != 0 {
		t.Fatalf("expected host notification suppressed by HostDependency, got %+v", trHostSuppressed.Notifications)
	}
}

func TestFSM_MixedTimebaseUsesCheckTimeNotCtxNow(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
	})
	workTime := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)  // active
	nightTime := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC) // inactive

	cfg := domain.Service{
		HostName:             "web-01",
		Description:          "HTTP",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		NotificationPeriod:   "workhours",
	}
	st := &domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "HTTP",
		State:                domain.ServiceOK,
		StateType:            domain.StateHard,
		LastHardState:        domain.ServiceOK,
		NotificationsEnabled: true,
	}
	escs := []domain.ServiceEscalation{
		{
			HostName:           "web-01",
			ServiceDescription: "HTTP",
			FirstNotification:  1,
			EscalationPeriod:   "workhours",
			Contacts:           []string{"oncall"},
		},
	}

	// ctx.Now is nightTime (inactive), but res.CheckTime is workTime (active).
	// Both notification_period and escalation_period MUST evaluate at res.CheckTime (workTime).
	tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "CRIT", CheckTime: workTime}, escs, EvalContext{
		Now:     nightTime,
		Periods: periods,
	})
	if len(tr.Notifications) != 1 || !tr.Notifications[0].UseEsc || len(tr.Notifications[0].Targets) != 1 || tr.Notifications[0].Targets[0] != "oncall" {
		t.Fatalf("expected notification & escalation to use CheckTime (workTime), got %+v", tr.Notifications)
	}
}

func TestFSM_ApplyModulationsDoesNotLeakGlobalModulations(t *testing.T) {
	now := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	globalRM := []domain.ResultModulation{
		{Name: "global-downgrade", ExitCodesMatch: []int{2}, ExitCodeModulation: 0},
	}
	globalBM := []domain.BusinessImpactModulation{
		{Name: "global-minimal", BusinessImpact: domain.ImpactMinimal},
	}

	// Service with NO allowed modulations must NEVER apply global modulations passed in EvalContext!
	cfg := domain.Service{
		HostName:         "web-01",
		Description:      "HTTP",
		MaxCheckAttempts: 1,
		BusinessImpact:   domain.ImpactCritical,
	}
	st := &domain.ServiceStatus{
		HostName:       "web-01",
		Description:    "HTTP",
		State:          domain.ServiceOK,
		StateType:      domain.StateHard,
		LastHardState:  domain.ServiceOK,
		BusinessImpact: domain.ImpactCritical,
	}
	EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "CRIT", CheckTime: now}, nil, EvalContext{
		Now:               now,
		ResultModulations: globalRM,
		BIModulations:     globalBM,
	})
	if st.State != domain.ServiceCritical {
		t.Fatalf("global ResultModulation leaked onto service with empty ResultModulations: state=%s", st.State)
	}
	if st.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("global BIModulation leaked onto service with empty BIModulations: bi=%d", st.BusinessImpact)
	}
	if len(st.ActiveModulations) != 0 {
		t.Fatalf("expected no active modulations, got %v", st.ActiveModulations)
	}
}

func TestOptionAllowed(t *testing.T) {
	if !OptionAllowed(nil, "c") {
		t.Fatal("empty opts should allow")
	}
	if OptionAllowed([]string{"n"}, "c") || OptionAllowed([]string{"none"}, "r") {
		t.Fatal("none should deny")
	}
	if !OptionAllowed([]string{"a"}, "w") || !OptionAllowed([]string{"ALL"}, "u") {
		t.Fatal("all should allow")
	}
	if !OptionAllowed([]string{"w", "c"}, "C") || OptionAllowed([]string{"w", "c"}, "u") {
		t.Fatal("explicit code matching failed")
	}
	// Denial tokens ("n"/"none") must take precedence across the entire slice.
	if OptionAllowed([]string{"w", "n"}, "w") || OptionAllowed([]string{"a", "none"}, "c") {
		t.Fatal("expected n/none anywhere in opts to deny all")
	}
}

func TestFSM_IndexedDepsAndInheritsParentWithEmptyOrNoneCriteria(t *testing.T) {
	now := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	hostStates := map[string]*domain.HostStatus{
		"router": {Name: "router", State: domain.HostDown},
		"switch": {Name: "switch", State: domain.HostUp},
		"leaf1":  {Name: "leaf1", State: domain.HostUp},
		"leaf2":  {Name: "leaf2", State: domain.HostUp},
	}
	hostDeps := []domain.HostDependency{
		{HostName: "router", DependentHostName: "switch", ExecutionFailureCriteria: []string{"d"}, NotificationFailureCriteria: []string{"d"}},
		// Empty criteria with InheritsParent must inherit suppression from switch -> router per Nagios semantics.
		{HostName: "switch", DependentHostName: "leaf1", InheritsParent: true},
		// Explicit ["n"] criteria disables suppression on this dependency and must NOT recurse into InheritsParent.
		{HostName: "switch", DependentHostName: "leaf2", ExecutionFailureCriteria: []string{"n"}, NotificationFailureCriteria: []string{"n"}, InheritsParent: true},
	}
	byDep := map[string][]domain.HostDependency{
		"switch": {hostDeps[0]},
		"leaf1":  {hostDeps[1]},
		"leaf2":  {hostDeps[2]},
	}
	ctx := EvalContext{
		Now:                 now,
		HostDepsByDependent: byDep,
		HostStates:          hostStates,
	}
	if !ctx.IsExecutionSuppressed(domain.ObjectHost, "leaf1", "", now) {
		t.Fatal("expected leaf1 suppressed via InheritsParent when criteria is empty")
	}
	if ctx.IsNotificationSuppressed(domain.ObjectHost, "leaf2", "", now) {
		t.Fatal("expected leaf2 NOT suppressed when criteria is explicitly [\"n\"]")
	}
	if ctx.IsExecutionSuppressed(domain.ObjectHost, "leaf2", "", now) {
		t.Fatal("expected leaf2 execution NOT suppressed when criteria is explicitly [\"n\"]")
	}
	if ctx.IsExecutionSuppressed(domain.ObjectHost, "router", "", now) {
		t.Fatal("expected router not suppressed")
	}

	svcStates := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "db", Description: "PG"}:      {HostName: "db", Description: "PG", State: domain.ServiceCritical},
		{HostName: "api", Description: "REST"}:   {HostName: "api", Description: "REST", State: domain.ServiceOK},
		{HostName: "web", Description: "UI"}:     {HostName: "web", Description: "UI", State: domain.ServiceOK},
		{HostName: "web", Description: "Static"}: {HostName: "web", Description: "Static", State: domain.ServiceOK},
	}
	svcDeps := []domain.ServiceDependency{
		{HostName: "db", ServiceDescription: "PG", DependentHostName: "api", DependentServiceDescription: "REST", ExecutionFailureCriteria: []string{"c"}},
		// Empty criteria with InheritsParent inherits parent suppression from api/REST -> db/PG.
		{HostName: "api", ServiceDescription: "REST", DependentHostName: "web", DependentServiceDescription: "UI", InheritsParent: true},
		// Explicit ["n"] criteria must NOT recurse into InheritsParent.
		{HostName: "api", ServiceDescription: "REST", DependentHostName: "web", DependentServiceDescription: "Static", ExecutionFailureCriteria: []string{"n"}, InheritsParent: true},
	}
	ctx.SvcDepsByDependent = map[domain.ServiceKey][]domain.ServiceDependency{
		{HostName: "api", Description: "REST"}:   {svcDeps[0]},
		{HostName: "web", Description: "UI"}:     {svcDeps[1]},
		{HostName: "web", Description: "Static"}: {svcDeps[2]},
	}
	ctx.ServiceStates = svcStates
	if !ctx.IsExecutionSuppressed(domain.ObjectService, "web", "UI", now) {
		t.Fatal("expected web/UI suppressed via indexed service deps and InheritsParent")
	}
	if ctx.IsExecutionSuppressed(domain.ObjectService, "web", "Static", now) {
		t.Fatal("expected web/Static NOT suppressed when ExecutionFailureCriteria is explicitly [\"n\"]")
	}
}

func TestFSM_TwoPhaseAPI_GhostRecovery_Escalations_AndHostSuppression(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	yesterday := base.Add(-24 * time.Hour)

	// 1. ApplyHostCheck does NOT mutate NotificationNumber or LastNotification.
	hCfg := domain.Host{
		Name:                 "child-01",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		NotificationOptions:  []string{"d", "r"}, // "u" and "f" excluded
		NotificationInterval: 10 * time.Minute,
	}
	hSt := &domain.HostStatus{
		Name:                 "child-01",
		State:                domain.HostUp,
		StateType:            domain.StateHard,
		LastHardState:        domain.HostUp,
		NotificationsEnabled: true,
		NotificationNumber:   0,
		LastNotification:     &yesterday, // stale timestamp from yesterday!
	}
	outcome := ApplyHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 2, Output: "down", CheckTime: base}, EvalContext{Now: base})
	if hSt.NotificationNumber != 0 || hSt.LastNotification == nil || !hSt.LastNotification.Equal(yesterday) {
		t.Fatalf("Phase 1 mutated NotificationNumber=%d or LastNotification=%v", hSt.NotificationNumber, hSt.LastNotification)
	}

	// Simulate graph.Analyze marking host UNREACHABLE + Impact before Phase 2.
	hSt.State = domain.HostUnreachable
	hSt.IsImpact = true
	hSt.IsProblem = false
	notifs := EvaluateHostNotifications(hSt, hCfg, outcome, nil, EvalContext{Now: base, SuppressImpactAlerts: true})
	if len(notifs) != 0 {
		t.Fatalf("expected UNREACHABLE/impact host alert suppressed, got %+v", notifs)
	}

	// Also ensure NotificationOptions without "u" suppresses UNREACHABLE even when SuppressImpactAlerts=false.
	notifs = EvaluateHostNotifications(hSt, hCfg, outcome, nil, EvalContext{Now: base})
	if len(notifs) != 0 {
		t.Fatalf("expected host alert without 'u' option suppressed, got %+v", notifs)
	}

	// Recovery after a suppressed incident (NotificationNumber==0, stale LastNotification!=nil) MUST NOT send ghost RECOVERY!
	recOutcome := ApplyHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 0, Output: "up", CheckTime: base.Add(time.Minute)}, EvalContext{Now: base.Add(time.Minute)})
	recNotifs := EvaluateHostNotifications(hSt, hCfg, recOutcome, nil, EvalContext{Now: base.Add(time.Minute)})
	if len(recNotifs) != 0 {
		t.Fatalf("expected NO ghost RECOVERY when NotificationNumber==0, got %+v", recNotifs)
	}

	// 2. Service alerts suppressed when parent host is DOWN/UNREACHABLE in ctx.HostStates.
	sCfg := domain.Service{
		HostName:             "app-01",
		Description:          "API",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		NotificationOptions:  []string{"w", "c", "r"},
		NotificationInterval: 10 * time.Minute,
	}
	sSt := &domain.ServiceStatus{
		HostName:             "app-01",
		Description:          "API",
		State:                domain.ServiceOK,
		StateType:            domain.StateHard,
		LastHardState:        domain.ServiceOK,
		NotificationsEnabled: true,
	}
	ctxHostDown := EvalContext{
		Now: base,
		HostStates: map[string]*domain.HostStatus{
			"app-01": {Name: "app-01", State: domain.HostDown},
		},
	}
	trSvc := EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "timeout", CheckTime: base}, nil, ctxHostDown)
	if len(trSvc.Notifications) != 0 {
		t.Fatalf("expected service alert suppressed while parent host is DOWN, got %+v", trSvc.Notifications)
	}

	// 3. Escalation notification_interval==0 stops re-notifying, and RECOVERY goes to escalated contacts when "r" allowed.
	escs := []domain.ServiceEscalation{
		{
			HostName:             "app-01",
			ServiceDescription:   "API",
			FirstNotification:    1,
			LastNotification:     0,
			NotificationInterval: 0, // notify once only
			EscalationOptions:    []string{"c", "r"},
			Contacts:             []string{"pagerduty"},
		},
	}
	sSt.State = domain.ServiceOK
	sSt.LastHardState = domain.ServiceOK
	ctxUp := EvalContext{
		Now:        base,
		HostStates: map[string]*domain.HostStatus{"app-01": {Name: "app-01", State: domain.HostUp}},
	}
	tr1 := EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "crit1", CheckTime: base}, escs, ctxUp)
	if len(tr1.Notifications) != 1 || !tr1.Notifications[0].UseEsc || len(tr1.Notifications[0].Targets) != 1 || tr1.Notifications[0].Targets[0] != "pagerduty" {
		t.Fatalf("expected escalated PROBLEM #1, got %+v", tr1.Notifications)
	}
	// 30 minutes later: interval==0 on matching escalation must stop re-notifying.
	tr2 := EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "crit2", CheckTime: base.Add(30 * time.Minute)}, escs, EvalContext{Now: base.Add(30 * time.Minute), HostStates: ctxUp.HostStates})
	if len(tr2.Notifications) != 0 {
		t.Fatalf("expected NO re-notification when escalation notification_interval==0, got %+v", tr2.Notifications)
	}
	// Recovery routes to escalated contacts because escalation_options includes "r".
	trRec := EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 0, Output: "ok", CheckTime: base.Add(31 * time.Minute)}, escs, EvalContext{Now: base.Add(31 * time.Minute), HostStates: ctxUp.HostStates})
	if len(trRec.Notifications) != 1 || trRec.Notifications[0].Type != domain.NotificationRecovery || !trRec.Notifications[0].UseEsc || len(trRec.Notifications[0].Targets) != 1 || trRec.Notifications[0].Targets[0] != "pagerduty" {
		t.Fatalf("expected escalated RECOVERY, got %+v", trRec.Notifications)
	}
	if sSt.NotificationNumber != 0 {
		t.Fatalf("expected NotificationNumber reset to 0 after recovery, got %d", sSt.NotificationNumber)
	}

	// 4. Flapping notification respects OptionAllowed(NotificationOptions, "f").
	fCfg := domain.Service{
		HostName: "flap", Description: "S", MaxCheckAttempts: 1,
		NotificationsEnabled: true, NotificationOptions: []string{"w", "c", "r"}, // no "f"
		FlapDetectionEnabled: true, LowFlapThreshold: 5, HighFlapThreshold: 20,
	}
	fSt := &domain.ServiceStatus{
		HostName: "flap", Description: "S", State: domain.ServiceOK, StateType: domain.StateHard,
		LastHardState: domain.ServiceOK, NotificationsEnabled: true,
	}
	for i := range 10 {
		code := 0
		if i%2 == 1 {
			code = 2
		}
		tr := EvaluateServiceCheck(fSt, fCfg, domain.CheckResult{ExitCode: code, CheckTime: base.Add(time.Duration(i) * time.Minute)}, nil, EvalContext{Now: base.Add(time.Duration(i) * time.Minute)})
		for _, n := range tr.Notifications {
			if n.Type == domain.NotificationFlappingStart || n.Type == domain.NotificationFlappingStop {
				t.Fatalf("expected flapping notification suppressed when 'f' disallowed, got %+v", n)
			}
		}
	}
	if !fSt.Flapping {
		t.Fatal("expected flapping state to still be detected even when 'f' notifications disabled")
	}
}

func TestFSM_FlapSoftExclusion_LowHighGuard_AckCleanup_AndDiamondDeps(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	// 1. Non-recovery SOFT checks excluded from flap history; low > high clamped safely.
	cfg := domain.Service{
		HostName: "s1", Description: "svc", MaxCheckAttempts: 3,
		FlapDetectionEnabled: true, LowFlapThreshold: 50, HighFlapThreshold: 20,
	}
	st := &domain.ServiceStatus{
		HostName: "s1", Description: "svc", State: domain.ServiceOK, StateType: domain.StateHard,
		LastHardState: domain.ServiceOK,
	}
	ApplyServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, CheckTime: base}, EvalContext{Now: base})
	if len(st.StateHistory) != 0 {
		t.Fatalf("expected non-recovery SOFT check excluded from flap history, got %v", st.StateHistory)
	}
	// Recovery from SOFT state clears ack AND enters flap history.
	st.Acknowledged = true
	out := ApplyServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, CheckTime: base.Add(time.Minute)}, EvalContext{Now: base.Add(time.Minute)})
	if !out.ClearAck || st.Acknowledged {
		t.Fatalf("expected SOFT-state ack cleared on recovery, clearAck=%v acked=%v", out.ClearAck, st.Acknowledged)
	}
	if len(st.StateHistory) != 1 {
		t.Fatalf("expected recovery included in flap history, got %v", st.StateHistory)
	}

	// Non-sticky ack cleared on WARNING -> CRITICAL; sticky ack preserved.
	st.State = domain.ServiceWarning
	st.StateType = domain.StateHard
	st.LastHardState = domain.ServiceWarning
	st.Acknowledged = true
	outSticky := ApplyServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, CheckTime: base.Add(2 * time.Minute)}, EvalContext{Now: base.Add(2 * time.Minute), AckSticky: true})
	if outSticky.ClearAck || !outSticky.ClearNonStickyAck || !st.Acknowledged {
		t.Fatalf("expected sticky ack preserved on W->C, got clearAck=%v clearNonSticky=%v acked=%v", outSticky.ClearAck, outSticky.ClearNonStickyAck, st.Acknowledged)
	}
	outNonSticky := ApplyServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, CheckTime: base.Add(3 * time.Minute)}, EvalContext{Now: base.Add(3 * time.Minute), AckSticky: false})
	if !outNonSticky.ClearAck || !outNonSticky.ClearNonStickyAck || st.Acknowledged {
		t.Fatalf("expected non-sticky ack cleared on C->W, got clearAck=%v clearNonSticky=%v acked=%v", outNonSticky.ClearAck, outNonSticky.ClearNonStickyAck, st.Acknowledged)
	}

	// 2. Weight formula uses transitions-1 (oldest=0.75, newest=1.25).
	var hist []int
	flapping := false
	var pct float64
	// The change is the last but one of the 20 transitions of the window: (0.75+0.5*18/19)/20 = 6.12%.
	updateFlapState(&hist, 0, &flapping, &pct, 5, 80)
	updateFlapState(&hist, 1, &flapping, &pct, 5, 80)
	updateFlapState(&hist, 1, &flapping, &pct, 5, 80)
	if pct < 6.11 || pct > 6.13 {
		t.Fatalf("expected 6.12%% with transitions-1 weights, got %.4f%%", pct)
	}

	// 3. Deep 30-level diamond DAG completes in O(V+E) instead of O(2^30).
	const layers = 30
	hostStates := make(map[string]*domain.HostStatus)
	byDep := make(map[string][]domain.HostDependency)
	hostStates["root"] = &domain.HostStatus{Name: "root", State: domain.HostUp}
	prev := []string{"root"}
	for l := range layers {
		cur := []string{
			"a" + string(rune('0'+l/10)) + string(rune('0'+l%10)),
			"b" + string(rune('0'+l/10)) + string(rune('0'+l%10)),
		}
		for _, c := range cur {
			hostStates[c] = &domain.HostStatus{Name: c, State: domain.HostUp}
			for _, p := range prev {
				byDep[c] = append(byDep[c], domain.HostDependency{
					HostName: p, DependentHostName: c,
					ExecutionFailureCriteria: []string{"d"},
					InheritsParent:           true,
				})
			}
		}
		prev = cur
	}
	hostStates["sink"] = &domain.HostStatus{Name: "sink", State: domain.HostUp}
	for _, p := range prev {
		byDep["sink"] = append(byDep["sink"], domain.HostDependency{
			HostName: p, DependentHostName: "sink",
			ExecutionFailureCriteria: []string{"d"},
			InheritsParent:           true,
		})
	}
	dctx := EvalContext{Now: base, HostDepsByDependent: byDep, HostStates: hostStates}
	if dctx.IsExecutionSuppressed(domain.ObjectHost, "sink", "", base) {
		t.Fatal("expected diamond sink not suppressed when root is UP")
	}
	hostStates["root"].State = domain.HostDown
	if !dctx.IsExecutionSuppressed(domain.ObjectHost, "sink", "", base) {
		t.Fatal("expected diamond sink suppressed when root is DOWN")
	}
}

func TestFSM_FlapDetectionOptions(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	// Host with flap_detection_options = [o, d]: UNREACHABLE is excluded.
	hCfg := domain.Host{
		Name:                 "h-flap",
		MaxCheckAttempts:     1,
		FlapDetectionEnabled: true,
		FlapDetectionOptions: []string{"o", "d"},
		LowFlapThreshold:     5,
		HighFlapThreshold:    20,
	}
	hSt := &domain.HostStatus{Name: "h-flap", State: domain.HostUp, StateType: domain.StateHard, LastHardState: domain.HostUp}
	ApplyHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 0, Output: "up", CheckTime: base}, EvalContext{Now: base})
	if len(hSt.StateHistory) != 1 {
		t.Fatalf("expected UP recorded in host flap history, got %v", hSt.StateHistory)
	}
	// Disabled via ["n"].
	hCfgNone := hCfg
	hCfgNone.FlapDetectionOptions = []string{"n"}
	ApplyHostCheck(hSt, hCfgNone, domain.CheckResult{ExitCode: 2, Output: "down", CheckTime: base.Add(time.Minute)}, EvalContext{Now: base.Add(time.Minute)})
	if len(hSt.StateHistory) != 1 {
		t.Fatalf("expected flap_detection_options=[n] to skip recording, got %v", hSt.StateHistory)
	}

	// Service with flap_detection_options = [o, c]: WARNING and UNKNOWN are excluded.
	sCfg := domain.Service{
		HostName:             "h1",
		Description:          "svc-flap",
		MaxCheckAttempts:     1,
		FlapDetectionEnabled: true,
		FlapDetectionOptions: []string{"o", "c"},
		LowFlapThreshold:     5,
		HighFlapThreshold:    20,
	}
	sSt := &domain.ServiceStatus{HostName: "h1", Description: "svc-flap", State: domain.ServiceOK, StateType: domain.StateHard, LastHardState: domain.ServiceOK}
	ApplyServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 1, Output: "warn", CheckTime: base}, EvalContext{Now: base})
	ApplyServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 3, Output: "unk", CheckTime: base.Add(time.Minute)}, EvalContext{Now: base.Add(time.Minute)})
	if len(sSt.StateHistory) != 0 {
		t.Fatalf("expected WARNING/UNKNOWN skipped for flap_detection_options=[o,c], got %v", sSt.StateHistory)
	}
	ApplyServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "crit", CheckTime: base.Add(2 * time.Minute)}, EvalContext{Now: base.Add(2 * time.Minute)})
	ApplyServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 0, Output: "ok", CheckTime: base.Add(3 * time.Minute)}, EvalContext{Now: base.Add(3 * time.Minute)})
	if len(sSt.StateHistory) != 2 {
		t.Fatalf("expected CRITICAL and OK recorded for flap_detection_options=[o,c], got %v", sSt.StateHistory)
	}
}

func TestFSM_StalkingOptions(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	// Host stalking on "o" and "d".
	hCfg := domain.Host{
		Name:                 "h-stalk",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		NotificationInterval: time.Hour,
		StalkingOptions:      []string{"o", "d"},
	}
	hSt := &domain.HostStatus{
		Name: "h-stalk", State: domain.HostDown, StateType: domain.StateHard,
		LastHardState: domain.HostDown, Output: "err-1", NotificationsEnabled: true,
		NotificationNumber: 1, LastNotification: &base,
	}
	// Same state + same output => no history entry, no notification.
	tr := EvaluateHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 2, Output: "err-1", CheckTime: base.Add(time.Minute)}, nil, EvalContext{Now: base.Add(time.Minute)})
	if tr.HistoryEntry != nil || len(tr.Notifications) != 0 {
		t.Fatalf("unchanged output must not stalk or notify: %+v", tr)
	}
	// Same state + changed output => history entry emitted, NO notification.
	tr = EvaluateHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 2, Output: "err-2", CheckTime: base.Add(2 * time.Minute)}, nil, EvalContext{Now: base.Add(2 * time.Minute)})
	if tr.HistoryEntry == nil || tr.HistoryEntry.Output != "err-2" || tr.HistoryEntry.State != "DOWN" || len(tr.Notifications) != 0 {
		t.Fatalf("expected stalking history entry without notification, got %+v", tr)
	}

	// Service stalking only on "c" (not "w" or "o").
	sCfg := domain.Service{
		HostName:             "h1",
		Description:          "svc-stalk",
		MaxCheckAttempts:     1,
		NotificationsEnabled: true,
		NotificationInterval: time.Hour,
		StalkingOptions:      []string{"c"},
	}
	sSt := &domain.ServiceStatus{
		HostName: "h1", Description: "svc-stalk", State: domain.ServiceWarning, StateType: domain.StateHard,
		LastHardState: domain.ServiceWarning, Output: "w-1", NotificationsEnabled: true,
		NotificationNumber: 1, LastNotification: &base,
	}
	// WARNING is NOT stalked => no history entry.
	tr = EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 1, Output: "w-2", CheckTime: base.Add(time.Minute)}, nil, EvalContext{Now: base.Add(time.Minute)})
	if tr.HistoryEntry != nil || len(tr.Notifications) != 0 {
		t.Fatalf("unstalked WARNING must not emit history entry: %+v", tr)
	}
	// Transition to CRITICAL emits normal transition history entry.
	tr = EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "c-1", CheckTime: base.Add(2 * time.Minute)}, nil, EvalContext{Now: base.Add(2 * time.Minute)})
	if tr.HistoryEntry == nil || tr.HistoryEntry.State != "CRITICAL" {
		t.Fatalf("expected transition history entry to CRITICAL, got %+v", tr)
	}
	// Stay CRITICAL with new output => stalked history entry emitted, NO notification.
	tr = EvaluateServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "c-2", CheckTime: base.Add(3 * time.Minute)}, nil, EvalContext{Now: base.Add(3 * time.Minute)})
	if tr.HistoryEntry == nil || tr.HistoryEntry.Output != "c-2" || tr.HistoryEntry.ServiceDesc != "svc-stalk" || len(tr.Notifications) != 0 {
		t.Fatalf("expected service stalking history entry without notification, got %+v", tr)
	}
	// Empty StalkingOptions does NOT stalk.
	sCfgNoStalk := sCfg
	sCfgNoStalk.StalkingOptions = nil
	tr = EvaluateServiceCheck(sSt, sCfgNoStalk, domain.CheckResult{ExitCode: 2, Output: "c-3", CheckTime: base.Add(4 * time.Minute)}, nil, EvalContext{Now: base.Add(4 * time.Minute)})
	if tr.HistoryEntry != nil {
		t.Fatalf("empty StalkingOptions must not stalk, got %+v", tr.HistoryEntry)
	}
}

func TestFSM_InitialStateHelpers(t *testing.T) {
	if s, ok := InitialHostState("o"); !ok || s != domain.HostUp {
		t.Fatalf("InitialHostState(o) = %v, %v", s, ok)
	}
	if s, ok := InitialHostState("D"); !ok || s != domain.HostDown {
		t.Fatalf("InitialHostState(D) = %v, %v", s, ok)
	}
	if s, ok := InitialHostState("u"); !ok || s != domain.HostUnreachable {
		t.Fatalf("InitialHostState(u) = %v, %v", s, ok)
	}
	if _, ok := InitialHostState("invalid"); ok {
		t.Fatal("expected invalid host initial_state rejected")
	}

	if s, ok := InitialServiceState("o"); !ok || s != domain.ServiceOK {
		t.Fatalf("InitialServiceState(o) = %v, %v", s, ok)
	}
	if s, ok := InitialServiceState("w"); !ok || s != domain.ServiceWarning {
		t.Fatalf("InitialServiceState(w) = %v, %v", s, ok)
	}
	if s, ok := InitialServiceState("C"); !ok || s != domain.ServiceCritical {
		t.Fatalf("InitialServiceState(C) = %v, %v", s, ok)
	}
	if s, ok := InitialServiceState("u"); !ok || s != domain.ServiceUnknown {
		t.Fatalf("InitialServiceState(u) = %v, %v", s, ok)
	}
	if _, ok := InitialServiceState(""); ok {
		t.Fatal("expected empty service initial_state rejected")
	}

	// ApplyInitialHostState updates PENDING only.
	hSt := &domain.HostStatus{Name: "h1", State: domain.HostPending, LastHardState: domain.HostPending}
	hCfg := domain.Host{Name: "h1", InitialState: "d", MaxCheckAttempts: 3}
	if !ApplyInitialHostState(hSt, hCfg) || hSt.State != domain.HostDown || hSt.LastHardState != domain.HostDown || hSt.StateType != domain.StateHard || hSt.Attempt != 3 {
		t.Fatalf("unexpected ApplyInitialHostState result: %+v", hSt)
	}
	if ApplyInitialHostState(hSt, domain.Host{Name: "h1", InitialState: "o"}) || hSt.State != domain.HostDown {
		t.Fatalf("ApplyInitialHostState must not overwrite non-PENDING host state: %+v", hSt)
	}

	// ApplyInitialServiceState updates PENDING only.
	sSt := &domain.ServiceStatus{HostName: "h1", Description: "s1", State: domain.ServicePending, LastHardState: domain.ServicePending}
	sCfg := domain.Service{HostName: "h1", Description: "s1", InitialState: "w", MaxCheckAttempts: 4}
	if !ApplyInitialServiceState(sSt, sCfg) || sSt.State != domain.ServiceWarning || sSt.LastHardState != domain.ServiceWarning || sSt.StateType != domain.StateHard || sSt.Attempt != 4 {
		t.Fatalf("unexpected ApplyInitialServiceState result: %+v", sSt)
	}
	if ApplyInitialServiceState(sSt, domain.Service{HostName: "h1", Description: "s1", InitialState: "o"}) || sSt.State != domain.ServiceWarning {
		t.Fatalf("ApplyInitialServiceState must not overwrite non-PENDING service state: %+v", sSt)
	}
}

func TestFSM_FirstNotificationDelayMeasuredFromLastHardStateChange(t *testing.T) {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	cfg := domain.Service{
		HostName:             "web-01",
		Description:          "HTTP",
		MaxCheckAttempts:     3,
		NotificationsEnabled: true,
		NotificationInterval: 10 * time.Minute,
		NotificationOptions:  []string{"w", "c", "r"},
		FirstNotifDelay:      5 * time.Minute,
	}
	st := &domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "HTTP",
		State:                domain.ServiceOK,
		StateType:            domain.StateHard,
		LastHardState:        domain.ServiceOK,
		MaxAttempts:          3,
		NotificationsEnabled: true,
	}

	// t0: SOFT 1/3 (ProblemStartedAt = t0).
	t0 := base
	tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, Output: "warn1", CheckTime: t0}, nil, EvalContext{Now: t0})
	if len(tr.Notifications) != 0 || st.StateType != domain.StateSoft {
		t.Fatalf("t0: expected SOFT 1/3 with no notif, got type=%s notifs=%+v", st.StateType, tr.Notifications)
	}

	// t0+2m: SOFT 2/3.
	t1 := t0.Add(2 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, Output: "warn2", CheckTime: t1}, nil, EvalContext{Now: t1})
	if len(tr.Notifications) != 0 || st.StateType != domain.StateSoft {
		t.Fatalf("t1: expected SOFT 2/3 with no notif, got type=%s notifs=%+v", st.StateType, tr.Notifications)
	}

	// t0+4m: HARD 3/3 (LastHardStateChange = t0+4m). 0m elapsed since HARD -> suppressed.
	tHard := t0.Add(4 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, Output: "warn3", CheckTime: tHard}, nil, EvalContext{Now: tHard})
	if st.StateType != domain.StateHard || len(tr.Notifications) != 0 {
		t.Fatalf("tHard: expected HARD 3/3 suppressed by first_notification_delay, got type=%s notifs=%+v", st.StateType, tr.Notifications)
	}

	// t0+6m (2m after HARD, 6m after SOFT): MUST STILL BE SUPPRESSED (measured from LastHardStateChange, not ProblemStartedAt!).
	tAfterSoftDelay := t0.Add(6 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, Output: "warn4", CheckTime: tAfterSoftDelay}, nil, EvalContext{Now: tAfterSoftDelay})
	if len(tr.Notifications) != 0 {
		t.Fatalf("t+6m (only 2m after HARD): expected still suppressed, got %+v", tr.Notifications)
	}

	// tHard+5m (t0+9m): 5m elapsed since LastHardStateChange -> PROBLEM #1 fires!
	tNotify := tHard.Add(5 * time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 1, Output: "warn5", CheckTime: tNotify}, nil, EvalContext{Now: tNotify})
	if len(tr.Notifications) != 1 || tr.Notifications[0].Type != domain.NotificationProblem || st.NotificationNumber != 1 {
		t.Fatalf("tHard+5m: expected PROBLEM #1, got num=%d notifs=%+v", st.NotificationNumber, tr.Notifications)
	}

	// tHard+6m: HARD WARNING -> HARD CRITICAL after notification #1 was already sent must NOT be blocked by FirstNotifDelay.
	tEsc := tNotify.Add(time.Minute)
	tr = EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, Output: "crit", CheckTime: tEsc}, nil, EvalContext{Now: tEsc})
	if len(tr.Notifications) != 1 || tr.Notifications[0].State != "CRITICAL" || st.NotificationNumber != 2 {
		t.Fatalf("expected state change after first notification to notify immediately, got num=%d notifs=%+v", st.NotificationNumber, tr.Notifications)
	}

	// Fallback: when LastHardStateChange is nil, fall back to ProblemStartedAt cleanly.
	fallbackSt := &domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "HTTP",
		State:                domain.ServiceCritical,
		StateType:            domain.StateHard,
		LastHardState:        domain.ServiceCritical,
		ProblemStartedAt:     &t0,
		NotificationsEnabled: true,
	}
	fbNotifs := EvaluateServiceNotifications(fallbackSt, cfg, CheckOutcome{Now: t0.Add(2 * time.Minute)}, nil, EvalContext{Now: t0.Add(2 * time.Minute)})
	if len(fbNotifs) != 0 {
		t.Fatalf("expected ProblemStartedAt fallback to suppress at +2m, got %+v", fbNotifs)
	}
	fbNotifs = EvaluateServiceNotifications(fallbackSt, cfg, CheckOutcome{Now: t0.Add(5 * time.Minute)}, nil, EvalContext{Now: t0.Add(5 * time.Minute)})
	if len(fbNotifs) != 1 || fbNotifs[0].Type != domain.NotificationProblem {
		t.Fatalf("expected ProblemStartedAt fallback to notify at +5m, got %+v", fbNotifs)
	}
}

func TestFSM_LastStateStateTimesAckMetadataAndIndexedModulations(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)
	t3 := t0.Add(3 * time.Minute)

	// 1. Host PENDING -> DOWN stamps StateTimes[HostDown] (NOT HostUp!) and sets LastState=HostPending.
	hCfg := domain.Host{Name: "h1", MaxCheckAttempts: 1}
	hSt := &domain.HostStatus{Name: "h1", State: domain.HostPending, LastHardState: domain.HostPending}
	ApplyHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 2, Output: "down", CheckTime: t0}, EvalContext{Now: t0})
	if hSt.State != domain.HostDown || hSt.LastState != domain.HostPending {
		t.Fatalf("host PENDING->DOWN: state=%s lastState=%s", hSt.State, hSt.LastState)
	}
	if hSt.StateTimes[domain.HostUp] != 0 || hSt.StateTimes[domain.HostDown] != t0.Unix() {
		t.Fatalf("host PENDING->DOWN StateTimes = %v, want UP=0 DOWN=%d", hSt.StateTimes, t0.Unix())
	}

	// Acknowledge host, then recover DOWN -> UP: LastState=HostDown, StateTimes[HostUp]=t1, Ack metadata cleared!
	hSt.Acknowledged = true
	hSt.AckAuthor = "alice"
	hSt.AckComment = "investigating"
	hSt.AckType = 2
	ApplyHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 0, Output: "up", CheckTime: t1}, EvalContext{Now: t1})
	if hSt.LastState != domain.HostDown || hSt.StateTimes[domain.HostUp] != t1.Unix() || hSt.StateTimes[domain.HostDown] != t0.Unix() {
		t.Fatalf("host DOWN->UP: lastState=%s stateTimes=%v", hSt.LastState, hSt.StateTimes)
	}
	if hSt.Acknowledged || hSt.AckAuthor != "" || hSt.AckComment != "" || hSt.AckType != 0 {
		t.Fatalf("host ack metadata not cleared on recovery: ack=%v author=%q comment=%q type=%d",
			hSt.Acknowledged, hSt.AckAuthor, hSt.AckComment, hSt.AckType)
	}

	// UP -> DOWN stamps StateTimes[HostDown]=t2 (NOT HostUp!) and LastState=HostUp.
	ApplyHostCheck(hSt, hCfg, domain.CheckResult{ExitCode: 2, Output: "down again", CheckTime: t2}, EvalContext{Now: t2})
	if hSt.LastState != domain.HostUp || hSt.StateTimes[domain.HostUp] != t1.Unix() || hSt.StateTimes[domain.HostDown] != t2.Unix() {
		t.Fatalf("host UP->DOWN: lastState=%s stateTimes=%v", hSt.LastState, hSt.StateTimes)
	}

	// 2. Service PENDING -> CRITICAL stamps StateTimes[ServiceCritical] (NOT ServiceOK!), LastState=ServicePending.
	sCfg := domain.Service{HostName: "h1", Description: "HTTP", MaxCheckAttempts: 1}
	sSt := &domain.ServiceStatus{HostName: "h1", Description: "HTTP", State: domain.ServicePending, LastHardState: domain.ServicePending}
	ApplyServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 2, Output: "crit", CheckTime: t0}, EvalContext{Now: t0})
	if sSt.State != domain.ServiceCritical || sSt.LastState != domain.ServicePending {
		t.Fatalf("svc PENDING->CRIT: state=%s lastState=%s", sSt.State, sSt.LastState)
	}
	if sSt.StateTimes[domain.ServiceOK] != 0 || sSt.StateTimes[domain.ServiceCritical] != t0.Unix() {
		t.Fatalf("svc PENDING->CRIT StateTimes = %v, want OK=0 CRIT=%d", sSt.StateTimes, t0.Unix())
	}

	// Non-sticky ack on CRITICAL -> WARNING clears AckAuthor/AckComment/AckType and updates LastState/StateTimes.
	sSt.Acknowledged = true
	sSt.AckAuthor = "bob"
	sSt.AckComment = "working on it"
	sSt.AckType = 1
	ApplyServiceCheck(sSt, sCfg, domain.CheckResult{ExitCode: 1, Output: "warn", CheckTime: t1}, EvalContext{Now: t1, AckSticky: false})
	if sSt.LastState != domain.ServiceCritical || sSt.StateTimes[domain.ServiceWarning] != t1.Unix() {
		t.Fatalf("svc CRIT->WARN: lastState=%s stateTimes=%v", sSt.LastState, sSt.StateTimes)
	}
	if sSt.Acknowledged || sSt.AckAuthor != "" || sSt.AckComment != "" || sSt.AckType != 0 {
		t.Fatalf("svc ack metadata not cleared on non-sticky transition: ack=%v author=%q comment=%q type=%d",
			sSt.Acknowledged, sSt.AckAuthor, sSt.AckComment, sSt.AckType)
	}

	// 3. Indexed modulations (ResultModulationsByName / BIModulationsByName) work identically to slice scan.
	rmIdx := IndexResultModulations([]domain.ResultModulation{
		{Name: "c2w", CriticalIsWarning: true},
	})
	bmIdx := IndexBIModulations([]domain.BusinessImpactModulation{
		{Name: "boost", BusinessImpact: domain.ImpactCritical},
	})
	sModCfg := domain.Service{
		HostName: "h1", Description: "HTTP", MaxCheckAttempts: 1,
		BusinessImpact: domain.ImpactLow, ResultModulations: []string{"c2w"}, BIModulations: []string{"boost"},
	}
	ApplyServiceCheck(sSt, sModCfg, domain.CheckResult{ExitCode: 2, Output: "crit", CheckTime: t3}, EvalContext{
		Now:                     t3,
		ResultModulationsByName: rmIdx,
		BIModulationsByName:     bmIdx,
	})
	if sSt.State != domain.ServiceWarning || sSt.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("indexed modulations failed: state=%s bi=%d", sSt.State, sSt.BusinessImpact)
	}
}
