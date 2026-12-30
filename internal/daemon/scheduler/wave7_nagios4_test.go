// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func intPtr(v int) *int { return &v }

func TestWave7_HostDownDisableServiceChecksSkipStatusAndEventIDs(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		GlobalSettings: domain.GlobalSettings{
			HostDownDisableServiceChecks:   boolPtr(true),
			ServiceSkipCheckHostDownStatus: intPtr(3), // UNKNOWN
			ServiceCheckTimeoutState:       "w",       // WARNING on plugin timeout
			HostFreshnessCheckInterval:     30 * time.Second,
			AdditionalFreshnessLatency:     10 * time.Second,
		},
		Hosts: []domain.Host{{
			Name: "h1", CheckCommand: "chk", CheckInterval: time.Minute,
			MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
			NotificationsEnabled: true, NotificationOptions: []string{"d", "r", "f"},
			FlapDetectionEnabled: true, StalkingOptions: []string{"N"},
			Contacts: []string{"alice"}, Importance: 5,
		}},
		Services: []domain.Service{{
			HostName: "h1", Description: "API", CheckCommand: "chk", CheckInterval: time.Minute,
			MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
			NotificationsEnabled: true, StalkingOptions: []string{"N"},
			Contacts: []string{"alice"}, Importance: 1,
		}},
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://dummy 0 ok"},
			{Name: "notify-log", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name:                        "alice",
			Alias:                       "Alice Ops",
			HostNotificationsEnabled:    true,
			ServiceNotificationsEnabled: true,
			HostNotificationCommands:    []string{"notify-log"},
			ServiceNotificationCommands: []string{"notify-log"},
			MinimumImportance:           3,
		}},
	}
	d, fc := newWave2TestScheduler(t, now, slice, nil)

	// Host goes DOWN -> EventID and ProblemID assigned, LastState set, stalking 'N' emits history.
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1", ExitCode: 1, Output: "DOWN",
	}); err != nil {
		t.Fatalf("passive DOWN: %v", err)
	}
	hSt := d.hosts["h1"]
	if hSt.EventID == 0 || hSt.ProblemID == 0 || hSt.CheckType != 1 {
		t.Fatalf("expected EventID/ProblemID/CheckType=1 on host DOWN, got %+v", hSt)
	}
	savedProbID := hSt.ProblemID

	// HostDownDisableServiceChecks skips active service check and sets UNKNOWN (3).
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "API"})
	d.mu.Lock()
	// Make it non-forced so host_down_disable_service_checks applies.
	if q := d.queuedKeys[makeCheckKey(domain.ObjectService, "h1", "API")]; q != nil {
		q.forced = false
		q.dueAt = fc.Now()
	}
	d.mu.Unlock()
	if checks := d.LeaseChecks("p1", 10); len(checks) != 0 {
		for _, c := range checks {
			if c.ObjectType == domain.ObjectService && c.ServiceDesc == "API" {
				t.Fatalf("expected API check skipped while host h1 is DOWN")
			}
		}
	}
	if got := d.svcs[domain.ServiceKey{HostName: "h1", Description: "API"}].State; got != domain.ServiceUnknown {
		t.Fatalf("expected API state UNKNOWN from ServiceSkipCheckHostDownStatus=3, got %s", got)
	}

	// Host ack sets AckType=2 (sticky).
	_ = d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "h1", Author: "alice", Comment: "ack", Sticky: true,
	})
	if d.hosts["h1"].AckType != 2 {
		t.Fatalf("expected AckType=2 for sticky ack, got %d", d.hosts["h1"].AckType)
	}

	// Host recovers -> ProblemID reset to 0, LastProblemID preserved, AckType reset to 0.
	_ = d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1", ExitCode: 0, Output: "UP",
	})
	if hSt.ProblemID != 0 || hSt.LastProblemID != savedProbID || hSt.AckType != 0 {
		t.Fatalf("recovery ID/AckType unexpected: prob=%d lastProb=%d ackType=%d", hSt.ProblemID, hSt.LastProblemID, hSt.AckType)
	}

	// MinimumImportance=3 blocks API (importance=1) notifications but allowed h1 (importance=5).
	_ = d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "API", ExitCode: 2, Output: "CRIT",
	})
	drainActions := func() []domain.NotificationRequest {
		var all []domain.NotificationRequest
		for {
			batch := d.LeaseActions("rx-1", 20)
			if len(batch) == 0 {
				break
			}
			results := make([]domain.NotificationResult, 0, len(batch))
			for _, a := range batch {
				all = append(all, a)
				results = append(results, domain.NotificationResult{
					RequestID: a.ID, Attempt: a.Attempt, HostName: a.HostName, ServiceDesc: a.ServiceDesc, Success: true,
				})
			}
			d.SubmitActionResults(results)
		}
		return all
	}
	for _, a := range drainActions() {
		if a.ServiceDesc == "API" && a.Kind == domain.NotificationKindNotification {
			t.Fatalf("expected API notification filtered by Contact.MinimumImportance=3, got %+v", a)
		}
	}

	// ServiceCheckTimeoutState="w" remaps timeout result to WARNING (1).
	res := domain.CheckResult{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "API", ExitCode: 2, Output: "CRITICAL - plugin timed out after 10s"}
	d.mu.Lock()
	d.applyServiceCheckTimeoutStateLocked(&res)
	d.mu.Unlock()
	if res.ExitCode != 1 {
		t.Fatalf("expected timeout exit code remapped to 1 (WARNING), got %d", res.ExitCode)
	}

	// FLAPPING_DISABLED emitted when disabling flap detection on a currently flapping host.
	d.mu.Lock()
	d.hosts["h1"].Flapping = true
	d.mu.Unlock()
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDisableFlapDetection, ObjectType: domain.ObjectHost, HostName: "h1",
	}); err != nil {
		t.Fatalf("DisableFlapDetection: %v", err)
	}
	var sawFlapDisabled bool
	for _, a := range drainActions() {
		if a.NotificationType == domain.NotificationFlappingDisabled {
			sawFlapDisabled = true
		}
	}
	if !sawFlapDisabled {
		t.Fatal("expected FLAPPING_DISABLED notification emitted")
	}

	// Spot-check new Nagios 4.5 commands.
	for _, cmd := range []domain.ExternalCommand{
		{Kind: domain.CmdDisableContactHostNotifications, ContactName: "alice"},
		{Kind: domain.CmdEnableContactHostNotifications, ContactName: "alice"},
		{Kind: domain.CmdChangeCheckCommand, ObjectType: domain.ObjectHost, HostName: "h1", CommandName: "chk"},
		{Kind: domain.CmdChangeCheckTimeperiod, ObjectType: domain.ObjectHost, HostName: "h1", TimePeriodName: "24x7"},
		{Kind: domain.CmdChangeNotificationTimeperiod, ObjectType: domain.ObjectHost, HostName: "h1", TimePeriodName: "24x7"},
		{Kind: domain.CmdChangeContactNotificationTimeperiod, ObjectType: domain.ObjectHost, ContactName: "alice", TimePeriodName: "24x7"},
		{Kind: domain.CmdChangeCustomContactVar, ContactName: "alice", VarName: "TEAM", VarValue: "sre"},
		{Kind: domain.CmdChangeModAttr, ObjectType: domain.ObjectHost, HostName: "h1", ModAttr: 42},
		{Kind: domain.CmdChangeNotificationOptions, ObjectType: domain.ObjectHost, HostName: "h1", Options: "d,r"},
		{Kind: domain.CmdDisableHostAndChildNotifications, HostName: "h1"},
		{Kind: domain.CmdEnableHostAndChildNotifications, HostName: "h1"},
		{Kind: domain.CmdLogRotation},
		{Kind: domain.CmdSaveStateInformation},
		{Kind: domain.CmdReadStateInformation},
		{Kind: domain.CmdProcessFile, FilePath: "/tmp/cmds.txt"},
	} {
		if err := d.ExecuteCommand(cmd); err != nil {
			t.Fatalf("Nagios 4 command %s failed: %v", cmd.Kind, err)
		}
	}
	if d.hosts["h1"].ModifiedAttributes&modAttrNotificationOptions == 0 {
		t.Fatalf("expected ModifiedAttributes updated, got %d", d.hosts["h1"].ModifiedAttributes)
	}
	if d.contacts["alice"].CustomVars["_TEAM"] != "sre" {
		t.Fatalf("expected contact custom var _TEAM=sre, got %+v", d.contacts["alice"].CustomVars)
	}
	_ = rpc.PushConfigRequest{}
}
