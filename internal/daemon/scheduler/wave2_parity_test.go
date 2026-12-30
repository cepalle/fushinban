// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func boolPtr(b bool) *bool { return &b }

func newWave2TestScheduler(t *testing.T, now time.Time, slice *domain.RealmConfigSlice, optsMod func(*Options)) (*Daemon, *clock.FakeClock) {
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

func TestWave2_IncludeServicesObjectTypeAndPersistentAck(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{{
			Name:                 "web-1",
			DisplayName:          "Web Server One",
			CheckCommand:         "check_ping",
			CheckInterval:        time.Minute,
			MaxCheckAttempts:     1,
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
			NotificationsEnabled: true,
			Contacts:             []string{"alice"},
		}},
		Services: []domain.Service{
			{
				HostName:             "web-1",
				Description:          "HTTP",
				CheckCommand:         "check_http",
				CheckInterval:        time.Minute,
				MaxCheckAttempts:     1,
				ActiveChecksEnabled:  true,
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
				Contacts:             []string{"alice"},
			},
			{
				HostName:             "web-1",
				Description:          "TLS",
				CheckCommand:         "check_tls",
				CheckInterval:        time.Minute,
				MaxCheckAttempts:     1,
				ActiveChecksEnabled:  true,
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
				Contacts:             []string{"alice"},
			},
		},
		Commands: []domain.Command{
			{Name: "check_ping", CommandLine: "builtin://dummy 0 ok"},
			{Name: "check_http", CommandLine: "builtin://dummy 0 ok"},
			{Name: "check_tls", CommandLine: "builtin://dummy 0 ok"},
			{Name: "notify-log", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name:                        "alice",
			HostNotificationsEnabled:    true,
			ServiceNotificationsEnabled: true,
			HostNotificationCommands:    []string{"notify-log"},
			ServiceNotificationCommands: []string{"notify-log"},
		}},
	}
	d, _ := newWave2TestScheduler(t, now, slice, nil)

	// Host.DisplayName copied to HostStatus.DisplayName.
	if got := d.hosts["web-1"].DisplayName; got != "Web Server One" {
		t.Fatalf("HostStatus.DisplayName = %q, want %q", got, "Web Server One")
	}

	// DISABLE_HOST_SVC_CHECKS / DISABLE_HOST_SVC_NOTIFICATIONS toggle services, NOT host.
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDisableChecks, ObjectType: domain.ObjectHost, HostName: "web-1", IncludeServices: true,
	}); err != nil {
		t.Fatalf("DisableChecks IncludeServices: %v", err)
	}
	if !d.hosts["web-1"].ActiveChecksEnabled {
		t.Fatal("expected host ActiveChecksEnabled to stay true when IncludeServices=true")
	}
	if d.svcs[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}].ActiveChecksEnabled ||
		d.svcs[domain.ServiceKey{HostName: "web-1", Description: "TLS"}].ActiveChecksEnabled {
		t.Fatal("expected all services ActiveChecksEnabled=false")
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDisableNotifications, ObjectType: domain.ObjectHost, HostName: "web-1", IncludeServices: true,
	}); err != nil {
		t.Fatalf("DisableNotifications IncludeServices: %v", err)
	}
	if !d.hosts["web-1"].NotificationsEnabled {
		t.Fatal("expected host NotificationsEnabled to stay true when IncludeServices=true")
	}
	if d.svcs[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}].NotificationsEnabled {
		t.Fatal("expected HTTP NotificationsEnabled=false")
	}

	// DEL_HOST_COMMENT / DEL_HOST_DOWNTIME must enforce ObjectType.
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAddComment, ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", Author: "ops", Comment: "svc note",
	}); err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	var cID string
	for id := range d.comments {
		cID = id
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDeleteComment, ObjectType: domain.ObjectHost, TargetID: cID,
	}); err == nil {
		t.Fatal("expected DeleteComment with wrong ObjectType to fail")
	}
	if _, ok := d.comments[cID]; !ok {
		t.Fatal("service comment should still exist after wrong ObjectType delete")
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDeleteComment, ObjectType: domain.ObjectService, TargetID: cID,
	}); err != nil {
		t.Fatalf("DeleteComment with right ObjectType failed: %v", err)
	}

	// Persistent ack clears on recovery, sets/clears AckAuthor/AckComment, and leaves a persistent Comment.
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "web-1", ExitCode: 1, Output: "DOWN",
	}); err != nil {
		t.Fatalf("passive DOWN: %v", err)
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "web-1",
		Author: "bob", Comment: "investigating", Sticky: true, Persistent: true,
	}); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
	if !d.hosts["web-1"].Acknowledged || d.hosts["web-1"].AckAuthor != "bob" || d.hosts["web-1"].AckComment != "investigating" {
		t.Fatalf("unexpected ack fields: %+v", d.hosts["web-1"])
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "web-1", ExitCode: 0, Output: "UP",
	}); err != nil {
		t.Fatalf("passive UP: %v", err)
	}
	if d.hosts["web-1"].Acknowledged || d.hosts["web-1"].AckAuthor != "" || d.hosts["web-1"].AckComment != "" {
		t.Fatalf("expected ack cleared on recovery, got ack=%v author=%q comment=%q", d.hosts["web-1"].Acknowledged, d.hosts["web-1"].AckAuthor, d.hosts["web-1"].AckComment)
	}
	if len(d.acks) != 0 {
		t.Fatalf("expected d.acks empty after recovery, got %d", len(d.acks))
	}
	foundPersistComment := false
	for _, c := range d.comments {
		if c.Persistent && c.Author == "bob" && c.Content == "investigating" {
			foundPersistComment = true
		}
	}
	if !foundPersistComment {
		t.Fatal("expected persistent comment created from persistent ack on recovery")
	}

	// PassiveChecksEnabled=false must reject passive check results.
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDisablePassiveChecks, ObjectType: domain.ObjectHost, HostName: "web-1",
	}); err != nil {
		t.Fatalf("DisablePassiveChecks: %v", err)
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "web-1", ExitCode: 1, Output: "DOWN",
	}); err == nil {
		t.Fatal("expected passive check rejected when PassiveChecksEnabled=false")
	}
}

func TestWave2_EmptyEscalationMacroModAndIllegalChars(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		GlobalSettings: domain.GlobalSettings{
			IllegalMacroOutputChars: "`~$&|'",
		},
		TimePeriods: []domain.TimePeriod{{
			Name: "always",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Monday: {{StartMin: 0, EndMin: 1440}},
			},
		}},
		MacroModulations: []domain.MacroModulation{{
			Name:             "mm1",
			ModulationPeriod: "always",
			Macros:           map[string]string{"_CHANNEL": "pagerduty"},
		}},
		Hosts: []domain.Host{
			{
				Name:                 "esc-empty",
				CheckCommand:         "check_ping",
				MaxCheckAttempts:     1,
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
				Contacts:             []string{"alice"},
			},
			{
				Name:                 "macro-host",
				CheckCommand:         "check_ping",
				MaxCheckAttempts:     1,
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
				Contacts:             []string{"alice"},
				MacroModulations:     []string{"mm1"},
				CustomVars:           map[string]string{"_CHANNEL": "email"},
			},
		},
		HostEscalations: []domain.HostEscalation{{
			HostName:          "esc-empty",
			FirstNotification: 1,
			LastNotification:  1,
			// Intentionally empty Contacts & ContactGroups: must NOT fall back to alice.
		}},
		Commands: []domain.Command{
			{Name: "check_ping", CommandLine: "builtin://dummy 0 ok"},
			{Name: "notify-chan", CommandLine: "builtin://notify_log $_HOSTCHANNEL$ $HOSTOUTPUT$"},
		},
		Contacts: []domain.Contact{{
			Name:                     "alice",
			HostNotificationsEnabled: true,
			HostNotificationCommands: []string{"notify-chan"},
		}},
	}
	d, _ := newWave2TestScheduler(t, now, slice, nil)

	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "esc-empty", ExitCode: 1, Output: "DOWN",
	}); err != nil {
		t.Fatalf("passive esc-empty: %v", err)
	}
	if got := d.LeaseActions("rx-1", 10); len(got) != 0 {
		t.Fatalf("expected 0 alerts for empty-target escalation, got %+v", got)
	}

	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "macro-host", ExitCode: 1, Output: "bad `rm -rf` | $HOME",
	}); err != nil {
		t.Fatalf("passive macro-host: %v", err)
	}
	actions := d.LeaseActions("rx-1", 10)
	if len(actions) != 1 {
		t.Fatalf("expected 1 alert for macro-host, got %d", len(actions))
	}
	if !strings.Contains(actions[0].CommandLine, "pagerduty") {
		t.Fatalf("expected macromodulation _CHANNEL=pagerduty in notification command line, got %q", actions[0].CommandLine)
	}
	if strings.ContainsAny(actions[0].CommandLine, "`|$") {
		t.Fatalf("expected illegal macro output chars stripped, got %q", actions[0].CommandLine)
	}
}

func TestWave2_GlobalTogglesAdaptiveHooksAndNotificationTimer(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	restarted := false
	shutdown := false

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		GlobalSettings: domain.GlobalSettings{
			ObsessOverServices:        boolPtr(true),
			OCSPCommand:               "obsess_svc",
			GlobalServiceEventHandler: "global_eh",
			ProcessPerformanceData:    boolPtr(true),
			CachedHostCheckHorizon:    10 * time.Second,
		},
		HostGroups: []domain.HostGroup{{Name: "hg-web", Members: []string{"h1"}}},
		Hosts: []domain.Host{{
			Name:                 "h1",
			HostGroups:           []string{"hg-web"},
			CheckCommand:         "check_ping",
			CheckInterval:        time.Minute,
			MaxCheckAttempts:     1,
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
			NotificationsEnabled: true,
			Contacts:             []string{"alice"},
		}},
		Services: []domain.Service{{
			HostName:             "h1",
			Description:          "API",
			CheckCommand:         "check_http",
			CheckInterval:        time.Minute,
			MaxCheckAttempts:     1,
			FirstNotifDelay:      30 * time.Second,
			NotificationInterval: 60 * time.Second,
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
			NotificationsEnabled: true,
			EventHandlerEnabled:  true,
			ObsessOver:           true,
			Contacts:             []string{"alice"},
		}},
		Commands: []domain.Command{
			{Name: "check_ping", CommandLine: "builtin://dummy 0 ok"},
			{Name: "check_http", CommandLine: "builtin://dummy 0 ok"},
			{Name: "obsess_svc", CommandLine: "builtin://notify_log obsess"},
			{Name: "global_eh", CommandLine: "builtin://notify_log global_eh"},
			{Name: "notify-log", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name:                        "alice",
			HostNotificationsEnabled:    true,
			ServiceNotificationsEnabled: true,
			HostNotificationCommands:    []string{"notify-log"},
			ServiceNotificationCommands: []string{"notify-log"},
		}},
	}
	d, fc := newWave2TestScheduler(t, now, slice, func(o *Options) {
		o.OnRestart = func() { restarted = true }
		o.OnShutdown = func() { shutdown = true }
	})

	// Push host LastCheck into the past so service problem triggers on-demand host check.
	past := now.Add(-30 * time.Second)
	d.mu.Lock()
	d.hosts["h1"].LastCheck = &past
	d.mu.Unlock()

	// Submit passive CRITICAL on API -> triggers global_eh, obsess_svc, on-demand host check, and delays notification by 30s.
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "API",
		ExitCode: 2, Output: "CRIT", PerfdataRaw: "ms=250;100;200",
	}); err != nil {
		t.Fatalf("passive CRIT: %v", err)
	}
	actions := d.LeaseActions("rx-1", 10)
	var sawObsess, sawGlobalEH, sawNotif bool
	for _, a := range actions {
		switch a.CommandName {
		case "obsess_svc":
			sawObsess = true
		case "global_eh":
			sawGlobalEH = true
		default:
			if a.Kind == domain.NotificationKindNotification {
				sawNotif = true
			}
		}
	}
	if !sawObsess || !sawGlobalEH {
		t.Fatalf("expected obsess_svc (%v) and global_eh (%v) dispatched", sawObsess, sawGlobalEH)
	}
	if sawNotif {
		t.Fatal("expected initial notification delayed by FirstNotifDelay=30s")
	}

	// Independent notification timer fires at +31s without any new check result!
	fc.Advance(31 * time.Second)
	d.touchArbiterContact()
	d.tick()
	timerActions := d.LeaseActions("rx-1", 10)
	if len(timerActions) != 1 || timerActions[0].NotificationType != domain.NotificationProblem {
		t.Fatalf("expected delayed PROBLEM notification from tick timer, got %+v", timerActions)
	}

	// Adaptive commands & lifecycle hooks.
	for _, cmd := range []domain.ExternalCommand{
		{Kind: domain.CmdChangeRetryCheckInterval, ObjectType: domain.ObjectHost, HostName: "h1", RetryIntervalSec: 15},
		{Kind: domain.CmdChangeMaxCheckAttempts, ObjectType: domain.ObjectHost, HostName: "h1", MaxAttempts: 5},
		{Kind: domain.CmdChangeCustomVar, ObjectType: domain.ObjectHost, HostName: "h1", VarName: "TIER", VarValue: "gold"},
		{Kind: domain.CmdChangeEventHandler, ObjectType: domain.ObjectHost, HostName: "h1", CommandName: "global_eh"},
		{Kind: domain.CmdChangeGlobalEventHandler, ObjectType: domain.ObjectService, CommandName: "obsess_svc"},
		{Kind: domain.CmdSetNotificationNumber, ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "API", NotifNumber: 4},
		{Kind: domain.CmdDisablePerformanceData},
		{Kind: domain.CmdRestartProgram},
		{Kind: domain.CmdShutdownProgram},
	} {
		if err := d.ExecuteCommand(cmd); err != nil {
			t.Fatalf("command %s failed: %v", cmd.Kind, err)
		}
	}
	if !restarted || !shutdown {
		t.Fatalf("expected restart (%v) and shutdown (%v) hooks invoked", restarted, shutdown)
	}
	if d.ProgramStatus().ProcessPerformanceData {
		t.Fatal("expected ProcessPerformanceData=false")
	}
	if d.hostCfg["h1"].RetryInterval != 15*time.Second || d.hostCfg["h1"].MaxCheckAttempts != 5 || d.hostCfg["h1"].CustomVars["_TIER"] != "gold" {
		t.Fatalf("unexpected adaptive hostCfg: %+v", d.hostCfg["h1"])
	}
	if d.svcs[domain.ServiceKey{HostName: "h1", Description: "API"}].NotificationNumber != 4 {
		t.Fatal("expected notification number updated to 4")
	}
}

func TestWave2_TagsFlexibleDowntimeAndPropagate(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	fixedFalse := false
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{
			{Name: "parent", PollerTag: "dmz", ReactionnerTag: "sms", CheckCommand: "check_ping", CheckInterval: time.Minute, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r", "s"}, Contacts: []string{"alice"}},
			{Name: "child", Parents: []string{"parent"}, PollerTag: "None", CheckCommand: "check_ping", CheckInterval: time.Minute, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r", "s"}, Contacts: []string{"alice"}},
		},
		Commands: []domain.Command{
			{Name: "check_ping", CommandLine: "builtin://dummy 0 ok"},
			{Name: "notify-log", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name:                     "alice",
			HostNotificationsEnabled: true,
			HostNotificationCommands: []string{"notify-log"},
		}},
	}
	d, fc := newWave2TestScheduler(t, now, slice, nil)

	// Force both checks due now.
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "parent"})
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "child"})

	dmzChecks := d.LeaseChecksForRealmAndTags("p-dmz", "All", []string{"dmz"}, 10)
	if len(dmzChecks) != 1 || dmzChecks[0].HostName != "parent" {
		t.Fatalf("expected only dmz parent check, got %+v", dmzChecks)
	}
	noneChecks := d.LeaseChecksForRealmAndTags("p-default", "All", []string{"None"}, 10)
	if len(noneChecks) != 1 || noneChecks[0].HostName != "child" {
		t.Fatalf("expected only untagged child check, got %+v", noneChecks)
	}

	// Propagated downtime emits DOWNTIME_START.
	end := now.Add(time.Hour)
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleAndPropagateHostDowntime, ObjectType: domain.ObjectHost, HostName: "parent",
		StartTime: &now, EndTime: &end, Author: "ops", Comment: "maint",
	}); err != nil {
		t.Fatalf("ScheduleAndPropagateHostDowntime: %v", err)
	}
	if len(d.downtimes) != 2 {
		t.Fatalf("expected 2 propagated downtimes (parent+child), got %d", len(d.downtimes))
	}
	smsActions := d.LeaseActionsForRealmAndTags("rx-sms", "All", []string{"sms"}, 10)
	if len(smsActions) != 1 || smsActions[0].NotificationType != domain.NotificationDowntimeStart {
		t.Fatalf("expected DOWNTIME_START for sms-tagged parent, got %+v", smsActions)
	}

	// Flexible downtime activates only when object enters problem state.
	d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDelDowntimeByHostName, HostName: "child",
	})
	flexStart := now.Add(2 * time.Hour)
	flexEnd := now.Add(4 * time.Hour)
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "child",
		StartTime: &flexStart, EndTime: &flexEnd, Fixed: &fixedFalse, Duration: 30 * time.Minute, Author: "ops", Comment: "flex",
	}); err != nil {
		t.Fatalf("flexible ScheduleDowntime: %v", err)
	}
	fc.Advance(150 * time.Minute)
	d.tick()
	if d.hosts["child"].InDowntime {
		t.Fatal("expected flexible downtime NOT active while child is healthy")
	}
	_ = d.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "child", ExitCode: 1, Output: "DOWN",
	})
	d.tick()
	if !d.hosts["child"].InDowntime {
		t.Fatal("expected flexible downtime active once child enters problem state")
	}
}

func TestWave2_RetainStatusAndNonStatusInformation(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	retFalse := false
	retTrue := true

	snap := domain.RetentionSnapshot{
		Hosts: []domain.HostStatus{
			{Name: "h-keep", State: domain.HostDown, LastHardState: domain.HostDown, StateType: domain.StateHard, Output: "DOWN-keep", UpdatedAt: now},
			{Name: "h-nostat", State: domain.HostDown, LastHardState: domain.HostDown, StateType: domain.StateHard, Output: "DOWN-drop", UpdatedAt: now},
			{Name: "h-nononstat", State: domain.HostDown, LastHardState: domain.HostDown, StateType: domain.StateHard, Output: "DOWN-keepstat", UpdatedAt: now},
		},
		Downtimes: []domain.Downtime{
			{ID: "dt-keep", ObjectType: domain.ObjectHost, HostName: "h-keep", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Author: "ops", Comment: "keep"},
			{ID: "dt-drop", ObjectType: domain.ObjectHost, HostName: "h-nononstat", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Author: "ops", Comment: "drop"},
		},
		Acknowledgements: []domain.Acknowledgement{
			{ID: "ack-keep", ObjectType: domain.ObjectHost, HostName: "h-keep", Author: "alice", Comment: "on it", Sticky: true, Active: true, CreatedAt: now},
			{ID: "ack-drop", ObjectType: domain.ObjectHost, HostName: "h-nononstat", Author: "bob", Comment: "ignore", Sticky: true, Active: true, CreatedAt: now},
		},
		Comments: []domain.Comment{
			{ID: "c-keep", ObjectType: domain.ObjectHost, HostName: "h-keep", Author: "alice", Content: "keep note", CreatedAt: now},
			{ID: "c-drop", ObjectType: domain.ObjectHost, HostName: "h-nononstat", Author: "bob", Content: "drop note", CreatedAt: now},
		},
	}

	brokerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
	}))
	defer brokerSrv.Close()

	fc := clock.NewFake(now)
	d, err := New(Options{Name: "sched-ret", Realm: "All", Clock: fc})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	t.Cleanup(d.Close)

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{
			{Name: "h-keep", MaxCheckAttempts: 1, RetainStatusInformation: &retTrue, RetainNonStatusInformation: &retTrue},
			{Name: "h-nostat", MaxCheckAttempts: 1, RetainStatusInformation: &retFalse, RetainNonStatusInformation: &retTrue},
			{Name: "h-nononstat", MaxCheckAttempts: 1, RetainStatusInformation: &retTrue, RetainNonStatusInformation: &retFalse},
		},
	}
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		Active:         true,
		ConfigHash:     "ret-hash",
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Peers:          rpc.PeerDirectory{BrokerURL: brokerSrv.URL},
		Slice:          slice,
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// h-keep retains both status and non-status (including AckAuthor/AckComment).
	hk := d.hosts["h-keep"]
	if hk.State != domain.HostDown || !hk.InDowntime || !hk.Acknowledged || hk.AckAuthor != "alice" || hk.AckComment != "on it" {
		t.Fatalf("h-keep hydration unexpected: %+v", hk)
	}
	if _, ok := d.comments["c-keep"]; !ok {
		t.Fatal("expected c-keep retained")
	}

	// h-nostat does NOT restore status.
	if hn := d.hosts["h-nostat"]; hn.State != domain.HostPending {
		t.Fatalf("expected h-nostat PENDING when RetainStatusInformation=false, got %s", hn.State)
	}

	// h-nononstat retains status but drops downtimes/acks/comments.
	hnn := d.hosts["h-nononstat"]
	if hnn.State != domain.HostDown || hnn.InDowntime || hnn.Acknowledged || hnn.AckAuthor != "" || hnn.AckComment != "" {
		t.Fatalf("expected h-nononstat status kept and non-status dropped, got %+v", hnn)
	}
	if _, ok := d.downtimes["dt-drop"]; ok {
		t.Fatal("expected dt-drop skipped when RetainNonStatusInformation=false")
	}
	if _, ok := d.acks["ack-drop"]; ok {
		t.Fatal("expected ack-drop skipped when RetainNonStatusInformation=false")
	}
	if _, ok := d.comments["c-drop"]; ok {
		t.Fatal("expected c-drop skipped when RetainNonStatusInformation=false")
	}
}

func TestWave5_MaxCheckAge(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{{
			Name: "h1", CheckCommand: "check_ping", CheckInterval: time.Minute,
			MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
		}},
		Commands: []domain.Command{{Name: "check_ping", CommandLine: "builtin://dummy 0 ok"}},
	}
	d, fc := newWave2TestScheduler(t, now, slice, func(o *Options) {
		o.MaxCheckAge = 15 * time.Second
	})

	// 1. Stale queued check older than MaxCheckAge is skipped and rescheduled.
	fc.Advance(30 * time.Second)
	if checks := d.LeaseChecks("p1", 5); len(checks) != 0 {
		t.Fatalf("expected stale queued check skipped by MaxCheckAge, got %+v", checks)
	}
	if d.StaleResults() == 0 {
		t.Fatal("expected stale counter incremented for expired queued check")
	}

	// 2. Forced check leases cleanly; stale active result older than MaxCheckAge is rejected.
	if err := d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "h1"}); err != nil {
		t.Fatalf("ForceCheck: %v", err)
	}
	checks := d.LeaseChecks("p1", 5)
	if len(checks) != 1 {
		t.Fatalf("expected 1 forced check leased, got %d", len(checks))
	}
	prevStale := d.StaleResults()
	d.SubmitResults([]domain.CheckResult{{
		RequestID: checks[0].ID, ObjectType: domain.ObjectHost, HostName: "h1",
		ExitCode: 1, Output: "stale DOWN", CheckTime: fc.Now().Add(-time.Minute),
	}})
	if d.StaleResults() != prevStale+1 {
		t.Fatalf("expected stale active result rejected and counted")
	}
	if d.hosts["h1"].State != domain.HostPending {
		t.Fatalf("expected stale active result NOT applied, got %s", d.hosts["h1"].State)
	}
}
