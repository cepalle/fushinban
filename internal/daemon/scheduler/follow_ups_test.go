// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// leaseFollowUps takes everything there is to run: each batch has one command an object.
func leaseFollowUps(d *Daemon) []domain.NotificationRequest {
	var all []domain.NotificationRequest
	for {
		batch := d.LeaseActionsForRealmAndTags("rx", "All", nil, 50)
		if len(batch) == 0 {
			return all
		}
		all = append(all, batch...)
	}
}

func resultWithPerfdata(key checkKey, code int, output, perfdata string) domain.ExternalCommand {
	cmd := result(key, code, output)
	cmd.PerfdataRaw = perfdata
	return cmd
}

func commandLines(reqs []domain.NotificationRequest) []string {
	var out []string
	for i := range reqs {
		if reqs[i].Kind == domain.NotificationKindFollowUp {
			out = append(out, fmt.Sprintf("%s %s", reqs[i].Timeout, reqs[i].CommandLine))
		}
	}
	return out
}

func followUpSlice(gs domain.GlobalSettings) *domain.RealmConfigSlice {
	slice := oneOfEach(gs)
	slice.Hosts[0].ObsessOver, slice.Services[0].ObsessOver = true, true
	slice.Commands = append(slice.Commands,
		domain.Command{Name: "ocsp", CommandLine: "/bin/send $HOSTNAME$ $SERVICEDESC$ $SERVICESTATEID$ $SERVICEOUTPUT$"},
		domain.Command{Name: "ochp", CommandLine: "/bin/send $HOSTNAME$ $HOSTSTATEID$"},
		domain.Command{Name: "perf", CommandLine: "/bin/perf $HOSTNAME$ $SERVICEPERFDATA$ $ARG1$"},
	)
	return slice
}

func TestCommandsThatFollowChecks(t *testing.T) {
	on := true
	d, _ := newLoadedScheduler(t, testNow, followUpSlice(domain.GlobalSettings{
		ObsessOverServices: &on, ObsessOverHosts: &on, OCSPCommand: "ocsp", OCHPCommand: "ochp", OCHPTimeout: 3 * time.Second,
		ServicePerfdata: domain.PerfdataExport{Command: "perf!x y", SkipEmpty: true},
	}), nil)
	cursor := d.FetchBroks(0, 100).LastSeq
	mustExecute(t, d, result(hostH, 0, "UP"), resultWithPerfdata(svcS, 0, "fine", "a=1"))
	got := commandLines(leaseFollowUps(d))
	want := []string{"3s /bin/send h 0", "15s /bin/send h s 0 fine", "5s /bin/perf h a=1 x y"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	// Handed over once: nobody waits for their result.
	if again := leaseFollowUps(d); len(again) != 0 {
		t.Fatalf("handed over twice: %+v", again)
	}
	for _, b := range d.FetchBroks(cursor, 100).Broks {
		if b.Type == domain.BrokNotification {
			t.Fatalf("recorded as an alert: %s", b.Payload)
		}
	}

	mustExecute(t, d, result(svcS, 0, "no data"))
	if got, want := commandLines(leaseFollowUps(d)), []string{"15s /bin/send h s 0 no data"}; !slices.Equal(got, want) {
		t.Fatalf("without performance data: got %q, want %q", got, want)
	}
}

func TestCommandsThatFollowChecksAreDroppedWhenNobodyRunsThem(t *testing.T) {
	on := true
	d, _ := newLoadedScheduler(t, testNow, followUpSlice(domain.GlobalSettings{ObsessOverServices: &on, OCSPCommand: "ocsp"}), nil)
	d.follow.queue.capacity = 3
	for range 10 {
		mustExecute(t, d, result(svcS, 0, "fine"))
	}
	mustExecute(t, d, result(svcS, 2, "refused"))
	var alerts int
	reqs := leaseFollowUps(d)
	for i := range reqs {
		if reqs[i].Kind == domain.NotificationKindNotification {
			alerts++
		}
	}
	if got := len(commandLines(reqs)); got != 3 || alerts != 1 {
		t.Fatalf("got %d commands and %d alerts, want 3 and 1", got, alerts)
	}
}

func TestPerfdataLinesAreOnlyMadeWhenTheFilesAreInUse(t *testing.T) {
	for _, inUse := range []bool{false, true} {
		gs := domain.GlobalSettings{
			Files:           domain.MainFiles{InUse: inUse},
			ServicePerfdata: domain.PerfdataExport{File: "/x", Mode: "a", Template: "$HOSTNAME$\t$SERVICEDESC$\t$SERVICEOUTPUT$\t$SERVICEPERFDATA$"},
		}
		d, _ := newLoadedScheduler(t, testNow, followUpSlice(gs), nil)
		cursor := d.FetchBroks(0, 100).LastSeq
		mustExecute(t, d, resultWithPerfdata(svcS, 1, "slow", "a=1;2"))
		var got []string
		for _, b := range d.FetchBroks(cursor, 100).Broks {
			if b.Type == domain.BrokPerfdataLine {
				var p domain.PerfdataLine
				if err := json.Unmarshal(b.Payload, &p); err != nil {
					t.Fatal(err)
				}
				got = append(got, p.Line)
			}
		}
		var want []string
		if inUse {
			want = []string{"h\ts\tslow\ta=1;2"}
		}
		if !slices.Equal(got, want) {
			t.Errorf("in use %v: got %q, want %q", inUse, got, want)
		}
	}
}
