// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestExitCodeMappingAndStateValidation(t *testing.T) {
	// Host exit codes: 0 -> UP, any non-zero -> DOWN (UNREACHABLE comes from parent graph).
	hostCases := []struct {
		code int
		want HostState
	}{
		{0, HostUp},
		{1, HostDown},
		{2, HostDown},
		{3, HostDown},
		{-1, HostDown},
		{127, HostDown},
	}
	for _, tc := range hostCases {
		if got := HostStateFromExitCode(tc.code); got != tc.want {
			t.Errorf("HostStateFromExitCode(%d) = %s, want %s", tc.code, got, tc.want)
		}
	}

	// Service exit codes: 0=OK, 1=WARNING, 2=CRITICAL, default=UNKNOWN.
	svcCases := []struct {
		code int
		want ServiceState
	}{
		{0, ServiceOK},
		{1, ServiceWarning},
		{2, ServiceCritical},
		{3, ServiceUnknown},
		{-1, ServiceUnknown},
		{99, ServiceUnknown},
	}
	for _, tc := range svcCases {
		if got := ServiceStateFromExitCode(tc.code); got != tc.want {
			t.Errorf("ServiceStateFromExitCode(%d) = %s, want %s", tc.code, got, tc.want)
		}
	}

	// ValidHostState
	for _, valid := range []int{0, 1, 2, 3} {
		st, ok := ValidHostState(valid)
		if !ok || int(st) != valid {
			t.Errorf("ValidHostState(%d) = (%v, %v), want (%d, true)", valid, st, ok, valid)
		}
	}
	for _, invalid := range []int{-1, 4, 99} {
		if _, ok := ValidHostState(invalid); ok {
			t.Errorf("ValidHostState(%d) returned ok=true, want false", invalid)
		}
	}

	// ValidServiceState
	for _, valid := range []int{0, 1, 2, 3, 4} {
		st, ok := ValidServiceState(valid)
		if !ok || int(st) != valid {
			t.Errorf("ValidServiceState(%d) = (%v, %v), want (%d, true)", valid, st, ok, valid)
		}
	}
	for _, invalid := range []int{-1, 5, 42} {
		if _, ok := ValidServiceState(invalid); ok {
			t.Errorf("ValidServiceState(%d) returned ok=true, want false", invalid)
		}
	}
}

func TestObjectIDHelpers(t *testing.T) {
	if got := ObjectID(ObjectHost, "web-01", ""); got != "host:web-01" {
		t.Fatalf("Host ObjectID = %q, want host:web-01", got)
	}
	if got := HostObjectID("web-01"); got != "host:web-01" {
		t.Fatalf("HostObjectID = %q", got)
	}
	if got := ServiceObjectID("web-01", "HTTP /api/v1"); got != "service:web-01/HTTP /api/v1" {
		t.Fatalf("ServiceObjectID = %q", got)
	}

	ot, h, s, ok := ParseObjectID("host:web-01")
	if !ok || ot != ObjectHost || h != "web-01" || s != "" {
		t.Fatalf("ParseObjectID host failed: (%q, %q, %q, %v)", ot, h, s, ok)
	}
	ot, h, s, ok = ParseObjectID("service:web-01/HTTP /api/v1")
	if !ok || ot != ObjectService || h != "web-01" || s != "HTTP /api/v1" {
		t.Fatalf("ParseObjectID service failed: (%q, %q, %q, %v)", ot, h, s, ok)
	}
	for _, bad := range []string{"", "host:", "service:web-01/", "service:/HTTP", "other:x"} {
		if _, _, _, ok := ParseObjectID(bad); ok {
			t.Errorf("ParseObjectID(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestRetentionSnapshotAliasAndNotificationLogEntryJSON(t *testing.T) {
	// RetentionSnapshot must be a true type alias for InitialSyncPayload.
	var snap RetentionSnapshot
	acceptInitialSync := func(InitialSyncPayload) {}
	acceptInitialSync(snap)

	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	entry := NotificationLogEntry{
		ID:               42,
		ObjectType:       ObjectService,
		HostName:         "web-01",
		ServiceDesc:      "HTTP",
		NotificationType: NotificationProblem,
		State:            "CRITICAL",
		ContactName:      "alice",
		CommandName:      "notify_smtp",
		Output:           "503",
		Success:          true,
		OccurredAt:       now,
	}
	b, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("Marshal NotificationLogEntry: %v", err)
	}
	var decoded NotificationLogEntry
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("Unmarshal NotificationLogEntry: %v", err)
	}
	if !reflect.DeepEqual(entry, decoded) {
		t.Fatalf("roundtrip mismatch:\n got: %+v\nwant: %+v", decoded, entry)
	}

	// CommandArgs additive JSON support on CheckRequest & NotificationRequest.
	creq := CheckRequest{ID: "c1", CommandLine: "builtin://check_http", CommandArgs: []string{"builtin://check_http", "-H", "10.0.0.1"}}
	cb, err := json.Marshal(creq)
	if err != nil {
		t.Fatal(err)
	}
	var creq2 CheckRequest
	if err := json.Unmarshal(cb, &creq2); err != nil || !reflect.DeepEqual(creq.CommandArgs, creq2.CommandArgs) {
		t.Fatalf("CheckRequest CommandArgs roundtrip failed: %v %+v", err, creq2)
	}

	nreq := NotificationRequest{ID: "n1", Kind: NotificationKindNotification, NotificationType: NotificationProblem, CommandArgs: []string{"builtin://notify_log", "arg 1"}}
	nb, err := json.Marshal(nreq)
	if err != nil {
		t.Fatal(err)
	}
	var nreq2 NotificationRequest
	if err := json.Unmarshal(nb, &nreq2); err != nil || !reflect.DeepEqual(nreq.CommandArgs, nreq2.CommandArgs) {
		t.Fatalf("NotificationRequest CommandArgs roundtrip failed: %v %+v", err, nreq2)
	}
}

func TestDeepClone_HostServiceRealmConfigSlice(t *testing.T) {
	origHost := Host{
		Name:                "web-01",
		Parents:             []string{"gw-1"},
		HostGroups:          []string{"web"},
		NotificationOptions: []string{"d", "u", "r"},
		Contacts:            []string{"alice"},
		ContactGroups:       []string{"sre"},
		CheckModulations:    []string{"cm1"},
		ResultModulations:   []string{"rm1"},
		BIModulations:       []string{"bm1"},
		MacroModulations:    []string{"mm1"},
		Triggers:            []string{"tr1"},
		CustomVars:          map[string]string{"_ENV": "prod"},
	}
	clonedHost := origHost.Clone()
	clonedHost.Parents[0] = "MUTATED"
	clonedHost.HostGroups[0] = "MUTATED"
	clonedHost.NotificationOptions[0] = "MUTATED"
	clonedHost.Contacts[0] = "MUTATED"
	clonedHost.ContactGroups[0] = "MUTATED"
	clonedHost.CheckModulations[0] = "MUTATED"
	clonedHost.ResultModulations[0] = "MUTATED"
	clonedHost.BIModulations[0] = "MUTATED"
	clonedHost.MacroModulations[0] = "MUTATED"
	clonedHost.Triggers[0] = "MUTATED"
	clonedHost.CustomVars["_ENV"] = "MUTATED"

	if origHost.Parents[0] != "gw-1" || origHost.HostGroups[0] != "web" ||
		origHost.NotificationOptions[0] != "d" || origHost.Contacts[0] != "alice" ||
		origHost.ContactGroups[0] != "sre" || origHost.CheckModulations[0] != "cm1" ||
		origHost.ResultModulations[0] != "rm1" || origHost.BIModulations[0] != "bm1" ||
		origHost.MacroModulations[0] != "mm1" || origHost.Triggers[0] != "tr1" ||
		origHost.CustomVars["_ENV"] != "prod" {
		t.Fatalf("Host.Clone() mutated original: %+v", origHost)
	}

	origSvc := Service{
		HostName:            "web-01",
		Description:         "HTTP",
		ServiceGroups:       []string{"http"},
		NotificationOptions: []string{"w", "c"},
		Contacts:            []string{"alice"},
		ContactGroups:       []string{"sre"},
		CheckModulations:    []string{"cm1"},
		ResultModulations:   []string{"rm1"},
		BIModulations:       []string{"bm1"},
		MacroModulations:    []string{"mm1"},
		Triggers:            []string{"tr1"},
		CustomVars:          map[string]string{"_PORT": "443"},
	}
	clonedSvc := origSvc.Clone()
	clonedSvc.ServiceGroups[0] = "MUTATED"
	clonedSvc.NotificationOptions[0] = "MUTATED"
	clonedSvc.Contacts[0] = "MUTATED"
	clonedSvc.ContactGroups[0] = "MUTATED"
	clonedSvc.CheckModulations[0] = "MUTATED"
	clonedSvc.ResultModulations[0] = "MUTATED"
	clonedSvc.BIModulations[0] = "MUTATED"
	clonedSvc.MacroModulations[0] = "MUTATED"
	clonedSvc.Triggers[0] = "MUTATED"
	clonedSvc.CustomVars["_PORT"] = "9999"

	if origSvc.ServiceGroups[0] != "http" || origSvc.NotificationOptions[0] != "w" ||
		origSvc.Contacts[0] != "alice" || origSvc.ContactGroups[0] != "sre" ||
		origSvc.CheckModulations[0] != "cm1" || origSvc.ResultModulations[0] != "rm1" ||
		origSvc.BIModulations[0] != "bm1" || origSvc.MacroModulations[0] != "mm1" ||
		origSvc.Triggers[0] != "tr1" || origSvc.CustomVars["_PORT"] != "443" {
		t.Fatalf("Service.Clone() mutated original: %+v", origSvc)
	}

	origSlice := RealmConfigSlice{
		Realm:         "All",
		Hosts:         []Host{origHost},
		Services:      []Service{origSvc},
		Contacts:      []Contact{{Name: "alice", ContactGroups: []string{"sre"}, CustomVars: map[string]string{"_K": "V"}}},
		ContactGroups: []ContactGroup{{Name: "sre", Members: []string{"alice"}}},
		HostGroups:    []HostGroup{{Name: "web", Members: []string{"web-01"}}},
		ServiceGroups: []ServiceGroup{{Name: "http", Members: []ServiceKey{{HostName: "web-01", Description: "HTTP"}}}},
		TimePeriods: []TimePeriod{{
			Name:       "24x7",
			Weekdays:   map[time.Weekday][]TimeRange{time.Monday: {{StartMin: 0, EndMin: 1440}}},
			Exceptions: []DateException{{Kind: DateExceptionExactDate, Year: 2026, Month: 1, Day: 1, Ranges: []TimeRange{{StartMin: 0, EndMin: 60}}}},
			Exclude:    []string{"holidays"},
		}},
		HostDependencies:    []HostDependency{{HostName: "gw-1", DependentHostName: "web-01", ExecutionFailureCriteria: []string{"d"}}},
		ServiceDependencies: []ServiceDependency{{HostName: "db", ServiceDescription: "PG", DependentHostName: "web-01", DependentServiceDescription: "HTTP", NotificationFailureCriteria: []string{"c"}}},
		HostEscalations:     []HostEscalation{{HostName: "web-01", Contacts: []string{"alice"}, ContactGroups: []string{"sre"}}},
		ServiceEscalations:  []ServiceEscalation{{HostName: "web-01", ServiceDescription: "HTTP", Contacts: []string{"alice"}}},
		ResultModulations:   []ResultModulation{{Name: "rm1", ExitCodesMatch: []int{2}}},
		MacroModulations:    []MacroModulation{{Name: "mm1", Macros: map[string]string{"_A": "1"}}},
		DiscoveryRules:      []DiscoveryRule{{Name: "dr1", MatchesPorts: []int{80}, AddHostGroups: []string{"web"}}},
		NotificationWays:    []NotificationWay{{Name: "nw1", HostNotificationOptions: []string{"d"}}},
		UserMacros:          map[string]string{"$USER1$": "builtin://"},
	}
	clonedSlice := origSlice.Clone()
	clonedSlice.Hosts[0].CustomVars["_ENV"] = "MUTATED"
	clonedSlice.Services[0].CustomVars["_PORT"] = "MUTATED"
	clonedSlice.Contacts[0].CustomVars["_K"] = "MUTATED"
	clonedSlice.ContactGroups[0].Members[0] = "MUTATED"
	clonedSlice.HostGroups[0].Members[0] = "MUTATED"
	clonedSlice.ServiceGroups[0].Members[0].Description = "MUTATED"
	clonedSlice.TimePeriods[0].Weekdays[time.Monday][0].EndMin = 10
	clonedSlice.TimePeriods[0].Exceptions[0].Ranges[0].EndMin = 10
	clonedSlice.TimePeriods[0].Exclude[0] = "MUTATED"
	clonedSlice.HostDependencies[0].ExecutionFailureCriteria[0] = "MUTATED"
	clonedSlice.ServiceDependencies[0].NotificationFailureCriteria[0] = "MUTATED"
	clonedSlice.HostEscalations[0].ContactGroups[0] = "MUTATED"
	clonedSlice.ServiceEscalations[0].Contacts[0] = "MUTATED"
	clonedSlice.ResultModulations[0].ExitCodesMatch[0] = 99
	clonedSlice.MacroModulations[0].Macros["_A"] = "MUTATED"
	clonedSlice.DiscoveryRules[0].MatchesPorts[0] = 9999
	clonedSlice.NotificationWays[0].HostNotificationOptions[0] = "MUTATED"
	clonedSlice.UserMacros["$USER1$"] = "MUTATED"

	if origSlice.Hosts[0].CustomVars["_ENV"] != "prod" ||
		origSlice.Services[0].CustomVars["_PORT"] != "443" ||
		origSlice.Contacts[0].CustomVars["_K"] != "V" ||
		origSlice.ContactGroups[0].Members[0] != "alice" ||
		origSlice.HostGroups[0].Members[0] != "web-01" ||
		origSlice.ServiceGroups[0].Members[0].Description != "HTTP" ||
		origSlice.TimePeriods[0].Weekdays[time.Monday][0].EndMin != 1440 ||
		origSlice.TimePeriods[0].Exceptions[0].Ranges[0].EndMin != 60 ||
		origSlice.TimePeriods[0].Exclude[0] != "holidays" ||
		origSlice.HostDependencies[0].ExecutionFailureCriteria[0] != "d" ||
		origSlice.ServiceDependencies[0].NotificationFailureCriteria[0] != "c" ||
		origSlice.HostEscalations[0].ContactGroups[0] != "sre" ||
		origSlice.ServiceEscalations[0].Contacts[0] != "alice" ||
		origSlice.ResultModulations[0].ExitCodesMatch[0] != 2 ||
		origSlice.MacroModulations[0].Macros["_A"] != "1" ||
		origSlice.DiscoveryRules[0].MatchesPorts[0] != 80 ||
		origSlice.NotificationWays[0].HostNotificationOptions[0] != "d" ||
		origSlice.UserMacros["$USER1$"] != "builtin://" {
		t.Fatal("RealmConfigSlice.Clone() shared mutable state with original")
	}
}

func TestSentinelErrors(t *testing.T) {
	sentinels := []error{ErrNotFound, ErrConflict, ErrValidation, ErrUnauthorized, ErrForbidden, ErrInvalidConfig}
	for i, a := range sentinels {
		if a == nil || a.Error() == "" {
			t.Fatalf("sentinel[%d] invalid", i)
		}
		for j, b := range sentinels {
			if i != j && errors.Is(a, b) {
				t.Fatalf("sentinel[%d] (%v) unexpectedly matches sentinel[%d] (%v)", i, a, j, b)
			}
		}
	}
}
