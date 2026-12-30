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
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestApplyConfig_PrunesDroppedHostObjectsWhenHydratedNil(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	s, err := New(Options{
		Name:   "sched-prune",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}

	hostA := domain.Host{Name: "host-a", Address: "10.0.0.1", ActiveChecksEnabled: true, MaxCheckAttempts: 1}
	hostB := domain.Host{Name: "host-b", Address: "10.0.0.2", ActiveChecksEnabled: true, MaxCheckAttempts: 1}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice:          &domain.RealmConfigSlice{Hosts: []domain.Host{hostA, hostB}},
	}); err != nil {
		t.Fatalf("initial ApplyConfig: %v", err)
	}

	s.mu.Lock()
	s.downtimes["dt-drop"] = domain.Downtime{ID: "dt-drop", ObjectType: domain.ObjectHost, HostName: "host-b", StartTime: clk.Now().Add(-time.Minute), EndTime: clk.Now().Add(time.Hour), Active: true}
	s.downtimes["dt-keep"] = domain.Downtime{ID: "dt-keep", ObjectType: domain.ObjectHost, HostName: "host-a", StartTime: clk.Now().Add(-time.Minute), EndTime: clk.Now().Add(time.Hour), Active: true}
	s.acks["ack-drop"] = domain.Acknowledgement{ID: "ack-drop", ObjectType: domain.ObjectHost, HostName: "host-b", Active: true}
	s.acks["ack-keep"] = domain.Acknowledgement{ID: "ack-keep", ObjectType: domain.ObjectHost, HostName: "host-a", Active: true}
	s.comments["c-drop"] = domain.Comment{ID: "c-drop", ObjectType: domain.ObjectHost, HostName: "host-b", Content: "bye"}
	s.comments["c-keep"] = domain.Comment{ID: "c-keep", ObjectType: domain.ObjectHost, HostName: "host-a", Content: "stay"}
	s.mu.Unlock()

	// Lose host-b without acquiring any new host and with no Broker configured (hydrated == nil).
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "h2",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 2,
		Slice:          &domain.RealmConfigSlice{Hosts: []domain.Host{hostA}},
	}); err != nil {
		t.Fatalf("rebalance ApplyConfig: %v", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.downtimes["dt-drop"]; ok {
		t.Fatal("expected dt-drop for dropped host-b to be pruned when hydrated == nil")
	}
	if _, ok := s.acks["ack-drop"]; ok {
		t.Fatal("expected ack-drop for dropped host-b to be pruned when hydrated == nil")
	}
	if _, ok := s.comments["c-drop"]; ok {
		t.Fatal("expected c-drop for dropped host-b to be pruned when hydrated == nil")
	}
	if _, ok := s.downtimes["dt-keep"]; !ok {
		t.Fatal("expected dt-keep for retained host-a to remain")
	}
	if _, ok := s.acks["ack-keep"]; !ok {
		t.Fatal("expected ack-keep for retained host-a to remain")
	}
	if _, ok := s.comments["c-keep"]; !ok {
		t.Fatal("expected c-keep for retained host-a to remain")
	}
}

func TestApplyConfig_HydratedDowntimeActiveDerivedFromNow(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)

	brokerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snap := domain.RetentionSnapshot{
			Downtimes: []domain.Downtime{
				{
					ID:         "dt-expired-stale-true",
					ObjectType: domain.ObjectHost,
					HostName:   "host-expired",
					StartTime:  now.Add(-2 * time.Hour),
					EndTime:    now.Add(-1 * time.Hour),
					Active:     true, // stale true from DB
				},
				{
					ID:         "dt-live-stale-false",
					ObjectType: domain.ObjectHost,
					HostName:   "host-live",
					StartTime:  now.Add(-30 * time.Minute),
					EndTime:    now.Add(30 * time.Minute),
					Active:     false, // stale false from DB
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
	}))
	defer brokerSrv.Close()

	s, err := New(Options{
		Name:   "sched-dt",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Peers:          rpc.PeerDirectory{BrokerURL: brokerSrv.URL},
		Slice: &domain.RealmConfigSlice{
			Hosts: []domain.Host{
				{Name: "host-expired", Address: "10.0.0.1", ActiveChecksEnabled: true, MaxCheckAttempts: 1},
				{Name: "host-live", Address: "10.0.0.2", ActiveChecksEnabled: true, MaxCheckAttempts: 1},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.downtimes["dt-expired-stale-true"].Active {
		t.Fatal("expected expired downtime with stale Active=true to hydrate as Active=false")
	}
	if s.hosts["host-expired"].InDowntime || s.hosts["host-expired"].DowntimeDepth != 0 {
		t.Fatalf("expected host-expired not in downtime, got in=%v depth=%d", s.hosts["host-expired"].InDowntime, s.hosts["host-expired"].DowntimeDepth)
	}
	if !s.downtimes["dt-live-stale-false"].Active {
		t.Fatal("expected in-window downtime with stale Active=false to hydrate as Active=true")
	}
	if !s.hosts["host-live"].InDowntime || s.hosts["host-live"].DowntimeDepth != 1 {
		t.Fatalf("expected host-live in downtime depth=1, got in=%v depth=%d", s.hosts["host-live"].InDowntime, s.hosts["host-live"].DowntimeDepth)
	}
}

func TestFetchRetention_RespectsCanceledContext(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	s, err := New(Options{
		Name:   "sched-ctx",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = s.fetchRetentionFromBrokers(ctx, rpc.PushConfigRequest{
		Peers: rpc.PeerDirectory{BrokerURL: "http://127.0.0.1:1"},
		Slice: &domain.RealmConfigSlice{Hosts: []domain.Host{{Name: "h1"}}},
	}, true, []string{"h1"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from fetchRetentionFromBrokers, got %v", err)
	}
}

func TestH2_DeferredRootCauseNotificationOnParentRecovery(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{
		Name:                 "sched-h2",
		Clock:                clk,
		SuppressImpactAlerts: true,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
			{Name: "notify", CommandLine: "builtin://notify_log $NOTIFICATIONTYPE$ $HOSTNAME$"},
		},
		Contacts: []domain.Contact{{
			Name:                        "oncall",
			HostNotificationsEnabled:    true,
			ServiceNotificationsEnabled: true,
			HostNotificationOptions:     []string{"d", "u", "r"},
			ServiceNotificationOptions:  []string{"w", "c", "u", "r"},
			HostNotificationCommands:    []string{"notify"},
			ServiceNotificationCommands: []string{"notify"},
		}},
		Hosts: []domain.Host{
			{Name: "gw-1", Address: "10.0.0.1", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r"}, Contacts: []string{"oncall"}, Realm: "All"},
			{Name: "app-1", Address: "10.0.0.2", Parents: []string{"gw-1"}, CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"d", "r"}, Contacts: []string{"oncall"}, Realm: "All"},
		},
		Services: []domain.Service{
			{HostName: "gw-1", Description: "NET", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"c", "r"}, Contacts: []string{"oncall"}, Realm: "All"},
			{HostName: "app-1", Description: "HTTP", CheckCommand: "chk", MaxCheckAttempts: 1, PassiveChecksEnabled: true, NotificationsEnabled: true, NotificationOptions: []string{"c", "r"}, Contacts: []string{"oncall"}, Realm: "All"},
		},
		ServiceDependencies: []domain.ServiceDependency{{
			HostName:                    "gw-1",
			ServiceDescription:          "NET",
			DependentHostName:           "app-1",
			DependentServiceDescription: "HTTP",
			NotificationFailureCriteria: []string{"c"},
		}},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h2", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	ackAll := func() []domain.NotificationRequest {
		acts := s.LeaseActions("r1", 20)
		res := make([]domain.NotificationResult, len(acts))
		for i, a := range acts {
			res[i] = domain.NotificationResult{RequestID: a.ID, Attempt: a.Attempt, HostName: a.HostName, ServiceDesc: a.ServiceDesc, Success: true}
		}
		if len(res) > 0 {
			s.SubmitActionResults(res)
		}
		return acts
	}

	// 1. Parent gw-1 goes DOWN -> alerts gw-1.
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "gw-1", ExitCode: 1, Output: "DOWN"}); err != nil {
		t.Fatal(err)
	}
	if acts := ackAll(); len(acts) != 1 || acts[0].HostName != "gw-1" || acts[0].NotificationType != domain.NotificationProblem {
		t.Fatalf("expected 1 PROBLEM alert for gw-1, got %+v", acts)
	}

	// 2. Child app-1 goes DOWN while gw-1 is DOWN -> UNREACHABLE / IsImpact=true -> suppressed!
	clk.Advance(5 * time.Second)
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "app-1", ExitCode: 1, Output: "DOWN"}); err != nil {
		t.Fatal(err)
	}
	if acts := ackAll(); len(acts) != 0 {
		t.Fatalf("expected suppressed impact alert for app-1 while gw-1 down, got %+v", acts)
	}
	s.mu.Lock()
	if !s.hosts["app-1"].IsImpact || s.hosts["app-1"].IsProblem || s.hosts["app-1"].NotificationNumber != 0 {
		t.Fatalf("unexpected app-1 impact state: %+v", s.hosts["app-1"])
	}
	s.mu.Unlock()

	// 3. Parent gw-1 recovers UP -> app-1 promotes to root-cause DOWN and IMMEDIATELY alerts!
	clk.Advance(5 * time.Second)
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "gw-1", ExitCode: 0, Output: "UP"}); err != nil {
		t.Fatal(err)
	}
	acts := ackAll()
	sawGWRecovery, sawAppProblem := false, false
	for _, a := range acts {
		if a.HostName == "gw-1" && a.ServiceDesc == "" && a.NotificationType == domain.NotificationRecovery {
			sawGWRecovery = true
		}
		if a.HostName == "app-1" && a.ServiceDesc == "" && a.NotificationType == domain.NotificationProblem {
			sawAppProblem = true
		}
	}
	if !sawGWRecovery || !sawAppProblem {
		t.Fatalf("expected gw-1 RECOVERY and deferred app-1 PROBLEM alert, got %+v", acts)
	}

	// 4. Subsequent UP on gw-1 must NOT re-alert app-1 (NotificationNumber is already 1).
	clk.Advance(5 * time.Second)
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "gw-1", ExitCode: 0, Output: "UP"}); err != nil {
		t.Fatal(err)
	}
	if extra := ackAll(); len(extra) != 0 {
		t.Fatalf("expected no duplicate alert for app-1, got %+v", extra)
	}

	// 5. Service-level suppressed impact: recover app-1, mark gw-1/NET CRIT then app-1/HTTP CRIT (suppressed),
	// then recover gw-1/NET -> app-1/HTTP immediately fires deferred PROBLEM alert!
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "app-1", ExitCode: 0, Output: "UP"})
	_ = ackAll()
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "gw-1", ServiceDesc: "NET", ExitCode: 2, Output: "CRIT"})
	_ = ackAll()
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "app-1", ServiceDesc: "HTTP", ExitCode: 2, Output: "CRIT"})
	if sup := ackAll(); len(sup) != 0 {
		t.Fatalf("expected app-1/HTTP suppressed while gw-1/NET CRIT, got %+v", sup)
	}
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectService, HostName: "gw-1", ServiceDesc: "NET", ExitCode: 0, Output: "OK"})
	svcActs := ackAll()
	sawHTTPProblem := false
	for _, a := range svcActs {
		if a.HostName == "app-1" && a.ServiceDesc == "HTTP" && a.NotificationType == domain.NotificationProblem {
			sawHTTPProblem = true
		}
	}
	if !sawHTTPProblem {
		t.Fatalf("expected deferred PROBLEM alert for app-1/HTTP after gw-1/NET recovery, got %+v", svcActs)
	}
}

func TestH5_AlertRegisterOpsBoundAndJournalLockCompaction(t *testing.T) {
	dir := t.TempDir()

	// 1. Cross-process OS lock rejects second concurrent opener on same (dir, name).
	j1, left, err := openAlertJournal(dir, "sched-lock")
	if err != nil || len(left) != 0 {
		t.Fatalf("openAlertJournal 1: err=%v left=%d", err, len(left))
	}
	if j2, _, err := openAlertJournal(dir, "sched-lock"); err == nil {
		j2.close()
		t.Fatal("expected second concurrent openAlertJournal to fail due to exclusive OS lock")
	}

	// 2. Compaction under small maxBytes keeps file bounded and retains in-flight dispatches.
	j1.maxBytes = 1200
	for i := range 25 {
		id := fmt.Sprintf("a-%02d", i)
		e := &domain.OutboxEntry{ID: id, SchedulerName: "sched-lock", Attempts: 1, Request: domain.NotificationRequest{ID: id, HostName: "h1"}}
		if err := j1.append(false, journalRecord{Dispatch: e}); err != nil {
			t.Fatalf("append dispatch %d: %v", i, err)
		}
		if i < 23 {
			if err := j1.append(false, journalRecord{ID: id, Status: domain.OutboxDelivered, Attempt: 1}); err != nil {
				t.Fatalf("append delivered %d: %v", i, err)
			}
		}
	}
	st, err := os.Stat(j1.path)
	if err != nil {
		t.Fatalf("stat journal: %v", err)
	}
	if st.Size() > j1.maxBytes {
		t.Fatalf("expected compacted journal <= %d bytes, got %d", j1.maxBytes, st.Size())
	}
	j1.close()

	// Reopen after close succeeds and preserves the 2 in-flight Dispatched records (a-23, a-24).
	j3, recovered, err := openAlertJournal(dir, "sched-lock")
	if err != nil {
		t.Fatalf("reopen journal: %v", err)
	}
	found23, found24 := false, false
	for _, r := range recovered {
		if r.Dispatch != nil && r.Dispatch.ID == "a-23" && r.Status == domain.OutboxDispatched {
			found23 = true
		}
		if r.Dispatch != nil && r.Dispatch.ID == "a-24" && r.Status == domain.OutboxDispatched {
			found24 = true
		}
	}
	if !found23 || !found24 {
		t.Fatalf("expected in-flight dispatches a-23 and a-24 preserved across compaction, got %+v", recovered)
	}

	// Clear truncates & syncs cleanly.
	if err := j3.clear(); err != nil {
		t.Fatalf("journal clear: %v", err)
	}
	if info, err := os.Stat(j3.path); err != nil || info.Size() != 0 {
		t.Fatalf("expected cleared journal size 0, got size=%v err=%v", info, err)
	}
	j3.close()

	// 3. Torn last line is repaired and synced on reopen.
	if err := os.WriteFile(journalPath(dir, "sched-lock"), []byte(`{"dispatch":{"id":"x1"`), 0o600); err != nil {
		t.Fatal(err)
	}
	j4, tornLeft, err := openAlertJournal(dir, "sched-lock")
	if err != nil || len(tornLeft) != 0 {
		t.Fatalf("open torn journal: left=%d err=%v", len(tornLeft), err)
	}
	if err := j4.append(true, journalRecord{Dispatch: &domain.OutboxEntry{ID: "after-torn", Attempts: 1}}); err != nil {
		t.Fatalf("append after torn repair: %v", err)
	}
	j4.close()
	j5, afterLeft, err := openAlertJournal(dir, "sched-lock")
	if err != nil || len(afterLeft) != 1 || afterLeft[0].Dispatch.ID != "after-torn" {
		t.Fatalf("expected record after torn-line repair to recover cleanly, got %+v err=%v", afterLeft, err)
	}
	j5.close()

	// 4. alertRegister bounds TOTAL ops across all op kinds (not just opEnqueue).
	clk := clock.NewFake(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC))
	reg := newAlertRegister(memory.New(), "sched-cap/boot", clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg.maxOps = 16
	reg.journaled = true
	reg.journaledCnt.Store(true)
	for i := range 100 {
		id := fmt.Sprintf("op-%03d", i)
		e := &domain.OutboxEntry{ID: id}
		reg.add(
			registerOp{kind: opEnqueue, id: id, entry: e},
			registerOp{kind: opDispatched, id: id, entry: e},
			registerOp{kind: opDelivered, id: id, attempt: 1},
		)
	}
	reg.mu.Lock()
	gotOps := len(reg.ops)
	reg.mu.Unlock()
	if gotOps > 16 {
		t.Fatalf("expected alertRegister.ops strictly bounded <= 16, got %d", gotOps)
	}
}

func TestH7_DrainForShutdownStopsLeasesKeepsBroksAndActionResults(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC))
	s, err := New(Options{Name: "sched-drain", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	slice := &domain.RealmConfigSlice{
		Realm:    "All",
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}, {Name: "notify", CommandLine: "builtin://notify_log"}},
		Contacts: []domain.Contact{{Name: "c1", HostNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}}},
		Hosts:    []domain.Host{{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"c1"}, Realm: "All"}},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c1", Active: true, Slice: slice}); err != nil {
		t.Fatal(err)
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1", ExitCode: 1, Output: "DOWN"}); err != nil {
		t.Fatal(err)
	}
	acts := s.LeaseActions("r1", 5)
	if len(acts) != 1 {
		t.Fatalf("expected 1 leased alert, got %d", len(acts))
	}

	drainDone := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		s.DrainForShutdown(context.Background(), 3*time.Second)
		drainDone <- time.Since(start)
	}()

	// Wait briefly for DrainForShutdown to enter drain mode.
	deadline := time.Now().Add(time.Second)
	for !s.Draining() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !s.Draining() || s.Active() {
		t.Fatalf("expected draining=true active=false, got draining=%v active=%v", s.Draining(), s.Active())
	}

	h := s.Handler()
	// New check/action leases must be rejected (503).
	leaseReq := httptest.NewRequest(http.MethodPost, "/rpc/checks/lease", strings.NewReader(`{"poller_name":"p1","max":5}`))
	leaseReq.RemoteAddr = "127.0.0.1:1234"
	leaseRec := httptest.NewRecorder()
	h.ServeHTTP(leaseRec, leaseReq)
	if leaseRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /rpc/checks/lease while draining, got %d", leaseRec.Code)
	}

	// /rpc/broks and /rpc/actions/results must stay open (200 OK).
	brokReq := httptest.NewRequest(http.MethodGet, "/rpc/broks?after=0&limit=100", nil)
	brokReq.RemoteAddr = "127.0.0.1:1234"
	brokRec := httptest.NewRecorder()
	h.ServeHTTP(brokRec, brokReq)
	if brokRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /rpc/broks while draining, got %d", brokRec.Code)
	}

	resBody, _ := json.Marshal(rpc.SubmitActionResultsRequest{
		ReactionnerName: "r1",
		Results:         []domain.NotificationResult{{RequestID: acts[0].ID, Attempt: acts[0].Attempt, HostName: "h1", Success: true}},
	})
	actReq := httptest.NewRequest(http.MethodPost, "/rpc/actions/results", bytes.NewReader(resBody))
	actReq.RemoteAddr = "127.0.0.1:1234"
	actRec := httptest.NewRecorder()
	h.ServeHTTP(actRec, actReq)
	if actRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /rpc/actions/results while draining, got %d", actRec.Code)
	}

	elapsed := <-drainDone
	if elapsed >= 2*time.Second {
		t.Fatalf("expected DrainForShutdown to complete immediately after broks & action drained, took %v", elapsed)
	}
}

func TestH8_AlertQueueDelayedMinHeapAndRecoveryOrdering(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	q := newAlertQueue(20000)

	// Insert 5,000 future-delayed alerts across different targets.
	for i := range 5000 {
		q.push(&queuedAlert{
			entry: domain.OutboxEntry{
				ID: fmt.Sprintf("del-%d", i),
				Request: domain.NotificationRequest{
					ID: fmt.Sprintf("del-%d", i), Kind: domain.NotificationKindNotification,
					ObjectType: domain.ObjectHost, HostName: fmt.Sprintf("h-%d", i),
					ContactName: "c1", CommandName: "notify", NotificationType: domain.NotificationProblem, Realm: "All",
				},
			},
			notBefore: now.Add(10 * time.Minute),
		})
	}
	// Insert a delayed PROBLEM followed by an immediately-due RECOVERY for the SAME target:
	// RECOVERY must NEVER overtake its earlier delayed PROBLEM!
	prob := &queuedAlert{
		entry: domain.OutboxEntry{
			ID: "same-prob",
			Request: domain.NotificationRequest{
				ID: "same-prob", Kind: domain.NotificationKindNotification,
				ObjectType: domain.ObjectHost, HostName: "h-order",
				ContactName: "c1", CommandName: "notify", NotificationType: domain.NotificationProblem, Realm: "All",
			},
		},
		notBefore: now.Add(30 * time.Second),
	}
	rec := &queuedAlert{
		entry: domain.OutboxEntry{
			ID: "same-rec",
			Request: domain.NotificationRequest{
				ID: "same-rec", Kind: domain.NotificationKindNotification,
				ObjectType: domain.ObjectHost, HostName: "h-order",
				ContactName: "c1", CommandName: "notify", NotificationType: domain.NotificationRecovery, Realm: "All",
			},
		},
	}
	q.push(prob)
	q.push(rec)

	// Also insert 1 immediately due alert for another host.
	q.push(&queuedAlert{
		entry: domain.OutboxEntry{
			ID: "due-now",
			Request: domain.NotificationRequest{
				ID: "due-now", Kind: domain.NotificationKindNotification,
				ObjectType: domain.ObjectHost, HostName: "h-now",
				ContactName: "c1", CommandName: "notify", NotificationType: domain.NotificationProblem, Realm: "All",
			},
		},
	})

	popped := q.pop("All", 10, now)
	if len(popped) != 1 || popped[0].id() != "due-now" {
		t.Fatalf("expected only due-now (not same-rec overtaking delayed same-prob), got %+v", popped)
	}

	// Once now >= prob.notBefore, PROBLEM pops first, and RECOVERY waits behind it.
	popped2 := q.pop("All", 10, now.Add(31*time.Second))
	if len(popped2) != 1 || popped2[0].id() != "same-prob" {
		t.Fatalf("expected same-prob to pop before same-rec, got %+v", popped2)
	}

	// PutBack popped PROBLEM while RECOVERY is waiting must NOT supersede the PROBLEM (O(1) recoveryCount check),
	// and PROBLEM must still pop ahead of RECOVERY.
	if sup := q.putBack(popped2[0]); len(sup) != 0 {
		t.Fatalf("expected putBack with waiting recovery not to supersede, got %d", len(sup))
	}
	popped2b := q.pop("All", 10, now.Add(31*time.Second))
	if len(popped2b) != 1 || popped2b[0].id() != "same-prob" {
		t.Fatalf("expected put-back same-prob to pop ahead of same-rec, got %+v", popped2b)
	}
	popped3 := q.pop("All", 10, now.Add(31*time.Second))
	if len(popped3) != 1 || popped3[0].id() != "same-rec" {
		t.Fatalf("expected same-rec to pop after same-prob, got %+v", popped3)
	}
}

func TestH8_BrokRingExcludesInitialSyncAndEnforcesByteBudget(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC))
	s, err := New(Options{
		Name:         "sched-budget",
		Clock:        clk,
		MaxBroks:     1000,
		MaxBrokBytes: 2048,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", MaxCheckAttempts: 1, Realm: "All"}},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c1", Active: true, Slice: slice}); err != nil {
		t.Fatal(err)
	}
	// BrokInitialSync must NOT be stored inside brokRing.
	s.brokMu.Lock()
	if s.brokCount != 0 {
		t.Fatalf("expected brokRing count=0 after ApplyConfig (no pinned BrokInitialSync), got %d", s.brokCount)
	}
	s.brokMu.Unlock()

	first := s.FetchBroks(0, 10)
	if !first.Reset || len(first.Broks) != 1 || first.Broks[0].Type != domain.BrokInitialSync {
		t.Fatalf("expected clean BrokInitialSync on FetchBroks(0), got %+v", first)
	}

	// Reload config -> existing Broker polling after first.LastSeq gets a fresh point-in-time InitialSync!
	slice2 := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{
			{Name: "h1", Address: "10.0.0.1", MaxCheckAttempts: 1, Realm: "All"},
			{Name: "h2", Address: "10.0.0.2", MaxCheckAttempts: 1, Realm: "All"},
		},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c2", Active: true, Slice: slice2}); err != nil {
		t.Fatal(err)
	}
	afterReload := s.FetchBroks(first.LastSeq, 10)
	if !afterReload.Reset || len(afterReload.Broks) == 0 || afterReload.Broks[len(afterReload.Broks)-1].Type != domain.BrokInitialSync {
		t.Fatalf("expected fresh BrokInitialSync after reload for existing cursor, got %+v", afterReload)
	}

	// Emit multiple large broks and verify byte budget bounds RAM cleanly.
	for i := range 20 {
		_ = s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1",
			ExitCode: i % 2, Output: strings.Repeat("X", 400),
		})
	}
	s.brokMu.Lock()
	ringBytes := s.brokBytes
	ringCount := s.brokCount
	s.brokMu.Unlock()
	if ringBytes > 2048 {
		t.Fatalf("expected brokRing bytes <= 2048, got %d (count=%d)", ringBytes, ringCount)
	}
}

func TestC3_HedgedParallelBrokerHydration(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)

	slowBroker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer slowBroker.Close()

	fastBroker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rpc.WriteJSON(w, http.StatusOK, domain.RetentionSnapshot{
			Hosts: []domain.HostStatus{{Name: "h1", State: domain.HostDown, StateType: domain.StateHard, Output: "from-fast", UpdatedAt: now}},
		})
	}))
	defer fastBroker.Close()

	s, err := New(Options{Name: "sched-hedge", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "c1",
		Active:     true,
		Slice:      &domain.RealmConfigSlice{Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", MaxCheckAttempts: 1}}},
		Peers: rpc.PeerDirectory{
			BrokerURL: slowBroker.URL,
			Brokers: []rpc.PeerEndpoint{
				{Name: "broker-1", Role: domain.RoleBroker, Address: slowBroker.URL, Active: true},
				{Name: "broker-2", Role: domain.RoleBroker, Address: fastBroker.URL, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig hedged: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
		t.Fatalf("expected hedged broker hydration < 1.5s despite 3s slow Broker-1, took %v", elapsed)
	}
	if s.hosts["h1"].State != domain.HostDown {
		t.Fatalf("expected h1 hydrated from fastBroker as DOWN, got %v", s.hosts["h1"].State)
	}
}

func TestM6_M8_IntervalLengthTriggerPerfdataRawAndBIModulationTick(t *testing.T) {
	// 2026-12-30 is Wednesday. Peak BI modulation active 09:00-17:00.
	beforePeak := time.Date(2026, 12, 30, 8, 59, 50, 0, time.UTC)
	clk := clock.NewFake(beforePeak)
	s, err := New(Options{Name: "sched-m6m8", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}

	slice := &domain.RealmConfigSlice{
		Realm:          "All",
		IntervalLength: 60,
		TimePeriods: []domain.TimePeriod{{
			Name:     "peak",
			Weekdays: map[time.Weekday][]domain.TimeRange{time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}}},
		}},
		BIModulations: []domain.BusinessImpactModulation{{
			Name:             "peak_bi",
			BusinessImpact:   domain.ImpactCritical,
			ModulationPeriod: "peak",
		}},
		Triggers: []domain.Trigger{{
			Name:      "add_extra",
			Condition: `exit_code == 0`,
			Action:    domain.TriggerActionAddMetric,
			Target:    "extra",
			Value:     "42ms",
			Enabled:   true,
		}},
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
		Hosts: []domain.Host{{
			Name:                 "h1",
			Address:              "10.0.0.1",
			CheckCommand:         "chk",
			CheckInterval:        time.Minute,
			MaxCheckAttempts:     1,
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
			BusinessImpact:       domain.ImpactMedium,
			BIModulations:        []string{"peak_bi"},
			Triggers:             []string{"add_extra"},
			Realm:                "All",
		}},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "c1", Active: true, Slice: slice}); err != nil {
		t.Fatal(err)
	}

	// M6: IntervalUnits scales by slice.IntervalLength (5 * 60s = 5m).
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdChangeCheckInterval, ObjectType: domain.ObjectHost, HostName: "h1", IntervalUnits: 5,
	}); err != nil {
		t.Fatalf("CmdChangeCheckInterval: %v", err)
	}
	if got := s.hostCfg["h1"].CheckInterval; got != 5*time.Minute {
		t.Fatalf("expected scaled CheckInterval=5m (5*60s), got %v", got)
	}
	// M6: 1-year cap enforced after scaling.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdChangeCheckInterval, ObjectType: domain.ObjectHost, HostName: "h1", IntervalUnits: 1000000,
	}); err == nil {
		t.Fatal("expected >1-year scaled interval to be rejected")
	}

	// M8: Trigger ActionAddMetric writes back to PerfdataRaw.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1",
		ExitCode: 0, Output: "OK", PerfdataRaw: "base=1ms",
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.hosts["h1"].PerfdataRaw, "extra=42ms") {
		t.Fatalf("expected trigger add_metric appended to PerfdataRaw, got %q", s.hosts["h1"].PerfdataRaw)
	}

	// M8: Advancing clock across minute boundary into 09:00 updates BI via tick() without running a check!
	if s.hosts["h1"].BusinessImpact != domain.ImpactMedium {
		t.Fatalf("expected base BI=%d before 09:00, got %d", domain.ImpactMedium, s.hosts["h1"].BusinessImpact)
	}
	clk.Advance(15 * time.Second) // 09:00:05
	s.tick()
	if s.hosts["h1"].BusinessImpact != domain.ImpactCritical || s.hosts["h1"].EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected BI modulated to Critical(5) on 09:00 tick, got bi=%d eff=%d",
			s.hosts["h1"].BusinessImpact, s.hosts["h1"].EffectiveBusinessImpact)
	}
	// Advance past 17:00 -> reverts to ImpactMedium without a check.
	clk.Advance(8 * time.Hour)
	s.tick()
	if s.hosts["h1"].BusinessImpact != domain.ImpactMedium || s.hosts["h1"].EffectiveBusinessImpact != domain.ImpactMedium {
		t.Fatalf("expected BI reverted to Medium(2) after 17:00 tick, got bi=%d eff=%d",
			s.hosts["h1"].BusinessImpact, s.hosts["h1"].EffectiveBusinessImpact)
	}
}

func TestH22_L15_HealthProbesPassiveLongOutputAndLongPoll(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC))
	s, err := New(Options{
		Name:   "sched-spare",
		Token:  "secret-token",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()

	// Standby spare (inactive) MUST return 200 OK on unauthenticated /healthz and /readyz!
	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "10.20.30.40:5555" // non-loopback, no token
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s on standby spare: got %d, want 200 (%s)", path, rec.Code, rec.Body.String())
		}
	}

	// Activate and verify POST /rpc/passive preserves LongOutput.
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "c1", Active: true,
		Slice: &domain.RealmConfigSlice{Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", MaxCheckAttempts: 1, PassiveChecksEnabled: true}}},
	}); err != nil {
		t.Fatal(err)
	}
	pasBody, _ := json.Marshal(rpc.PassiveCheckRequest{
		HostName: "h1", ExitCode: 0, Output: "OK line1", LongOutput: "line2\nline3",
	})
	pasReq := httptest.NewRequest(http.MethodPost, "/rpc/passive", bytes.NewReader(pasBody))
	pasReq.Header.Set(rpc.TokenHeader, "secret-token")
	pasReq.Header.Set(rpc.RoleHeader, string(domain.RoleReceiver))
	pasRec := httptest.NewRecorder()
	h.ServeHTTP(pasRec, pasReq)
	if pasRec.Code != http.StatusOK {
		t.Fatalf("POST /rpc/passive: got %d (%s)", pasRec.Code, pasRec.Body.String())
	}
	if s.hosts["h1"].LongOutput != "line2\nline3" {
		t.Fatalf("expected LongOutput preserved via /rpc/passive, got %q", s.hosts["h1"].LongOutput)
	}

	// Long-poll GET /rpc/broks?after=lastSeq&wait=2s wakes immediately when a new brok is emitted.
	lastSeq := s.LastBrokSeq()
	doneCh := make(chan int, 1)
	start := time.Now()
	go func() {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/rpc/broks?after=%d&limit=10&wait=2s", lastSeq), nil)
		req.Header.Set(rpc.TokenHeader, "secret-token")
		req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var resp rpc.BrokBatchResponse
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		doneCh <- len(resp.Broks)
	}()
	time.Sleep(40 * time.Millisecond)
	_ = s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "h1", ExitCode: 1, Output: "DOWN"})
	gotBroks := <-doneCh
	if gotBroks == 0 || time.Since(start) >= time.Second {
		t.Fatalf("expected long-poll /rpc/broks to wake immediately with broks, got=%d elapsed=%v", gotBroks, time.Since(start))
	}
}
