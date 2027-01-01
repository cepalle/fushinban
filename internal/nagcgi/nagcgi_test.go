// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"encoding/xml"
	"fmt"
	"math"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
)

// testSite is a site at noon on Thursday 14 May 2026.
func testSite(t *testing.T, objects string, hosts []domain.HostStatus, services []domain.ServiceStatus) *Site {
	t.Helper()
	cat, err := catalog.Parse([]byte(objects))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.May, 14, 12, 0, 0, 0, time.UTC)
	s := &Site{
		Config: DefaultConfig(), Now: now, User: "admin", Scope: catalog.Everything(),
		Rights: Rights{AllHosts: true, AllServices: true, HostCommands: true, ServiceCommands: true, SystemInformation: true},
		State: &nagfmt.State{
			Now: now, Catalog: cat, RetentionSnapshot: domain.RetentionSnapshot{Hosts: hosts, Services: services},
		},
	}
	s.Prepare()
	return s
}

func TestLayouts(t *testing.T) {
	// A router, 4 switches behind it, 1 to 9 servers behind each, and a machine on its own.
	hosts := []domain.HostStatus{{Name: "router"}, {Name: "alone"}}
	for i := range 4 {
		sw := fmt.Sprintf("switch%d", i)
		hosts = append(hosts, domain.HostStatus{Name: sw, Parents: []string{"router"}})
		for j := range i*i + 1 {
			hosts = append(hosts, domain.HostStatus{Name: fmt.Sprintf("server%d-%d", i, j), Parents: []string{sw, "switch0"}})
		}
	}
	s := testSite(t, `{}`, hosts, nil)
	for _, layout := range []int{layoutDepth, layoutCollapsed, layoutBalanced, layoutCircular, layoutMarked, layoutBalloon} {
		n := s.network("", nil)
		if !n.place(layout) || len(n.Nodes) != len(hosts) {
			t.Fatalf("layout %d places %d hosts among %d", layout, len(n.Nodes), len(hosts))
		}
		all := append([]*node{n.Root}, n.Nodes...)
		for i, a := range all {
			for _, b := range all[:i] {
				if distance := math.Hypot(a.X-b.X, a.Y-b.Y); !(distance > 0.85) {
					t.Errorf("layout %d: %v and %v are %.2f apart", layout, a.Host, b.Host, distance)
				}
			}
		}
	}
	behind := s.network("switch2", nil)
	if len(behind.Nodes) != 6 || behind.Root.Host.Name != "switch2" {
		t.Errorf("behind a switch there are %d hosts", len(behind.Nodes))
	}
	if n := s.network("gone", nil); n.place(layoutDepth) || len(n.Nodes) != 0 {
		t.Error("a host that does not exist has a map")
	}
	loop := testSite(t, `{}`, []domain.HostStatus{{Name: "a", Parents: []string{"b"}}, {Name: "b", Parents: []string{"a"}}}, nil)
	if n := loop.network("a", nil); len(n.Nodes) != 2 {
		t.Errorf("two hosts behind each other: %d of them are shown", len(n.Nodes))
	}
}

func TestStandardPeriods(t *testing.T) {
	s := testSite(t, `{}`, nil, nil)
	for name, want := range map[string]string{
		"today":       "2026-05-14 00:00 2026-05-14 12:00",
		"yesterday":   "2026-05-13 00:00 2026-05-14 00:00",
		"thisweek":    "2026-05-10 00:00 2026-05-14 12:00",
		"lastweek":    "2026-05-03 00:00 2026-05-10 00:00",
		"last7days":   "2026-05-07 12:00 2026-05-14 12:00",
		"lastmonth":   "2026-04-01 00:00 2026-05-01 00:00",
		"thisquarter": "2026-04-01 00:00 2026-05-14 12:00",
		"lastquarter": "2026-01-01 00:00 2026-04-01 00:00",
		"lastyear":    "2025-01-01 00:00 2026-01-01 00:00",
	} {
		p, err := s.period(Options{"timeperiod": {name}})
		const layout = "2006-01-02 15:04"
		if got := p.From.Format(layout) + " " + p.To.Format(layout); err != nil || got != want {
			t.Errorf("%s: got %s (%v), want %s", name, got, err, want)
		}
	}
	for _, o := range []Options{{"t1": {"1"}}, {"t1": {"1778760000"}, "t2": {"1778760000"}}} {
		if p, err := s.period(o); err == nil {
			t.Errorf("%v: the period %v is accepted", o, p)
		}
	}
	if p, err := s.period(Options{"t1": {"1778750000"}, "t2": {"1778740000"}}); err != nil || p.To.Sub(p.From) != 10_000*time.Second {
		t.Errorf("a period given backwards: %v %v", p, err)
	}
}

func TestStandardReports(t *testing.T) {
	alert := func(kind domain.ObjectType, stateType domain.StateType, state string) *domain.StateHistoryEntry {
		return &domain.StateHistoryEntry{ObjectType: kind, StateType: stateType, State: state}
	}
	host, soft := alert(domain.ObjectHost, domain.StateHard, "DOWN"), alert(domain.ObjectService, domain.StateSoft, "WARNING")
	service := alert(domain.ObjectService, domain.StateHard, "CRITICAL")
	for report, want := range map[string]struct {
		display                   int
		ofHost, ofSoft, ofService bool
	}{
		"0": {summaryRecent, true, true, true},
		"1": {summaryRecent, true, false, true},
		"2": {summaryRecent, true, false, false},
		"3": {summaryRecent, false, false, true},
		"4": {summaryTop, true, false, false},
		"5": {summaryTop, false, false, true},
	} {
		q := summaryQueryOf(Options{"standardreport": {report}})
		if q.display != want.display || q.keeps(host) != want.ofHost || q.keeps(soft) != want.ofSoft || q.keeps(service) != want.ofService {
			t.Errorf("standard report %s: %+v", report, q)
		}
	}
	q := summaryQueryOf(Options{"servicestates": {"8"}, "limit": {"0"}})
	if q.keeps(soft) == q.keeps(service) || q.limit < 1000 {
		t.Errorf("a report about one state, without limit: %+v", q)
	}
	first := *host
	first.First = true
	if q.keeps(&first) {
		t.Error("the first state of a host counts as an alert")
	}
}

func TestBreakdowns(t *testing.T) {
	at := time.Date(2026, time.May, 14, 13, 46, 0, 0, time.UTC)
	for name, want := range map[string]string{"monthly": "4 May", "dayofmonth": "13 14", "dayofweek": "4 Thu", "hourly": "55 13:00", "": "55 13:00"} {
		b := breakdownOf(Options{"breakdown": {name}})
		if got := fmt.Sprintf("%d %s", b.Of(at), b.Label(b.Of(at))); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig(strings.NewReader(`
# authorized_for_read_only=alice
refresh_rate = 30
use_authentication=0
splunk_url=http://splunk/
authorized_for_system_information=alice, bob
authorized_contactgroup_for_all_hosts=team
authorized_for_all_services=*
host_down_sound=down.wav
something_new=1
result_limit=-3
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.RefreshRate != 30*time.Second || c.ResultLimit != 0 || c.SplunkURL != "" || c.Sounds["host_down"] != "down.wav" || len(c.Ignored) != 1 {
		t.Errorf("config = %+v", c)
	}
	cat, err := catalog.Parse([]byte(`{"contacts":[{"name":"carol","contact_groups":["team"]}],"contact_groups":[{"name":"team"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for user, want := range map[string]Rights{
		"alice": {AllServices: true, SystemInformation: true},
		"carol": {AllServices: true, AllHosts: true},
		"dave":  {AllServices: true},
	} {
		if got := c.Granted(user, "", cat); got != want {
			t.Errorf("%s: got %+v, want %+v", user, got, want)
		}
	}
	if got := c.Granted("a login", "carol", cat); !got.AllHosts {
		t.Error("a user does not have the rights of their contact")
	}
}

// Everything that a check says ends up in the pages of phones and in the world of statuswrl.cgi.
func TestHostileOutput(t *testing.T) {
	const hostile = `</p><script>alert("x")</script> & "url javascript:x" \`
	s := testSite(t, `{}`,
		[]domain.HostStatus{{Name: "db", DisplayName: hostile, Address: hostile, State: domain.HostDown, Output: hostile}},
		[]domain.ServiceStatus{{HostName: "db", Description: "SQL", State: domain.ServiceCritical, Output: hostile}})
	for _, query := range []string{"", "host=db", "host=db&service=SQL", "hostgroup=all&style=problems", "hostgroup=all&style=uprobs", "style=processinfo", "style=quickstats"} {
		values, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		page, err := s.StatusWML(Options(values))
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if strings.Contains(string(page.Body), "<script") {
			t.Errorf("%s: a check writes tags: %s", query, page.Body)
		}
		d := xml.NewDecoder(strings.NewReader(string(page.Body)))
		d.Strict = true
		d.Entity = map[string]string{"nbsp": " "}
		for err == nil {
			_, err = d.Token()
		}
		if err.Error() != "EOF" {
			t.Errorf("%s: not a page: %v\n%s", query, err, page.Body)
		}
	}
	page, err := s.StatusWorld(Options{"host": {"all"}})
	if err != nil {
		t.Fatal(err)
	}
	world := strings.NewReplacer(`\\`, "", `\"`, "").Replace(string(page.Body))
	if strings.Count(world, `"`)%2 != 0 || strings.Count(world, "{") != strings.Count(world, "}") {
		t.Errorf("a string of the world is not closed:\n%s", page.Body)
	}
	if got, want := vrmlText("a\"b\\c\nd"), `"a\"b\\c d"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestMacrosOfNotes(t *testing.T) {
	s := testSite(t, `{}`, []domain.HostStatus{{
		Name: "db", Address: "10.0.0.1", State: domain.HostUp, Notes: "ask $HOSTADDRESS$", NotesURL: "http://wiki/$HOSTNAME$?s=$HOSTSTATE$",
	}}, nil)
	m := s.macros(s.State.Hosts[0].AsService())
	for name, want := range map[string]string{"NOTES": "ask 10.0.0.1", "NOTESURL": "http://wiki/db?s=UP"} {
		if got := m.text(notesMacro(true, name)); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

func TestExternalURLAllowlist(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"tab in javascript scheme", "java\tscript:alert(1)", "#"},
		{"newline in javascript scheme", "java\nscript:alert(1)", "#"},
		{"leading C0 control char", "\x01javascript:alert(1)", "#"},
		{"null byte", "https://example.com/\x00foo", "#"},
		{"DEL char", "https://example.com/\x7ffoo", "#"},
		{"plain javascript", "javascript:alert(1)", "#"},
		{"uppercase javascript", "JAVASCRIPT:alert(1)", "#"},
		{"data html", "data:text/html,<script>alert(1)</script>", "#"},
		{"vbscript", "vbscript:msgbox(1)", "#"},
		{"file scheme", "file:///etc/passwd", "#"},
		{"protocol-relative", "//evil.example/phish", "#"},
		{"backslash-prefixed", `/\evil.example/phish`, "#"},
		{"empty", "   ", "#"},
		{"https without host", "https:///path", "#"},
		{"valid https", "https://wiki.example.com/runbook?host=db:5432", "https://wiki.example.com/runbook?host=db:5432"},
		{"valid http", "http://wiki/db?s=UP", "http://wiki/db?s=UP"},
		{"valid mailto", "mailto:ops@example.com", "mailto:ops@example.com"},
		{"relative root", "/docs", "/docs"},
		{"relative with colon after slash", "/docs/host:8080/status", "/docs/host:8080/status"},
		{"relative path", "docs/runbook.html?a=1:2", "docs/runbook.html?a=1:2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(External(tc.in)); got != tc.want {
				t.Errorf("External(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
