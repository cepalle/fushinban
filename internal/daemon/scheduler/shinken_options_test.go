// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
)

// businessSlice is oneOfEach with a host and a service that follow the service "s".
func businessSlice(edit func(app *domain.Host, shop *domain.Service)) *domain.RealmConfigSlice {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Services[0].MaxCheckAttempts = 2
	slice.Contacts = append(slice.Contacts, domain.Contact{
		Name: "boss", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true,
		HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"},
	})
	app := domain.Host{Name: "app", BPRule: "h,s", CheckCommand: "c", ActiveChecksEnabled: true, MaxCheckAttempts: 3, NotificationsEnabled: true, Contacts: []string{"boss"}}
	shop := domain.Service{HostName: "h", Description: "shop", BPRule: "h,s", MaxCheckAttempts: 3, NotificationsEnabled: true, Contacts: []string{"boss"}}
	if edit != nil {
		edit(&app, &shop)
	}
	slice.Hosts = append(slice.Hosts, app)
	slice.Services = append(slice.Services, shop)
	return slice
}

var (
	hostApp = hostCheckKey("app")
	svcShop = serviceCheckKey(domain.ServiceKey{HostName: "h", Description: "shop"})
)

func alertsFor(alerts []domain.NotificationRequest, key checkKey) []domain.NotificationType {
	return alertTypes(slices.DeleteFunc(slices.Clone(alerts), func(a domain.NotificationRequest) bool {
		return makeCheckKey(a.ObjectType, a.HostName, a.ServiceDesc) != key
	}))
}

// later lets time pass, with an Arbiter that is there.
func later(d *Daemon, fc *clock.FakeClock, wait time.Duration) {
	fc.Advance(wait)
	d.touchArbiterContact()
	d.tick()
}

func wantTypes(t *testing.T, why string, got []domain.NotificationType, want ...domain.NotificationType) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %v, want %v", why, got, want)
	}
}

func TestBusinessRulesOfHostsAndServices(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, businessSlice(nil), nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"))
	if st := d.hosts["app"]; st.State != domain.HostUp || !strings.HasPrefix(st.Output, "BP OK") {
		t.Fatalf("the host does not follow its rule: %+v", st)
	}
	later(d, fc, time.Minute)
	for _, c := range d.LeaseChecks("p", 10) {
		if c.HostName == "app" {
			t.Fatalf("a Poller was asked to check a business rule: %+v", c)
		}
	}

	// The first failure is not certain yet: rules wait.
	d.mu.Lock()
	soft := &effects{now: fc.Now()}
	d.applyCheckResultLocked(domain.CheckResult{ObjectType: domain.ObjectService, HostName: "h", ServiceDesc: "s", ExitCode: 2, Output: "refused", CheckTime: fc.Now()}, nil, nil, soft)
	d.concludeAndUnlock(soft)
	if got := d.hosts["app"].State; got != domain.HostUp || len(leaseAlerts(d)) != 0 {
		t.Fatalf("the rule did not wait for a certain problem: %v", got)
	}

	later(d, fc, time.Minute)
	mustExecute(t, d, result(svcS, 2, "refused"))
	if st := d.hosts["app"]; st.State != domain.HostDown || st.StateType != domain.StateHard {
		t.Fatalf("the host did not follow: %+v", st)
	}
	if st := d.svcs[svcShop.service()]; st.State != domain.ServiceCritical || !st.IsImpact {
		t.Fatalf("the service did not follow: %+v", st)
	}
	alerts := leaseAlerts(d)
	for _, key := range []checkKey{svcS, hostApp, svcShop} {
		wantTypes(t, key.String(), alertsFor(alerts, key), domain.NotificationProblem)
	}

	later(d, fc, time.Minute)
	mustExecute(t, d, result(svcS, 0, "OK"))
	alerts = leaseAlerts(d)
	for _, key := range []checkKey{svcS, hostApp, svcShop} {
		wantTypes(t, key.String(), alertsFor(alerts, key), domain.NotificationRecovery)
	}
}

func TestSmartNotificationsOfBusinessRules(t *testing.T) {
	options := &domain.BusinessRuleOptions{SmartNotifications: true}
	d, fc := newLoadedScheduler(t, testNow, businessSlice(func(_ *domain.Host, shop *domain.Service) {
		shop.BusinessRuleOptions = options
		shop.NotificationInterval = time.Minute
	}), nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"), result(svcS, 2, "refused"), result(svcS, 2, "refused"))
	wantTypes(t, "nobody handles the cause", alertsFor(leaseAlerts(d), svcShop), domain.NotificationProblem)

	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdAcknowledge, HostName: "h", ServiceDesc: "s", Author: "alice", Comment: "on it", Sticky: true})
	leaseAlerts(d)
	later(d, fc, 2*time.Minute)
	wantTypes(t, "the cause is acknowledged", alertsFor(leaseAlerts(d), svcShop))

	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdRemoveAck, HostName: "h", ServiceDesc: "s"})
	later(d, fc, 2*time.Second)
	wantTypes(t, "nobody handles the cause any more", alertsFor(leaseAlerts(d), svcShop), domain.NotificationProblem)
}

func TestDowntimeCountsAsAcknowledged(t *testing.T) {
	for _, asAck := range []bool{false, true} {
		d, fc := newLoadedScheduler(t, testNow, businessSlice(func(app *domain.Host, _ *domain.Service) {
			app.BusinessRuleOptions = &domain.BusinessRuleOptions{SmartNotifications: true, DowntimeAsAck: asAck}
		}), nil)
		end := fc.Now().Add(time.Hour)
		mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"),
			domain.ExternalCommand{Kind: domain.CmdScheduleDowntime, HostName: "h", ServiceDesc: "s", Author: "alice", EndTime: &end},
			result(svcS, 2, "refused"), result(svcS, 2, "refused"))
		got := alertsFor(leaseAlerts(d), hostApp)
		if asAck {
			wantTypes(t, "downtime as ack", got)
			later(d, fc, time.Hour+time.Second)
			later(d, fc, 2*time.Second)
			got = alertsFor(leaseAlerts(d), hostApp)
		}
		wantTypes(t, "the problem is announced in the end", got, domain.NotificationProblem)
	}
}

func TestOutputTemplateOfBusinessRules(t *testing.T) {
	template := "$STATUS$ [ $($SHORTSTATUS$: $FULLNAME$ says $SERVICEOUTPUT$ )$] on $HOSTNAME$"
	d, _ := newLoadedScheduler(t, testNow, businessSlice(func(app *domain.Host, shop *domain.Service) {
		options := &domain.BusinessRuleOptions{OutputTemplate: template}
		app.BusinessRuleOptions, shop.BusinessRuleOptions = options, options
	}), nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "fine"))
	if got, want := d.svcs[svcShop.service()].Output, "OK [ all checks were successful.] on h"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	mustExecute(t, d, result(svcS, 2, "refused"), result(svcS, 2, "refused"))
	if got, want := d.svcs[svcShop.service()].Output, "CRITICAL [ C: h/s says refused ] on h"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, want := d.hosts["app"].Output, "DOWN [ C: h/s says refused ] on app"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMacrosOfBusinessRulesFollowModulations(t *testing.T) {
	slice := businessSlice(func(_ *domain.Host, shop *domain.Service) {
		shop.BPRule = "$_SERVICEneeded$ of: h,s & h,s2"
		shop.CustomVars = map[string]string{"_needed": "2"}
		shop.MacroModulations = []string{"lunch"}
	})
	other := slice.Services[0]
	other.Description = "s2"
	slice.Services = append(slice.Services, other)
	slice.TimePeriods = []domain.TimePeriod{{Name: "lunch", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: {{StartMin: 13 * 60, EndMin: 14 * 60}}}}}
	slice.MacroModulations = []domain.MacroModulation{{Name: "lunch", ModulationPeriod: "lunch", Macros: map[string]string{"_needed": "1"}}}
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	svcS2 := serviceCheckKey(domain.ServiceKey{HostName: "h", Description: "s2"})
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"), result(svcS2, 2, "refused"), result(svcS2, 2, "refused"))
	if got := d.svcs[svcShop.service()].State; got != domain.ServiceCritical {
		t.Fatalf("2 are needed, got %v", got)
	}
	later(d, fc, time.Hour)
	if got := d.svcs[svcShop.service()].State; got != domain.ServiceOK {
		t.Fatalf("1 is enough at lunch, got %v", got)
	}
}

func TestReloadAppliesAChangedBusinessRule(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, businessSlice(nil), nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 2, "refused"), result(svcS, 2, "refused"))
	mustReload(t, d, "other-rule", businessSlice(func(_ *domain.Host, shop *domain.Service) { shop.BPRule = "h" }))
	if got := d.svcs[svcShop.service()].State; got != domain.ServiceOK {
		t.Fatalf("the new rule is about a host that is up, got %v", got)
	}
}

func maintenanceSlice() *domain.RealmConfigSlice {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Hosts[0].MaintenancePeriod = "sunday-night"
	slice.TimePeriods = []domain.TimePeriod{{Name: "sunday-night", Weekdays: map[time.Weekday][]domain.TimeRange{
		time.Monday: {{StartMin: 12*60 + 10, EndMin: 13 * 60}},
	}}}
	return slice
}

func TestMaintenancePeriodPutsInDowntime(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, maintenanceSlice(), nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"))
	d.tick()
	if len(d.downtimes) != 0 {
		t.Fatalf("too early: %+v", d.downtimes)
	}
	later(d, fc, 10*time.Minute)
	if !d.hosts["h"].InDowntime || len(d.downtimes) != 1 {
		t.Fatalf("not in downtime: %+v", d.downtimes)
	}
	wantTypes(t, "start", alertTypes(leaseAlerts(d)), domain.NotificationDowntimeStart)
	for id, dt := range d.downtimes {
		if want := testNow.Add(time.Hour); !dt.EndTime.Equal(want) {
			t.Fatalf("ends at %v, want %v (%s)", dt.EndTime, want, id)
		}
	}

	// The services of a host in downtime say nothing, and a reload changes nothing.
	mustExecute(t, d, result(svcS, 2, "stopped"))
	wantTypes(t, "service", alertTypes(leaseAlerts(d)))
	mustReload(t, d, "again", maintenanceSlice())
	later(d, fc, 5*time.Minute)
	if len(d.downtimes) != 1 || len(leaseAlerts(d)) != 0 {
		t.Fatalf("the reload scheduled another downtime: %+v", d.downtimes)
	}

	later(d, fc, 45*time.Minute)
	if d.hosts["h"].InDowntime {
		t.Fatal("still in downtime")
	}
	wantTypes(t, "end", alertTypes(leaseAlerts(d)), domain.NotificationDowntimeEnd)
	later(d, fc, time.Minute)
	mustExecute(t, d, result(svcS, 2, "stopped"))
	wantTypes(t, "service after the downtime", alertTypes(leaseAlerts(d)), domain.NotificationProblem)
}

func TestCancelledMaintenanceDoesNotComeBack(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, maintenanceSlice(), nil)
	mustExecute(t, d, result(hostH, 0, "UP"))
	later(d, fc, 10*time.Minute)
	for id := range d.downtimes {
		mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdCancelDowntime, TargetID: id})
	}
	later(d, fc, 5*time.Minute)
	if d.hosts["h"].InDowntime || len(d.downtimes) != 0 {
		t.Fatalf("the downtime came back: %+v", d.downtimes)
	}
	later(d, fc, 7*24*time.Hour)
	if !d.hosts["h"].InDowntime {
		t.Fatal("no downtime the week after")
	}
}

func TestEndlessMaintenanceIsProlonged(t *testing.T) {
	slice := maintenanceSlice()
	slice.TimePeriods[0].Weekdays = make(map[time.Weekday][]domain.TimeRange)
	for day := time.Sunday; day <= time.Saturday; day++ {
		slice.TimePeriods[0].Weekdays[day] = []domain.TimeRange{{StartMin: 0, EndMin: 24 * 60}}
	}
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	mustExecute(t, d, result(hostH, 0, "UP"))
	for range 40 {
		d.tick()
		if !d.hosts["h"].InDowntime || len(d.downtimes) != 1 {
			t.Fatalf("not in one downtime at %v: %+v", fc.Now(), d.downtimes)
		}
		later(d, fc, 12*time.Hour)
	}
	wantTypes(t, "a single downtime", alertTypes(leaseAlerts(d)), domain.NotificationDowntimeStart)
}

func TestSnapshots(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Services[0].Snapshot = &domain.Snapshot{Command: "c2", Criteria: []string{"c"}, Interval: 10 * time.Minute}
	slice.Services[0].Contacts = nil
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	mustExecute(t, d, result(hostH, 0, "UP"))
	for _, tc := range []struct {
		code, want int
		wait       time.Duration
	}{
		{0, 0, time.Minute}, {1, 0, time.Minute}, {2, 1, time.Minute}, {2, 0, time.Minute}, {2, 0, 9 * time.Minute}, {2, 1, time.Minute},
	} {
		mustExecute(t, d, result(svcS, tc.code, "out"))
		if got := leaseAlerts(d); len(got) != tc.want || (tc.want == 1 && got[0].CommandName != "c2") {
			t.Fatalf("code %d at %v: got %+v, want %d", tc.code, fc.Now(), got, tc.want)
		}
		later(d, fc, tc.wait)
	}
}

func TestSettingsOfHandlersAndTimeouts(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{NoEventHandlersDuringDowntimes: new(true), TimeoutExitStatus: new(1)})
	slice.Services[0].EventHandler, slice.Services[0].EventHandlerEnabled, slice.Services[0].Contacts = "c2", true, nil
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	end := fc.Now().Add(time.Hour)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"), result(svcS, 2, "out"))
	if got := leaseAlerts(d); len(got) != 1 {
		t.Fatalf("the event handler did not run: %+v", got)
	}
	mustExecute(t, d, result(svcS, 0, "OK"))
	leaseAlerts(d)
	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdScheduleDowntime, HostName: "h", ServiceDesc: "s", Author: "alice", EndTime: &end}, result(svcS, 2, "out"))
	if got := leaseAlerts(d); len(got) != 0 {
		t.Fatalf("event handlers are off during downtimes: %+v", got)
	}

	fx := &effects{now: fc.Now()}
	d.mu.Lock()
	d.applyCheckResultLocked(domain.CheckResult{ObjectType: domain.ObjectService, HostName: "h", ServiceDesc: "s", ExitCode: 3, TimedOut: true, CheckTime: fc.Now()}, nil, nil, fx)
	d.concludeAndUnlock(fx)
	if got := d.svcs[svcS.service()].State; got != domain.ServiceWarning {
		t.Fatalf("a check that timed out gives %v", got)
	}
}

func TestContactOnlyWantsWhatMatters(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Contacts[0].MinBusinessImpact = domain.ImpactCritical
	slice.Services[0].BusinessImpact = domain.ImpactCritical
	d, _ := newLoadedScheduler(t, testNow, slice, nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 2, "out"))
	if got := leaseAlerts(d); len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	slice.Services[0].BusinessImpact = domain.ImpactLow
	d, _ = newLoadedScheduler(t, testNow, slice, nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 2, "out"))
	if got := leaseAlerts(d); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}
