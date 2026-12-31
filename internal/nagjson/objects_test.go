// SPDX-License-Identifier: AGPL-3.0-or-later

package nagjson

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

func rendered(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestDateRanges(t *testing.T) {
	for directive, want := range map[string]string{
		"2026-12-25":                     `{"date":"2026-12-25","type":"DATERANGE_CALENDAR_DATE"}`,
		"2026-12-25 - 2027-01-02 / 2":    `{"enddate":"2027-01-02","skip_interval":2,"startdate":"2026-12-25","type":"DATERANGE_CALENDAR_DATE"}`,
		"december 25":                    `{"day":25,"month":"December","type":"DATERANGE_MONTH_DATE"}`,
		"july 10 - 15":                   `{"endday":15,"endmonth":"July","startday":10,"startmonth":"July","type":"DATERANGE_MONTH_DATE"}`,
		"day -1":                         `{"day":-1,"type":"DATERANGE_MONTH_DAY"}`,
		"day 1 - 15":                     `{"endday":15,"startday":1,"type":"DATERANGE_MONTH_DAY"}`,
		"monday 3":                       `{"type":"DATERANGE_WEEK_DAY","weekday":"Monday","weekdayoffset":3}`,
		"monday 1 - friday 2":            `{"endweekday":"Friday","endweekdayoffset":2,"startweekday":"Monday","startweekdayoffset":1,"type":"DATERANGE_WEEK_DAY"}`,
		"thursday -1 november":           `{"month":"November","type":"DATERANGE_MONTH_WEEK_DAY","weekday":"Thursday","weekdayoffset":-1}`,
		"tuesday 1 april - friday 2 may": `{"endmonth":"May","endweekday":"Friday","endweekdayoffset":2,"startmonth":"April","startweekday":"Tuesday","startweekdayoffset":1,"type":"DATERANGE_MONTH_WEEK_DAY"}`,
	} {
		e, err := timeperiod.ParseException(directive, "09:00-17:30")
		if err != nil {
			t.Errorf("%s: %v", directive, err)
			continue
		}
		o := dateRange(&e)
		if times := rendered(t, o["times"]); times != `[{"range_end":"17:30:00","range_start":"09:00:00"}]` {
			t.Errorf("%s: times are %s", directive, times)
		}
		delete(o, "times")
		if got := rendered(t, o); got != want {
			t.Errorf("%s:\n got %s\nwant %s", directive, got, want)
		}
	}
}

func TestEscalationsAndContacts(t *testing.T) {
	c := NewConfig(Format{Bitmask: true}, &catalog.Objects{
		IntervalLength: 60,
		ServiceEscalations: []domain.ServiceEscalation{{
			HostName: "db", ServiceDescription: "SQL", FirstNotification: 2, NotificationInterval: 90 * time.Second,
			EscalationOptions: []string{"w", "c"}, Contacts: []string{"alice"},
		}},
		Contacts: []domain.Contact{{Name: "alice", HostNotificationOptions: []string{"d", "r"}, MinimumImportance: 3}},
	})
	const escalation = `[{"contact_groups":[],"contacts":["alice"],"description":"SQL","escalation_options":["down","unreachable","warning","critical"],` +
		`"escalation_period":"","first_notification":2,"host_name":"db","last_notification":0,"notification_interval":1.5}]`
	if got := rendered(t, c.ServiceEscalations(func(*domain.ServiceEscalation) bool { return true }).List(Page{}, false)); got != escalation {
		t.Errorf("got  %s\nwant %s", got, escalation)
	}
	alice, ok := c.Contacts(func(*domain.Contact) bool { return true }).Find("", "alice")
	if !ok || alice["minimum_value"] != 3 || rendered(t, alice["host_notification_options"]) != `["up","down","ok","warning","recovery"]` {
		t.Errorf("alice: %v %v", ok, alice)
	}
	if _, ok := c.Contacts(func(*domain.Contact) bool { return true }).Find("", "bob"); ok {
		t.Error("bob was found")
	}
}
