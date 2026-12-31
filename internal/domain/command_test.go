// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "testing"

func TestNormalizeMakesScopeExplicit(t *testing.T) {
	type form struct {
		kind   ExternalCommandKind
		scope  CommandScope
		object ObjectType
	}
	cases := []struct {
		name string
		in   ExternalCommand
		want form
	}{
		{"host by default", ExternalCommand{Kind: CmdForceCheck, HostName: "h"}, form{CmdForceCheck, ScopeObject, ObjectHost}},
		{"a service description means a service", ExternalCommand{Kind: CmdForceCheck, ObjectType: ObjectHost, HostName: "h", ServiceDesc: "s"},
			form{CmdForceCheck, ScopeObject, ObjectService}},
		{"services of a host", ExternalCommand{Kind: CmdDisableChecks, ObjectType: ObjectHost, HostName: "h", IncludeServices: true},
			form{CmdDisableChecks, ScopeHost, ObjectService}},
		{"checks of a host's services", ExternalCommand{Kind: CmdScheduleHostSvcChecks, HostName: "h"},
			form{CmdScheduleCheck, ScopeHost, ObjectService}},
		{"host and services downtime", ExternalCommand{Kind: CmdScheduleHostSvcDowntime, ObjectType: ObjectHost, HostName: "h", IncludeServices: true},
			form{CmdScheduleDowntime, ScopeHost, ""}},
		{"hostgroup downtime", ExternalCommand{Kind: CmdScheduleHostgroupDowntime, HostGroup: "g"},
			form{CmdScheduleDowntime, ScopeHostgroup, ObjectHost}},
		{"hostgroup downtime with services", ExternalCommand{Kind: CmdScheduleHostgroupDowntime, HostGroup: "g", IncludeServices: true},
			form{CmdScheduleDowntime, ScopeHostgroup, ""}},
		{"hostgroup services downtime", ExternalCommand{Kind: CmdScheduleHostgroupDowntime, ObjectType: ObjectService, HostGroup: "g", IncludeServices: true},
			form{CmdScheduleDowntime, ScopeHostgroup, ObjectService}},
		{"program", ExternalCommand{Kind: CmdDisableNotifications, Scope: ScopeProgram}, form{CmdDisableNotifications, ScopeProgram, ""}},
	}
	for _, tc := range cases {
		n := tc.in.Normalize()
		if got := (form{n.Kind, n.Scope, n.ObjectType}); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
		if again := n.Normalize(); again.Scope != n.Scope || again.ObjectType != n.ObjectType || again.Kind != n.Kind {
			t.Errorf("%s: normalizing twice changes the command", tc.name)
		}
	}
	interval := ExternalCommand{Kind: CmdChangeCheckInterval, HostName: "h"}.Normalize()
	if interval.Kind != CmdChangeAttribute || interval.Attribute != AttrCheckInterval {
		t.Errorf("CHANGE_CHECK_INTERVAL is a change of attribute, got %+v", interval)
	}
}

func TestEverywhereTellsWhoMustSeeACommand(t *testing.T) {
	everywhere := []ExternalCommand{
		{Kind: CmdDisableNotifications, Scope: ScopeProgram},
		{Kind: CmdDisableChecks, Scope: ScopeHostgroup, HostGroup: "g"},
		{Kind: CmdDisableChecks, Scope: ScopeServicegroup, ServiceGroup: "g"},
		{Kind: CmdDisableNotifications, Scope: ScopeContact, ContactName: "c"},
		{Kind: CmdDisableNotifications, Scope: ScopeContactgroup, ContactGroup: "g"},
		{Kind: CmdScheduleHostgroupDowntime, HostGroup: "g"},
		{Kind: CmdScheduleContactDowntime, ContactName: "c"},
		{Kind: CmdCancelContactDowntime, TargetID: "x"},
		{Kind: CmdCancelDowntime, TargetID: "x"},
		{Kind: CmdCancelDowntimes, Comment: "x"},
		{Kind: CmdDeleteComment, TargetID: "x"},
		{Kind: CmdSaveStateInformation},
		{Kind: CmdRestartProgram},
	}
	for _, c := range everywhere {
		if !c.Everywhere() {
			t.Errorf("%+v must reach every scheduler", c)
		}
	}
	single := []ExternalCommand{
		{Kind: CmdDisableNotifications, HostName: "h"},
		{Kind: CmdDisableChecks, HostName: "h", IncludeServices: true},
		{Kind: CmdScheduleHostSvcDowntime, HostName: "h"},
		{Kind: CmdScheduleDowntime, Scope: ScopeHostTree, HostName: "h"},
		{Kind: CmdCancelDowntime, HostName: "h", TargetID: "x"},
		{Kind: CmdCancelDowntimes, Scope: ScopeHostgroup, HostGroup: "g", HostName: "h"},
	}
	for _, c := range single {
		if c.Everywhere() {
			t.Errorf("%+v belongs to the scheduler of its host", c)
		}
	}
}

func TestOverrideSupersedes(t *testing.T) {
	held := &RuntimeOverride{Attribute: AttrCheckInterval, Value: "10"}
	held.UpdatedAt = held.UpdatedAt.AddDate(2000, 0, 0)
	older, newer := *held, *held
	older.UpdatedAt = held.UpdatedAt.Add(-1)
	newer.UpdatedAt = held.UpdatedAt.Add(1)
	if older.Supersedes(held) || !newer.Supersedes(held) || !held.Supersedes(nil) {
		t.Fatal("only a newer override replaces the one held")
	}
	if name, ok := CustomVarAttribute(" _tier").CustomVar(); !ok || name != "TIER" {
		t.Fatalf("custom variable attribute: got %q, %v", name, ok)
	}
	if _, ok := AttrCheckInterval.CustomVar(); ok {
		t.Fatal("check_interval is not a custom variable")
	}
}
