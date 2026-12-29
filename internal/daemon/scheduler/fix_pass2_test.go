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
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestScheduler_ActiveGenPreventsPreDemotionBrokLeak(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d, err := New(Options{
		Name:   "sched-gen",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.applyConfig(context.Background(), rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
	}); err != nil {
		t.Fatal(err)
	}

	d.mu.Lock()
	staleCommit := d.beginBrokCommitLocked([]pendingBrok{{
		typ:     domain.BrokHostStatus,
		ts:      clk.Now(),
		payload: map[string]string{"name": "stale"},
	}})
	d.demoteLocked()
	d.mu.Unlock()

	if err := d.applyConfig(context.Background(), rpc.PushConfigRequest{
		ConfigHash:     "h2",
		Active:         true,
		LeaderEpoch:    2,
		SchedulerEpoch: 2,
	}); err != nil {
		t.Fatal(err)
	}

	d.finishBrokCommit(staleCommit)
	batch := d.FetchBroks(0, 100)
	if len(batch.Broks) != 0 {
		t.Fatalf("expected stale pre-demotion brok dropped after reactivation, got %d", len(batch.Broks))
	}
}

func TestScheduler_DeleteCommentAndEnableChecksValidation(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d, err := New(Options{
		Name:   "sched-cmd",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	slice := &domain.RealmConfigSlice{
		Hosts: []domain.Host{{Name: "h1", Address: "127.0.0.1", CheckPeriod: "24x7"}},
		Services: []domain.Service{{
			HostName:    "h1",
			Description: "passive-only",
			CheckPeriod: "24x7",
		}},
		TimePeriods: []domain.TimePeriod{{Name: "24x7"}},
	}
	if err := d.applyConfig(context.Background(), rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice:          slice,
	}); err != nil {
		t.Fatal(err)
	}

	if err := d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdDeleteComment}); err == nil {
		t.Fatal("expected error for empty TargetID in CmdDeleteComment")
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind:     domain.CmdDeleteComment,
		TargetID: "c1",
		HostName: "other-host",
	}); !errors.Is(err, ErrHostNotOwned) {
		t.Fatalf("expected ErrHostNotOwned for unowned host in CmdDeleteComment, got %v", err)
	}

	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind:       domain.CmdEnableChecks,
		ObjectType: domain.ObjectHost,
		HostName:   "h1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.ExecuteCommand(domain.ExternalCommand{
		Kind:        domain.CmdEnableChecks,
		ObjectType:  domain.ObjectService,
		HostName:    "h1",
		ServiceDesc: "passive-only",
	}); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	queued := len(d.queuedKeys)
	d.mu.Unlock()
	if queued != 0 {
		t.Fatalf("expected no checks scheduled when CheckCommand is empty, got %d", queued)
	}
}

func TestScheduler_ResolveCommandFailureReschedules(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d, err := New(Options{
		Name:   "sched-resched",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	slice := &domain.RealmConfigSlice{
		Hosts: []domain.Host{{
			Name:                "h1",
			Address:             "127.0.0.1",
			CheckCommand:        "missing_cmd",
			ActiveChecksEnabled: true,
			CheckInterval:       2 * time.Minute,
			RetryInterval:       30 * time.Second,
			CheckPeriod:         "24x7",
		}},
		Services: []domain.Service{{
			HostName:            "h1",
			Description:         "s1",
			CheckCommand:        "missing_cmd",
			ActiveChecksEnabled: true,
			CheckInterval:       3 * time.Minute,
			RetryInterval:       45 * time.Second,
			CheckPeriod:         "24x7",
		}},
	}
	if err := d.applyConfig(context.Background(), rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice:          slice,
	}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	leased := d.LeaseChecks("p1", 10)
	if len(leased) != 0 {
		t.Fatalf("expected 0 leased checks for missing command, got %d", len(leased))
	}
	d.mu.Lock()
	queued := len(d.queuedKeys)
	d.mu.Unlock()
	if queued != 2 {
		t.Fatalf("expected both host and service rescheduled when resolveCommandLocked fails, got queued=%d", queued)
	}

	// Unowned passive check result must NOT increment statChecksExecuted.
	d.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost,
		HostName:   "unknown-host",
		ExitCode:   0,
		Output:     "OK",
		Passive:    true,
	}})
	if got := d.statChecksExecuted.Load(); got != 0 {
		t.Fatalf("expected statChecksExecuted=0 for ignored result, got %d", got)
	}
}

func TestScheduler_FetchBroksAndPassiveValidation(t *testing.T) {
	d, err := New(Options{
		Name:   "sched-http",
		Token:  "tok",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.applyConfig(context.Background(), rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
	}); err != nil {
		t.Fatal(err)
	}
	h := d.Handler()

	for _, url := range []string{"/rpc/broks?after=abc", "/rpc/broks?limit=-1", "/rpc/broks?limit=xyz"} {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set(rpc.TokenHeader, "tok")
		req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d body=%s", url, rec.Code, rec.Body.String())
		}
	}

	for _, code := range []int{-1, 4, 99} {
		body, _ := json.Marshal(rpc.PassiveCheckRequest{
			HostName:       "h1",
			ExitCode:       code,
			Output:         "bad",
			LeaderEpoch:    1,
			SchedulerEpoch: 1,
		})
		req := httptest.NewRequest(http.MethodPost, "/rpc/passive", bytes.NewReader(body))
		req.Header.Set(rpc.TokenHeader, "tok")
		req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("exit_code=%d: expected 400, got %d body=%s", code, rec.Code, rec.Body.String())
		}
	}
}
