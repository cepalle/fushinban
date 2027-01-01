// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
)

type groupLookup struct {
	hosts    map[string]*domain.Host
	hst      map[string]*domain.HostStatus
	svcs     map[domain.ServiceKey]*domain.Service
	sst      map[domain.ServiceKey]*domain.ServiceStatus
	hgs      map[string]*domain.HostGroup
	sgs      map[string]*domain.ServiceGroup
	contacts map[string]*domain.Contact
	cgs      map[string]*domain.ContactGroup
	sum      *SummaryStats
}

func (l *groupLookup) LookupContact(name string) *domain.Contact {
	return l.contacts[name]
}

func (l *groupLookup) LookupContactGroup(name string) *domain.ContactGroup {
	return l.cgs[name]
}

func (l *groupLookup) ContactGroupsOf(contact string) []string {
	return nil
}

func (l *groupLookup) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	return l.hosts[name], l.hst[name]
}

func (l *groupLookup) LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus) {
	k := domain.ServiceKey{HostName: host, Description: desc}
	return l.svcs[k], l.sst[k]
}

func (l *groupLookup) LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus) {
	hg := l.hgs[name]
	if hg == nil {
		return nil, nil
	}
	var out []*domain.HostStatus
	for _, m := range hg.Members {
		if st := l.hst[m]; st != nil {
			out = append(out, st)
		}
	}
	return hg, out
}

func (l *groupLookup) LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus) {
	sg := l.sgs[name]
	if sg == nil {
		return nil, nil
	}
	var out []*domain.ServiceStatus
	for _, m := range sg.Members {
		if st := l.sst[m]; st != nil {
			out = append(out, st)
		}
	}
	return sg, out
}

func (l *groupLookup) GetSummary() *SummaryStats { return l.sum }

func TestSummaryGroupAckTimingAndOnDemandMacros(t *testing.T) {
	lastCheck := time.Unix(1700000100, 0).UTC()
	lastChange := time.Unix(1700000000, 0).UTC()
	od := &groupLookup{
		hosts: map[string]*domain.Host{
			"web-1": {Name: "web-1", DisplayName: "Web One", Notes: "n1", NotesURL: "https://n1", ActionURL: "https://a1", HostGroups: []string{"web"}},
		},
		hst: map[string]*domain.HostStatus{
			"web-1": {
				Name: "web-1", DisplayName: "Web One", State: domain.HostUp,
				LastCheck: &lastCheck, LastStateChange: &lastChange,
				ExecutionTimeMs: 125, LatencyMs: 12,
				AckAuthor: "alice", AckComment: "checking",
				LongOutput: "host long", PerfdataRaw: "rta=1ms",
				HostGroups: []string{"web"},
			},
			"web-2": {Name: "web-2", State: domain.HostDown},
		},
		svcs: map[domain.ServiceKey]*domain.Service{
			{HostName: "web-1", Description: "HTTP"}: {HostName: "web-1", Description: "HTTP", DisplayName: "HTTP Check", Notes: "sn1", NotesURL: "https://sn1", ActionURL: "https://sa1", ServiceGroups: []string{"web-svcs"}},
		},
		sst: map[domain.ServiceKey]*domain.ServiceStatus{
			{HostName: "web-1", Description: "HTTP"}: {
				HostName: "web-1", Description: "HTTP", DisplayName: "HTTP Check",
				State: domain.ServiceWarning, LastCheck: &lastCheck, LastStateChange: &lastChange,
				ExecutionTimeMs: 250, LatencyMs: 5,
				AckAuthor: "bob", AckComment: "ack svc",
				LongOutput: "svc long", PerfdataRaw: "time=0.25s",
				ServiceGroups: []string{"web-svcs"},
			},
			{HostName: "web-2", Description: "HTTP"}: {
				HostName: "web-2", Description: "HTTP", State: domain.ServiceCritical,
			},
		},
		hgs: map[string]*domain.HostGroup{
			"web": {Name: "web", Alias: "Web Tier", Members: []string{"web-1", "web-2"}},
		},
		sgs: map[string]*domain.ServiceGroup{
			"web-svcs": {Name: "web-svcs", Alias: "Web Services", Members: []domain.ServiceKey{{HostName: "web-1", Description: "HTTP"}}},
		},
		sum: &SummaryStats{
			TotalHostsUp: 10, TotalHostsDown: 2, TotalHostsUnreachable: 1, TotalHostProblems: 3,
			TotalServicesOK: 50, TotalServicesWarning: 4, TotalServicesCritical: 2, TotalServicesUnknown: 1, TotalServiceProblems: 7,
		},
	}

	ctx := Context{
		Host:                    od.hosts["web-1"],
		HostStatus:              od.hst["web-1"],
		Service:                 od.svcs[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}],
		ServiceStatus:           od.sst[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}],
		Contact:                 &domain.Contact{Name: "alice", ContactGroups: []string{"ops", "oncall"}},
		ContactGroup:            &domain.ContactGroup{Name: "ops", Alias: "Operations"},
		OnDemand:                od,
		NotificationIsEscalated: true,
		NotificationRecipients:  "alice,bob",
		UserMacros:              map[string]string{"$USER1$": "/opt/plugins"},
	}

	checks := map[string]string{
		"$TOTALHOSTSUP$":                  "10",
		"$TOTALHOSTSDOWN$":                "2",
		"$TOTALHOSTSUNREACHABLE$":         "1",
		"$TOTALHOSTPROBLEMS$":             "3",
		"$TOTALSERVICESOK$":               "50",
		"$TOTALSERVICESWARNING$":          "4",
		"$TOTALSERVICESCRITICAL$":         "2",
		"$TOTALSERVICESUNKNOWN$":          "1",
		"$TOTALSERVICEPROBLEMS$":          "7",
		"$HOSTGROUPALIAS$":                "Web Tier",
		"$HOSTGROUPMEMBERS$":              "web-1,web-2",
		"$SERVICEGROUPALIAS$":             "Web Services",
		"$SERVICEGROUPMEMBERS$":           "web-1,HTTP",
		"$CONTACTGROUPNAME$":              "ops",
		"$CONTACTGROUPNAMES$":             "ops,oncall",
		"$CONTACTGROUPALIAS$":             "Operations",
		"$HOSTACKAUTHOR$":                 "alice",
		"$HOSTACKCOMMENT$":                "checking",
		"$SERVICEACKAUTHOR$":              "bob",
		"$SERVICEACKCOMMENT$":             "ack svc",
		"$NOTIFICATIONISESCALATED$":       "1",
		"$NOTIFICATIONRECIPIENTS$":        "alice,bob",
		"$LASTHOSTCHECK$":                 "1700000100",
		"$LASTSERVICECHECK$":              "1700000100",
		"$LASTHOSTSTATECHANGE$":           "1700000000",
		"$LASTSERVICESTATECHANGE$":        "1700000000",
		"$HOSTEXECUTIONTIME$":             "0.125",
		"$SERVICEEXECUTIONTIME$":          "0.250",
		"$HOSTLATENCY$":                   "0.012",
		"$SERVICELATENCY$":                "0.005",
		"$HOSTSTATE:web$":                 "DOWN",
		"$SERVICESTATE:web:HTTP$":         "CRITICAL",
		"$HOSTDISPLAYNAME:web-1$":         "Web One",
		"$HOSTNOTES:web-1$":               "n1",
		"$HOSTNOTESURL:web-1$":            "https://n1",
		"$HOSTACTIONURL:web-1$":           "https://a1",
		"$LONGHOSTOUTPUT:web-1$":          "host long",
		"$HOSTPERFDATA:web-1$":            "rta=1ms",
		"$SERVICEDISPLAYNAME:web-1:HTTP$": "HTTP Check",
		"$SERVICENOTES:web-1:HTTP$":       "sn1",
		"$SERVICENOTESURL:web-1:HTTP$":    "https://sn1",
		"$SERVICEACTIONURL:web-1:HTTP$":   "https://sa1",
		"$LONGSERVICEOUTPUT:web-1:HTTP$":  "svc long",
		"$SERVICEPERFDATA:web-1:HTTP$":    "time=0.25s",
	}
	for tpl, want := range checks {
		if got := Resolve(tpl, ctx); got != want {
			t.Errorf("Resolve(%q) = %q, want %q", tpl, got, want)
		}
	}

	if got := StripIllegalChars("ok;bad$val!", ";$!"); got != "okbadval" {
		t.Errorf("StripIllegalChars = %q, want okbadval", got)
	}
	if got := StripIllegalChars("clean", ";$!"); got != "clean" {
		t.Errorf("StripIllegalChars clean = %q, want clean", got)
	}

	env := BuildEnvMacros(ctx, "")
	if env["NAGIOS_HOSTNAME"] != "web-1" || env["NAGIOS_TOTALHOSTSUP"] != "10" {
		t.Errorf("BuildEnvMacros default prefix mismatch: %v %v", env["NAGIOS_HOSTNAME"], env["NAGIOS_TOTALHOSTSUP"])
	}
	if v, leaked := env["NAGIOS_USER1"]; leaked {
		t.Errorf("$USER1$ given to every command: %q", v)
	}
	envFushinban := BuildEnvMacros(ctx, "FUSHINBAN")
	if envFushinban["FUSHINBAN_HOSTNAME"] != "web-1" {
		t.Errorf("BuildEnvMacros FUSHINBAN prefix mismatch: %q", envFushinban["FUSHINBAN_HOSTNAME"])
	}
}

func TestOnDemandGroupExpansion_CappedAt64KiB(t *testing.T) {
	const memberCount = 1500
	payload := strings.Repeat("x", 100) // 1500 * 101 > 150 KiB > 64 KiB cap

	od := &groupLookup{
		hosts: make(map[string]*domain.Host, memberCount),
		hst:   make(map[string]*domain.HostStatus, memberCount),
		svcs:  make(map[domain.ServiceKey]*domain.Service, memberCount),
		sst:   make(map[domain.ServiceKey]*domain.ServiceStatus, memberCount),
		hgs:   map[string]*domain.HostGroup{},
		sgs:   map[string]*domain.ServiceGroup{},
	}
	hgMembers := make([]string, 0, memberCount)
	sgMembers := make([]domain.ServiceKey, 0, memberCount)
	cgMembers := make([]string, 0, memberCount)
	contacts := make(map[string]*domain.Contact, memberCount)
	for i := range memberCount {
		h := fmt.Sprintf("h-%04d", i)
		hgMembers = append(hgMembers, h)
		od.hosts[h] = &domain.Host{Name: h, Address: payload}
		od.hst[h] = &domain.HostStatus{Name: h, State: domain.HostUp}

		sk := domain.ServiceKey{HostName: h, Description: "S"}
		sgMembers = append(sgMembers, sk)
		od.svcs[sk] = &domain.Service{HostName: h, Description: "S"}
		od.sst[sk] = &domain.ServiceStatus{HostName: h, Description: "S", Output: payload}

		c := fmt.Sprintf("c-%04d", i)
		cgMembers = append(cgMembers, c)
		contacts[c] = &domain.Contact{Name: c, Email: payload}
	}
	od.hgs["big-hosts"] = &domain.HostGroup{Name: "big-hosts", Members: hgMembers}
	od.sgs["big-svcs"] = &domain.ServiceGroup{Name: "big-svcs", Members: sgMembers}
	od.contacts = contacts
	od.cgs = map[string]*domain.ContactGroup{"big-contacts": {Name: "big-contacts", Members: cgMembers}}

	// Oversized single UTF-8 member must truncate on a valid rune boundary.
	od.hosts["utf8-host"] = &domain.Host{Name: "utf8-host", Address: strings.Repeat("é", maxOnDemandGroupBytes)}
	od.hst["utf8-host"] = &domain.HostStatus{Name: "utf8-host", State: domain.HostUp}
	od.hgs["utf8-group"] = &domain.HostGroup{Name: "utf8-group", Members: []string{"utf8-host"}}

	ctx := Context{
		OnDemand: od,
	}

	for _, tpl := range []string{
		"$HOSTADDRESS:big-hosts:,$",
		"$SERVICEOUTPUT:big-svcs:,$",
		"$CONTACTEMAIL:big-contacts:,$",
	} {
		got := Resolve(tpl, ctx)
		if len(got) == 0 || len(got) > maxOnDemandGroupBytes {
			t.Fatalf("Resolve(%q) len = %d, want in (0, %d]", tpl, len(got), maxOnDemandGroupBytes)
		}
		if len(got) < maxOnDemandGroupBytes-200 {
			t.Fatalf("Resolve(%q) truncated unexpectedly early: len=%d", tpl, len(got))
		}
	}

	gotUTF8 := Resolve("$HOSTADDRESS:utf8-group:,$", ctx)
	if len(gotUTF8) == 0 || len(gotUTF8) > maxOnDemandGroupBytes || !utf8.ValidString(gotUTF8) {
		t.Fatalf("single oversized UTF-8 member not safely capped: len=%d valid=%v", len(gotUTF8), utf8.ValidString(gotUTF8))
	}
}
