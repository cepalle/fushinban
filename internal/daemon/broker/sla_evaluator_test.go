// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/sla"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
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
	seen := make(map[string]int)
	submit := func(_ context.Context, req rpc.PassiveCheckRequest) error {
		seen[req.HostName]++
		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	slow.reads, slow.cancel = 8, cancel // three reads for each host: yesterday, the start of the window, today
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
	slow.reads, slow.cancel = 5, cancel
	if _, err := d.EvaluateSLAOnce(ctx, now, submit); err != nil {
		t.Fatal(err)
	}
	if seen["c"] != 1 || seen["a"] != 0 {
		t.Fatalf("second run evaluated %v, want it to start with c", seen)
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
