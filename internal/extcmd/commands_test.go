// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

var parseTime = time.Unix(1700000000, 0).UTC()

func mustParse(t *testing.T, line string) domain.ExternalCommand {
	t.Helper()
	cmd, err := ParseExternalCommandWithTime(line, "pipe", parseTime)
	if err != nil {
		t.Fatalf("ParseExternalCommand(%q): %v", line, err)
	}
	return cmd
}

func TestCommandsBecomeVerbScopeAndArguments(t *testing.T) {
	at := func(sec int64) *time.Time { u := time.Unix(sec, 0).UTC(); return &u }
	flexible, fixed := false, true
	cases := map[string]domain.ExternalCommand{
		"DISABLE_NOTIFICATIONS":               {Kind: domain.CmdDisableNotifications, Scope: domain.ScopeProgram},
		"STOP_EXECUTING_SVC_CHECKS":           {Kind: domain.CmdDisableChecks, Scope: domain.ScopeProgram, ObjectType: service},
		"START_ACCEPTING_PASSIVE_HOST_CHECKS": {Kind: domain.CmdEnablePassiveChecks, Scope: domain.ScopeProgram, ObjectType: host},
		"ENABLE_SERVICE_FRESHNESS_CHECKS":     {Kind: domain.CmdEnableFreshnessChecks, Scope: domain.ScopeProgram, ObjectType: service},
		"STOP_OBSESSING_OVER_HOST_CHECKS":     {Kind: domain.CmdStopObsessing, Scope: domain.ScopeProgram, ObjectType: host},
		"STOP_OBSESSING_OVER_SVC;web;HTTP":    {Kind: domain.CmdStopObsessing, ObjectType: service, HostName: "web", ServiceDesc: "HTTP"},
		"DISABLE_HOSTGROUP_SVC_CHECKS;linux":  {Kind: domain.CmdDisableChecks, Scope: domain.ScopeHostgroup, ObjectType: service, HostGroup: "linux"},
		"DISABLE_SERVICEGROUP_HOST_CHECKS;db": {
			Kind: domain.CmdDisableChecks, Scope: domain.ScopeServicegroup, ObjectType: host, ServiceGroup: "db",
		},
		"ENABLE_SERVICEGROUP_PASSIVE_HOST_CHECKS;db": {
			Kind: domain.CmdEnablePassiveChecks, Scope: domain.ScopeServicegroup, ObjectType: host, ServiceGroup: "db",
		},
		"SCHEDULE_HOSTGROUP_SVC_CHECKS;linux;1700000100": {
			Kind: domain.CmdScheduleCheck, Scope: domain.ScopeHostgroup, ObjectType: service, HostGroup: "linux", StartTime: at(1700000100),
		},
		"DISABLE_CONTACT_SVC_NOTIFICATIONS;alice": {
			Kind: domain.CmdDisableNotifications, Scope: domain.ScopeContact, ObjectType: service, ContactName: "alice",
		},
		"ENABLE_CONTACTGROUP_HOST_NOTIFICATIONS;admins": {
			Kind: domain.CmdEnableNotifications, Scope: domain.ScopeContactgroup, ObjectType: host, ContactGroup: "admins",
		},
		"DISABLE_HOST_AND_CHILD_NOTIFICATIONS;gw": {
			Kind: domain.CmdDisableNotifications, Scope: domain.ScopeHostTree, ObjectType: host, HostName: "gw",
		},
		"DISABLE_ALL_NOTIFICATIONS_BEYOND_HOST;gw": {
			Kind: domain.CmdDisableNotifications, Scope: domain.ScopeHostChildren, HostName: "gw",
		},
		"SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME;gw;1700000100;1700003700;0;0;600;alice;move": {
			Kind: domain.CmdScheduleDowntime, Scope: domain.ScopeHostTree, ObjectType: host, HostName: "gw", Triggered: true,
			StartTime: at(1700000100), EndTime: at(1700003700), Fixed: &flexible, Duration: 10 * time.Minute, Author: "alice", Comment: "move",
		},
		"SCHEDULE_SERVICEGROUP_HOST_DOWNTIME;db;1700000100;1700003700;1;7;0;;a;b": {
			Kind: domain.CmdScheduleDowntime, Scope: domain.ScopeServicegroup, ObjectType: host, ServiceGroup: "db",
			StartTime: at(1700000100), EndTime: at(1700003700), Fixed: &fixed, TriggerID: "7", Comment: "a;b",
		},
		"DEL_DOWNTIME_BY_HOST_NAME;web":               {Kind: domain.CmdCancelDowntimes, Scope: domain.ScopeHost, HostName: "web"},
		"DEL_DOWNTIME_BY_HOST_NAME;web;;;planned":     {Kind: domain.CmdCancelDowntimes, Scope: domain.ScopeHost, HostName: "web", Comment: "planned"},
		"DEL_DOWNTIME_BY_START_TIME_COMMENT;;planned": {Kind: domain.CmdCancelDowntimes, Scope: domain.ScopeProgram, Comment: "planned"},
		"DEL_DOWNTIME_BY_HOSTGROUP_NAME;linux;web;;170000010": {
			Kind: domain.CmdCancelDowntimes, Scope: domain.ScopeHostgroup, HostGroup: "linux", HostName: "web", StartTime: at(170000010),
		},
		"CHANGE_RETRY_SVC_CHECK_INTERVAL;web;HTTP;3": {
			Kind: domain.CmdChangeAttribute, ObjectType: service, HostName: "web", ServiceDesc: "HTTP",
			Attribute: domain.AttrRetryInterval, IntervalUnits: 3,
		},
		"CHANGE_MAX_HOST_CHECK_ATTEMPTS;web;5": {
			Kind: domain.CmdChangeAttribute, ObjectType: host, HostName: "web", Attribute: domain.AttrMaxCheckAttempts, Value: "5",
		},
		"CHANGE_HOST_CHECK_COMMAND;web;check_ping!100;20%": {
			Kind: domain.CmdChangeAttribute, ObjectType: host, HostName: "web", Attribute: domain.AttrCheckCommand, Value: "check_ping!100;20%",
		},
		"CHANGE_SVC_NOTIFICATION_TIMEPERIOD;web;HTTP;24x7": {
			Kind: domain.CmdChangeAttribute, ObjectType: service, HostName: "web", ServiceDesc: "HTTP",
			Attribute: domain.AttrNotificationPeriod, Value: "24x7",
		},
		"CHANGE_GLOBAL_SVC_EVENT_HANDLER;restart": {
			Kind: domain.CmdChangeAttribute, Scope: domain.ScopeProgram, Attribute: domain.AttrGlobalServiceEventHandler, Value: "restart",
		},
		"CHANGE_CONTACT_HOST_NOTIFICATION_TIMEPERIOD;alice;workhours": {
			Kind: domain.CmdChangeAttribute, Scope: domain.ScopeContact, ContactName: "alice",
			Attribute: domain.AttrHostNotificationPeriod, Value: "workhours",
		},
		"CHANGE_CUSTOM_CONTACT_VAR;alice;_oncall; first;second": {
			Kind: domain.CmdChangeAttribute, Scope: domain.ScopeContact, ContactName: "alice", Attribute: "_ONCALL", Value: " first;second",
		},
		"CHANGE_SVC_MODATTR;web;HTTP;7": {
			Kind: domain.CmdChangeModifiedAttributes, ObjectType: service, HostName: "web", ServiceDesc: "HTTP", ModAttr: 7,
		},
		"CHANGE_CONTACT_MODHATTR;alice;5": {
			Kind: domain.CmdChangeModifiedAttributes, Scope: domain.ScopeContact, ObjectType: host, ContactName: "alice", ModAttr: 5,
		},
		"DELAY_HOST_NOTIFICATION;web;1700003700":  {Kind: domain.CmdDelayNotification, ObjectType: host, HostName: "web", DelayUntil: at(1700003700)},
		"SET_SVC_NOTIFICATION_NUMBER;web;HTTP;2":  {Kind: domain.CmdSetNotificationNumber, ObjectType: service, HostName: "web", ServiceDesc: "HTTP", NotifNumber: 2},
		"CLEAR_SVC_FLAPPING_STATE;web;HTTP":       {Kind: domain.CmdClearFlapping, ObjectType: service, HostName: "web", ServiceDesc: "HTTP"},
		"PROCESS_FILE;/var/lib/nagios/batch;1":    {Kind: domain.CmdProcessFile, FilePath: "/var/lib/nagios/batch", Forced: true},
		"READ_STATE_INFORMATION":                  {Kind: domain.CmdReadStateInformation, Scope: domain.ScopeProgram},
		"RESTART_PROCESS":                         {Kind: domain.CmdRestartProgram, Scope: domain.ScopeProgram},
		"SHUTDOWN_PROGRAM;100":                    {Kind: domain.CmdShutdownProgram, Scope: domain.ScopeProgram, StartTime: at(100)},
		"SAVE_STATE_INFORMATION":                  {Kind: domain.CmdSaveStateInformation, Scope: domain.ScopeProgram},
		"SCHEDULE_CONTACT_DOWNTIME;bob;100;200":   {Kind: domain.CmdScheduleContactDowntime, ContactName: "bob", StartTime: at(100), EndTime: at(200)},
		"SCHEDULE_CONTACT_DOWNTIME;b;1;2;1;0;5;;": {Kind: domain.CmdScheduleContactDowntime, ContactName: "b", StartTime: at(1), EndTime: at(2)},
	}
	for line, want := range cases {
		if want.Author == "" {
			want.Author = "pipe"
		}
		want.Timestamp = parseTime
		if want.Kind != domain.CmdPassiveCheckResult {
			want.Raw = line
		}
		if got := mustParse(t, line); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", line, got, want)
		}
	}
}

func TestInvalidCommandsExplainWhy(t *testing.T) {
	cases := map[string]string{
		"PROCESS_FILE;/tmp/x;2":                      `PROCESS_FILE: invalid delete "2" (must be 0 or 1)`,
		"CHANGE_HOST_MODATTR;web;notanint":           `CHANGE_HOST_MODATTR: invalid modattr "notanint"`,
		"CHANGE_CUSTOM_CONTACT_VAR;alice":            `CHANGE_CUSTOM_CONTACT_VAR requires <contact_name>;<varname>;<varvalue>`,
		"CHANGE_CUSTOM_HOST_VAR;web;_;x":             `CHANGE_CUSTOM_HOST_VAR: invalid varname "_"`,
		"ENABLE_CONTACT_HOST_NOTIFICATIONS;":         `ENABLE_CONTACT_HOST_NOTIFICATIONS requires <contact_name>`,
		"SCHEDULE_SVC_CHECK;web":                     `SCHEDULE_SVC_CHECK requires <host_name>;<service_description>[;<check_time>]`,
		"DEL_DOWNTIME_BY_START_TIME_COMMENT":         `DEL_DOWNTIME_BY_START_TIME_COMMENT: requires start_time or comment`,
		"DEL_DOWNTIME_BY_HOST_NAME":                  `DEL_DOWNTIME_BY_HOST_NAME requires <host_name>[;<service_description>;<start_time>;<comment>]`,
		"SCHEDULE_HOST_DOWNTIME;w;100;200;0;0;0;a;c": `SCHEDULE_HOST_DOWNTIME: flexible downtime (fixed=0) requires duration > 0`,
		"LOG_ROTATION":                               `unsupported external command "LOG_ROTATION"`,
	}
	for line, want := range cases {
		if _, err := ParseExternalCommandWithTime(line, "pipe", parseTime); err == nil || err.Error() != want {
			t.Errorf("%s:\n got %v\nwant %s", line, err, want)
		}
	}
}

// TestEveryCommandNameParses builds a line for each command from its own description, so that a
// command cannot be added to the table with arguments nobody can satisfy.
func TestEveryCommandNameParses(t *testing.T) {
	sample := map[string]string{
		"start_time": "1700000100", "end_time": "1700003700", "check_time": "1700000100", "timestamp": "1700003700",
		"notification_time": "1700003700", "fixed": "0", "trigger_id": "3", "duration": "60", "sticky": "2", "notify": "1",
		"persistent": "1", "delete": "0", "check_interval": "5", "check_attempts": "4", "notification_number": "1", "value": "1",
		"status_code": "1", "return_code": "2", "options": "1", "when": "1700000100",
	}
	for _, name := range Names() {
		line := name
		for _, a := range commands[name].args {
			v := sample[a.name]
			if v == "" {
				v = "text"
			}
			line += ";" + v
		}
		cmd := mustParse(t, line)
		if cmd.Kind == "" {
			t.Errorf("%s has no kind", line)
		}
		if n := cmd.Normalize(); !reflect.DeepEqual(n, n.Normalize()) {
			t.Errorf("%s: Normalize is not stable", line)
		}
	}
}

// TestDocumentedCommandCount keeps the number announced by the README honest.
func TestDocumentedCommandCount(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	want := countLabel()
	if !strings.Contains(string(readme), want) {
		t.Errorf("README.md must announce %q", want)
	}
}

func countLabel() string { return strconv.Itoa(len(Names())) + " external commands" }
