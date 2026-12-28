// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"testing"
	"time"
)

func FuzzParseExternalCommand(f *testing.F) {
	seeds := []struct {
		line   string
		author string
	}{
		{"", "pipe"},
		{"[1700000000] SCHEDULE_FORCED_HOST_CHECK;web-01;1700000060", "pipe"},
		{"SCHEDULE_FORCED_SVC_CHECK;web-01;HTTP", "ops"},
		{"[1700000010] ACKNOWLEDGE_HOST_PROBLEM;web-01;2;1;1;alice;Investigating; ticket #42", "pipe"},
		{"[1700000011] ACKNOWLEDGE_SVC_PROBLEM;web-01;HTTP;0;1;0;bob;Known issue", "pipe"},
		{"[1700000012] REMOVE_HOST_ACKNOWLEDGEMENT;web-01", "pipe"},
		{"[1700000013] REMOVE_SVC_ACKNOWLEDGEMENT;web-01;HTTP", "pipe"},
		{"[1700000020] SCHEDULE_HOST_DOWNTIME;db-primary;1700000100;1700003700;1;0;3600;sre;Kernel upgrade; planned", "pipe"},
		{"[1700000021] SCHEDULE_SVC_DOWNTIME;db-primary;PostgreSQL;1700000100;1700003700;1;0;3600;sre;Vacuum", "pipe"},
		{"[1700000022] DEL_HOST_DOWNTIME;dt-123", "pipe"},
		{"[1700000023] DEL_SVC_DOWNTIME;dt-456", "pipe"},
		{"[1700000030] ADD_HOST_COMMENT;web-01;1;ops;Reboot scheduled; see ticket", "pipe"},
		{"[1700000031] ADD_SVC_COMMENT;web-01;HTTP;0;ops;Watching latency", "pipe"},
		{"[1700000032] DEL_HOST_COMMENT;cmt-1", "pipe"},
		{"[1700000033] DEL_SVC_COMMENT;cmt-2", "pipe"},
		{"[1700000040] PROCESS_HOST_CHECK_RESULT;web-01;0;PING OK | rta=3.2ms;50;150;0 pl=0%;20;60;0;100", "pipe"},
		{"[1700000041] PROCESS_SERVICE_CHECK_RESULT;web-01;HTTP;2;HTTP CRITICAL - 503 | time=412ms;100;300;0", "pipe"},
		{"[1700000050] ENABLE_HOST_CHECK;web-01", "pipe"},
		{"[1700000051] DISABLE_HOST_CHECK;web-01", "pipe"},
		{"[1700000052] ENABLE_SVC_CHECK;web-01;HTTP", "pipe"},
		{"[1700000053] DISABLE_SVC_CHECK;web-01;HTTP", "pipe"},
		{"[1700000054] ENABLE_HOST_NOTIFICATIONS;web-01", "pipe"},
		{"[1700000055] DISABLE_HOST_NOTIFICATIONS;web-01", "pipe"},
		{"[1700000056] ENABLE_SVC_NOTIFICATIONS;web-01;HTTP", "pipe"},
		{"[1700000057] DISABLE_SVC_NOTIFICATIONS;web-01;HTTP", "pipe"},
		{"[1700000060] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700000100;1700003700;alice;Vacation", "pipe"},
		{"[1700000060] SCHEDULE_CONTACT_DOWNTIME;oncall-sre;1700000100;1700003700;1;0;3600;alice;PTO", "pipe"},
		{"[1700000061] DEL_CONTACT_DOWNTIME;cdt-9", "pipe"},
		{"[1700000000", "pipe"},
		{"[]", ""},
		{"[9999999999999999999999999] ENABLE_HOST_CHECK;h", "pipe"},
		{"[0] ;;;;", ""},
		{"PROCESS_SERVICE_CHECK_RESULT;h;s;0;line1\nline2|a=1;2;3|b=4", "nsca"},
	}
	for _, s := range seeds {
		f.Add(s.line, s.author)
	}

	fixedNow := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, line, author string) {
		cmd, err := ParseExternalCommandWithTime(line, author, fixedNow)
		if err != nil {
			return
		}
		if cmd.Kind == "" {
			t.Fatalf("ParseExternalCommandWithTime(%q) returned empty Kind with nil error", line)
		}
		if cmd.StartTime != nil && cmd.EndTime != nil && !cmd.EndTime.After(*cmd.StartTime) {
			t.Fatalf("ParseExternalCommandWithTime(%q) returned EndTime <= StartTime", line)
		}
	})
}
