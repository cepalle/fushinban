// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// fillStatus gives every field of a status a value of its own, so that a field a backend
// forgets shows up. It fails on a field of a kind it does not know.
func fillStatus(t *testing.T, status any) {
	t.Helper()
	base := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	v := reflect.ValueOf(status).Elem()
	for i := range v.NumField() {
		f, name := v.Field(i), v.Type().Field(i).Name
		switch f.Interface().(type) {
		case time.Time:
			f.Set(reflect.ValueOf(base.Add(time.Duration(i) * time.Minute)))
			continue
		case *time.Time:
			at := base.Add(time.Duration(i) * time.Minute)
			f.Set(reflect.ValueOf(&at))
			continue
		case []domain.PerfMetric:
			warn := 80.5
			f.Set(reflect.ValueOf([]domain.PerfMetric{{Label: "load", Value: 1.5, UOM: "%", Warn: &warn, WarnRaw: "80.5"}}))
			continue
		default:
		}
		switch f.Kind() {
		case reflect.String:
			f.SetString("value of " + name)
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int, reflect.Int8, reflect.Int64:
			f.SetInt(1)
		case reflect.Uint64:
			f.SetUint(uint64(1000 + i))
		case reflect.Float64:
			f.SetFloat(float64(i) + 0.25)
		case reflect.Slice:
			if f.Type().Elem().Kind() == reflect.Int {
				f.Set(reflect.ValueOf([]int{0, 1, 2}))
			} else {
				f.Set(reflect.ValueOf([]string{name + "-a", name + "-b"}))
			}
		case reflect.Array:
			f.Set(reflect.ValueOf(domain.StateTimes{11, 12, 13, 14}))
		case reflect.Map:
			f.Set(reflect.ValueOf(map[string]string{"_KEY": name}))
		default:
			t.Fatalf("fillStatus: field %s of kind %s needs a sample value", name, f.Kind())
		}
	}
}

// sameFields reports every field that differs, comparing times as instants.
func sameFields(t *testing.T, got, want any) {
	t.Helper()
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := range w.NumField() {
		a, b := g.Field(i).Interface(), w.Field(i).Interface()
		switch wantAt := b.(type) {
		case time.Time:
			if a.(time.Time).Equal(wantAt) {
				continue
			}
		case *time.Time:
			if gotAt := a.(*time.Time); gotAt == wantAt || (gotAt != nil && wantAt != nil && gotAt.Equal(*wantAt)) {
				continue
			}
		default:
			if reflect.DeepEqual(a, b) {
				continue
			}
		}
		t.Errorf("%s.%s: stored %+v, read back %+v", w.Type().Name(), w.Type().Field(i).Name, b, a)
	}
}

// testStatusRoundTrip checks that no field of a status is lost, whichever way it is written
// and read.
func testStatusRoundTrip(t *testing.T, st FullStore) {
	ctx := context.Background()
	var h domain.HostStatus
	var svc domain.ServiceStatus
	fillStatus(t, &h)
	fillStatus(t, &svc)
	svc.HostName = h.Name

	check := func(how string) {
		t.Helper()
		gotHost, err := st.GetHost(ctx, h.Name)
		if err != nil {
			t.Fatalf("%s: GetHost: %v", how, err)
		}
		sameFields(t, *gotHost, h)
		gotSvc, err := st.GetService(ctx, svc.HostName, svc.Description)
		if err != nil {
			t.Fatalf("%s: GetService: %v", how, err)
		}
		sameFields(t, *gotSvc, svc)
		snap, err := st.LoadRetention(ctx, []string{h.Name})
		if err != nil || len(snap.Hosts) != 1 || len(snap.Services) != 1 {
			t.Fatalf("%s: LoadRetention: %+v, %v", how, snap, err)
		}
		sameFields(t, snap.Hosts[0], h)
		sameFields(t, snap.Services[0], svc)
	}

	if err := st.UpsertHostStatus(ctx, h); err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}
	if err := st.UpsertServiceStatus(ctx, svc); err != nil {
		t.Fatalf("UpsertServiceStatus: %v", err)
	}
	check("direct write")

	// A tick refreshes the runtime columns of a known object.
	h.EventID, h.LastEventID, h.AckAuthor, h.ModifiedAttributes = 7001, 7000, "someone else", 12
	svc.ProblemID, svc.LastProblemID, svc.AckType, svc.LastState = 8001, 8000, 2, domain.ServiceUnknown
	hb, _ := json.Marshal(h)   //nolint:errcheck // plain struct
	sb, _ := json.Marshal(svc) //nolint:errcheck // plain struct
	if err := st.ApplyBroksBatchWithCursor(ctx, h.SchedulerName, 1, []domain.Brok{
		{Type: domain.BrokHostStatus, Payload: hb, Seq: 1, Source: h.SchedulerName},
		{Type: domain.BrokServiceStatus, Payload: sb, Seq: 2, Source: h.SchedulerName},
	}, 2); err != nil {
		t.Fatalf("ApplyBroksBatchWithCursor: %v", err)
	}
	check("tick")

	h.DisplayName, h.LastState = "renamed", domain.HostUnreachable
	if err := st.SyncSchedulerStateFenced(ctx, h.SchedulerName, 2, []domain.HostStatus{h}, []domain.ServiceStatus{svc}); err != nil {
		t.Fatalf("SyncSchedulerStateFenced: %v", err)
	}
	check("synchronization")
}

func downtimeIDs(list []domain.Downtime) []string {
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	slices.Sort(ids)
	return ids
}

func testFlexibleDowntimes(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }

	running := domain.Downtime{
		ID: "flex-running", ObjectType: domain.ObjectHost, HostName: "h1", Author: "ops", Comment: "patching",
		StartTime: now.Add(-3 * time.Hour), EndTime: now.Add(-time.Hour), Duration: 4 * time.Hour, StartedAt: ago(2 * time.Hour),
		TriggerID: 42, TriggeredBy: "parent", Propagated: true, Active: true, CreatedAt: now.Add(-4 * time.Hour),
	}
	list := []domain.Downtime{
		running,
		// Never started, and its window is closed.
		{ID: "flex-missed", HostName: "h1", ObjectType: domain.ObjectHost, StartTime: now.Add(-3 * time.Hour), EndTime: now.Add(-time.Hour), Duration: 4 * time.Hour},
		// Started and finished although its window is still open.
		{ID: "flex-done", HostName: "h1", ObjectType: domain.ObjectHost, StartTime: now.Add(-3 * time.Hour), EndTime: now.Add(time.Hour), Duration: time.Minute, StartedAt: ago(time.Hour)},
		{ID: "flex-waiting", HostName: "h1", ObjectType: domain.ObjectHost, StartTime: now.Add(-3 * time.Hour), EndTime: now.Add(time.Hour), Duration: time.Minute},
		{ID: "fixed", HostName: "h1", ObjectType: domain.ObjectHost, StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Fixed: true},
	}
	want := []string{"fixed", "flex-running", "flex-waiting"}
	for _, d := range list {
		if err := st.UpsertDowntime(ctx, d); err != nil {
			t.Fatalf("UpsertDowntime(%s): %v", d.ID, err)
		}
	}
	got, err := st.ListDowntimes(ctx, "h1", "", true)
	if err != nil || !slices.Equal(downtimeIDs(got), want) {
		t.Fatalf("downtimes in force: got %v (%v), want %v", downtimeIDs(got), err, want)
	}
	for _, hosts := range [][]string{nil, {"h1"}} {
		snap, err := st.LoadRetention(ctx, hosts)
		if err != nil || !slices.Equal(downtimeIDs(snap.Downtimes), want) {
			t.Fatalf("LoadRetention(%v): got %v (%v), want %v", hosts, downtimeIDs(snap.Downtimes), err, want)
		}
		for _, d := range snap.Downtimes {
			if d.ID == running.ID {
				sameFields(t, d, running)
			}
		}
	}

	// A Scheduler older than flexible downtimes sends neither "fixed" nor "duration".
	if err := st.ApplyBrok(ctx, domain.Brok{Type: domain.BrokDowntime, Payload: json.RawMessage(
		`{"id":"legacy","object_type":"host","host_name":"h2","start_time":"2026-01-01T00:00:00Z","end_time":"2999-01-01T00:00:00Z"}`)}); err != nil {
		t.Fatalf("legacy downtime: %v", err)
	}
	if got, err := st.ListDowntimes(ctx, "h2", "", true); err != nil || len(got) != 1 || !got[0].Fixed || got[0].CreatedAt.IsZero() {
		t.Fatalf("legacy downtime: got %+v, %v", got, err)
	}
}

func testRuntimeOverrides(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	apply := func(o domain.RuntimeOverride) {
		t.Helper()
		payload, _ := json.Marshal(o) //nolint:errcheck // plain struct
		if err := st.ApplyBrok(ctx, domain.Brok{Type: domain.BrokRuntimeOverride, Payload: payload}); err != nil {
			t.Fatalf("apply %+v: %v", o, err)
		}
	}
	values := func(list []domain.RuntimeOverride) []string {
		out := make([]string, len(list))
		for i, o := range list {
			out[i] = string(o.Scope) + "|" + o.HostName + "|" + o.ServiceDesc + "|" + o.ContactName + "|" + string(o.Attribute) + "=" + o.Value
		}
		slices.Sort(out)
		return out
	}
	hydrate := func(hosts ...string) []string {
		t.Helper()
		snap, err := st.LoadRetention(ctx, hosts)
		if err != nil {
			t.Fatalf("LoadRetention(%v): %v", hosts, err)
		}
		return values(snap.Overrides)
	}

	program := domain.RuntimeOverride{Scope: domain.ScopeProgram, Attribute: domain.AttrNotifications, Value: "0", Author: "ops", UpdatedAt: now}
	contact := domain.RuntimeOverride{Scope: domain.ScopeContact, ContactName: "alice", Attribute: domain.AttrHostNotifications, Value: "0", UpdatedAt: now}
	host := domain.RuntimeOverride{HostName: "h1", Attribute: domain.AttrCheckInterval, Value: "60", UpdatedAt: now}
	service := domain.RuntimeOverride{HostName: "h2", ServiceDesc: "cpu", Attribute: domain.AttrMaxCheckAttempts, Value: "7", UpdatedAt: now}
	for _, o := range []domain.RuntimeOverride{program, contact, host, service} {
		apply(o)
	}
	shared := []string{"contact|||alice|host_notifications_enabled=0", "program||||enable_notifications=0"}
	if got, want := hydrate("h1"), append([]string{"|h1|||check_interval=60"}, shared...); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("overrides given to the Scheduler of h1: got %v, want %v", got, want)
	}
	if got := hydrate(); len(got) != 4 {
		t.Fatalf("overrides given to a Scheduler of every host: got %v", got)
	}

	list, err := st.ListProgramOverrides(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListProgramOverrides: %+v, %v", list, err)
	}
	sameFields(t, list[0], program)

	if list, err = st.ListObjectOverrides(ctx, []string{"h2", "h3"}); err != nil || len(list) != 1 {
		t.Fatalf("ListObjectOverrides: %+v, %v", list, err)
	}
	sameFields(t, list[0], service)
	if list, err = st.ListObjectOverrides(ctx, nil); err != nil || len(list) != 0 {
		t.Fatalf("ListObjectOverrides of no host: %+v, %v", list, err)
	}

	// A late copy never wins over a newer one, and an override taken back stays so.
	older := program
	older.Value, older.UpdatedAt = "1", now.Add(-time.Minute)
	if err := st.UpsertRuntimeOverride(ctx, older); err != nil {
		t.Fatalf("UpsertRuntimeOverride: %v", err)
	}
	if list, err = st.ListProgramOverrides(ctx); err != nil || len(list) != 1 || list[0].Value != "0" {
		t.Fatalf("an older copy replaced the override: %+v, %v", list, err)
	}
	gone := program
	gone.Removed, gone.UpdatedAt = true, now.Add(time.Minute)
	apply(gone)
	apply(program)
	if list, err = st.ListProgramOverrides(ctx); err != nil || len(list) != 0 {
		t.Fatalf("an override taken back came back: %+v, %v", list, err)
	}

	// An initial sync carries the overrides of its Scheduler, in one piece with its statuses.
	changed := host
	changed.Value, changed.UpdatedAt = "90", now.Add(time.Minute)
	sync, _ := json.Marshal(domain.InitialSyncPayload{ //nolint:errcheck // plain struct
		SchedulerName: "sched-1", Hosts: []domain.HostStatus{{Name: "h1", UpdatedAt: now}}, Overrides: []domain.RuntimeOverride{changed},
	})
	if err := st.ApplyBroksBatchWithCursor(ctx, "sched-1", 1, []domain.Brok{{Type: domain.BrokInitialSync, Payload: sync, Seq: 1, Source: "sched-1"}}, 1); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if got := hydrate("h1"); !slices.Contains(got, "|h1|||check_interval=90") {
		t.Fatalf("override of an initial sync: got %v", got)
	}

	for _, invalid := range []domain.RuntimeOverride{
		{HostName: "h1", Value: "1"},
		{Attribute: domain.AttrObsess, Value: "1"},
		{Scope: domain.ScopeContact, Attribute: domain.AttrHostNotifications},
	} {
		if err := st.UpsertRuntimeOverride(ctx, invalid); !errors.Is(err, store.ErrValidation) {
			t.Errorf("UpsertRuntimeOverride(%+v): got %v, want ErrValidation", invalid, err)
		}
	}
}

func testRuntimeOverridePruning(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.AddDate(0, 0, -400)
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{Name: "kept", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, o := range []domain.RuntimeOverride{
		{Scope: domain.ScopeProgram, Attribute: domain.AttrNotifications, Value: "0", UpdatedAt: old},
		{HostName: "kept", Attribute: domain.AttrObsess, Value: "0", UpdatedAt: old},
		{HostName: "gone", Attribute: domain.AttrObsess, Value: "0", UpdatedAt: old},
		{HostName: "gone-today", Attribute: domain.AttrObsess, Value: "0", UpdatedAt: now},
		{HostName: "kept", Attribute: domain.AttrCheckPeriod, Removed: true, UpdatedAt: old},
	} {
		if err := st.UpsertRuntimeOverride(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy()); err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}
	// An override in force never expires: only those that no longer serve are dropped. A
	// tombstone is gone when an older copy can be written again.
	if err := st.UpsertRuntimeOverride(ctx, domain.RuntimeOverride{HostName: "kept", Attribute: domain.AttrCheckPeriod, Value: "24x7", UpdatedAt: old.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	snap, err := st.LoadRetention(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(snap.Overrides))
	for _, o := range snap.Overrides {
		got = append(got, o.HostName+":"+string(o.Attribute))
	}
	slices.Sort(got)
	if want := []string{":enable_notifications", "gone-today:obsess", "kept:check_period", "kept:obsess"}; !slices.Equal(got, want) {
		t.Fatalf("overrides after maintenance: got %v, want %v", got, want)
	}
}

func testVisibilityFilters(t *testing.T, st FullStore) {
	ctx := context.Background()
	u, err := st.CreateUser(ctx, store.User{Username: "tenant-alice", PasswordHash: "hash", Role: "viewer", ContactName: " alice "})
	if err != nil || u.ContactName != "alice" {
		t.Fatalf("CreateUser: %+v, %v", u, err)
	}
	if u, err = st.SetUserContactName(ctx, u.ID, "team-web"); err != nil || u.ContactName != "team-web" {
		t.Fatalf("SetUserContactName: %+v, %v", u, err)
	}
	if u, err = st.GetUserByUsername(ctx, "tenant-alice"); err != nil || u.ContactName != "team-web" {
		t.Fatalf("GetUserByUsername: %+v, %v", u, err)
	}
	if _, err := st.SetUserContactName(ctx, u.ID+1000, "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SetUserContactName of nobody: got %v, want ErrNotFound", err)
	}

	for _, name := range []string{"web-1", "db-1"} {
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	pg := domain.ServiceKey{HostName: "db-1", Description: "PG"}
	for _, k := range []domain.ServiceKey{{HostName: "web-1", Description: "HTTP"}, pg, {HostName: "db-1", Description: "Disk"}} {
		if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: k.HostName, Description: k.Description}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		allowed []string
		want    int
	}{{"unrestricted", nil, 2}, {"nothing", []string{}, 0}, {"one host", []string{"web-1"}, 1}} {
		f := store.HostFilter{AllowedHosts: tc.allowed}
		list, err := st.ListHosts(ctx, f)
		_, total, errPage := st.ListHostsPage(ctx, f)
		keyset, _, _, errKeyset := st.ListHostsKeyset(ctx, f)
		if err := errors.Join(err, errPage, errKeyset); err != nil || len(list) != tc.want || total != tc.want || len(keyset) != tc.want {
			t.Errorf("hosts, %s: got %d, %d, %d (%v), want %d", tc.name, len(list), total, len(keyset), err, tc.want)
		}
	}
	for _, tc := range []struct {
		name     string
		hosts    []string
		services []domain.ServiceKey
		want     int
	}{
		{"unrestricted", nil, nil, 3},
		{"nothing", []string{}, []domain.ServiceKey{}, 0},
		{"a host and a service", []string{"web-1"}, []domain.ServiceKey{pg}, 2},
		{"a service", nil, []domain.ServiceKey{pg}, 1},
	} {
		f := store.ServiceFilter{AllowedHosts: tc.hosts, AllowedServices: tc.services}
		list, err := st.ListServices(ctx, f)
		_, total, errPage := st.ListServicesPage(ctx, f)
		keyset, _, _, errKeyset := st.ListServicesKeyset(ctx, f)
		if err := errors.Join(err, errPage, errKeyset); err != nil || len(list) != tc.want || total != tc.want || len(keyset) != tc.want {
			t.Errorf("services, %s: got %d, %d, %d (%v), want %d", tc.name, len(list), total, len(keyset), err, tc.want)
		}
	}

	testScopedOperationalLists(t, st)
}

// testScopedOperationalLists verifies contact-scope pushdown on ListDowntimesFiltered,
// ListCommentsFiltered, and ListAcknowledgementsFiltered, including proving that Limit is
// applied AFTER visibility filtering so scoped tenants are never truncated behind other tenants.
func testScopedOperationalLists(t *testing.T, st FullStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	pg := domain.ServiceKey{HostName: "db-1", Description: "PG"}

	// Seed older entries for tenant A (web-1 host, web-1/HTTP service, db-1/PG service)
	// and newer entries for tenant B (db-1 host, db-1/Disk service, tenant-b hosts) so
	// an unfiltered LIMIT 3 would return only tenant B and silently drop tenant A.
	dts := []domain.Downtime{
		{ID: "scope-dt-a-host", ObjectType: domain.ObjectHost, HostName: "web-1", Author: "alice", StartTime: now.Add(-10 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
		{ID: "scope-dt-a-svc", ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", Author: "alice", StartTime: now.Add(-9 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
		{ID: "scope-dt-a-pg", ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "PG", Author: "alice", StartTime: now.Add(-8 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
		{ID: "scope-dt-b-host", ObjectType: domain.ObjectHost, HostName: "db-1", Author: "bob", StartTime: now.Add(-4 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
		{ID: "scope-dt-b-disk", ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "Disk", Author: "bob", StartTime: now.Add(-3 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
		{ID: "scope-dt-b-1", ObjectType: domain.ObjectHost, HostName: "other-1", Author: "bob", StartTime: now.Add(-2 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
		{ID: "scope-dt-b-2", ObjectType: domain.ObjectHost, HostName: "other-2", Author: "bob", StartTime: now.Add(-1 * time.Minute), EndTime: now.Add(time.Hour), Fixed: true},
	}
	for _, d := range dts {
		if err := st.UpsertDowntime(ctx, d); err != nil {
			t.Fatalf("UpsertDowntime(%s): %v", d.ID, err)
		}
	}

	cmts := []domain.Comment{
		{ID: "scope-c-a-host", ObjectType: domain.ObjectHost, HostName: "web-1", Author: "alice", Content: "a1", CreatedAt: now.Add(-10 * time.Minute)},
		{ID: "scope-c-a-svc", ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", Author: "alice", Content: "a2", CreatedAt: now.Add(-9 * time.Minute)},
		{ID: "scope-c-a-pg", ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "PG", Author: "alice", Content: "a3", CreatedAt: now.Add(-8 * time.Minute)},
		{ID: "scope-c-b-host", ObjectType: domain.ObjectHost, HostName: "db-1", Author: "bob", Content: "b1", CreatedAt: now.Add(-4 * time.Minute)},
		{ID: "scope-c-b-disk", ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "Disk", Author: "bob", Content: "b2", CreatedAt: now.Add(-3 * time.Minute)},
		{ID: "scope-c-b-1", ObjectType: domain.ObjectHost, HostName: "other-1", Author: "bob", Content: "b3", CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "scope-c-b-2", ObjectType: domain.ObjectHost, HostName: "other-2", Author: "bob", Content: "b4", CreatedAt: now.Add(-1 * time.Minute)},
	}
	for _, c := range cmts {
		if err := st.UpsertComment(ctx, c); err != nil {
			t.Fatalf("UpsertComment(%s): %v", c.ID, err)
		}
	}

	acks := []domain.Acknowledgement{
		{ID: "scope-ack-a-host", ObjectType: domain.ObjectHost, HostName: "web-1", Author: "alice", Comment: "a1", Active: true, CreatedAt: now.Add(-10 * time.Minute)},
		{ID: "scope-ack-a-svc", ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", Author: "alice", Comment: "a2", Active: true, CreatedAt: now.Add(-9 * time.Minute)},
		{ID: "scope-ack-a-pg", ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "PG", Author: "alice", Comment: "a3", Active: true, CreatedAt: now.Add(-8 * time.Minute)},
		{ID: "scope-ack-b-host", ObjectType: domain.ObjectHost, HostName: "db-1", Author: "bob", Comment: "b1", Active: true, CreatedAt: now.Add(-4 * time.Minute)},
		{ID: "scope-ack-b-disk", ObjectType: domain.ObjectService, HostName: "db-1", ServiceDesc: "Disk", Author: "bob", Comment: "b2", Active: true, CreatedAt: now.Add(-3 * time.Minute)},
		{ID: "scope-ack-b-1", ObjectType: domain.ObjectHost, HostName: "other-1", Author: "bob", Comment: "b3", Active: true, CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "scope-ack-b-2", ObjectType: domain.ObjectHost, HostName: "other-2", Author: "bob", Comment: "b4", Active: true, CreatedAt: now.Add(-1 * time.Minute)},
	}
	for _, a := range acks {
		if err := st.UpsertAcknowledgement(ctx, a); err != nil {
			t.Fatalf("UpsertAcknowledgement(%s): %v", a.ID, err)
		}
	}

	// Empty restricted scope returns 0 rows.
	if got, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{}}); err != nil || len(got) != 0 {
		t.Errorf("downtimes empty scope: got %d (%v), want 0", len(got), err)
	}
	if got, err := st.ListCommentsFiltered(ctx, store.CommentFilter{AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{}}); err != nil || len(got) != 0 {
		t.Errorf("comments empty scope: got %d (%v), want 0", len(got), err)
	}
	if got, err := st.ListAcknowledgementsFiltered(ctx, store.AckFilter{ActiveOnly: true, AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{}}); err != nil || len(got) != 0 {
		t.Errorf("acks empty scope: got %d (%v), want 0", len(got), err)
	}

	// Service-only scope returns ONLY db-1/PG (never db-1 host or db-1/Disk) even under tight Limit=3.
	if got, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{ActiveOnly: true, AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{pg}, Limit: 3}); err != nil || !slices.Equal(downtimeIDs(got), []string{"scope-dt-a-pg"}) {
		t.Errorf("downtimes service-only scope: got %v (%v), want [scope-dt-a-pg]", downtimeIDs(got), err)
	}
	if got, err := st.ListCommentsFiltered(ctx, store.CommentFilter{AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{pg}, Limit: 3}); err != nil || len(got) != 1 || got[0].ID != "scope-c-a-pg" {
		t.Errorf("comments service-only scope: got %+v (%v), want [scope-c-a-pg]", got, err)
	}
	if got, err := st.ListAcknowledgementsFiltered(ctx, store.AckFilter{ActiveOnly: true, AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{pg}, Limit: 3}); err != nil || len(got) != 1 || got[0].ID != "scope-ack-a-pg" {
		t.Errorf("acks service-only scope: got %+v (%v), want [scope-ack-a-pg]", got, err)
	}

	// Host + service scope under tight Limit=3 MUST return all 3 older tenant-A rows instead of truncating behind tenant B!
	wantDT := []string{"scope-dt-a-host", "scope-dt-a-pg", "scope-dt-a-svc"}
	if got, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{ActiveOnly: true, AllowedHosts: []string{"web-1"}, AllowedServices: []domain.ServiceKey{pg}, Limit: 3}); err != nil || !slices.Equal(downtimeIDs(got), wantDT) {
		t.Errorf("downtimes scoped anti-truncation: got %v (%v), want %v", downtimeIDs(got), err, wantDT)
	}
	gotCmts, err := st.ListCommentsFiltered(ctx, store.CommentFilter{AllowedHosts: []string{"web-1"}, AllowedServices: []domain.ServiceKey{pg}, Limit: 3})
	if err != nil {
		t.Fatalf("ListCommentsFiltered: %v", err)
	}
	cmtIDs := make([]string, len(gotCmts))
	for i := range gotCmts {
		cmtIDs[i] = gotCmts[i].ID
	}
	slices.Sort(cmtIDs)
	if want := []string{"scope-c-a-host", "scope-c-a-pg", "scope-c-a-svc"}; !slices.Equal(cmtIDs, want) {
		t.Errorf("comments scoped anti-truncation: got %v, want %v", cmtIDs, want)
	}
	gotAcks, err := st.ListAcknowledgementsFiltered(ctx, store.AckFilter{ActiveOnly: true, AllowedHosts: []string{"web-1"}, AllowedServices: []domain.ServiceKey{pg}, Limit: 3})
	if err != nil {
		t.Fatalf("ListAcknowledgementsFiltered: %v", err)
	}
	ackIDs := make([]string, len(gotAcks))
	for i := range gotAcks {
		ackIDs[i] = gotAcks[i].ID
	}
	slices.Sort(ackIDs)
	if want := []string{"scope-ack-a-host", "scope-ack-a-pg", "scope-ack-a-svc"}; !slices.Equal(ackIDs, want) {
		t.Errorf("acks scoped anti-truncation: got %v, want %v", ackIDs, want)
	}

	// Verify StorageBackendProvider matches GetOverview().StorageBackend.
	if sbp, ok := any(st).(store.StorageBackendProvider); ok {
		ov, ovErr := st.GetOverview(ctx)
		if ovErr != nil {
			t.Fatalf("GetOverview: %v", ovErr)
		}
		if got := sbp.StorageBackend(); got == "" || got != ov.StorageBackend {
			t.Errorf("StorageBackendProvider=%q vs GetOverview.StorageBackend=%q", got, ov.StorageBackend)
		}
	}
}

// testWholeHistory reads the history testHistoryFilters wrote, plus more than a list may return.
func testWholeHistory(t *testing.T, st FullStore, at func(int) *time.Time) {
	t.Helper()
	ctx := context.Background()
	outputs := func(f store.HistoryFilter) (got []string) {
		t.Helper()
		if err := st.EachStateChange(ctx, f, func(e *domain.StateHistoryEntry) error {
			got = append(got, e.Output)
			return nil
		}); err != nil {
			t.Fatalf("EachStateChange: %v", err)
		}
		return got
	}
	if got, want := outputs(store.HistoryFilter{From: at(5), Limit: 1, Offset: 1}), []string{"timeout", "down", "recovered", "unreachable"}; !slices.Equal(got, want) {
		t.Errorf("state changes: got %v, want %v", got, want)
	}
	if got := outputs(store.HistoryFilter{AllowedHosts: []string{}}); len(got) != 0 {
		t.Errorf("state changes with nothing visible: got %v", got)
	}
	stop := errors.New("enough")
	calls := 0
	if err := st.EachStateChange(ctx, store.HistoryFilter{}, func(*domain.StateHistoryEntry) error {
		calls++
		return stop
	}); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("a failing callback must stop the enumeration: %v after %d calls", err, calls)
	}

	last := func(f store.HistoryFilter, before int) (got []string) {
		t.Helper()
		list, err := st.LastStateChanges(ctx, f, *at(before))
		if err != nil {
			t.Fatalf("LastStateChanges: %v", err)
		}
		for _, e := range list {
			got = append(got, e.HostName+"/"+e.ServiceDesc+"="+e.Output)
		}
		return got
	}
	if got := last(store.HistoryFilter{}, 60); len(got) != 0 {
		t.Errorf("objects without a state must be left out: %v", got)
	}
	for _, h := range []string{"web-1", "db-1"} {
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{Name: h, UpdatedAt: *at(0)}); err != nil {
			t.Fatalf("UpsertHostStatus: %v", err)
		}
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "web-1", Description: "HTTP", UpdatedAt: *at(0)}); err != nil {
		t.Fatalf("UpsertServiceStatus: %v", err)
	}
	for _, tc := range []struct {
		name   string
		f      store.HistoryFilter
		before int
		want   []string
	}{
		{"everything", store.HistoryFilter{}, 60, []string{"db-1/=unreachable", "web-1/HTTP=recovered"}},
		{"exclusive bound", store.HistoryFilter{}, 15, []string{"web-1/HTTP=down"}},
		{"hard states", store.HistoryFilter{StateType: "hard"}, 10, nil},
		{"soft states", store.HistoryFilter{StateType: "soft"}, 60, []string{"web-1/HTTP=timeout"}},
		{"one host", store.HistoryFilter{HostName: "db-1"}, 60, []string{"db-1/=unreachable"}},
		{"visible service", store.HistoryFilter{AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{{HostName: "web-1", Description: "HTTP"}}}, 60, []string{"web-1/HTTP=recovered"}},
	} {
		if got := last(tc.f, tc.before); !slices.Equal(got, tc.want) {
			t.Errorf("last state changes, %s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	const many = 620 // more than any list returns
	for i := range many {
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: "busy", State: "DOWN", OccurredAt: at(100).Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("AppendStateHistory: %v", err)
		}
	}
	if got := outputs(store.HistoryFilter{HostName: "busy"}); len(got) != many {
		t.Errorf("got %d state changes, want all %d", len(got), many)
	}
}

func testHistoryFilters(t *testing.T, st FullStore) {
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(min int) *time.Time { v := base.Add(time.Duration(min) * time.Minute); return &v }
	var zero time.Time

	for _, e := range []domain.StateHistoryEntry{
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "WARNING", StateType: domain.StateSoft, Attempt: 1, Output: "slow", OccurredAt: *at(0)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateSoft, Attempt: 2, Output: "timeout", OccurredAt: *at(5)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "CRITICAL", StateType: domain.StateHard, Attempt: 3, Output: "down", OccurredAt: *at(10)},
		{ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", State: "OK", StateType: domain.StateHard, Attempt: 1, Output: "recovered", OccurredAt: *at(15)},
		{ObjectType: domain.ObjectHost, HostName: "db-1", State: "DOWN", StateType: domain.StateHard, Attempt: 3, Output: "unreachable", OccurredAt: *at(20)},
	} {
		if err := st.AppendStateHistory(ctx, e); err != nil {
			t.Fatalf("AppendStateHistory: %v", err)
		}
	}
	elsewhere := at(5).In(time.FixedZone("CET", 3600))
	for _, tc := range []struct {
		name string
		f    store.HistoryFilter
		want []string
	}{
		{"inclusive bounds", store.HistoryFilter{From: &elsewhere, To: at(15)}, []string{"recovered", "down", "timeout"}},
		{"zero bounds", store.HistoryFilter{From: &zero, To: &zero}, []string{"unreachable", "recovered", "down", "timeout", "slow"}},
		{"state", store.HistoryFilter{State: "  critical "}, []string{"down", "timeout"}},
		{"state type", store.HistoryFilter{StateType: "SoFt"}, []string{"timeout", "slow"}},
		{"state and type", store.HistoryFilter{State: "critical", StateType: "HARD"}, []string{"down"}},
		{"unknown state type", store.HistoryFilter{StateType: "invalid"}, nil},
		{"nothing visible", store.HistoryFilter{AllowedHosts: []string{}}, nil},
		{"visible host", store.HistoryFilter{AllowedHosts: []string{"db-1"}, AllowedServices: []domain.ServiceKey{}}, []string{"unreachable"}},
		{"services of a visible host", store.HistoryFilter{AllowedHosts: []string{"web-1"}, Limit: 1}, []string{"recovered"}},
		{"visible service", store.HistoryFilter{AllowedHosts: []string{}, AllowedServices: []domain.ServiceKey{{HostName: "web-1", Description: "HTTP"}, {HostName: "db-1", Description: "PG"}}, State: "warning"}, []string{"slow"}},
	} {
		list, err := st.ListStateHistory(ctx, tc.f)
		var got []string
		for _, e := range list {
			got = append(got, e.Output)
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("state history, %s: got %v (%v), want %v", tc.name, got, err, tc.want)
		}
	}
	// Filters hold from one page to the next.
	page := store.HistoryFilter{HostName: "web-1", From: at(5), To: at(15), Limit: 2}
	p1, cursor, err := st.ListStateHistoryKeyset(ctx, page)
	if err != nil || len(p1) != 2 || cursor == "" {
		t.Fatalf("first page: %+v, %q, %v", p1, cursor, err)
	}
	page.Cursor = cursor
	if p2, cursor, err := st.ListStateHistoryKeyset(ctx, page); err != nil || len(p2) != 1 || cursor != "" || p2[0].Output != "timeout" {
		t.Fatalf("second page: %+v, %q, %v", p2, cursor, err)
	}

	testWholeHistory(t, st, at)

	for i, state := range []string{"WARNING", "CRITICAL", "OK"} {
		if err := st.AppendNotification(ctx, store.NotificationLogEntry{
			ObjectType: domain.ObjectService, HostName: "web-1", ServiceDesc: "HTTP", NotificationType: "PROBLEM",
			State: state, ContactName: "alice", Output: state, OccurredAt: *at(10 * i),
		}); err != nil {
			t.Fatalf("AppendNotification: %v", err)
		}
	}
	if got, err := st.ListNotifications(ctx, store.HistoryFilter{From: at(5), To: at(20), State: "critical"}); err != nil || len(got) != 1 || got[0].Output != "CRITICAL" {
		t.Fatalf("notifications: %+v, %v", got, err)
	}
	if got, err := st.ListNotifications(ctx, store.HistoryFilter{AllowedHosts: []string{"db-1"}}); err != nil || len(got) != 0 {
		t.Fatalf("notifications of another host: %+v, %v", got, err)
	}
	page = store.HistoryFilter{From: at(5), To: at(20), Limit: 1}
	n1, cursor, err := st.ListNotificationsKeyset(ctx, page)
	if err != nil || len(n1) != 1 || cursor == "" || n1[0].Output != "OK" {
		t.Fatalf("first page of notifications: %+v, %q, %v", n1, cursor, err)
	}
	page.Cursor = cursor
	if n2, cursor, err := st.ListNotificationsKeyset(ctx, page); err != nil || len(n2) != 1 || cursor != "" || n2[0].Output != "CRITICAL" {
		t.Fatalf("second page of notifications: %+v, %q, %v", n2, cursor, err)
	}

	// The backend stamps audit entries with its own clock.
	before, after := time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour)
	if err := st.AppendAudit(ctx, "alice", "ack", "web-1", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	if got, err := st.ListAudit(ctx, store.HistoryFilter{From: &before, To: &after}); err != nil || len(got) != 1 {
		t.Fatalf("audit in the window: %+v, %v", got, err)
	}
	if got, err := st.ListAudit(ctx, store.HistoryFilter{From: &after}); err != nil || len(got) != 0 {
		t.Fatalf("audit after the window: %+v, %v", got, err)
	}
}
