// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"slices"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestEscalationsBasedOnTime(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		interval time.Duration // of the service
		esc      domain.ServiceEscalation
		want     map[int]string // who is told, by minute since the problem
		recovery string
	}{
		{
			"between two reminders", time.Hour,
			domain.ServiceEscalation{Contacts: []string{"chief"}, EscalationTime: domain.EscalationTime{FirstNotificationTime: 10 * time.Minute, KeepsInterval: true}},
			map[int]string{0: "", 10: "chief", 70: "chief"}, "chief",
		},
		{
			"without reminders", 0,
			domain.ServiceEscalation{Contacts: []string{"chief"}, EscalationTime: domain.EscalationTime{FirstNotificationTime: 10 * time.Minute, KeepsInterval: true}},
			map[int]string{0: "", 10: "chief"}, "chief",
		},
		{
			"with its own interval and an end", 30 * time.Minute,
			domain.ServiceEscalation{Contacts: []string{"chief"}, NotificationInterval: 5 * time.Minute, EscalationTime: domain.EscalationTime{FirstNotificationTime: 10 * time.Minute, LastNotificationTime: 21 * time.Minute}},
			map[int]string{0: "", 10: "chief", 15: "chief", 20: "chief", 50: "", 80: ""}, "",
		},
		{
			"for other states", 30 * time.Minute,
			domain.ServiceEscalation{Contacts: []string{"chief"}, EscalationOptions: []string{"w"}, EscalationTime: domain.EscalationTime{FirstNotificationTime: 10 * time.Minute, KeepsInterval: true}},
			map[int]string{0: "", 30: "", 60: ""}, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := domain.Service{HostName: "h", Description: "s", MaxCheckAttempts: 1, NotificationsEnabled: true, NotificationInterval: tc.interval}
			st := &domain.ServiceStatus{HostName: "h", Description: "s", State: domain.ServiceOK, StateType: domain.StateHard, NotificationsEnabled: true}
			escs := []domain.ServiceEscalation{tc.esc}
			for minute := range 81 {
				now := start.Add(time.Duration(minute) * time.Minute)
				ctx := EvalContext{Now: now}
				due := minute == 0 || ServiceReminderDue(st, cfg, escs, ctx)
				tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, CheckTime: now}, escs, ctx)
				who, told := tc.want[minute]
				if told != (len(tr.Notifications) == 1) || due != told {
					t.Fatalf("minute %d: %+v, reminder due: %v", minute, tr.Notifications, due)
				}
				if told && !slices.Equal(tr.Notifications[0].Targets, targets(who)) {
					t.Fatalf("minute %d: told %q, want %q", minute, tr.Notifications[0].Targets, who)
				}
			}
			now := start.Add(81 * time.Minute)
			tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 0, CheckTime: now}, escs, EvalContext{Now: now})
			if len(tr.Notifications) != 1 || (tc.recovery == "chief") != tr.Notifications[0].UseEsc && tc.name != "for other states" {
				t.Fatalf("recovery: %+v", tr.Notifications)
			}
		})
	}
}

func targets(who string) []string {
	if who == "" {
		return nil
	}
	return []string{who}
}

func TestServicesAndTheStateOfTheirHost(t *testing.T) {
	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		host    domain.HostStatus
		ignores bool
		want    int
	}{
		{"host up", domain.HostStatus{State: domain.HostUp}, false, 1},
		{"host down", domain.HostStatus{State: domain.HostDown}, false, 0},
		{"host down, and nothing to do with it", domain.HostStatus{State: domain.HostDown}, true, 1},
		{"host in downtime", domain.HostStatus{State: domain.HostUp, InDowntime: true}, false, 0},
	} {
		cfg := domain.Service{HostName: "h", Description: "s", MaxCheckAttempts: 1, NotificationsEnabled: true, IgnoresHost: tc.ignores}
		st := &domain.ServiceStatus{HostName: "h", Description: "s", State: domain.ServiceOK, StateType: domain.StateHard, NotificationsEnabled: true}
		ctx := EvalContext{Now: now, HostStates: map[string]*domain.HostStatus{"h": &tc.host}}
		tr := EvaluateServiceCheck(st, cfg, domain.CheckResult{ExitCode: 2, CheckTime: now}, nil, ctx)
		if len(tr.Notifications) != tc.want {
			t.Errorf("%s: %+v", tc.name, tr.Notifications)
		}
	}
}
