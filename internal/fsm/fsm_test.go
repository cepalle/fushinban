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
		// Empty criteria with InheritsParent must still inherit suppression from switch -> router.
		{HostName: "switch", DependentHostName: "leaf1", InheritsParent: true},
		// ["n"] criteria with InheritsParent must still inherit suppression from switch -> router.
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
		t.Fatal("expected leaf1 suppressed via InheritsParent with empty criteria")
	}
	if !ctx.IsNotificationSuppressed(domain.ObjectHost, "leaf2", "", now) {
		t.Fatal("expected leaf2 suppressed via InheritsParent with [\"n\"] criteria")
	}
	if ctx.IsExecutionSuppressed(domain.ObjectHost, "router", "", now) {
		t.Fatal("expected router not suppressed")
	}

	svcStates := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "db", Description: "PG"}:    {HostName: "db", Description: "PG", State: domain.ServiceCritical},
		{HostName: "api", Description: "REST"}: {HostName: "api", Description: "REST", State: domain.ServiceOK},
		{HostName: "web", Description: "UI"}:   {HostName: "web", Description: "UI", State: domain.ServiceOK},
	}
	svcDeps := []domain.ServiceDependency{
		{HostName: "db", ServiceDescription: "PG", DependentHostName: "api", DependentServiceDescription: "REST", ExecutionFailureCriteria: []string{"c"}},
		{HostName: "api", ServiceDescription: "REST", DependentHostName: "web", DependentServiceDescription: "UI", ExecutionFailureCriteria: []string{"n"}, InheritsParent: true},
	}
	ctx.SvcDepsByDependent = map[domain.ServiceKey][]domain.ServiceDependency{
		{HostName: "api", Description: "REST"}: {svcDeps[0]},
		{HostName: "web", Description: "UI"}:   {svcDeps[1]},
	}
	ctx.ServiceStates = svcStates
	if !ctx.IsExecutionSuppressed(domain.ObjectService, "web", "UI", now) {
		t.Fatal("expected web/UI suppressed via indexed service deps and InheritsParent")
	}
}
