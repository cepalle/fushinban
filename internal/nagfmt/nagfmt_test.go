// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
)

var now = time.Unix(1_800_000_000, 0).UTC()

// block returns the fields of the n-th block of a kind, or fails.
func block(t *testing.T, file []byte, kind string, n int) map[string]string {
	t.Helper()
	var fields map[string]string
	for l := range strings.Lines(string(file)) {
		l = strings.TrimSpace(l)
		switch {
		case l == kind+" {":
			if n--; n < 0 {
				fields = map[string]string{}
			}
		case l == "}" && fields != nil:
			return fields
		case fields != nil:
			key, v, _ := strings.Cut(strings.Replace(l, "\t", "=", 1), "=")
			fields[key] = v
		}
	}
	t.Fatalf("no such %q block in:\n%s", kind, file)
	return nil
}

func expect(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s = %q (present: %v), want %q", k, g, ok, v)
		}
	}
}

func mustCatalog(t *testing.T, objects map[string]any) *catalog.Catalog {
	t.Helper()
	raw, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func sampleState(t *testing.T) *State {
	t.Helper()
	off := false
	checked, started := now.Add(-time.Minute), now.Add(-5*time.Minute)
	return &State{
		Version: "test", Now: now, StartedAt: now.Add(-time.Hour), PID: 42,
		Catalog: mustCatalog(t, map[string]any{
			"settings": domain.GlobalSettings{EnableFlapDetection: &off, GlobalHostEventHandler: "fix-host"},
			"contacts": []domain.Contact{
				{Name: "alice", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationPeriod: "24x7"},
				{Name: "bob", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true},
			},
		}),
		Hosts: []domain.HostStatus{
			{Name: "db", State: domain.HostPending},
			{
				Name: "web", Alias: "Web", Address: "192.0.2.1", State: domain.HostUnreachable, StateType: domain.StateHard,
				LastCheck: &checked, Output: "gone\naway", LongOutput: "a\r\nb", EventID: 9, ProblemID: 4, ModifiedAttributes: 3,
			},
		},
		Services: []domain.ServiceStatus{{
			HostName: "web", Description: "HTTP", State: domain.ServiceCritical, Acknowledged: true, LatencyMs: 1500, Attempt: 2,
		}},
		Acknowledgements: []domain.Acknowledgement{{
			ObjectType: domain.ObjectService, HostName: "web", ServiceDesc: "HTTP", Author: "alice", Comment: "on it", Sticky: true, Active: true,
		}},
		Comments: []domain.Comment{{ID: "c-1", ObjectType: domain.ObjectHost, HostName: "web", Author: "bob", Content: "see\nticket", Persistent: true, CreatedAt: now}},
		Downtimes: []domain.Downtime{
			{
				ID: "flex", TriggerID: 7, ObjectType: domain.ObjectHost, HostName: "web", StartTime: now.Add(-time.Hour), EndTime: now.Add(-time.Minute),
				Duration: 30 * time.Minute, StartedAt: &started, Active: true, CreatedAt: now.Add(-2 * time.Hour), Author: "alice", Comment: "patch",
			},
			{
				ID: "later", TriggerID: 8, TriggeredBy: "flex", ObjectType: domain.ObjectService, HostName: "web", ServiceDesc: "HTTP",
				StartTime: now.Add(time.Hour), EndTime: now.Add(3 * time.Hour), Fixed: true,
			},
			{ID: "over", ObjectType: domain.ObjectHost, HostName: "web", StartTime: now.Add(-time.Hour), EndTime: now.Add(-time.Minute), Fixed: true},
			{ID: "cancelled", ObjectType: domain.ObjectHost, HostName: "web", StartTime: now, EndTime: now.Add(time.Hour), Fixed: true, Cancelled: true},
		},
		ContactDowntimes: []domain.ContactDowntime{{ID: "leave", ContactName: "bob", StartTime: now, EndTime: now.Add(time.Hour), Active: true}},
		Overrides: []domain.RuntimeOverride{
			{Scope: domain.ScopeProgram, Attribute: domain.AttrNotifications, Value: "0"},
			{Scope: domain.ScopeProgram, Attribute: domain.AttrExecuteServiceChecks, Value: "0"},
			{Scope: domain.ScopeProgram, Attribute: domain.AttrEventHandlers, Value: "0", Removed: true},
			{Scope: domain.ScopeContact, ContactName: "alice", Attribute: domain.AttrServiceNotifications, Value: "0"},
		},
	}
}

func TestStatusTellsTheLiveState(t *testing.T) {
	out := Status(sampleState(t))
	expect(t, block(t, out, "info", 0), map[string]string{"created": "1800000000", "version": "test"})
	expect(t, block(t, out, "programstatus", 0), map[string]string{
		"nagios_pid": "42", "last_alive": "1800000000", "program_start": "1799996400",
		"enable_notifications": "0", "active_service_checks_enabled": "0", "active_host_checks_enabled": "1", // operators
		"enable_flap_detection": "0", "global_host_event_handler": "fix-host", // configuration
		"enable_event_handlers": "1", "obsess_over_hosts": "0", // defaults
		"modified_host_attributes": "1", "modified_service_attributes": "3",
	})
	expect(t, block(t, out, "hoststatus", 0), map[string]string{"host_name": "db", "current_state": "0", "has_been_checked": "0", "last_check": "0"})
	expect(t, block(t, out, "hoststatus", 1), map[string]string{
		"host_name": "web", "current_state": "2", "state_type": "1", "has_been_checked": "1", "last_check": "1799999940",
		"plugin_output": "gone away", "long_plugin_output": `a\nb`, "current_event_id": "9", "current_problem_id": "4", "modified_attributes": "3",
	})
	expect(t, block(t, out, "servicestatus", 0), map[string]string{
		"host_name": "web", "service_description": "HTTP", "current_state": "2", "check_latency": "1.500",
		"problem_has_been_acknowledged": "1", "acknowledgement_type": "2", "current_attempt": "2",
	})
	expect(t, block(t, out, "contactstatus", 0), map[string]string{
		"contact_name": "alice", "host_notifications_enabled": "1", "service_notifications_enabled": "0",
		"modified_host_attributes": "0", "modified_service_attributes": "1", "host_notification_period": "24x7",
	})
	expect(t, block(t, out, "contactstatus", 1), map[string]string{"contact_name": "bob", "service_notifications_enabled": "1", "modified_service_attributes": "0"})
	expect(t, block(t, out, "hostcomment", 0), map[string]string{"comment_data": "see ticket", "author": "bob", "persistent": "1", "entry_time": "1800000000"})
}

func TestStatusTellsTheSettingsAndTheActivity(t *testing.T) {
	s := sampleState(t)
	checked := now.Add(-time.Minute)
	s.Hosts[1].StateTimes = [4]int64{5, 6, 7}
	s.Services[0].LastCheck, s.Services[0].CheckType = &checked, 1
	s.Services[0].LastNotification, s.Services[0].NotificationNumber, s.Services[0].NotificationID = &checked, 2, 33
	s.Settings = SettingsOf(&catalog.Objects{
		Hosts:    []domain.Host{{Name: "web", CheckPeriod: "24x7", CheckInterval: 5 * time.Minute, Importance: 4, CustomVars: map[string]string{"_RACK": "R1", "_ROOM": "B"}}},
		Services: []domain.Service{{HostName: "web", Description: "HTTP", NotificationInterval: 10 * time.Minute, NotificationPeriod: "work", ObsessOver: true}},
	})
	s.Overrides = append(s.Overrides,
		domain.RuntimeOverride{Scope: domain.ScopeObject, HostName: "web", Attribute: "_RACK", Value: "R9"},
		domain.RuntimeOverride{Scope: domain.ScopeObject, HostName: "web", Attribute: domain.AttrCheckPeriod, Value: "nights"},
	)
	s.Activity = new(Activity)
	s.Activity.Note(brok(t, domain.BrokNotification, domain.NotificationLogEntry{HostName: "web", ServiceDesc: "HTTP", ContactName: "alice"}))
	s.Activity.Note(brok(t, domain.BrokExternalCommand, domain.ExternalCommandLog{Line: "X"}))
	s.Activity.Observe(s)
	s.Activity.Observe(s) // counts nothing twice
	out := Status(s)
	expect(t, block(t, out, "programstatus", 0), map[string]string{
		"active_scheduled_host_check_stats": "1,1,1", "passive_service_check_stats": "1,1,1", "active_scheduled_service_check_stats": "0,0,0",
		"external_command_stats": "1,1,1",
	})
	expect(t, block(t, out, "hoststatus", 1), map[string]string{
		"check_period": "nights", "check_interval": "300.000000", "importance": "4", "_RACK": "1;R9", "_ROOM": "0;B",
		"last_time_up": "5", "last_time_down": "6", "last_time_unreachable": "7", "next_notification": "0", "no_more_notifications": "0",
	})
	expect(t, block(t, out, "servicestatus", 0), map[string]string{
		"notification_period": "work", "next_notification": "1800000540", "current_notification_id": "33", "obsess": "1", "process_performance_data": "1",
	})
	expect(t, block(t, out, "contactstatus", 0), map[string]string{"last_host_notification": "0", "last_service_notification": "1800000000"})
	expect(t, block(t, out, "servicecomment", 0), map[string]string{"entry_type": "4", "comment_data": "on it", "author": "alice"})
}

func TestDowntimesInForceAndToCome(t *testing.T) {
	for name, out := range map[string][]byte{"status": Status(sampleState(t)), "retention": Retention(sampleState(t))} {
		t.Run(name, func(t *testing.T) {
			// A flexible downtime outlives its window once started.
			expect(t, block(t, out, "hostdowntime", 0), map[string]string{
				"downtime_id": "7", "fixed": "0", "duration": "1800", "flex_downtime_start": "1799999700", "is_in_effect": "1", "triggered_by": "0", "comment": "patch",
			})
			expect(t, block(t, out, "servicedowntime", 0), map[string]string{
				"downtime_id": "8", "fixed": "1", "duration": "7200", "flex_downtime_start": "0", "is_in_effect": "0", "triggered_by": "7",
			})
			if n := strings.Count(string(out), "hostdowntime {"); n != 1 {
				t.Errorf("%d host downtimes, want only the one in force", n)
			}
		})
	}
}

func TestRetentionKeepsWhatARestartNeeds(t *testing.T) {
	out := Retention(sampleState(t))
	expect(t, block(t, out, "program", 0), map[string]string{"enable_notifications": "0", "modified_host_attributes": "1"})
	expect(t, block(t, out, "service", 0), map[string]string{
		"acknowledgement_type": "2", "acknowledgement_author": "alice", "acknowledgement_comment": "on it",
	})
	expect(t, block(t, out, "host", 1), map[string]string{"alias": "Web", "address": "192.0.2.1", "acknowledgement_type": "0"})
	expect(t, block(t, out, "contact", 0), map[string]string{"contact_name": "alice", "service_notifications_enabled": "0"})
	expect(t, block(t, out, "contactdowntime", 0), map[string]string{"contact_name": "bob"})
}

func TestStateWithoutConfiguration(t *testing.T) {
	s := &State{Version: "test", Now: now}
	for _, out := range [][]byte{Status(s), Retention(s)} {
		if !strings.Contains(string(out), "enable_notifications=1") {
			t.Errorf("defaults are missing:\n%s", out)
		}
	}
}

func TestObjects(t *testing.T) {
	yes := true
	objects := &catalog.Objects{
		IntervalLength: 60,
		TimePeriods: []domain.TimePeriod{{
			Name: "work", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: {{StartMin: 540, EndMin: 720}, {StartMin: 780, EndMin: 1440}}},
			Exceptions: []domain.DateException{{Raw: "december 25 00:00-00:00"}},
			Exclude:    []string{"holidays"},
		}},
		Contacts: []domain.Contact{{Name: "alice", Addresses: []string{"", "+33"}, MinimumImportance: 2, RetainStatusInformation: &yes}},
		Hosts: []domain.Host{{
			Name: "web", CheckInterval: 5 * time.Minute, RetryInterval: 30 * time.Second, FreshnessThreshold: time.Hour,
			LowFlapThreshold: 12.5, Importance: 3, CustomVars: map[string]string{"ENV": "prod", "_AREA": "b\nc"},
		}},
		Services: []domain.Service{{
			HostName: "web", Description: "HTTP", Parents: []domain.ServiceKey{{HostName: "web", Description: "DNS"}, {HostName: "db", Description: "SQL"}},
		}},
		ServiceGroups:    []domain.ServiceGroup{{Name: "sites", Members: []domain.ServiceKey{{HostName: "web", Description: "HTTP"}}}},
		HostDependencies: []domain.HostDependency{{HostName: "gw", DependentHostName: "web", ExecutionFailureCriteria: []string{"d", "u"}, InheritsParent: true}},
		ServiceEscalations: []domain.ServiceEscalation{{
			HostName: "web", ServiceDescription: "HTTP", FirstNotification: 2, NotificationInterval: 10 * time.Minute, ContactGroups: []string{"admins"},
		}},
	}
	out := Objects(objects, "test", now)
	period := block(t, out, "define timeperiod", 0)
	expect(t, period, map[string]string{"monday": "09:00-12:00,13:00-24:00", "exclude": "holidays"})
	if !strings.Contains(string(out), "\tdecember 25\t00:00-00:00\n") {
		t.Errorf("the exception is missing:\n%s", out)
	}
	expect(t, block(t, out, "define contact", 0), map[string]string{"address2": "+33", "minimum_importance": "2", "retain_status_information": "1"})
	host := block(t, out, "define host", 0)
	expect(t, host, map[string]string{
		"check_interval": "5.000000", "retry_interval": "0.500000", "freshness_threshold": "3600", "low_flap_threshold": "12.500000",
		"initial_state": "o", "stalking_options": "n", "flap_detection_options": "a", "notification_options": "r,d,u,f,s", "process_perf_data": "1",
		"importance": "3", "_ENV": "prod", "_AREA": "b c",
	})
	if _, ok := host["alias"]; ok {
		t.Error("a directive without a value is written")
	}
	expect(t, block(t, out, "define service", 0), map[string]string{"parents": "web,DNS,db,SQL"})
	expect(t, block(t, out, "define servicegroup", 0), map[string]string{"members": "web,HTTP"})
	expect(t, block(t, out, "define hostdependency", 0), map[string]string{"execution_failure_options": "d,u", "inherits_parent": "1"})
	expect(t, block(t, out, "define serviceescalation", 0), map[string]string{"notification_interval": "10.000000", "escalation_options": "a", "first_notification": "2", "contact_groups": "admins"})

	objects.IntervalLength = 1
	expect(t, block(t, Objects(objects, "test", now), "define host", 0), map[string]string{"check_interval": "300.000000", "retry_interval": "30.000000"})
}

func brok(t *testing.T, typ domain.BrokType, payload any) *domain.Brok {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return &domain.Brok{Type: typ, Source: "scheduler-1", Timestamp: now, Payload: raw}
}

func texts(entries []Entry) []string {
	out := make([]string, len(entries))
	for i := range entries {
		out[i] = entries[i].String()
	}
	return out
}

func TestJournalWritesTheLinesOfNagios(t *testing.T) {
	started := now.Add(-time.Hour)
	for _, tc := range []struct {
		typ     domain.BrokType
		payload any
		want    string
	}{
		{domain.BrokStateHistory, domain.StateHistoryEntry{HostName: "db", State: "down", StateType: domain.StateHard, Attempt: 3, Output: "time;out\nx"},
			"HOST ALERT: db;DOWN;HARD;3;time;out x"},
		{domain.BrokStateHistory, domain.StateHistoryEntry{HostName: "db", ServiceDesc: "SQL;main", State: "CRITICAL", Attempt: 1, Output: "refused"},
			"SERVICE ALERT: db;SQL:main;CRITICAL;SOFT;1;refused"},
		{domain.BrokNotification, domain.NotificationLogEntry{HostName: "db", NotificationType: domain.NotificationProblem, State: "DOWN", ContactName: "alice", CommandName: "mail", Output: "x"},
			"HOST NOTIFICATION: alice;db;DOWN;mail;x"},
		{domain.BrokNotification, domain.NotificationLogEntry{HostName: "db", ServiceDesc: "SQL", NotificationType: domain.NotificationRecovery, State: "OK", ContactName: "bob", CommandName: "mail", Output: "x"},
			"SERVICE NOTIFICATION: bob;db;SQL;OK;mail;x"},
		{domain.BrokNotification, domain.NotificationLogEntry{HostName: "db", NotificationType: domain.NotificationDowntimeStart, State: "UP", ContactName: "bob", CommandName: "mail", Output: "x"},
			"HOST NOTIFICATION: bob;db;DOWNTIMESTART (UP);mail;x"},
		{domain.BrokNotification, domain.NotificationLogEntry{HostName: "db", NotificationType: domain.NotificationEventHandler, State: "DOWN", CommandName: "restart"},
			"HOST EVENT HANDLER: db;DOWN;HARD;1;restart"}, // recorded by an older version
		{domain.BrokNotification, domain.NotificationLogEntry{HostName: "db", NotificationType: domain.NotificationEventHandler, State: "DOWN", CommandName: "restart",
			AlertDetails: domain.AlertDetails{Command: "restart!now", StateType: domain.StateSoft, Attempt: 2, Global: true}},
			"GLOBAL HOST EVENT HANDLER: db;DOWN;SOFT;2;restart!now"},
		{domain.BrokNotification, domain.NotificationLogEntry{HostName: "db", NotificationType: domain.NotificationCustom, State: "DOWN", ContactName: "bob", CommandName: "mail", Output: "sent",
			AlertDetails: domain.AlertDetails{Command: "mail!x", PluginOutput: "no answer", Author: "alice", Comment: "look; now", Attempt: 1}},
			"HOST NOTIFICATION: bob;db;CUSTOM (DOWN);mail;no answer;alice;look; now"},
		{domain.BrokStateHistory, domain.StateHistoryEntry{HostName: "db", State: "UP", StateType: domain.StateHard, Attempt: 1, First: true}, ""},
		{domain.BrokDowntime, domain.Downtime{HostName: "db", ServiceDesc: "SQL", Active: true, StartedAt: &started},
			"SERVICE DOWNTIME ALERT: db;SQL;STARTED; Service has entered a period of scheduled downtime"},
		{domain.BrokDowntime, domain.Downtime{HostName: "db", StartedAt: &started},
			"HOST DOWNTIME ALERT: db;STOPPED; Host has exited from a period of scheduled downtime"},
		{domain.BrokDowntime, domain.Downtime{HostName: "db", StartedAt: &started, Cancelled: true},
			"HOST DOWNTIME ALERT: db;CANCELLED; Scheduled downtime for host has been cancelled."},
		{domain.BrokDowntime, domain.Downtime{HostName: "db"}, ""}, // scheduled, not started
		{domain.BrokDowntime, domain.Downtime{HostName: "db", Cancelled: true}, ""},
		{domain.BrokExternalCommand, domain.ExternalCommandLog{Line: "DISABLE_NOTIFICATIONS"}, "EXTERNAL COMMAND: DISABLE_NOTIFICATIONS"},
		{domain.BrokAcknowledgement, domain.Acknowledgement{HostName: "db", Active: true}, ""}, // the command is logged
	} {
		var j Journal
		var want []string
		if tc.want != "" {
			want = []string{"[1800000000] " + tc.want}
		}
		if got := texts(j.Entries(brok(t, tc.typ, tc.payload))); !slices.Equal(got, want) {
			t.Errorf("%s %+v:\n got %q\nwant %q", tc.typ, tc.payload, got, want)
		}
	}
}

func TestJournalNoticesChanges(t *testing.T) {
	var j Journal
	first, second := now.Add(-time.Minute), now
	status := domain.ServiceStatus{
		HostName: "db", Description: "SQL", State: domain.ServiceWarning, StateType: domain.StateHard, Attempt: 3,
		CheckType: 1, LastCheck: &first, Output: "slow",
	}
	j.Entries(brok(t, domain.BrokInitialSync, domain.InitialSyncPayload{Services: []domain.ServiceStatus{status}}))
	if got := j.Entries(brok(t, domain.BrokServiceStatus, status)); len(got) != 0 {
		t.Fatalf("nothing changed, got %q", texts(got))
	}
	status.LastCheck, status.Flapping, status.PercentStateChange = &second, true, 42.5
	want := []string{
		"[1800000000] PASSIVE SERVICE CHECK: db;SQL;1;slow",
		"[1800000000] SERVICE FLAPPING ALERT: db;SQL;STARTED; Service appears to have started flapping (42.5% change)",
	}
	if got := texts(j.Entries(brok(t, domain.BrokServiceStatus, status))); !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestJournalReportsABroadcastCommandOnce(t *testing.T) {
	var j Journal
	cmd := domain.ExternalCommandLog{Line: "DISABLE_NOTIFICATIONS", OccurredAt: now}
	from := func(scheduler string) *domain.Brok {
		b := brok(t, domain.BrokExternalCommand, cmd)
		b.Source = scheduler
		return b
	}
	counts := []int{len(j.Entries(from("a"))), len(j.Entries(from("b"))), len(j.Entries(from("a")))}
	if !slices.Equal(counts, []int{1, 0, 1}) { // the last one was sent a second time
		t.Fatalf("lines logged: %v", counts)
	}
}

func TestWantedFollowsTheDirectives(t *testing.T) {
	off := false
	gs := domain.GlobalSettings{LogServiceRetries: &off, LogNotifications: &off, LogExternalCommands: &off}
	for _, tc := range []struct {
		entry Entry
		want  bool
	}{
		{Entry{Topic: TopicRetry, ObjectType: domain.ObjectService}, false},
		{Entry{Topic: TopicRetry, ObjectType: domain.ObjectHost}, true},
		{Entry{Topic: TopicNotification}, false},
		{Entry{Topic: TopicExternalCommand}, false},
		{Entry{Topic: TopicPassiveCheck}, true},
		{Entry{Topic: TopicAlert}, true},
	} {
		if got := tc.entry.Wanted(&gs); got != tc.want {
			t.Errorf("%+v wanted: %v, want %v", tc.entry, got, tc.want)
		}
	}
}

func TestStatesOfObjectsNeverChecked(t *testing.T) {
	host := domain.HostStatus{Name: "db", State: domain.HostPending, Output: "waiting"}
	if got, want := HostState("INITIAL", &host), "INITIAL HOST STATE: db;UP;HARD;1;"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	service := domain.ServiceStatus{HostName: "db", Description: "SQL", State: domain.ServicePending, Output: "waiting"}
	if got, want := ServiceState("CURRENT", &service), "CURRENT SERVICE STATE: db;SQL;OK;HARD;1;"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
