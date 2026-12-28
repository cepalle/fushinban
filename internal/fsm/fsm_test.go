// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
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
