// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestLot2_BrokerSLAEvaluatorSubmitsPassiveAlertAndRollups(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Date(2027, 3, 15, 12, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "pay-01", Description: "Checkout",
		State: domain.ServiceOK, LastHardState: domain.ServiceOK,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	// Simulate a 2-hour CRITICAL outage within the 24h window -> 91.67% availability (< 99.5% target).
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
		State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-24 * time.Hour),
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
		State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-6 * time.Hour),
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
		State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-4 * time.Hour),
	})

	cfgJSON, _ := json.Marshal(map[string]any{
		"hosts": []domain.Host{{Name: "pay-01"}},
		"services": []domain.Service{{
			HostName: "pay-01", Description: "Checkout",
			SLATarget: 99.5, SLAWarningMargin: 0.3, SLAWindow: "24h",
		}},
		"time_periods": []domain.TimePeriod{},
	})
	arb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"info":{"name":"arbiter-1","role":"arbiter","active":true},"config_hash":"h1"}`))
		case "/rpc/config-objects":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cfgJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer arb.Close()

	d1, err := New(Options{Name: "broker-1", ArbiterURL: arb.URL, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := New(Options{Name: "broker-2", ArbiterURL: arb.URL, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	d1.mu.Lock()
	d1.configHash = "h1"
	d1.mu.Unlock()
	d2.mu.Lock()
	d2.configHash = "h1"
	d2.mu.Unlock()

	var submitted []rpc.PassiveCheckRequest
	submitFn := func(_ context.Context, req rpc.PassiveCheckRequest) error {
		submitted = append(submitted, req)
		return nil
	}

	res, err := d1.EvaluateSLAOnce(ctx, now, submitFn)
	if err != nil {
		t.Fatalf("EvaluateSLAOnce broker-1: %v", err)
	}
	if len(res) != 1 || res[0].Status != sla.ComplianceBreached {
		t.Fatalf("expected 1 breached SLA, got %+v", res)
	}
	if len(submitted) != 1 {
		t.Fatalf("expected 1 passive SLA alert submitted to Scheduler, got %d", len(submitted))
	}
	p := submitted[0]
	if p.HostName != "pay-01" || p.ServiceDesc != "SLA: Checkout" || p.ExitCode != 2 || !strings.Contains(p.Output, "SLA CRITICAL") {
		t.Fatalf("unexpected passive SLA alert: %+v", p)
	}
	if !strings.Contains(p.PerfdataRaw, "availability=") || !strings.Contains(p.PerfdataRaw, "budget_remaining=") {
		t.Fatalf("expected SLA perfdata, got %q", p.PerfdataRaw)
	}

	// Lease isolation: a second active Broker does NOT emit duplicate passive checks while broker-1 holds the lease.
	res2, err := d2.EvaluateSLAOnce(ctx, now, submitFn)
	if err != nil {
		t.Fatalf("EvaluateSLAOnce broker-2: %v", err)
	}
	if len(res2) != 0 || len(submitted) != 1 {
		t.Fatalf("expected lease to prevent broker-2 duplicate evaluation, got res2=%d submitted=%d", len(res2), len(submitted))
	}

	// Verify daily rollup for yesterday was persisted!
	rollups, err := st.ListSLADailyRollups(ctx, "pay-01", "Checkout", now.Add(-48*time.Hour), now)
	if err != nil || len(rollups) != 1 {
		t.Fatalf("expected 1 persisted daily rollup, got len=%d err=%v", len(rollups), err)
	}
}

// slowHistory ends the context of a run after a number of reads of the history.
type slowHistory struct {
	store.Store
	reads  int
	cancel context.CancelFunc
}

func (s *slowHistory) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	if s.reads--; s.reads == 0 {
		s.cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.EachStateChange(ctx, f, fn)
}

func slaDaemon(t *testing.T, st store.Store, objects map[string]any) *Daemon {
	t.Helper()
	cfgJSON, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	arb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/rpc/ping" {
			_, _ = w.Write([]byte(`{"info":{"name":"arbiter-1","role":"arbiter","active":true},"config_hash":"h1"}`))
			return
		}
		_, _ = w.Write(cfgJSON)
	}))
	t.Cleanup(arb.Close)
	d, err := New(Options{Name: "broker-1", ArbiterURL: arb.URL, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	d.configHash = "h1"
	return d
}

// A run that lacks time keeps its rollups, and the next one goes on with the objects left out.
func TestEvaluateSLA_GoesOnWhereItStopped(t *testing.T) {
	st := memory.New()
	defer st.Close()
	now := time.Date(2027, 3, 15, 12, 0, 0, 0, time.UTC)
	since := now.Add(-72 * time.Hour)
	var hosts []domain.Host
	for _, name := range []string{"a", "b", "c", "d"} {
		hosts = append(hosts, domain.Host{Name: name, SLATarget: 99, SLAWindow: "24h"})
		if err := st.UpsertHostStatus(t.Context(), domain.HostStatus{Name: name, LastHardStateChange: &since}); err != nil {
			t.Fatal(err)
		}
	}
	slow := &slowHistory{Store: st}
	d := slaDaemon(t, slow, map[string]any{"hosts": hosts})
	d.slaChunkSize = 2 // 2 chunks: {a,b} then {c,d}; each batched chunk does 3 EachStateChange reads
	seen := make(map[string]int)
	submit := func(_ context.Context, req rpc.PassiveCheckRequest) error {
		seen[req.HostName]++
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	slow.reads, slow.cancel = 5, cancel // chunk 1 {a,b} takes 3 reads; chunk 2 {c,d} cancels on read 5
	if _, err := d.EvaluateSLAOnce(ctx, now, submit); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen["a"] != 1 || seen["b"] != 1 {
		t.Fatalf("first run evaluated %v, want a and b", seen)
	}
	if rollups, err := st.ListSLADailyRollups(t.Context(), "a", "", now.Add(-48*time.Hour), now); err != nil || len(rollups) != 1 {
		t.Fatalf("%d rollups, %v: the work of a run without time is lost", len(rollups), err)
	}
	slow.reads = 0
	clear(seen)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	slow.reads, slow.cancel = 4, cancel // chunk 1 {c,d} takes 3 reads; chunk 2 {a,b} cancels on read 4
	if _, err := d.EvaluateSLAOnce(ctx, now, submit); err != nil {
		t.Fatal(err)
	}
	if seen["c"] != 1 || seen["d"] != 1 || seen["a"] != 0 {
		t.Fatalf("second run evaluated %v, want it to start with c and d", seen)
	}
}

type slaQueryCounter struct {
	store.Store
	eachCalls int
	lastCalls int
}

func (c *slaQueryCounter) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	c.eachCalls++
	return c.Store.EachStateChange(ctx, f, fn)
}

func (c *slaQueryCounter) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	c.lastCalls++
	return c.Store.LastStateChanges(ctx, f, before)
}

// EvaluateSLAOnce caches parsed SLA targets per config_hash and batches DB history queries
// across targets sharing a window/timeperiod instead of executing N+1 loops.
func TestEvaluateSLA_BatchesQueriesAndCachesConfigByHash(t *testing.T) {
	ctx := t.Context()
	base := memory.New()
	defer base.Close()
	now := time.Date(2027, 3, 15, 12, 0, 0, 0, time.UTC)
	since := now.Add(-72 * time.Hour)

	const totalTargets = 12
	hosts := make([]domain.Host, 0, totalTargets)
	for i := range totalTargets {
		name := "h-" + string(rune('a'+i))
		hosts = append(hosts, domain.Host{Name: name, SLATarget: 99.0, SLAWindow: "24h"})
		if err := base.UpsertHostStatus(ctx, domain.HostStatus{Name: name, LastHardStateChange: &since}); err != nil {
			t.Fatal(err)
		}
	}

	cfgJSON, err := json.Marshal(map[string]any{"hosts": hosts})
	if err != nil {
		t.Fatal(err)
	}
	configFetches := 0
	arb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/rpc/ping" {
			_, _ = w.Write([]byte(`{"info":{"name":"arbiter-1","role":"arbiter","active":true},"config_hash":"h1"}`))
			return
		}
		configFetches++
		_, _ = w.Write(cfgJSON)
	}))
	defer arb.Close()

	counter := &slaQueryCounter{Store: base}
	d, err := New(Options{Name: "broker-1", ArbiterURL: arb.URL, Store: counter})
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.configHash = "h1"
	d.mu.Unlock()

	noopSubmit := func(context.Context, rpc.PassiveCheckRequest) error { return nil }
	res1, err := d.EvaluateSLAOnce(ctx, now, noopSubmit)
	if err != nil || len(res1) != totalTargets {
		t.Fatalf("run 1: len=%d err=%v", len(res1), err)
	}
	// All 12 targets share (24h, "") -> only 3 batched segments (yesterday, lead, live), NOT 36!
	if counter.eachCalls > 3 || counter.lastCalls > 3 {
		t.Fatalf("expected batched history queries (<=3 each), got each=%d last=%d for %d targets", counter.eachCalls, counter.lastCalls, totalTargets)
	}
	if configFetches != 1 {
		t.Fatalf("expected 1 config fetch on run 1, got %d", configFetches)
	}

	// Second run with the same config_hash reuses cached parsed targets without fetching/unmarshaling config.
	res2, err := d.EvaluateSLAOnce(ctx, now, noopSubmit)
	if err != nil || len(res2) != totalTargets {
		t.Fatalf("run 2: len=%d err=%v", len(res2), err)
	}
	if configFetches != 1 {
		t.Fatalf("expected cached SLA config on unchanged config_hash (1 fetch total), got %d", configFetches)
	}
	// With yesterday's rollups persisted on run 1, run 2 only measures lead + live (2 segments)!
	if counter.eachCalls > 5 || counter.lastCalls > 5 {
		t.Fatalf("expected run 2 to reuse persisted rollups (<=5 cumulative), got each=%d last=%d", counter.eachCalls, counter.lastCalls)
	}

	// Config hash rotation invalidates the SLA config cache cleanly.
	d.mu.Lock()
	d.configHash = "h2"
	d.mu.Unlock()
	if _, err := d.EvaluateSLAOnce(ctx, now, noopSubmit); err != nil {
		t.Fatalf("run 3 after config_hash change: %v", err)
	}
	if configFetches != 2 {
		t.Fatalf("expected config re-fetch after config_hash rotation, got %d", configFetches)
	}
}

// A day without a rollup, because no Broker ran, counts as any other.
func TestEvaluateSLA_FillsMissingDays(t *testing.T) {
	st := memory.New()
	defer st.Close()
	now := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC).Add(time.Hour)
	day := func(n int) time.Time { return now.Truncate(24*time.Hour).AddDate(0, 0, -n) }
	since := day(30)
	if err := st.UpsertHostStatus(t.Context(), domain.HostStatus{Name: "a", LastHardStateChange: &since}); err != nil {
		t.Fatal(err)
	}
	for at, state := range map[time.Time]string{day(30): "UP", day(3): "DOWN", day(2): "UP"} {
		if err := st.AppendStateHistory(t.Context(), domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: "a", State: state, StateType: domain.StateHard, OccurredAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	const secs = 86400
	var stored []store.SLADailyRollup
	for _, n := range []int{5, 4, 2, 1} { // the day when the host was down is missing
		stored = append(stored, store.SLADailyRollup{Day: day(n), ObjectType: domain.ObjectHost, HostName: "a", TotalSeconds: secs, AvailableSeconds: secs})
	}
	if err := st.UpsertSLADailyRollups(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
	d := slaDaemon(t, st, map[string]any{"hosts": []domain.Host{{Name: "a", SLATarget: 99, SLAWindow: "5d"}}})
	res, err := d.EvaluateSLAOnce(t.Context(), now, func(context.Context, rpc.PassiveCheckRequest) error { return nil })
	if err != nil || len(res) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if res[0].UnplannedDowntimeSeconds != secs || res[0].ActualPct > 81 || res[0].ActualPct < 79 {
		t.Fatalf("availability %.2f%% with %.0f s of downtime, want 80%% with %d s", res[0].ActualPct, res[0].UnplannedDowntimeSeconds, secs)
	}
	if rollups, err := st.ListSLADailyRollups(t.Context(), "a", "", day(3), day(3)); err != nil || len(rollups) != 1 {
		t.Fatalf("%d rollups for the missing day, %v, want 1", len(rollups), err)
	}
}

type failingSegmentStore struct {
	store.Store
	failFrom time.Time
	failLast bool
	failEach bool
}

func (s *failingSegmentStore) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	if s.failEach && f.From != nil && f.From.Equal(s.failFrom) {
		return errors.New("transient store read timeout on lead segment")
	}
	return s.Store.EachStateChange(ctx, f, fn)
}

func (s *failingSegmentStore) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	if s.failLast && before.Equal(s.failFrom) {
		return nil, errors.New("transient store read timeout on lead initial state")
	}
	return s.Store.LastStateChanges(ctx, f, before)
}

// H1 regression test: a transient store error on a target's lead segment must skip that
// target completely rather than evaluating only the trailing live segment and emitting a
// false CRITICAL SLA breach.
func TestEvaluateSLA_LeadSegmentErrorSkipsTargetInsteadOfFalseBreach(t *testing.T) {
	now := time.Date(2027, 3, 15, 12, 0, 0, 0, time.UTC)
	leadFrom := now.Add(-24 * time.Hour) // 2027-03-14 12:00 UTC

	for _, tc := range []struct {
		name     string
		failEach bool
		failLast bool
	}{
		{"each_state_change_error", true, false},
		{"last_state_changes_error", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			base := memory.New()
			defer base.Close()

			started := now.Add(-48 * time.Hour)
			_ = base.UpsertHostStatus(ctx, domain.HostStatus{
				Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
				StateType: domain.StateHard, LastHardStateChange: &started,
			})
			_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
				HostName: "pay-01", Description: "Checkout",
				State: domain.ServiceOK, LastHardState: domain.ServiceOK,
				StateType: domain.StateHard, LastHardStateChange: &started,
			})
			// Healthy for the entire 12h lead segment + 10m CRITICAL outage in today's 12h live segment:
			// - Full 24h availability = (86400 - 600)/86400 = 99.31% (MEETS 99.0% target -> OK)
			// - Truncated 12h live segment alone = (43200 - 600)/43200 = 98.61% (< 99.0% -> FALSE CRITICAL!)
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
				State: "OK", StateType: domain.StateHard, OccurredAt: started,
			})
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
				State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-2 * time.Hour),
			})
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
				State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-110 * time.Minute),
			})
			// Pre-seed yesterday's rollup so LeadSegment=[Mar 14 12:00..Mar 15 00:00) and LiveSegment=[Mar 15 00:00..12:00).
			_ = base.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{{
				Day: time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService,
				HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400, AvailableSeconds: 86400,
			}})

			failing := &failingSegmentStore{
				Store:    base,
				failFrom: leadFrom,
				failEach: tc.failEach,
				failLast: tc.failLast,
			}
			d := slaDaemon(t, failing, map[string]any{
				"hosts": []domain.Host{{Name: "pay-01"}},
				"services": []domain.Service{{
					HostName: "pay-01", Description: "Checkout",
					SLATarget: 99.0, SLAWarningMargin: 0.2, SLAWindow: "24h",
				}},
			})

			var submitted []rpc.PassiveCheckRequest
			res, err := d.EvaluateSLAOnce(ctx, now, func(_ context.Context, req rpc.PassiveCheckRequest) error {
				submitted = append(submitted, req)
				return nil
			})
			if err != nil {
				t.Fatalf("EvaluateSLAOnce: %v", err)
			}
			if len(res) != 0 || len(submitted) != 0 {
				t.Fatalf("lead-segment store error must skip target without emitting false CRITICAL; got res=%+v submitted=%+v", res, submitted)
			}
		})
	}
}

type slaScaleSpyStore struct {
	store.Store
	mu             sync.Mutex
	rollupCalls    int
	historyFilters []store.HistoryFilter
}

func (s *slaScaleSpyStore) ListSLADailyRollups(ctx context.Context, hostName, serviceDesc string, from, to time.Time) ([]store.SLADailyRollup, error) {
	s.mu.Lock()
	s.rollupCalls++
	s.mu.Unlock()
	return s.Store.ListSLADailyRollups(ctx, hostName, serviceDesc, from, to)
}

func (s *slaScaleSpyStore) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	s.mu.Lock()
	s.historyFilters = append(s.historyFilters, f)
	s.mu.Unlock()
	return s.Store.EachStateChange(ctx, f, fn)
}

func (s *slaScaleSpyStore) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	s.mu.Lock()
	s.historyFilters = append(s.historyFilters, f)
	s.mu.Unlock()
	return s.Store.LastStateChanges(ctx, f, before)
}

// H10 + L9 regression test: multi-chunk evaluation loads rollups ONCE per run (never O(chunks)),
// separates host chunks from service chunks so host chunks always query with HostsOnly=true,
// and advances slaNext per batch so a slow multi-batch chunk never restarts completed batches.
func TestEvaluateSLA_MultiChunkSingleRollupLoadHostSeparationAndPerBatchResume(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2027, 3, 15, 12, 0, 0, 0, time.UTC)
	since := now.Add(-10 * 24 * time.Hour)

	t.Run("single_rollup_load_and_host_service_chunk_separation", func(t *testing.T) {
		base := memory.New()
		defer base.Close()

		var hosts []domain.Host
		var services []domain.Service
		for i := range 6 {
			hName := fmt.Sprintf("node-%02d", i)
			win := "24h"
			if i%2 == 1 {
				win = "7d"
			}
			hosts = append(hosts, domain.Host{Name: hName, SLATarget: 99.0, SLAWindow: win})
			services = append(services, domain.Service{HostName: hName, Description: "HTTP", SLATarget: 99.0, SLAWindow: win})
			_ = base.UpsertHostStatus(ctx, domain.HostStatus{Name: hName, State: domain.HostUp, LastHardState: domain.HostUp, LastHardStateChange: &since})
			_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: hName, Description: "HTTP", State: domain.ServiceOK, LastHardState: domain.ServiceOK, LastHardStateChange: &since})
		}

		spy := &slaScaleSpyStore{Store: base}
		d := slaDaemon(t, spy, map[string]any{"hosts": hosts, "services": services})
		d.slaChunkSize = 2 // 12 targets -> 6 homogeneous chunks (3 host chunks + 3 service chunks)

		res, err := d.EvaluateSLAOnce(ctx, now, func(context.Context, rpc.PassiveCheckRequest) error { return nil })
		if err != nil {
			t.Fatalf("EvaluateSLAOnce: %v", err)
		}
		if len(res) != 12 {
			t.Fatalf("expected 12 SLA evaluations, got %d", len(res))
		}
		if spy.rollupCalls != 1 {
			t.Fatalf("expected ListSLADailyRollups called ONCE per run across 6 chunks, got %d", spy.rollupCalls)
		}
		for i, f := range spy.historyFilters {
			if len(f.AllowedHosts) > 0 && len(f.AllowedServices) > 0 {
				t.Errorf("history filter #%d mixed hosts and services (L9 regression): %+v", i, f)
			}
			if len(f.AllowedHosts) > 0 && !f.HostsOnly {
				t.Errorf("host chunk history filter #%d missing HostsOnly=true (L9 regression): %+v", i, f)
			}
		}
	})

	t.Run("per_batch_checkpoint_advancement_prevents_chunk_livelock", func(t *testing.T) {
		base := memory.New()
		defer base.Close()

		// 4 hosts inside a SINGLE chunk (slaChunkSize=4), split into 2 batches:
		// Batch 0: a, b (24h -> 3 segments: yesterday backfill, lead, live)
		// Batch 1: c, d (7d -> 3 segments: yesterday backfill, lead, live)
		hosts := []domain.Host{
			{Name: "a", SLATarget: 99.0, SLAWindow: "24h"},
			{Name: "b", SLATarget: 99.0, SLAWindow: "24h"},
			{Name: "c", SLATarget: 99.0, SLAWindow: "7d"},
			{Name: "d", SLATarget: 99.0, SLAWindow: "7d"},
		}
		for _, h := range hosts {
			_ = base.UpsertHostStatus(ctx, domain.HostStatus{Name: h.Name, State: domain.HostUp, LastHardState: domain.HostUp, LastHardStateChange: &since})
		}

		slow := &slowHistory{Store: base}
		d := slaDaemon(t, slow, map[string]any{"hosts": hosts})
		d.slaChunkSize = 4 // single chunk containing BOTH 24h and 7d batches!

		seen := make(map[string]int)
		submit := func(_ context.Context, req rpc.PassiveCheckRequest) error {
			seen[req.HostName]++
			return nil
		}

		// Run 1: batch 0 {a, b} takes 3 EachStateChange reads; cancel on read 5 (mid-batch 1 {c, d}).
		ctx1, cancel1 := context.WithCancel(ctx)
		slow.reads, slow.cancel = 5, cancel1
		if _, err := d.EvaluateSLAOnce(ctx1, now, submit); err != nil {
			t.Fatalf("run 1: %v", err)
		}
		if seen["a"] != 1 || seen["b"] != 1 || seen["c"] != 0 || seen["d"] != 0 {
			t.Fatalf("run 1 evaluated %v, want only batch 0 {a, b}", seen)
		}
		if d.slaNext.HostName != "c" {
			t.Fatalf("expected slaNext to advance to batch 1 start 'c' (not chunk start 'a'), got %+v", d.slaNext)
		}

		// Run 2: cancel after batch 0 of run 2 ({c, d}, 3 reads) -> must finish {c, d} first without restarting {a, b}!
		clear(seen)
		ctx2, cancel2 := context.WithCancel(ctx)
		defer cancel2()
		slow.reads, slow.cancel = 4, cancel2
		if _, err := d.EvaluateSLAOnce(ctx2, now, submit); err != nil {
			t.Fatalf("run 2: %v", err)
		}
		if seen["c"] != 1 || seen["d"] != 1 || seen["a"] != 0 || seen["b"] != 0 {
			t.Fatalf("run 2 evaluated %v, want batch 1 {c, d} without restarting {a, b}", seen)
		}
	})
}

func TestEvaluateSLA_PopulatesBurnRateAndRespectsOptInEscalationWithZeroExtraQueries(t *testing.T) {
	ctx := t.Context()
	base := memory.New()
	defer base.Close()

	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-35 * 24 * time.Hour)

	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	for _, svcDesc := range []string{"DefaultOff", "OptInDirective", "OptInCustomVar"} {
		_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: "pay-01", Description: svcDesc,
			State: domain.ServiceOK, LastHardState: domain.ServiceOK,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		// 30d window at 99.9% target (budget = 2592s):
		// 60s outage in last 1h (16.67x) + 300s outage 3h ago -> 360s in 6h (16.67x).
		// Overall 30d availability is 99.99% (ComplianceMet!), yet multi-window burn rate is fast_burn!
		for _, ev := range []struct {
			at    time.Time
			state string
		}{
			{started, "OK"},
			{now.Add(-3 * time.Hour), "CRITICAL"},
			{now.Add(-175 * time.Minute), "OK"},
			{now.Add(-10 * time.Minute), "CRITICAL"},
			{now.Add(-9 * time.Minute), "OK"},
		} {
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: svcDesc,
				State: ev.state, StateType: domain.StateHard, OccurredAt: ev.at,
			})
		}
	}

	counter := &slaQueryCounter{Store: base}
	d := slaDaemon(t, counter, map[string]any{
		"hosts": []domain.Host{{Name: "pay-01"}},
		"services": []domain.Service{
			{
				HostName: "pay-01", Description: "DefaultOff",
				SLATarget: 99.9, SLAWarningMargin: 0.05, SLAWindow: "30d",
			},
			{
				HostName: "pay-01", Description: "OptInDirective",
				SLATarget: 99.9, SLAWarningMargin: 0.05, SLAWindow: "30d",
				SLABurnRateAlert: true,
			},
			{
				HostName: "pay-01", Description: "OptInCustomVar",
				SLATarget: 99.9, SLAWarningMargin: 0.05, SLAWindow: "30d",
				CustomVars: map[string]string{sla.VarSLABurnRateAlert: "1"},
			},
		},
	})

	submitted := make(map[string]rpc.PassiveCheckRequest)
	res, err := d.EvaluateSLAOnce(ctx, now, func(_ context.Context, req rpc.PassiveCheckRequest) error {
		submitted[req.ServiceDesc] = req
		return nil
	})
	if err != nil {
		t.Fatalf("EvaluateSLAOnce: %v", err)
	}
	if len(res) != 3 {
		t.Fatalf("expected 3 compliance items, got %+v", res)
	}
	for _, item := range res {
		if item.BurnRate == nil {
			t.Fatalf("expected BurnRate on %s", item.ServiceDesc)
		}
		if item.Status != sla.ComplianceMet {
			t.Errorf("%s overall 30d status = %q, want met", item.ServiceDesc, item.Status)
		}
		if item.BurnRate.Status != sla.BurnRateStatusFastBurn {
			t.Errorf("%s BurnRate.Status = %q, want %q", item.ServiceDesc, item.BurnRate.Status, sla.BurnRateStatusFastBurn)
		}
	}

	// Default (opt-in OFF): stays OK (exitCode 0) while STILL emitting burn_rate_* perfdata!
	defSub := submitted["SLA: DefaultOff"]
	if defSub.ExitCode != 0 || !strings.HasPrefix(defSub.Output, "SLA OK") {
		t.Fatalf("default BurnRateAlert=false must NOT flip Met SLA CRITICAL: %+v", defSub)
	}
	if !strings.Contains(defSub.PerfdataRaw, "burn_rate_1h=16.67;") {
		t.Errorf("default service missing burn_rate perfdata: %q", defSub.PerfdataRaw)
	}

	// Opt-in via fushinban_sla_burn_rate_alert AND via _SLA_BURN_RATE_ALERT custom var: escalate to CRITICAL!
	for _, desc := range []string{"SLA: OptInDirective", "SLA: OptInCustomVar"} {
		sub := submitted[desc]
		if sub.ExitCode != 2 || !strings.HasPrefix(sub.Output, "SLA CRITICAL") || !strings.Contains(sub.Output, "[burn: fast_burn") {
			t.Fatalf("%s opt-in fast_burn must escalate to exitCode=2 CRITICAL, got %+v", desc, sub)
		}
		if !strings.Contains(sub.PerfdataRaw, "burn_rate_1h=16.67;") {
			t.Errorf("%s missing burn_rate_1h perfdata: %q", desc, sub.PerfdataRaw)
		}
	}

	// Yesterday backfill + lead + live = 3 history queries for all 3 services, ZERO extra burn-rate queries!
	if counter.eachCalls > 3 || counter.lastCalls > 3 {
		t.Errorf("expected <= 3 history queries, got each=%d last=%d", counter.eachCalls, counter.lastCalls)
	}
}

// HIGH #2 Broker regression test: after UTC midnight with yesterday's daily rollup
// persisted, Broker evaluates exact 1h/6h/24h windows via one extended live history
// read (zero rollup proration, zero false alarms, zero missed fast_burn alarms).
func TestEvaluateSLA_MidnightUTCNoRollupProration(t *testing.T) {
	ctx := t.Context()

	t.Run("no_false_alarm_at_00_05_utc_after_yesterday_14_00_outage", func(t *testing.T) {
		base := memory.New()
		defer base.Close()

		now := time.Date(2027, 4, 10, 0, 5, 0, 0, time.UTC)
		started := now.Add(-35 * 24 * time.Hour)
		_ = base.UpsertHostStatus(ctx, domain.HostStatus{
			Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: "pay-01", Description: "Checkout",
			State: domain.ServiceOK, LastHardState: domain.ServiceOK,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		for _, ev := range []struct {
			at    time.Time
			state string
		}{
			{started, "OK"},
			{time.Date(2027, 4, 9, 14, 0, 0, 0, time.UTC), "CRITICAL"},
			{time.Date(2027, 4, 9, 16, 0, 0, 0, time.UTC), "OK"},
			{time.Date(2027, 4, 9, 23, 30, 0, 0, time.UTC), "OK"},
		} {
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
				State: ev.state, StateType: domain.StateHard, OccurredAt: ev.at,
			})
		}
		_ = base.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{{
			Day: time.Date(2027, 4, 9, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService,
			HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400,
			AvailableSeconds: 79200, UnplannedDowntimeSeconds: 7200,
		}})

		counter := &slaQueryCounter{Store: base}
		d := slaDaemon(t, counter, map[string]any{
			"hosts": []domain.Host{{Name: "pay-01"}},
			"services": []domain.Service{{
				HostName: "pay-01", Description: "Checkout",
				SLATarget: 99.64, SLAWarningMargin: 0.05, SLAWindow: "30d", SLABurnRateAlert: true,
			}},
		})

		var submitted []rpc.PassiveCheckRequest
		res, err := d.EvaluateSLAOnce(ctx, now, func(_ context.Context, req rpc.PassiveCheckRequest) error {
			submitted = append(submitted, req)
			return nil
		})
		if err != nil {
			t.Fatalf("EvaluateSLAOnce: %v", err)
		}
		if len(res) != 1 || res[0].BurnRate == nil {
			t.Fatalf("expected 1 compliance item with BurnRate, got %+v", res)
		}
		if res[0].BurnRate.Status != sla.BurnRateStatusOK || res[0].BurnRate.BurnRate1h != 0 || res[0].BurnRate.BurnRate6h != 0 {
			t.Fatalf("expected ok (0x 1h/6h) at 00:05 UTC, NOT false fast_burn: %+v", res[0].BurnRate)
		}
		if len(submitted) != 1 || submitted[0].ExitCode != 0 {
			t.Fatalf("expected passive check OK (exitCode 0) with no false fast_burn alarm, got %+v", submitted)
		}
		// Lead + Live = 2 history queries (yesterday already rolled up, zero extra burn queries).
		if counter.eachCalls > 2 || counter.lastCalls > 2 {
			t.Errorf("expected <= 2 history queries, got each=%d last=%d", counter.eachCalls, counter.lastCalls)
		}
	})

	t.Run("no_missed_alarm_at_00_10_utc_when_outage_started_23_40_yesterday", func(t *testing.T) {
		base := memory.New()
		defer base.Close()

		now := time.Date(2027, 4, 10, 0, 10, 0, 0, time.UTC)
		started := now.Add(-35 * 24 * time.Hour)
		outageStart := time.Date(2027, 4, 9, 23, 40, 0, 0, time.UTC)
		_ = base.UpsertHostStatus(ctx, domain.HostStatus{
			Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: "pay-01", Description: "Checkout",
			State: domain.ServiceCritical, LastHardState: domain.ServiceCritical,
			StateType: domain.StateHard, LastHardStateChange: &outageStart,
		})
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
			State: "OK", StateType: domain.StateHard, OccurredAt: started,
		})
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
			State: "CRITICAL", StateType: domain.StateHard, OccurredAt: outageStart,
		})
		_ = base.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{{
			Day: time.Date(2027, 4, 9, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService,
			HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400,
			AvailableSeconds: 85200, UnplannedDowntimeSeconds: 1200,
		}})

		counter := &slaQueryCounter{Store: base}
		d := slaDaemon(t, counter, map[string]any{
			"hosts": []domain.Host{{Name: "pay-01"}},
			"services": []domain.Service{{
				HostName: "pay-01", Description: "Checkout",
				SLATarget: 99.5, SLAWindow: "30d", SLABurnRateAlert: true,
			}},
		})

		var submitted []rpc.PassiveCheckRequest
		res, err := d.EvaluateSLAOnce(ctx, now, func(_ context.Context, req rpc.PassiveCheckRequest) error {
			submitted = append(submitted, req)
			return nil
		})
		if err != nil {
			t.Fatalf("EvaluateSLAOnce: %v", err)
		}
		if len(res) != 1 || res[0].BurnRate == nil {
			t.Fatalf("expected 1 compliance item with BurnRate, got %+v", res)
		}
		if res[0].BurnRate.Status != sla.BurnRateStatusFastBurn || res[0].BurnRate.BurnRate6h != 16.67 {
			t.Fatalf("expected true fast_burn at 00:10 UTC for 23:40 outage, NOT diluted slow_burn: %+v", res[0].BurnRate)
		}
		if len(submitted) != 1 || submitted[0].ExitCode != 2 || !strings.Contains(submitted[0].Output, "[burn: fast_burn") {
			t.Fatalf("expected opt-in fast_burn CRITICAL escalation, got %+v", submitted)
		}
		if counter.eachCalls > 2 || counter.lastCalls > 2 {
			t.Errorf("expected <= 2 history queries, got each=%d last=%d", counter.eachCalls, counter.lastCalls)
		}
	})
}
