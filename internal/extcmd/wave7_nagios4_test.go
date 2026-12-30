// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave7_Nagios45Commands(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()

	cases := []struct {
		line  string
		kind  domain.ExternalCommandKind
		check func(t *testing.T, cmd domain.ExternalCommand)
	}{
		{"ENABLE_CONTACT_HOST_NOTIFICATIONS;alice", domain.CmdEnableContactHostNotifications, func(t *testing.T, c domain.ExternalCommand) {
			if c.ContactName != "alice" || c.ObjectType != domain.ObjectHost {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"DISABLE_CONTACT_HOST_NOTIFICATIONS;alice", domain.CmdDisableContactHostNotifications, nil},
		{"ENABLE_CONTACT_SVC_NOTIFICATIONS;alice", domain.CmdEnableContactSvcNotifications, func(t *testing.T, c domain.ExternalCommand) {
			if c.ContactName != "alice" || c.ObjectType != domain.ObjectService {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"DISABLE_CONTACT_SVC_NOTIFICATIONS;alice", domain.CmdDisableContactSvcNotifications, nil},
		{"ENABLE_CONTACTGROUP_HOST_NOTIFICATIONS;admins", domain.CmdEnableContactGroupHostNotifications, func(t *testing.T, c domain.ExternalCommand) {
			if c.ContactGroup != "admins" || c.ObjectType != domain.ObjectHost {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"DISABLE_CONTACTGROUP_HOST_NOTIFICATIONS;admins", domain.CmdDisableContactGroupHostNotifications, nil},
		{"ENABLE_CONTACTGROUP_SVC_NOTIFICATIONS;admins", domain.CmdEnableContactGroupSvcNotifications, nil},
		{"DISABLE_CONTACTGROUP_SVC_NOTIFICATIONS;admins", domain.CmdDisableContactGroupSvcNotifications, nil},
		{"ENABLE_HOST_AND_CHILD_NOTIFICATIONS;core-rtr", domain.CmdEnableHostAndChildNotifications, nil},
		{"DISABLE_HOST_AND_CHILD_NOTIFICATIONS;core-rtr", domain.CmdDisableHostAndChildNotifications, nil},
		{"ENABLE_ALL_NOTIFICATIONS_BEYOND_HOST;core-rtr", domain.CmdEnableAllNotificationsBeyondHost, nil},
		{"DISABLE_ALL_NOTIFICATIONS_BEYOND_HOST;core-rtr", domain.CmdDisableAllNotificationsBeyondHost, nil},
		{"ENABLE_HOSTGROUP_PASSIVE_HOST_CHECKS;web", domain.CmdEnableHostgroupPassiveChecks, func(t *testing.T, c domain.ExternalCommand) {
			if c.HostGroup != "web" || c.IncludeServices {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"DISABLE_HOSTGROUP_PASSIVE_HOST_CHECKS;web", domain.CmdDisableHostgroupPassiveChecks, nil},
		{"ENABLE_HOSTGROUP_PASSIVE_SVC_CHECKS;web", domain.CmdEnableHostgroupPassiveChecks, func(t *testing.T, c domain.ExternalCommand) {
			if c.HostGroup != "web" || !c.IncludeServices {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"DISABLE_HOSTGROUP_PASSIVE_SVC_CHECKS;web", domain.CmdDisableHostgroupPassiveChecks, nil},
		{"ENABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS;http", domain.CmdEnableServicegroupPassiveChecks, nil},
		{"DISABLE_SERVICEGROUP_PASSIVE_SVC_CHECKS;http", domain.CmdDisableServicegroupPassiveChecks, nil},
		{"ENABLE_SERVICEGROUP_HOST_CHECKS;http", domain.CmdEnableServicegroupHostChecks, nil},
		{"DISABLE_SERVICEGROUP_HOST_CHECKS;http", domain.CmdDisableServicegroupHostChecks, nil},
		{"ENABLE_SERVICEGROUP_HOST_NOTIFICATIONS;http", domain.CmdEnableServicegroupHostNotifications, nil},
		{"DISABLE_SERVICEGROUP_HOST_NOTIFICATIONS;http", domain.CmdDisableServicegroupHostNotifications, nil},
		{"CHANGE_HOST_CHECK_COMMAND;web-01;check_ping!100,20%", domain.CmdChangeCheckCommand, func(t *testing.T, c domain.ExternalCommand) {
			if c.HostName != "web-01" || c.CommandName != "check_ping!100,20%" || c.ObjectType != domain.ObjectHost {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_SVC_CHECK_COMMAND;web-01;HTTP;check_http!-p 8080", domain.CmdChangeCheckCommand, func(t *testing.T, c domain.ExternalCommand) {
			if c.HostName != "web-01" || c.ServiceDesc != "HTTP" || c.CommandName != "check_http!-p 8080" || c.ObjectType != domain.ObjectService {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_HOST_CHECK_TIMEPERIOD;web-01;workhours", domain.CmdChangeCheckTimeperiod, func(t *testing.T, c domain.ExternalCommand) {
			if c.TimePeriodName != "workhours" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_SVC_CHECK_TIMEPERIOD;web-01;HTTP;24x7", domain.CmdChangeCheckTimeperiod, nil},
		{"CHANGE_HOST_NOTIFICATION_TIMEPERIOD;web-01;workhours", domain.CmdChangeNotificationTimeperiod, nil},
		{"CHANGE_SVC_NOTIFICATION_TIMEPERIOD;web-01;HTTP;24x7", domain.CmdChangeNotificationTimeperiod, nil},
		{"CHANGE_CONTACT_HOST_NOTIFICATION_TIMEPERIOD;alice;workhours", domain.CmdChangeContactNotificationTimeperiod, func(t *testing.T, c domain.ExternalCommand) {
			if c.ContactName != "alice" || c.ObjectType != domain.ObjectHost || c.TimePeriodName != "workhours" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_CONTACT_SVC_NOTIFICATION_TIMEPERIOD;alice;24x7", domain.CmdChangeContactNotificationTimeperiod, func(t *testing.T, c domain.ExternalCommand) {
			if c.ContactName != "alice" || c.ObjectType != domain.ObjectService || c.TimePeriodName != "24x7" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_CUSTOM_CONTACT_VAR;alice;_oncall;primary", domain.CmdChangeCustomContactVar, func(t *testing.T, c domain.ExternalCommand) {
			if c.ContactName != "alice" || c.VarName != "ONCALL" || c.VarValue != "primary" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_HOST_MODATTR;web-01;42", domain.CmdChangeModAttr, func(t *testing.T, c domain.ExternalCommand) {
			if c.ModAttr != 42 || c.ModAttrTarget != "host" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_SVC_MODATTR;web-01;HTTP;7", domain.CmdChangeModAttr, func(t *testing.T, c domain.ExternalCommand) {
			if c.ModAttr != 7 || c.ModAttrTarget != "service" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_CONTACT_MODATTR;alice;3", domain.CmdChangeContactModAttr, func(t *testing.T, c domain.ExternalCommand) {
			if c.ModAttr != 3 || c.ModAttrTarget != "contact" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_CONTACT_MODHATTR;alice;5", domain.CmdChangeContactModAttr, func(t *testing.T, c domain.ExternalCommand) {
			if c.ModAttr != 5 || c.ModAttrTarget != "host" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_CONTACT_MODSATTR;alice;9", domain.CmdChangeContactModAttr, func(t *testing.T, c domain.ExternalCommand) {
			if c.ModAttr != 9 || c.ModAttrTarget != "service" {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_HOST_NOTIFICATION_OPTIONS;web-01;d,u,r", domain.CmdChangeNotificationOptions, func(t *testing.T, c domain.ExternalCommand) {
			if c.Options != "d,u,r" || c.ObjectType != domain.ObjectHost {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"CHANGE_SVC_NOTIFICATION_OPTIONS;web-01;HTTP;w,c,r", domain.CmdChangeNotificationOptions, func(t *testing.T, c domain.ExternalCommand) {
			if c.Options != "w,c,r" || c.ObjectType != domain.ObjectService {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"PROCESS_FILE;/var/lib/nagios/commands.batch;1", domain.CmdProcessFile, func(t *testing.T, c domain.ExternalCommand) {
			if c.FilePath != "/var/lib/nagios/commands.batch" || !c.Forced {
				t.Fatalf("unexpected: %+v", c)
			}
		}},
		{"SAVE_STATE_INFORMATION", domain.CmdSaveStateInformation, nil},
		{"READ_STATE_INFORMATION", domain.CmdReadStateInformation, nil},
		{"LOG_ROTATION", domain.CmdLogRotation, nil},
	}

	if len(cases) != 42 {
		t.Fatalf("expected 42 new Nagios 4.5 command names in wave7 test, got %d", len(cases))
	}

	for _, tc := range cases {
		cmd, err := ParseExternalCommandWithTime("[1700000000] "+tc.line, "admin", now)
		if err != nil {
			t.Fatalf("ParseExternalCommand(%q) failed: %v", tc.line, err)
		}
		if cmd.Kind != tc.kind {
			t.Fatalf("line %q: kind = %q, want %q", tc.line, cmd.Kind, tc.kind)
		}
		if tc.check != nil {
			tc.check(t, cmd)
		}
	}

	// Error cases
	for _, bad := range []string{
		"PROCESS_FILE;/tmp/x;2",
		"CHANGE_HOST_MODATTR;web-01;notanint",
		"CHANGE_CUSTOM_CONTACT_VAR;alice",
		"ENABLE_CONTACT_HOST_NOTIFICATIONS;",
	} {
		if _, err := ParseExternalCommandWithTime(bad, "admin", now); err == nil {
			t.Fatalf("expected error for invalid command %q", bad)
		}
	}
}
