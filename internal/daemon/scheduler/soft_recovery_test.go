// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

// As in Nagios, a problem that ends before it is certain ends in a SOFT state: the log and the
// event handlers say so. Nobody is notified.
func TestAProblemThatEndsBeforeItIsCertain(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Services[0].MaxCheckAttempts, slice.Services[0].EventHandler, slice.Services[0].EventHandlerEnabled = 4, "handler", true
	slice.Commands = append(slice.Commands, domain.Command{Name: "handler", CommandLine: "/bin/h $SERVICESTATE$ $SERVICESTATETYPE$ $SERVICEATTEMPT$ [$NOTIFICATIONTYPE$]"})
	d, _ := newLoadedScheduler(t, testNow, slice, nil)
	mustExecute(t, d, result(hostH, 0, "UP"), result(svcS, 0, "OK"))
	cursor := d.FetchBroks(0, 100).LastSeq
	mustExecute(t, d, result(svcS, 2, "refused"), result(svcS, 2, "refused"), result(svcS, 0, "OK"))

	var lines []string
	for _, a := range leaseAlerts(d) {
		if a.Kind != domain.NotificationKindEventHandler {
			t.Fatalf("somebody was notified: %+v", a)
		}
		lines = append(lines, a.CommandLine)
	}
	want := []string{"/bin/h CRITICAL SOFT 1 []", "/bin/h CRITICAL SOFT 2 []", "/bin/h OK SOFT 3 []"}
	if !slices.Equal(lines, want) {
		t.Errorf("event handlers: got %q\nwant %q", lines, want)
	}
	var last domain.StateHistoryEntry
	for _, b := range d.FetchBroks(cursor, 100).Broks {
		if b.Type == domain.BrokStateHistory {
			if err := json.Unmarshal(b.Payload, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if last.State != "OK" || last.StateType != domain.StateSoft || last.Attempt != 3 {
		t.Errorf("history: %+v", last)
	}
	if st := d.svcs[svcS.service()]; st.StateType != domain.StateHard || st.Attempt != 1 {
		t.Errorf("the service stays in a SOFT state: %+v", st)
	}
}
