// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/extcmd"
)

// loggedCommands returns the commands that the Scheduler reported after an event.
func loggedCommands(t *testing.T, d *Daemon, cursor uint64) []string {
	t.Helper()
	var lines []string
	for _, b := range d.FetchBroks(cursor, 1000).Broks {
		if b.Type != domain.BrokExternalCommand {
			continue
		}
		var c domain.ExternalCommandLog
		if err := json.Unmarshal(b.Payload, &c); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, c.Line)
	}
	return lines
}

func parsedCommand(t *testing.T, line string) domain.ExternalCommand {
	t.Helper()
	cmd, err := extcmd.ParseExternalCommand(line, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestCommandsCarriedOutAreReported(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	cursor := d.FetchBroks(0, 1000).LastSeq
	mustExecute(t, d,
		parsedCommand(t, "[1700000000] DISABLE_HOST_NOTIFICATIONS;h"),
		parsedCommand(t, "CHANGE_CUSTOM_HOST_VAR;h;SNMP;s3cret"),
		result(svcS, 2, "down"),
		domain.ExternalCommand{Kind: domain.CmdEnableNotifications, ObjectType: domain.ObjectHost, HostName: "h"},
	)
	if err := d.ExecuteCommand(parsedCommand(t, "DISABLE_HOST_CHECK;unknown")); err == nil {
		t.Fatal("a command on an unknown host was carried out")
	}
	want := []string{"DISABLE_HOST_NOTIFICATIONS;h", "CHANGE_CUSTOM_HOST_VAR;h;SNMP;***", "ENABLE_NOTIFICATIONS;h"}
	if got := loggedCommands(t, d, cursor); !slices.Equal(got, want) {
		t.Fatalf("reported %q, want %q", got, want)
	}
}

// Tools that read status.dat or retention.dat only know comments and downtimes by number.
func TestCommandsDesignateByNumber(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	start, end := testNow, testNow.Add(time.Hour)
	mustExecute(t, d,
		domain.ExternalCommand{Kind: domain.CmdAddComment, ObjectType: domain.ObjectHost, HostName: "h", Author: "alice", Comment: "x"},
		domain.ExternalCommand{Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "h", StartTime: &start, EndTime: &end, Author: "alice", Comment: "x"},
		domain.ExternalCommand{Kind: domain.CmdScheduleContactDowntime, ContactName: "alice", StartTime: &start, EndTime: &end, Author: "alice", Comment: "x"},
	)
	var lines []string
	for _, c := range d.comments {
		lines = append(lines, "DEL_HOST_COMMENT;"+strconv.FormatInt(c.Number(), 10))
	}
	for _, dt := range d.downtimes {
		lines = append(lines, "DEL_HOST_DOWNTIME;"+strconv.FormatInt(dt.Number(), 10))
	}
	for _, cd := range d.contactDowntimes {
		lines = append(lines, "DEL_CONTACT_DOWNTIME;"+strconv.FormatInt(cd.Number(), 10))
	}
	if len(lines) != 3 {
		t.Fatalf("nothing to delete: %q", lines)
	}
	for _, l := range lines {
		mustExecute(t, d, parsedCommand(t, l))
	}
	if len(d.comments) != 0 || len(d.contactDowntimes) != 0 {
		t.Errorf("left: comments %v, contact downtimes %v", d.comments, d.contactDowntimes)
	}
	for _, dt := range d.downtimes {
		if !dt.Cancelled {
			t.Errorf("left: %+v", dt)
		}
	}
}
