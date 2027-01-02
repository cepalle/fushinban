// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

func testSimPeriods() *timeperiod.Evaluator {
	return timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "24x7",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Sunday:    {{StartMin: 0, EndMin: 1440}},
				time.Monday:    {{StartMin: 0, EndMin: 1440}},
				time.Tuesday:   {{StartMin: 0, EndMin: 1440}},
				time.Wednesday: {{StartMin: 0, EndMin: 1440}},
				time.Thursday:  {{StartMin: 0, EndMin: 1440}},
				time.Friday:    {{StartMin: 0, EndMin: 1440}},
				time.Saturday:  {{StartMin: 0, EndMin: 1440}},
			},
		},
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
	})
}

func TestSimulateNotification_ObjectSuppressions(t *testing.T) {
	workTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)  // Monday 10:00
	nightTime := time.Date(2026, 6, 1, 22, 0, 0, 0, time.UTC) // Monday 22:00
	periods := testSimPeriods()
	falseVal := false

	baseContacts := map[string]domain.Contact{
		"alice": {
			Name:                        "alice",
			HostNotificationsEnabled:    true,
			ServiceNotificationsEnabled: true,
			HostNotificationPeriod:      "24x7",
			ServiceNotificationPeriod:   "24x7",
			HostNotificationOptions:     []string{"d", "u", "r"},
			ServiceNotificationOptions:  []string{"w", "c", "u", "r"},
			HostNotificationCommands:    []string{"notify-email"},
			ServiceNotificationCommands: []string{"notify-email"},
		},
	}

	baseHost := domain.Host{
		Name:                 "web-01",
		NotificationsEnabled: true,
		NotificationPeriod:   "workhours",
		NotificationOptions:  []string{"d", "r"},
		BusinessImpact:       domain.ImpactHigh,
		Contacts:             []string{"alice"},
	}

	tests := []struct {
		name        string
		input       NotificationSimulationInput
		wantNotify  bool
		wantReasons []string
	}{
		{
			name: "eligible host DOWN during workhours",
			input: NotificationSimulationInput{
				ObjectType:       domain.ObjectHost,
				Host:             &baseHost,
				HostStatus:       &domain.HostStatus{Name: "web-01", NotificationsEnabled: true, BusinessImpact: domain.ImpactHigh},
				State:            "DOWN",
				NotificationType: domain.NotificationProblem,
				Timestamp:        workTime,
				Contacts:         baseContacts,
				EvalCtx:          EvalContext{Now: workTime, Periods: periods, SuppressImpactAlerts: true},
			},
			wantNotify:  true,
			wantReasons: nil,
		},
		{
			name: "notifications disabled globally",
			input: NotificationSimulationInput{
				ObjectType:       domain.ObjectHost,
				Host:             &baseHost,
				HostStatus:       &domain.HostStatus{Name: "web-01", NotificationsEnabled: true},
				State:            "DOWN",
				NotificationType: domain.NotificationProblem,
				Timestamp:        workTime,
				Contacts:         baseContacts,
				EvalCtx:          EvalContext{Now: workTime, Periods: periods, EnableNotifications: &falseVal},
			},
			wantNotify:  false,
			wantReasons: []string{"notifications_disabled"},
		},
		{
			name: "in downtime, acknowledged, flapping, impact, outside period, option disabled all reported",
			input: NotificationSimulationInput{
				ObjectType: domain.ObjectHost,
				Host:       &baseHost,
				HostStatus: &domain.HostStatus{
					Name:                 "web-01",
					NotificationsEnabled: false,
					InDowntime:           true,
					Acknowledged:         true,
					Flapping:             true,
					IsImpact:             true,
					IsProblem:            false,
				},
				State:            "UNREACHABLE",
				NotificationType: domain.NotificationProblem,
				Timestamp:        nightTime,
				Contacts:         baseContacts,
				EvalCtx:          EvalContext{Now: nightTime, Periods: periods, SuppressImpactAlerts: true},
			},
			wantNotify: false,
			wantReasons: []string{
				"notifications_disabled",
				"in_downtime",
				"outside_notification_period",
				"flapping",
				"acknowledged",
				"is_impact",
				"state_option_not_enabled",
			},
		},
		{
			name: "service suppressed by parent host down and host downtime",
			input: NotificationSimulationInput{
				ObjectType: domain.ObjectService,
				Service: &domain.Service{
					HostName:             "web-01",
					Description:          "HTTP",
					NotificationsEnabled: true,
					NotificationPeriod:   "24x7",
					NotificationOptions:  []string{"w", "c", "r"},
					Contacts:             []string{"alice"},
				},
				ServiceStatus: &domain.ServiceStatus{
					HostName:             "web-01",
					Description:          "HTTP",
					NotificationsEnabled: true,
				},
				HostStatus: &domain.HostStatus{
					Name:       "web-01",
					State:      domain.HostDown,
					InDowntime: true,
				},
				State:            "CRITICAL",
				NotificationType: domain.NotificationProblem,
				Timestamp:        workTime,
				Contacts:         baseContacts,
				EvalCtx:          EvalContext{Now: workTime, Periods: periods},
			},
			wantNotify:  false,
			wantReasons: []string{"in_downtime", "host_down"},
		},
		{
			name: "service suppressed by dependency",
			input: NotificationSimulationInput{
				ObjectType: domain.ObjectService,
				Service: &domain.Service{
					HostName:             "web-01",
					Description:          "App",
					NotificationsEnabled: true,
					NotificationPeriod:   "24x7",
					NotificationOptions:  []string{"c", "r"},
					Contacts:             []string{"alice"},
				},
				ServiceStatus: &domain.ServiceStatus{
					HostName:             "web-01",
					Description:          "App",
					NotificationsEnabled: true,
				},
				State:            "CRITICAL",
				NotificationType: domain.NotificationProblem,
				Timestamp:        workTime,
				Contacts:         baseContacts,
				EvalCtx: EvalContext{
					Now:     workTime,
					Periods: periods,
					ServiceStates: map[domain.ServiceKey]*domain.ServiceStatus{
						{HostName: "db-01", Description: "Postgres"}: {State: domain.ServiceCritical},
					},
					ServiceDependencies: []domain.ServiceDependency{
						{
							HostName:                    "db-01",
							ServiceDescription:          "Postgres",
							DependentHostName:           "web-01",
							DependentServiceDescription: "App",
							NotificationFailureCriteria: []string{"c"},
						},
					},
				},
			},
			wantNotify:  false,
			wantReasons: []string{"dependency_suppressed"},
		},
		{
			name: "first notification delay suppresses notification #1 when elapsed < delay",
			input: NotificationSimulationInput{
				ObjectType: domain.ObjectHost,
				Host: &domain.Host{
					Name:                 "web-01",
					NotificationsEnabled: true,
					NotificationPeriod:   "24x7",
					NotificationOptions:  []string{"d", "r"},
					FirstNotifDelay:      5 * time.Minute,
					Contacts:             []string{"alice"},
				},
				HostStatus:         &domain.HostStatus{Name: "web-01", NotificationsEnabled: true},
				State:              "DOWN",
				NotificationType:   domain.NotificationProblem,
				NotificationNumber: 1,
				ProblemDuration:    2 * time.Minute,
				Timestamp:          workTime,
				Contacts:           baseContacts,
				EvalCtx:            EvalContext{Now: workTime, Periods: periods},
			},
			wantNotify:  false,
			wantReasons: []string{"first_notification_delay"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := SimulateNotification(tc.input)
			if res.WouldNotify != tc.wantNotify {
				t.Fatalf("WouldNotify = %v, want %v (reasons=%v)", res.WouldNotify, tc.wantNotify, res.SuppressionReasons)
			}
			for _, want := range tc.wantReasons {
				if !res.HasSuppressionReason(want) {
					t.Errorf("expected suppression reason %q in %v", want, res.SuppressionReasons)
				}
			}
			if res.SuppressionReasons == nil || res.MatchedEscalations == nil || res.Contacts == nil {
				t.Fatalf("slices must never be nil: %+v", res)
			}
		})
	}
}

func TestSimulateNotification_EscalationsAndContactBreakdown(t *testing.T) {
	workTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	nightTime := time.Date(2026, 6, 1, 22, 0, 0, 0, time.UTC)
	periods := testSimPeriods()

	contacts := map[string]domain.Contact{
		"oncall-a": {
			Name:                        "oncall-a",
			ServiceNotificationsEnabled: true,
			ServiceNotificationPeriod:   "24x7",
			ServiceNotificationOptions:  []string{"w", "c", "r"},
			ServiceNotificationCommands: []string{"notify-email"},
			NotificationWays:            []string{"pager-crit", "email-all"},
		},
		"oncall-b": {
			Name:                        "oncall-b",
			ServiceNotificationsEnabled: true,
			ServiceNotificationPeriod:   "workhours",
			ServiceNotificationOptions:  []string{"w", "c", "r"},
			ServiceNotificationCommands: []string{"notify-slack"},
		},
		"manager": {
			Name:                        "manager",
			ServiceNotificationsEnabled: true,
			ServiceNotificationPeriod:   "24x7",
			ServiceNotificationOptions:  []string{"c", "r"},
			ServiceNotificationCommands: []string{"notify-pager"},
			MinBusinessImpact:           domain.ImpactCritical,
		},
		"sleeping": {
			Name:                        "sleeping",
			ServiceNotificationsEnabled: true,
			ServiceNotificationPeriod:   "24x7",
			ServiceNotificationOptions:  []string{"c", "r"},
			ServiceNotificationCommands: []string{"notify-email"},
		},
	}

	ways := map[string]domain.NotificationWay{
		"pager-crit": {
			Name:                        "pager-crit",
			ServiceNotificationPeriod:   "24x7",
			ServiceNotificationOptions:  []string{"c"},
			ServiceNotificationCommands: []string{"notify-pager"},
			MinBusinessImpact:           domain.ImpactHigh,
		},
		"email-all": {
			Name:                        "email-all",
			ServiceNotificationPeriod:   "workhours",
			ServiceNotificationOptions:  []string{"w", "c", "r"},
			ServiceNotificationCommands: []string{"notify-email"},
			MinBusinessImpact:           domain.ImpactLow,
		},
	}

	cgs := map[string]*domain.ContactGroup{
		"sre-l1": {Name: "sre-l1", Members: []string{"oncall-a", "oncall-b", "sleeping"}},
		"sre-l2": {Name: "sre-l2", Members: []string{"manager"}},
	}

	svc := domain.Service{
		HostName:             "pay-01",
		Description:          "Checkout",
		NotificationsEnabled: true,
		NotificationPeriod:   "24x7",
		NotificationOptions:  []string{"w", "c", "r"},
		BusinessImpact:       domain.ImpactHigh,
		ContactGroups:        []string{"sre-l1"},
	}

	escs := []domain.ServiceEscalation{
		{
			HostName:           "pay-01",
			ServiceDescription: "Checkout",
			FirstNotification:  3,
			LastNotification:   0,
			EscalationPeriod:   "24x7",
			EscalationOptions:  []string{"c"},
			ContactGroups:      []string{"sre-l2"},
			EscalationTime:     domain.EscalationTime{Name: "tier2-exec"},
		},
	}

	// Notification #1 at night: base contacts evaluated (oncall-a eligible via pager-crit only,
	// oncall-b suppressed by outside_contact_period, sleeping suppressed by contact_downtime).
	res1 := SimulateNotification(NotificationSimulationInput{
		ObjectType:         domain.ObjectService,
		Service:            &svc,
		ServiceStatus:      &domain.ServiceStatus{HostName: "pay-01", Description: "Checkout", NotificationsEnabled: true, EffectiveBusinessImpact: domain.ImpactHigh},
		State:              "CRITICAL",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 1,
		Timestamp:          nightTime,
		Contacts:           contacts,
		ContactGroups:      cgs,
		NotificationWays:   ways,
		SvcEscalations:     escs,
		ContactDowntimes: []domain.ContactDowntime{
			{
				ID:          "cdt-1",
				ContactName: "sleeping",
				StartTime:   nightTime.Add(-time.Hour),
				EndTime:     nightTime.Add(time.Hour),
			},
		},
		EvalCtx: EvalContext{Now: nightTime, Periods: periods, ContactGroups: cgs},
	})
	if !res1.WouldNotify {
		t.Fatalf("expected res1 to notify, suppressed=%v contacts=%+v", res1.SuppressionReasons, res1.Contacts)
	}
	if len(res1.MatchedEscalations) != 0 {
		t.Fatalf("expected no escalations on notif #1, got %v", res1.MatchedEscalations)
	}
	byName := make(map[string]SimulatedContactRoute, len(res1.Contacts))
	for _, r := range res1.Contacts {
		byName[r.ContactName] = r
	}
	if !byName["oncall-a"].Eligible || !slices.Equal(byName["oncall-a"].Commands, []string{"notify-pager"}) || !slices.Equal(byName["oncall-a"].NotificationWays, []string{"pager-crit"}) {
		t.Fatalf("unexpected oncall-a route: %+v", byName["oncall-a"])
	}
	if byName["oncall-b"].Eligible || byName["oncall-b"].SuppressedReason != "outside_contact_period" {
		t.Fatalf("expected oncall-b outside_contact_period, got %+v", byName["oncall-b"])
	}
	if byName["sleeping"].Eligible || byName["sleeping"].SuppressedReason != "contact_downtime" {
		t.Fatalf("expected sleeping contact_downtime, got %+v", byName["sleeping"])
	}

	// Notification #3 during workhours: escalates to tier2-exec -> manager has min_business_impact=Critical (> High),
	// so no eligible contacts remain -> suppressed with no_eligible_contacts!
	res3 := SimulateNotification(NotificationSimulationInput{
		ObjectType:         domain.ObjectService,
		Service:            &svc,
		ServiceStatus:      &domain.ServiceStatus{HostName: "pay-01", Description: "Checkout", NotificationsEnabled: true, EffectiveBusinessImpact: domain.ImpactHigh},
		State:              "CRITICAL",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 3,
		Timestamp:          workTime,
		Contacts:           contacts,
		ContactGroups:      cgs,
		NotificationWays:   ways,
		SvcEscalations:     escs,
		EvalCtx:            EvalContext{Now: workTime, Periods: periods, ContactGroups: cgs},
	})
	if res3.WouldNotify {
		t.Fatalf("expected res3 suppressed by manager min_business_impact, got %+v", res3)
	}
	if !slices.Equal(res3.MatchedEscalations, []string{"tier2-exec"}) {
		t.Fatalf("expected matched escalation tier2-exec, got %v", res3.MatchedEscalations)
	}
	if !res3.HasSuppressionReason("no_eligible_contacts") {
		t.Fatalf("expected no_eligible_contacts, got %v", res3.SuppressionReasons)
	}
	if len(res3.Contacts) != 1 || res3.Contacts[0].ContactName != "manager" || res3.Contacts[0].SuppressedReason != "min_business_impact" || !res3.Contacts[0].FromEscalation {
		t.Fatalf("unexpected escalated contact breakdown: %+v", res3.Contacts)
	}

	// Notification #3 with ImpactCritical: manager becomes eligible!
	res3Crit := SimulateNotification(NotificationSimulationInput{
		ObjectType:         domain.ObjectService,
		Service:            &svc,
		ServiceStatus:      &domain.ServiceStatus{HostName: "pay-01", Description: "Checkout", NotificationsEnabled: true, EffectiveBusinessImpact: domain.ImpactCritical},
		State:              "CRITICAL",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 3,
		Timestamp:          workTime,
		Contacts:           contacts,
		ContactGroups:      cgs,
		NotificationWays:   ways,
		SvcEscalations:     escs,
		EvalCtx:            EvalContext{Now: workTime, Periods: periods, ContactGroups: cgs},
	})
	if !res3Crit.WouldNotify || len(res3Crit.Contacts) != 1 || !res3Crit.Contacts[0].Eligible {
		t.Fatalf("expected manager eligible at ImpactCritical, got %+v", res3Crit)
	}
}

func TestSimulateNotification_ProblemDurationHealthyVsLiveProblem(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	thirtyDaysAgo := now.Add(-30 * 24 * time.Hour)
	tenMinAgo := now.Add(-10 * time.Minute)
	periods := testSimPeriods()

	contacts := map[string]domain.Contact{
		"l1": {
			Name:                     "l1",
			HostNotificationsEnabled: true,
			HostNotificationPeriod:   "24x7",
			HostNotificationOptions:  []string{"d", "r"},
			HostNotificationCommands: []string{"notify-email"},
		},
		"l2": {
			Name:                     "l2",
			HostNotificationsEnabled: true,
			HostNotificationPeriod:   "24x7",
			HostNotificationOptions:  []string{"d", "r"},
			HostNotificationCommands: []string{"notify-pager"},
		},
	}

	host := domain.Host{
		Name:                 "web-01",
		NotificationsEnabled: true,
		NotificationPeriod:   "24x7",
		NotificationOptions:  []string{"d", "r"},
		FirstNotifDelay:      5 * time.Minute,
		Contacts:             []string{"l1"},
	}

	timeEsc := []domain.HostEscalation{
		{
			HostName:          "web-01",
			EscalationPeriod:  "24x7",
			EscalationOptions: []string{"d"},
			Contacts:          []string{"l2"},
			EscalationTime: domain.EscalationTime{
				Name:                  "esc-15m",
				FirstNotificationTime: 15 * time.Minute,
			},
		},
	}

	// Healthy host UP for 30 days: simulating a fresh DOWN problem WITHOUT explicit ProblemDuration
	// MUST default problem duration to 0 (NOT 30 days!), so first_notification_delay fires and
	// the 15-minute time-based escalation does NOT falsely match!
	resHealthyDefault := SimulateNotification(NotificationSimulationInput{
		ObjectType: domain.ObjectHost,
		Host:       &host,
		HostStatus: &domain.HostStatus{
			Name:                 "web-01",
			State:                domain.HostUp,
			StateType:            domain.StateHard,
			NotificationsEnabled: true,
			LastStateChange:      &thirtyDaysAgo,
			LastHardStateChange:  &thirtyDaysAgo,
		},
		State:              "DOWN",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 1,
		Timestamp:          now,
		Contacts:           contacts,
		HostEscalations:    timeEsc,
		EvalCtx:            EvalContext{Now: now, Periods: periods},
	})
	if resHealthyDefault.WouldNotify {
		t.Fatalf("expected healthy host default duration=0 to be suppressed by first_notification_delay, got %+v", resHealthyDefault)
	}
	if !resHealthyDefault.HasSuppressionReason("first_notification_delay") {
		t.Fatalf("expected first_notification_delay, got %v", resHealthyDefault.SuppressionReasons)
	}
	if len(resHealthyDefault.MatchedEscalations) != 0 {
		t.Fatalf("expected zero matched time-based escalations at duration=0, got %v", resHealthyDefault.MatchedEscalations)
	}

	// Healthy host with explicit ProblemDuration=20m: clears 5m first_notification_delay AND matches 15m escalation!
	resHealthyExplicit := SimulateNotification(NotificationSimulationInput{
		ObjectType: domain.ObjectHost,
		Host:       &host,
		HostStatus: &domain.HostStatus{
			Name:                 "web-01",
			State:                domain.HostUp,
			StateType:            domain.StateHard,
			NotificationsEnabled: true,
			LastStateChange:      &thirtyDaysAgo,
			LastHardStateChange:  &thirtyDaysAgo,
		},
		State:              "DOWN",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 1,
		ProblemDuration:    20 * time.Minute,
		HasProblemDuration: true,
		Timestamp:          now,
		Contacts:           contacts,
		HostEscalations:    timeEsc,
		EvalCtx:            EvalContext{Now: now, Periods: periods},
	})
	if !resHealthyExplicit.WouldNotify {
		t.Fatalf("expected explicit 20m duration to notify, suppressed=%v", resHealthyExplicit.SuppressionReasons)
	}
	if !slices.Equal(resHealthyExplicit.MatchedEscalations, []string{"esc-15m"}) {
		t.Fatalf("expected esc-15m matched at 20m duration, got %v", resHealthyExplicit.MatchedEscalations)
	}

	// Live DOWN host for 10m without explicit ProblemDuration: uses live LastHardStateChange (10m >= 5m delay, < 15m esc).
	resLiveDown := SimulateNotification(NotificationSimulationInput{
		ObjectType: domain.ObjectHost,
		Host:       &host,
		HostStatus: &domain.HostStatus{
			Name:                 "web-01",
			State:                domain.HostDown,
			StateType:            domain.StateHard,
			NotificationsEnabled: true,
			LastHardStateChange:  &tenMinAgo,
		},
		State:              "DOWN",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 1,
		Timestamp:          now,
		Contacts:           contacts,
		HostEscalations:    timeEsc,
		EvalCtx:            EvalContext{Now: now, Periods: periods},
	})
	if !resLiveDown.WouldNotify || len(resLiveDown.MatchedEscalations) != 0 {
		t.Fatalf("expected live 10m DOWN host to pass 5m delay and not match 15m esc, got %+v", resLiveDown)
	}

	// Live DOWN host with explicit ProblemDuration=0: overrides live timestamp and triggers first_notification_delay.
	resLiveOverrideZero := SimulateNotification(NotificationSimulationInput{
		ObjectType: domain.ObjectHost,
		Host:       &host,
		HostStatus: &domain.HostStatus{
			Name:                 "web-01",
			State:                domain.HostDown,
			StateType:            domain.StateHard,
			NotificationsEnabled: true,
			LastHardStateChange:  &tenMinAgo,
		},
		State:              "DOWN",
		NotificationType:   domain.NotificationProblem,
		NotificationNumber: 1,
		ProblemDuration:    0,
		HasProblemDuration: true,
		Timestamp:          now,
		Contacts:           contacts,
		HostEscalations:    timeEsc,
		EvalCtx:            EvalContext{Now: now, Periods: periods},
	})
	if resLiveOverrideZero.WouldNotify || !resLiveOverrideZero.HasSuppressionReason("first_notification_delay") {
		t.Fatalf("expected explicit 0s duration override to trigger first_notification_delay, got %+v", resLiveOverrideZero)
	}
}

func TestSimulateNotification_ScheduledDowntimeWindowsAtSimulatedTime(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	futureAt := now.Add(3 * time.Hour)
	periods := testSimPeriods()

	contacts := map[string]domain.Contact{
		"alice": {
			Name:                        "alice",
			HostNotificationsEnabled:    true,
			ServiceNotificationsEnabled: true,
			HostNotificationPeriod:      "24x7",
			ServiceNotificationPeriod:   "24x7",
			HostNotificationOptions:     []string{"d", "r"},
			ServiceNotificationOptions:  []string{"w", "c", "r"},
			HostNotificationCommands:    []string{"notify-email"},
			ServiceNotificationCommands: []string{"notify-email"},
		},
	}

	host := domain.Host{
		Name:                 "web-01",
		NotificationsEnabled: true,
		NotificationPeriod:   "24x7",
		NotificationOptions:  []string{"d", "r"},
		Contacts:             []string{"alice"},
	}
	svc := domain.Service{
		HostName:             "web-01",
		Description:          "HTTP",
		NotificationsEnabled: true,
		NotificationPeriod:   "24x7",
		NotificationOptions:  []string{"w", "c", "r"},
		Contacts:             []string{"alice"},
	}

	futureHostDT := domain.Downtime{
		ID:         "dt-future-host",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		StartTime:  now.Add(2 * time.Hour),
		EndTime:    now.Add(4 * time.Hour),
		Fixed:      true,
	}
	cancelledDT := domain.Downtime{
		ID:         "dt-cancelled",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		StartTime:  now.Add(2 * time.Hour),
		EndTime:    now.Add(4 * time.Hour),
		Fixed:      true,
		Cancelled:  true,
	}

	// Host with InDowntime=false right now, but future scheduled downtime covers At Time (+3h).
	resHostFuture := SimulateNotification(NotificationSimulationInput{
		ObjectType:       domain.ObjectHost,
		Host:             &host,
		HostStatus:       &domain.HostStatus{Name: "web-01", State: domain.HostUp, NotificationsEnabled: true, InDowntime: false},
		State:            "DOWN",
		NotificationType: domain.NotificationProblem,
		Timestamp:        futureAt,
		CustomTimestamp:  true,
		Downtimes:        []domain.Downtime{futureHostDT},
		HasDowntimes:     true,
		Contacts:         contacts,
		EvalCtx:          EvalContext{Now: futureAt, Periods: periods},
	})
	if resHostFuture.WouldNotify || !resHostFuture.HasSuppressionReason("in_downtime") {
		t.Fatalf("expected future scheduled host downtime to suppress at +3h, got %+v", resHostFuture)
	}

	// Service on host-01 is also covered by parent host's future downtime window!
	resSvcFuture := SimulateNotification(NotificationSimulationInput{
		ObjectType:       domain.ObjectService,
		Service:          &svc,
		ServiceStatus:    &domain.ServiceStatus{HostName: "web-01", Description: "HTTP", State: domain.ServiceOK, NotificationsEnabled: true, InDowntime: false},
		HostStatus:       &domain.HostStatus{Name: "web-01", State: domain.HostUp, NotificationsEnabled: true, InDowntime: false},
		State:            "CRITICAL",
		NotificationType: domain.NotificationProblem,
		Timestamp:        futureAt,
		CustomTimestamp:  true,
		Downtimes:        []domain.Downtime{futureHostDT},
		HasDowntimes:     true,
		Contacts:         contacts,
		EvalCtx:          EvalContext{Now: futureAt, Periods: periods},
	})
	if resSvcFuture.WouldNotify || !resSvcFuture.HasSuppressionReason("in_downtime") {
		t.Fatalf("expected parent host future downtime to suppress service at +3h, got %+v", resSvcFuture)
	}

	// Cancelled future downtime does NOT suppress.
	resCancelled := SimulateNotification(NotificationSimulationInput{
		ObjectType:       domain.ObjectHost,
		Host:             &host,
		HostStatus:       &domain.HostStatus{Name: "web-01", State: domain.HostUp, NotificationsEnabled: true, InDowntime: false},
		State:            "DOWN",
		NotificationType: domain.NotificationProblem,
		Timestamp:        futureAt,
		CustomTimestamp:  true,
		Downtimes:        []domain.Downtime{cancelledDT},
		HasDowntimes:     true,
		Contacts:         contacts,
		EvalCtx:          EvalContext{Now: futureAt, Periods: periods},
	})
	if !resCancelled.WouldNotify {
		t.Fatalf("expected cancelled downtime not to suppress, got %+v", resCancelled)
	}

	// Active downtime right now [now-1h, now+1h] does NOT falsely suppress a custom At Time (+3h) after it ends.
	currentDT := domain.Downtime{
		ID:         "dt-current",
		ObjectType: domain.ObjectHost,
		HostName:   "web-01",
		StartTime:  now.Add(-time.Hour),
		EndTime:    now.Add(time.Hour),
		Fixed:      true,
		Active:     true,
	}
	resAfterCurrent := SimulateNotification(NotificationSimulationInput{
		ObjectType:       domain.ObjectHost,
		Host:             &host,
		HostStatus:       &domain.HostStatus{Name: "web-01", State: domain.HostUp, NotificationsEnabled: true, InDowntime: true},
		State:            "DOWN",
		NotificationType: domain.NotificationProblem,
		Timestamp:        futureAt,
		CustomTimestamp:  true,
		Downtimes:        []domain.Downtime{currentDT},
		HasDowntimes:     true,
		Contacts:         contacts,
		EvalCtx:          EvalContext{Now: futureAt, Periods: periods},
	})
	if !resAfterCurrent.WouldNotify {
		t.Fatalf("expected expired downtime at +3h not to suppress, got %+v", resAfterCurrent)
	}
}
