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
}
