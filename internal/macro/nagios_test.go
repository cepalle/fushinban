// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// everything implements all the lookups.
type everything struct {
	stubOnDemand
	contacts map[string]*domain.Contact
	groups   map[string]*domain.ContactGroup
}

func (e everything) LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus) {
	if name != "web" {
		return nil, nil
	}
	return &domain.HostGroup{Name: "web", Alias: "Web", Members: []string{"h1", "h2"}}, []*domain.HostStatus{e.hostSt["h1"], e.hostSt["h2"]}
}

func (e everything) LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus) {
	if name != "sites" {
		return nil, nil
	}
	return &domain.ServiceGroup{Name: "sites", Members: []domain.ServiceKey{{HostName: "h1", Description: "http"}, {HostName: "h2", Description: "http"}}}, nil
}

func (e everything) LookupContact(name string) *domain.Contact           { return e.contacts[name] }
func (e everything) LookupContactGroup(name string) *domain.ContactGroup { return e.groups[name] }
func (e everything) ContactGroupsOf(string) []string                     { return []string{"admins"} }
func (e everything) GetSummary() *SummaryStats                           { return &SummaryStats{TotalHostsUp: 7} }
func (e everything) SummaryOf(contact string) *SummaryStats {
	return &SummaryStats{TotalHostsUp: len(contact)}
}

func (e everything) HostServices(string) HostServices {
	return HostServices{Total: 3, OK: 1, Critical: 2, Importance: 9}
}

func nagiosContext() Context {
	now := time.Date(2026, 6, 15, 14, 30, 45, 0, time.UTC)
	earlier := now.Add(-time.Hour)
	h1 := &domain.Host{
		Name: "h1", Address: "10.0.0.1", Importance: 4, NotesURL: "https://wiki/$HOSTNAME$?a=$HOSTADDRESS$",
		CustomVars: map[string]string{"_RACK": "R1"}, HostGroups: []string{"web"},
	}
	s1 := &domain.Service{HostName: "h1", Description: "http", ActionURL: "https://x/$HOSTNAME$/$SERVICEDESC$"}
	h1st := &domain.HostStatus{
		Name: "h1", State: domain.HostDown, LastState: domain.HostUp, StateType: domain.StateHard, NotificationNumber: 2, NotificationID: 12,
		Output: "no `answer`", LastCheck: &now, CheckSource: "poller-2", StateTimes: [4]int64{earlier.Unix(), now.Unix()},
	}
	s1st := &domain.ServiceStatus{HostName: "h1", Description: "http", State: domain.ServiceCritical, Output: "refused"}
	return Context{
		Host: h1, HostStatus: h1st, Service: s1, ServiceStatus: s1st, Now: now, IllegalChars: "`",
		Contact: &domain.Contact{Name: "alice", Email: "alice@example.com", Addresses: []string{"one", "two"}, CustomVars: map[string]string{"_SHIFT": "day"}},
		OnDemand: everything{
			stubOnDemand: stubOnDemand{
				hosts:    map[string]*domain.Host{"h1": h1, "h2": {Name: "h2", Address: "10.0.0.2", CustomVars: map[string]string{"_RACK": "R2"}}},
				hostSt:   map[string]*domain.HostStatus{"h1": h1st, "h2": {Name: "h2", State: domain.HostUp}},
				services: map[string]*domain.Service{"h1\x00http": s1, "h2\x00http": {HostName: "h2", Description: "http"}},
				svcSt:    map[string]*domain.ServiceStatus{"h1\x00http": s1st, "h2\x00http": {HostName: "h2", Description: "http"}},
			},
			contacts: map[string]*domain.Contact{"alice": {Name: "alice", Email: "alice@example.com"}, "bob": {Name: "bob", Email: "bob@example.com"}},
			groups:   map[string]*domain.ContactGroup{"admins": {Name: "admins", Alias: "The admins", Members: []string{"alice", "bob"}}},
		},
		NotificationType: "PROBLEM", NotificationRecipients: "alice,bob", NotificationIsEscalated: true,
		NotificationAuthor: "bob", NotificationComment: "a `b`",
		GlobalSettings: &domain.GlobalSettings{WebsiteURL: "https://nagios", Files: domain.MainFiles{Status: "/var/status.dat"}},
		Args:           []string{"one"},
	}
}

func TestMacrosOfNagios(t *testing.T) {
	for text, want := range map[string]string{
		// of the object
		"$HOSTIMPORTANCE$": "4", "$HOSTOUTPUT$": "no answer", "$HOSTNOTIFICATIONID$": "12", "$HOSTCHECKSOURCE$": "poller-2",
		"$LASTHOSTUP$": "1781530245", "$LASTHOSTDOWN$": "1781533845", "$LASTHOSTUNREACHABLE$": "0", "$LASTHOSTSTATE$": "UP",
		"$TOTALHOSTSERVICES$": "3", "$TOTALHOSTSERVICESCRITICAL$": "2", "$HOSTANDSERVICESIMPORTANCE$": "13",
		"$HOSTNOTESURL$": "https://wiki/h1?a=10.0.0.1", "$SERVICEACTIONURL$": "https://x/h1/http", "$HOSTGROUPNAMES$": "web",
		// of the notification
		"$NOTIFICATIONRECIPIENTS$": "alice,bob", "$NOTIFICATIONISESCALATED$": "1", "$NOTIFICATIONCOMMENT$": "a b",
		"$CONTACTADDRESS2$": "two", "$CONTACTGROUPNAMES$": "admins", "$_CONTACTSHIFT$": "day", "$TOTALHOSTSUP$": "5",
		// of the program
		"$STATUSDATAFILE$": "/var/status.dat", "$ARG1$-$ARG9$": "one-",
		// custom variables that do not exist
		"[$_HOSTNOPE$]": "[]",
		// on demand
		"$HOSTADDRESS:h2$": "10.0.0.2", "$_HOSTRACK:h2$": "R2", "$SERVICEOUTPUT::http$": "refused", "$SERVICESTATE:h2:http$": "OK",
		"$HOSTADDRESS:web: $": "10.0.0.1 10.0.0.2", "$_HOSTRACK:web:,$": "R1,R2", "$SERVICESTATEID:sites:,$": "2,0",
		"$HOSTGROUPALIAS:web$": "Web", "$CONTACTEMAIL:bob$": "bob@example.com", "$CONTACTEMAIL:admins:;$": "alice@example.com;bob@example.com",
		"$CONTACTGROUPMEMBERS:admins$": "alice,bob", "$HOSTSTATEID:nope$": "2", "$SERVICESTATEID:h1:nope$": "3",
		"$HOSTSTATE:web$": "DOWN",
	} {
		if got := Resolve(text, nagiosContext()); got != want {
			t.Errorf("%s: got %q, want %q", text, got, want)
		}
	}
}

func TestMacrosWithoutTheirObject(t *testing.T) {
	ctx := nagiosContext()
	ctx.Contact, ctx.Service, ctx.ServiceStatus, ctx.NotificationType = nil, nil, nil, domain.NotificationEventHandler
	for text, want := range map[string]string{
		"$SERVICEDESC$": "$SERVICEDESC$", "$CONTACTNAME$": "$CONTACTNAME$", "[$NOTIFICATIONTYPE$]": "[]", "$TOTALHOSTSUP$": "7",
	} {
		if got := Resolve(text, ctx); got != want {
			t.Errorf("%s: got %q, want %q", text, got, want)
		}
	}
}

// An object never checked counts as healthy where Nagios gives codes.
func TestMacrosOfAnObjectNeverChecked(t *testing.T) {
	ctx := Context{HostStatus: &domain.HostStatus{State: domain.HostPending}, ServiceStatus: &domain.ServiceStatus{State: domain.ServicePending}}
	if got, want := Resolve("$HOSTSTATEID$ $HOSTSTATETYPE$ $SERVICESTATEID$ $SERVICESTATETYPE$", ctx), "0 HARD 0 HARD"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEnvironmentOfNagios(t *testing.T) {
	ctx := nagiosContext()
	env := BuildEnvMacros(ctx, "")
	for name, want := range map[string]string{
		"NAGIOS_HOSTNAME": "h1", "NAGIOS_ARG1": "one", "NAGIOS__HOSTRACK": "R1", "NAGIOS__CONTACTSHIFT": "day",
		"NAGIOS_HOSTOUTPUT": "no answer", "NAGIOS_CONTACTADDRESS2": "two", "NAGIOS_TOTALHOSTSUP": "5",
	} {
		if got := env[name]; got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	on := true
	ctx.GlobalSettings.UseLargeInstallationTweaks = &on
	small := BuildEnvMacros(ctx, "")
	if _, there := small["NAGIOS_TOTALHOSTSUP"]; there || small["NAGIOS_HOSTNAME"] != "h1" || len(small) >= len(env) {
		t.Errorf("use_large_installation_tweaks keeps %d variables of %d", len(small), len(env))
	}
}

// Values never add an argument, whatever they contain.
func TestValuesStayInTheirArgument(t *testing.T) {
	ctx := nagiosContext()
	ctx.HostStatus.Output = `x" -r y; rm`
	args, err := ResolveArgs(`/bin/p "$HOSTOUTPUT$" $CONTACTEMAIL:admins: -x $`, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) < 2 || args[1] != `x" -r y; rm` || slices.Contains(args, "-r") {
		t.Errorf("got %s", strings.Join(args, "|"))
	}
}
