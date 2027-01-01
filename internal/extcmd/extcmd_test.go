// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestParseExternalCommand_AllFamilies(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		check func(t *testing.T, cmd domain.ExternalCommand)
	}{
		{
			name: "SCHEDULE_FORCED_HOST_CHECK",
			line: "[1700000000] SCHEDULE_FORCED_HOST_CHECK;web-01;1700000060",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdForceCheck || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || c.Timestamp.Unix() != 1700000000 || c.StartTime == nil || c.StartTime.Unix() != 1700000060 {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_FORCED_SVC_CHECK_no_ts",
			line: "SCHEDULE_FORCED_SVC_CHECK;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdForceCheck || c.ObjectType != domain.ObjectService || c.HostName != "web-01" || c.ServiceDesc != "HTTP" || c.Author != "pipe" || c.Timestamp.IsZero() {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ACKNOWLEDGE_HOST_PROBLEM",
			line: "[1700000010] ACKNOWLEDGE_HOST_PROBLEM;web-01;2;1;1;alice;Investigating; ticket #42",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAcknowledge || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || !c.Sticky || !c.Notify || !c.Persistent || c.Author != "alice" || c.Comment != "Investigating; ticket #42" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ACKNOWLEDGE_SVC_PROBLEM",
			line: "[1700000011] ACKNOWLEDGE_SVC_PROBLEM;web-01;HTTP;0;1;0;bob;Known issue",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAcknowledge || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.Sticky || !c.Notify || c.Persistent || c.Author != "bob" || c.Comment != "Known issue" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "REMOVE_HOST_ACKNOWLEDGEMENT",
			line: "[1700000012] REMOVE_HOST_ACKNOWLEDGEMENT;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdRemoveAck || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "REMOVE_SVC_ACKNOWLEDGEMENT",
			line: "[1700000013] REMOVE_SVC_ACKNOWLEDGEMENT;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdRemoveAck || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_HOST_DOWNTIME",
			line: "[1700000020] SCHEDULE_HOST_DOWNTIME;db-primary;1700000100;1700003700;1;0;3600;sre;Kernel upgrade; planned",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleDowntime || c.ObjectType != domain.ObjectHost || c.HostName != "db-primary" || c.StartTime.Unix() != 1700000100 || c.EndTime.Unix() != 1700003700 || c.Author != "sre" || c.Comment != "Kernel upgrade; planned" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_SVC_DOWNTIME",
			line: "[1700000021] SCHEDULE_SVC_DOWNTIME;db-primary;PostgreSQL;1700000100;1700003700;1;0;3600;sre;Vacuum",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleDowntime || c.ObjectType != domain.ObjectService || c.ServiceDesc != "PostgreSQL" || c.Comment != "Vacuum" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_HOST_DOWNTIME",
			line: "[1700000022] DEL_HOST_DOWNTIME;dt-123",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdCancelDowntime || c.ObjectType != domain.ObjectHost || c.TargetID != "dt-123" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_SVC_DOWNTIME",
			line: "[1700000023] DEL_SVC_DOWNTIME;dt-456",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdCancelDowntime || c.ObjectType != domain.ObjectService || c.TargetID != "dt-456" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ADD_HOST_COMMENT",
			line: "[1700000030] ADD_HOST_COMMENT;web-01;1;ops;Reboot scheduled; see ticket",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAddComment || c.ObjectType != domain.ObjectHost || !c.Persistent || c.Author != "ops" || c.Comment != "Reboot scheduled; see ticket" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ADD_SVC_COMMENT",
			line: "[1700000031] ADD_SVC_COMMENT;web-01;HTTP;0;ops;Watching latency",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAddComment || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.Persistent || c.Comment != "Watching latency" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_HOST_COMMENT",
			line: "[1700000032] DEL_HOST_COMMENT;cmt-1",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDeleteComment || c.ObjectType != domain.ObjectHost || c.TargetID != "cmt-1" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_SVC_COMMENT",
			line: "[1700000033] DEL_SVC_COMMENT;cmt-2",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDeleteComment || c.ObjectType != domain.ObjectService || c.TargetID != "cmt-2" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "PROCESS_HOST_CHECK_RESULT",
			line: "[1700000040] PROCESS_HOST_CHECK_RESULT;web-01;0;PING OK | rta=3.2ms;50;150;0 pl=0%;20;60;0;100",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdPassiveCheckResult || c.ObjectType != domain.ObjectHost || c.ExitCode != 0 || c.Output != "PING OK" || c.PerfdataRaw != "rta=3.2ms;50;150;0 pl=0%;20;60;0;100" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "PROCESS_SERVICE_CHECK_RESULT",
			line: "[1700000041] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;2;HTTP CRITICAL - 503 | time=412ms;100;300;0",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdPassiveCheckResult || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.ExitCode != 2 || c.Output != "HTTP CRITICAL - 503" || c.PerfdataRaw != "time=412ms;100;300;0" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_CHECK",
			line: "[1700000050] ENABLE_HOST_CHECK;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_CHECK",
			line: "[1700000051] DISABLE_HOST_CHECK;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_SVC_CHECK",
			line: "[1700000052] ENABLE_SVC_CHECK;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableChecks || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_SVC_CHECK",
			line: "[1700000053] DISABLE_SVC_CHECK;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableChecks || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_NOTIFICATIONS",
			line: "[1700000054] ENABLE_HOST_NOTIFICATIONS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableNotifications || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_NOTIFICATIONS",
			line: "[1700000055] DISABLE_HOST_NOTIFICATIONS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableNotifications || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_SVC_NOTIFICATIONS",
			line: "[1700000056] ENABLE_SVC_NOTIFICATIONS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableNotifications || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_SVC_NOTIFICATIONS",
			line: "[1700000057] DISABLE_SVC_NOTIFICATIONS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableNotifications || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_CONTACT_DOWNTIME",
			line: "[1700000060] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700000100;1700003700;alice;Vacation",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleContactDowntime || c.ContactName != "oncall-sre" || c.StartTime.Unix() != 1700000100 || c.EndTime.Unix() != 1700003700 || c.Author != "alice" || c.Comment != "Vacation" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_CONTACT_DOWNTIME_extended_8arg",
			line: "[1700000060] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700000100;1700003700;1;0;3600;alice;PTO; out of office",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleContactDowntime || c.ContactName != "oncall-sre" || c.Author != "alice" || c.Comment != "PTO; out of office" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
		{
			name: "DEL_CONTACT_DOWNTIME",
			line: "[1700000061] DEL_CONTACT_DOWNTIME;cdt-9",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdCancelContactDowntime || c.TargetID != "cdt-9" {
					t.Fatalf("unexpected cmd: %+v", c)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := ParseExternalCommand(tc.line, "pipe")
			if err != nil {
				t.Fatalf("ParseExternalCommand(%q) error: %v", tc.line, err)
			}
			tc.check(t, cmd)
		})
	}

	// Error cases
	badLines := []string{
		"",
		"[1700000000",
		"[1700000000]",
		"[notanumber] ENABLE_HOST_CHECK;web-01",
		"[1700000000] UNKNOWN_COMMAND;foo",
		"[1700000000] PROCESS_HOST_CHECK_RESULT;web-01;3;unknown not valid for hosts",
		"[1700000000] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;9;bad code",
		"[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;3;1;1;alice;invalid sticky",
		"[1700000000] SCHEDULE_HOST_DOWNTIME;web-01;1700003700;1700000100;1;0;3600;alice;inverted",
		"[1700000000] SCHEDULE_HOST_DOWNTIME;web-01;1700000100;1700003700;2;0;3600;alice;bad fixed",
		"[1700000000] SCHEDULE_HOST_DOWNTIME;web-01;1700000100;1700003700;0;0;0;alice;flexible zero duration",
		"[1700000000] SCHEDULE_HOST_DOWNTIME;web-01;1700000100;1700003700;1;-1;3600;alice;bad trigger",
		"[1700000000] SCHEDULE_SVC_DOWNTIME;web-01;HTTP;1700000100;1700003700;1;0;abc;alice;bad duration",
		"[1700000000] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700003700;1700000100;alice;inverted",
		"[1700000000] ADD_HOST_COMMENT;web-01;1;alice;",
		"[1700000000] ADD_HOST_COMMENT;web-01;1;alice;hi\nSHUTDOWN_PROGRAM",
		"[1700000000] ADD_HOST_COMMENT;web-01;1;alice;hi\r\nSHUTDOWN_PROGRAM",
		"[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;alice;line1\nline2",
		"[1700000000] ENABLE_HOST_CHECK;web-01\nSHUTDOWN_PROGRAM",
		"[1700000000] ADD_HOST_COMMENT;web-01;1;alice;null\x00byte",
		"[1700000042] PROCESS_HOST_CHECK_RESULT;web-01\nSHUTDOWN_PROGRAM;0;OK",
		"[1700000042] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP\nEVIL;0;OK",
		"[1700000042] PROCESS_HOST_CHECK_RESULT;web-01;0;OK\x00nul",
	}
	for _, line := range badLines {
		if _, err := ParseExternalCommand(line, "pipe"); err == nil {
			t.Errorf("expected error for invalid command line %q, got nil", line)
		}
	}

	// Nagios sticky=1 is NORMAL (false); sticky=2 is STICKY (true).
	ackNormal, err := ParseExternalCommand("[1700000010] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;1;alice;normal ack", "pipe")
	if err != nil || ackNormal.Sticky {
		t.Fatalf("expected sticky=1 -> Sticky=false, got err=%v sticky=%v", err, ackNormal.Sticky)
	}
	ackSvcNormal, err := ParseExternalCommand("[1700000011] ACKNOWLEDGE_SVC_PROBLEM;web-01;HTTP;1;0;0;bob;normal svc ack", "pipe")
	if err != nil || ackSvcNormal.Sticky {
		t.Fatalf("expected svc sticky=1 -> Sticky=false, got err=%v sticky=%v", err, ackSvcNormal.Sticky)
	}

	// Multiline longOutput is split into Output (first line) and LongOutput (remainder) without duplication.
	mlHost, err := ParseExternalCommand("[1700000042] PROCESS_HOST_CHECK_RESULT;web-01;2;DOWN\nline2 detail|rta=99ms", "pipe")
	if err != nil {
		t.Fatalf("multiline host passive result error: %v", err)
	}
	if mlHost.Output != "DOWN" || mlHost.LongOutput != "line2 detail" || mlHost.PerfdataRaw != "rta=99ms" {
		t.Fatalf("expected Output/LongOutput split without duplication, got output=%q long=%q perf=%q", mlHost.Output, mlHost.LongOutput, mlHost.PerfdataRaw)
	}
	mlSvc, err := ParseExternalCommand("[1700000043] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;3;UNKNOWN\nstack trace|lat=10ms", "pipe")
	if err != nil {
		t.Fatalf("multiline svc passive result error: %v", err)
	}
	if mlSvc.Output != "UNKNOWN" || mlSvc.LongOutput != "stack trace" || mlSvc.PerfdataRaw != "lat=10ms" {
		t.Fatalf("expected svc Output/LongOutput split without duplication, got output=%q long=%q perf=%q", mlSvc.Output, mlSvc.LongOutput, mlSvc.PerfdataRaw)
	}
}

func TestParseExternalCommand_Nagios34Commands(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		check func(t *testing.T, c domain.ExternalCommand)
	}{
		{
			name: "SCHEDULE_HOST_CHECK",
			line: "[1700000000] SCHEDULE_HOST_CHECK;web-01;1700000090",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleCheck || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || c.StartTime == nil || c.StartTime.Unix() != 1700000090 {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_SVC_CHECK",
			line: "[1700000000] SCHEDULE_SVC_CHECK;web-01;HTTP;1700000091",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleCheck || c.ObjectType != domain.ObjectService || c.HostName != "web-01" || c.ServiceDesc != "HTTP" || c.StartTime == nil || c.StartTime.Unix() != 1700000091 {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_HOST_SVC_CHECKS",
			line: "[1700000000] SCHEDULE_HOST_SVC_CHECKS;web-01;1700000092",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleHostSvcChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || c.Forced || c.StartTime == nil || c.StartTime.Unix() != 1700000092 {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_FORCED_HOST_SVC_CHECKS",
			line: "[1700000000] SCHEDULE_FORCED_HOST_SVC_CHECKS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleHostSvcChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || !c.Forced || c.StartTime != nil {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_HOST_SVC_DOWNTIME",
			line: "[1700000000] SCHEDULE_HOST_SVC_DOWNTIME;web-01;1700000100;1700003700;1;0;3600;alice;Patch; all",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleHostSvcDowntime || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || c.StartTime.Unix() != 1700000100 || c.EndTime.Unix() != 1700003700 || c.Author != "alice" || c.Comment != "Patch; all" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_HOSTGROUP_HOST_DOWNTIME",
			line: "[1700000000] SCHEDULE_HOSTGROUP_HOST_DOWNTIME;web-servers;1700000100;1700003700;1;0;3600;alice;Rack move",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleHostgroupDowntime || c.ObjectType != domain.ObjectHost || c.HostGroup != "web-servers" || c.IncludeServices || c.Author != "alice" || c.Comment != "Rack move" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SCHEDULE_HOSTGROUP_SVC_DOWNTIME",
			line: "[1700000000] SCHEDULE_HOSTGROUP_SVC_DOWNTIME;web-servers;1700000100;1700003700;1;0;3600;alice;Rolling restart",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdScheduleHostgroupDowntime || c.ObjectType != domain.ObjectService || c.HostGroup != "web-servers" || !c.IncludeServices || c.Author != "alice" || c.Comment != "Rolling restart" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ACKNOWLEDGE_HOST_PROBLEM_EXPIRE",
			line: "[1700000000] ACKNOWLEDGE_HOST_PROBLEM_EXPIRE;web-01;2;1;1;1700086400;alice;Ticket #9",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAcknowledge || c.ObjectType != domain.ObjectHost || !c.Sticky || !c.Notify || !c.Persistent || c.ExpiresAt == nil || c.ExpiresAt.Unix() != 1700086400 || c.Author != "alice" || c.Comment != "Ticket #9" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ACKNOWLEDGE_SVC_PROBLEM_EXPIRE",
			line: "[1700000000] ACKNOWLEDGE_SVC_PROBLEM_EXPIRE;web-01;HTTP;1;0;1;1700086400;bob;Temp ack; 24h",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdAcknowledge || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.Sticky || c.Notify || !c.Persistent || c.ExpiresAt == nil || c.ExpiresAt.Unix() != 1700086400 || c.Author != "bob" || c.Comment != "Temp ack; 24h" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_PASSIVE_HOST_CHECKS",
			line: "[1700000000] ENABLE_PASSIVE_HOST_CHECKS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnablePassiveChecks || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_PASSIVE_HOST_CHECKS",
			line: "[1700000000] DISABLE_PASSIVE_HOST_CHECKS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisablePassiveChecks || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_PASSIVE_SVC_CHECKS",
			line: "[1700000000] ENABLE_PASSIVE_SVC_CHECKS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnablePassiveChecks || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_PASSIVE_SVC_CHECKS",
			line: "[1700000000] DISABLE_PASSIVE_SVC_CHECKS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisablePassiveChecks || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_EVENT_HANDLER",
			line: "[1700000000] ENABLE_HOST_EVENT_HANDLER;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableEventHandler || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_EVENT_HANDLER",
			line: "[1700000000] DISABLE_HOST_EVENT_HANDLER;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableEventHandler || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_SVC_EVENT_HANDLER",
			line: "[1700000000] ENABLE_SVC_EVENT_HANDLER;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableEventHandler || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_SVC_EVENT_HANDLER",
			line: "[1700000000] DISABLE_SVC_EVENT_HANDLER;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableEventHandler || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_FLAP_DETECTION",
			line: "[1700000000] ENABLE_HOST_FLAP_DETECTION;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableFlapDetection || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_FLAP_DETECTION",
			line: "[1700000000] DISABLE_HOST_FLAP_DETECTION;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableFlapDetection || c.ObjectType != domain.ObjectHost {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_SVC_FLAP_DETECTION",
			line: "[1700000000] ENABLE_SVC_FLAP_DETECTION;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableFlapDetection || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_SVC_FLAP_DETECTION",
			line: "[1700000000] DISABLE_SVC_FLAP_DETECTION;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableFlapDetection || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_SVC_CHECKS",
			line: "[1700000000] ENABLE_HOST_SVC_CHECKS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableChecks || c.ObjectType != domain.ObjectHost || !c.IncludeServices {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_SVC_CHECKS",
			line: "[1700000000] DISABLE_HOST_SVC_CHECKS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableChecks || c.ObjectType != domain.ObjectHost || !c.IncludeServices {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "ENABLE_HOST_SVC_NOTIFICATIONS",
			line: "[1700000000] ENABLE_HOST_SVC_NOTIFICATIONS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdEnableNotifications || c.ObjectType != domain.ObjectHost || !c.IncludeServices {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DISABLE_HOST_SVC_NOTIFICATIONS",
			line: "[1700000000] DISABLE_HOST_SVC_NOTIFICATIONS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDisableNotifications || c.ObjectType != domain.ObjectHost || !c.IncludeServices {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SEND_CUSTOM_HOST_NOTIFICATION",
			line: "[1700000000] SEND_CUSTOM_HOST_NOTIFICATION;web-01;3;alice;Testing pager; urgent",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdSendCustomNotification || c.ObjectType != domain.ObjectHost || !c.Broadcast || !c.Forced || c.Author != "alice" || c.Comment != "Testing pager; urgent" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "SEND_CUSTOM_SVC_NOTIFICATION",
			line: "[1700000000] SEND_CUSTOM_SVC_NOTIFICATION;web-01;HTTP;2;bob;Forced test",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdSendCustomNotification || c.ObjectType != domain.ObjectService || c.ServiceDesc != "HTTP" || c.Broadcast || !c.Forced || c.Author != "bob" || c.Comment != "Forced test" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DEL_ALL_HOST_COMMENTS",
			line: "[1700000000] DEL_ALL_HOST_COMMENTS;web-01",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDeleteAllComments || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "DEL_ALL_SVC_COMMENTS",
			line: "[1700000000] DEL_ALL_SVC_COMMENTS;web-01;HTTP",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdDeleteAllComments || c.ObjectType != domain.ObjectService || c.HostName != "web-01" || c.ServiceDesc != "HTTP" {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "CHANGE_NORMAL_HOST_CHECK_INTERVAL",
			line: "[1700000000] CHANGE_NORMAL_HOST_CHECK_INTERVAL;web-01;5",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdChangeCheckInterval || c.ObjectType != domain.ObjectHost || c.HostName != "web-01" || c.IntervalUnits != 5 || c.IntervalSec != 0 {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
		{
			name: "CHANGE_NORMAL_SVC_CHECK_INTERVAL",
			line: "[1700000000] CHANGE_NORMAL_SVC_CHECK_INTERVAL;web-01;HTTP;0.5",
			check: func(t *testing.T, c domain.ExternalCommand) {
				if c.Kind != domain.CmdChangeCheckInterval || c.ObjectType != domain.ObjectService || c.HostName != "web-01" || c.ServiceDesc != "HTTP" || c.IntervalUnits != 0.5 || c.IntervalSec != 0 {
					t.Fatalf("unexpected: %+v", c)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := ParseExternalCommand(tc.line, "pipe")
			if err != nil {
				t.Fatalf("ParseExternalCommand(%q) error: %v", tc.line, err)
			}
			tc.check(t, cmd)
		})
	}

	badLines := []string{
		"SCHEDULE_HOST_CHECK;",
		"SCHEDULE_SVC_CHECK;web-01",
		"SCHEDULE_HOST_SVC_CHECKS;web-01;notats",
		"SCHEDULE_HOSTGROUP_HOST_DOWNTIME;grp;1700003700;1700000100;1;0;3600;alice;inverted",
		"ACKNOWLEDGE_HOST_PROBLEM_EXPIRE;web-01;2;1;1;notats;alice;msg",
		"SEND_CUSTOM_HOST_NOTIFICATION;web-01;-1;alice;msg",
		"SEND_CUSTOM_SVC_NOTIFICATION;web-01;HTTP;1;alice;",
		"DEL_ALL_SVC_COMMENTS;web-01",
		"CHANGE_NORMAL_HOST_CHECK_INTERVAL;web-01;0",
		"CHANGE_NORMAL_SVC_CHECK_INTERVAL;web-01;HTTP;-5",
		"CHANGE_NORMAL_HOST_CHECK_INTERVAL;web-01;NaN",
		"CHANGE_NORMAL_HOST_CHECK_INTERVAL;web-01;Inf",
	}
	for _, line := range badLines {
		if _, err := ParseExternalCommand(line, "pipe"); err == nil {
			t.Errorf("expected error for invalid command %q, got nil", line)
		}
	}
}

func TestParseExternalCommandWithTime(t *testing.T) {
	fixed := time.Date(2026, 8, 15, 12, 30, 0, 0, time.UTC)
	cmd, err := ParseExternalCommandWithTime("ENABLE_HOST_CHECK;web-01", "ops", fixed)
	if err != nil {
		t.Fatalf("ParseExternalCommandWithTime: %v", err)
	}
	if !cmd.Timestamp.Equal(fixed) {
		t.Fatalf("Timestamp = %v, want %v", cmd.Timestamp, fixed)
	}

	// Zero fallback time must populate current UTC timestamp rather than zero.
	cmd2, err := ParseExternalCommandWithTime("ENABLE_HOST_CHECK;web-01", "ops", time.Time{})
	if err != nil {
		t.Fatalf("ParseExternalCommandWithTime(zero): %v", err)
	}
	if cmd2.Timestamp.IsZero() {
		t.Fatal("expected non-zero Timestamp when now is zero")
	}

	// Regression checks: interval overflow/range, unix timestamp bounds, strict 0/1 bools, forced svc check time.
	forced, err := ParseExternalCommand("[1700000000] SCHEDULE_FORCED_SVC_CHECK;web-01;HTTP;1700000120", "pipe")
	if err != nil || forced.StartTime == nil || forced.StartTime.Unix() != 1700000120 {
		t.Fatalf("SCHEDULE_FORCED_SVC_CHECK check_time mismatch: err=%v cmd=%+v", err, forced)
	}
	for _, bad := range []string{
		"CHANGE_NORMAL_HOST_CHECK_INTERVAL;web-01;1e308",
		"CHANGE_NORMAL_HOST_CHECK_INTERVAL;web-01;99999999",
		"[-1] ENABLE_HOST_CHECK;web-01",
		"[253402300800] ENABLE_HOST_CHECK;web-01",
		"[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;true;1;alice;msg",
		"[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;2;1;alice;msg",
		"[1700000000] ADD_HOST_COMMENT;web-01;yes;alice;msg",
	} {
		if _, err := ParseExternalCommand(bad, "pipe"); err == nil {
			t.Errorf("expected error for invalid command %q", bad)
		}
	}
}
