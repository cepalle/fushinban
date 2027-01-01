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
	for _, bad := range []string{
		"",
		"host:",
		"host:   ",
		"host:web-01/extra",
		"host:web\x00-01",
		"host:web\n01",
		"host:web\x7f01",
		"host:\xff",
		"service:web-01/",
		"service:web-01/   ",
		"service:/HTTP",
		"service: /HTTP",
		"service:web-01/HTTP\x00",
		"service:web\r-01/HTTP",
		"service:web-01/\xfe",
		"other:x",
	} {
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

func TestValidationIssueJSONRoundTrip(t *testing.T) {
	in := ValidationIssue{
		Severity: "error",
		Object:   "host:web-01",
		File:     "hosts.cfg",
		Line:     42,
		Message:  "unknown check_command",
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal ValidationIssue: %v", err)
	}
	var out ValidationIssue
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("Unmarshal ValidationIssue: %v", err)
	}
	if out != in {
		t.Fatalf("ValidationIssue mismatch: got %+v want %+v", out, in)
	}
}

func TestCloneHelpers_PreserveNilVsEmpty(t *testing.T) {
	if got := CloneStrings(nil); got != nil {
		t.Fatalf("CloneStrings(nil) = %#v, want nil", got)
	}
	emptyStr := []string{}
	if got := CloneStrings(emptyStr); got == nil || len(got) != 0 {
		t.Fatalf("CloneStrings([]string{}) = %#v, want non-nil empty slice", got)
	}

	if got := CloneInts(nil); got != nil {
		t.Fatalf("CloneInts(nil) = %#v, want nil", got)
	}
	emptyInt := []int{}
	if got := CloneInts(emptyInt); got == nil || len(got) != 0 {
		t.Fatalf("CloneInts([]int{}) = %#v, want non-nil empty slice", got)
	}

	if got := CloneStringMap(nil); got != nil {
		t.Fatalf("CloneStringMap(nil) = %#v, want nil", got)
	}
	emptyMap := map[string]string{}
	gotMap := CloneStringMap(emptyMap)
	if gotMap == nil || len(gotMap) != 0 {
		t.Fatalf("CloneStringMap(empty) = %#v, want non-nil empty map", gotMap)
	}
	gotMap["k"] = "v"
	if len(emptyMap) != 0 {
		t.Fatalf("CloneStringMap mutated source empty map: %+v", emptyMap)
	}

	if got := ClonePerfMetrics(nil); got != nil {
		t.Fatalf("ClonePerfMetrics(nil) = %#v, want nil", got)
	}
	emptyPerf := []PerfMetric{}
	if got := ClonePerfMetrics(emptyPerf); got == nil || len(got) != 0 {
		t.Fatalf("ClonePerfMetrics(empty) = %#v, want non-nil empty slice", got)
	}

	if got := CloneTimePtr(nil); got != nil {
		t.Fatalf("CloneTimePtr(nil) = %v, want nil", got)
	}
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	cpTime := CloneTimePtr(&now)
	if cpTime == nil || !cpTime.Equal(now) || cpTime == &now {
		t.Fatalf("CloneTimePtr failed: %v", cpTime)
	}
}

func TestDeepClone_RuntimeAndMetadataTypes(t *testing.T) {
	w := 10.0
	c := 20.0
	mn := 0.0
	mx := 100.0
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	cr := CheckResult{
		HostName: "web-01",
		Perfdata: []PerfMetric{{Label: "lat", Value: 5, Warn: &w, Crit: &c, Min: &mn, Max: &mx}},
	}
	crCopy := cr.Clone()
	*crCopy.Perfdata[0].Warn = 999
	if *cr.Perfdata[0].Warn != 10.0 {
		t.Fatal("CheckResult.Clone() aliased PerfMetric.Warn")
	}
	if got := (CheckResult{Perfdata: []PerfMetric{}}).Clone(); got.Perfdata == nil {
		t.Fatal("CheckResult.Clone() collapsed empty Perfdata to nil")
	}

	cmd := ExternalCommand{Kind: CmdScheduleDowntime, StartTime: &t0, EndTime: &t1}
	cmdCopy := cmd.Clone()
	*cmdCopy.StartTime = t1
	if !cmd.StartTime.Equal(t0) {
		t.Fatal("ExternalCommand.Clone() aliased StartTime")
	}

	pt := PerfdataPoint{Metric: "cpu", Value: 50, Warn: &w, Crit: &c, Min: &mn, Max: &mx}
	ptCopy := pt.Clone()
	*ptCopy.Crit = 888
	if *pt.Crit != 20.0 {
		t.Fatal("PerfdataPoint.Clone() aliased Crit")
	}

	batch := PerfdataBatchPayload{Points: []PerfdataPoint{pt}}
	batchCopy := batch.Clone()
	*batchCopy.Points[0].Min = 77
	if *batch.Points[0].Min != 0.0 {
		t.Fatal("PerfdataBatchPayload.Clone() aliased Points")
	}
	if got := (PerfdataBatchPayload{Points: []PerfdataPoint{}}).Clone(); got.Points == nil {
		t.Fatal("PerfdataBatchPayload.Clone() collapsed empty Points to nil")
	}

	brok := Brok{Seq: 1, Type: BrokHostStatus, Payload: json.RawMessage(`{"a":1}`)}
	brokCopy := brok.Clone()
	brokCopy.Payload[2] = 'z'
	if string(brok.Payload) != `{"a":1}` {
		t.Fatal("Brok.Clone() aliased Payload")
	}
	if got := (Brok{Payload: json.RawMessage{}}).Clone(); got.Payload == nil {
		t.Fatal("Brok.Clone() collapsed empty Payload to nil")
	}

	audit := AuditEntry{ID: 1, Details: json.RawMessage(`{"x":1}`)}
	auditCopy := audit.Clone()
	auditCopy.Details[2] = 'y'
	if string(audit.Details) != `{"x":1}` {
		t.Fatal("AuditEntry.Clone() aliased Details")
	}

	cfgSnap := ConfigSnapshot{ID: 1, RawSummary: json.RawMessage(`{"h":1}`)}
	cfgSnapCopy := cfgSnap.Clone()
	cfgSnapCopy.RawSummary[2] = 'q'
	if string(cfgSnap.RawSummary) != `{"h":1}` {
		t.Fatal("ConfigSnapshot.Clone() aliased RawSummary")
	}

	snap := RetentionSnapshot{
		SchedulerName:    "sched-1",
		Hosts:            []HostStatus{{Name: "web-01", HostGroups: []string{"web"}, CustomVars: map[string]string{"_A": "1"}, LastCheck: &t0}},
		Services:         []ServiceStatus{{HostName: "web-01", Description: "HTTP", ServiceGroups: []string{"http"}, CustomVars: map[string]string{"_B": "2"}}},
		HostLongSidecars: []LongOutputSidecar{{Mode: BrokLongOutputZstd, DictID: 1, SHA256: "abc", Blob: []byte{1, 2, 3}}},
		ServiceLongSidecars: []LongOutputSidecar{
			{Mode: BrokLongOutputZstd, DictID: 2, SHA256: "def", Blob: []byte{4, 5, 6}},
		},
		Downtimes:        []Downtime{{ID: "d1"}},
		Acknowledgements: []Acknowledgement{{ID: "a1", ExpiresAt: &t1}},
		Comments:         []Comment{{ID: "c1"}},
		ContactDowntimes: []ContactDowntime{{ID: "cd1"}},
	}
	snapCopy := snap.Clone()
	snapCopy.Hosts[0].HostGroups[0] = "MUT"
	snapCopy.Hosts[0].CustomVars["_A"] = "MUT"
	*snapCopy.Hosts[0].LastCheck = t1
	snapCopy.Services[0].ServiceGroups[0] = "MUT"
	snapCopy.Services[0].CustomVars["_B"] = "MUT"
	snapCopy.HostLongSidecars[0].Mode = "MUT"
	snapCopy.HostLongSidecars[0].Blob[0] = 99
	snapCopy.ServiceLongSidecars[0].Mode = "MUT"
	snapCopy.ServiceLongSidecars[0].Blob[0] = 88
	snapCopy.Downtimes[0].ID = "MUT"
	*snapCopy.Acknowledgements[0].ExpiresAt = t0
	snapCopy.Comments[0].ID = "MUT"
	snapCopy.ContactDowntimes[0].ID = "MUT"
	if snap.Hosts[0].HostGroups[0] != "web" || snap.Hosts[0].CustomVars["_A"] != "1" || !snap.Hosts[0].LastCheck.Equal(t0) ||
		snap.Services[0].ServiceGroups[0] != "http" || snap.Services[0].CustomVars["_B"] != "2" ||
		snap.HostLongSidecars[0].Mode != BrokLongOutputZstd || snap.HostLongSidecars[0].Blob[0] != 1 ||
		snap.ServiceLongSidecars[0].Mode != BrokLongOutputZstd || snap.ServiceLongSidecars[0].Blob[0] != 4 ||
		snap.Downtimes[0].ID != "d1" || !snap.Acknowledgements[0].ExpiresAt.Equal(t1) ||
		snap.Comments[0].ID != "c1" || snap.ContactDowntimes[0].ID != "cd1" {
		t.Fatal("InitialSyncPayload/RetentionSnapshot.Clone() aliased original data")
	}
	emptySnap := (InitialSyncPayload{
		Hosts:               []HostStatus{},
		Services:            []ServiceStatus{},
		HostLongSidecars:    []LongOutputSidecar{{Blob: []byte{}}},
		ServiceLongSidecars: []LongOutputSidecar{},
		Downtimes:           []Downtime{},
		Acknowledgements:    []Acknowledgement{},
		Comments:            []Comment{},
		ContactDowntimes:    []ContactDowntime{},
	}).Clone()
	if emptySnap.Hosts == nil || emptySnap.Services == nil || emptySnap.HostLongSidecars == nil ||
		emptySnap.HostLongSidecars[0].Blob == nil || emptySnap.ServiceLongSidecars == nil ||
		emptySnap.Downtimes == nil || emptySnap.Acknowledgements == nil ||
		emptySnap.Comments == nil || emptySnap.ContactDowntimes == nil {
		t.Fatal("InitialSyncPayload.Clone() collapsed empty non-nil slices to nil")
	}

	dhr := DiscoveryHostResult{
		Address:          "10.0.0.1",
		OpenPorts:        []int{22, 80},
		MatchedRules:     []string{"linux"},
		SuggestedGroups:  []string{"servers"},
		SuggestedService: []string{"ssh"},
	}
	dhrCopy := dhr.Clone()
	dhrCopy.OpenPorts[0] = 999
	dhrCopy.MatchedRules[0] = "MUT"
	dhrCopy.SuggestedGroups[0] = "MUT"
	dhrCopy.SuggestedService[0] = "MUT"
	if dhr.OpenPorts[0] != 22 || dhr.MatchedRules[0] != "linux" || dhr.SuggestedGroups[0] != "servers" || dhr.SuggestedService[0] != "ssh" {
		t.Fatal("DiscoveryHostResult.Clone() aliased original data")
	}

	dr := DiscoveryRun{ID: "run-1", Ports: []int{22}, Results: []DiscoveryHostResult{dhr}}
	drCopy := dr.Clone()
	drCopy.Ports[0] = 443
	drCopy.Results[0].MatchedRules[0] = "MUT"
	if dr.Ports[0] != 22 || dr.Results[0].MatchedRules[0] != "linux" {
		t.Fatal("DiscoveryRun.Clone() aliased original data")
	}

	pm := PackManifest{Name: "linux", Tags: []string{"os"}, Files: map[string]string{"a.cfg": "x"}}
	pmCopy := pm.Clone()
	pmCopy.Tags[0] = "MUT"
	pmCopy.Files["a.cfg"] = "MUT"
	if pm.Tags[0] != "os" || pm.Files["a.cfg"] != "x" {
		t.Fatal("PackManifest.Clone() aliased original data")
	}
	emptyPM := (PackManifest{Tags: []string{}, Files: map[string]string{}}).Clone()
	if emptyPM.Tags == nil || emptyPM.Files == nil {
		t.Fatal("PackManifest.Clone() collapsed empty non-nil Tags/Files to nil")
	}

	emptySlice := (RealmConfigSlice{
		Hosts:         []Host{},
		Services:      []Service{},
		ServiceGroups: []ServiceGroup{{Name: "sg", Members: []ServiceKey{}}},
		TimePeriods:   []TimePeriod{{Name: "tp", Weekdays: map[time.Weekday][]TimeRange{time.Monday: {}}, Exceptions: []DateException{}}},
		UserMacros:    map[string]string{},
	}).Clone()
	if emptySlice.Hosts == nil || emptySlice.Services == nil || emptySlice.ServiceGroups[0].Members == nil ||
		emptySlice.TimePeriods[0].Weekdays == nil || emptySlice.TimePeriods[0].Weekdays[time.Monday] == nil ||
		emptySlice.TimePeriods[0].Exceptions == nil || emptySlice.UserMacros == nil {
		t.Fatal("RealmConfigSlice.Clone() collapsed empty non-nil slices/maps to nil")
	}
}

func TestOptionAllowed(t *testing.T) {
	if !OptionAllowed(nil, "c") || !OptionAllowed([]string{}, "d") {
		t.Fatal("empty opts should allow")
	}
	if OptionAllowed([]string{"n"}, "c") || OptionAllowed([]string{"none"}, "r") || OptionAllowed([]string{" NONE "}, "d") {
		t.Fatal("n/none should deny")
	}
	if !OptionAllowed([]string{"a"}, "w") || !OptionAllowed([]string{"ALL"}, "u") || !OptionAllowed([]string{" all "}, "d") {
		t.Fatal("a/all should allow")
	}
	if !OptionAllowed([]string{"w", "c"}, "C") || OptionAllowed([]string{"w", "c"}, "u") {
		t.Fatal("explicit code matching failed")
	}
	if OptionAllowed([]string{"w", "n"}, "w") || OptionAllowed([]string{"a", "none"}, "c") {
		t.Fatal("n/none anywhere in opts must deny all")
	}
	// Non-ASCII-letter single-byte characters must not collide via bitmask lowercasing.
	if OptionAllowed([]string{"@"}, "`") {
		t.Fatal("expected exact ASCII letter case folding without symbol collision")
	}
}

var reflectTimeType = reflect.TypeFor[time.Time]()

func populateReflectValue(v reflect.Value) {
	if !v.CanSet() {
		return
	}
	if v.Type() == reflectTimeType {
		v.Set(reflect.ValueOf(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(9)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(3.5)
	case reflect.String:
		v.SetString("val")
	case reflect.Pointer:
		elem := reflect.New(v.Type().Elem())
		populateReflectValue(elem.Elem())
		v.Set(elem)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		populateReflectValue(s.Index(0))
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMapWithSize(v.Type(), 1)
		k := reflect.New(v.Type().Key()).Elem()
		populateReflectValue(k)
		val := reflect.New(v.Type().Elem()).Elem()
		populateReflectValue(val)
		m.SetMapIndex(k, val)
		v.Set(m)
	case reflect.Struct:
		t := v.Type()
		for i := range v.NumField() {
			if t.Field(i).IsExported() {
				populateReflectValue(v.Field(i))
			}
		}
	}
}

func assertDeepCloneDistinct(t *testing.T, path string, orig, cloned reflect.Value) {
	t.Helper()
	if orig.Type() == reflectTimeType {
		return
	}
	switch orig.Kind() {
	case reflect.Pointer:
		if orig.IsNil() || cloned.IsNil() {
			if orig.IsNil() != cloned.IsNil() {
				t.Errorf("%s: nil mismatch (orig=%v cloned=%v)", path, orig.IsNil(), cloned.IsNil())
			}
			return
		}
		if orig.Pointer() == cloned.Pointer() {
			t.Errorf("%s: pointer aliased after Clone() (%#x)", path, orig.Pointer())
		}
		assertDeepCloneDistinct(t, "*"+path, orig.Elem(), cloned.Elem())
	case reflect.Slice:
		if orig.IsNil() != cloned.IsNil() {
			t.Errorf("%s: slice nil mismatch (orig=%v cloned=%v)", path, orig.IsNil(), cloned.IsNil())
			return
		}
		if orig.Len() != cloned.Len() {
			t.Errorf("%s: slice len mismatch (%d vs %d)", path, orig.Len(), cloned.Len())
			return
		}
		if orig.Len() > 0 {
			if orig.Pointer() == cloned.Pointer() {
				t.Errorf("%s: slice backing array aliased after Clone() (%#x)", path, orig.Pointer())
			}
			for i := range orig.Len() {
				assertDeepCloneDistinct(t, path+"[0]", orig.Index(i), cloned.Index(i))
			}
		}
	case reflect.Map:
		if orig.IsNil() != cloned.IsNil() {
			t.Errorf("%s: map nil mismatch (orig=%v cloned=%v)", path, orig.IsNil(), cloned.IsNil())
			return
		}
		if !orig.IsNil() {
			if orig.Pointer() == cloned.Pointer() {
				t.Errorf("%s: map header aliased after Clone() (%#x)", path, orig.Pointer())
			}
			iter := orig.MapRange()
			for iter.Next() {
				cv := cloned.MapIndex(iter.Key())
				if !cv.IsValid() {
					t.Errorf("%s: missing map key %v in clone", path, iter.Key())
					continue
				}
				assertDeepCloneDistinct(t, path+"[k]", iter.Value(), cv)
			}
		}
	case reflect.Struct:
		typ := orig.Type()
		for i := range orig.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			assertDeepCloneDistinct(t, path+"."+f.Name, orig.Field(i), cloned.Field(i))
		}
	}
}

// TestClone_ReflectionCompleteness ensures every exported slice, map, and pointer
// field on key domain DTOs is deep-cloned so future struct additions cannot drift.
func TestClone_ReflectionCompleteness(t *testing.T) {
	check := func(name string, orig, cloned any) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			if !reflect.DeepEqual(orig, cloned) {
				t.Fatalf("Clone() value mismatch:\n orig:   %#v\n cloned: %#v", orig, cloned)
			}
			assertDeepCloneDistinct(t, name, reflect.ValueOf(orig), reflect.ValueOf(cloned))
		})
	}

	var initSync InitialSyncPayload
	populateReflectValue(reflect.ValueOf(&initSync).Elem())
	check("InitialSyncPayload", initSync, initSync.Clone())

	var hostSt HostStatus
	populateReflectValue(reflect.ValueOf(&hostSt).Elem())
	check("HostStatus", &hostSt, hostSt.Clone())

	var svcSt ServiceStatus
	populateReflectValue(reflect.ValueOf(&svcSt).Elem())
	check("ServiceStatus", &svcSt, svcSt.Clone())

	var sidecar LongOutputSidecar
	populateReflectValue(reflect.ValueOf(&sidecar).Elem())
	check("LongOutputSidecar", sidecar, sidecar.Clone())

	var brok Brok
	populateReflectValue(reflect.ValueOf(&brok).Elem())
	check("Brok", brok, brok.Clone())

	var extCmd ExternalCommand
	populateReflectValue(reflect.ValueOf(&extCmd).Elem())
	check("ExternalCommand", extCmd, extCmd.Clone())

	var chkRes CheckResult
	populateReflectValue(reflect.ValueOf(&chkRes).Elem())
	check("CheckResult", chkRes, chkRes.Clone())

	var slice RealmConfigSlice
	populateReflectValue(reflect.ValueOf(&slice).Elem())
	check("RealmConfigSlice", slice, slice.Clone())

	var host Host
	populateReflectValue(reflect.ValueOf(&host).Elem())
	check("Host", host, host.Clone())

	var svc Service
	populateReflectValue(reflect.ValueOf(&svc).Elem())
	check("Service", svc, svc.Clone())

	var chkReq CheckRequest
	populateReflectValue(reflect.ValueOf(&chkReq).Elem())
	check("CheckRequest", chkReq, chkReq.Clone())

	var notifReq NotificationRequest
	populateReflectValue(reflect.ValueOf(&notifReq).Elem())
	check("NotificationRequest", notifReq, notifReq.Clone())

	var outbox OutboxEntry
	populateReflectValue(reflect.ValueOf(&outbox).Elem())
	check("OutboxEntry", outbox, outbox.Clone())

	var objOpts ObjectOptions
	populateReflectValue(reflect.ValueOf(&objOpts).Elem())
	check("ObjectOptions", objOpts, objOpts.Clone())
}

func TestClone_EnvMapIsolation(t *testing.T) {
	cr := CheckRequest{
		ID:          "chk-1",
		CommandArgs: []string{"check_http", "-H", "web-1"},
		Env:         map[string]string{"NAGIOS_HOSTNAME": "web-1"},
	}
	crClone := cr.Clone()
	crClone.Env["NAGIOS_HOSTNAME"] = "mutated"
	crClone.Env["EXTRA"] = "injected"
	if cr.Env["NAGIOS_HOSTNAME"] != "web-1" || len(cr.Env) != 1 {
		t.Fatalf("CheckRequest.Clone mutated original Env: %+v", cr.Env)
	}

	nr := NotificationRequest{
		ID:          "notif-1",
		CommandArgs: []string{"notify_smtp"},
		Env:         map[string]string{"NAGIOS_CONTACTNAME": "alice"},
	}
	nrClone := nr.Clone()
	nrClone.Env["NAGIOS_CONTACTNAME"] = "mutated"
	nrClone.Env["EXTRA"] = "injected"
	if nr.Env["NAGIOS_CONTACTNAME"] != "alice" || len(nr.Env) != 1 {
		t.Fatalf("NotificationRequest.Clone mutated original Env: %+v", nr.Env)
	}

	oe := OutboxEntry{
		ID:      "ob-1",
		Request: nr,
	}
	oeClone := oe.Clone()
	oeClone.Request.Env["NAGIOS_CONTACTNAME"] = "mutated"
	oeClone.Request.Env["EXTRA"] = "injected"
	if oe.Request.Env["NAGIOS_CONTACTNAME"] != "alice" || len(oe.Request.Env) != 1 {
		t.Fatalf("OutboxEntry.Clone mutated original Request.Env: %+v", oe.Request.Env)
	}
}
