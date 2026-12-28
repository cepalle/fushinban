// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

type mockOutbox struct {
	mu         sync.Mutex
	entries    map[string]OutboxEntry
	delivered  []string
	deadLetter []string
	retries    int
}

func newMockOutbox() *mockOutbox {
	return &mockOutbox{entries: make(map[string]OutboxEntry)}
}

func (m *mockOutbox) EnqueueOutbox(_ context.Context, entry OutboxEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[entry.ID] = entry
	return nil
}

func (m *mockOutbox) MarkOutboxDelivered(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[id]; ok {
		e.Status = "delivered"
		m.entries[id] = e
	}
	m.delivered = append(m.delivered, id)
	return nil
}

func (m *mockOutbox) MarkOutboxRetry(_ context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retries++
	if e, ok := m.entries[id]; ok {
		e.Attempts++
		e.LastError = lastErr
		e.NextAttemptAt = nextAttempt
		if deadLetter {
			e.Status = "dead_letter"
		}
		m.entries[id] = e
	}
	if deadLetter {
		m.deadLetter = append(m.deadLetter, id)
	}
	return nil
}

func (m *mockOutbox) LoadPendingOutbox(_ context.Context, schedulerName string, limit int) ([]OutboxEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OutboxEntry
	for _, e := range m.entries {
		if e.Status == "pending" && (schedulerName == "" || e.SchedulerName == schedulerName) {
			out = append(out, e)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *mockOutbox) LoadPendingOutboxForHosts(_ context.Context, hostNames []string, limit int) ([]OutboxEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := make(map[string]bool, len(hostNames))
	for _, h := range hostNames {
		want[h] = true
	}
	var out []OutboxEntry
	for _, e := range m.entries {
		if e.Status == "pending" && want[e.Request.HostName] {
			out = append(out, e)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func TestScheduler_FailClosedTLS(t *testing.T) {
	_, err := New(Options{
		Name: "sched-bad-tls",
		TLS: rpc.TLSConfig{
			CertFile: "/nonexistent/cert.pem",
			KeyFile:  "/nonexistent/key.pem",
			CAFile:   "/nonexistent/ca.pem",
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected scheduler.New to fail closed on invalid TLS config")
	}
}

func TestScheduler_EpochFencingSelfFencingAndInactiveGuards(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{
		Name:              "sched-fence",
		Realm:             "All",
		Clock:             clk,
		HeartbeatLeaseTTL: 10 * time.Second,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{
			{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Realm: "All"},
		},
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
	}

	// Accept initial epoch (leader=2, sched=5).
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		Slice:          slice,
		LeaderEpoch:    2,
		SchedulerEpoch: 5,
	}); err != nil {
		t.Fatalf("ApplyConfig initial epoch: %v", err)
	}

	// Stale LeaderEpoch rejected with ErrStaleEpoch and HTTP 409 Conflict.
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "h-stale-leader",
		Active:         true,
		Slice:          slice,
		LeaderEpoch:    1,
		SchedulerEpoch: 5,
	}); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("expected ErrStaleEpoch for stale LeaderEpoch, got %v", err)
	}

	h := s.Handler()
	rawStale, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:     "h-stale-sched",
		Active:         true,
		Slice:          slice,
		LeaderEpoch:    2,
		SchedulerEpoch: 4,
	})
	rec := httptest.NewRecorder()
	staleReq := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(rawStale))
	staleReq.RemoteAddr = "127.0.0.1:1234"
	h.ServeHTTP(rec, staleReq)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 for stale SchedulerEpoch, got %d: %s", rec.Code, rec.Body.String())
	}

	// Arbiter ping refreshes heartbeat lease before TTL expires.
	clk.Advance(8 * time.Second)
	pingRec := httptest.NewRecorder()
	pingReq := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
	pingReq.RemoteAddr = "127.0.0.1:1234"
	pingReq.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("GET /rpc/ping status %d", pingRec.Code)
	}
	var pingResp rpc.PingResponse
	_ = json.Unmarshal(pingRec.Body.Bytes(), &pingResp)
	if pingResp.LeaderEpoch != 2 || pingResp.SchedulerEpoch != 5 || !pingResp.Info.Active {
		t.Fatalf("unexpected ping response: %+v", pingResp)
	}

	clk.Advance(6 * time.Second) // 6s since last ping (< 10s TTL) -> still active!
	s.tick()
	if !s.Active() {
		t.Fatal("expected scheduler still active within refreshed heartbeat lease TTL")
	}

	// Advance past 10s without Arbiter contact -> watchdog self-fences and clears queues!
	clk.Advance(11 * time.Second)
	s.tick()
	if s.Active() {
		t.Fatal("expected self-fencing watchdog to demote scheduler after lease TTL expiry")
	}
	if s.Info().Stats.ChecksScheduled != 0 || s.Info().Stats.ChecksInFlight != 0 {
		t.Fatalf("expected demotion to clear active queues, got %+v", s.Info().Stats)
	}

	// Verify ALL live handlers reject requests with 503 when inactive!
	endpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/rpc/checks/lease", rpc.LeaseChecksRequest{PollerName: "p1", Max: 5}},
		{http.MethodPost, "/rpc/checks/results", rpc.SubmitResultsRequest{PollerName: "p1"}},
		{http.MethodPost, "/rpc/actions/lease", rpc.LeaseActionsRequest{ReactionnerName: "r1", Max: 5}},
		{http.MethodPost, "/rpc/actions/results", rpc.SubmitActionResultsRequest{ReactionnerName: "r1"}},
		{http.MethodPost, "/rpc/command", domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "h1"}},
		{http.MethodPost, "/rpc/passive", rpc.PassiveCheckRequest{HostName: "h1", ExitCode: 0, Output: "OK"}},
		{http.MethodGet, "/rpc/broks?after=0&limit=10", nil},
	}
	for _, ep := range endpoints {
		var rdr io.Reader
		if ep.body != nil {
			b, _ := json.Marshal(ep.body)
			rdr = bytes.NewReader(b)
		}
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(ep.method, ep.path, rdr)
		req.RemoteAddr = "127.0.0.1:1234"
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on inactive %s %s, got %d: %s", ep.method, ep.path, rr.Code, rr.Body.String())
		}
	}
}

func TestScheduler_MultiBrokerFailoverHydrationRebalanceAndDowntimeExpiry(t *testing.T) {
	ctx := context.Background()
	const tok = "hyd-ha-tok"
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

	st := memory.New()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "h1", State: domain.HostUp, StateType: domain.StateHard, Output: "UP h1",
		ActiveChecksEnabled: true, PassiveChecksEnabled: false, NotificationsEnabled: true, EventHandlerEnabled: true,
		InDowntime: true, DowntimeDepth: 1, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "h2", State: domain.HostDown, StateType: domain.StateHard, Output: "DOWN h2 retained",
		ActiveChecksEnabled: true, PassiveChecksEnabled: false, NotificationsEnabled: true, EventHandlerEnabled: false,
		Acknowledged: true, UpdatedAt: now,
	})
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-exp", ObjectType: domain.ObjectHost, HostName: "h1", Author: "ops", Comment: "short",
		StartTime: now.Add(-10 * time.Minute), EndTime: now.Add(5 * time.Minute), Active: true,
	})

	deadBroker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer deadBroker.Close()

	brk, err := broker.New(broker.Options{Name: "broker-2", Token: tok, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	goodBroker := httptest.NewServer(brk.Handler())
	defer goodBroker.Close()

	clk := clock.NewFake(now)
	s, err := New(Options{Name: "sched-1", Token: tok, Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	h1Cfg := domain.Host{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, EventHandlerEnabled: false, Realm: "All", HostGroups: []string{"web"}, CustomVars: map[string]string{"_ENV": "prod"}}
	h2Cfg := domain.Host{Name: "h2", Address: "10.0.0.2", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, EventHandlerEnabled: true, Realm: "All"}

	// BrokerURL is deadBroker, Peers.Brokers includes goodBroker -> must fail over and hydrate h1!
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice: &domain.RealmConfigSlice{
			Realm:    "All",
			Hosts:    []domain.Host{h1Cfg},
			Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		},
		Peers: rpc.PeerDirectory{
			BrokerURL: deadBroker.URL,
			Brokers: []rpc.PeerEndpoint{
				{Name: "broker-1", Role: domain.RoleBroker, Address: deadBroker.URL, Active: true},
				{Name: "broker-2", Role: domain.RoleBroker, Address: goodBroker.URL, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig multi-broker failover: %v", err)
	}

	// Verify PassiveChecksEnabled & EventHandlerEnabled retained AND no slice/map aliasing!
	h1 := s.hosts["h1"]
	if h1.State != domain.HostUp || h1.PassiveChecksEnabled != false || h1.EventHandlerEnabled != true {
		t.Fatalf("expected PassiveChecksEnabled=false and EventHandlerEnabled=true retained, got %+v", h1)
	}
	h1.HostGroups[0] = "mutated"
	h1.CustomVars["_ENV"] = "mutated"
	if s.hostCfg["h1"].HostGroups[0] != "web" || s.hostCfg["h1"].CustomVars["_ENV"] != "prod" {
		t.Fatal("HostStatus aliased Host config slices/maps!")
	}

	// Hydrated downtime expires on tick() because hasActiveDowntime + activeHostDowntimes were populated!
	// Refresh Arbiter heartbeat after advancing 6m so self-fencing watchdog stays healthy.
	clk.Advance(6 * time.Minute)
	s.touchArbiterContact()
	s.tick()
	if s.hosts["h1"].InDowntime || s.hosts["h1"].DowntimeDepth != 0 {
		t.Fatalf("expected hydrated downtime to clear after expiry tick, got inDowntime=%v depth=%d", s.hosts["h1"].InDowntime, s.hosts["h1"].DowntimeDepth)
	}

	// Rebalance while already active: Scheduler acquires h2 -> must hydrate h2 without wiping h1!
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-2",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice: &domain.RealmConfigSlice{
			Realm:    "All",
			Hosts:    []domain.Host{h1Cfg, h2Cfg},
			Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		},
		Peers: rpc.PeerDirectory{BrokerURL: goodBroker.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig rebalance: %v", err)
	}
	if s.hosts["h1"].InDowntime {
		t.Fatal("rebalance should preserve live in-RAM state for already-owned host h1")
	}
	if s.hosts["h2"].State != domain.HostDown || !s.hosts["h2"].Acknowledged || s.hosts["h2"].PassiveChecksEnabled != false {
		t.Fatalf("rebalance did not hydrate newly acquired host h2: %+v", s.hosts["h2"])
	}
}

func TestScheduler_FetchBroksAfterZeroAndPassive421AndFSMDepsAndArgs(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{
		Name:     "sched-broks",
		MaxBroks: 8,
		Clock:    clk,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-b",
		Active:         true,
		LeaderEpoch:    3,
		SchedulerEpoch: 7,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "chk", CommandLine: `builtin://check_dummy 0 "$HOSTOUTPUT$"`},
				{Name: "notify", CommandLine: `builtin://notify_log --msg "$SERVICEOUTPUT$" --host "$HOSTNAME$"`},
			},
			Contacts: []domain.Contact{
				{Name: "c1", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"}},
				{Name: "c-esc", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"}},
			},
			ContactGroups: []domain.ContactGroup{
				{Name: "tier2", Members: []string{"c-esc"}},
			},
			Hosts: []domain.Host{
				{Name: "master", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "Europe"},
				{Name: "child", Address: "10.0.0.2", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "US"},
			},
			Services: []domain.Service{
				{HostName: "master", Description: "API", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "Europe"},
			},
			HostDependencies: []domain.HostDependency{
				{HostName: "master", DependentHostName: "child", ExecutionFailureCriteria: []string{"d"}, NotificationFailureCriteria: []string{"d"}},
			},
			ServiceEscalations: []domain.ServiceEscalation{
				{HostName: "master", ServiceDescription: "API", FirstNotification: 1, LastNotification: 0, ContactGroups: []string{"tier2"}},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Realm filtering in LeaseChecksForRealm: Europe poller must NOT lease US host "child".
	clk.Advance(5 * time.Second)
	euChecks := s.LeaseChecksForRealm("poller-eu", "Europe", 10)
	for _, c := range euChecks {
		if c.HostName == "child" {
			t.Fatalf("Europe poller unexpectedly leased US host check: %+v", c)
		}
		if len(c.CommandArgs) == 0 {
			t.Fatalf("expected macro.ResolveArgs to populate CheckRequest.CommandArgs: %+v", c)
		}
	}

	// Passive check for unowned host returns HTTP 421 Misdirected Request.
	rawUnowned, _ := json.Marshal(rpc.PassiveCheckRequest{HostName: "unknown-host", ExitCode: 0, Output: "OK"})
	rec := httptest.NewRecorder()
	pasReq := httptest.NewRequest(http.MethodPost, "/rpc/passive", bytes.NewReader(rawUnowned))
	pasReq.RemoteAddr = "127.0.0.1:1234"
	s.Handler().ServeHTTP(rec, pasReq)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("expected HTTP 421 for unowned host passive check, got %d: %s", rec.Code, rec.Body.String())
	}

	// Mark master DOWN -> child notifications and active execution must be suppressed by HostDependency!
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "master",
		ExitCode: 2, Output: "DOWN",
	}); err != nil {
		t.Fatalf("passive master DOWN: %v", err)
	}
	_ = s.LeaseActions("r1", 10) // drain master notification

	// Attempt to lease US child check -> execution suppressed by master DOWN dependency!
	usChecks := s.LeaseChecksForRealm("poller-us", "US", 10)
	if len(usChecks) != 0 {
		t.Fatalf("expected child check execution suppressed while master is DOWN, got %+v", usChecks)
	}
	// Passive child DOWN -> notification suppressed by master DOWN dependency!
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "child",
		ExitCode: 2, Output: "DOWN",
	}); err != nil {
		t.Fatalf("passive child DOWN: %v", err)
	}
	if acts := s.LeaseActions("r1", 10); len(acts) != 0 {
		t.Fatalf("expected child notification suppressed by HostDependency, got %+v", acts)
	}

	// Trigger master/API CRITICAL with malicious shell/quote output -> escalation resolves tier2 ContactGroup (c-esc)
	// AND CommandArgs keeps untrusted output in ONE single argv element!
	evilOut := `CRITICAL " --inject --flag $(rm -rf /)`
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "master", ServiceDesc: "API",
		ExitCode: 2, Output: evilOut, PerfdataRaw: "latency=99ms",
	}); err != nil {
		t.Fatalf("passive API CRIT: %v", err)
	}
	acts := s.LeaseActionsForRealm("r-eu", "Europe", 10)
	if len(acts) != 1 || acts[0].ContactName != "c-esc" {
		t.Fatalf("expected ServiceEscalation ContactGroup tier2 -> c-esc, got %+v", acts)
	}
	wantArgs := []string{"builtin://notify_log", "--msg", evilOut, "--host", "master"}
	if len(acts[0].CommandArgs) != len(wantArgs) {
		t.Fatalf("CommandArgs split untrusted output! got=%#v want=%#v", acts[0].CommandArgs, wantArgs)
	}
	for i := range wantArgs {
		if acts[0].CommandArgs[i] != wantArgs[i] {
			t.Fatalf("CommandArgs[%d]=%q want=%q", i, acts[0].CommandArgs[i], wantArgs[i])
		}
	}

	// Emit enough broks to wrap MaxBroks=8 ring buffer, then verify FetchBroks(after=0)
	// returns ONLY 1 clean BrokInitialSync with Reset=true, LastSeq=brokSeq, and epochs!
	for range 12 {
		_ = s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "master", ServiceDesc: "API",
			ExitCode: 2, Output: "still crit", PerfdataRaw: "latency=100ms",
		})
	}
	zeroResp := s.FetchBroks(0, 100)
	if !zeroResp.Reset || len(zeroResp.Broks) != 1 || zeroResp.Broks[0].Type != domain.BrokInitialSync {
		t.Fatalf("expected FetchBroks(0) to return 1 clean BrokInitialSync with Reset=true, got %+v", zeroResp)
	}
	if zeroResp.LeaderEpoch != 3 || zeroResp.SchedulerEpoch != 7 || zeroResp.LastSeq == 0 || zeroResp.Broks[0].Seq != zeroResp.LastSeq {
		t.Fatalf("unexpected epochs/seq on FetchBroks(0): %+v", zeroResp)
	}
}

func TestScheduler_PerCheckLeaseDeadlineStaleRejectionAndBoundedNotificationRetries(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	ob := newMockOutbox()

	s, err := New(Options{
		Name:                    "sched-leases",
		Clock:                   clk,
		MaxActionQueue:          2,
		MaxNotificationAttempts: 5,
		Outbox:                  ob,
		Logger:                  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "cfg-l",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "slow_chk", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify", CommandLine: "builtin://notify_log"},
			},
			Contacts: []domain.Contact{
				{Name: "c1", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}},
			},
			Hosts: []domain.Host{
				{Name: "slow-h", Address: "10.0.0.1", CheckCommand: "slow_chk", CheckTimeout: 60 * time.Second, CheckInterval: 2 * time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "All"},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Lease slow check (CheckTimeout=60s -> lease deadline = 70s, NOT 30s!).
	clk.Advance(5 * time.Second)
	leased := s.LeaseChecks("p1", 10)
	if len(leased) != 1 {
		t.Fatalf("expected 1 leased check, got %d", len(leased))
	}

	// At +40s (>30s default, <70s per-check deadline): must NOT expire!
	clk.Advance(40 * time.Second)
	s.tick()
	if again := s.LeaseChecks("p2", 10); len(again) != 0 {
		t.Fatalf("slow check prematurely expired before CheckTimeout+10s: %+v", again)
	}

	// Unleased / stale RequestID must be rejected and increment StaleResults counter.
	s.SubmitResults([]domain.CheckResult{{
		RequestID: "chk-nonexistent", ObjectType: domain.ObjectHost, HostName: "slow-h",
		ExitCode: 2, Output: "FAKE DOWN", CheckTime: clk.Now(),
	}})
	if s.StaleResults() != 1 || s.hosts["slow-h"].State != domain.HostPending {
		t.Fatalf("expected stale result rejected (stale=%d, state=%s)", s.StaleResults(), s.hosts["slow-h"].State)
	}

	// Valid RequestID transitions host to DOWN and queues 1 notification + Outbox record!
	s.SubmitResults([]domain.CheckResult{{
		RequestID: leased[0].ID, ObjectType: domain.ObjectHost, HostName: "slow-h",
		ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(),
	}})
	if s.hosts["slow-h"].State != domain.HostDown {
		t.Fatalf("expected slow-h DOWN, got %s", s.hosts["slow-h"].State)
	}

	// Let notification lease expire 5 times -> must dead-letter on 5th attempt and STOP spamming!
	for attempt := 1; attempt <= 5; attempt++ {
		acts := s.LeaseActions("react-1", 10)
		if len(acts) != 1 {
			t.Fatalf("attempt %d: expected 1 leased action, got %d", attempt, len(acts))
		}
		clk.Advance(35 * time.Second)
		s.tick()
	}
	if s.DeadLetterActions() != 1 {
		t.Fatalf("expected 1 dead-lettered notification after 5 attempts, got %d", s.DeadLetterActions())
	}
	if acts := s.LeaseActions("react-1", 10); len(acts) != 0 {
		t.Fatalf("dead-lettered notification was re-queued! got %+v", acts)
	}
	ob.mu.Lock()
	if len(ob.deadLetter) != 1 {
		t.Fatalf("expected 1 outbox dead-letter callback, got %v", ob.deadLetter)
	}
	ob.mu.Unlock()

	// Verify bounded MaxActionQueue=2 sheds excess actions cleanly.
	for range 4 {
		_ = s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "slow-h",
			Author: "ops", Comment: "spam", Notify: true,
		})
	}
	if s.DroppedActions() < 2 {
		t.Fatalf("expected bounded actionBuf(cap=2) to shed excess actions, dropped=%d", s.DroppedActions())
	}
}

func TestScheduler_ConcurrentPingAndApplyConfigRaceFree(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	s, err := New(Options{Name: "sched-race", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm:    "All",
		Hosts:    []domain.Host{{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"}},
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
	}

	var wg sync.WaitGroup
	var stop atomic.Bool
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				_ = s.Info()
				_ = s.FetchBroks(0, 10)
			}
		}()
	}
	for i := int64(1); i <= 10; i++ {
		if err := s.ApplyConfig(rpc.PushConfigRequest{
			ConfigHash:     "cfg",
			Active:         true,
			Slice:          slice,
			LeaderEpoch:    i,
			SchedulerEpoch: i,
		}); err != nil {
			t.Fatalf("ApplyConfig %d: %v", i, err)
		}
		_ = s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1",
			ExitCode: int(i % 2), Output: "toggle",
		})
	}
	stop.Store(true)
	wg.Wait()
}
