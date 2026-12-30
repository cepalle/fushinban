// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func boolPtr(b bool) *bool { return &b }

func intPtr(v int) *int { return &v }

func newLoadedScheduler(t *testing.T, now time.Time, slice *domain.RealmConfigSlice, optsMod func(*Options)) (*Daemon, *clock.FakeClock) {
	t.Helper()
	fc := clock.NewFake(now)
	opts := Options{
		Name:                 "sched-w2",
		Realm:                "All",
		Clock:                fc,
		SuppressImpactAlerts: true,
	}
	if optsMod != nil {
		optsMod(&opts)
	}
	d, err := New(opts)
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	t.Cleanup(d.Close)
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		Active:         true,
		ConfigHash:     "w2-hash",
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice:          slice,
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	return d, fc
}

// testNow is a Monday.
var testNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// oneOfEach is a configuration with a host, a service on it, a contact and a command.
func oneOfEach(gs domain.GlobalSettings) *domain.RealmConfigSlice {
	return &domain.RealmConfigSlice{
		Realm:          "All",
		GlobalSettings: gs,
		Hosts: []domain.Host{{
			Name: "h", CheckCommand: "c", CheckInterval: time.Minute, MaxCheckAttempts: 1,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice"},
		}},
		Services: []domain.Service{{
			HostName: "h", Description: "s", CheckCommand: "c", CheckInterval: time.Minute, MaxCheckAttempts: 1,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice"},
		}},
		Commands: []domain.Command{
			{Name: "c", CommandLine: "builtin://dummy 0 ok"},
			{Name: "c2", CommandLine: "builtin://dummy 1 warn"},
			{Name: "notify", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name: "alice", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true,
			HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"},
		}},
	}
}

var (
	hostH = hostCheckKey("h")
	svcS  = serviceCheckKey(domain.ServiceKey{HostName: "h", Description: "s"})
)

func mustExecute(t *testing.T, d *Daemon, cmds ...domain.ExternalCommand) {
	t.Helper()
	for _, cmd := range cmds {
		if err := d.ExecuteCommand(cmd); err != nil {
			t.Fatalf("command %s (%s %s): %v", cmd.Kind, cmd.HostName, cmd.ServiceDesc, err)
		}
	}
}

// result is a passive check result.
func result(key checkKey, code int, output string) domain.ExternalCommand {
	return domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: key.objectType, HostName: key.hostName, ServiceDesc: key.svcDesc,
		ExitCode: code, Output: output,
	}
}

func mustReload(t *testing.T, d *Daemon, hash string, slice *domain.RealmConfigSlice) {
	t.Helper()
	if err := d.ApplyConfig(rpc.PushConfigRequest{Active: true, ConfigHash: hash, LeaderEpoch: 1, SchedulerEpoch: 1, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig %s: %v", hash, err)
	}
}

// leaseAlerts takes the alerts waiting and reports them sent.
func leaseAlerts(d *Daemon, tags ...string) []domain.NotificationRequest {
	var all []domain.NotificationRequest
	for {
		batch := d.LeaseActionsForRealmAndTags("rx", "All", tags, 50)
		if len(batch) == 0 {
			return all
		}
		for _, a := range batch {
			all = append(all, a)
			d.SubmitActionResults([]domain.NotificationResult{{RequestID: a.ID, Attempt: a.Attempt, HostName: a.HostName, ServiceDesc: a.ServiceDesc, Success: true}})
		}
	}
}

func alertTypes(alerts []domain.NotificationRequest) []domain.NotificationType {
	var types []domain.NotificationType
	for _, a := range alerts {
		types = append(types, a.NotificationType)
	}
	return types
}
