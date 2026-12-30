// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

type countingCanonicalStore struct {
	listCalls atomic.Int32
}

func (s *countingCanonicalStore) ListCanonicalConfigFiles(context.Context) ([]store.CanonicalConfigFile, error) {
	s.listCalls.Add(1)
	return nil, nil
}
func (s *countingCanonicalStore) GetCanonicalConfigFile(context.Context, string) (*store.CanonicalConfigFile, error) {
	return nil, store.ErrNotFound
}
func (s *countingCanonicalStore) PutCanonicalConfigFile(context.Context, store.CanonicalConfigFile, string) (*store.CanonicalConfigFile, error) {
	return nil, nil
}
func (s *countingCanonicalStore) PutCanonicalConfigFileFenced(context.Context, store.CanonicalConfigFile, string, string, int64) (*store.CanonicalConfigFile, error) {
	return nil, nil
}
func (s *countingCanonicalStore) DeleteCanonicalConfigFile(context.Context, string) error {
	return nil
}
func (s *countingCanonicalStore) DeleteCanonicalConfigFileFenced(context.Context, string, string, string, int64) error {
	return nil
}
func (s *countingCanonicalStore) SeedCanonicalConfigFiles(context.Context, []store.CanonicalConfigFile) (bool, error) {
	return false, nil
}

func TestArbiter_SpareRequiresLeaseStoreAndArbiterOutcomeIsIsolated(t *testing.T) {
	// C4: Spare Arbiter without LeaseStore must fail fast with a clear configuration error.
	dir := writeMinimalCfgDir(t)
	if _, err := New(Options{
		Name:      "arb-spare-nodb",
		ConfigDir: dir,
		Spare:     true,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err == nil || !strings.Contains(err.Error(), "database-url") || !strings.Contains(err.Error(), "LeaseStore") {
		t.Fatalf("expected clear error requiring --database-url / LeaseStore, got %v", err)
	}

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	d := &Daemon{
		opts:   Options{Name: "arb-leader", MaxMissed: 2},
		clk:    clock.NewFake(now),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		arbiters: map[string]*satState{
			"arb-p1": {
				cfg: domain.SatelliteConfig{Name: "arb-p1", Role: domain.RoleArbiter, Address: "10.0.0.1", Port: 7770, Spare: false},
			},
			"arb-p2": {
				cfg: domain.SatelliteConfig{Name: "arb-p2", Role: domain.RoleArbiter, Address: "10.0.0.2", Port: 7770, Spare: false},
			},
		},
	}

	d.mu.Lock()
	d.applyArbiterOutcomeLocked(pingOutcome{
		name:      "arb-p1",
		isArbiter: true,
		resp: rpc.PingResponse{
			Info:        domain.DaemonInfo{Active: true, Healthy: true},
			ConfigHash:  "hash-p1",
			LeaderEpoch: 9,
		},
	}, now)
	p1 := d.arbiters["arb-p1"]
	p2 := d.arbiters["arb-p2"]
	d.mu.Unlock()

	if !p1.healthy || !p1.active || p1.configHash != "hash-p1" || p1.leaderEpoch != 9 {
		t.Fatalf("expected matching peer arbiter arb-p1 updated, got %+v", p1)
	}
	if p2.healthy || p2.active || p2.configHash != "" || p2.leaderEpoch != 0 {
		t.Fatalf("expected non-matching peer arbiter arb-p2 untouched, got %+v", p2)
	}
}

func TestArbiter_ReadOnlySyncSkipsCanonicalList(t *testing.T) {
	cs := &countingCanonicalStore{}
	d := &Daemon{
		opts:           Options{Name: "arb-ro", ReadOnlyConfig: true},
		canonicalStore: cs,
	}
	if err := d.syncCanonicalConfigOnTakeover(context.Background()); err != nil {
		t.Fatalf("syncCanonicalConfigOnTakeover: %v", err)
	}
	if got := cs.listCalls.Load(); got != 0 {
		t.Fatalf("expected 0 ListCanonicalConfigFiles calls when ReadOnlyConfig=true, got %d", got)
	}
}
