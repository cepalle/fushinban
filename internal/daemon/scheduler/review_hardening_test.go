// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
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
