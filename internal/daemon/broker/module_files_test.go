// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/migration"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func mustBrok(t *testing.T, seq uint64, typ domain.BrokType, ts time.Time, payload any) domain.Brok {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal brok %s: %v", typ, err)
	}
	return domain.Brok{Seq: seq, Type: typ, Timestamp: ts, Source: "scheduler-1", Payload: raw}
}

// fakeArbiter publishes a configuration that the test can change.
type fakeArbiter struct {
	*httptest.Server
	objects atomic.Pointer[map[string]any]
	reads   atomic.Int64
}

func newFakeArbiter(t *testing.T, objects map[string]any) *fakeArbiter {
	t.Helper()
	a := &fakeArbiter{}
	a.objects.Store(&objects)
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/config-objects" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		a.reads.Add(1)
		rpc.WriteJSON(w, http.StatusOK, *a.objects.Load())
	}))
	t.Cleanup(a.Close)
	return a
}

// configObjects decodes the configuration a Broker publishes.
func configObjects(ctx context.Context, d *Daemon) (map[string]any, error) {
	raw, err := d.ConfigObjectsJSON(ctx)
	if err != nil {
		return nil, err
	}
	var objs map[string]any
	err = json.Unmarshal(raw, &objs)
	return objs, err
}

// publish changes the configuration and lets the Broker know.
func (a *fakeArbiter) publish(brk *Daemon, hash string, objects map[string]any) {
	a.objects.Store(&objects)
	brk.mu.Lock()
	brk.configHash = hash
	brk.mu.Unlock()
}

// newModuleBroker returns a Broker whose store knows about a host.
func newModuleBroker(t *testing.T, objects map[string]any) (*Daemon, *memory.Store, *fakeArbiter) {
	t.Helper()
	st := memory.New()
	t.Cleanup(st.Close)
	arb := newFakeArbiter(t, objects)
	brk := mustNew(t, Options{Name: "broker-1", Realm: "All", Store: st, ArbiterURL: arb.URL})
	t.Cleanup(brk.CloseModules)
	arb.publish(brk, "v1", objects)
	if err := st.UpsertHostStatus(t.Context(), domain.HostStatus{Name: "web", State: domain.HostUp, StateType: domain.StateHard, Attempt: 1, Output: "alive", LastCheck: new(time.Now())}); err != nil {
		t.Fatal(err)
	}
	return brk, st, arb
}

func startModule(t *testing.T, mod BrokerModule, brk *Daemon, cfg map[string]any) {
	t.Helper()
	if aware, ok := mod.(brokerAwareModule); ok {
		aware.setBroker(brk)
	}
	if err := mod.Init(t.Context(), cfg); err != nil {
		t.Fatalf("%s: %v", mod.Name(), err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func wantIn(t *testing.T, content string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(content, w) {
			t.Errorf("missing %q in:\n%s", w, content)
		}
	}
}

func TestBuiltinModulesAreRegistered(t *testing.T) {
	dir := t.TempDir()
	st := memory.New()
	defer st.Close()
	path := func(name string) map[string]any { return map[string]any{"path": filepath.Join(dir, name)} }
	configs := map[string]map[string]any{
		"json-file":        path("broks.json"),
		"status-dat":       path("status.dat"),
		"retention-dat":    path("retention.dat"),
		"objects-cache":    path("objects.cache"),
		"nagios-log":       path("nagios.log"),
		"simple-log":       path("simple.log"),
		"perfdata-file":    path("perf.log"),
		"service-perfdata": path("svc-perf.log"),
		"host-perfdata":    path("host-perf.log"),
		"syslog":           {"network": "udp", "addr": "127.0.0.1:1514", "allow_loopback": true},
		"audit-log":        {},
	}
	names := make([]string, 0, len(configs))
	for name := range configs {
		names = append(names, name)
	}
	slices.Sort(names)
	d := mustNew(t, Options{Name: "broker-1", Realm: "All", Store: st, EnabledModules: names, ModuleConfigs: configs})
	defer d.CloseModules()
	if got := d.Modules(); !slices.Equal(got, names) {
		t.Fatalf("modules running: %v, want %v", got, names)
	}
}

func TestStatusFileFollowsTheStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.dat")
	brk, st, _ := newModuleBroker(t, map[string]any{
		"contacts": []domain.Contact{{Name: "alice", HostNotificationsEnabled: true}},
	})
	mod := newStatusDatModule()
	startModule(t, mod, brk, map[string]any{"path": path, "interval": "1h", "version": "test"})
	now := time.Now()
	event := []domain.Brok{mustBrok(t, 1, domain.BrokHostStatus, now, domain.HostStatus{Name: "web"})}
	if err := mod.HandleBroks(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	wantIn(t, readFile(t, path), "version=test", "host_name=web", "plugin_output=alive", "contact_name=alice", "enable_notifications=1")

	// What follows waits for the interval, and is not lost when the Broker stops.
	if err := st.UpsertRuntimeOverride(t.Context(), domain.RuntimeOverride{
		Scope: domain.ScopeProgram, Attribute: domain.AttrNotifications, Value: "0", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := mod.HandleBroks(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	wantIn(t, readFile(t, path), "enable_notifications=1")
	if err := mod.Close(); err != nil {
		t.Fatal(err)
	}
	wantIn(t, readFile(t, path), "enable_notifications=0")
}

func TestStatusFileIsRewrittenAtEachInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.dat")
	brk, _, _ := newModuleBroker(t, map[string]any{})
	mod := newStatusDatModule()
	startModule(t, mod, brk, map[string]any{"path": path, "interval": "10ms"})
	defer func() { _ = mod.Close() }()
	eventually(t, func() bool { _, err := os.Stat(path); return err == nil })
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { _, err := os.Stat(path); return err == nil })
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it never happened")
		}
	}
}

// What retention.dat holds is enough to move to another installation.
func TestRetentionFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retention.dat")
	brk, st, _ := newModuleBroker(t, map[string]any{})
	now := time.Now().UTC().Truncate(time.Second)
	started := now.Add(-5 * time.Minute)
	for _, dt := range []domain.Downtime{
		{ID: "flex", TriggerID: 7, ObjectType: domain.ObjectHost, HostName: "web", Author: "alice", Comment: "patch", StartTime: now.Add(-time.Hour), EndTime: now.Add(time.Hour), Duration: 30 * time.Minute, StartedAt: &started, Active: true, CreatedAt: now},
		{ID: "fixed", TriggerID: 8, TriggeredBy: "flex", ObjectType: domain.ObjectHost, HostName: "web", Author: "alice", Comment: "later", StartTime: now.Add(time.Hour), EndTime: now.Add(2 * time.Hour), Fixed: true, CreatedAt: now},
	} {
		if err := st.UpsertDowntime(t.Context(), dt); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpsertAcknowledgement(t.Context(), domain.Acknowledgement{
		ID: "ack", ObjectType: domain.ObjectHost, HostName: "web", Author: "alice", Comment: "on it", Sticky: true, Active: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	mod := newRetentionDatModule()
	startModule(t, mod, brk, map[string]any{"path": path, "interval": 0})
	if err := mod.HandleBroks(t.Context(), []domain.Brok{mustBrok(t, 1, domain.BrokDowntime, now, domain.Downtime{})}); err != nil {
		t.Fatal(err)
	}
	if err := mod.Close(); err != nil {
		t.Fatal(err)
	}

	other := memory.New()
	defer other.Close()
	if _, err := migration.ImportLegacyDataWithTime(t.Context(), other, migration.LegacyDataImportOptions{RetentionFile: path}, now); err != nil {
		t.Fatal(err)
	}
	snap, err := other.LoadRetention(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Hosts) != 1 || snap.Hosts[0].Output != "alive" || !snap.Hosts[0].Acknowledged {
		t.Fatalf("hosts: %+v", snap.Hosts)
	}
	if len(snap.Acknowledgements) != 1 || !snap.Acknowledgements[0].Sticky || snap.Acknowledgements[0].Author != "alice" {
		t.Fatalf("acknowledgements: %+v", snap.Acknowledgements)
	}
	if len(snap.Downtimes) != 2 {
		t.Fatalf("downtimes: %+v", snap.Downtimes)
	}
	byNumber := map[int64]domain.Downtime{}
	for _, d := range snap.Downtimes {
		byNumber[d.Number()] = d
	}
	flex, fixed := byNumber[7], byNumber[8]
	if !flex.Flexible() || flex.Duration != 30*time.Minute || flex.StartedAt == nil || !flex.StartedAt.Equal(started) || !flex.Active {
		t.Errorf("flexible downtime: %+v", flex)
	}
	if !fixed.Fixed || fixed.Active || fixed.TriggeredBy != flex.ID {
		t.Errorf("fixed downtime: %+v", fixed)
	}
}

func TestObjectsCacheFollowsTheConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "objects.cache")
	hosts := func(names ...string) map[string]any {
		out := make([]domain.Host, len(names))
		for i, n := range names {
			out[i] = domain.Host{Name: n, CheckInterval: 30 * time.Second}
		}
		return map[string]any{"interval_length": 60, "hosts": out}
	}
	brk, _, arb := newModuleBroker(t, hosts("web"))
	mod := newObjectsCacheModule()
	startModule(t, mod, brk, map[string]any{"path": path})
	defer func() { _ = mod.Close() }()
	wantIn(t, readFile(t, path), "host_name\tweb", "check_interval\t0.5")

	event := []domain.Brok{mustBrok(t, 1, domain.BrokHostStatus, time.Now(), domain.HostStatus{Name: "web"})}
	before := arb.reads.Load()
	if err := mod.HandleBroks(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if arb.reads.Load() != before {
		t.Error("the configuration was read again although it did not change")
	}
	arb.publish(brk, "v2", hosts("web", "db"))
	if err := mod.HandleBroks(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	wantIn(t, readFile(t, path), "host_name\tweb", "host_name\tdb")
}

func TestNagiosLogFollowsTheConfiguration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nagios.log")
	off := false
	brk, _, _ := newModuleBroker(t, map[string]any{"settings": domain.GlobalSettings{
		LogRotationMethod: "h", LogNotifications: &off, UseTimezone: "UTC",
	}})
	now := time.Date(2026, 12, 30, 10, 55, 0, 0, time.UTC)
	mod := &nagiosLogModule{name: "nagios-log", now: func() time.Time { return now }}
	startModule(t, mod, brk, map[string]any{"path": path})
	handle := func(broks ...domain.Brok) {
		t.Helper()
		if err := mod.HandleBroks(context.Background(), broks); err != nil {
			t.Fatal(err)
		}
	}
	command := func(line string) domain.Brok {
		return mustBrok(t, 1, domain.BrokExternalCommand, now, domain.ExternalCommandLog{Line: line, OccurredAt: now})
	}
	handle(command("FIRST"), mustBrok(t, 2, domain.BrokNotification, now, domain.NotificationLogEntry{HostName: "web", OccurredAt: now}))
	log := readFile(t, path)
	wantIn(t, log, "fushinban starting... (PID=", "INITIAL HOST STATE: web;UP;HARD;1;alive", "EXTERNAL COMMAND: FIRST")
	if strings.Contains(log, "NOTIFICATION:") {
		t.Errorf("log_notifications=0 is ignored:\n%s", log)
	}

	now = now.Add(15 * time.Minute)
	handle(command("SECOND"))
	wantIn(t, readFile(t, filepath.Join(dir, "nagios-12-30-2026-11.log")), "FIRST")
	log = readFile(t, path)
	wantIn(t, log, "LOG ROTATION: HOURLY", "CURRENT HOST STATE: web;UP;HARD;1;alive", "SECOND")
	if strings.Contains(log, "FIRST") || strings.Contains(log, "INITIAL") {
		t.Errorf("the new file starts with the old one:\n%s", log)
	}
	if err := mod.Close(); err != nil {
		t.Fatal(err)
	}
	wantIn(t, readFile(t, path), "Successfully shutdown... (PID=")
}

func TestNagiosLogRotatesTheFileFoundAtStartup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nagios.log")
	archive := filepath.Join(dir, "nagios-12-30-2026-10.log")
	for _, f := range []string{path, archive} {
		if err := os.WriteFile(f, []byte("old "+filepath.Base(f)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 30, 10, 5, 0, 0, time.UTC)
	yesterday := now.AddDate(0, 0, -1)
	if err := os.Chtimes(path, yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	mod := &nagiosLogModule{name: "nagios-log", now: func() time.Time { return now }}
	startModule(t, mod, nil, map[string]any{"path": path, "log_rotation_method": "daily"})
	defer func() { _ = mod.Close() }()
	if err := mod.HandleBroks(t.Context(), []domain.Brok{}); err != nil {
		t.Fatal(err)
	}
	wantIn(t, readFile(t, archive), "old nagios-12-30-2026-10.log")
	wantIn(t, readFile(t, filepath.Join(dir, "nagios-12-30-2026-10-2.log")), "old nagios.log")
	wantIn(t, readFile(t, path), "LOG ROTATION: DAILY")
}

func TestNagiosLogStaysWithinItsSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nagios.log")
	mod := newNagiosLogModule("nagios-log")
	startModule(t, mod, nil, map[string]any{"path": path, "max_bytes": 200})
	for i := range 5 {
		if err := mod.HandleBroks(t.Context(), []domain.Brok{mustBrok(t, uint64(i), domain.BrokStateHistory, time.Now(), domain.StateHistoryEntry{
			HostName: "web", State: "DOWN", Output: strings.Repeat("x", 80),
		})}); err != nil {
			t.Fatal(err)
		}
	}
	_ = mod.Close()
	if info, err := os.Stat(path); err != nil || info.Size() > 200 {
		t.Fatalf("size: %v, %v", info, err)
	}
	wantIn(t, readFile(t, path+".1"), "HOST ALERT: web")
}

func TestLogRotationPeriods(t *testing.T) {
	saturday := time.Date(2026, 1, 3, 23, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		method  string
		later   time.Time
		rotates bool
	}{
		{"h", saturday.Add(59 * time.Minute), false},
		{"hourly", saturday.Add(time.Hour), true},
		{"d", saturday.Add(59 * time.Minute), false},
		{"d", saturday.Add(time.Hour), true},
		{"w", saturday.Add(-72 * time.Hour), false},
		{"w", saturday.Add(time.Hour), true}, // Sunday, 0 h
		{"m", saturday.AddDate(0, 0, 28), false},
		{"monthly", saturday.AddDate(0, 0, 29), true},
	} {
		r, err := parseLogRotation(tc.method)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.period(saturday) != r.period(tc.later); got != tc.rotates {
			t.Errorf("%s from %s to %s: rotates %v, want %v", tc.method, saturday, tc.later, got, tc.rotates)
		}
	}
	if _, err := parseLogRotation("yearly"); err == nil {
		t.Error("an unknown method is accepted")
	}
}

func TestSyslogDoesNotWaitForEachLine(t *testing.T) {
	mod := &syslogModule{}
	startModule(t, mod, nil, map[string]any{"network": "tcp", "addr": "127.0.0.1:1", "timeout": "1s", "allow_loopback": true})
	event := mustBrok(t, 1, domain.BrokStateHistory, time.Now(), domain.StateHistoryEntry{HostName: "web", State: "DOWN"})
	began := time.Now()
	if err := mod.HandleBroks(t.Context(), slices.Repeat([]domain.Brok{event}, 50)); err == nil {
		t.Fatal("nobody listens, yet it worked")
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("it took %s", took)
	}
}

// The macros of the command and the configuration may name the file in two ways.
func TestPerfdataFileMovedThroughLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"var/perf.dat", "var/other.dat"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("web t=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "var"), link); err != nil {
		t.Skipf("no symbolic link here: %v", err)
	}
	r := newPerfdataRunner(false, "", filepath.Join(dir, "var", "perf.dat"))
	moved := filepath.Join(dir, "moved")
	if res := r.ExecuteArgs(t.Context(), []string{"/bin/mv", filepath.Join(link, "other.dat"), moved}, time.Second); res.ExitCode == 0 {
		t.Error("only the performance data files may be moved")
	}
	if res := r.ExecuteArgs(t.Context(), []string{"/bin/mv", filepath.Join(link, "perf.dat"), moved}, time.Second); res.ExitCode != 0 {
		t.Errorf("the file is not moved: %s", res.Output)
	}
	if _, err := os.Stat(moved); err != nil {
		t.Error(err)
	}
}
