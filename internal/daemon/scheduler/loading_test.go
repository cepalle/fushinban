// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestTimeperiodsAreReadInUseTimezone(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{UseTimezone: "Europe/Paris"})
	slice.TimePeriods = []domain.TimePeriod{{
		Name:     "work",
		Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: {{StartMin: 9 * 60, EndMin: 17 * 60}}},
	}}
	slice.Hosts[0].CheckPeriod, slice.Services[0].CheckPeriod = "work", "work"
	d, fc := newLoadedScheduler(t, time.Date(2026, 6, 1, 6, 30, 0, 0, time.UTC), slice, nil) // 08:30 in Paris
	fc.Advance(10 * time.Second)
	if got := d.LeaseChecks("p", 10); len(got) != 0 {
		t.Fatalf("08:30 in Paris is out of 09:00-17:00, got %+v", got)
	}
	opening := time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC)
	if got := d.hosts["h"].NextCheck; got == nil || !got.Equal(opening) {
		t.Fatalf("next check at %v, want 09:00 in Paris", got)
	}
	fc.Set(opening)
	if got := d.LeaseChecks("p", 10); len(got) != 2 {
		t.Fatalf("09:00 in Paris: expected both checks, got %+v", got)
	}
}

func TestNextCheckAcrossRestarts(t *testing.T) {
	soon, late := testNow.Add(40*time.Second), testNow.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		keep  *bool
		saved time.Time
		kept  bool
	}{
		{"by default, checks start again", nil, soon, false},
		{"use_retained_scheduling_info", new(true), soon, true},
		{"too far away for the interval", new(true), late, false},
	} {
		saved := tc.saved
		snap := domain.RetentionSnapshot{Hosts: []domain.HostStatus{{Name: "h", State: domain.HostUp, StateType: domain.StateHard, ActiveChecksEnabled: true, NextCheck: &saved, UpdatedAt: testNow}}}
		d := newHydratedScheduler(t, oneOfEach(domain.GlobalSettings{UseRetainedSchedulingInfo: tc.keep}), &snap, nil)
		if got := d.queuedKeys[hostH].dueAt; got.Equal(saved) != tc.kept || got.After(testNow.Add(time.Minute)) {
			t.Errorf("%s: due at %v, saved %v", tc.name, got, saved)
		}
	}
}

// newHydratedScheduler starts a Scheduler that reads snap from its Broker. When down is not nil,
// the Broker fails for as long as it holds true.
func newHydratedScheduler(t *testing.T, slice *domain.RealmConfigSlice, snap *domain.RetentionSnapshot, down *atomic.Bool) *Daemon {
	t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down != nil && down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		rpc.WriteJSON(w, http.StatusOK, snap)
	}))
	t.Cleanup(broker.Close)
	d, _ := newLoadedScheduler(t, testNow, nil, nil)
	d.setTestBroker(t, broker.URL, slice)
	return d
}

func (d *Daemon) setTestBroker(t *testing.T, url string, slice *domain.RealmConfigSlice) {
	t.Helper()
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		Active: true, ConfigHash: "h", LeaderEpoch: 1, SchedulerEpoch: 1, Slice: slice, Peers: rpc.PeerDirectory{BrokerURL: url},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
}

// Checks go on while the Brokers are away. Once they are back, what they saved completes what
// happened in the meantime and replaces nothing more recent.
func TestCatchingUpAfterABrokerOutage(t *testing.T) {
	before, notified := testNow.Add(-time.Hour), testNow.Add(-50*time.Minute)
	saved := func(name string, state domain.HostState) domain.HostStatus {
		return domain.HostStatus{
			Name: name, State: state, LastHardState: state, StateType: domain.StateHard, Attempt: 1, ActiveChecksEnabled: true,
			PassiveChecksEnabled: true, NotificationsEnabled: name != "muted", UpdatedAt: before, LastCheck: &before,
			ProblemStartedAt: &before, LastNotification: &notified, NotificationNumber: 1, Acknowledged: state.IsProblem(),
		}
	}
	ack := func(host string) domain.Acknowledgement {
		return domain.Acknowledgement{ID: "ack-" + host, ObjectType: domain.ObjectHost, HostName: host, Author: "bob", Sticky: true, Active: true, CreatedAt: before}
	}
	snap := domain.RetentionSnapshot{
		Hosts: []domain.HostStatus{saved("h", domain.HostDown), saved("recovered", domain.HostDown), saved("unchecked", domain.HostDown), saved("muted", domain.HostUp), saved("broken", domain.HostUp)},
		Downtimes: []domain.Downtime{{ID: "dt", ObjectType: domain.ObjectHost, HostName: "unchecked", Fixed: true,
			StartTime: before, StartedAt: &before, EndTime: testNow.Add(time.Hour), Active: true}},
		Acknowledgements: []domain.Acknowledgement{ack("recovered"), ack("unchecked")},
	}
	slice := oneOfEach(domain.GlobalSettings{})
	for _, name := range []string{"recovered", "unchecked", "muted", "broken"} {
		host := slice.Hosts[0]
		host.Name = name
		slice.Hosts = append(slice.Hosts, host)
	}
	var down atomic.Bool
	down.Store(true)
	d := newHydratedScheduler(t, slice, &snap, &down)
	if !d.Degraded() {
		t.Fatal("expected the degraded mode without any Broker")
	}
	mustExecute(t, d, result(hostH, 1, "DOWN again"), result(hostCheckKey("recovered"), 0, "UP"), result(hostCheckKey("broken"), 1, "DOWN"),
		domain.ExternalCommand{Kind: domain.CmdDisablePassiveChecks, HostName: "recovered"})

	down.Store(false)
	url := d.getBrokerURLs()[0]
	d.setTestBroker(t, url, slice)
	h, recovered, unchecked := d.hosts["h"], d.hosts["recovered"], d.hosts["unchecked"]
	if h.Output != "DOWN again" {
		t.Fatalf("the last result of h is lost: %+v", h)
	}
	if h.State != domain.HostDown || h.NotificationNumber != 1 || h.LastNotification == nil || !h.ProblemStartedAt.Equal(before) {
		t.Fatalf("contacts already knew about h: %+v", h)
	}
	if d.hosts["muted"].NotificationsEnabled {
		t.Fatal("an operator had turned off the notifications of that host")
	}
	if recovered.State != domain.HostUp || recovered.Acknowledged || recovered.PassiveChecksEnabled {
		t.Fatalf("recovered went back in time: %+v", recovered)
	}
	if unchecked.State != domain.HostDown || !unchecked.Acknowledged || !unchecked.InDowntime {
		t.Fatalf("unchecked must be as saved: %+v", unchecked)
	}
	if len(d.acks) != 1 {
		t.Fatalf("acknowledgements: %+v", d.acks)
	}
	// Contacts hear about what they do not know yet, and only about that.
	told := make(map[string]domain.NotificationType)
	for _, a := range leaseAlerts(d) {
		if a.Kind == domain.NotificationKindNotification {
			told[a.HostName] = a.NotificationType
		}
	}
	if len(told) != 2 || told["recovered"] != domain.NotificationRecovery || told["broken"] != domain.NotificationProblem {
		t.Fatalf("alerts sent: %v", told)
	}
}

func TestReloadForgetsRemovedObjects(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	mustExecute(t, d, result(svcS, 2, "CRIT"), change(svcS, domain.AttrMaxCheckAttempts, "4"),
		domain.ExternalCommand{Kind: domain.CmdAcknowledge, HostName: "h", ServiceDesc: "s", Author: "bob", Comment: "on it"},
		domain.ExternalCommand{Kind: domain.CmdAddComment, HostName: "h", ServiceDesc: "s", Author: "bob", Comment: "note"},
		downtime("dt", func(c *domain.ExternalCommand) { c.ObjectType, c.ServiceDesc = domain.ObjectService, "s" }))
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Services = nil
	mustReload(t, d, "v2", slice)
	if len(d.svcs)+len(d.acks)+len(d.comments)+len(d.downtimes)+len(d.overrides)+len(d.counts.standings) != 1 { // the host is pending
		t.Fatalf("left behind: %v %v %v %v %v %v", d.svcs, d.acks, d.comments, d.downtimes, d.overrides, d.counts.standings)
	}
}

func TestFlappingEndsWithFlapDetection(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Hosts[0].FlapDetectionEnabled = true
	d, _ := newLoadedScheduler(t, testNow, slice, nil)
	d.mu.Lock()
	d.hosts["h"].Flapping, d.hosts["h"].PercentStateChange = true, 50
	d.mu.Unlock()
	mustReload(t, d, "v2", oneOfEach(domain.GlobalSettings{}))
	if d.hosts["h"].Flapping {
		t.Fatal("a flapping host whose flap detection is off would never alert again")
	}
	if got := alertTypes(leaseAlerts(d)); len(got) != 1 || got[0] != domain.NotificationFlappingDisabled {
		t.Fatalf("expected FLAPPING_DISABLED, got %v", got)
	}
}

func TestColdBootSchedulesParentsBeforeChildrenAndHoldsUntilParentKnown(t *testing.T) {
	makeSlice := func() *domain.RealmConfigSlice {
		return &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify", CommandLine: "builtin://notify_log"},
			},
			Contacts: []domain.Contact{{
				Name:                     "sre",
				HostNotificationsEnabled: true,
				HostNotificationOptions:  []string{"d", "u", "r"},
				HostNotificationCommands: []string{"notify"},
			}},
			Hosts: []domain.Host{
				// Deliberately put child alphabetically before parent (just like checkout-worker-01 vs payment-gw-01).
				{Name: "a-child", Parents: []string{"z-parent"}, CheckCommand: "chk", CheckInterval: 10 * time.Second, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r"}, Contacts: []string{"sre"}, Realm: "All"},
				{Name: "z-parent", CheckCommand: "chk", CheckInterval: 10 * time.Second, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r"}, Contacts: []string{"sre"}, Realm: "All"},
			},
		}
	}

	// 1. Cold-boot startup schedule must queue parent strictly before child.
	d, clk := newLoadedScheduler(t, testNow, makeSlice(), nil)
	d.mu.Lock()
	parentDue := d.queuedKeys[hostCheckKey("z-parent")].dueAt
	childDue := d.queuedKeys[hostCheckKey("a-child")].dueAt
	d.mu.Unlock()
	if !parentDue.Before(childDue) {
		t.Fatalf("expected parent due before child at cold boot, got parent=%v child=%v", parentDue, childDue)
	}

	// 2. Even if child finishes DOWN first while active parent is still PENDING, hold child's alert;
	//    once parent finishes DOWN, ONLY parent alerts (zero premature alert for child).
	d.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost, HostName: "a-child", ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true,
	}})
	if acts := leaseAlerts(d); len(acts) != 0 {
		t.Fatalf("expected child alert held while active parent is PENDING, got %+v", acts)
	}
	d.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost, HostName: "z-parent", ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true,
	}})
	acts := leaseAlerts(d)
	if len(acts) != 1 || acts[0].HostName != "z-parent" || acts[0].NotificationType != domain.NotificationProblem {
		t.Fatalf("expected only parent PROBLEM alert after parent confirmed DOWN, got %+v", acts)
	}

	// 3. When parent resolves UP instead, the held child is immediately promoted and alerts DOWN.
	d2, clk2 := newLoadedScheduler(t, testNow, makeSlice(), nil)
	d2.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost, HostName: "a-child", ExitCode: 2, Output: "DOWN", CheckTime: clk2.Now(), Passive: true,
	}})
	if acts2 := leaseAlerts(d2); len(acts2) != 0 {
		t.Fatalf("expected child alert held while parent PENDING, got %+v", acts2)
	}
	d2.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost, HostName: "z-parent", ExitCode: 0, Output: "UP", CheckTime: clk2.Now(), Passive: true,
	}})
	acts2 := leaseAlerts(d2)
	if len(acts2) != 1 || acts2[0].HostName != "a-child" || acts2[0].NotificationType != domain.NotificationProblem {
		t.Fatalf("expected held child PROBLEM alert once parent confirmed UP, got %+v", acts2)
	}
}
