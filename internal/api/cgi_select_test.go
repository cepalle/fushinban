// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

// selectionServer monitors a router, a web server behind it with two services, and a database.
func selectionServer(t *testing.T) (*Server, string) {
	t.Helper()
	srv, st, br, tokens := setupContactScopeTestServer(t)
	web := domain.ServiceKey{HostName: "host-b", Description: "SHARED"}
	br.objs["interval_length"] = 60
	br.objs["time_periods"] = []domain.TimePeriod{{Name: "24x7"}, {Name: "work"}, {Name: "never"}}
	br.objs["commands"] = []domain.Command{{Name: "ping"}, {Name: "http"}, {Name: "restart"}, {Name: "sms"}}
	br.objs["host_groups"] = []domain.HostGroup{{Name: "servers", Members: []string{"host-b", "host-a-grp"}}, {Name: "network", Members: []string{"host-a"}}}
	br.objs["service_groups"] = []domain.ServiceGroup{{Name: "sites", Members: []domain.ServiceKey{web}}}
	br.objs["contacts"] = []domain.Contact{
		{Name: "alice", ContactGroups: []string{"team-a"}, HostNotificationPeriod: "24x7", ServiceNotificationPeriod: "work"},
		{Name: "bob", ContactGroups: []string{"team-b"}, HostNotificationPeriod: "work", ServiceNotificationPeriod: "work"},
	}
	br.objs["hosts"] = []domain.Host{
		{Name: "host-a", ContactGroups: []string{"team-a"}, HostGroups: []string{"network"}, CheckCommand: "ping!3", CheckPeriod: "24x7", NotificationPeriod: "24x7"},
		{
			Name: "host-b", Contacts: []string{"bob"}, HostGroups: []string{"servers"}, Parents: []string{"host-a"},
			CheckCommand: "ping", CheckPeriod: "work", NotificationPeriod: "work", EventHandler: "restart!now",
			NotificationInterval: 30 * time.Minute, FlapDetectionEnabled: true,
		},
		{Name: "host-a-grp", Contacts: []string{"alice"}, HostGroups: []string{"servers"}, CheckCommand: "http"},
	}
	br.objs["services"] = []domain.Service{
		{HostName: "host-a", Description: "HTTP", Contacts: []string{"alice"}, CheckCommand: "http!80", CheckPeriod: "24x7", NotificationPeriod: "24x7"},
		{HostName: "host-a-grp", Description: "PING", ContactGroups: []string{"team-a"}, CheckCommand: "ping"},
		{HostName: "host-b", Description: "DB", Contacts: []string{"bob"}, CheckCommand: "ping", EventHandler: "restart"},
		{
			HostName: "host-b", Description: "SHARED", Contacts: []string{"alice", "bob"}, ServiceGroups: []string{"sites"},
			CheckCommand: "http", NotificationPeriod: "work", Parents: []domain.ServiceKey{{HostName: "host-b", Description: "DB"}},
		},
	}
	br.objs["service_dependencies"] = []domain.ServiceDependency{
		{HostName: "host-b", ServiceDescription: "DB", DependentHostName: "host-b", DependentServiceDescription: "SHARED", ExecutionFailureCriteria: []string{"c"}},
		{HostName: "host-a", ServiceDescription: "HTTP", DependentHostName: "host-a-grp", DependentServiceDescription: "PING", ExecutionFailureCriteria: []string{"n"}, NotificationFailureCriteria: []string{"u"}},
	}
	br.objs["host_escalations"] = []domain.HostEscalation{{HostName: "host-b", FirstNotification: 2, ContactGroups: []string{"team-a"}}}

	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ago := func(d time.Duration) *time.Time { return new(now.Add(-d)) }
	must(st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "host-b", State: domain.HostDown, StateType: domain.StateHard, LastCheck: ago(time.Minute), LastStateChange: ago(time.Hour),
		LastNotification: ago(10 * time.Minute), NotificationNumber: 2, StateTimes: domain.StateTimes{now.Add(-time.Hour).Unix(), now.Unix()}, UpdatedAt: now,
	}))
	must(st.UpsertRuntimeOverride(ctx, domain.RuntimeOverride{HostName: "host-b", Attribute: domain.AttrFlapDetection, Value: "0", UpdatedAt: now}))
	must(st.UpsertComment(ctx, domain.Comment{ID: "c1", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "bob", Content: "note", Persistent: true, CreatedAt: now}))
	must(st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "a1", ObjectType: domain.ObjectService, HostName: "host-b", ServiceDesc: "DB", Author: "bob", Comment: "on it", Active: true,
		CreatedAt: now.Add(-time.Hour), ExpiresAt: new(now.Add(time.Hour)),
	}))
	first := domain.Downtime{
		ID: "d1", ObjectType: domain.ObjectHost, HostName: "host-a", Author: "bob", Fixed: true, Active: true,
		StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), CreatedAt: now.Add(-time.Hour),
	}
	second := domain.Downtime{
		ID: "d2", ObjectType: domain.ObjectService, HostName: "host-b", ServiceDesc: "DB", Author: "bob", Duration: time.Hour, TriggeredBy: "d1",
		StartTime: now.Add(time.Hour), EndTime: now.Add(3 * time.Hour), CreatedAt: now,
	}
	must(st.UpsertDowntime(ctx, first))
	must(st.UpsertDowntime(ctx, second))
	for _, n := range []store.NotificationLogEntry{
		{ObjectType: domain.ObjectHost, HostName: "host-b", ContactName: "bob", NotificationType: domain.NotificationProblem, State: "DOWN", CommandName: "mail", Output: "sent"},
		{ObjectType: domain.ObjectHost, HostName: "host-b", ContactName: "bob", NotificationType: domain.NotificationEventHandler, State: "DOWN", CommandName: "restart"},
		{ObjectType: domain.ObjectService, HostName: "host-b", ServiceDesc: "DB", ContactName: "bob", NotificationType: domain.NotificationCustom, State: "CRITICAL", CommandName: "sms"},
	} {
		n.OccurredAt, n.PluginOutput = now.Add(-time.Minute), "no answer"
		must(st.AppendNotification(ctx, n))
	}
	return srv, tokens["admin"]
}

func TestCGISelection(t *testing.T) {
	srv, admin := selectionServer(t)
	const hosts, services = "statusjson.cgi?query=hostlist&", "statusjson.cgi?query=servicelist&"
	for request, want := range map[string]string{
		hosts + "hostgroup=servers":                                       "host-a-grp host-b",
		hosts + "parenthost=host-a":                                       "host-b",
		hosts + "parenthost=none":                                         "host-a host-a-grp",
		hosts + "childhost=host-b":                                        "host-a",
		hosts + "childhost=none":                                          "host-a-grp host-b",
		hosts + "contactname=alice":                                       "host-a host-a-grp", // the first through her group
		hosts + "contactgroup=team-a":                                     "host-a",
		hosts + "checktimeperiod=work":                                    "host-b",
		hosts + "hostnotificationtimeperiod=work":                         "host-b",
		hosts + "checkcommand=ping":                                       "host-a host-b",
		hosts + "eventhandler=restart":                                    "host-b",
		hosts + "hoststatus=down&checkcommand=http":                       "",
		hosts + "hosttimefield=lastcheck&starttime=-120":                  "host-b",
		hosts + "hosttimefield=laststatechange&endtime=-1800&starttime=0": "host-b",
		hosts + "hosttimefield=lasttimeup&endtime=-1800":                  "host-b",
		hosts + "hosttimefield=nextnotification&endtime=%2B1500":          "host-b", // 30 minutes after the last
		hosts + "hosttimefield=nextnotification&endtime=%2B600":           "",

		services + "hostgroup=servers":                  "host-a-grp:PING host-b:DB host-b:SHARED",
		services + "parenthost=host-a":                  "host-b:DB host-b:SHARED",
		services + "childhost=host-b":                   "host-a:HTTP",
		services + "servicegroup=sites":                 "host-b:SHARED",
		services + "parentservice=DB":                   "host-b:SHARED",
		services + "childservice=SHARED":                "host-b:DB",
		services + "childservice=none":                  "host-a-grp:PING host-a:HTTP host-b:SHARED",
		services + "contactname=alice":                  "host-a-grp:PING host-a:HTTP host-b:SHARED",
		services + "contactgroup=team-a":                "host-a-grp:PING",
		services + "hoststatus=up":                      "host-a-grp:PING",
		services + "servicedescription=DB":              "host-b:DB",
		services + "eventhandler=restart":               "host-b:DB",
		services + "servicenotificationtimeperiod=work": "host-b:SHARED",

		"objectjson.cgi?query=hostlist&childhost=host-b":                       "host-a",
		"objectjson.cgi?query=servicelist&hostgroup=servers&checkcommand=http": "host-b:SHARED",
		"objectjson.cgi?query=hostgrouplist&hostgroupmember=host-a":            "network",
		"objectjson.cgi?query=servicegrouplist&servicegroupmemberservice=DB":   "",
		"objectjson.cgi?query=servicegrouplist&servicegroupmemberhost=host-b":  "sites",
		"objectjson.cgi?query=contactlist&contactgroup=team-b":                 "bob",
		"objectjson.cgi?query=contactlist&hostnotificationtimeperiod=24x7":     "alice",
		"objectjson.cgi?query=contactgrouplist&contactgroupmember=bob":         "team-b",
	} {
		status, a := askCGI(t, srv, admin, request)
		if status != 200 {
			t.Errorf("%s: %d %s", request, status, a.Result.Message)
			continue
		}
		if got := listed(a); got != want {
			t.Errorf("%s:\n got %q\nwant %q", request, got, want)
		}
	}
	for request, want := range map[string]int{
		"statusjson.cgi?query=commentcount":                                                                   2,
		"statusjson.cgi?query=commentcount&entrytypes=acknowledgement":                                        1,
		"statusjson.cgi?query=commentcount&commenttypes=host":                                                 1,
		"statusjson.cgi?query=commentcount&persistence=no":                                                    1,
		"statusjson.cgi?query=commentcount&expiring=yes&persistence=yes":                                      0,
		"statusjson.cgi?query=commentcount&commenttimefield=expiretime&starttime=0":                           1,
		"statusjson.cgi?query=commentcount&commenttimefield=entrytime&starttime=-60":                          1,
		"statusjson.cgi?query=downtimecount&downtimetypes=flexible":                                           1,
		"statusjson.cgi?query=downtimecount&downtimeobjecttypes=host":                                         1,
		"statusjson.cgi?query=downtimecount&triggered=no":                                                     1,
		"statusjson.cgi?query=downtimecount&triggeredby=d1":                                                   1,
		"statusjson.cgi?query=downtimecount&downtimetimefield=starttime&starttime=-7200&endtime=0":            0,
		"statusjson.cgi?query=downtimecount&downtimetimefield=starttime&starttime=-7200&endtime=%2B0":         1,
		"statusjson.cgi?query=downtimecount&downtimetimefield=flexdowntimestart&starttime=-7200":              0,
		"objectjson.cgi?query=servicedependencycount":                                                         2,
		"objectjson.cgi?query=servicedependencycount&masterhostname=host-a":                                   1,
		"objectjson.cgi?query=servicedependencycount&dependentservicegroupname=sites":                         1,
		"objectjson.cgi?query=servicedependencycount&masterhostgroupname=servers&masterservicedescription=DB": 1,
		"objectjson.cgi?query=hostescalationcount&contactname=alice":                                          1,
		"objectjson.cgi?query=hostescalationcount&contactname=bob":                                            0,
		"objectjson.cgi?query=hostescalationcount&hostgroup=network":                                          0,
		"archivejson.cgi?query=alertcount&parenthost=host-a":                                                  1,
		"archivejson.cgi?query=alertcount&servicegroup=sites":                                                 0,
		"archivejson.cgi?query=notificationcount&hostname=host-b":                                             3,
		"archivejson.cgi?query=notificationcount&hostname=host-b&hostnotificationtypes=down":                  2,
		"archivejson.cgi?query=notificationcount&servicenotificationtypes=custom&objecttypes=service":         1,
		"archivejson.cgi?query=notificationcount&contactgroup=team-b":                                         0,
		"archivejson.cgi?query=notificationcount&contactname=bob&notificationmethod=sms":                      1,
	} {
		status, a := askCGI(t, srv, admin, request)
		if got := fmt.Sprint(a.Data["count"]); status != 200 || got != fmt.Sprint(want) {
			t.Errorf("%s: %d %s count %s, want %d", request, status, a.Result.Message, got, want)
		}
	}
	for _, request := range []string{
		hosts + "hostgroup=gone", hosts + "contactname=gone", services + "servicegroup=gone", services + "hostname=host-a&servicedescription=DB",
		services + "checkcommand=gone", services + "checktimeperiod=gone", "archivejson.cgi?query=alertlist&contactgroup=gone",
	} {
		if status, a := askCGI(t, srv, admin, request); status != 404 || a.Result.TypeCode != 6 {
			t.Errorf("%s: %d %+v, want a name that is not found", request, status, a.Result)
		}
	}
}

// listed returns the names that a list has, those of services as host:description.
func listed(a cgiAnswer) string {
	var names []string
	for key, list := range a.Data {
		if key == "selectors" {
			continue
		}
		switch list := list.(type) {
		case []any:
			for _, name := range list {
				names = append(names, fmt.Sprint(name))
			}
		case map[string]any:
			for host, on := range list {
				switch on := on.(type) {
				case map[string]any:
					for description := range on {
						names = append(names, host+":"+description)
					}
				case []any:
					for _, description := range on {
						names = append(names, host+":"+fmt.Sprint(description))
					}
				default:
					names = append(names, host)
				}
			}
		}
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func TestCGIDetails(t *testing.T) {
	srv, admin := selectionServer(t)
	_, a := askCGI(t, srv, admin, "statusjson.cgi?query=host&hostname=host-b")
	for key, want := range map[string]string{
		"flap_detection_enabled": "false", // an operator turned it off
		"no_more_notifications":  "false", "process_performance_data": "true", "check_options": "0", "last_time_unreachable": "0",
	} {
		expect(t, a.Data, want, "host", key)
	}
	if last, next := at(t, a.Data, "host", "last_notification"), at(t, a.Data, "host", "next_notification"); fmt.Sprint(next) != fmt.Sprint(last.(float64)+30*60*1000) { //nolint:errcheck // a number
		t.Errorf("the notification after the one of %v is due at %v", last, next)
	}
	_, a = askCGI(t, srv, admin, "statusjson.cgi?query=commentlist&details=true&entrytypes=acknowledgement&formatoptions=enumerate+whitespace")
	for _, comment := range at(t, a.Data, "commentlist").(map[string]any) { //nolint:errcheck // an object
		expect(t, comment, "acknowledgement", "entry_type")
		expect(t, comment, "true", "expires")
		expect(t, comment, "on it", "comment_data")
	}
	_, a = askCGI(t, srv, admin, "archivejson.cgi?query=notificationlist&servicenotificationtypes=custom&objecttypes=service&formatoptions=enumerate")
	expect(t, a.Data, "custom", "notificationlist", 0, "notification_type")
	expect(t, a.Data, "no answer", "notificationlist", 0, "message")
	_, a = askCGI(t, srv, admin, "objectjson.cgi?query=servicedependencylist")
	expect(t, a.Data, "2", "servicedependencylist", 0, "dependency_type")
	expect(t, a.Data, "1", "servicedependencylist", 1, "dependency_type") // the checks never wait for the other
	_, a = askCGI(t, srv, admin, "objectjson.cgi?query=hostescalationlist")
	expect(t, a.Data, "-1", "hostescalationlist", 0, "escalation_options")
	expect(t, a.Data, "work", "hostescalationlist", 0, "escalation_period") // the one of the host
}

func TestCGIAvailabilityOfGroups(t *testing.T) {
	srv, admin := selectionServer(t)
	const query = "archivejson.cgi?query=availability&starttime=-3600&"
	_, a := askCGI(t, srv, admin, query+"availabilityobjecttype=hostgroups")
	expect(t, a.Data, "servers", "hostgroups", 0, "name")
	expect(t, a.Data, "host-b", "hostgroups", 0, "hosts", 0, "name")
	expect(t, a.Data, "4", "selectors", "availabilityobjecttype")
	expect(t, a.Data, "true", "selectors", "assumestateduringnagiosdowntime")
	_, a = askCGI(t, srv, admin, query+"availabilityobjecttype=hostgroups&hostgroup=network")
	expect(t, a.Data, "host-a", "hostgroup", "hosts", 0, "name")
	_, a = askCGI(t, srv, admin, query+"availabilityobjecttype=servicegroups&servicegroup=sites")
	expect(t, a.Data, "SHARED", "servicegroup", "services", 0, "description")
	_, a = askCGI(t, srv, admin, query+"availabilityobjecttype=hosts&hostgroup=network")
	expect(t, a.Data, "host-a", "hosts", 0, "name")

	_, a = askCGI(t, srv, admin, query+"availabilityobjecttype=hosts&hostname=host-a&timeperiod=never")
	expect(t, a.Data, "0", "host", "time_indeterminate_nodata")
	assumed := query + "availabilityobjecttype=hosts&hostname=host-a-grp&assumedinitialhoststate=unreachable"
	_, a = askCGI(t, srv, admin, assumed)
	expect(t, a.Data, "3600", "host", "time_unreachable")
	_, a = askCGI(t, srv, admin, assumed+"&assumeinitialstate=false")
	expect(t, a.Data, "0", "host", "time_unreachable")
}
