// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestLogMergesTheEventsAsNagiosLogsThem(t *testing.T) {
	st, at := memory.New(), time.Unix(1_700_000_000, 0).UTC()
	must(t, st.AppendStateHistory(t.Context(), domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "web", ServiceDesc: "HTTP", State: "CRITICAL",
		StateType: domain.StateHard, Attempt: 3, Output: "refused", OccurredAt: at,
	}))
	must(t, st.AppendNotification(t.Context(), domain.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "web", NotificationType: domain.NotificationProblem, State: "DOWN",
		ContactName: "alice", CommandName: "mail", Output: "no answer", OccurredAt: at.Add(time.Second),
	}))
	must(t, st.AppendNotification(t.Context(), domain.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "web", NotificationType: domain.NotificationEventHandler, State: "DOWN",
		CommandName: "restart", OccurredAt: at.Add(2 * time.Second),
	}))
	got := query(t, st, "GET log\nColumns: class type message\n")
	want := [][]any{
		{logClassAlert, "HOST EVENT HANDLER", "[1700000002] HOST EVENT HANDLER: web;DOWN;HARD;1;restart"},
		{logClassNotification, "HOST NOTIFICATION", "[1700000001] HOST NOTIFICATION: alice;web;DOWN;mail;no answer"},
		{logClassAlert, "SERVICE ALERT", "[1700000000] SERVICE ALERT: web;HTTP;CRITICAL;HARD;3;refused"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// seedHistory makes the host "busy" change state every minute, after "quiet" did once.
func seedHistory(t *testing.T, changes int) (st *memory.Store, from time.Time) {
	t.Helper()
	st, from = memory.New(), time.Unix(1_700_000_000, 0).UTC()
	for _, name := range []string{"quiet", "busy"} {
		must(t, st.UpsertHostStatus(t.Context(), domain.HostStatus{Name: name}))
	}
	add := func(host, state string, at time.Time) {
		must(t, st.AppendStateHistory(t.Context(), domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: host, State: state, StateType: domain.StateHard, OccurredAt: at,
		}))
	}
	add("quiet", "DOWN", from.Add(-time.Hour))
	for i := range changes {
		add("busy", []string{"DOWN", "UP"}[i%2], from.Add(time.Duration(i)*time.Minute))
	}
	return st, from
}

// The stores return 500 rows at most: a query must not stop there, nor filter only the latest.
func TestLogGoesBeyondAPageOfTheStore(t *testing.T) {
	const changes = 1200
	st, from := seedHistory(t, changes)
	if n := len(query(t, st, "GET log\nColumns: time\n")); n != changes+1 {
		t.Errorf("%d entries, want %d", n, changes+1)
	}
	for _, tc := range []struct {
		filters string
		want    int
	}{
		{"Filter: host_name = quiet\nLimit: 5\n", 1},
		{"Filter: host_name = QUIET\n", 1},
		{"Filter: state = DOWN\nLimit: 550\n", 550},
		{"Limit: 7\n", 7},
		{fmt.Sprintf("Filter: time >= %d\nFilter: time < %d\n", from.Unix(), from.Add(10*time.Minute).Unix()), 10},
		{fmt.Sprintf("Filter: time > %d\nFilter: time <= %d\n", from.Unix(), from.Add(10*time.Minute).Unix()), 10},
	} {
		if n := len(query(t, st, "GET log\nColumns: time host_name\n"+tc.filters)); n != tc.want {
			t.Errorf("%q: %d entries, want %d", tc.filters, n, tc.want)
		}
	}
	if got := query(t, st, "GET log\nStats: state = UP\n")[0][0]; got != changes/2 {
		t.Errorf("counted %v entries, want %d", got, changes/2)
	}
}

func TestLogRefusesToCountWhatItDidNotRead(t *testing.T) {
	st, from := seedHistory(t, 30)
	few := ExecuteOptions{Role: "admin", MaxLogRows: 10}
	if rows := queryAs(t, st, few, "GET log\nColumns: time\n"); len(rows) != 10 || rows[0][0] != from.Add(29*time.Minute).Unix() {
		t.Errorf("got %d entries, want the 10 latest: %v", len(rows), rows)
	}
	if _, err := ExecuteWithOptions(t.Context(), st, "GET log\nStats: state = UP\n", few); StatusCode(err) != 413 {
		t.Errorf("err = %v, want a refusal", err)
	}
	if got := queryAs(t, st, few, "GET log\nFilter: host_name = quiet\nStats: state = DOWN\n")[0][0]; got != 1 {
		t.Errorf("counted %v entries of quiet, want 1", got)
	}
}

func TestLogRedactsEventHandlerArgsForNonAdmin(t *testing.T) {
	st, at := memory.New(), time.Unix(1_700_000_000, 0).UTC()
	must(t, st.AppendNotification(t.Context(), domain.NotificationLogEntry{
		ObjectType:       domain.ObjectHost,
		HostName:         "web",
		NotificationType: domain.NotificationEventHandler,
		State:            "DOWN",
		CommandName:      "restart_db",
		Command:          "restart_db!admin!topsecretpw",
		OccurredAt:       at,
	}))

	// Operator must NOT see secret !args in event handler log message.
	opRows := queryAs(t, st, ExecuteOptions{Role: "operator"}, "GET log\nColumns: message\n")
	if len(opRows) != 1 {
		t.Fatalf("expected 1 row for operator, got %v", opRows)
	}
	opMsg := fmt.Sprint(opRows[0][0])
	if strings.Contains(opMsg, "topsecretpw") || !strings.Contains(opMsg, "restart_db![REDACTED]![REDACTED]") {
		t.Fatalf("expected redacted !args for operator, got %q", opMsg)
	}

	// Viewer must NOT see any event handler command arguments.
	vRows := queryAs(t, st, ExecuteOptions{Role: "viewer"}, "GET log\nColumns: message\n")
	if len(vRows) != 1 {
		t.Fatalf("expected 1 row for viewer, got %v", vRows)
	}
	vMsg := fmt.Sprint(vRows[0][0])
	if strings.Contains(vMsg, "topsecretpw") || strings.Contains(vMsg, "!") {
		t.Fatalf("expected no command args for viewer, got %q", vMsg)
	}

	// Admin still sees the full event handler command.
	aRows := queryAs(t, st, ExecuteOptions{Role: "admin"}, "GET log\nColumns: message\n")
	if len(aRows) != 1 || !strings.Contains(fmt.Sprint(aRows[0][0]), "restart_db!admin!topsecretpw") {
		t.Fatalf("expected full event handler for admin, got %v", aRows)
	}
}
