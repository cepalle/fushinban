// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestAdvanceDowntimes(t *testing.T) {
	at := func(m int) time.Time { return testNow.Add(time.Duration(m) * time.Minute) }
	started := func(m int) *time.Time { v := at(m); return &v }
	window := func(id string, from, to int, edit func(*domain.Downtime)) domain.Downtime {
		dt := domain.Downtime{ID: id, ObjectType: domain.ObjectHost, HostName: id, StartTime: at(from), EndTime: at(to), Fixed: true}
		if edit != nil {
			edit(&dt)
		}
		return dt
	}
	flexible := func(d time.Duration) func(*domain.Downtime) {
		return func(dt *domain.Downtime) { dt.Fixed, dt.Duration = false, d }
	}
	for _, tc := range []struct {
		name     string
		in       []domain.Downtime
		problems []string
		want     map[string]bool // the downtimes that change, and whether they are active then
	}{
		{"fixed, before its window", []domain.Downtime{window("a", 1, 10, nil)}, nil, map[string]bool{}},
		{"fixed, in its window", []domain.Downtime{window("a", 0, 10, nil)}, nil, map[string]bool{"a": true}},
		{"fixed, over", []domain.Downtime{window("a", -10, 0, func(dt *domain.Downtime) { dt.Active, dt.StartedAt = true, started(-10) })}, nil, map[string]bool{"a": false}},
		{"already started", []domain.Downtime{window("a", -10, 10, func(dt *domain.Downtime) { dt.Active, dt.StartedAt = true, started(-10) })}, nil, map[string]bool{}},
		{"flexible, all is well", []domain.Downtime{window("a", -10, 10, flexible(time.Hour))}, nil, map[string]bool{}},
		{"flexible, with a problem", []domain.Downtime{window("a", -10, 10, flexible(time.Hour))}, []string{"a"}, map[string]bool{"a": true}},
		{"flexible, problem too late", []domain.Downtime{window("a", -10, 0, flexible(time.Hour))}, []string{"a"}, map[string]bool{}},
		{"flexible, outlives its window", []domain.Downtime{window("a", -10, -1, func(dt *domain.Downtime) {
			flexible(time.Hour)(dt)
			dt.Active, dt.StartedAt = true, started(-5)
		})}, nil, map[string]bool{}},
		{"flexible, its duration is over", []domain.Downtime{window("a", -90, 10, func(dt *domain.Downtime) {
			flexible(time.Hour)(dt)
			dt.Active, dt.StartedAt = true, started(-60)
		})}, []string{"a"}, map[string]bool{"a": false}},
		{"flexible, does not start twice", []domain.Downtime{window("a", -90, 10, func(dt *domain.Downtime) {
			flexible(time.Minute)(dt)
			dt.StartedAt = started(-60)
		})}, []string{"a"}, map[string]bool{}},
		{"cancelled", []domain.Downtime{window("a", -10, 10, func(dt *domain.Downtime) { dt.Cancelled = true })}, nil, map[string]bool{}},
		{"triggered in a chain", []domain.Downtime{
			window("a", -10, 10, flexible(time.Hour)),
			window("b", -10, 10, func(dt *domain.Downtime) { dt.TriggeredBy = "a" }),
			window("c", -10, 10, func(dt *domain.Downtime) { dt.TriggeredBy = "b" }),
			window("d", -10, 10, func(dt *domain.Downtime) { dt.TriggeredBy = "gone" }),
		}, []string{"a"}, map[string]bool{"a": true, "b": true, "c": true}},
	} {
		downtimes := make(map[string]domain.Downtime)
		for _, dt := range tc.in {
			downtimes[dt.ID] = dt
		}
		got := advanceDowntimes(downtimes, testNow, func(key checkKey) bool { return slices.Contains(tc.problems, key.hostName) })
		for _, dt := range got {
			if active, ok := tc.want[dt.ID]; !ok || active != dt.Active {
				t.Errorf("%s: unexpected change of %s (active=%v)", tc.name, dt.ID, dt.Active)
			}
			if dt.Active && (dt.StartedAt == nil || !dt.StartedAt.Equal(testNow)) {
				t.Errorf("%s: %s started without saying when: %v", tc.name, dt.ID, dt.StartedAt)
			}
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s: %d changes, want %d", tc.name, len(got), len(tc.want))
		}
	}
}

func downtime(id string, edit func(*domain.ExternalCommand)) domain.ExternalCommand {
	start, end := testNow, testNow.Add(8*time.Hour)
	cmd := domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "h", TargetID: id,
		StartTime: &start, EndTime: &end, Author: "ops", Comment: "works",
	}
	if edit != nil {
		edit(&cmd)
	}
	return cmd
}

// A flexible downtime stays flexible for whoever reads it back, and starts with the check result
// that reports the problem, before anybody is told about it.
func TestFlexibleDowntime(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	cursor := d.LastBrokSeq()
	mustExecute(t, d, result(hostH, 0, "UP"), downtime("flex", func(c *domain.ExternalCommand) {
		c.Fixed, c.Duration = boolPtr(false), 30*time.Minute
	}))
	var published *domain.Downtime
	for _, b := range d.FetchBroks(cursor, 50).Broks {
		if b.Type == domain.BrokDowntime {
			published = decodePayload[domain.Downtime](t, b)
		}
	}
	if published == nil || published.Fixed || published.Duration != 30*time.Minute || published.Active {
		t.Fatalf("the Brokers must save it as flexible and not started, got %+v", published)
	}

	fc.Advance(time.Hour)
	d.touchArbiterContact()
	d.tick()
	if d.hosts["h"].InDowntime {
		t.Fatal("started without any problem")
	}
	mustExecute(t, d, result(hostH, 1, "DOWN"))
	if !d.hosts["h"].InDowntime {
		t.Fatal("not started with the problem")
	}
	if got := alertTypes(leaseAlerts(d)); !slices.Equal(got, []domain.NotificationType{domain.NotificationDowntimeStart}) {
		t.Fatalf("contacts hear about the downtime, not about the problem, got %v", got)
	}
	fc.Advance(31 * time.Minute)
	d.tick()
	if d.hosts["h"].InDowntime {
		t.Fatal("still going on after its duration")
	}
}

func TestOverlappingDowntimesAreOnePeriod(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	mustExecute(t, d, downtime("one", nil), downtime("two", nil), downtime("two", nil))
	if got := d.hosts["h"].DowntimeDepth; got != 2 {
		t.Fatalf("depth %d, want 2: a command sent again adds nothing", got)
	}
	if got := alertTypes(leaseAlerts(d)); !slices.Equal(got, []domain.NotificationType{domain.NotificationDowntimeStart}) {
		t.Fatalf("expected a single DOWNTIME_START, got %v", got)
	}
	cancel := func(id string) domain.ExternalCommand {
		return domain.ExternalCommand{Kind: domain.CmdCancelDowntime, TargetID: id}
	}
	mustExecute(t, d, cancel("one"))
	if got := leaseAlerts(d); len(got) != 0 || !d.hosts["h"].InDowntime {
		t.Fatalf("still in downtime, nothing to say: %+v", got)
	}
	// By number, as Nagios clients do.
	mustExecute(t, d, cancel(strconv.FormatInt(d.downtimes["two"].TriggerID, 10)))
	if got := alertTypes(leaseAlerts(d)); !slices.Equal(got, []domain.NotificationType{domain.NotificationDowntimeCancelled}) {
		t.Fatalf("expected DOWNTIME_CANCELLED, got %v", got)
	}
}

func TestDowntimeOfAHostTree(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	for _, link := range [][2]string{{"child", "h"}, {"grandchild", "child"}, {"other", ""}} {
		host := slice.Hosts[0]
		host.Name, host.Parents = link[0], []string{link[1]}
		slice.Hosts = append(slice.Hosts, host)
	}
	d, _ := newLoadedScheduler(t, testNow, slice, nil)
	flexible := func(c *domain.ExternalCommand) {
		c.Scope, c.Triggered, c.Fixed, c.Duration = domain.ScopeHostTree, true, boolPtr(false), time.Hour
	}
	mustExecute(t, d, downtime("tree", flexible))
	if len(d.downtimes) != 3 {
		t.Fatalf("expected the host and the two behind it, got %+v", d.downtimes)
	}
	inDowntime := func() []string {
		var names []string
		for name, h := range d.hosts {
			if h.InDowntime {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	mustExecute(t, d, result(hostCheckKey("child"), 1, "DOWN"))
	if got := inDowntime(); len(got) != 0 {
		t.Fatalf("only a problem of h starts them, got %v", got)
	}
	mustExecute(t, d, result(hostH, 1, "DOWN"))
	if got := inDowntime(); !slices.Equal(got, []string{"child", "grandchild", "h"}) {
		t.Fatalf("in downtime: %v", got)
	}
	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdCancelDowntime, TargetID: "tree"})
	if got := inDowntime(); len(got) != 0 || len(d.downtimes) != 0 {
		t.Fatalf("cancelling the first one cancels all, got %v, %+v", got, d.downtimes)
	}

	if err := d.ExecuteCommand(downtime("x", func(c *domain.ExternalCommand) { c.TriggerID = "4242" })); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown trigger: %v", err)
	}
}
