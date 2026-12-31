// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func probedSlice() *domain.RealmConfigSlice {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Services[0].MaintenanceCheck = &domain.MaintenanceCheck{Command: "c2", Interval: 10 * time.Minute, RetryInterval: time.Minute}
	return slice
}

// maintenanceChecksOf leases the checks that are due, and returns those about maintenance.
func maintenanceChecksOf(d *Daemon) []domain.CheckRequest {
	var out []domain.CheckRequest
	for _, req := range d.LeaseChecks("p", 100) {
		d.mu.Lock()
		if d.maintenanceChecks.inflight[req.ID] != nil {
			out = append(out, req)
		}
		d.mu.Unlock()
	}
	return out
}

// answerMaintenance runs the maintenance check that must be due.
func answerMaintenance(t *testing.T, d *Daemon, res domain.CheckResult) {
	t.Helper()
	reqs := maintenanceChecksOf(d)
	if len(reqs) != 1 || reqs[0].HostName != "h" || reqs[0].ServiceDesc != "s" {
		t.Fatalf("want one maintenance check, got %+v", reqs)
	}
	res.RequestID, res.ObjectType, res.HostName, res.ServiceDesc = reqs[0].ID, domain.ObjectService, "h", "s"
	d.SubmitResults([]domain.CheckResult{res})
}

func TestMaintenanceCheckOpensProlongsAndEndsADowntime(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, probedSlice(), nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"))
	state := d.svcs[svcS.service()].LastCheck

	later(d, fc, 10*time.Minute)
	answerMaintenance(t, d, domain.CheckResult{ExitCode: 0})
	if d.svcs[svcS.service()].InDowntime || len(maintenanceChecksOf(d)) != 0 {
		t.Fatal("in production, and nothing is due before the next interval")
	}

	later(d, fc, 10*time.Minute)
	answerMaintenance(t, d, domain.CheckResult{ExitCode: 2, Output: "release running"})
	if !d.svcs[svcS.service()].InDowntime {
		t.Fatal("not in downtime")
	}
	wantTypes(t, "start", alertTypes(leaseAlerts(d)), domain.NotificationDowntimeStart)
	if got := d.svcs[svcS.service()]; got.State != domain.ServiceOK || !got.LastCheck.Equal(*state) {
		t.Fatalf("a maintenance check says nothing of the state: %+v", got)
	}

	// Prolonged every minute, far beyond the 30 minutes of the first answer.
	for range 60 {
		later(d, fc, time.Minute)
		answerMaintenance(t, d, domain.CheckResult{ExitCode: 2})
	}
	mustExecute(t, d, result(svcS, 2, "stopped"))
	if !d.svcs[svcS.service()].InDowntime || len(d.downtimes) != 1 || len(leaseAlerts(d)) != 0 {
		t.Fatalf("not in one silent downtime: %+v", d.downtimes)
	}

	later(d, fc, time.Minute)
	answerMaintenance(t, d, domain.CheckResult{ExitCode: 0})
	if d.svcs[svcS.service()].InDowntime {
		t.Fatal("still in downtime")
	}
	if got := alertTypes(leaseAlerts(d)); len(got) == 0 || got[0] != domain.NotificationDowntimeEnd {
		t.Fatalf("the end was not told: %v", got)
	}
}

func TestMaintenanceCheckThatBreaksNeverSilences(t *testing.T) {
	for name, res := range map[string]domain.CheckResult{
		"crash":   {ExitCode: 1},
		"unknown": {ExitCode: 3},
		"timeout": {ExitCode: 2, TimedOut: true},
	} {
		t.Run(name, func(t *testing.T) {
			d, fc := newLoadedScheduler(t, testNow, probedSlice(), nil)
			later(d, fc, 10*time.Minute)
			answerMaintenance(t, d, res)
			if d.svcs[svcS.service()].InDowntime {
				t.Fatal("in downtime")
			}
		})
	}
}

func TestMaintenanceEndsWhenItsCheckIsSilent(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, probedSlice(), nil)
	later(d, fc, 10*time.Minute)
	answerMaintenance(t, d, domain.CheckResult{ExitCode: 2})
	later(d, fc, 29*time.Minute)
	if !d.svcs[svcS.service()].InDowntime {
		t.Fatal("ended too early")
	}
	later(d, fc, 2*time.Minute)
	if d.svcs[svcS.service()].InDowntime {
		t.Fatal("no answer for three intervals: the downtime must end")
	}
}

func TestMaintenanceCheckRespectsPeriodsAndReloads(t *testing.T) {
	slice := probedSlice()
	slice.Services[0].MaintenanceCheck.Period = "sunday-night"
	slice.TimePeriods = maintenanceSlice().TimePeriods
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	later(d, fc, time.Minute)
	if got := maintenanceChecksOf(d); len(got) != 0 {
		t.Fatalf("out of its period: %+v", got)
	}
	later(d, fc, 20*time.Minute)
	reqs := maintenanceChecksOf(d)
	if len(reqs) != 1 {
		t.Fatalf("got %+v", reqs)
	}

	// Its lease survives a reload, and a configuration without the check forgets it.
	mustReload(t, d, "again", slice)
	if got := maintenanceChecksOf(d); len(got) != 0 {
		t.Fatalf("leased twice: %+v", got)
	}
	mustReload(t, d, "without", oneOfEach(domain.GlobalSettings{}))
	d.SubmitResults([]domain.CheckResult{{RequestID: reqs[0].ID, ObjectType: domain.ObjectService, HostName: "h", ServiceDesc: "s", ExitCode: 2}})
	later(d, fc, 20*time.Minute)
	if d.svcs[svcS.service()].InDowntime || len(maintenanceChecksOf(d)) != 0 {
		t.Fatal("the check was removed from the configuration")
	}
}
