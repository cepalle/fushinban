// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func BenchmarkScheduler_SubmitResultsSteadyState_5kServices(b *testing.B) {
	clk := clock.NewFake(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
	d, err := New(Options{
		Name:   "sched-bench",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		b.Fatal(err)
	}

	const numHosts = 500
	const svcsPerHost = 10
	hosts := make([]domain.Host, numHosts)
	svcs := make([]domain.Service, 0, numHosts*svcsPerHost)
	for i := range numHosts {
		hName := fmt.Sprintf("host-%04d", i)
		hosts[i] = domain.Host{
			Name:                hName,
			Address:             "10.0.0.1",
			CheckCommand:        "check_dummy!0!UP",
			CheckInterval:       60 * time.Second,
			MaxCheckAttempts:    3,
			ActiveChecksEnabled: true,
		}
		for s := range svcsPerHost {
			svcs = append(svcs, domain.Service{
				HostName:             hName,
				Description:          fmt.Sprintf("svc-%02d", s),
				CheckCommand:         "check_dummy!0!OK",
				CheckInterval:        60 * time.Second,
				MaxCheckAttempts:     3,
				ActiveChecksEnabled:  true,
				PassiveChecksEnabled: true,
			})
		}
	}

	if err := d.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "bench-hash",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm:         "All",
			SchedulerName: "sched-bench",
			ConfigHash:    "bench-hash",
			Hosts:         hosts,
			Services:      svcs,
			Commands:      []domain.Command{{Name: "check_dummy", CommandLine: "builtin://check_dummy $ARG1$ $ARG2$"}},
		},
	}); err != nil {
		b.Fatal(err)
	}

	// Prime initial PENDING -> OK transition for our benchmark batch.
	batch := make([]domain.CheckResult, 64)
	for i := range batch {
		batch[i] = domain.CheckResult{
			ObjectType:  domain.ObjectService,
			HostName:    fmt.Sprintf("host-%04d", i/svcsPerHost),
			ServiceDesc: fmt.Sprintf("svc-%02d", i%svcsPerHost),
			ExitCode:    0,
			Output:      "OK - healthy",
			Perfdata:    []domain.PerfMetric{{Label: "time", Value: 12.5, UOM: "ms"}},
			Passive:     true,
		}
	}
	d.SubmitResults(batch)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		d.SubmitResults(batch)
	}
}

func BenchmarkScheduler_RingBufferEmitAndFetch(b *testing.B) {
	clk := clock.NewFake(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
	d, err := New(Options{
		Name:     "sched-ring",
		MaxBroks: 4096,
		Clock:    clk,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		b.Fatal(err)
	}
	d.active = true
	d.activeAtomic.Store(true)
	now := clk.Now()
	sample := domain.HostStatus{Name: "web-01", State: domain.HostUp, Output: "OK", UpdatedAt: now}

	// Pre-fill past capacity so every iteration wraps the ring buffer.
	for range 5000 {
		d.emitDirectBrok(domain.BrokHostStatus, now, sample)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		seq := d.emitDirectBrok(domain.BrokHostStatus, now, sample)
		resp := d.FetchBroks(seq-1, 16)
		if len(resp.Broks) != 1 {
			b.Fatalf("expected 1 brok, got %d", len(resp.Broks))
		}
	}
}
