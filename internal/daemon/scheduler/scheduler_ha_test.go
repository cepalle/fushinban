// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	// Arbiter ping WITHOUT ?leader_epoch= when cur > 0 must NOT refresh watchdog contact.
	clk.Advance(8 * time.Second)
	noEpochPingRec := httptest.NewRecorder()
	noEpochPingReq := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
	noEpochPingReq.RemoteAddr = "127.0.0.1:1234"
	noEpochPingReq.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	h.ServeHTTP(noEpochPingRec, noEpochPingReq)
	if noEpochPingRec.Code != http.StatusOK {
		t.Fatalf("GET /rpc/ping (no epoch) status %d", noEpochPingRec.Code)
	}
	lastContactBefore := s.lastArbiterContactNano.Load()

	// Arbiter ping WITH valid ?leader_epoch=2 refreshes heartbeat lease before TTL expires.
	pingRec := httptest.NewRecorder()
	pingReq := httptest.NewRequest(http.MethodGet, "/rpc/ping?leader_epoch=2", nil)
	pingReq.RemoteAddr = "127.0.0.1:1234"
	pingReq.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("GET /rpc/ping status %d", pingRec.Code)
	}
	if s.lastArbiterContactNano.Load() <= lastContactBefore {
		t.Fatal("expected ping with ?leader_epoch=2 to refresh watchdog contact")
	}
	var pingResp rpc.PingResponse
	_ = json.Unmarshal(pingRec.Body.Bytes(), &pingResp)
	if pingResp.LeaderEpoch != 2 || pingResp.SchedulerEpoch != 5 || !pingResp.Info.Active {
		t.Fatalf("unexpected ping response: %+v", pingResp)
	}

	// Verify epoch 0 is rejected with 409 Conflict once promoted to leader=2, sched=5.
	for _, tc := range []struct {
		name string
		path string
		body any
	}{
		{"lease-checks-zero-leader", "/rpc/checks/lease", rpc.LeaseChecksRequest{PollerName: "p1", Max: 1, LeaderEpoch: 0, SchedulerEpoch: 5}},
		{"lease-checks-zero-sched", "/rpc/checks/lease", rpc.LeaseChecksRequest{PollerName: "p1", Max: 1, LeaderEpoch: 2, SchedulerEpoch: 0}},
		{"submit-results-zero-leader", "/rpc/checks/results", rpc.SubmitResultsRequest{PollerName: "p1", LeaderEpoch: 0, SchedulerEpoch: 5}},
		{"command-zero-leader", "/rpc/command", rpc.CommandRequest{ExternalCommand: domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "h1"}, LeaderEpoch: 0, SchedulerEpoch: 5}},
		{"passive-zero-sched", "/rpc/passive", rpc.PassiveCheckRequest{HostName: "h1", ExitCode: 0, Output: "OK", LeaderEpoch: 2, SchedulerEpoch: 0}},
	} {
		b, _ := json.Marshal(tc.body)
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(b))
		req.RemoteAddr = "127.0.0.1:1234"
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusConflict {
			t.Fatalf("%s: expected 409 Conflict, got %d: %s", tc.name, rr.Code, rr.Body.String())
		}
	}

	// Verify missing ?leader_epoch= truly cannot save the scheduler from self-fencing.
	clk.Advance(8 * time.Second)
	staleNoEpoch := httptest.NewRecorder()
	staleNoEpochReq := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
	staleNoEpochReq.RemoteAddr = "127.0.0.1:1234"
	staleNoEpochReq.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	h.ServeHTTP(staleNoEpoch, staleNoEpochReq)
	clk.Advance(3 * time.Second) // 11s since last valid epoch-2 ping (>10s TTL)
	s.tick()
	if !s.arbiterSilent {
		t.Fatal("expected missing ?leader_epoch= ping NOT to count as news from the arbiter")
	}
	// Checks go on without the arbiter. Alerts do not: nothing proves that no other scheduler
	// took over, and this one has no register to ask.
	if !s.Active() || len(s.LeaseChecks("p1", 10)) != 1 {
		t.Fatal("expected checks to go on while the arbiter is silent")
	}
	s.mu.Lock()
	mayAlert := s.mayAlertLocked(clk.Now())
	s.mu.Unlock()
	if mayAlert {
		t.Fatal("expected alerts to be held while the arbiter is silent")
	}

	// Re-promote with PushConfigRequest.HeartbeatLeaseTTL=20s (when Options.HeartbeatLeaseTTL is unset).
	s2, err := New(Options{
		Name:   "sched-adopt-ttl",
		Realm:  "All",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New s2: %v", err)
	}
	if err := s2.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:        "h-ttl",
		Active:            true,
		Slice:             slice,
		HeartbeatLeaseTTL: 20 * time.Second,
		LeaderEpoch:       1,
		SchedulerEpoch:    1,
	}); err != nil {
		t.Fatalf("ApplyConfig adopt TTL: %v", err)
	}
	clk.Advance(16 * time.Second) // > 15s default, < 20s adopted TTL
	s2.tick()
	if s2.arbiterSilent {
		t.Fatal("expected the adopted 20s HeartbeatLeaseTTL to replace the default")
	}
	clk.Advance(5 * time.Second) // 21s >= 20s adopted TTL
	s2.tick()
	if !s2.arbiterSilent || !s2.Active() {
		t.Fatal("expected the arbiter to be reported silent after 20s, without stopping checks")
	}

	// Verify DaemonAuthMiddleware fails closed when shared token is configured and X-Shinken-Role is omitted.
	sAuth, err := New(Options{Name: "sched-auth", Token: "shared-secret", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sAuth: %v", err)
	}
	authRec := httptest.NewRecorder()
	authReq := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader([]byte(`{}`)))
	authReq.Header.Set(rpc.TokenHeader, "shared-secret")
	sAuth.Handler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusUnauthorized && authRec.Code != http.StatusForbidden {
		t.Fatalf("expected 401/403 when X-Shinken-Role omitted with shared token, got %d", authRec.Code)
	}

	// Verify live handlers reject requests with 503 when inactive. Reports about alerts are the
	// exception: only the scheduler that handed them over knows what they are about.
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h1", LeaderEpoch: 2, SchedulerEpoch: 6}); err != nil {
		t.Fatalf("demote: %v", err)
	}
	endpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/rpc/checks/lease", rpc.LeaseChecksRequest{PollerName: "p1", Max: 5}},
		{http.MethodPost, "/rpc/checks/results", rpc.SubmitResultsRequest{PollerName: "p1"}},
		{http.MethodPost, "/rpc/actions/lease", rpc.LeaseActionsRequest{ReactionnerName: "r1", Max: 5}},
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

	// Verify PassiveChecksEnabled & EventHandlerEnabled retained AND caller slice/map isolation!
	h1 := s.hosts["h1"]
	if h1.State != domain.HostUp || h1.PassiveChecksEnabled != false || h1.EventHandlerEnabled != true {
		t.Fatalf("expected PassiveChecksEnabled=false and EventHandlerEnabled=true retained, got %+v", h1)
	}
	h1Cfg.HostGroups[0] = "mutated"
	h1Cfg.CustomVars["_ENV"] = "mutated"
	if s.hostCfg["h1"].HostGroups[0] != "web" || s.hostCfg["h1"].CustomVars["_ENV"] != "prod" ||
		h1.HostGroups[0] != "web" || h1.CustomVars["_ENV"] != "prod" {
		t.Fatal("Scheduler aliased caller Host config slices/maps!")
	}
	h1Cfg.HostGroups[0] = "web"
	h1Cfg.CustomVars["_ENV"] = "prod"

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
				{Name: "master", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "Europe"},
				{Name: "child", Address: "10.0.0.2", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "US"},
			},
			Services: []domain.Service{
				{HostName: "master", Description: "API", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "Europe"},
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

	// Passive check with epoch 0 rejected with 409 once promoted to leader=3, sched=7.
	rawZeroEpoch, _ := json.Marshal(rpc.PassiveCheckRequest{HostName: "unknown-host", ExitCode: 0, Output: "OK"})
	zeroRec := httptest.NewRecorder()
	zeroReq := httptest.NewRequest(http.MethodPost, "/rpc/passive", bytes.NewReader(rawZeroEpoch))
	zeroReq.RemoteAddr = "127.0.0.1:1234"
	s.Handler().ServeHTTP(zeroRec, zeroReq)
	if zeroRec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 for epoch-0 passive check on promoted scheduler, got %d: %s", zeroRec.Code, zeroRec.Body.String())
	}

	// Passive check for unowned host with current epochs returns HTTP 421 Misdirected Request.
	rawUnowned, _ := json.Marshal(rpc.PassiveCheckRequest{HostName: "unknown-host", ExitCode: 0, Output: "OK", LeaderEpoch: 3, SchedulerEpoch: 7})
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

	// While master is DOWN, Wave 1 FSM suppresses service problem notifications on master.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "master", ServiceDesc: "API",
		ExitCode: 2, Output: "suppressed while host down",
	}); err != nil {
		t.Fatalf("passive API CRIT while master down: %v", err)
	}
	if acts := s.LeaseActions("r-eu", 10); len(acts) != 0 {
		t.Fatalf("expected master/API notification suppressed while host master is DOWN, got %+v", acts)
	}
	// Recover master to UP: H2 immediately promotes master/API from suppressed impact to
	// root-cause problem and enqueues its deferred PROBLEM alert; then reset API to OK and
	// drain/acknowledge all prior alerts before verifying CommandArgs escaping below.
	_ = s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "master",
		ExitCode: 0, Output: "UP",
	})
	_ = s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "master", ServiceDesc: "API",
		ExitCode: 0, Output: "OK",
	})
	for {
		drained := s.LeaseActions("r-eu", 10)
		if len(drained) == 0 {
			break
		}
		res := make([]domain.NotificationResult, len(drained))
		for i, a := range drained {
			res[i] = domain.NotificationResult{
				RequestID: a.ID, Attempt: a.Attempt, ObjectType: a.ObjectType,
				HostName: a.HostName, ServiceDesc: a.ServiceDesc, ContactName: a.ContactName,
				NotificationType: a.NotificationType, Success: true,
			}
		}
		s.SubmitActionResults(res)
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
	ob := memory.New()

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

	// An alert that provably did not leave is tried 5 times, then given up.
	for attempt := 1; attempt <= 5; attempt++ {
		acts := s.LeaseActions("react-1", 10)
		if len(acts) != 1 || acts[0].Attempt != attempt {
			t.Fatalf("attempt %d: expected 1 leased action, got %+v", attempt, acts)
		}
		s.SubmitActionResults([]domain.NotificationResult{{RequestID: acts[0].ID, Attempt: attempt, NotSent: true, Error: "smtp refused"}})
		if again := s.LeaseActions("react-1", 10); len(again) != 0 {
			t.Fatalf("attempt %d: retried without waiting: %+v", attempt, again)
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
	if got := ob.OutboxEntries(); len(got) != 1 || got[0].Status != domain.OutboxDeadLetter || got[0].Attempts != 5 {
		t.Fatalf("expected the register to close the alert after 5 attempts, got %+v", got)
	}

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

func TestScheduler_ThreeStepPipeline_ImpactNoGhostRecovery_AndUnreachableOptionU(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{
		Name:                 "sched-3step",
		Clock:                clk,
		SuppressImpactAlerts: true,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "cfg-3s",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify", CommandLine: "builtin://notify_log"},
			},
			Contacts: []domain.Contact{
				{Name: "c1", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, HostNotificationOptions: []string{"d", "u", "r"}},
				{Name: "c-no-u", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, HostNotificationOptions: []string{"d", "r"}},
			},
			Hosts: []domain.Host{
				{Name: "parent", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "u", "r"}, Contacts: []string{"c1"}, Realm: "All"},
				{Name: "child", Address: "10.0.0.2", Parents: []string{"parent"}, CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "u", "r"}, Contacts: []string{"c1"}, Realm: "All"},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Both parent and child go DOWN in the SAME batch!
	// Step 1 (FSM) sets both DOWN; Step 2 (Graph) turns child UNREACHABLE + IsImpact;
	// Step 3 (Notifications) notifies ONLY parent and leaves child NotificationNumber == 0.
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "parent", ExitCode: 2, Output: "DOWN", CheckTime: base, Passive: true},
		{ObjectType: domain.ObjectHost, HostName: "child", ExitCode: 2, Output: "DOWN", CheckTime: base, Passive: true},
	})
	if s.hosts["child"].State != domain.HostUnreachable || !s.hosts["child"].IsImpact {
		t.Fatalf("expected child UNREACHABLE+IsImpact, got %+v", s.hosts["child"])
	}
	if s.hosts["child"].NotificationNumber != 0 || s.hosts["child"].LastNotification != nil {
		t.Fatalf("expected impact-suppressed child to have NotificationNumber=0 and nil LastNotification, got num=%d last=%v", s.hosts["child"].NotificationNumber, s.hosts["child"].LastNotification)
	}
	acts := s.LeaseActions("r1", 10)
	if len(acts) != 1 || acts[0].HostName != "parent" || acts[0].NotificationType != domain.NotificationProblem {
		t.Fatalf("expected only parent PROBLEM notification, got %+v", acts)
	}

	// Child recovers (UP HARD): must NOT emit a ghost RECOVERY!
	clk.Advance(time.Minute)
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "child", ExitCode: 0, Output: "UP", CheckTime: clk.Now(), Passive: true},
	})
	if acts := s.LeaseActions("r1", 10); len(acts) != 0 {
		t.Fatalf("expected no ghost RECOVERY for impact-suppressed child, got %+v", acts)
	}

	// With SuppressImpactAlerts=false, UNREACHABLE must be gated by option "u" (not "d").
	sNoSup, err := New(Options{
		Name:                 "sched-u-opt",
		Clock:                clk,
		SuppressImpactAlerts: false,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New sNoSup: %v", err)
	}
	if err := sNoSup.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "cfg-u",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify", CommandLine: "builtin://notify_log"},
			},
			Contacts: []domain.Contact{
				{Name: "c-u", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, HostNotificationOptions: []string{"u"}},
				{Name: "c-d", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, HostNotificationOptions: []string{"d"}},
			},
			Hosts: []domain.Host{
				{Name: "p", Address: "10.0.0.1", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d"}, Contacts: []string{"c-d"}, Realm: "All"},
				{Name: "c-only-d", Address: "10.0.0.2", Parents: []string{"p"}, CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r"}, Contacts: []string{"c-d"}, Realm: "All"},
				{Name: "c-allow-u", Address: "10.0.0.3", Parents: []string{"p"}, CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"u"}, Contacts: []string{"c-u", "c-d"}, Realm: "All"},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig sNoSup: %v", err)
	}
	sNoSup.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "p", ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true},
		{ObjectType: domain.ObjectHost, HostName: "c-only-d", ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true},
		{ObjectType: domain.ObjectHost, HostName: "c-allow-u", ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true},
	})
	acts = sNoSup.LeaseActions("r1", 10)
	if len(acts) != 2 {
		t.Fatalf("expected 2 actions (p->c-d and c-allow-u->c-u), got %+v", acts)
	}
	seen := map[string]string{}
	for _, a := range acts {
		seen[a.HostName] = a.ContactName + ":" + a.State
	}
	if seen["p"] != "c-d:DOWN" || seen["c-allow-u"] != "c-u:UNREACHABLE" {
		t.Fatalf("unexpected UNREACHABLE routing: %+v", seen)
	}
}

func TestScheduler_BPTopologicalOrderAndCyclicFallback(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{Name: "sched-bp-topo", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 5-level BP chain (depth > old hardcoded 3 passes!).
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "cfg-bp",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"}},
			Services: []domain.Service{
				{HostName: "h1", Description: "leaf", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"},
				{HostName: "h1", Description: "bp1", BPRule: "h1,leaf", MaxCheckAttempts: 1, Realm: "All"},
				{HostName: "h1", Description: "bp2", BPRule: "h1,bp1", MaxCheckAttempts: 1, Realm: "All"},
				{HostName: "h1", Description: "bp3", BPRule: "h1,bp2", MaxCheckAttempts: 1, Realm: "All"},
				{HostName: "h1", Description: "bp4", BPRule: "h1,bp3", MaxCheckAttempts: 1, Realm: "All"},
				{HostName: "h1", Description: "bp5", BPRule: "h1,bp4", MaxCheckAttempts: 1, Realm: "All"},
			},
			Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "leaf", ExitCode: 2, Output: "CRIT", CheckTime: base, Passive: true},
	})
	if got := s.svcs[domain.ServiceKey{HostName: "h1", Description: "bp5"}].State; got != domain.ServiceCritical {
		t.Fatalf("expected 5-level BP chain to propagate CRITICAL in single pass, got %s", got)
	}

	// Cyclic BP config must not hang or panic; falls back safely.
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "cfg-bp-cyc",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"}},
			Services: []domain.Service{
				{HostName: "h1", Description: "leaf", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"},
				{HostName: "h1", Description: "cycA", BPRule: "h1,leaf | h1,cycB", MaxCheckAttempts: 1, Realm: "All"},
				{HostName: "h1", Description: "cycB", BPRule: "h1,cycA", MaxCheckAttempts: 1, Realm: "All"},
			},
			Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig cyclic: %v", err)
	}
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "leaf", ExitCode: 1, Output: "WARN", CheckTime: base, Passive: true},
	})
	if !s.bpCyclic {
		t.Fatal("expected cyclic BP config to set bpCyclic=true fallback")
	}
}

func TestScheduler_ReloadPreservesNextCheck_MultiRealmNonStarvation_RemoveAck_AndDemoteBrokRing(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{Name: "sched-scale", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Build 5000 US hosts + 1 Europe host.
	hosts := make([]domain.Host, 0, 5001)
	for i := range 5000 {
		hosts = append(hosts, domain.Host{
			Name:                 fmt.Sprintf("us-%04d", i),
			Address:              "10.1.0.1",
			CheckCommand:         "chk",
			CheckInterval:        5 * time.Minute,
			MaxCheckAttempts:     1,
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
			NotificationsEnabled: true,
			Contacts:             []string{"c1"},
			Realm:                "US",
		})
	}
	hosts = append(hosts, domain.Host{
		Name:                 "eu-0001",
		Address:              "10.2.0.1",
		CheckCommand:         "chk",
		CheckInterval:        5 * time.Minute,
		MaxCheckAttempts:     1,
		ActiveChecksEnabled:  true,
		PassiveChecksEnabled: true,
		NotificationsEnabled: true,
		Contacts:             []string{"c1"},
		Realm:                "Europe",
	})
	slice := &domain.RealmConfigSlice{
		Realm:    "All",
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}, {Name: "notify", CommandLine: "builtin://notify_log"}},
		Contacts: []domain.Contact{{Name: "c1", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}}},
		Hosts:    hosts,
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c1", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Advance past 3s startup spread so all 5001 checks are due!
	clk.Advance(5 * time.Second)
	euLeased := s.LeaseChecksForRealm("poller-eu", "Europe", 5)
	if len(euLeased) != 1 || euLeased[0].HostName != "eu-0001" {
		t.Fatalf("expected Europe poller NOT to be starved by 5000 US checks, got %+v", euLeased)
	}

	// Reload while eu-0001 is IN FLIGHT and us-0000 has a future NextCheck:
	// - us-0000 keeps its future NextCheck (no 3s thundering herd!)
	// - eu-0001 stays in flight without scheduling a duplicate check!
	futureDue := clk.Now().Add(4 * time.Minute)
	s.mu.Lock()
	s.hosts["us-0000"].NextCheck = &futureDue
	s.removeScheduledItemLocked(makeCheckKey(domain.ObjectHost, "us-0000", ""))
	s.scheduleItemLocked(domain.ObjectHost, "us-0000", "", "US", futureDue, false)
	s.mu.Unlock()

	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c2", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig reload: %v", err)
	}
	if got := *s.hosts["us-0000"].NextCheck; !got.Equal(futureDue) {
		t.Fatalf("expected reload to preserve us-0000 NextCheck=%v, got %v", futureDue, got)
	}
	if dup := s.LeaseChecksForRealm("poller-eu", "Europe", 5); len(dup) != 0 {
		t.Fatalf("expected reload NOT to duplicate in-flight eu-0001 check, got %+v", dup)
	}

	// Multi-realm action queue fairness: enqueue 200 US actions + 1 Europe action.
	var batchRes []domain.CheckResult
	for i := range 200 {
		batchRes = append(batchRes, domain.CheckResult{
			ObjectType: domain.ObjectHost, HostName: fmt.Sprintf("us-%04d", i),
			ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true,
		})
	}
	batchRes = append(batchRes, domain.CheckResult{
		ObjectType: domain.ObjectHost, HostName: "eu-0001",
		ExitCode: 2, Output: "DOWN", CheckTime: clk.Now(), Passive: true,
	})
	s.SubmitResults(batchRes)
	euActs := s.LeaseActionsForRealm("r-eu", "Europe", 5)
	if len(euActs) != 1 || euActs[0].HostName != "eu-0001" {
		t.Fatalf("expected Europe action immediately without scanning 200 US actions, got %+v", euActs)
	}

	// CmdRemoveAck deletes acks from d.acks instead of keeping Active=false forever.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "eu-0001",
		Author: "ops", Comment: "ack1", Sticky: true, Persistent: true,
	}); err != nil {
		t.Fatalf("CmdAcknowledge: %v", err)
	}
	if len(s.acks) != 1 {
		t.Fatalf("expected 1 ack, got %d", len(s.acks))
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdRemoveAck, ObjectType: domain.ObjectHost, HostName: "eu-0001",
	}); err != nil {
		t.Fatalf("CmdRemoveAck: %v", err)
	}
	if len(s.acks) != 0 {
		t.Fatalf("expected CmdRemoveAck to delete ack from map, remaining=%+v", s.acks)
	}

	// Phase 1 drain keeps brokRing; Phase 2 demotion clears brokRing.
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c2", Active: false, Drain: true}); err != nil {
		t.Fatalf("ApplyConfig Phase 1 drain: %v", err)
	}
	s.brokMu.Lock()
	phase1Len, phase1Seq := s.brokCount, s.brokSeq
	s.brokMu.Unlock()
	if phase1Len == 0 {
		t.Fatal("expected Phase 1 drain to preserve brokRing")
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c2", Active: false, Drain: false}); err != nil {
		t.Fatalf("ApplyConfig Phase 2 demote: %v", err)
	}
	s.brokMu.Lock()
	phase2Len, phase2Seq := s.brokCount, s.brokSeq
	s.brokMu.Unlock()
	if phase2Len != 0 || phase2Seq != phase1Seq {
		t.Fatalf("expected Phase 2 demotion to clear brokRing and keep the numbering, got len=%d seq=%d (was %d)", phase2Len, phase2Seq, phase1Seq)
	}
}

func TestScheduler_AckStickyAndInitialSyncLinearizableOffLockMarshal(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{Name: "sched-ack-sync", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "cfg-ack",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"}},
			Services: []domain.Service{
				{HostName: "h1", Description: "s-sticky", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"},
				{HostName: "h1", Description: "s-nonsticky", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, Realm: "All"},
			},
			Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Put both services in WARNING and acknowledge one sticky, one non-sticky.
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "s-sticky", ExitCode: 1, Output: "WARN", CheckTime: base, Passive: true},
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "s-nonsticky", ExitCode: 1, Output: "WARN", CheckTime: base, Passive: true},
	})
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "s-sticky", Author: "ops", Comment: "sticky", Sticky: true})
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "s-nonsticky", Author: "ops", Comment: "nonsticky", Sticky: false})

	// Transition both WARNING -> CRITICAL: sticky ack stays, non-sticky ack clears & is deleted!
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "s-sticky", ExitCode: 2, Output: "CRIT", CheckTime: base.Add(time.Minute), Passive: true},
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "s-nonsticky", ExitCode: 2, Output: "CRIT", CheckTime: base.Add(time.Minute), Passive: true},
	})
	if !s.svcs[domain.ServiceKey{HostName: "h1", Description: "s-sticky"}].Acknowledged {
		t.Fatal("expected sticky ack preserved on WARNING->CRITICAL")
	}
	if s.svcs[domain.ServiceKey{HostName: "h1", Description: "s-nonsticky"}].Acknowledged {
		t.Fatal("expected non-sticky ack cleared on WARNING->CRITICAL")
	}
	if len(s.acks) != 1 {
		t.Fatalf("expected only sticky ack retained in d.acks, got %+v", s.acks)
	}

	// Linearizability: buildInitialSyncBatch captures exact LastSeq without inserting a barrier.
	s.mu.Lock()
	beforeSlot := s.lastBrokDone
	s.mu.Unlock()
	syncBatch := s.FetchBroks(0, 10)
	s.mu.Lock()
	afterSlot := s.lastBrokDone
	s.mu.Unlock()
	if beforeSlot != afterSlot {
		t.Fatal("expected buildInitialSyncBatch NOT to insert a blocking barrier into lastBrokDone")
	}
	if !syncBatch.Reset || len(syncBatch.Broks) != 1 || syncBatch.LastSeq != syncBatch.Broks[0].Seq {
		t.Fatalf("unexpected sync batch: %+v", syncBatch)
	}
}

func TestScheduler_FetchBroksColdStartIncludesEarlyAppendOnly(t *testing.T) {
	base := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{
		Name:     "sched-cold",
		Clock:    clk,
		MaxBroks: 64,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-cold",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Realm: "All"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	commit := s.beginBrokCommitLocked([]pendingBrok{
		{typ: domain.BrokNotification, ts: base, payload: domain.NotificationLogEntry{
			ObjectType: domain.ObjectHost, HostName: "h1", NotificationType: "PROBLEM", State: "DOWN", ContactName: "ops", Output: "early alert", OccurredAt: base,
		}},
		{typ: domain.BrokStateHistory, ts: base, payload: domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: "h1", State: "DOWN", StateType: domain.StateHard, Attempt: 1, Output: "down", OccurredAt: base,
		}},
	})
	s.mu.Unlock()
	s.finishBrokCommit(commit)

	// Standard FetchBroks(0) must keep returning ONLY 1 clean BrokInitialSync.
	regular := s.FetchBroks(0, 100)
	if !regular.Reset || len(regular.Broks) != 1 || regular.Broks[0].Type != domain.BrokInitialSync {
		t.Fatalf("expected FetchBroks(0) to return 1 BrokInitialSync, got %+v", regular)
	}

	// Cold-start fetch includes early append-only broks first, then BrokInitialSync at LastSeq.
	cold := s.FetchBroksColdStart(100)
	if !cold.Reset || len(cold.Broks) != 3 {
		t.Fatalf("expected 3 broks (notif, state, initial_sync), got %d", len(cold.Broks))
	}
	if cold.Broks[0].Type != domain.BrokNotification || cold.Broks[1].Type != domain.BrokStateHistory || cold.Broks[2].Type != domain.BrokInitialSync {
		t.Fatalf("unexpected cold start brok order: %s, %s, %s", cold.Broks[0].Type, cold.Broks[1].Type, cold.Broks[2].Type)
	}
	if cold.Broks[2].Seq != cold.LastSeq || cold.Broks[0].Seq > cold.LastSeq || cold.Broks[1].Seq > cold.LastSeq {
		t.Fatalf("unexpected cold start seqs: b0=%d b1=%d b2=%d last=%d", cold.Broks[0].Seq, cold.Broks[1].Seq, cold.Broks[2].Seq, cold.LastSeq)
	}
	// Limit=2 preserves newest early brok + BrokInitialSync.
	limited := s.FetchBroksColdStart(2)
	if len(limited.Broks) != 2 || limited.Broks[0].Type != domain.BrokStateHistory || limited.Broks[1].Type != domain.BrokInitialSync {
		t.Fatalf("expected limit=2 to retain newest early brok + initial_sync, got %+v", limited.Broks)
	}
}
