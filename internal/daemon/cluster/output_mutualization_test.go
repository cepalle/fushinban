// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/api"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func buildDiagReport(host, svc string, round int) string {
	idx := 0
	for i := 0; i < len(host); i++ {
		idx = idx*31 + int(host[i])
	}
	if idx < 0 {
		idx = -idx
	}
	var b strings.Builder
	// ~16 KiB per check: well above MinCompactBytes (512 B), MinCompressBytes (1024 B),
	// and PostgreSQL NOTIFY limit (7000 B), while keeping 24 hosts + 24 services fast in CI.
	// Using a unique per-(host,svc,round) marker guarantees cross-check repetition is partial, not exact.
	ts := fmt.Sprintf("2026-12-29T15:%02d:%02dZ", (idx+round)%60, (idx*7+round)%60)
	for line := range 110 {
		fmt.Fprintf(&b,
			"[%s] subsystem=storage.replication host=%s check=%s round=%d worker_pid=%d metric_iops=%d latency_ms=%d.%02d queue_depth=%d state=healthy detail=replicating_journal_segment_batch_from_primary_to_standby_ok\n",
			ts, host, svc, round, 2000+idx%500+line, 4000+idx%900+line, 12+(idx+line)%50, (idx*7+line)%100, 1+(idx+line)%16,
		)
	}
	fmt.Fprintf(&b, "END-MARKER host=%s check=%s round=%d\n", host, svc, round)
	return strings.TrimRight(b.String(), "\r\n")
}

func compileDiagPlugin(t *testing.T, dir string) string {
	t.Helper()
	srcPath := filepath.Join(dir, "diag_plugin.go")
	binName := "check_diag"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dir, binName)

	// Keep output format identical to buildDiagReport.
	src := `package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Println("UNKNOWN - missing args")
		os.Exit(3)
	}
	host := os.Args[1]
	svc := os.Args[2]
	roundFile := os.Args[3]
	round := 1
	if data, err := os.ReadFile(roundFile); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && n > 0 {
			round = n
		}
	}
	idx := 0
	for i := 0; i < len(host); i++ {
		idx = idx*31 + int(host[i])
	}
	if idx < 0 {
		idx = -idx
	}
	ts := fmt.Sprintf("2026-12-29T15:%02d:%02dZ", (idx+round)%60, (idx*7+round)%60)
	var b strings.Builder
	fmt.Fprintf(&b, "OK - %s %s round=%d healthy | iops=%d\n", host, svc, round, 4000+idx%900)
	for line := range 110 {
		fmt.Fprintf(&b,
			"[%s] subsystem=storage.replication host=%s check=%s round=%d worker_pid=%d metric_iops=%d latency_ms=%d.%02d queue_depth=%d state=healthy detail=replicating_journal_segment_batch_from_primary_to_standby_ok\n",
			ts, host, svc, round, 2000+idx%500+line, 4000+idx%900+line, 12+(idx+line)%50, (idx*7+line)%100, 1+(idx+line)%16,
		)
	}
	fmt.Fprintf(&b, "END-MARKER host=%s check=%s round=%d\n", host, svc, round)
	fmt.Print(b.String())
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatalf("write diag plugin source: %v", err)
	}
	cmd := exec.Command("go", "build", "-o", binPath, srcPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build diag plugin: %v\n%s", err, string(out))
	}
	return binPath
}

func TestAllInOne_OutputMutualizationEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "plugins")
	if err := os.MkdirAll(pluginDir, 0o750); err != nil {
		t.Fatal(err)
	}
	pluginBin := compileDiagPlugin(t, pluginDir)
	roundFile := filepath.Join(tmp, "round.txt")
	if err := os.WriteFile(roundFile, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const hostCount = 24
	var cfg strings.Builder
	cfg.WriteString(`
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name check_diag_host
	command_line ` + pluginBin + ` $HOSTNAME$ HOST ` + roundFile + `
}
define command {
	command_name check_diag_svc
	command_line ` + pluginBin + ` $HOSTNAME$ $SERVICEDESC$ ` + roundFile + `
}
`)
	hostNames := make([]string, hostCount)
	for i := range hostCount {
		name := fmt.Sprintf("diag-%02d", i+1)
		hostNames[i] = name
		fmt.Fprintf(&cfg, `
define host {
	host_name %s
	address 10.42.0.%d
	check_command check_diag_host
	check_interval 60
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
define service {
	host_name %s
	service_description Diag
	check_command check_diag_svc
	check_interval 60
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
`, name, i+1, name)
	}
	if err := os.WriteFile(filepath.Join(tmp, "diag.cfg"), []byte(cfg.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		st    store.Store = newMemoryStore(t)
		isPG  bool
		memSt *memory.Store
	)
	if dsn := os.Getenv("SHINKEN_TEST_DATABASE_URL"); dsn != "" {
		pg, cleanupPG := openIsolatedClusterPostgres(t, dsn)
		defer cleanupPG()
		st = pg
		isPG = true
	} else {
		memSt = st.(*memory.Store)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	aio, err := NewAllInOne(AllInOneOptions{
		ConfigDir:            tmp,
		Token:                "om-secret",
		MaxPlugins:           8,
		AllowExternalPlugins: true,
		AllowedPluginDir:     pluginDir,
		Store:                st,
		Logger:               logger,
	})
	if err != nil {
		t.Fatalf("NewAllInOne: %v", err)
	}

	// Capture every Broker SSE status event BEFORE checks start to verify eventbus payload stays < 7000 B.
	evCh, unsub := aio.Broker.Subscribe()
	defer unsub()
	var (
		evMu      sync.Mutex
		statusEvs int
		oversized []string
		evDone    = make(chan struct{})
	)
	go func() {
		defer close(evDone)
		for ev := range evCh {
			if ev.Type == string(domain.BrokHostStatus) || ev.Type == string(domain.BrokServiceStatus) {
				evMu.Lock()
				statusEvs++
				if len(ev.Data) >= 7000 {
					oversized = append(oversized, fmt.Sprintf("%s=%dB", ev.Type, len(ev.Data)))
				}
				evMu.Unlock()
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		unsub()
		<-evDone
	}()

	runDone := make(chan error, 1)
	go func() {
		runDone <- aio.Run(ctx)
	}()

	// Wait for all 24 hosts + 24 services to complete round 1 and persist into Store.
	totalRawBytes := 0
	for _, h := range hostNames {
		totalRawBytes += len(buildDiagReport(h, "HOST", 1))
		totalRawBytes += len(buildDiagReport(h, "Diag", 1))
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ready := true
		for _, h := range hostNames {
			hs, errH := st.GetHost(ctx, h)
			ss, errS := st.GetService(ctx, h, "Diag")
			if errH != nil || errS != nil || hs.State != domain.HostUp || ss.State != domain.ServiceOK ||
				!strings.Contains(hs.LongOutput, "round=1") || !strings.Contains(ss.LongOutput, "round=1") {
				ready = false
				break
			}
		}
		if ready {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	// Verify byte-for-byte round-trip for every host and service on round 1.
	for _, h := range hostNames {
		wantHost := buildDiagReport(h, "HOST", 1)
		gotH, err := st.GetHost(ctx, h)
		if err != nil {
			t.Fatalf("GetHost(%s): %v", h, err)
		}
		if gotH.LongOutput != wantHost {
			t.Fatalf("host %s LongOutput mismatch: got len=%d want len=%d", h, len(gotH.LongOutput), len(wantHost))
		}
		wantSvc := buildDiagReport(h, "Diag", 1)
		gotS, err := st.GetService(ctx, h, "Diag")
		if err != nil {
			t.Fatalf("GetService(%s, Diag): %v", h, err)
		}
		if gotS.LongOutput != wantSvc {
			t.Fatalf("service %s/Diag LongOutput mismatch: got len=%d want len=%d", h, len(gotS.LongOutput), len(wantSvc))
		}
	}

	// Verify Scheduler Approach 1 RAM reduction.
	schedPriv := aio.Scheduler.CompactedOutputPrivateBytes()
	ratio := float64(schedPriv) / float64(totalRawBytes)
	t.Logf("cluster (%s) round 1: raw=%d B, scheduler_private=%d B (ratio=%.3f, %.1fx)",
		map[bool]string{true: "postgres", false: "memory"}[isPG], totalRawBytes, schedPriv, ratio, float64(totalRawBytes)/float64(max(schedPriv, 1)))
	if ratio > 0.45 {
		t.Fatalf("expected scheduler CompactText RAM ratio <= 0.45, got %.3f (priv=%d raw=%d)", ratio, schedPriv, totalRawBytes)
	}
	if memSt != nil {
		memPriv := memSt.CompactedOutputPrivateBytes()
		memRatio := float64(memPriv) / float64(totalRawBytes)
		t.Logf("memory store round 1: private=%d B (ratio=%.3f, %.1fx)", memPriv, memRatio, float64(totalRawBytes)/float64(max(memPriv, 1)))
		if memRatio > 0.45 {
			t.Fatalf("expected memory store CompactText RAM ratio <= 0.45, got %.3f (priv=%d raw=%d)", memRatio, memPriv, totalRawBytes)
		}
	}

	// Verify Approach 2 dictionary was trained and persisted.
	dictStore, ok := st.(store.OutputDictionaryStore)
	if !ok {
		t.Fatalf("store %T missing OutputDictionaryStore", st)
	}
	var dicts []outputcodec.Dictionary
	dictDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(dictDeadline) {
		dicts, err = dictStore.ListOutputDictionaries(ctx)
		if err != nil {
			t.Fatalf("ListOutputDictionaries: %v", err)
		}
		if len(dicts) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(dicts) == 0 {
		t.Fatalf("expected at least 1 trained output dictionary after %d checks", hostCount*2)
	}
	t.Logf("trained %d dictionary(ies), first: id=%d family=%s kind=%s bytes=%d", len(dicts), dicts[0].ID, dicts[0].FamilyKey, dicts[0].Kind, len(dicts[0].Bytes))

	// Trigger round 2 on diag-01 and diag-01/Diag so the freshly trained dictionary is exercised too!
	if err := os.WriteFile(roundFile, []byte("2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := aio.Broker.SendCommand(ctx, domain.ExternalCommand{
		Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "diag-01", Author: "test",
	}); err != nil {
		t.Fatalf("force check host diag-01: %v", err)
	}
	if err := aio.Broker.SendCommand(ctx, domain.ExternalCommand{
		Kind: domain.CmdForceCheck, ObjectType: domain.ObjectService, HostName: "diag-01", ServiceDesc: "Diag", Author: "test",
	}); err != nil {
		t.Fatalf("force check svc diag-01/Diag: %v", err)
	}
	wantHostR2 := buildDiagReport("diag-01", "HOST", 2)
	wantSvcR2 := buildDiagReport("diag-01", "Diag", 2)
	r2Deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(r2Deadline) {
		gh, _ := st.GetHost(ctx, "diag-01")
		gs, _ := st.GetService(ctx, "diag-01", "Diag")
		if gh != nil && gs != nil && gh.LongOutput == wantHostR2 && gs.LongOutput == wantSvcR2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if gh, err := st.GetHost(ctx, "diag-01"); err != nil || gh.LongOutput != wantHostR2 {
		t.Fatalf("round 2 host diag-01 mismatch: err=%v len=%d want=%d", err, len(gh.LongOutput), len(wantHostR2))
	}
	if gs, err := st.GetService(ctx, "diag-01", "Diag"); err != nil || gs.LongOutput != wantSvcR2 {
		t.Fatalf("round 2 svc diag-01/Diag mismatch: err=%v len=%d want=%d", err, len(gs.LongOutput), len(wantSvcR2))
	}

	// Verify eventbus never saw oversized status events (< 7000 B) and dropped none.
	evMu.Lock()
	gotStatusEvs := statusEvs
	gotOversized := append([]string(nil), oversized...)
	evMu.Unlock()
	if gotStatusEvs == 0 {
		t.Fatal("expected broker SSE status events")
	}
	if len(gotOversized) > 0 {
		t.Fatalf("expected all Broker status SSE events < 7000 B, got oversized: %v", gotOversized)
	}
	if dropped := aio.Broker.DroppedPublish(); dropped != 0 {
		t.Fatalf("expected Broker.DroppedPublish() == 0, got %d", dropped)
	}

	// Verify HTTP API: lists omit long_output by default, ?include_long_output=true & details return verbatim.
	jwtSecret := strings.Repeat("k", 32)
	srv := api.NewServer(api.Options{
		Broker:         aio.Broker,
		Store:          st,
		AuthStore:      st,
		JWTSecret:      jwtSecret,
		LoginRateLimit: api.NewRateLimiter(100, time.Minute),
		OIDC:           &api.OIDCConfig{},
	})
	admin, err := st.CreateUser(ctx, store.User{Username: "admin", PasswordHash: "x", Role: "admin", DisplayName: "Admin"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	tok, _, err := api.NewAuthManager(jwtSecret, time.Hour).IssueToken(admin)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	doGet := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}

	var hostList []domain.HostStatus
	if err := json.Unmarshal(doGet("/api/v1/hosts?limit=100").Body.Bytes(), &hostList); err != nil {
		t.Fatalf("decode hosts list: %v", err)
	}
	for _, h := range hostList {
		if h.LongOutput != "" {
			t.Fatalf("GET /api/v1/hosts must omit long_output by default, got %d B on %s", len(h.LongOutput), h.Name)
		}
	}

	var hostListFull []domain.HostStatus
	if err := json.Unmarshal(doGet("/api/v1/hosts?limit=100&include_long_output=true").Body.Bytes(), &hostListFull); err != nil {
		t.Fatalf("decode hosts full list: %v", err)
	}
	foundR2 := false
	for _, h := range hostListFull {
		if h.Name == "diag-01" {
			foundR2 = true
			if h.LongOutput != wantHostR2 {
				t.Fatalf("include_long_output=true mismatch on diag-01: got len=%d want len=%d", len(h.LongOutput), len(wantHostR2))
			}
		}
	}
	if !foundR2 {
		t.Fatal("diag-01 missing from GET /api/v1/hosts?include_long_output=true")
	}

	var hostDetail struct {
		Host     domain.HostStatus      `json:"host"`
		Services []domain.ServiceStatus `json:"services"`
	}
	if err := json.Unmarshal(doGet("/api/v1/hosts/diag-01").Body.Bytes(), &hostDetail); err != nil {
		t.Fatalf("decode host detail: %v", err)
	}
	if hostDetail.Host.LongOutput != wantHostR2 {
		t.Fatalf("host detail long_output mismatch: got len=%d want len=%d", len(hostDetail.Host.LongOutput), len(wantHostR2))
	}
	for _, s := range hostDetail.Services {
		if s.LongOutput != "" {
			t.Fatalf("nested services in host detail must omit long_output, got %d B on %s", len(s.LongOutput), s.Description)
		}
	}

	var svcDetail struct {
		Service domain.ServiceStatus `json:"service"`
	}
	if err := json.Unmarshal(doGet("/api/v1/services/diag-01/Diag").Body.Bytes(), &svcDetail); err != nil {
		t.Fatalf("decode svc detail: %v", err)
	}
	if svcDetail.Service.LongOutput != wantSvcR2 {
		t.Fatalf("service detail long_output mismatch: got len=%d want len=%d", len(svcDetail.Service.LongOutput), len(wantSvcR2))
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("aio.Run error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("aio.Run did not shut down cleanly")
	}
}

func peerEndpointFromURL(t *testing.T, name string, role domain.DaemonRole, rawURL string) rpc.PeerEndpoint {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url %s: %v", rawURL, err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse port from %s: %v", rawURL, err)
	}
	return rpc.PeerEndpoint{Name: name, Role: role, Address: u.Hostname(), Port: port, Active: true}
}

func TestBrokerHealsOnLongOutputDesync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mem := newMemoryStore(t)
	defer mem.Close()

	wantLong := buildDiagReport("heal-h1", "HOST", 1)
	wantSHA := outputcodec.SHA256Hex(wantLong)
	now := time.Now().UTC().Truncate(time.Second)

	_, blob, ok := mem.OutputCodec().Encode(outputcodec.FamilyKey("host", "check_heal", ""), wantLong)
	if !ok {
		t.Fatal("encode zstd failed")
	}

	var calls atomic.Int32
	var afterZeros atomic.Int32
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/broks" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("after") == "0" {
			afterZeros.Add(1)
		}
		n := calls.Add(1)
		if n == 1 {
			// Emit an orphaned BrokLongOutputUnchanged referencing a non-existent row to trigger ErrLongOutputDesync.
			hp, _ := json.Marshal(domain.HostStatus{
				Name: "heal-h1", Realm: "All", State: domain.HostDown, Output: "orphaned",
				CheckCommand: "check_heal", SchedulerName: "sched-heal", UpdatedAt: now,
			})
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        5,
				SchedulerEpoch: 1,
				Broks: []domain.Brok{{
					Seq: 5, Type: domain.BrokHostStatus, Source: "sched-heal", Timestamp: now, Payload: hp,
					LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: wantSHA,
				}},
			})
			return
		}
		if n == 2 {
			// Healing replay starting at after=0 returns full InitialSync sidecar.
			initP, _ := json.Marshal(domain.InitialSyncPayload{
				SchedulerName: "sched-heal",
				Hosts: []domain.HostStatus{{
					Name: "heal-h1", Realm: "All", State: domain.HostUp, Output: "healed",
					CheckCommand: "check_heal", SchedulerName: "sched-heal", UpdatedAt: now,
				}},
				HostLongSidecars: []domain.LongOutputSidecar{{
					Mode: domain.BrokLongOutputZstd, DictID: 0, SHA256: wantSHA, Blob: blob,
				}},
			})
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        6,
				SchedulerEpoch: 1,
				Broks: []domain.Brok{{
					Seq: 6, Type: domain.BrokInitialSync, Source: "sched-heal", Timestamp: now, Payload: initP,
				}},
			})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 6, SchedulerEpoch: 1})
	}))
	defer schedSrv.Close()

	brk, err := broker.New(broker.Options{
		Name:   "brk-heal",
		Token:  "heal-tok",
		Store:  mem,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	cli := rpc.NewClient("heal-tok", 5*time.Second)
	cli.SetRole(string(domain.RoleArbiter))
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		Active:      true,
		ConfigHash:  "heal-v1",
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{peerEndpointFromURL(t, "sched-heal", domain.RoleScheduler, schedSrv.URL)},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- brk.Run(ctx) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := mem.GetHost(ctx, "heal-h1"); err == nil && h.Output == "healed" && h.LongOutput == wantLong {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-runDone

	h, err := mem.GetHost(context.Background(), "heal-h1")
	if err != nil || h.Output != "healed" || h.LongOutput != wantLong {
		t.Fatalf("expected healed host with full LongOutput, got h=%+v err=%v (calls=%d afterZeros=%d)", h, err, calls.Load(), afterZeros.Load())
	}
	if afterZeros.Load() < 2 {
		t.Fatalf("expected broker to reset cursor and re-request after=0 at least twice, got %d", afterZeros.Load())
	}
}

type capturingBrokModule struct {
	mu    sync.Mutex
	broks []domain.Brok
}

func (m *capturingBrokModule) Name() string                               { return "capture-plain" }
func (m *capturingBrokModule) Init(context.Context, map[string]any) error { return nil }
func (m *capturingBrokModule) Close() error                               { return nil }
func (m *capturingBrokModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	m.mu.Lock()
	m.broks = append(m.broks, broks...)
	m.mu.Unlock()
	return nil
}

func TestBrokerJsonFileModuleReceivesPlainLongOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mem := newMemoryStore(t)
	defer mem.Close()

	wantLong := buildDiagReport("mod-h1", "HOST", 1)
	wantSHA := outputcodec.SHA256Hex(wantLong)
	now := time.Now().UTC().Truncate(time.Second)

	_, blob, ok := mem.OutputCodec().Encode(outputcodec.FamilyKey("host", "check_mod", ""), wantLong)
	if !ok {
		t.Fatal("encode zstd failed")
	}

	var sent atomic.Bool
	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/broks" {
			http.NotFound(w, r)
			return
		}
		if sent.CompareAndSwap(false, true) {
			hp1, _ := json.Marshal(domain.HostStatus{
				Name: "mod-h1", Realm: "All", State: domain.HostUp, Output: "out-1",
				CheckCommand: "check_mod", SchedulerName: "sched-mod", UpdatedAt: now,
			})
			hp2, _ := json.Marshal(domain.HostStatus{
				Name: "mod-h1", Realm: "All", State: domain.HostDown, Output: "out-2",
				CheckCommand: "check_mod", SchedulerName: "sched-mod", UpdatedAt: now.Add(time.Second),
			})
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				LastSeq:        2,
				SchedulerEpoch: 1,
				Broks: []domain.Brok{
					{Seq: 1, Type: domain.BrokHostStatus, Source: "sched-mod", Timestamp: now, Payload: hp1,
						LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: 0, LongOutputSHA256: wantSHA, LongOutputBlob: blob},
					{Seq: 2, Type: domain.BrokHostStatus, Source: "sched-mod", Timestamp: now.Add(time.Second), Payload: hp2,
						LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: wantSHA},
				},
			})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 2, SchedulerEpoch: 1})
	}))
	defer schedSrv.Close()

	mod := &capturingBrokModule{}
	brk, err := broker.New(broker.Options{
		Name:   "brk-mod",
		Token:  "mod-tok",
		Store:  mem,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := brk.RegisterModule(mod); err != nil {
		t.Fatalf("RegisterModule: %v", err)
	}
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	cli := rpc.NewClient("mod-tok", 5*time.Second)
	cli.SetRole(string(domain.RoleArbiter))
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		Active:      true,
		ConfigHash:  "mod-v1",
		LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{peerEndpointFromURL(t, "sched-mod", domain.RoleScheduler, schedSrv.URL)},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- brk.Run(ctx) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mod.mu.Lock()
		n := len(mod.broks)
		mod.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-runDone

	mod.mu.Lock()
	defer mod.mu.Unlock()
	if len(mod.broks) < 2 {
		t.Fatalf("expected module to receive 2 broks, got %d", len(mod.broks))
	}
	for i, b := range mod.broks[:2] {
		if b.LongOutputMode != "" || len(b.LongOutputBlob) != 0 {
			t.Fatalf("module brok %d still had sidecar metadata: mode=%q blob=%d", i, b.LongOutputMode, len(b.LongOutputBlob))
		}
		var hs domain.HostStatus
		if err := json.Unmarshal(b.Payload, &hs); err != nil {
			t.Fatal(err)
		}
		if hs.LongOutput != wantLong {
			t.Fatalf("module brok %d LongOutput mismatch: got len=%d want len=%d", i, len(hs.LongOutput), len(wantLong))
		}
	}
}
