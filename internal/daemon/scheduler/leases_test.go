// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// The state given to a skipped check goes through the state machine: history, business rules and
// notifications follow, as for any change of state.
func TestSkippedCheckChangesTheStateLikeAResult(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{HostDownDisableServiceChecks: new(true), ServiceSkipCheckHostDownStatus: new(2)})
	slice.Services = append(slice.Services, domain.Service{HostName: "h", Description: "bp", BPRule: "h,s", MaxCheckAttempts: 1})
	d, fc := newLoadedScheduler(t, testNow, slice, func(o *Options) { o.SuppressImpactAlerts = false })
	mustExecute(t, d, result(svcS, 0, "OK"), result(hostH, 1, "DOWN"))
	if got := leaseAlerts(d); len(got) != 1 {
		t.Fatalf("expected the PROBLEM of the host, got %+v", got)
	}
	lastCheck := *d.svcs[svcS.service()].LastCheck
	cursor := d.LastBrokSeq()

	fc.Advance(10 * time.Second)
	for _, c := range d.LeaseChecks("p", 10) {
		if c.ServiceDesc == "s" {
			t.Fatalf("the check of a service of a host that is down was not skipped: %+v", c)
		}
	}
	st := d.svcs[svcS.service()]
	if st.State != domain.ServiceCritical || st.StateType != domain.StateHard || !strings.HasPrefix(st.Output, "Check skipped: ") {
		t.Fatalf("unexpected status: %+v", st)
	}
	if !st.LastCheck.Equal(lastCheck) {
		t.Fatalf("no check ran, but last_check went from %v to %v", lastCheck, st.LastCheck)
	}
	if bp := d.svcs[domain.ServiceKey{HostName: "h", Description: "bp"}]; bp.State != domain.ServiceCritical {
		t.Fatalf("the business rule did not follow: %v", bp.State)
	}
	history := 0
	for _, b := range d.FetchBroks(cursor, 100).Broks {
		if b.Type == domain.BrokStateHistory {
			history++
		}
	}
	if history == 0 {
		t.Fatal("no trace of the change in the history")
	}
	if got := leaseAlerts(d); len(got) != 0 {
		t.Fatalf("contacts already know that the host is down, got %+v", got)
	}
	if next := d.queuedKeys[svcS]; next == nil || !next.dueAt.After(fc.Now()) {
		t.Fatal("the next try is not planned")
	}
}

func TestStoppedExecutionOnlyPostponesChecks(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	mustExecute(t, d, onProgram(domain.CmdDisableChecks))
	fc.Advance(10 * time.Second)
	if got := d.LeaseChecks("p", 10); len(got) != 0 {
		t.Fatalf("checks are off, got %+v", got)
	}
	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "h"})
	if got := d.LeaseChecks("p", 10); len(got) != 1 {
		t.Fatalf("a forced check runs anyway, got %+v", got)
	}
	mustExecute(t, d, onProgram(domain.CmdEnableChecks))
	fc.Advance(2 * time.Minute)
	if got := d.LeaseChecks("p", 10); len(got) != 2 {
		t.Fatalf("checks must go on by themselves, got %+v", got)
	}
}

// Only the word of the Poller tells that a plugin was cut short.
func TestTimeoutStateNeedsATimeout(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{ServiceCheckTimeoutState: "o"}), nil)
	mustExecute(t, d, result(svcS, 2, "CRITICAL - 14 backups timed out"))
	if got := d.svcs[svcS.service()].State; got != domain.ServiceCritical {
		t.Fatalf("a real answer was rewritten to %v because of its text", got)
	}
	cut := result(svcS, 3, "no answer")
	cut.TimedOut = true
	mustExecute(t, d, cut)
	if got := d.svcs[svcS.service()].State; got != domain.ServiceOK {
		t.Fatalf("service_check_timeout_state=o, got %v", got)
	}
}

func TestUserMacrosStayOutOfTheEnvironment(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{EnableEnvironmentMacros: new(true)})
	slice.UserMacros = map[string]string{"$USER3$": "s3cr3t"}
	slice.Commands[0].CommandLine = "/bin/check -H $HOSTNAME$"
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	fc.Advance(10 * time.Second)
	checks := d.LeaseChecks("p", 10)
	if len(checks) != 2 || checks[0].Env["NAGIOS_HOSTNAME"] != "h" {
		t.Fatalf("expected the macros in the environment: %+v", checks)
	}
	for name, value := range checks[0].Env {
		if strings.Contains(value, "s3cr3t") {
			t.Fatalf("%s given to a command that does not use it", name)
		}
	}
}

// The totals behind $TOTALHOSTSDOWN$ and the like are kept up to date step by step. Whatever
// happens, they must be what counting again gives.
func TestStateCountsFollowEveryChange(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	child := slice.Hosts[0]
	child.Name, child.Parents = "child", []string{"h"}
	slice.Hosts = append(slice.Hosts, child)
	d, fc := newLoadedScheduler(t, testNow, slice, nil)
	keys := []checkKey{hostH, svcS, hostCheckKey("child")}
	rng := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a reproducible test
	kinds := []domain.ExternalCommandKind{
		domain.CmdAcknowledge, domain.CmdRemoveAck, domain.CmdDisableChecks, domain.CmdEnableChecks, domain.CmdScheduleDowntime, domain.CmdCancelDowntimes,
	}
	for step := range 400 {
		key := keys[rng.IntN(len(keys))]
		cmd := result(key, rng.IntN(4), "x")
		if rng.IntN(2) == 0 {
			end := fc.Now().Add(time.Duration(rng.IntN(5)) * time.Minute)
			cmd = domain.ExternalCommand{Kind: kinds[rng.IntN(len(kinds))], HostName: key.hostName, ServiceDesc: key.svcDesc, Author: "bob", Comment: "x"}
			if cmd.Kind == domain.CmdScheduleDowntime {
				cmd.EndTime = &end
			}
		}
		_ = d.ExecuteCommand(cmd) // some are refused: nothing to cancel, or a downtime of no time
		fc.Advance(time.Duration(rng.IntN(60)) * time.Second)
		d.tick()

		d.mu.Lock()
		kept := *d.summaryStatsLocked()
		d.recountStatesLocked()
		counted := *d.summaryStatsLocked()
		d.mu.Unlock()
		if kept != counted {
			t.Fatalf("after step %d (%s on %s):\nkept    %+v\ncounted %+v", step, cmd.Kind, key, kept, counted)
		}
	}
}

func TestIDSequence(t *testing.T) {
	a, b := newIDSequence("scheduler-1"), newIDSequence("scheduler-2")
	seen := make(map[uint64]bool)
	last := uint64(0)
	for i := range 1000 {
		now := testNow.Add(-time.Duration(i) * time.Millisecond) // a clock set back
		id := a.next(now)
		if id <= last || id >= 1<<53 {
			t.Fatalf("id %d after %d", id, last)
		}
		last = id
		seen[id] = true
		if other := b.next(now); seen[other] {
			t.Fatalf("both schedulers gave %d", other)
		}
	}
	restarted := newIDSequence("scheduler-1")
	if id := restarted.next(testNow.Add(time.Second)); id <= last {
		t.Fatalf("after a restart: %d, before: %d", id, last)
	}
}

// A result that waited on a Poller during a cut tells nothing about the present: only its performance
// data is kept, at the time of the check. One whose lease still runs counts as any other.
func TestReplayedResultsNeverChangeAStateThatMovedOn(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	fc.Advance(10 * time.Second)
	byID := make(map[string]domain.CheckRequest)
	for _, c := range d.LeaseChecks("p", 10) {
		byID[c.ServiceDesc] = c
	}
	answer := func(c domain.CheckRequest, at time.Time) domain.CheckResult {
		return domain.CheckResult{RequestID: c.ID, ObjectType: c.ObjectType, HostName: c.HostName, ServiceDesc: c.ServiceDesc,
			ExitCode: 2, Output: "CRITICAL", PerfdataRaw: "load=4", CheckTime: at}
	}
	points := func(since uint64) (times []time.Time) {
		for _, b := range d.FetchBroks(since, 100).Broks {
			if b.Type == domain.BrokPerfdata {
				var batch domain.PerfdataBatchPayload
				if err := json.Unmarshal(b.Payload, &batch); err != nil {
					t.Fatal(err)
				}
				for _, p := range batch.Points {
					times = append(times, p.Time)
				}
			}
		}
		return times
	}

	// The lease of the service has ended, and its number now belongs to another check.
	checkedAt := fc.Now()
	late := answer(byID["s"], checkedAt)
	late.RequestID = byID[""].ID
	cursor := d.LastBrokSeq()
	d.SubmitReplayedResults([]domain.CheckResult{late})
	if st := d.svcs[svcS.service()]; st.State == domain.ServiceCritical {
		t.Fatal("a late result changed the state")
	}
	if got := points(cursor); len(got) != 1 || !got[0].Equal(checkedAt) {
		t.Fatalf("performance data at %v, want one point at %v", got, checkedAt)
	}
	if d.inflight[byID[""].ID] == nil {
		t.Fatal("a late result ended the lease of another check")
	}

	d.SubmitReplayedResults([]domain.CheckResult{answer(byID["s"], checkedAt)})
	if st := d.svcs[svcS.service()]; st.State != domain.ServiceCritical {
		t.Fatalf("a result whose lease runs was ignored: %v", st.State)
	}

	// The answer of the Scheduler was lost, and the Poller sends the same result again.
	cursor = d.LastBrokSeq()
	d.SubmitReplayedResults([]domain.CheckResult{answer(byID["s"], checkedAt)})
	if got := points(cursor); len(got) != 0 {
		t.Fatalf("the performance data of one check is stored twice: %v", got)
	}
	if got := leaseAlerts(d); len(got) > 1 {
		t.Fatalf("one problem gave %d alerts", len(got))
	}
}
