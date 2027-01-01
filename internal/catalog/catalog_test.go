// SPDX-License-Identifier: AGPL-3.0-or-later

package catalog

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func parse(t *testing.T, objs map[string]any) *Catalog {
	t.Helper()
	raw, err := json.Marshal(objs)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func sample(t *testing.T) *Catalog {
	t.Helper()
	off := false
	return parse(t, map[string]any{
		"hash":     "h1",
		"settings": domain.GlobalSettings{EnableNotifications: &off},
		"contacts": []domain.Contact{
			{Name: "alice", ContactGroups: []string{"web"}},
			{Name: "bob"}, {Name: "carol"}, {Name: "dave"}, {Name: "nobody"},
			{Name: "Eve"}, {Name: "EVE"},
		},
		"contact_groups": []domain.ContactGroup{{Name: "web"}, {Name: "db", Members: []string{"bob"}}},
		"hosts": []domain.Host{
			{Name: "web-1", ContactGroups: []string{"web"}},
			{Name: "db-1", ContactGroups: []string{"db"}},
			{Name: "db-2"},
		},
		"services": []domain.Service{
			{HostName: "web-1", Description: "HTTP", Contacts: []string{"carol"}},
			{HostName: "web-1", Description: "SSH"},
			{HostName: "db-1", Description: "SQL", Contacts: []string{"alice"}},
		},
		"host_escalations":    []domain.HostEscalation{{HostName: "db-2", Contacts: []string{"carol"}}},
		"service_escalations": []domain.ServiceEscalation{{HostName: "db-1", ServiceDescription: "SQL", ContactGroups: []string{"web"}, Contacts: []string{"dave"}}},
	})
}

func TestAContactSeesItsHostsWithTheirServicesAndItsOwnServices(t *testing.T) {
	c := sample(t)
	sql := []domain.ServiceKey{{HostName: "db-1", Description: "SQL"}}
	http := []domain.ServiceKey{{HostName: "web-1", Description: "HTTP"}}
	for _, tc := range []struct {
		contact  string
		hosts    []string
		services []domain.ServiceKey
	}{
		{"alice", []string{"web-1"}, sql},
		{"bob", []string{"db-1"}, []domain.ServiceKey{}},
		{"carol", []string{"db-2"}, http}, // by an escalation
		{"dave", []string{}, sql},         // by an escalation
		{"nobody", []string{}, []domain.ServiceKey{}},
		{"stranger", []string{}, []domain.ServiceKey{}},
		{"", []string{}, []domain.ServiceKey{}},
	} {
		s := c.ScopeFor(tc.contact)
		if !reflect.DeepEqual(s.Hosts(), tc.hosts) || !reflect.DeepEqual(s.Services(), tc.services) {
			t.Errorf("%s: hosts %v services %v, want %v %v", tc.contact, s.Hosts(), s.Services(), tc.hosts, tc.services)
		}
		if s.Unrestricted() || s.Contact() != tc.contact {
			t.Errorf("%s: unrestricted=%v contact=%q", tc.contact, s.Unrestricted(), s.Contact())
		}
	}
	alice := c.ScopeFor("alice")
	if !alice.AllowsService("web-1", "SSH") || !alice.Allows(domain.ObjectService, "web-1", "HTTP") {
		t.Error("the contact of a host must see all its services")
	}
	if alice.AllowsHost("db-1") || alice.AllowsService("db-1", "other") {
		t.Error("the contact of a service must see neither its host nor the other services")
	}
}

func TestContactNamesAreCaseSensitiveButForgiving(t *testing.T) {
	c := sample(t)
	if ct, ok := c.Contact(" ALICE "); !ok || ct.Name != "alice" || c.ScopeFor("ALICE").Contact() != "alice" {
		t.Errorf("ALICE can only mean alice, got %v", ct)
	}
	if ct, ok := c.Contact("EVE"); !ok || ct.Name != "EVE" {
		t.Errorf("an exact name always wins, got %v", ct)
	}
	if ct, ok := c.Contact("eve"); ok {
		t.Errorf("eve is ambiguous, got %v", ct)
	}
}

func TestAForgottenScopeAllowsNothing(t *testing.T) {
	var s *Scope
	if s.AllowsHost("web-1") || s.AllowsService("web-1", "HTTP") || s.Unrestricted() || s.Contact() != "" ||
		s.AllowsCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "web-1"}) {
		t.Error("the nil scope must allow nothing")
	}
	// Stores read a nil list as "no filter".
	if s.Hosts() == nil || s.Services() == nil {
		t.Error("the nil scope must filter everything out")
	}
	if all := Everything(); all.Hosts() != nil || all.Services() != nil || !all.AllowsHost("x") || !all.Unrestricted() ||
		!all.AllowsCommand(domain.ExternalCommand{Kind: domain.CmdDisableNotifications, Scope: domain.ScopeProgram}) {
		t.Error("Everything must not restrict")
	}
	var c *Catalog
	if c.ScopeFor("alice").AllowsHost("web-1") || len(c.Contacts()) != 0 || c.Hash() != "" {
		t.Error("nobody sees anything as long as the configuration is unknown")
	}
	if !c.ProgramSettings(nil).Notifications {
		t.Error("an unknown configuration has the default settings")
	}
}

func TestACommandMustStayWithinReach(t *testing.T) {
	alice := sample(t).ScopeFor("alice")
	for _, tc := range []struct {
		name string
		cmd  domain.ExternalCommand
		want bool
	}{
		{"own host", domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "web-1"}, true},
		{"service of own host", domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "web-1", ServiceDesc: "SSH"}, true},
		{"own service", domain.ExternalCommand{Kind: domain.CmdAcknowledge, HostName: "db-1", ServiceDesc: "SQL"}, true},
		{"host of own service", domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "db-1"}, false},
		{"all services of own host", domain.ExternalCommand{Kind: domain.CmdScheduleHostSvcChecks, HostName: "web-1"}, true},
		{"all services of another host", domain.ExternalCommand{Kind: domain.CmdScheduleHostSvcChecks, HostName: "db-1"}, false},
		{"including services", domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "db-1", IncludeServices: true}, false},
		{"hosts behind own host", domain.ExternalCommand{Kind: domain.CmdScheduleDowntime, Scope: domain.ScopeHostTree, HostName: "web-1"}, false},
		{"group", domain.ExternalCommand{Kind: domain.CmdScheduleDowntime, Scope: domain.ScopeHostgroup, HostGroup: "web", HostName: "web-1"}, false},
		{"program", domain.ExternalCommand{Kind: domain.CmdDisableNotifications, Scope: domain.ScopeProgram}, false},
		{"downtime by id on own host", domain.ExternalCommand{Kind: domain.CmdCancelDowntime, HostName: "web-1", TargetID: "1"}, true},
		{"downtime by id alone", domain.ExternalCommand{Kind: domain.CmdCancelDowntime, TargetID: "1"}, false},
		{"own downtime", domain.ExternalCommand{Kind: domain.CmdScheduleContactDowntime, ContactName: "alice"}, true},
		{"downtime of another contact", domain.ExternalCommand{Kind: domain.CmdScheduleContactDowntime, ContactName: "bob"}, false},
		{"contact downtime by id", domain.ExternalCommand{Kind: domain.CmdCancelContactDowntime, HostName: "web-1", TargetID: "1"}, false},
		{"file", domain.ExternalCommand{Kind: domain.CmdProcessFile, HostName: "web-1"}, false},
		{"retention", domain.ExternalCommand{Kind: domain.CmdSaveStateInformation, HostName: "web-1"}, false},
		{"nothing named", domain.ExternalCommand{Kind: domain.CmdForceCheck}, false},
	} {
		if got := alice.AllowsCommand(tc.cmd); got != tc.want {
			t.Errorf("%s: allowed=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParse(t *testing.T) {
	c := sample(t)
	if c.Hash() != "h1" || len(c.Contacts()) != 7 || !c.InGroup("bob", "db") || !c.InGroup("alice", "web") || c.InGroup("carol", "db") {
		t.Errorf("unexpected catalog: %+v", c.tables)
	}
	if a := c.ServiceAudience("web-1", "HTTP"); !reflect.DeepEqual(a.Contacts, []string{"carol"}) {
		t.Errorf("contacts of the service: %+v", a)
	}
	if c.ProgramSettings(nil).Notifications {
		t.Error("notifications are configured off")
	}
	on := []domain.RuntimeOverride{{Scope: domain.ScopeProgram, Attribute: domain.AttrNotifications, Value: "1"}}
	if !c.ProgramSettings(on).Notifications {
		t.Error("an operator switched notifications on")
	}
	if _, err := Parse([]byte(`{"hosts": 3}`)); err == nil {
		t.Error("an unreadable configuration must not pass for an empty one")
	}
	if c, err := Parse([]byte(`{}`)); err != nil || c.ScopeFor("alice").AllowsHost("web-1") {
		t.Errorf("empty configuration: %v", err)
	}
}

func TestPeople(t *testing.T) {
	c := sample(t)
	for _, tc := range []struct{ a, want []string }{
		{nil, []string{"carol"}}, {[]string{"web"}, []string{"alice", "carol"}}, {[]string{"web", "db"}, []string{"alice", "bob", "carol"}},
	} {
		if got := c.People(Audience{Contacts: []string{"carol"}, ContactGroups: tc.a}); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("carol and the groups %v: %v, want %v", tc.a, got, tc.want)
		}
	}
}

// To the stores, a nil list means that nothing restricts the query.
func TestScopeListsAreNeverNil(t *testing.T) {
	for name, s := range map[string]*Scope{
		"nil": nil, "zero": {}, "unknown contact": (&Catalog{}).ScopeFor("nobody"),
	} {
		if s.Hosts() == nil || s.Services() == nil || s.Unrestricted() {
			t.Errorf("the %s scope is not restricted: hosts %v, services %v", name, s.Hosts(), s.Services())
		}
	}
	if s := Everything(); s.Hosts() != nil || s.Services() != nil {
		t.Errorf("Everything is restricted to %v and %v", s.Hosts(), s.Services())
	}
}

func TestAContactThatMayNotSendCommands(t *testing.T) {
	no := false
	raw, err := json.Marshal(map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}, {Name: "bob", CanSubmitCommands: &no}},
		"hosts":    []domain.Host{{Name: "web", Contacts: []string{"alice", "bob"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for contact, want := range map[string]bool{"alice": true, "bob": false} {
		s := c.ScopeFor(contact)
		if !s.AllowsHost("web") || s.AllowsCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "web"}) != want {
			t.Errorf("%s: sees the host %v, may send commands %v", contact, s.AllowsHost("web"), !want)
		}
	}
}

func TestChangeAttributeDeniedForScopedContacts(t *testing.T) {
	alice := sample(t).ScopeFor("alice")
	for name, cmd := range map[string]domain.ExternalCommand{
		"change host check command":   {Kind: domain.CmdChangeAttribute, HostName: "web-1", Attribute: domain.AttrCheckCommand, Value: "evil"},
		"change svc check command":    {Kind: domain.CmdChangeAttribute, ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", Attribute: domain.AttrCheckCommand, Value: "evil"},
		"change host event handler":   {Kind: domain.CmdChangeAttribute, HostName: "web-1", Attribute: domain.AttrEventHandler, Value: "evil"},
		"change global event handler": {Kind: domain.CmdChangeAttribute, Scope: domain.ScopeProgram, Attribute: domain.AttrGlobalHostEventHandler, Value: "evil"},
		"change check interval":       {Kind: domain.CmdChangeCheckInterval, HostName: "web-1", IntervalUnits: 5},
		"change custom host var":      {Kind: domain.CmdChangeAttribute, HostName: "web-1", Attribute: "_SECRET", Value: "x"},
		"change modattr":              {Kind: domain.CmdChangeModifiedAttributes, HostName: "web-1", ModAttr: 1},
	} {
		if alice.AllowsCommand(cmd) {
			t.Errorf("%s must be denied for contact-scoped caller", name)
		}
	}
}

func TestWidenScopeSeparatesAllHostsAndAllServices(t *testing.T) {
	c := sample(t)
	alice := c.ScopeFor("alice")

	// AllHosts-only widens host visibility (db-1, db-2) without exposing unauthorized services (db-1/other, db-2/any).
	hostsOnly := c.WidenScope(alice, true, false)
	if hostsOnly.Unrestricted() {
		t.Fatal("AllHosts-only scope must not be Unrestricted")
	}
	if hostsOnly.Hosts() != nil {
		t.Fatalf("AllHosts-only scope.Hosts() should be nil (all hosts), got %v", hostsOnly.Hosts())
	}
	if !hostsOnly.AllowsHost("db-1") || !hostsOnly.AllowsHost("db-2") {
		t.Fatal("AllHosts-only must allow all hosts")
	}
	if !hostsOnly.AllowsService("web-1", "HTTP") || !hostsOnly.AllowsService("web-1", "SSH") || !hostsOnly.AllowsService("db-1", "SQL") {
		t.Fatal("AllHosts-only must retain alice's own services")
	}
	if hostsOnly.AllowsService("db-1", "OTHER") {
		t.Fatal("AllHosts-only must not expose services on unauthorized hosts")
	}
	// ScopeHost command on an unauthorized host must not be allowed under AllHosts-only.
	if hostsOnly.AllowsCommand(domain.ExternalCommand{Kind: domain.CmdScheduleHostSvcChecks, HostName: "db-1"}) {
		t.Fatal("AllHosts-only must not allow ScopeHost commands on unauthorized host services")
	}

	// AllServices-only widens service visibility without widening host visibility.
	svcsOnly := c.WidenScope(alice, false, true)
	if svcsOnly.Unrestricted() {
		t.Fatal("AllServices-only scope must not be Unrestricted")
	}
	if svcsOnly.AllowsHost("db-1") {
		t.Fatal("AllServices-only must not expose unauthorized host db-1")
	}
	if !svcsOnly.AllowsService("db-1", "OTHER") {
		t.Fatal("AllServices-only must allow all services")
	}

	// Both AllHosts and AllServices yields Everything().
	if !c.WidenScope(alice, true, true).Unrestricted() {
		t.Fatal("AllHosts+AllServices must be Unrestricted")
	}
}
