// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestBuildRoutingSnapshot(t *testing.T) {
	baseRoutes := map[string]string{
		"host-a": "http://10.0.0.1:7771",
		"host-b": "http://10.0.0.2:7771",
	}
	scheds := []rpc.PeerEndpoint{
		{Name: "standby", Role: domain.RoleScheduler, Address: "10.0.0.9", Port: 7771, Active: false, SchedulerEpoch: 99},
		{Name: "s1-old", Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7771, Active: true, SchedulerEpoch: 3},
		{Name: "s1-new", Role: domain.RoleScheduler, Address: "10.0.0.1", Port: 7771, Active: true, SchedulerEpoch: 7},
		{Name: "s2", Role: domain.RoleScheduler, Address: "10.0.0.2", Port: 7771, Active: true, SchedulerEpoch: 5},
	}

	snap := buildRoutingSnapshot(scheds, baseRoutes)

	if reflect.ValueOf(snap.hostRoutes).Pointer() != reflect.ValueOf(baseRoutes).Pointer() {
		t.Fatal("expected buildRoutingSnapshot to share hostRoutes without copying")
	}
	if snap.overrides != nil {
		t.Fatalf("expected nil overrides on fresh snapshot, got %+v", snap.overrides)
	}
	wantActive := []string{"http://10.0.0.1:7771", "http://10.0.0.2:7771"}
	if !reflect.DeepEqual(snap.activeScheds, wantActive) {
		t.Fatalf("activeScheds = %v, want %v", snap.activeScheds, wantActive)
	}
	if snap.fallbackSched != "http://10.0.0.1:7771" {
		t.Fatalf("fallbackSched = %q, want http://10.0.0.1:7771", snap.fallbackSched)
	}
	if snap.schedEpochs["http://10.0.0.1:7771"] != 7 || snap.schedEpochs["http://10.0.0.2:7771"] != 5 {
		t.Fatalf("unexpected schedEpochs: %+v", snap.schedEpochs)
	}
	if _, hasStandby := snap.schedEpochs["http://10.0.0.9:7771"]; hasStandby {
		t.Fatalf("inactive scheduler must not appear in schedEpochs: %+v", snap.schedEpochs)
	}

	emptySnap := buildRoutingSnapshot(nil, nil)
	if len(emptySnap.activeScheds) != 0 || emptySnap.fallbackSched != "" {
		t.Fatalf("expected empty snapshot with no active schedulers, got %+v", emptySnap)
	}
}

func TestRoutingSnapshot_COWOverridesEvictionsAndResolution(t *testing.T) {
	baseRoutes := map[string]string{
		"host-a": "http://sched-a:7771",
		"host-b": "http://sched-b:7771",
	}
	base := buildRoutingSnapshot([]rpc.PeerEndpoint{
		{Name: "a", Role: domain.RoleScheduler, Address: "sched-a", Port: 7771, Active: true, SchedulerEpoch: 1},
		{Name: "b", Role: domain.RoleScheduler, Address: "sched-b", Port: 7771, Active: true, SchedulerEpoch: 2},
	}, baseRoutes)

	// No-op guards.
	if got, changed := withRouteOverride(nil, "host-a", "http://sched-b:7771"); got != nil || changed {
		t.Fatalf("withRouteOverride(nil) = (%v, %v), want (nil, false)", got, changed)
	}
	if got, changed := withRouteOverride(base, "", "http://sched-b:7771"); got != base || changed {
		t.Fatalf("withRouteOverride(empty host) expected no-op")
	}
	if got, changed := withRouteOverride(base, "host-a", ""); got != base || changed {
		t.Fatalf("withRouteOverride(empty url) expected no-op")
	}
	if got, changed := withRouteOverride(base, "host-a", "http://sched-a:7771"); got != base || changed {
		t.Fatalf("withRouteOverride matching base route expected no-op")
	}

	// Override host-a -> sched-b; base snapshot must remain completely untouched.
	ov1, changed := withRouteOverride(base, "host-a", "http://sched-b:7771")
	if !changed || ov1 == base {
		t.Fatalf("expected new snapshot on override, got changed=%v samePtr=%v", changed, ov1 == base)
	}
	if base.overrides != nil || base.hostRoutes["host-a"] != "http://sched-a:7771" {
		t.Fatalf("base snapshot mutated by withRouteOverride: overrides=%+v base=%+v", base.overrides, base.hostRoutes)
	}
	if reflect.ValueOf(ov1.hostRoutes).Pointer() != reflect.ValueOf(base.hostRoutes).Pointer() {
		t.Fatal("expected COW snapshot to keep sharing immutable hostRoutes")
	}
	if got, changed := withRouteOverride(ov1, "host-a", "http://sched-b:7771"); got != ov1 || changed {
		t.Fatalf("idempotent override expected no-op")
	}

	// Add second override on dynamic host-c (absent from hostRoutes); ov1 must remain untouched.
	ov2, changed := withRouteOverride(ov1, "host-c", "http://sched-b:7771")
	if !changed || len(ov1.overrides) != 1 || len(ov2.overrides) != 2 {
		t.Fatalf("expected isolated COW maps: ov1=%+v ov2=%+v", ov1.overrides, ov2.overrides)
	}

	// Overriding host-a back to its base route removes the redundant override key.
	ovBack, changed := withRouteOverride(ov1, "host-a", "http://sched-a:7771")
	if !changed || ovBack.overrides != nil {
		t.Fatalf("expected override back to base route to clear redundant override map, got %+v", ovBack.overrides)
	}

	// Eviction staleURL mismatch must be a no-op (protects against clobbering newer route).
	if got, changed := withoutRouteOverride(ov1, "host-a", "http://sched-a:7771"); got != ov1 || changed {
		t.Fatalf("eviction with mismatched staleURL expected no-op")
	}
	if got, changed := withoutRouteOverride(nil, "host-a", ""); got != nil || changed {
		t.Fatalf("eviction on nil snapshot expected no-op")
	}
	if got, changed := withoutRouteOverride(base, "unknown-host", ""); got != base || changed {
		t.Fatalf("eviction of unmapped host expected no-op")
	}

	// Evict host-b from base -> tombstone "" in overrides, base remains unchanged.
	evictedB, changed := withoutRouteOverride(base, "host-b", "http://sched-b:7771")
	if !changed || base.overrides != nil {
		t.Fatalf("expected new snapshot on eviction without mutating base")
	}
	if v, ok := evictedB.overrides["host-b"]; !ok || v != "" {
		t.Fatalf("expected empty-string tombstone for evicted base host-b, got (%q, %v)", v, ok)
	}
	// Re-evicting already-evicted host-b is a no-op.
	if got, changed := withoutRouteOverride(evictedB, "host-b", ""); got != evictedB || changed {
		t.Fatalf("re-evicting already-evicted host expected no-op")
	}

	// Evicting dynamic host-c (not in hostRoutes) removes key without leaving empty tombstone.
	evictedC, changed := withoutRouteOverride(ov2, "host-c", "http://sched-b:7771")
	if !changed {
		t.Fatal("expected eviction of override-only host-c to report changed=true")
	}
	if _, exists := evictedC.overrides["host-c"]; exists {
		t.Fatalf("expected override-only host-c removed cleanly, got %+v", evictedC.overrides)
	}

	// Table-driven route resolution across all snapshots.
	noFallback := buildRoutingSnapshot(nil, map[string]string{"host-x": "http://sched-x:7771"})
	noFallbackEvicted, _ := withoutRouteOverride(noFallback, "host-x", "http://sched-x:7771")

	resolveCases := []struct {
		name    string
		snap    *routingSnapshot
		host    string
		wantURL string
		wantErr bool
	}{
		{name: "nil snapshot", snap: nil, host: "host-a", wantErr: true},
		{name: "base route hit", snap: base, host: "host-b", wantURL: "http://sched-b:7771"},
		{name: "unknown host uses fallback", snap: base, host: "host-z", wantURL: "http://sched-a:7771"},
		{name: "override takes precedence", snap: ov1, host: "host-a", wantURL: "http://sched-b:7771"},
		{name: "base snapshot unaffected by override", snap: base, host: "host-a", wantURL: "http://sched-a:7771"},
		{name: "evicted base host falls back instead of stale base", snap: evictedB, host: "host-b", wantURL: "http://sched-a:7771"},
		{name: "evicted override-only host falls back", snap: evictedC, host: "host-c", wantURL: "http://sched-a:7771"},
		{name: "base route works even without fallback", snap: noFallback, host: "host-x", wantURL: "http://sched-x:7771"},
		{name: "evicted host with no fallback errors", snap: noFallbackEvicted, host: "host-x", wantErr: true},
		{name: "unknown host with no fallback errors", snap: noFallback, host: "host-y", wantErr: true},
	}
	for _, tc := range resolveCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveHostRoute(tc.snap, tc.host)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveHostRoute(%q) = %q, nil; want error", tc.host, got)
				}
				return
			}
			if err != nil || got != tc.wantURL {
				t.Fatalf("resolveHostRoute(%q) = (%q, %v), want (%q, nil)", tc.host, got, err, tc.wantURL)
			}
		})
	}
}

func TestCommandLineNormalizationAndParsing(t *testing.T) {
	u16Units := utf16.Encode([]rune("[1700000001] SCHEDULE_FORCED_HOST_CHECK;host-u16\r\n"))
	utf16LE := []byte{0xFF, 0xFE}
	for _, u := range u16Units {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], u)
		utf16LE = append(utf16LE, b[:]...)
	}

	cases := []struct {
		name     string
		raw      []byte
		stripBOM bool
		wantSkip bool
		wantErr  bool
		wantKind domain.ExternalCommandKind
		wantHost string
	}{
		{
			name:     "blank line",
			raw:      []byte("   \t \r\n"),
			stripBOM: true,
			wantSkip: true,
		},
		{
			name:     "comment line",
			raw:      []byte("  # comment line"),
			stripBOM: false,
			wantSkip: true,
		},
		{
			name:     "utf8 bom comment on first line",
			raw:      []byte("\uFEFF# bom comment"),
			stripBOM: true,
			wantSkip: true,
		},
		{
			name:     "utf8 bom valid command on first line",
			raw:      []byte("\uFEFF[1700000001] SCHEDULE_FORCED_HOST_CHECK;web-01  "),
			stripBOM: true,
			wantKind: domain.CmdForceCheck,
			wantHost: "web-01",
		},
		{
			name:     "windows-1252 encoded command",
			raw:      []byte{'[', '1', '7', '0', '0', '0', '0', '0', '0', '0', '4', ']', ' ', 'A', 'D', 'D', '_', 'H', 'O', 'S', 'T', '_', 'C', 'O', 'M', 'M', 'E', 'N', 'T', ';', 'w', 'e', 'b', '-', '0', '2', ';', '1', ';', 'o', 'p', 's', ';', 'V', 0xE9, 'r', 'i', 'f', 'i', 0xE9},
			stripBOM: false,
			wantKind: domain.CmdAddComment,
			wantHost: "web-02",
		},
		{
			name:     "utf16le bom valid command",
			raw:      utf16LE,
			stripBOM: true,
			wantKind: domain.CmdForceCheck,
			wantHost: "host-u16",
		},
		{
			name:     "malformed command dead-lettered",
			raw:      []byte("[1700000001] NOT_A_REAL_COMMAND;web-01"),
			stripBOM: false,
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, cmd, skip, err := parseCommandLine(tc.raw, tc.stripBOM, "cmdfile")
			if skip != tc.wantSkip {
				t.Fatalf("skip = %v, want %v (line=%q err=%v)", skip, tc.wantSkip, line, err)
			}
			if tc.wantSkip {
				if err != nil || line != "" {
					t.Fatalf("skipped line returned line=%q err=%v", line, err)
				}
				return
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected parse error for %q, got cmd=%+v", line, cmd)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if cmd.Kind != tc.wantKind || cmd.HostName != tc.wantHost {
				t.Fatalf("parsed cmd = (%q, %q), want (%q, %q)", cmd.Kind, cmd.HostName, tc.wantKind, tc.wantHost)
			}
		})
	}

	if got, ok := trimCommandLine("\uFEFF  # bom comment  ", true); ok || got != "" {
		t.Fatalf("trimCommandLine(BOM comment, true) = (%q, %v), want (\"\", false)", got, ok)
	}
	if got, ok := trimCommandLine("\uFEFF# bom comment", false); !ok || got != "\uFEFF# bom comment" {
		t.Fatalf("trimCommandLine(BOM comment, false) = (%q, %v), want preserved BOM", got, ok)
	}
}

func TestClassifyCommandErrorAndValidation(t *testing.T) {
	httpErr := func(code int) error {
		return &rpc.HTTPError{StatusCode: code, Body: http.StatusText(code)}
	}

	cases := []struct {
		name string
		err  error
		want commandDisposition
	}{
		{name: "nil error", err: nil, want: dispositionOK},
		{name: "400 bad request -> dead-letter", err: httpErr(http.StatusBadRequest), want: dispositionDeadLetter},
		{name: "403 forbidden -> dead-letter", err: httpErr(http.StatusForbidden), want: dispositionDeadLetter},
		{name: "404 not found -> dead-letter", err: httpErr(http.StatusNotFound), want: dispositionDeadLetter},
		{name: "422 unprocessable -> dead-letter", err: httpErr(http.StatusUnprocessableEntity), want: dispositionDeadLetter},
		{name: "409 conflict -> retry", err: httpErr(http.StatusConflict), want: dispositionRetry},
		{name: "421 misdirected -> retry", err: httpErr(http.StatusMisdirectedRequest), want: dispositionRetry},
		{name: "408 timeout -> retry", err: httpErr(http.StatusRequestTimeout), want: dispositionRetry},
		{name: "429 rate limited -> retry", err: httpErr(http.StatusTooManyRequests), want: dispositionRetry},
		{name: "500 internal -> retry", err: httpErr(http.StatusInternalServerError), want: dispositionRetry},
		{name: "503 unavailable -> retry", err: httpErr(http.StatusServiceUnavailable), want: dispositionRetry},
		{name: "network error -> retry", err: errors.New("connection refused"), want: dispositionRetry},
		{name: "context canceled -> retry", err: context.Canceled, want: dispositionRetry},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyCommandError(tc.err); got != tc.want {
				t.Fatalf("classifyCommandError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	if err := validatePassiveCheck(rpc.PassiveCheckRequest{HostName: "web-01", ExitCode: 2}); err != nil {
		t.Fatalf("expected valid passive check, got %v", err)
	}
	if err := validatePassiveCheck(rpc.PassiveCheckRequest{HostName: "  ", ExitCode: 0}); err == nil {
		t.Fatal("expected error for blank host_name")
	}
	if err := validatePassiveCheck(rpc.PassiveCheckRequest{HostName: "web-01", ExitCode: -1}); err == nil {
		t.Fatal("expected error for negative exit_code")
	}
	if err := validatePassiveCheck(rpc.PassiveCheckRequest{HostName: "web-01", ExitCode: 4}); err == nil {
		t.Fatal("expected error for exit_code > 3")
	}
}

func TestReceiverRPCErrorStatus(t *testing.T) {
	httpErr := func(code int) error {
		return &rpc.HTTPError{StatusCode: code, Body: http.StatusText(code)}
	}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil -> 200", nil, http.StatusOK},
		{"ErrValidation -> 400", domain.ErrValidation, http.StatusBadRequest},
		{"ErrProcessFileSource -> 400", domain.ErrProcessFileSource, http.StatusBadRequest},
		{"ErrNotFound -> 404", domain.ErrNotFound, http.StatusNotFound},
		{"ErrConflict -> 409", domain.ErrConflict, http.StatusConflict},
		{"downstream 400 preserved", httpErr(http.StatusBadRequest), http.StatusBadRequest},
		{"downstream 404 preserved", httpErr(http.StatusNotFound), http.StatusNotFound},
		{"downstream 409 preserved", httpErr(http.StatusConflict), http.StatusConflict},
		{"downstream 421 preserved", httpErr(http.StatusMisdirectedRequest), http.StatusMisdirectedRequest},
		{"downstream 422 preserved", httpErr(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity},
		{"downstream 503 preserved", httpErr(http.StatusServiceUnavailable), http.StatusServiceUnavailable},
		{"downstream 500 -> 502", httpErr(http.StatusInternalServerError), http.StatusBadGateway},
		{"transport error -> 502", errors.New("connection refused"), http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := receiverRPCErrorStatus(tc.err); got != tc.want {
				t.Fatalf("receiverRPCErrorStatus(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestDaemon_ConcurrentRoutingSnapshotReadsAndCOWMutations(t *testing.T) {
	d, err := New(Options{
		Name:   "recv-cow-race",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{
		{Name: "s1", Role: domain.RoleScheduler, Address: "127.0.0.1", Port: 7771, Active: true, SchedulerEpoch: 1},
		{Name: "s2", Role: domain.RoleScheduler, Address: "127.0.0.1", Port: 7772, Active: true, SchedulerEpoch: 2},
	}
	d.hostRoutes = map[string]string{
		"host-a": "http://127.0.0.1:7771",
		"host-b": "http://127.0.0.1:7772",
	}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				_, _ = d.routeHost("host-a")
				_, _ = d.routeHost("host-b")
				_, _ = d.routeHost("host-c")
				_ = d.activeSchedulerURLs()
				_ = d.schedEpochForURL("http://127.0.0.1:7771")
			}
		})
	}
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 100 {
			d.updateHostRoute("host-a", "http://127.0.0.1:7772")
			d.evictHostRoute("host-a", "http://127.0.0.1:7772")
		}
	}()
	go func() {
		defer wg.Done()
		for range 100 {
			d.updateHostRoute("host-c", "http://127.0.0.1:7772")
			d.evictHostRoute("host-c", "http://127.0.0.1:7772")
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			d.mu.Lock()
			d.rebuildRoutingSnapshotLocked()
			d.mu.Unlock()
		}
	}()
	wg.Wait()
}
