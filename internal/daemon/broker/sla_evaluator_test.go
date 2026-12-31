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
