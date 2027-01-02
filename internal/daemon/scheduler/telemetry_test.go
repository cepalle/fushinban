// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestScheduler_LatencyP95AndOverdueChecksTelemetry(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)

	d, err := New(Options{
		Name:   "sched-telemetry",
		Realm:  "All",
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer d.Close()

	slice := domain.RealmConfigSlice{
		Realm:         "All",
		SchedulerName: "sched-telemetry",
		ConfigHash:    "hash-telemetry-1",
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
		},
		TimePeriods: []domain.TimePeriod{
			{
				Name: "24x7",
				Weekdays: map[time.Weekday][]domain.TimeRange{
					time.Sunday:    {{StartMin: 0, EndMin: 1440}},
					time.Monday:    {{StartMin: 0, EndMin: 1440}},
					time.Tuesday:   {{StartMin: 0, EndMin: 1440}},
					time.Wednesday: {{StartMin: 0, EndMin: 1440}},
					time.Thursday:  {{StartMin: 0, EndMin: 1440}},
					time.Friday:    {{StartMin: 0, EndMin: 1440}},
					time.Saturday:  {{StartMin: 0, EndMin: 1440}},
				},
			},
		},
		Hosts: []domain.Host{
			{Name: "h1", Address: "10.0.0.1", CheckCommand: "chk", CheckPeriod: "24x7", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
			{Name: "h2", Address: "10.0.0.2", CheckCommand: "chk", CheckPeriod: "24x7", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
			{Name: "h3", Address: "10.0.0.3", CheckCommand: "chk", CheckPeriod: "24x7", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
		},
	}

	if err := d.applyConfig(context.Background(), rpc.PushConfigRequest{
		ConfigHash:     slice.ConfigHash,
		Active:         true,
		Slice:          &slice,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
	}); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}

	// Schedule all 3 hosts explicitly: 2 due at base, 1 in the future (base+30s).
	d.mu.Lock()
	d.rescheduleLocked(hostCheckKey("h1"), workRoute{realm: "all"}, base)
	d.rescheduleLocked(hostCheckKey("h2"), workRoute{realm: "all"}, base)
	d.rescheduleLocked(hostCheckKey("h3"), workRoute{realm: "all"}, base.Add(30*time.Second))
	d.mu.Unlock()

	// Advance clock by 250ms: h1 and h2 are within the 5s overdue grace period -> 0 overdue.
	clk.Advance(250 * time.Millisecond)
	d.tick()
	if got := d.Info().Stats.OverdueChecks; got != 0 {
		t.Fatalf("OverdueChecks within grace period (+250ms) = %d, want 0", got)
	}

	// Still within grace period at +4s -> still 0 overdue.
	clk.Advance(3750 * time.Millisecond)
	d.tick()
	if got := d.Info().Stats.OverdueChecks; got != 0 {
		t.Fatalf("OverdueChecks within grace period (+4s) = %d, want 0", got)
	}

	// Advance past the 5s grace period (+5.25s total): h1 and h2 are now overdue, h3 is not.
	clk.Advance(1250 * time.Millisecond)
	d.tick()
	info := d.Info()
	if info.Stats.OverdueChecks != 2 {
		t.Fatalf("OverdueChecks past grace period (+5.25s) = %d, want 2", info.Stats.OverdueChecks)
	}

	// Lease the 2 overdue checks: scheduling lag is 5250ms.
	leased := d.LeaseChecks("poller-1", 10)
	if len(leased) != 2 {
		t.Fatalf("leased %d checks, want 2", len(leased))
	}
	d.tick()
	infoAfterLease := d.Info()
	if infoAfterLease.Stats.OverdueChecks != 0 {
		t.Fatalf("expected OverdueChecks == 0 after leasing due checks, got %d", infoAfterLease.Stats.OverdueChecks)
	}
	if infoAfterLease.Stats.LatencyP95Ms < 4900 || infoAfterLease.Stats.LatencyP95Ms > 5700 {
		t.Fatalf("LatencyP95Ms = %.2f, want near 5250ms", infoAfterLease.Stats.LatencyP95Ms)
	}
	if infoAfterLease.Stats.LatencyP955mMs < 4900 || infoAfterLease.Stats.LatencyP955mMs > 5700 {
		t.Fatalf("LatencyP955mMs = %.2f, want near 5250ms", infoAfterLease.Stats.LatencyP955mMs)
	}

	// Advance 61s: 1m p95 expires while 5m p95 remains populated.
	clk.Advance(61 * time.Second)
	infoExpired := d.Info()
	if infoExpired.Stats.LatencyP95Ms != 0 {
		t.Fatalf("expected LatencyP95Ms == 0 after 61s, got %.2f", infoExpired.Stats.LatencyP95Ms)
	}
	if infoExpired.Stats.LatencyP955mMs < 4900 || infoExpired.Stats.LatencyP955mMs > 5700 {
		t.Fatalf("expected LatencyP955mMs still near 5250ms after 61s, got %.2f", infoExpired.Stats.LatencyP955mMs)
	}

	// Demotion resets OverdueChecks to 0.
	d.tick()
	if d.Info().Stats.OverdueChecks != 1 {
		t.Fatalf("expected h3 overdue after +61s, got %d", d.Info().Stats.OverdueChecks)
	}
	d.mu.Lock()
	d.demoteLocked()
	d.mu.Unlock()
	if got := d.Info().Stats.OverdueChecks; got != 0 {
		t.Fatalf("expected OverdueChecks == 0 after demote, got %d", got)
	}
}
