// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestMatchesTag(t *testing.T) {
	for _, tc := range []struct {
		item   string
		worker []string
		want   bool
	}{
		{"", nil, true},
		{"None", nil, true},
		{"dmz", nil, false},
		{"any", nil, true},
		{"", []string{"dmz"}, false},
		{"", []string{"dmz", "None"}, true},
		{"dmz", []string{"DMZ"}, true},
		{"dmz", []string{"lan"}, false},
		{"dmz", []string{"any"}, true},
	} {
		if got := matchesTag(tc.item, tc.worker); got != tc.want {
			t.Errorf("matchesTag(%q, %v) = %v, want %v", tc.item, tc.worker, got, tc.want)
		}
	}
}

func taggedSlice() *domain.RealmConfigSlice {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Hosts[0].PollerTag, slice.Hosts[0].ReactionnerTag = "dmz", "sms"
	return slice
}

func TestTaggedWorkIsLeftToTaggedWorkers(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, taggedSlice(), nil)
	fc.Advance(10 * time.Second)

	if got := d.LeaseChecksForRealmAndTags("plain", "All", nil, 10); len(got) != 1 || got[0].ServiceDesc != "s" {
		t.Fatalf("a poller without tag gets the untagged service only, got %+v", got)
	}
	if got := d.LeaseChecksForRealmAndTags("lan", "All", []string{"lan"}, 10); len(got) != 0 {
		t.Fatalf("a poller with another tag gets nothing, got %+v", got)
	}
	if got := d.LeaseChecksForRealmAndTags("dmz", "All", []string{"dmz"}, 10); len(got) != 1 || got[0].ServiceDesc != "" {
		t.Fatalf("the dmz poller gets the host, got %+v", got)
	}

	mustExecute(t, d, result(hostH, 1, "DOWN"), result(svcS, 2, "CRIT"))
	for _, a := range leaseAlerts(d) {
		if a.ServiceDesc == "" {
			t.Fatalf("a reactionner without tag got the alert of a host tagged sms: %+v", a)
		}
	}
	if got := leaseAlerts(d, "sms"); len(got) != 1 || got[0].ServiceDesc != "" {
		t.Fatalf("the sms reactionner gets the alert of the host, got %+v", got)
	}
}

func TestReloadMovesWaitingWorkToTheNewTag(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, taggedSlice(), nil)
	mustExecute(t, d, result(hostH, 1, "DOWN"))

	slice := taggedSlice()
	slice.Hosts[0].PollerTag, slice.Hosts[0].ReactionnerTag = "", ""
	mustReload(t, d, "v2", slice)
	fc.Advance(10 * time.Second)
	if got := d.LeaseChecksForRealmAndTags("plain", "All", nil, 10); len(got) != 2 {
		t.Fatalf("expected both checks for the poller without tag, got %+v", got)
	}
	if got := leaseAlerts(d); len(got) != 1 {
		t.Fatalf("expected the waiting alert for the reactionner without tag, got %+v", got)
	}
}

// Checks nobody asks for must not make the long polls of others return at once, over and over.
func TestLongPollWaitsDespiteWorkOfOtherTags(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, taggedSlice(), func(o *Options) { o.Token = "tok" })
	fc.Advance(10 * time.Second)
	d.LeaseChecksForRealmAndTags("plain", "All", nil, 10)
	mustExecute(t, d, result(hostH, 1, "DOWN"))
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	post := func(path string, role domain.DaemonRole, body any) time.Duration {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(rpc.TokenHeader, "tok")
		req.Header.Set(rpc.RoleHeader, string(role))
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		return time.Since(start)
	}
	const wait = 300
	checks := post("/rpc/checks/lease", domain.RolePoller,
		rpc.LeaseChecksRequest{PollerName: "p", Realm: "All", Tags: []string{"other"}, Max: 10, WaitMs: wait, LeaderEpoch: 1, SchedulerEpoch: 1})
	actions := post("/rpc/actions/lease", domain.RoleReactionner,
		rpc.LeaseActionsRequest{ReactionnerName: "r", Realm: "All", Tags: []string{"other"}, Max: 10, WaitMs: wait, LeaderEpoch: 1, SchedulerEpoch: 1})
	if checks < wait*time.Millisecond/2 || actions < wait*time.Millisecond/2 {
		t.Fatalf("asked to wait %d ms, got an empty answer after %v (checks) and %v (actions)", wait, checks, actions)
	}
}

func TestUnservedTagsAreReportedOncePerHour(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, taggedSlice(), nil)
	find := func(after time.Duration) []unservedTag {
		fc.Advance(after)
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.findUnservedTagsLocked(fc.Now())
	}
	if got := find(time.Minute); len(got) != 0 {
		t.Fatalf("too early to complain, got %+v", got)
	}
	if got := find(5 * time.Minute); len(got) != 1 || got[0].route.tag != "dmz" || got[0].checks != 1 {
		t.Fatalf("expected the dmz tag, got %+v", got)
	}
	if got := find(time.Minute); len(got) != 0 {
		t.Fatalf("already reported, got %+v", got)
	}
	if got := find(time.Hour); len(got) != 1 {
		t.Fatalf("expected a reminder, got %+v", got)
	}
}
