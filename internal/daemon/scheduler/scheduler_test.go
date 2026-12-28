// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestScheduler_LeaseFSMBPRuleAndCommands(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s := New(Options{Name: "sched-1", Realm: "All", Clock: clk, SuppressImpactAlerts: true})

	s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h1",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{
				{Name: "gw-1", Alias: "gw-1", Address: "10.0.0.1", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, BusinessImpact: domain.ImpactHigh, Realm: "All"},
				{Name: "worker-1", Alias: "worker-1", Address: "10.0.0.2", Parents: []string{"gw-1"}, CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, BusinessImpact: domain.ImpactCritical, Realm: "All"},
			},
			Services: []domain.Service{
				{HostName: "gw-1", Description: "Link", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, BusinessImpact: domain.ImpactHigh, Realm: "All"},
				{HostName: "gw-1", Description: "Checkout BP", BPRule: "gw-1,Link", MaxCheckAttempts: 1, NotificationsEnabled: true, BusinessImpact: domain.ImpactCritical, Realm: "All"},
			},
			Commands: []domain.Command{
				{Name: "chk_ok", CommandLine: "builtin://check_dummy 0 OK"},
			},
			Contacts: []domain.Contact{
				{Name: "oncall", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"}},
			},
		},
	})

	// Advance past startup spread so all checks are due.
	clk.Advance(5 * time.Second)
	checks := s.LeaseChecks("poller-1", 10)
	if len(checks) != 3 {
		t.Fatalf("expected 3 leased checks (2 hosts + 1 non-BP service), got %d", len(checks))
	}

	// Simulate gw-1 down, worker-1 down (becomes UNREACHABLE impact), Link critical (becomes impact), BP critical.
	var results []domain.CheckResult
	for _, c := range checks {
		results = append(results, domain.CheckResult{
			RequestID: c.ID, ObjectType: c.ObjectType, HostName: c.HostName, ServiceDesc: c.ServiceDesc,
			ExitCode: 2, Output: "CRITICAL", CheckTime: clk.Now(),
		})
	}
	s.SubmitResults(results)

	batch := s.FetchBroks(0, 100)
	if len(batch.Broks) == 0 {
		t.Fatal("expected emitted broks")
	}

	// Check ack command
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "gw-1",
		Author: "alice", Comment: "investigating", Notify: true,
	}); err != nil {
		t.Fatalf("ack command failed: %v", err)
	}
	// Check downtime command
	start := clk.Now()
	end := start.Add(time.Hour)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "gw-1",
		Author: "alice", Comment: "maintenance", StartTime: &start, EndTime: &end,
	}); err != nil {
		t.Fatalf("downtime command failed: %v", err)
	}

	// Inspect internal statuses
	gw := s.hosts["gw-1"]
	if !gw.IsProblem || !gw.Acknowledged || !gw.InDowntime || gw.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("unexpected gw-1 status: %+v", gw)
	}
	w1 := s.hosts["worker-1"]
	if w1.State != domain.HostUnreachable || !w1.IsImpact {
		t.Fatalf("unexpected worker-1 status: %+v", w1)
	}
	bp := s.svcs[domain.ServiceKey{HostName: "gw-1", Description: "Checkout BP"}]
	if bp.State != domain.ServiceCritical || !bp.IsImpact {
		t.Fatalf("unexpected bp service status: %+v", bp)
	}
}
