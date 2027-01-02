// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestSLACompliance_ExcludesSLAManagedServices(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	for _, desc := range []string{"HTTP", "SLA", "SLA: HTTP"} {
		_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: "web-01", Description: desc,
			State: domain.ServiceOK, LastHardState: domain.ServiceOK,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
	}

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash": "sla-managed-excl",
			"hosts": []domain.Host{
				{Name: "web-01", SLATarget: 99.5, SLAWindow: "24h"},
			},
			"services": []domain.Service{
				{HostName: "web-01", Description: "HTTP", SLATarget: 99.5, SLAWindow: "24h"},
				{
					HostName: "web-01", Description: "SLA", SLATarget: 99.5, SLAWindow: "24h",
					CustomVars: map[string]string{config.VarSLAManaged: "1"},
				},
				{
					HostName: "web-01", Description: "SLA: HTTP", SLATarget: 99.5, SLAWindow: "24h",
					CustomVars: map[string]string{strings.ToLower(config.VarSLAManaged): "1"},
				},
			},
		},
	}

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	srv.nowFunc = func() time.Time { return now }

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sla-compliance status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp sla.ComplianceResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Summary.Total != 2 || len(resp.Items) != 2 {
		t.Fatalf("expected exactly 2 items (excluding VarSLAManaged services), got %+v", resp)
	}
	for _, it := range resp.Items {
		if it.ServiceDesc == "SLA" || it.ServiceDesc == "SLA: HTTP" {
			t.Fatalf("synthesized SLA-managed service leaked into compliance report: %+v", it)
		}
	}
}

func TestSLACompliance_DeterministicBreachFirstOrdering(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	// 24h window: 86,400 seconds total.
	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "app-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "app-02", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})

	type svcSeed struct {
		host     string
		desc     string
		downSecs int // unplanned CRITICAL seconds inside the 24h window
	}
	// Target = 99.0%, default warning margin = 0.5% (warning threshold = 99.5%):
	// - app-02/MetZ:        0s down -> 100.00% (met, margin +1.00)
	// - app-01/MetA:        0s down -> 100.00% (met, margin +1.00)
	// - app-01/Warn:      691s down -> ~99.20% (warning, margin +0.20)
	// - app-01/BreachMin: 1296s down -> ~98.50% (breached, margin -0.50)
	// - app-02/BreachMax: 8640s down -> ~90.00% (breached, margin -9.00)
	seeds := []svcSeed{
		{host: "app-02", desc: "MetZ", downSecs: 0},
		{host: "app-01", desc: "MetA", downSecs: 0},
		{host: "app-01", desc: "Warn", downSecs: 691},
		{host: "app-01", desc: "BreachMin", downSecs: 1296},
		{host: "app-02", desc: "BreachMax", downSecs: 8640},
	}

	var cfgServices []domain.Service
	for _, sd := range seeds {
		_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: sd.host, Description: sd.desc,
			State: domain.ServiceOK, LastHardState: domain.ServiceOK,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: sd.host, ServiceDesc: sd.desc,
			State: "OK", StateType: domain.StateHard, OccurredAt: started,
		})
		if sd.downSecs > 0 {
			downAt := now.Add(-12 * time.Hour)
			_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: sd.host, ServiceDesc: sd.desc,
				State: "CRITICAL", StateType: domain.StateHard, OccurredAt: downAt,
			})
			_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: sd.host, ServiceDesc: sd.desc,
				State: "OK", StateType: domain.StateHard, OccurredAt: downAt.Add(time.Duration(sd.downSecs) * time.Second),
			})
		}
		cfgServices = append(cfgServices, domain.Service{
			HostName: sd.host, Description: sd.desc, SLATarget: 99.0, SLAWindow: "24h",
		})
	}

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash":     "sla-order",
			"hosts":    []domain.Host{{Name: "app-01"}, {Name: "app-02"}},
			"services": cfgServices,
		},
	}

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	srv.nowFunc = func() time.Time { return now }

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}

	wantItems := []string{
		"breached:app-02/BreachMax",
		"breached:app-01/BreachMin",
		"warning:app-01/Warn",
		"met:app-01/MetA",
		"met:app-02/MetZ",
	}
	wantAlerts := []string{
		"critical:app-02/BreachMax",
		"critical:app-01/BreachMin",
		"warning:app-01/Warn",
	}
	wantSummary := sla.ComplianceSummary{Total: 5, Met: 2, Warning: 1, Breached: 2}

	for iter := range 20 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("iter %d: status=%d body=%s", iter, rec.Code, rec.Body.String())
		}
		var resp sla.ComplianceResult
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Summary != wantSummary {
			t.Fatalf("iter %d: Summary = %+v, want %+v", iter, resp.Summary, wantSummary)
		}
		gotItems := make([]string, len(resp.Items))
		for i, it := range resp.Items {
			gotItems[i] = string(it.Status) + ":" + it.HostName + "/" + it.ServiceDesc
		}
		if !slices.Equal(gotItems, wantItems) {
			t.Fatalf("iter %d: Items order = %v, want %v", iter, gotItems, wantItems)
		}
		gotAlerts := make([]string, len(resp.Alerts))
		for i, al := range resp.Alerts {
			gotAlerts[i] = al.Severity + ":" + al.HostName + "/" + al.ServiceDesc
		}
		if !slices.Equal(gotAlerts, wantAlerts) {
			t.Fatalf("iter %d: Alerts order = %v, want %v", iter, gotAlerts, wantAlerts)
		}
	}
}

type unsortedRollupStore struct {
	store.Store
	rollups []store.SLADailyRollup
}

func (u *unsortedRollupStore) ListSLADailyRollups(context.Context, string, string, time.Time, time.Time) ([]store.SLADailyRollup, error) {
	return slices.Clone(u.rollups), nil
}

func TestSLACompliance_InteriorMissingDayGapAndUnsortedRollups(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()

	// 5d rolling window: [2027-03-12 12:00 UTC, 2027-03-17 12:00 UTC) = 432,000 seconds.
	// - Lead:  Mar 12 12:00 -> Mar 13 00:00 (43,200s, OK)
	// - Mar 13: stored rollup (86,400s OK)
	// - Mar 14: MISSING ROLLUP (interior gap!) with a 12h CRITICAL outage (06:00-18:00 = 43,200s down)
	// - Mar 15: stored rollup (86,400s OK)
	// - Mar 16: stored rollup (86,400s OK)
	// - Live:  Mar 17 00:00 -> Mar 17 12:00 (43,200s, OK)
	// Expected: TotalSeconds = 432,000, UnplannedDowntimeSeconds = 43,200, ActualPct = 90.0%, Status = breached.
	now := time.Date(2027, 3, 17, 12, 0, 0, 0, time.UTC)
	started := time.Date(2027, 3, 10, 0, 0, 0, 0, time.UTC)

	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "pay-01", Description: "Checkout",
		State: domain.ServiceOK, LastHardState: domain.ServiceOK,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
		State: "OK", StateType: domain.StateHard, OccurredAt: started,
	})
	// 12-hour outage on the missing rollup day (2027-03-14 06:00 -> 18:00 UTC).
	_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
		State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 3, 14, 6, 0, 0, 0, time.UTC),
	})
	_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
		State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 3, 14, 18, 0, 0, 0, time.UTC),
	})

	// Return rollups intentionally out of chronological order, with a duplicate,
	// a mismatched timeperiod, and today's incomplete day that must be ignored.
	st := &unsortedRollupStore{
		Store: base,
		rollups: []store.SLADailyRollup{
			{Day: time.Date(2027, 3, 16, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400, AvailableSeconds: 86400},
			{Day: time.Date(2027, 3, 17, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 43200, AvailableSeconds: 43200},
			{Day: time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", TimePeriod: "workhours", TotalSeconds: 28800, AvailableSeconds: 28800},
			{Day: time.Date(2027, 3, 13, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400, AvailableSeconds: 86400},
			{Day: time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400, AvailableSeconds: 86400},
			{Day: time.Date(2027, 3, 13, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400, AvailableSeconds: 86400},
		},
	}

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash":  "sla-gap",
			"hosts": []domain.Host{{Name: "pay-01"}},
			"services": []domain.Service{
				{HostName: "pay-01", Description: "Checkout", SLATarget: 99.0, SLAWindow: "5d"},
			},
		},
	}

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	srv.nowFunc = func() time.Time { return now }

	adminUser, _ := base.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sla-compliance status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp sla.ComplianceResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 1 {
		t.Fatalf("expected 1 compliance item, got %+v", resp)
	}
	got := resp.Items[0]
	if got.TotalSeconds != 432000 {
		t.Errorf("TotalSeconds = %.0f, want 432000 (exact 5d with lead+rollups+interior gap+live)", got.TotalSeconds)
	}
	if got.UnplannedDowntimeSeconds != 43200 {
		t.Errorf("UnplannedDowntimeSeconds = %.0f, want 43200 (12h outage on missing interior day)", got.UnplannedDowntimeSeconds)
	}
	if got.ActualPct != 90 {
		t.Errorf("ActualPct = %.2f, want 90.00", got.ActualPct)
	}
	if got.Status != sla.ComplianceBreached {
		t.Errorf("Status = %q, want %q", got.Status, sla.ComplianceBreached)
	}
}

type slaCountingStore struct {
	store.Store
	listRollupsCalls  int
	listHostsCalls    int
	listServicesCalls int
	listDowntimes     int
	lastChangesCalls  int
	eachChangeCalls   int
	mu                chan struct{}
}

func newSLACountingStore(base store.Store) *slaCountingStore {
	return &slaCountingStore{Store: base, mu: make(chan struct{}, 1)}
}

func (c *slaCountingStore) lock()   { c.mu <- struct{}{} }
func (c *slaCountingStore) unlock() { <-c.mu }

func (c *slaCountingStore) ListSLADailyRollups(ctx context.Context, host, svc string, from, to time.Time) ([]store.SLADailyRollup, error) {
	c.lock()
	c.listRollupsCalls++
	c.unlock()
	return c.Store.ListSLADailyRollups(ctx, host, svc, from, to)
}

func (c *slaCountingStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	c.lock()
	c.listHostsCalls++
	c.unlock()
	return c.Store.ListHosts(ctx, f)
}

func (c *slaCountingStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	c.lock()
	c.listServicesCalls++
	c.unlock()
	return c.Store.ListServices(ctx, f)
}

func (c *slaCountingStore) ListDowntimes(ctx context.Context, host, svc string, activeOnly bool) ([]domain.Downtime, error) {
	c.lock()
	c.listDowntimes++
	c.unlock()
	return c.Store.ListDowntimes(ctx, host, svc, activeOnly)
}

func (c *slaCountingStore) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	c.lock()
	c.lastChangesCalls++
	c.unlock()
	return c.Store.LastStateChanges(ctx, f, before)
}

func (c *slaCountingStore) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	c.lock()
	c.eachChangeCalls++
	c.unlock()
	return c.Store.EachStateChange(ctx, f, fn)
}

func TestSLACompliance_BatchesQueriesAcrossManyTargets(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()
	st := newSLACountingStore(base)

	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-10 * 24 * time.Hour)

	const totalTargets = 40
	var cfgHosts []domain.Host
	var cfgServices []domain.Service

	for i := range totalTargets {
		host := "svc-host-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		win := "7d"
		if i%2 == 1 {
			win = "30d"
		}
		_ = base.UpsertHostStatus(ctx, domain.HostStatus{
			Name: host, State: domain.HostUp, LastHardState: domain.HostUp,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: host, Description: "HTTP",
			State: domain.ServiceOK, LastHardState: domain.ServiceOK,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: host, ServiceDesc: "HTTP",
			State: "OK", StateType: domain.StateHard, OccurredAt: started,
		})
		// Seed a 12h outage on the first service so we verify compliance math in batched mode.
		if i == 0 {
			downAt := now.Add(-10 * time.Hour)
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: host, ServiceDesc: "HTTP",
				State: "CRITICAL", StateType: domain.StateHard, OccurredAt: downAt,
			})
			_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
				ObjectType: domain.ObjectService, HostName: host, ServiceDesc: "HTTP",
				State: "OK", StateType: domain.StateHard, OccurredAt: downAt.Add(6 * time.Hour),
			})
		}
		// Seed rollups for Apr 8 and Apr 9 on all targets so lead + live segments coalesce across targets.
		_ = base.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{
			{
				Day: time.Date(2027, 4, 8, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: host, ServiceDesc: "HTTP",
				TotalSeconds: 86400, AvailableSeconds: 86400,
			},
			{
				Day: time.Date(2027, 4, 9, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService, HostName: host, ServiceDesc: "HTTP",
				TotalSeconds: 86400, AvailableSeconds: 86400,
			},
		})
		cfgHosts = append(cfgHosts, domain.Host{Name: host})
		cfgServices = append(cfgServices, domain.Service{
			HostName: host, Description: "HTTP", SLATarget: 99.0, SLAWindow: win,
		})
	}

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash":     "sla-batch-40",
			"hosts":    cfgHosts,
			"services": cfgServices,
		},
	}

	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	srv.nowFunc = func() time.Time { return now }

	adminUser, _ := base.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sla-compliance status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp sla.ComplianceResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Summary.Total != totalTargets || resp.Summary.Breached != 1 || resp.Summary.Met != totalTargets-1 {
		t.Fatalf("unexpected summary for %d targets: %+v", totalTargets, resp.Summary)
	}
	if resp.Items[0].HostName != "svc-host-aa" || resp.Items[0].Status != sla.ComplianceBreached {
		t.Errorf("expected svc-host-aa/HTTP breached first, got %+v", resp.Items[0])
	}

	// Verify N+1 elimination: 40 targets across 2 windows (7d, 30d) must NOT trigger 40x queries.
	if st.listRollupsCalls != 1 {
		t.Errorf("ListSLADailyRollups called %d times for %d targets, want 1", st.listRollupsCalls, totalTargets)
	}
	if st.listHostsCalls != 0 {
		t.Errorf("ListHosts called %d times for service-only SLA targets, want 0", st.listHostsCalls)
	}
	if st.listServicesCalls != 1 {
		t.Errorf("ListServices called %d times for %d targets, want 1", st.listServicesCalls, totalTargets)
	}
	if st.listDowntimes != 1 {
		t.Errorf("ListDowntimes called %d times for %d targets, want 1", st.listDowntimes, totalTargets)
	}
	// 2 window groups * (1 lead + 1 live segment) = 4 history scans instead of 80+.
	if st.lastChangesCalls > 4 || st.eachChangeCalls > 4 {
		t.Errorf("history queries not batched: lastChanges=%d eachChange=%d (want <= 4 for 40 targets across 2 windows)",
			st.lastChangesCalls, st.eachChangeCalls)
	}

	// Verify live batch compliance also populated burn_rate on every item with ZERO extra DB queries.
	for _, it := range resp.Items {
		if it.BurnRate == nil {
			t.Fatalf("expected BurnRate populated on batched item %s/%s", it.HostName, it.ServiceDesc)
		}
		if it.HostName == "svc-host-aa" {
			if it.BurnRate.Status != sla.BurnRateStatusExhausted {
				t.Errorf("svc-host-aa BurnRate.Status = %q, want %q", it.BurnRate.Status, sla.BurnRateStatusExhausted)
			}
			if it.BurnRate.HoursToExhaustion == nil || *it.BurnRate.HoursToExhaustion != 0 {
				t.Errorf("svc-host-aa exhausted HoursToExhaustion = %v, want 0", it.BurnRate.HoursToExhaustion)
			}
		} else if it.BurnRate.Status != sla.BurnRateStatusOK || it.BurnRate.BurnRate1h != 0 {
			t.Errorf("healthy item %s BurnRate = %+v, want ok with 0 burn", it.HostName, it.BurnRate)
		}
	}
}

func TestSLACompliance_BurnRateLiveHistoricalSimulationAndScoped(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()

	now := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-35 * 24 * time.Hour)

	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "pay-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "other-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	for _, svc := range []struct{ host, desc string }{
		{"pay-01", "FastBurn"},
		{"pay-01", "SlowBurn"},
		{"pay-01", "MaintOK"},
		{"other-01", "Secret"},
	} {
		_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: svc.host, Description: svc.desc,
			State: domain.ServiceOK, LastHardState: domain.ServiceOK,
			StateType: domain.StateHard, LastHardStateChange: &started,
		})
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: svc.host, ServiceDesc: svc.desc,
			State: "OK", StateType: domain.StateHard, OccurredAt: started,
		})
	}

	// FastBurn (99.9% over 30d, budget=2592s): 60s down in last 1h (16.67x) + 300s down 3h ago -> 360s in 6h (16.67x).
	// Budget remaining = 2592 - 360 = 2232s (>0), so status MUST be "fast_burn" with forecast ~37.2h!
	for _, ev := range []struct {
		at    time.Time
		state string
	}{
		{now.Add(-3 * time.Hour), "CRITICAL"},
		{now.Add(-175 * time.Minute), "OK"},
		{now.Add(-10 * time.Minute), "CRITICAL"},
		{now.Add(-9 * time.Minute), "OK"},
	} {
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "FastBurn",
			State: ev.state, StateType: domain.StateHard, OccurredAt: ev.at,
		})
	}

	// SlowBurn (99.9% over 30d): 0s in last 1h, 180s down 4h ago (6h = 8.33x), + 420s down 12h ago (24h = 6.94x).
	for _, ev := range []struct {
		at    time.Time
		state string
	}{
		{now.Add(-12 * time.Hour), "CRITICAL"},
		{now.Add(-713 * time.Minute), "OK"},
		{now.Add(-4 * time.Hour), "CRITICAL"},
		{now.Add(-237 * time.Minute), "OK"},
	} {
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "SlowBurn",
			State: ev.state, StateType: domain.StateHard, OccurredAt: ev.at,
		})
	}

	// MaintOK: 30m CRITICAL outage in last 1h completely covered by scheduled downtime -> burn_rate ok (0x)!
	_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "MaintOK",
		State: "CRITICAL", StateType: domain.StateHard, OccurredAt: now.Add(-40 * time.Minute),
	})
	_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "MaintOK",
		State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-10 * time.Minute),
	})
	if err := base.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-maint-ok", ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "MaintOK",
		Fixed: true, StartTime: now.Add(-45 * time.Minute), EndTime: now.Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash": "sla-burn-api",
			"contacts": []domain.Contact{
				{Name: "alice"},
				{Name: "bob"},
			},
			"hosts": []domain.Host{
				{Name: "pay-01", Contacts: []string{"alice"}},
				{Name: "other-01", Contacts: []string{"bob"}},
			},
			"services": []domain.Service{
				{HostName: "pay-01", Description: "FastBurn", SLATarget: 99.9, SLAWindow: "30d", Contacts: []string{"alice"}},
				{HostName: "pay-01", Description: "SlowBurn", SLATarget: 99.9, SLAWindow: "30d", Contacts: []string{"alice"}},
				{HostName: "pay-01", Description: "MaintOK", SLATarget: 99.9, SLAWindow: "30d", Contacts: []string{"alice"}},
				{HostName: "other-01", Description: "Secret", SLATarget: 99.9, SLAWindow: "30d", Contacts: []string{"bob"}},
			},
		},
	}

	st := newSLACountingStore(base)
	srv := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	srv.nowFunc = func() time.Time { return now }

	adminUser, _ := base.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	adminTok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}
	aliceUser, _ := base.CreateUser(ctx, store.User{Username: "alice", Role: "viewer", ContactName: "alice"})
	aliceTok, _, err := srv.Auth().IssueToken(aliceUser)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Live configured targets report: populates burn_rate cleanly with zero extra history queries.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("live status=%d body=%s", rec.Code, rec.Body.String())
	}
	var liveResp sla.ComplianceResult
	if err := json.Unmarshal(rec.Body.Bytes(), &liveResp); err != nil {
		t.Fatal(err)
	}
	bySvc := make(map[string]sla.Compliance, len(liveResp.Items))
	for _, it := range liveResp.Items {
		bySvc[it.HostName+"/"+it.ServiceDesc] = it
	}
	if len(bySvc) != 4 {
		t.Fatalf("expected 4 targets for admin, got %d", len(bySvc))
	}

	fb := bySvc["pay-01/FastBurn"].BurnRate
	if fb == nil || fb.Status != sla.BurnRateStatusFastBurn {
		t.Fatalf("FastBurn BurnRate = %+v, want fast_burn", fb)
	}
	if fb.BurnRate1h != 16.67 || fb.BurnRate6h != 16.67 || fb.HoursToExhaustion == nil || *fb.HoursToExhaustion < 36 || *fb.HoursToExhaustion > 38 || fb.EstimatedExhaustionAt == nil {
		t.Errorf("FastBurn details unexpected: %+v", fb)
	}

	sb := bySvc["pay-01/SlowBurn"].BurnRate
	if sb == nil || sb.Status != sla.BurnRateStatusSlowBurn {
		t.Fatalf("SlowBurn BurnRate = %+v, want slow_burn", sb)
	}
	if sb.BurnRate1h != 0 || sb.BurnRate6h != 8.33 || sb.BurnRate24h != 6.94 {
		t.Errorf("SlowBurn rates unexpected: %+v", sb)
	}

	mo := bySvc["pay-01/MaintOK"].BurnRate
	if mo == nil || mo.Status != sla.BurnRateStatusOK || mo.BurnRate1h != 0 || mo.Avail1hPct != 100 {
		t.Fatalf("MaintOK scheduled downtime should yield 0 burn, got %+v", mo)
	}
	// Single 30d window with no rollups -> exactly 1 LastStateChanges + 1 EachStateChange for all 4 targets!
	if st.lastChangesCalls != 1 || st.eachChangeCalls != 1 {
		t.Errorf("expected 1 batched history scan (0 extra burn-rate queries), got last=%d each=%d", st.lastChangesCalls, st.eachChangeCalls)
	}

	// 2. Contact-scoped viewer sees ONLY alice's 3 services (never bob's Secret), with singleflight isolation.
	sReq := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
	sReq.Header.Set("Authorization", "Bearer "+aliceTok)
	sRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("scoped status=%d body=%s", sRec.Code, sRec.Body.String())
	}
	var scopedResp sla.ComplianceResult
	if err := json.Unmarshal(sRec.Body.Bytes(), &scopedResp); err != nil {
		t.Fatal(err)
	}
	if len(scopedResp.Items) != 3 {
		t.Fatalf("scoped viewer expected 3 items, got %d", len(scopedResp.Items))
	}
	for _, it := range scopedResp.Items {
		if it.HostName == "other-01" {
			t.Fatalf("out-of-scope host leaked into scoped compliance response: %+v", it)
		}
		if it.BurnRate == nil {
			t.Errorf("expected BurnRate populated for scoped item %s/%s", it.HostName, it.ServiceDesc)
		}
	}

	// 3. Historical completed window (60d..30d ago): MUST omit burn_rate from JSON completely!
	histFrom := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339)
	histTo := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	hReq := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance?from="+histFrom+"&to="+histTo, nil)
	hReq.Header.Set("Authorization", "Bearer "+adminTok)
	hRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("historical status=%d body=%s", hRec.Code, hRec.Body.String())
	}
	if strings.Contains(hRec.Body.String(), `"burn_rate"`) {
		t.Fatalf("historical compliance window must omit burn_rate, got body: %s", hRec.Body.String())
	}

	// 4. What-if simulation (?target_pct=99.9): populates burn_rate when live, omits when historical.
	simReq := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance?host=pay-01&service=FastBurn&window=30d&target_pct=99.9", nil)
	simReq.Header.Set("Authorization", "Bearer "+adminTok)
	simRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(simRec, simReq)
	if simRec.Code != http.StatusOK {
		t.Fatalf("simulation live status=%d body=%s", simRec.Code, simRec.Body.String())
	}
	var simResp sla.ComplianceResult
	if err := json.Unmarshal(simRec.Body.Bytes(), &simResp); err != nil {
		t.Fatal(err)
	}
	if len(simResp.Items) != 1 || simResp.Items[0].BurnRate == nil || simResp.Items[0].BurnRate.Status != sla.BurnRateStatusFastBurn {
		t.Fatalf("simulation live expected fast_burn BurnRate, got %+v", simResp.Items)
	}

	simHistReq := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance?host=pay-01&service=FastBurn&from="+histFrom+"&to="+histTo+"&target_pct=99.9", nil)
	simHistReq.Header.Set("Authorization", "Bearer "+adminTok)
	simHistRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(simHistRec, simHistReq)
	if simHistRec.Code != http.StatusOK {
		t.Fatalf("simulation historical status=%d body=%s", simHistRec.Code, simHistRec.Body.String())
	}
	if strings.Contains(simHistRec.Body.String(), `"burn_rate"`) {
		t.Fatalf("historical simulation must omit burn_rate, got body: %s", simHistRec.Body.String())
	}
}

type rotatingConfigBroker struct {
	lot2BrokerStub
	hash string
}

func (b *rotatingConfigBroker) GetTopology(context.Context) (rpc.TopologySnapshot, error) {
	return rpc.TopologySnapshot{ConfigHash: b.hash}, nil
}

// HIGH #2 end-to-end API regression test: persisted daily rollups MUST NEVER be
// prorated across 1h/6h/24h burn windows after UTC midnight; the live segment
// extends its single history read back to refEnd-24h with zero extra DB queries.
func TestSLACompliance_MidnightUTCNoRollupProration(t *testing.T) {
	ctx := context.Background()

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
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
			State: "OK", StateType: domain.StateHard, OccurredAt: started,
		})
		// Yesterday 14:00-16:00 (2h outage) + persisted daily rollup for yesterday.
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
			State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 14, 0, 0, 0, time.UTC),
		})
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
			State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 16, 0, 0, 0, time.UTC),
		})
		// Also emit a recovery/state record later in the evening (23:30) that previously
		// defeated the old PriorAt <= wFrom shortcut and triggered uniform rollup proration.
		_ = base.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "pay-01", ServiceDesc: "Checkout",
			State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 9, 23, 30, 0, 0, time.UTC),
		})
		_ = base.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{{
			Day: time.Date(2027, 4, 9, 0, 0, 0, 0, time.UTC), ObjectType: domain.ObjectService,
			HostName: "pay-01", ServiceDesc: "Checkout", TotalSeconds: 86400,
			AvailableSeconds: 79200, UnplannedDowntimeSeconds: 7200,
		}})

		broker := &rotatingConfigBroker{
			lot2BrokerStub: lot2BrokerStub{objects: map[string]any{
				"hash":  "midnight-a",
				"hosts": []domain.Host{{Name: "pay-01"}},
				"services": []domain.Service{{
					HostName: "pay-01", Description: "Checkout", SLATarget: 99.64, SLAWindow: "30d",
				}},
			}},
			hash: "midnight-a",
		}
		st := newSLACountingStore(base)
		srv := NewServer(Options{Broker: broker, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
		defer srv.Close()
		srv.nowFunc = func() time.Time { return now }

		adminUser, _ := base.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
		tok, _, err := srv.Auth().IssueToken(adminUser)
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp sla.ComplianceResult
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Items) != 1 || resp.Items[0].BurnRate == nil {
			t.Fatalf("expected 1 item with BurnRate, got %+v", resp.Items)
		}
		br := resp.Items[0].BurnRate
		if br.Status != sla.BurnRateStatusOK || br.BurnRate1h != 0 || br.BurnRate6h != 0 {
			t.Fatalf("expected true 0x 1h/6h (status=ok) at 00:05 UTC after yesterday 14:00 outage, NOT prorated fast_burn: %+v", br)
		}
		// Lead + Live = 2 batched history scans (ZERO extra burn-rate queries!).
		if st.lastChangesCalls > 2 || st.eachChangeCalls > 2 {
			t.Errorf("expected <= 2 history scans (zero extra burn queries), got last=%d each=%d", st.lastChangesCalls, st.eachChangeCalls)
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
			AvailableSeconds: 85200, UnplannedDowntimeSeconds: 1200, // 20m at end of yesterday
		}})

		broker := &rotatingConfigBroker{
			lot2BrokerStub: lot2BrokerStub{objects: map[string]any{
				"hash":  "midnight-b",
				"hosts": []domain.Host{{Name: "pay-01"}},
				"services": []domain.Service{{
					HostName: "pay-01", Description: "Checkout", SLATarget: 99.5, SLAWindow: "30d",
				}},
			}},
			hash: "midnight-b",
		}
		st := newSLACountingStore(base)
		srv := NewServer(Options{Broker: broker, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
		defer srv.Close()
		srv.nowFunc = func() time.Time { return now }

		adminUser, _ := base.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
		tok, _, err := srv.Auth().IssueToken(adminUser)
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-compliance", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp sla.ComplianceResult
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Items) != 1 || resp.Items[0].BurnRate == nil {
			t.Fatalf("expected 1 item with BurnRate, got %+v", resp.Items)
		}
		br := resp.Items[0].BurnRate
		if br.Status != sla.BurnRateStatusFastBurn || br.BurnRate1h != 100 || br.BurnRate6h != 16.67 {
			t.Fatalf("expected true fast_burn (1h=100x, 6h=16.67x) at 00:10 UTC for 23:40 outage, NOT diluted slow_burn: %+v", br)
		}
		if st.lastChangesCalls > 2 || st.eachChangeCalls > 2 {
			t.Errorf("expected <= 2 history scans, got last=%d each=%d", st.lastChangesCalls, st.eachChangeCalls)
		}
	})
}

// arch-auditor #1(d) regression test: 15s-bucketed sfKey + bounded 15s config-hash-keyed
// memo cache shares computed SLA compliance across dashboard refreshes 2s apart and
// invalidates immediately on config-hash change or TTL expiry.
func TestSLACompliance_MemoCacheHitTTLExpiryAndConfigHashInvalidation(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	defer base.Close()

	curNow := time.Date(2027, 4, 10, 12, 0, 1, 0, time.UTC)
	started := curNow.Add(-10 * 24 * time.Hour)
	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP",
		State: domain.ServiceOK, LastHardState: domain.ServiceOK,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})

	broker := &rotatingConfigBroker{
		lot2BrokerStub: lot2BrokerStub{objects: map[string]any{
			"hash":  "cfg-v1",
			"hosts": []domain.Host{{Name: "web-01"}},
			"services": []domain.Service{{
				HostName: "web-01", Description: "HTTP", SLATarget: 99.5, SLAWindow: "30d",
			}},
		}},
		hash: "cfg-v1",
	}
	st := newSLACountingStore(base)
	srv := NewServer(Options{Broker: broker, Store: st, JWTSecret: "0123456789abcdef0123456789abcdef"})
	defer srv.Close()
	srv.nowFunc = func() time.Time { return curNow }

	adminUser, _ := base.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}

	callCompliance := func(path string) sla.ComplianceResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var out sla.ComplianceResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Cold request at 12:00:01 computes once.
	r1 := callCompliance("/api/v1/reports/sla-compliance?window=30d")
	if len(r1.Items) != 1 || r1.Items[0].TargetPct != 99.5 {
		t.Fatalf("r1 unexpected: %+v", r1)
	}
	callsAfterFirst := st.eachChangeCalls
	if callsAfterFirst == 0 {
		t.Fatal("expected initial request to query history store")
	}

	// 2. Dashboard refresh 2 seconds later (12:00:03) hits memo cache -> ZERO extra store queries!
	curNow = curNow.Add(2 * time.Second)
	r2 := callCompliance("/api/v1/reports/sla-compliance?window=30d")
	if len(r2.Items) != 1 || r2.Items[0].TargetPct != 99.5 {
		t.Fatalf("r2 unexpected: %+v", r2)
	}
	if st.eachChangeCalls != callsAfterFirst {
		t.Fatalf("expected cache hit 2s later (eachChangeCalls=%d), got %d", callsAfterFirst, st.eachChangeCalls)
	}

	// 3. Config-hash rotation 1 second later (12:00:04, still inside 15s TTL!) invalidates cache immediately!
	curNow = curNow.Add(time.Second)
	broker.hash = "cfg-v2"
	broker.objects = map[string]any{
		"hash":  "cfg-v2",
		"hosts": []domain.Host{{Name: "web-01"}},
		"services": []domain.Service{{
			HostName: "web-01", Description: "HTTP", SLATarget: 99.9, SLAWindow: "30d",
		}},
	}
	r3 := callCompliance("/api/v1/reports/sla-compliance?window=30d")
	if len(r3.Items) != 1 || r3.Items[0].TargetPct != 99.9 {
		t.Fatalf("expected refreshed target_pct=99.9 after config-hash rotation, got %+v", r3.Items)
	}
	callsAfterReload := st.eachChangeCalls
	if callsAfterReload <= callsAfterFirst {
		t.Fatalf("expected recomputation after config-hash rotation, eachChangeCalls stayed %d", callsAfterReload)
	}

	// 4. Advance past 15s TTL (12:00:20) -> cache expires and recomputes cleanly!
	curNow = curNow.Add(16 * time.Second)
	_ = callCompliance("/api/v1/reports/sla-compliance?window=30d")
	if st.eachChangeCalls <= callsAfterReload {
		t.Fatalf("expected recomputation after 15s TTL expiry, eachChangeCalls stayed %d", st.eachChangeCalls)
	}
}
