// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// dueAfter postpones every check by an hour, then returns which ones are due at once after act.
func dueAfter(t *testing.T, d *Daemon, now time.Time, act func()) map[string]bool {
	t.Helper()
	d.mu.Lock()
	for key, it := range d.queuedKeys {
		d.rescheduleLocked(key, it.route, now.Add(time.Hour))
	}
	d.mu.Unlock()
	act()
	due := make(map[string]bool)
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, it := range d.queuedKeys {
		if !it.dueAt.After(now) {
			due[key.String()] = true
		}
	}
	return due
}

func relatedSlice(gs domain.GlobalSettings) *domain.RealmConfigSlice {
	slice := oneOfEach(gs)
	host := func(name string, parents ...string) domain.Host {
		return domain.Host{
			Name: name, Parents: parents, CheckCommand: "c", CheckInterval: time.Hour, RetryInterval: time.Hour, MaxCheckAttempts: 3,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true,
		}
	}
	slice.Hosts = []domain.Host{host("router"), host("h", "router"), host("child", "h"), host("master")}
	slice.Services = nil
	for _, name := range []string{"s", "db"} {
		slice.Services = append(slice.Services, domain.Service{
			HostName: "h", Description: name, CheckCommand: "c", CheckInterval: time.Hour, RetryInterval: time.Hour, MaxCheckAttempts: 3,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true,
		})
	}
	slice.HostDependencies = []domain.HostDependency{{HostName: "master", DependentHostName: "h", NotificationFailureCriteria: []string{"d"}}}
	slice.ServiceDependencies = []domain.ServiceDependency{{
		HostName: "h", ServiceDescription: "db", DependentHostName: "h", DependentServiceDescription: "s", NotificationFailureCriteria: []string{"c"},
	}}
	return slice
}

func checked(host, svc string, code int) domain.ExternalCommand {
	obj := domain.ObjectHost
	if svc != "" {
		obj = domain.ObjectService
	}
	return domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: obj, HostName: host, ServiceDesc: svc, ExitCode: code, Output: "x"}
}

func TestRelatedObjectsAreCheckedAtOnce(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, relatedSlice(domain.GlobalSettings{PassiveHostChecksAreSoft: new(true)}), nil)
	for _, h := range []string{"router", "h", "child", "master"} {
		mustExecute(t, d, checked(h, "", 0))
	}
	step := func(what string, want string, cmd domain.ExternalCommand) {
		t.Helper()
		fc.Advance(time.Minute)
		if got := fmt.Sprint(dueAfter(t, d, fc.Now(), func() { mustExecute(t, d, cmd) })); got != want {
			t.Errorf("%s: checks due at once: %s, want %s", what, got, want)
		}
	}
	step("a host goes down", "map[host child:true host router:true]", checked("h", "", 1))
	step("next attempt, the last before contacts are told", "map[host master:true]", checked("h", "", 1))
	mustExecute(t, d, checked("router", "", 1), checked("child", "", 1))
	step("a host is back", "map[host child:true host router:true]", checked("h", "", 0))
	step("a service fails", "map[host h:true]", checked("h", "s", 2))
	step("next attempt of a service", "map[host h:true service h/db:true]", checked("h", "s", 2))
	step("its state is final", "map[host h:true]", checked("h", "s", 2))
}

func TestPredictiveChecksCanBeOff(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, relatedSlice(domain.GlobalSettings{
		PassiveHostChecksAreSoft: new(true), PredictiveHostDependencyChecks: new(false), PredictiveServiceDependencyChecks: new(false), CachedHostCheckHorizon: time.Hour,
	}), nil)
	mustExecute(t, d, checked("h", "", 0), checked("h", "", 1), checked("h", "s", 2))
	fc.Advance(time.Minute)
	if due := dueAfter(t, d, fc.Now(), func() { mustExecute(t, d, checked("h", "", 1), checked("h", "s", 2)) }); len(due) != 0 {
		t.Errorf("checks due at once: %v", due)
	}
}

func TestScheduleIsSmoothed(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{AutoRescheduleInterval: 30 * time.Second, AutoRescheduleWindow: 100 * time.Second})
	for i := range 9 {
		s := slice.Services[0]
		s.Description = fmt.Sprintf("s%d", i)
		slice.Services = append(slice.Services, s)
	}
	slice.Services[1].CheckInterval = time.Hour
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	fc.Advance(time.Minute)
	now := fc.Now()
	d.mu.Lock()
	for key, it := range d.queuedKeys {
		d.rescheduleLocked(key, it.route, now.Add(50*time.Second))
	}
	far := serviceCheckKey(domain.ServiceKey{HostName: "h", Description: "s0"})
	d.rescheduleLocked(far, d.queuedKeys[far].route, now.Add(time.Hour))
	d.mu.Unlock()
	d.tick()

	d.mu.Lock()
	defer d.mu.Unlock()
	seen := make(map[time.Duration]bool)
	for key, it := range d.queuedKeys {
		in := it.dueAt.Sub(now)
		if key == far {
			if in != time.Hour {
				t.Errorf("a check out of the window moved to %s", in)
			}
			continue
		}
		seen[in] = true
		if st, _ := d.statusLocked(key); !(*st.nextCheck).Equal(it.dueAt) {
			t.Errorf("%s: next check %s, planned at %s", key, *st.nextCheck, it.dueAt)
		}
	}
	for i := range 10 {
		if at := 5*time.Second + time.Duration(i)*10*time.Second; !seen[at] {
			t.Errorf("nothing planned after %s: %v", at, seen)
		}
	}
}

func TestClockChange(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	mustExecute(t, d, checked("h", "s", 2))
	d.tick()
	fc.Advance(24 * time.Hour) // elapsed for good: nothing to correct
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.svcs[svcS.service()]
	before := *st.LastNotification
	d.noteClockLocked(&effects{now: fc.Now()})
	if !st.LastNotification.Equal(before) {
		t.Fatal("time that elapsed was taken for a change of the clock")
	}

	planned := d.queuedKeys[svcS].dueAt
	d.followClockLocked(clockChange{now: fc.Now(), by: -time.Hour})
	if got := *st.LastNotification; !got.Equal(before.Add(-time.Hour)) {
		t.Errorf("last notification at %s", got)
	}
	if got := d.queuedKeys[svcS].dueAt; !got.Equal(planned.Add(-time.Hour)) || !st.NextCheck.Equal(got) {
		t.Errorf("planned at %s, next check %s, it was %s", got, st.NextCheck, planned)
	}
	if st.LastCheck == st.LastStateChange {
		t.Error("two moments share their storage")
	}

	// A moment read from the clock while it ran is worked out from the time elapsed since.
	read := time.Now()
	c := clockChange{now: read.Add(time.Minute), by: time.Hour}
	if got := c.shift(read); !got.Equal(read) {
		t.Errorf("a moment of this process moved by %s", got.Sub(read))
	}
}

func TestSchedulingHorizon(t *testing.T) {
	for _, c := range []struct {
		name    string
		horizon time.Duration
		age     time.Duration
		kept    bool
	}{
		{"recent", 0, 10 * time.Minute, true},
		{"too old", 0, 20 * time.Minute, false},
		{"longer horizon", time.Hour, 20 * time.Minute, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{UseRetainedSchedulingInfo: new(true), RetentionSchedulingHorizon: c.horizon}), nil)
			next := testNow.Add(37 * time.Second)
			ld := d.newLoading(&domain.RetentionSnapshot{Services: []domain.ServiceStatus{{
				HostName: "h", Description: "s", NextCheck: &next, UpdatedAt: testNow.Add(-c.age),
			}}}, &takeover{})
			d.mu.Lock()
			defer d.mu.Unlock()
			live, _ := d.statusLocked(svcS)
			d.restoreLocked(svcS, &live, false, time.Time{}, ld)
			if got := (*live.nextCheck).Equal(next); got != c.kept {
				t.Errorf("planned time kept: %v, want %v", got, c.kept)
			}
		})
	}
}
