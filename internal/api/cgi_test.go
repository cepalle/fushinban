// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

type cgiAnswer struct {
	FormatVersion int `json:"format_version"`
	Result        struct {
		Query        string `json:"query"`
		User         string `json:"user"`
		ProgramStart int64  `json:"program_start"`
		TypeCode     int    `json:"type_code"`
		TypeText     string `json:"type_text"`
		Message      string `json:"message"`
	} `json:"result"`
	Data map[string]any `json:"data"`
}

func askCGI(t *testing.T, srv *Server, token, request string) (int, cgiAnswer) {
	t.Helper()
	rec := doAuthedJSON(t, srv, http.MethodGet, "/nagios/cgi-bin/"+request, token, nil)
	var a cgiAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("%s: %v: %s", request, err, rec.Body)
	}
	return rec.Code, a
}

// at follows a path of keys and indexes in a JSON value.
func at(t *testing.T, v any, path ...any) any {
	t.Helper()
	for _, step := range path {
		switch step := step.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("%v: no key %q in %v", path, step, v)
			}
			v = m[step]
		case int:
			l, ok := v.([]any)
			if !ok || step >= len(l) {
				t.Fatalf("%v: no index %d in %v", path, step, v)
			}
			v = l[step]
		}
	}
	return v
}

func expect(t *testing.T, v any, want string, path ...any) {
	t.Helper()
	if got := fmt.Sprint(at(t, v, path...)); got != want {
		t.Errorf("%v = %s, want %s", path, got, want)
	}
}

func cgiServer(t *testing.T) (*Server, map[string]string) {
	t.Helper()
	return cgiServerAt(t, time.Time{})
}

func cgiServerAt(t *testing.T, now time.Time) (*Server, map[string]string) {
	t.Helper()
	srv, st, br, tokens := setupContactScopeTestServer(t)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	srv.nowFunc = func() time.Time { return now }
	ctx := context.Background()
	checked := now.Add(-2 * time.Minute)
	started := now.Add(-3 * time.Hour).Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.UpsertDaemon(ctx, domain.DaemonInfo{Name: "arbiter-1", Role: domain.RoleArbiter, Version: "9.9", StartedAt: started, LastHeartbeat: now}))
	must(st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-a", Description: "HTTP", State: domain.ServiceCritical, LastHardState: domain.ServiceCritical, StateType: domain.StateHard,
		Attempt: 3, MaxAttempts: 3, Output: "crit-a", PerfdataRaw: "time=2s", LatencyMs: 250, ExecutionTimeMs: 1500,
		LastCheck: &checked, Acknowledged: true, ActiveChecksEnabled: true, NotificationsEnabled: true, Realm: "All", UpdatedAt: now,
	}))
	must(st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-a", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "alice", Comment: "maint-a", Fixed: true,
		StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now,
	}))
	must(st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-old", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "alice", Comment: "over", Fixed: true,
		StartTime: now.Add(-5 * time.Hour), EndTime: now.Add(-4 * time.Hour), CreatedAt: now,
	}))
	must(st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "bob", Comment: "maint-b", Fixed: true,
		StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now,
	}))
	must(st.UpsertComment(ctx, domain.Comment{ID: "c-a", ObjectType: domain.ObjectService, HostName: "host-a", ServiceDesc: "HTTP", Author: "alice", Content: "note-a", CreatedAt: now}))
	must(st.UpsertComment(ctx, domain.Comment{ID: "c-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "bob", Content: "note-b", CreatedAt: now}))
	for i, state := range []string{"CRITICAL", "OK", "CRITICAL"} {
		must(st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "host-a", ServiceDesc: "HTTP", State: state, StateType: domain.StateHard,
			Output: state, OccurredAt: now.Add(time.Duration(i-3) * 10 * time.Minute),
		}))
	}
	must(st.AppendNotification(ctx, store.NotificationLogEntry{
		ObjectType: domain.ObjectService, HostName: "host-a", ServiceDesc: "HTTP", NotificationType: domain.NotificationProblem,
		State: "CRITICAL", ContactName: "alice", CommandName: "notify-by-email", Output: "sent", Success: true, OccurredAt: now.Add(-time.Minute),
	}))
	notify := false
	br.objs["settings"] = domain.GlobalSettings{EnableNotifications: &notify}
	br.objs["interval_length"] = 60
	br.objs["host_groups"] = []domain.HostGroup{{Name: "web", Alias: "Web Tier", Members: []string{"host-a", "host-b"}}}
	br.objs["commands"] = []domain.Command{{Name: "check_dummy", CommandLine: "/usr/lib/check --password=hunter2"}}
	br.objs["service_dependencies"] = []domain.ServiceDependency{{
		HostName: "host-a", ServiceDescription: "HTTP", DependentHostName: "host-a", DependentServiceDescription: "HTTP",
		ExecutionFailureCriteria: []string{"u", "c"}, NotificationFailureCriteria: []string{"w"},
	}}
	br.objs["hosts"] = []domain.Host{
		{Name: "host-a", Contacts: []string{"alice"}, CheckInterval: 5 * time.Minute, NotificationOptions: []string{"d", "u"}, HostGroups: []string{"web"}},
		{Name: "host-a-grp", ContactGroups: []string{"team-a"}, Parents: []string{"host-a"}},
		{Name: "host-b", Contacts: []string{"bob"}, HostGroups: []string{"web"}},
	}
	return srv, tokens
}

func TestStatusJSON(t *testing.T) {
	srv, tokens := cgiServer(t)
	alice := tokens["alice_viewer"]

	_, a := askCGI(t, srv, alice, "statusjson.cgi?query=hostlist")
	if a.Result.TypeCode != 0 || a.Result.TypeText != "Success" || a.Result.User != "alice_viewer" {
		t.Fatalf("result = %+v", a.Result)
	}
	if started := time.UnixMilli(a.Result.ProgramStart); time.Since(started) < 2*time.Hour {
		t.Errorf("program_start = %s, want when the first daemon started", started)
	}
	expect(t, a.Data, "map[host-a:4 host-a-grp:2]", "hostlist")

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=servicelist&formatoptions=enumerate")
	expect(t, a.Data, "map[host-a:map[HTTP:critical] host-a-grp:map[PING:ok] host-b:map[SHARED:warning]]", "servicelist")

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=servicelist&servicestatus=ok+warning&start=1&count=1")
	expect(t, a.Data, "map[host-b:map[SHARED:4]]", "servicelist")
	expect(t, a.Data, "6", "selectors", "service_status")

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=servicecount")
	expect(t, a.Data, "map[critical:1 ok:1 pending:0 unknown:0 warning:1]", "count")

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=service&hostname=host-a&servicedescription=HTTP")
	for key, want := range map[string]string{
		"host_name": "host-a", "description": "HTTP", "status": "16", "last_hard_state": "2", "state_type": "1",
		"current_attempt": "3", "plugin_output": "crit-a", "perf_data": "time=2s", "latency": "0.25", "execution_time": "1.5",
		"has_been_checked": "true", "problem_has_been_acknowledged": "true", "acknowledgement_type": "1", "next_check": "0",
	} {
		expect(t, a.Data, want, "service", key)
	}

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=downtimelist&details=true")
	list, ok := a.Data["downtimelist"].(map[string]any)
	if !ok || len(list) != 1 {
		t.Fatalf("downtimes = %v, want the one in force that alice may see", a.Data["downtimelist"])
	}
	for id, downtime := range list {
		expect(t, downtime, "maint-a", "comment")
		expect(t, downtime, "2", "type")
		_, a = askCGI(t, srv, alice, "statusjson.cgi?query=downtime&downtimeid="+id)
		expect(t, a.Data, "7200", "downtime", "duration")
	}

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=commentlist&details=true&formatoptions=enumerate")
	comments, ok := a.Data["commentlist"].(map[string]any)
	if !ok || len(comments) != 1 {
		t.Fatalf("comments = %v, want only the one alice may see", a.Data["commentlist"])
	}
	for _, comment := range comments {
		expect(t, comment, "service", "comment_type")
		expect(t, comment, "HTTP", "service_description")
		expect(t, comment, "note-a", "comment_data")
	}

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=programstatus")
	expect(t, a.Data, "false", "programstatus", "enable_notifications")
	expect(t, a.Data, "true", "programstatus", "execute_host_checks")
	expect(t, a.Data, "fushinban-9.9", "programstatus", "version")

	_, a = askCGI(t, srv, alice, "statusjson.cgi?query=performancedata")
	expect(t, a.Data, "map[15min:1 1hour:1 1min:0 5min:1 start:1]", "performancedata", "service_checks", "active", "checks")
	expect(t, a.Data, "1.5", "performancedata", "service_checks", "active", "metrics", "check_execution_time", "max")
}

func TestObjectJSON(t *testing.T) {
	srv, tokens := cgiServer(t)
	alice := tokens["alice_viewer"]

	_, a := askCGI(t, srv, alice, "objectjson.cgi?query=hostlist")
	expect(t, a.Data, "[host-a host-a-grp]", "hostlist")
	_, a = askCGI(t, srv, tokens["admin"], "objectjson.cgi?query=hostcount&hostgroup=web")
	expect(t, a.Data, "2", "count")

	_, a = askCGI(t, srv, alice, "objectjson.cgi?query=host&hostname=host-a&formatoptions=bitmask+enumerate")
	expect(t, a.Data, "5", "host", "check_interval")
	expect(t, a.Data, "up", "host", "initial_state")
	expect(t, a.Data, "[host-a-grp]", "host", "child_hosts")
	expect(t, a.Data, "[HTTP]", "host", "services")
	// As in Nagios, "d" and "u" of a host share their bits with "w" and "c" of a service.
	expect(t, a.Data, "[down unreachable warning critical]", "host", "notifications_options")
	_, a = askCGI(t, srv, alice, "objectjson.cgi?query=host&hostname=host-a")
	expect(t, a.Data, "6", "host", "notifications_options")

	_, a = askCGI(t, srv, alice, "objectjson.cgi?query=servicelist&hostname=host-b")
	expect(t, a.Data, "map[host-b:[SHARED]]", "servicelist")
	_, a = askCGI(t, srv, alice, "objectjson.cgi?query=hostgrouplist&details=true")
	expect(t, a.Data, "[host-a]", "hostgrouplist", "web", "members")
	_, a = askCGI(t, srv, alice, "objectjson.cgi?query=contactlist")
	expect(t, a.Data, "[alice]", "contactlist")
	_, a = askCGI(t, srv, alice, "objectjson.cgi?query=servicedependencylist")
	expect(t, a.Data, "1", "servicedependencylist", 0, "dependency_type")
	expect(t, a.Data, "2", "servicedependencylist", 0, "failure_options")
	expect(t, a.Data, "2", "servicedependencylist", 1, "dependency_type")
	expect(t, a.Data, "12", "servicedependencylist", 1, "failure_options")

	rec := doAuthedJSON(t, srv, http.MethodGet, "/cgi-bin/objectjson.cgi?query=command&command=check_dummy", tokens["alice_op"], nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "hunter2") {
		t.Errorf("the command shows its secret: %d %s", rec.Code, rec.Body)
	}
	if code, _ := askCGI(t, srv, alice, "objectjson.cgi?query=host&hostname=host-b"); code != http.StatusNotFound {
		t.Errorf("a host out of reach answers %d", code)
	}
}

func TestArchiveJSON(t *testing.T) {
	srv, tokens := cgiServer(t)
	alice := tokens["alice_viewer"]

	_, a := askCGI(t, srv, alice, "archivejson.cgi?query=alertlist&starttime=-7200&objecttypes=service")
	expect(t, a.Data, "32", "alertlist", 0, "state")
	expect(t, a.Data, "8", "alertlist", 1, "state") // a recovery is an alert too
	expect(t, a.Data, "HTTP", "alertlist", 2, "description")
	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=alertcount&servicestates=critical&objecttypes=service")
	expect(t, a.Data, "2", "count")
	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=alertlist&objecttypes=service&start=1&count=1&formatoptions=enumerate")
	expect(t, a.Data, "ok", "alertlist", 0, "state")
	if list, ok := a.Data["alertlist"].([]any); !ok || len(list) != 1 {
		t.Errorf("a page of one alert holds %v", a.Data["alertlist"])
	}

	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=notificationlist&hostname=host-a&servicedescription=HTTP&formatoptions=enumerate")
	expect(t, a.Data, "critical", "notificationlist", 0, "notification_type")
	expect(t, a.Data, "notify-by-email", "notificationlist", 0, "method")
	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=notificationcount")
	expect(t, a.Data, "2", "count") // not the one of host-b

	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=statechangelist&hostname=host-a&servicedescription=HTTP&starttime=-1500&formatoptions=enumerate")
	list, ok := a.Data["statechangelist"].([]any)
	if !ok || len(list) != 4 {
		t.Fatalf("state changes = %v, want two between those that open and close the period", a.Data["statechangelist"])
	}
	for i, want := range []string{"critical", "ok", "critical", "critical"} {
		expect(t, list, want, i, "state")
	}

	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=availability&availabilityobjecttype=services&hostname=host-a&servicedescription=HTTP&starttime=-1500")
	within := func(key string, want float64) {
		t.Helper()
		if got, ok := at(t, a.Data, "service", key).(float64); !ok || got < want-2 || got > want+2 {
			t.Errorf("%s = %v seconds, want about %v", key, got, want)
		}
	}
	within("time_ok", 600)
	within("time_critical", 900)
	within("time_indeterminate_nodata", 0)
	_, a = askCGI(t, srv, alice, "archivejson.cgi?query=availability&availabilityobjecttype=hosts")
	if hosts, ok := a.Data["hosts"].([]any); !ok || len(hosts) != 2 {
		t.Errorf("availability of %v, want the two hosts alice may see", a.Data["hosts"])
	}
}

func TestCGIRefusals(t *testing.T) {
	srv, tokens := cgiServer(t)
	for _, c := range []struct {
		request string
		status  int
		code    int
	}{
		{"statusjson.cgi", 400, 4},
		{"statusjson.cgi?query=nonsense", 400, 6},
		{"statusjson.cgi?query=hostlist&formatoptions=pretty", 400, 6},
		{"statusjson.cgi?query=hostlist&details=maybe", 400, 6},
		{"statusjson.cgi?query=hostlist&count=-1", 400, 6},
		{"statusjson.cgi?query=hostlist&hoststatus=ok", 400, 6},
		{"statusjson.cgi?query=hostlist&servicestatus=ok", 400, 3}, // not to be ignored silently
		{"statusjson.cgi?query=hostlist&starttime=-60", 400, 4},    // of what?
		{"statusjson.cgi?query=hostlist&hosttimefield=never", 400, 6},
		{"statusjson.cgi?query=downtimelist&triggeredby=404", 404, 6},
		{"statusjson.cgi?query=host", 400, 4},
		{"statusjson.cgi?query=host&hostname=host-b", 403, 6},
		{"statusjson.cgi?query=service&hostname=host-b&servicedescription=DB", 403, 6},
		{"statusjson.cgi?query=service&hostname=host-a&servicedescription=gone", 404, 6},
		{"statusjson.cgi?query=downtime&downtimeid=dt-b", 404, 6},
		{"objectjson.cgi?query=contact&contactname=bob", 404, 6},
		{"objectjson.cgi?query=service&hostname=host-a", 400, 4},
		{"archivejson.cgi?query=alertlist&starttime=yesterday", 400, 6},
		{"archivejson.cgi?query=alertlist&starttime=200&endtime=100", 400, 6},
		{"archivejson.cgi?query=statechangelist&hostname=host-b", 403, 6},
		{"archivejson.cgi?query=availability&hostname=host-b", 403, 6},
	} {
		status, a := askCGI(t, srv, tokens["alice_viewer"], c.request)
		if status != c.status || a.Result.TypeCode != c.code || a.Result.Message == "" {
			t.Errorf("%s: %d %+v, want %d with code %d", c.request, status, a.Result, c.status, c.code)
		}
	}
	for _, cgi := range []*nagiosCGI{statusJSON, objectJSON, archiveJSON} {
		_, a := askCGI(t, srv, tokens["alice_viewer"], cgi.name+"?query=help")
		queries, ok := at(t, a.Data, "options", "query", "valid_values").(map[string]any)
		if !ok || len(queries) != len(cgi.queries)+1 {
			t.Errorf("the help of %s lists %v", cgi.name, queries)
		}
		for name, query := range cgi.queries {
			if query.about == "" {
				t.Errorf("%s: the query %s is not described", cgi.name, name)
			}
			for _, option := range append(query.needs, query.takes...) {
				if o := cgiOptions[option]; o.label == "" || o.about == "" || o.kind == "" {
					t.Errorf("%s: the option %s is not described", cgi.name, option)
				}
			}
		}
	}
}
