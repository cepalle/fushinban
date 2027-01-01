// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type countingLookupStore struct {
	*memory.Store
	getHostCalls      atomic.Int64
	getServiceCalls   atomic.Int64
	getHostsByNames   atomic.Int64
	getServicesByKeys atomic.Int64
}

func (c *countingLookupStore) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	c.getHostCalls.Add(1)
	return c.Store.GetHost(ctx, name)
}

func (c *countingLookupStore) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	c.getServiceCalls.Add(1)
	return c.Store.GetService(ctx, hostName, desc)
}

func (c *countingLookupStore) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	c.getHostsByNames.Add(1)
	return c.Store.GetHostsByNames(ctx, names, omitLongOutput)
}

func (c *countingLookupStore) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	c.getServicesByKeys.Add(1)
	return c.Store.GetServicesByKeys(ctx, keys, omitLongOutput)
}

type recordingLongOutputModule struct {
	name  string
	needs bool

	mu   sync.Mutex
	seen []domain.Brok
	done chan struct{}
	want int
}

func (m *recordingLongOutputModule) Name() string          { return m.name }
func (m *recordingLongOutputModule) NeedsLongOutput() bool { return m.needs }
func (m *recordingLongOutputModule) Init(_ context.Context, _ map[string]any) error {
	return nil
}
func (m *recordingLongOutputModule) Close() error { return nil }
func (m *recordingLongOutputModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	m.mu.Lock()
	m.seen = append(m.seen, broks...)
	reached := m.want > 0 && len(m.seen) >= m.want
	m.mu.Unlock()
	if reached {
		select {
		case m.done <- struct{}{}:
		default:
		}
	}
	return nil
}

func buildUnchangedBrokBatch(t testing.TB, count int) ([]domain.HostStatus, []domain.ServiceStatus, []domain.Brok) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	hosts := make([]domain.HostStatus, count)
	svcs := make([]domain.ServiceStatus, count)
	broks := make([]domain.Brok, 0, count*2)
	var seq uint64
	for i := range count {
		hName := fmt.Sprintf("host-%03d", i)
		hLong := fmt.Sprintf("long host diagnostic output #%d", i)
		hosts[i] = domain.HostStatus{
			Name: hName, Realm: "All", State: domain.HostUp, Output: "OK",
			LongOutput: hLong, UpdatedAt: now,
		}
		hWire := hosts[i]
		hWire.LongOutput = ""
		hRaw, _ := json.Marshal(hWire)
		seq++
		broks = append(broks, domain.Brok{
			Seq: seq, Type: domain.BrokHostStatus, Source: "sched-1", Timestamp: now,
			Payload: hRaw, LongOutputMode: domain.BrokLongOutputUnchanged,
		})

		sLong := fmt.Sprintf("long service diagnostic output #%d", i)
		svcs[i] = domain.ServiceStatus{
			HostName: hName, Description: "HTTP", Realm: "All", State: domain.ServiceOK, Output: "200 OK",
			LongOutput: sLong, UpdatedAt: now,
		}
		sWire := svcs[i]
		sWire.LongOutput = ""
		sRaw, _ := json.Marshal(sWire)
		seq++
		broks = append(broks, domain.Brok{
			Seq: seq, Type: domain.BrokServiceStatus, Source: "sched-1", Timestamp: now,
			Payload: sRaw, LongOutputMode: domain.BrokLongOutputUnchanged,
		})
	}
	return hosts, svcs, broks
}

func TestBrokerModules_NoNPlusOneQueriesForLongOutput(t *testing.T) {
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	hosts, svcs, broks := buildUnchangedBrokBatch(t, 20)

	// 1. Standard modules that never read LongOutput (perfdata-file, nagios-log, audit-log, custom non-needer)
	// MUST perform ZERO store lookups when BrokLongOutputUnchanged broks arrive.
	st1 := &countingLookupStore{Store: memory.New()}
	t.Cleanup(st1.Close)
	for _, h := range hosts {
		if err := st1.UpsertHostStatus(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range svcs {
		if err := st1.UpsertServiceStatus(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	brk1 := mustNew(t, Options{
		Name:              "broker-no-long",
		Store:             st1,
		RetentionInterval: -1,
		Logger:            discard,
		ModuleConfigs: map[string]map[string]any{
			"nagios-log":    {"path": filepath.Join(dir, "nagios.log")},
			"perfdata-file": {"path": filepath.Join(dir, "perfdata.log")},
		},
	})
	t.Cleanup(brk1.CloseModules)

	nonNeeder := &recordingLongOutputModule{name: "passive-observer", needs: false, done: make(chan struct{}, 1), want: len(broks)}
	if err := brk1.RegisterModule(nonNeeder); err != nil {
		t.Fatal(err)
	}
	if err := brk1.EnableModules([]string{"nagios-log", "perfdata-file", "audit-log"}); err != nil {
		t.Fatalf("EnableModules: %v", err)
	}

	brk1.dispatchModules(broks)
	select {
	case <-nonNeeder.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for non-needer module to process broks")
	}
	brk1.CloseModules()

	if st1.getHostCalls.Load() != 0 || st1.getServiceCalls.Load() != 0 ||
		st1.getHostsByNames.Load() != 0 || st1.getServicesByKeys.Load() != 0 {
		t.Fatalf("expected ZERO DB lookups when no LongOutputNeeder module is registered, got GetHost=%d GetService=%d GetHostsByNames=%d GetServicesByKeys=%d",
			st1.getHostCalls.Load(), st1.getServiceCalls.Load(), st1.getHostsByNames.Load(), st1.getServicesByKeys.Load())
	}

	// 2. Opt-in LongOutputNeeder module MUST hydrate LongOutput accurately using a single batched
	// GetHostsByNames + GetServicesByKeys call per batch (ZERO N+1 GetHost / GetService calls!).
	st2 := &countingLookupStore{Store: memory.New()}
	t.Cleanup(st2.Close)
	for _, h := range hosts {
		if err := st2.UpsertHostStatus(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range svcs {
		if err := st2.UpsertServiceStatus(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	brk2 := mustNew(t, Options{Name: "broker-with-long", Store: st2, RetentionInterval: -1, Logger: discard})
	t.Cleanup(brk2.CloseModules)

	needer := &recordingLongOutputModule{name: "long-needer", needs: true, done: make(chan struct{}, 1), want: len(broks)}
	if err := brk2.RegisterModule(needer); err != nil {
		t.Fatal(err)
	}

	brk2.dispatchModules(broks)
	select {
	case <-needer.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for LongOutputNeeder module to process broks")
	}
	brk2.CloseModules()

	if st2.getHostCalls.Load() != 0 || st2.getServiceCalls.Load() != 0 {
		t.Fatalf("N+1 regression: expected 0 per-brok GetHost/GetService calls, got GetHost=%d GetService=%d",
			st2.getHostCalls.Load(), st2.getServiceCalls.Load())
	}
	if st2.getHostsByNames.Load() != 1 || st2.getServicesByKeys.Load() != 1 {
		t.Fatalf("expected exactly 1 batched GetHostsByNames and 1 GetServicesByKeys call, got hosts=%d svcs=%d",
			st2.getHostsByNames.Load(), st2.getServicesByKeys.Load())
	}

	needer.mu.Lock()
	defer needer.mu.Unlock()
	if len(needer.seen) != len(broks) {
		t.Fatalf("expected %d broks delivered to needer, got %d", len(broks), len(needer.seen))
	}
	for _, b := range needer.seen {
		switch b.Type {
		case domain.BrokHostStatus:
			var h domain.HostStatus
			if err := json.Unmarshal(b.Payload, &h); err != nil {
				t.Fatal(err)
			}
			if h.LongOutput == "" {
				t.Fatalf("host %s missing hydrated LongOutput", h.Name)
			}
		case domain.BrokServiceStatus:
			var s domain.ServiceStatus
			if err := json.Unmarshal(b.Payload, &s); err != nil {
				t.Fatal(err)
			}
			if s.LongOutput == "" {
				t.Fatalf("service %s/%s missing hydrated LongOutput", s.HostName, s.Description)
			}
		}
	}
}

func BenchmarkDispatchModules_LongOutputUnchangedNoNeeder(b *testing.B) {
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := &countingLookupStore{Store: memory.New()}
	defer st.Close()

	hosts, svcs, broks := buildUnchangedBrokBatch(b, 50)
	for _, h := range hosts {
		_ = st.UpsertHostStatus(ctx, h)
	}
	for _, s := range svcs {
		_ = st.UpsertServiceStatus(ctx, s)
	}

	brk, err := New(Options{Name: "broker-bench", Store: st, RetentionInterval: -1, Logger: discard})
	if err != nil {
		b.Fatal(err)
	}
	defer brk.CloseModules()
	mod := &recordingLongOutputModule{name: "bench-noop", needs: false}
	if err := brk.RegisterModule(mod); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for range b.N {
		brk.dispatchModules(broks)
	}
	b.StopTimer()
	brk.CloseModules()
	if st.getHostCalls.Load() != 0 || st.getServiceCalls.Load() != 0 ||
		st.getHostsByNames.Load() != 0 || st.getServicesByKeys.Load() != 0 {
		b.Fatalf("expected 0 DB queries during benchmark, got GetHost=%d GetService=%d GetHostsByNames=%d GetServicesByKeys=%d",
			st.getHostCalls.Load(), st.getServiceCalls.Load(), st.getHostsByNames.Load(), st.getServicesByKeys.Load())
	}
}
