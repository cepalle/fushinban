// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// fakeScheduler records what a Receiver forwards. Hosts listed in down get a 503.
type fakeScheduler struct {
	mu       sync.Mutex
	down     map[string]bool
	commands []domain.ExternalCommand
	passive  []rpc.PassiveCheckRequest
}

func (f *fakeScheduler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var err error
	switch r.URL.Path {
	case "/rpc/command":
		var req rpc.CommandRequest
		if err = json.NewDecoder(r.Body).Decode(&req); err == nil {
			if f.down[req.HostName] {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			f.commands = append(f.commands, req.ExternalCommand)
		}
	case "/rpc/passive":
		var req rpc.PassiveCheckRequest
		if err = json.NewDecoder(r.Body).Decode(&req); err == nil {
			f.passive = append(f.passive, req)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (f *fakeScheduler) hosts() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, len(f.commands))
	for i, c := range f.commands {
		names[i] = c.HostName
	}
	return strings.Join(names, ",")
}

// newReceiverFor starts a Receiver whose only scheduler is f.
func newReceiverFor(t *testing.T, f http.Handler, opts Options) *Daemon {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	opts.Name, opts.Token = "recv", "tok"
	d, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "s1", Address: u.Hostname(), Port: mustAtoi(t, u.Port()), Active: true}}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()
	return d
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func writeSpool(t *testing.T, dir, name, content string, modTime time.Time) {
	t.Helper()
	path := filepath.Join(dir, name)
	for p, body := range map[string]string{path: content, path + ".ok": ""} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return strings.Join(names, " ")
}

func TestParseCheckResultSpool(t *testing.T) {
	entries, err := parseCheckResultSpool(strings.Join([]string{
		"### Nagios 4 Check Result File ###",
		"host_name=web-01",
		"service_description=HTTP",
		"check_type=1",
		"latency=0.125",
		"finish_time=1700000002.50",
		"early_timeout=0",
		"exited_ok=1",
		"return_code=1",
		`output=WARNING - slow | time=450ms\nmore`,
		"",
		"host_name=web-02",
		"early_timeout=1",
		"exited_ok=0",
		"return_code=0",
		"output=partial",
		"",
		"host_name=web-03",
		"exited_ok=0",
		"return_code=0",
		"output=segfault",
	}, "\n"))
	if err != nil || len(entries) != 3 {
		t.Fatalf("got %d entries, err=%v", len(entries), err)
	}
	first := entries[0].command
	if first.Timestamp.UnixMilli() != 1700000002500 || first.ServiceDesc != "HTTP" || first.ExitCode != 1 ||
		first.Output != "WARNING - slow" || first.LongOutput != "more" || first.PerfdataRaw != "time=450ms" || first.TimedOut {
		t.Errorf("plain result: %+v", first)
	}
	// The state of a timeout is chosen by the Scheduler, which must hear about it.
	if c := entries[1].command; !c.TimedOut || c.ExitCode != 2 || c.Output != "CRITICAL - check timed out: partial" {
		t.Errorf("early_timeout=1: %+v", c)
	}
	if c := entries[2].command; c.TimedOut || c.ExitCode != 3 || c.Output != "UNKNOWN - check did not exit cleanly: segfault" {
		t.Errorf("exited_ok=0: %+v", c)
	}
	for _, bad := range []string{"host_name=h\noutput=x\n", "host_name=h\nreturn_code=9\n", "host_name=h\nreturn_code=x\n"} {
		if _, err := parseCheckResultSpool(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestCheckResultFilesAreForwardedOnce(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	sched := &fakeScheduler{down: map[string]bool{"b": true}}
	d := newReceiverFor(t, sched, Options{Clock: clock.NewFake(now)})
	dir := t.TempDir()
	writeSpool(t, dir, "c1", "host_name=a\nreturn_code=0\noutput=UP\n\nhost_name=b\nreturn_code=1\noutput=DOWN\n", now.Add(-time.Minute))
	writeSpool(t, dir, "cold", "host_name=old\nreturn_code=0\n", now.Add(-2*time.Hour))

	d.pollCheckResultPath(context.Background(), dir)
	if got := sched.hosts(); got != "a" {
		t.Fatalf("first pass forwarded %q", got)
	}
	if got := dirNames(t, dir); got != "c1 c1.ok" {
		t.Fatalf("left in the directory: %q", got)
	}

	sched.mu.Lock()
	sched.down = nil
	sched.mu.Unlock()
	d.pollCheckResultPath(context.Background(), dir)
	if got := sched.hosts(); got != "a,b" {
		t.Fatalf("the result already delivered was sent again: %q", got)
	}
	if got := dirNames(t, dir); got != "" {
		t.Fatalf("left in the directory: %q", got)
	}
}

func TestCheckResultFileAgeComesFromTheConfiguration(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	never, minute := time.Duration(0), time.Minute
	for name, tc := range map[string]struct {
		maxAge *time.Duration
		want   string
	}{
		"default":    {nil, "recent"},
		"never":      {&never, "ancient,recent"},
		"one minute": {&minute, ""},
	} {
		sched := &fakeScheduler{}
		d := newReceiverFor(t, sched, Options{Clock: clock.NewFake(now)})
		body, err := json.Marshal(rpc.PushConfigRequest{Active: true, MaxCheckResultFileAge: tc.maxAge, Peers: rpc.PeerDirectory{Schedulers: d.schedulers}})
		if err != nil {
			t.Fatal(err)
		}
		d.handlePushConfig(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(body)))
		dir := t.TempDir()
		writeSpool(t, dir, "c1", "host_name=ancient\nreturn_code=0\n", now.Add(-3*time.Hour))
		writeSpool(t, dir, "c2", "host_name=recent\nreturn_code=0\n", now.Add(-10*time.Minute))
		d.pollCheckResultPath(context.Background(), dir)
		if got := sched.hosts(); got != tc.want {
			t.Errorf("%s: forwarded %q, want %q", name, got, tc.want)
		}
	}
}

func TestWSArbiterEndpoints(t *testing.T) {
	sched := &fakeScheduler{}
	h := newReceiverFor(t, sched, Options{}).Handler()
	post := func(path, contentType, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("X-Shinken-Role", "broker")
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("/push_check_result", "application/json",
		`{"host_name":"api-01","service_description":"Ping","return_code":0,"output":"OK - fast"}`); code != http.StatusOK {
		t.Fatalf("JSON: status %d", code)
	}
	form := url.Values{"host_name": {"api-02"}, "return_code": {"2"}, "output": {"DOWN - timeout"}}
	if code := post("/push_host_status", "application/x-www-form-urlencoded", form.Encode()); code != http.StatusOK {
		t.Fatalf("form: status %d", code)
	}
	if len(sched.passive) != 2 || sched.passive[0].Author != "ws-arbiter" || sched.passive[0].ServiceDesc != "Ping" || sched.passive[1].ExitCode != 2 {
		t.Fatalf("received %+v", sched.passive)
	}
}

func TestProcessFileStaysNextToTheCommandFile(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	for path, content := range map[string]string{
		filepath.Join(dir, "batch"): "[1] DISABLE_HOST_CHECK;b1\n[2] DISABLE_HOST_CHECK;b2\n[3] PROCESS_FILE;batch;0\n",
		filepath.Join(dir, "keep"):  "[4] DISABLE_HOST_CHECK;k\n",
		outside:                     "[5] DISABLE_HOST_CHECK;stolen\n",
		filepath.Join(dir, "cmd"):   "[0] PROCESS_FILE;" + filepath.Join(dir, "batch") + ";1\n[0] PROCESS_FILE;keep;0\n[0] PROCESS_FILE;" + outside + ";1\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sched := &fakeScheduler{}
	d := newReceiverFor(t, sched, Options{CommandFile: filepath.Join(dir, "cmd")})
	for range 4 {
		d.pollCommandFile(context.Background(), d.opts.CommandFile)
	}
	if got := sched.hosts(); got != "b1,b2,k" {
		t.Fatalf("forwarded %q", got)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("a file outside of the directory was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "batch")); !os.IsNotExist(err) {
		t.Fatalf("batch must be deleted, err=%v", err)
	}
	names := dirNames(t, dir)
	if !strings.Contains(names, "keep") {
		t.Fatalf("keep must stay: %q", names)
	}
	// Refused lines are set aside once: a dead-letter file is not read again as commands.
	if got := strings.Count(names, deadLetterSuffix); got != 2 {
		t.Fatalf("dead-letter files: %q", names)
	}
}
