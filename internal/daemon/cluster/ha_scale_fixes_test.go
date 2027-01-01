// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type singletonLeaseMemoryStore struct {
	*memory.Store
	mu     sync.Mutex
	leases map[string]store.Lease
	epoch  map[string]int64
}

var _ store.LeaseStore = (*singletonLeaseMemoryStore)(nil)

func newSingletonLeaseMemoryStore() *singletonLeaseMemoryStore {
	return &singletonLeaseMemoryStore{
		Store:  memory.New(),
		leases: make(map[string]store.Lease),
		epoch:  make(map[string]int64),
	}
}

func (s *singletonLeaseMemoryStore) AcquireOrRenewLease(_ context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	cur, ok := s.leases[key]
	if ok && cur.ExpiresAt.After(now) {
		if cur.Holder == holder {
			cur.ExpiresAt = now.Add(ttl)
			s.leases[key] = cur
			return cur, true, nil
		}
		return cur, false, nil
	}
	s.epoch[key]++
	l := store.Lease{
		Key:       key,
		Holder:    holder,
		Epoch:     s.epoch[key],
		ExpiresAt: now.Add(ttl),
	}
	s.leases[key] = l
	return l, true, nil
}

func (s *singletonLeaseMemoryStore) ReleaseLease(_ context.Context, key, holder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.leases[key]; ok && cur.Holder == holder {
		delete(s.leases, key)
	}
	return nil
}

func (s *singletonLeaseMemoryStore) GetLease(_ context.Context, key string) (*store.Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.leases[key]
	if !ok || !cur.ExpiresAt.After(time.Now().UTC()) {
		return nil, store.ErrNotFound
	}
	cp := cur
	return &cp, nil
}

func (s *singletonLeaseMemoryStore) steal(key, newHolder string, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch[key]++
	s.leases[key] = store.Lease{
		Key:       key,
		Holder:    newHolder,
		Epoch:     s.epoch[key],
		ExpiresAt: time.Now().UTC().Add(ttl),
	}
}

func TestAllInOne_SingletonLeaseLossIsFatalAndShutsDown(t *testing.T) {
	tmp := t.TempDir()
	cfg := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name lease-host
	address 127.0.0.1
	check_command chk_ok
	check_interval 30
	max_check_attempts 1
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "cfg.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	st := newSingletonLeaseMemoryStore()
	aio, err := NewAllInOne(AllInOneOptions{
		ConfigDir:         tmp,
		Token:             "lease-tok",
		MaxPlugins:        2,
		Store:             st,
		SingletonLeaseTTL: 120 * time.Millisecond,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewAllInOne: %v", err)
	}

	// Verify HTTP server timeouts match RPC server defaults reconciled with cmd/fushinban.
	for i, srv := range aio.servers {
		if srv.ReadHeaderTimeout != 5*time.Second || srv.ReadTimeout != 65*time.Second || srv.WriteTimeout != 0 || srv.IdleTimeout != 90*time.Second || srv.MaxHeaderBytes != 1<<20 {
			t.Fatalf("server[%d] timeouts = (%v, %v, %v, %v, %d), want (5s, 65s, 0s, 90s, %d)",
				i, srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout, srv.MaxHeaderBytes, 1<<20)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- aio.Run(ctx) }()

	// Wait until the cluster is running and Scheduler has received config.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if aio.Scheduler.Info().Active {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !aio.Scheduler.Info().Active {
		t.Fatal("AllInOne Scheduler did not become active before lease steal test")
	}

	// Simulate another instance acquiring allinone:singleton in the shared DB.
	st.steal(allInOneSingletonLeaseKey, "other-allinone-instance", 30*time.Second)

	// AllInOne.Run must detect lease loss on the next renewal tick and exit fatally with ErrSingletonLeaseLost.
	select {
	case err := <-done:
		if !errors.Is(err, ErrSingletonLeaseLost) {
			t.Fatalf("expected ErrSingletonLeaseLost, got %v", err)
		}
	case <-time.After(8 * time.Second):
		cancel()
		t.Fatal("AllInOne.Run did not shut down promptly after losing allinone:singleton lease")
	}
}
