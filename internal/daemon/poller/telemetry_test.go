// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
)

type telemetryFakeRunner struct {
	results []domain.CheckResult
	idx     int
}

func (r *telemetryFakeRunner) Execute(_ context.Context, req domain.CheckRequest) domain.CheckResult {
	var res domain.CheckResult
	if r.idx < len(r.results) {
		res = r.results[r.idx]
		r.idx++
	}
	res.RequestID = req.ID
	res.ObjectType = req.ObjectType
	res.HostName = req.HostName
	res.ServiceDesc = req.ServiceDesc
	return res
}

func TestPoller_SlidingWindowTelemetryAndMaxSlots(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)

	results := make([]domain.CheckResult, 20)
	for i := range results {
		results[i] = domain.CheckResult{
			ExitCode:        0,
			ExecutionTimeMs: float64((i + 1) * 10), // 10ms .. 200ms
			TimedOut:        i >= 17,               // 3 timeouts
		}
	}

	d, err := New(Options{
		Name:       "poller-telemetry",
		MaxPlugins: 32,
		Clock:      clk,
		Runner:     &telemetryFakeRunner{results: results},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := newSchedulerResultHub(d, ctx, ctx, 64)
	defer hub.closeAndWait()

	for range results {
		d.executeJob(ctx, job{
			schedURL: "http://127.0.0.1:19999",
			req: domain.CheckRequest{
				ID:          "chk",
				ObjectType:  domain.ObjectHost,
				HostName:    "web-01",
				CommandLine: "builtin://check_dummy 0 OK",
			},
		}, hub)
	}

	info := d.Info()
	if info.Stats.MaxSlots != 32 {
		t.Fatalf("MaxSlots = %d, want 32", info.Stats.MaxSlots)
	}
	if info.Stats.Timeouts1m != 3 {
		t.Fatalf("Timeouts1m = %d, want 3", info.Stats.Timeouts1m)
	}
	if info.Stats.ExecP95Ms < 170 || info.Stats.ExecP95Ms > 215 {
		t.Fatalf("ExecP95Ms = %.2f, want near 190ms", info.Stats.ExecP95Ms)
	}
	if info.Stats.ExecP955mMs < 170 || info.Stats.ExecP955mMs > 215 {
		t.Fatalf("ExecP955mMs = %.2f, want near 190ms", info.Stats.ExecP955mMs)
	}

	// Advance 61s: 1m p95 and timeouts_1m expire while 5m p95 stays populated.
	clk.Advance(61 * time.Second)
	infoAfter := d.Info()
	if infoAfter.Stats.Timeouts1m != 0 {
		t.Fatalf("expected Timeouts1m == 0 after 61s, got %d", infoAfter.Stats.Timeouts1m)
	}
	if infoAfter.Stats.ExecP95Ms != 0 {
		t.Fatalf("expected ExecP95Ms == 0 after 61s, got %.2f", infoAfter.Stats.ExecP95Ms)
	}
	if infoAfter.Stats.ExecP955mMs < 170 || infoAfter.Stats.ExecP955mMs > 215 {
		t.Fatalf("expected ExecP955mMs still near 190ms after 61s, got %.2f", infoAfter.Stats.ExecP955mMs)
	}
}

type blockingExternalFakeRunner struct {
	started chan string
	release chan struct{}
}

func (r *blockingExternalFakeRunner) IsExternal(req domain.CheckRequest) bool {
	return req.CommandLine != "" && req.CommandLine[0] == '/'
}

func (r *blockingExternalFakeRunner) Execute(_ context.Context, req domain.CheckRequest) domain.CheckResult {
	r.started <- req.ID
	<-r.release
	return domain.CheckResult{
		RequestID:  req.ID,
		ObjectType: req.ObjectType,
		HostName:   req.HostName,
		ExitCode:   0,
	}
}

func TestPoller_ExternalInFlightExcludesBuiltinChecks(t *testing.T) {
	runner := &blockingExternalFakeRunner{
		started: make(chan string, 4),
		release: make(chan struct{}),
	}
	d, err := New(Options{
		Name:       "poller-ext-slots",
		MaxPlugins: 16,
		Runner:     runner,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := newSchedulerResultHub(d, ctx, ctx, 64)
	defer hub.closeAndWait()

	jobs := []job{
		{schedURL: "http://127.0.0.1:19999", req: domain.CheckRequest{ID: "builtin-1", ObjectType: domain.ObjectHost, HostName: "h1", CommandLine: "builtin://check_dummy 0 OK"}},
		{schedURL: "http://127.0.0.1:19999", req: domain.CheckRequest{ID: "builtin-2", ObjectType: domain.ObjectHost, HostName: "h2", CommandLine: "builtin://check_ping 127.0.0.1"}},
		{schedURL: "http://127.0.0.1:19999", req: domain.CheckRequest{ID: "ext-1", ObjectType: domain.ObjectHost, HostName: "h3", CommandLine: "/usr/lib/nagios/plugins/check_disk -w 20%"}},
	}

	done := make(chan struct{}, len(jobs))
	for _, j := range jobs {
		go func(jb job) {
			d.executeJob(ctx, jb, hub)
			done <- struct{}{}
		}(j)
	}
	for range len(jobs) {
		<-runner.started
	}

	during := d.Info()
	if during.Stats.ChecksInFlight != 3 {
		t.Fatalf("ChecksInFlight = %d, want 3", during.Stats.ChecksInFlight)
	}
	if during.Stats.ExternalInFlight != 1 {
		t.Fatalf("ExternalInFlight = %d, want 1 (built-in checks must not count against external plugin slots)", during.Stats.ExternalInFlight)
	}
	if during.Stats.MaxSlots != 16 {
		t.Fatalf("MaxSlots = %d, want 16", during.Stats.MaxSlots)
	}

	close(runner.release)
	for range len(jobs) {
		<-done
	}

	after := d.Info()
	if after.Stats.ChecksInFlight != 0 || after.Stats.ExternalInFlight != 0 {
		t.Fatalf("expected 0 in-flight after completion, got ChecksInFlight=%d ExternalInFlight=%d", after.Stats.ChecksInFlight, after.Stats.ExternalInFlight)
	}
}
