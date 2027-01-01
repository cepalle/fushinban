// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestLot2_SLAComplianceDefaultsWindowPeriodAndTrend(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	// Fixed Monday 18:00 UTC so workhours (09:00-17:00) is fully elapsed.
	now := time.Date(2027, 4, 5, 18, 0, 0, 0, time.UTC)
	started := now.Add(-48 * time.Hour)

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "untracked-01", State: domain.HostUp, LastHardState: domain.HostUp,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP",
		State: domain.ServiceOK, LastHardState: domain.ServiceOK,
		StateType: domain.StateHard, LastHardStateChange: &started,
	})
	// Night outage (02:00-05:00) outside workhours (09:00-17:00): should NOT breach business-hours SLA.
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
		State: "OK", StateType: domain.StateHard, OccurredAt: now.Add(-18 * time.Hour),
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
		State: "CRITICAL", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 5, 2, 0, 0, 0, time.UTC),
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
		State: "OK", StateType: domain.StateHard, OccurredAt: time.Date(2027, 4, 5, 5, 0, 0, 0, time.UTC),
	})

	// Persist historical daily rollups for trend chart.
	day1 := time.Date(2027, 4, 3, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2027, 4, 4, 0, 0, 0, 0, time.UTC)
	_ = st.UpsertSLADailyRollups(ctx, []store.SLADailyRollup{
		{Day: day1, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", TimePeriod: "workhours", TotalSeconds: 28800, AvailableSeconds: 28800},
		{Day: day2, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", TimePeriod: "workhours", TotalSeconds: 28800, AvailableSeconds: 28500, UnplannedDowntimeSeconds: 300, Transitions: 1},
	})

	broker := &lot2BrokerStub{
		objects: map[string]any{
			"hash": "lot2",
			"hosts": []domain.Host{
				{Name: "web-01"},
				{Name: "untracked-01"},
			},
			"services": []domain.Service{
				{HostName: "web-01", Description: "HTTP", SLATarget: 99.5, SLAWindow: "24h", SLAPeriod: "workhours"},
			},
			"time_periods": []domain.TimePeriod{
				{
					Name: "workhours",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Monday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
					},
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

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin", DisplayName: "Admin"})
	tok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}

	// D12: Without target_pct, ONLY objects declaring sla_target are evaluated (untracked-01 excluded).
	// D11: sla_window="24h" and sla_period="workhours" yield 100% availability despite the 02:00-05:00 outage.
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
	if resp.Summary.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("D12: expected only 1 configured SLA item, got %+v", resp)
	}
	if resp.Items[0].ServiceDesc != "HTTP" || resp.Items[0].Status != sla.ComplianceMet || resp.Items[0].ActualPct < 99.9 {
		t.Fatalf("D11: expected workhours SLA met at ~100%%, got %+v", resp.Items[0])
	}

	// Trend endpoint returns persisted daily rollups.
	treq := httptest.NewRequest(http.MethodGet, "/api/v1/reports/sla-trend?window=30d&host=web-01&service=HTTP", nil)
	treq.Header.Set("Authorization", "Bearer "+tok)
	trec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(trec, treq)
	if trec.Code != http.StatusOK {
		t.Fatalf("sla-trend status=%d body=%s", trec.Code, trec.Body.String())
	}
	var trend struct {
		Window string                 `json:"window"`
		Points []store.SLADailyRollup `json:"points"`
	}
	if err := json.Unmarshal(trec.Body.Bytes(), &trend); err != nil {
		t.Fatal(err)
	}
	if len(trend.Points) != 2 {
		t.Fatalf("expected 2 daily rollup points, got %+v", trend)
	}
}

type lot2BrokerStub struct {
	stubEnterpriseBroker
	objects map[string]any
}

func (b *lot2BrokerStub) GetConfigObjects(context.Context) (map[string]any, error) {
	return b.objects, nil
}

func (b *lot2BrokerStub) ConfigObjectsJSON(context.Context) ([]byte, error) {
	return json.Marshal(b.objects)
}
