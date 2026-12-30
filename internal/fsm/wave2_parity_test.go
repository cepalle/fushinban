// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

func TestWave2_PassiveHostSoftAndTranslate(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cfg := domain.Host{Name: "child", Parents: []string{"router"}, MaxCheckAttempts: 3}
	st := &domain.HostStatus{Name: "child", State: domain.HostUp, LastHardState: domain.HostUp, StateType: domain.StateHard}
	parentSt := &domain.HostStatus{Name: "router", State: domain.HostDown, LastHardState: domain.HostDown, StateType: domain.StateHard}

	ctx := EvalContext{
		Now:                        now,
		HostStates:                 map[string]*domain.HostStatus{"router": parentSt, "child": st},
		PassiveHostChecksAreSoft:   true,
		TranslatePassiveHostChecks: true,
	}

	out := ApplyHostCheck(st, cfg, domain.CheckResult{ObjectType: domain.ObjectHost, HostName: "child", ExitCode: 1, Passive: true, CheckTime: now}, ctx)
	if st.State != domain.HostUnreachable {
		t.Fatalf("expected translated UNREACHABLE, got %s", st.State)
	}
	if st.StateType != domain.StateSoft || st.Attempt != 1 {
		t.Fatalf("expected SOFT attempt 1 with PassiveHostChecksAreSoft, got %s attempt %d", st.StateType, st.Attempt)
	}
	if out.HardChange {
		t.Fatal("expected HardChange=false on first soft passive check")
	}
}

func TestWave2_ResultModulationTranslateAndCritIsWarn(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{{
		Name: "always",
		Weekdays: map[time.Weekday][]domain.TimeRange{
			time.Monday: {{StartMin: 0, EndMin: 1440}},
		},
	}})

	ctx := EvalContext{
		Now:     now,
		Periods: periods,
		ResultModulations: []domain.ResultModulation{
			{
				Name:               "map_multi",
				ModulationPeriod:   "always",
				ExitCodesTranslate: map[int]int{2: 3, 1: 0},
			},
			{
				Name:              "crit_to_warn",
				ModulationPeriod:  "always",
				CriticalIsWarning: true,
			},
		},
	}

	code, _, mods := applyModulations(2, domain.ImpactMedium, []string{"map_multi"}, nil, ctx, now)
	if code != 3 || len(mods) != 1 || mods[0] != "map_multi" {
		t.Fatalf("ExitCodesTranslate(2->3) got code=%d mods=%v", code, mods)
	}
	code, _, _ = applyModulations(1, domain.ImpactMedium, []string{"map_multi"}, nil, ctx, now)
	if code != 0 {
		t.Fatalf("ExitCodesTranslate(1->0) got code=%d", code)
	}
	code, _, mods = applyModulations(2, domain.ImpactMedium, []string{"crit_to_warn"}, nil, ctx, now)
	if code != 1 || len(mods) != 1 || mods[0] != "crit_to_warn" {
		t.Fatalf("CriticalIsWarning got code=%d mods=%v", code, mods)
	}
}

func TestWave2_GlobalDisableFlags(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	off := false
	cfg := domain.Service{
		HostName:             "h1",
		Description:          "HTTP",
		MaxCheckAttempts:     1,
		FlapDetectionEnabled: true,
		EventHandler:         "restart_http",
		NotificationsEnabled: true,
	}
	st := &domain.ServiceStatus{
		HostName:             "h1",
		Description:          "HTTP",
		State:                domain.ServiceOK,
		LastHardState:        domain.ServiceOK,
		StateType:            domain.StateHard,
		EventHandlerEnabled:  true,
		NotificationsEnabled: true,
	}
	ctx := EvalContext{
		Now:                 now,
		EnableFlapDetection: &off,
		EnableEventHandlers: &off,
		EnableNotifications: &off,
	}
	res := EvaluateServiceCheck(st, cfg, domain.CheckResult{
		ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP", ExitCode: 2, CheckTime: now,
	}, nil, ctx)
	if len(st.StateHistory) != 0 {
		t.Fatalf("expected flap history suppressed when EnableFlapDetection=false, got %v", st.StateHistory)
	}
	if res.EventHandler != nil {
		t.Fatalf("expected event handler suppressed when EnableEventHandlers=false, got %+v", res.EventHandler)
	}
	if len(res.Notifications) != 0 {
		t.Fatalf("expected notifications suppressed when EnableNotifications=false, got %+v", res.Notifications)
	}
}
