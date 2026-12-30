// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// The stores return at most 500 rows at once, but a report counts them all.
func TestReportsReadTheWholeHistory(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	const changes = 1200
	from := time.Now().UTC().Add(-2 * time.Hour)
	for i := range changes {
		state := "CRITICAL"
		if i%2 == 1 {
			state = "OK"
		}
		if err := st.AppendStateHistory(context.Background(), domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "host-a", ServiceDesc: "HTTP", State: state, StateType: domain.StateHard,
			OccurredAt: from.Add(time.Duration(i) * 5 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string, into any) {
		t.Helper()
		rec := doAuthedJSON(t, srv, http.MethodGet, path, tokens["alice_viewer"], nil)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "crit-b") || strings.Contains(rec.Body.String(), `"DB"`) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	var availability AvailabilityReport
	get("/api/v1/reports/availability?from=3h&host=host-a&service=HTTP", &availability)
	if len(availability.Items) != 1 || availability.Items[0].Transitions != changes-1 {
		t.Errorf("availability = %+v, want %d transitions", availability.Items, changes-1)
	}
	var summary AlertSummaryReport
	get("/api/v1/reports/summary?from=3h", &summary)
	if summary.Total != changes/2+1 || summary.Items[0].Counts["CRITICAL"] != changes/2 { // and host-a itself
		t.Errorf("summary = %+v, want %d alerts", summary, changes/2+1)
	}
	var histogram HistogramReport
	get("/api/v1/reports/histogram?from=3h", &histogram)
	if histogram.Total != changes+1 {
		t.Errorf("the histogram counts %d state changes, want %d", histogram.Total, changes+1)
	}
}

func TestReportRefusals(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)
	for path, want := range map[string]int{
		"availability?host=host-b&service=DB": http.StatusForbidden,
		"availability?from=2h&to=3h":          http.StatusOK, // "from" is relative to "to"
		"availability?from=now":               http.StatusBadRequest,
		"availability?from=400d":              http.StatusBadRequest,
		"summary?limit=0":                     http.StatusBadRequest,
		"histogram?bucket=minute":             http.StatusBadRequest,
		"histogram?from=60d&bucket=hour":      http.StatusBadRequest,
		"histogram?from=60d&bucket=day":       http.StatusOK,
	} {
		if rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/reports/"+path, tokens["alice_viewer"], nil); rec.Code != want {
			t.Errorf("%s: %d %s, want %d", path, rec.Code, rec.Body, want)
		}
	}
}

func TestHistoryFilters(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	for i, e := range []domain.StateHistoryEntry{
		{State: "CRITICAL", StateType: domain.StateHard},
		{State: "CRITICAL", StateType: domain.StateSoft},
		{State: "OK", StateType: domain.StateHard},
	} {
		e.ObjectType, e.HostName, e.ServiceDesc = domain.ObjectService, "host-a", "HTTP"
		e.Output, e.OccurredAt = fmt.Sprintf("row-%d", i), time.Now().UTC().Add(-time.Hour)
		if err := st.AppendStateHistory(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/history?type=state&from=3h&state=CRITICAL&state_type=hard", tokens["admin"], nil)
	if body := rec.Body.String(); !strings.Contains(body, "row-0") || strings.Contains(body, "row-1") || strings.Contains(body, "row-2") {
		t.Errorf("filtered history: %d %s", rec.Code, body)
	}
}
