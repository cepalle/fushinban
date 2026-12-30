// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestArbiter_StepDownAndApplyConfigClearCachesWithoutPinningCompiledConfig(t *testing.T) {
	dir := writeMinimalCfgDir(t)
	sched := newFakeSatellite(t, "sched-1", domain.RoleScheduler, "All", false)
	arb, err := New(Options{
		Name:       "arb-gc-clear",
		ConfigDir:  dir,
		Satellites: []domain.SatelliteConfig{sched.cfg},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	arb.Reconcile(context.Background())

	arb.mu.RLock()
	if arb.placement.cfg == nil || !arb.peerCache.valid || len(arb.hostRoutes) == 0 || len(arb.pushedHostOwners) == 0 {
		arb.mu.RUnlock()
		t.Fatalf("expected populated caches after active Reconcile")
	}
	prevHashes := arb.peerCache.hashComputations
	arb.mu.RUnlock()

	// applyCompiledConfig clears placement and peerCache while preserving hashComputations.
	compiled, val, err := arb.loadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	arb.applyCompiledConfig(compiled, val)
	arb.mu.RLock()
	if arb.placement.cfg != nil || arb.placement.owners != nil || arb.peerCache.valid || arb.peerCache.cfg != nil ||
		arb.peerCache.hashComputations != prevHashes {
		arb.mu.RUnlock()
		t.Fatalf("expected applyCompiledConfig to clear placement and peerCache while preserving hashComputations=%d", prevHashes)
	}
	arb.mu.RUnlock()

	// Re-populate caches, then verify step-down clears placement, peerCache, hostRoutes, pushedHostOwners.
	arb.Reconcile(context.Background())
	arb.mu.Lock()
	prevHashes = arb.peerCache.hashComputations
	arb.setActiveLocked(false)
	if arb.placement.cfg != nil || arb.placement.owners != nil || arb.peerCache.valid || arb.peerCache.cfg != nil ||
		len(arb.hostRoutes) != 0 || len(arb.pushedHostOwners) != 0 || arb.peerCache.hashComputations != prevHashes {
		arb.mu.Unlock()
		t.Fatalf("expected step-down to clear caches and preserve hashComputations=%d", prevHashes)
	}
	arb.mu.Unlock()
}
