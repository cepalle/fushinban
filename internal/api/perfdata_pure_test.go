// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
)

func TestParsePerfdataTimeRange(t *testing.T) {
	now := time.Date(2027, 5, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		rawFrom  string
		rawTo    string
		wantFrom time.Time
		wantTo   time.Time
		wantCode string
	}{
		{
			name:     "defaults to last 1h",
			wantFrom: now.Add(-1 * time.Hour),
			wantTo:   now,
		},
		{
			name:     "relative day duration",
			rawFrom:  "7d",
			wantFrom: now.Add(-7 * 24 * time.Hour),
			wantTo:   now,
		},
		{
			name:     "explicit RFC3339 bounds converted to UTC",
			rawFrom:  "2027-05-01T10:00:00+02:00",
			rawTo:    "2027-05-01T12:00:00+02:00",
			wantFrom: time.Date(2027, 5, 1, 8, 0, 0, 0, time.UTC),
			wantTo:   time.Date(2027, 5, 1, 10, 0, 0, 0, time.UTC),
		},
		{
			name:     "explicit to without from defaults to 1h before to",
			rawTo:    "2027-04-30T06:00:00Z",
			wantFrom: time.Date(2027, 4, 30, 5, 0, 0, 0, time.UTC),
			wantTo:   time.Date(2027, 4, 30, 6, 0, 0, 0, time.UTC),
		},
		{
			name:     "invalid to rejected",
			rawTo:    "yesterday",
			wantCode: "invalid_input",
		},
		{
			name:     "invalid from rejected",
			rawFrom:  "not-a-time",
			wantCode: "invalid_input",
		},
		{
			name:     "to before from rejected",
			rawFrom:  "2027-05-01T12:00:00Z",
			rawTo:    "2027-05-01T11:00:00Z",
			wantCode: "invalid_time_range",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			from, to, code, _ := parsePerfdataTimeRange(tc.rawFrom, tc.rawTo, now)
			if code != tc.wantCode {
				t.Fatalf("got code=%q, want %q", code, tc.wantCode)
			}
			if tc.wantCode == "" {
				if !from.Equal(tc.wantFrom) || !to.Equal(tc.wantTo) {
					t.Fatalf("got [%v, %v], want [%v, %v]", from, to, tc.wantFrom, tc.wantTo)
				}
			}
		})
	}
}

func TestPreparePerfdataBatch(t *testing.T) {
	now := time.Date(2027, 5, 1, 12, 0, 0, 0, time.UTC)
	rawCfg, _ := json.Marshal(map[string]any{
		"contacts": []map[string]any{{"name": "alice"}},
		"hosts":    []map[string]any{{"name": "web-01", "contacts": []string{"alice"}}},
		"services": []map[string]any{
			{"host_name": "web-01", "description": "HTTP", "contacts": []string{"alice"}},
			{"host_name": "db-01", "description": "PG"},
		},
	})
	cat, err := catalog.Parse(rawCfg)
	if err != nil {
		t.Fatal(err)
	}
	aliceScope := cat.ScopeFor("alice")

	tooMany := make([]perfdataBatchTarget, maxPerfdataBatchTargets+1)
	for i := range tooMany {
		tooMany[i] = perfdataBatchTarget{Host: "web-01"}
	}

	tests := []struct {
		name       string
		req        perfdataBatchRequest
		scope      *catalog.Scope
		wantStatus int
		wantCode   string
		wantPts    int
	}{
		{
			name:       "empty targets rejected",
			req:        perfdataBatchRequest{},
			scope:      catalog.Everything(),
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "too many targets rejected",
			req:        perfdataBatchRequest{Targets: tooMany},
			scope:      catalog.Everything(),
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "negative points rejected",
			req:        perfdataBatchRequest{Points: -1, Targets: []perfdataBatchTarget{{Host: "web-01"}}},
			scope:      catalog.Everything(),
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "points over 1000 rejected",
			req:        perfdataBatchRequest{Points: 1001, Targets: []perfdataBatchTarget{{Host: "web-01"}}},
			scope:      catalog.Everything(),
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "missing host on target rejected",
			req:        perfdataBatchRequest{Targets: []perfdataBatchTarget{{Host: "   ", Service: "HTTP"}}},
			scope:      catalog.Everything(),
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "out-of-scope target forbidden",
			req:        perfdataBatchRequest{Targets: []perfdataBatchTarget{{Host: "db-01", Service: "PG"}}},
			scope:      aliceScope,
			wantStatus: statusForbidden, wantCode: "forbidden",
		},
		{
			name: "valid scoped batch trims inputs and defaults points to 200",
			req: perfdataBatchRequest{
				From:    "30m",
				Targets: []perfdataBatchTarget{{Host: " web-01 ", Service: " HTTP ", Metric: " time ", Label: " Latency "}},
			},
			scope:      aliceScope,
			wantStatus: 0,
			wantPts:    defaultPerfdataMaxPts,
		},
		{
			name: "explicit points preserved",
			req: perfdataBatchRequest{
				Points:  500,
				Targets: []perfdataBatchTarget{{Host: "web-01"}},
			},
			scope:      aliceScope,
			wantStatus: 0,
			wantPts:    500,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prep, status, code, _ := preparePerfdataBatch(tc.req, tc.scope, now)
			if status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got status=%d code=%q, want status=%d code=%q", status, code, tc.wantStatus, tc.wantCode)
			}
			if status == 0 {
				if prep.MaxPoints != tc.wantPts {
					t.Errorf("MaxPoints = %d, want %d", prep.MaxPoints, tc.wantPts)
				}
				if prep.Targets[0].Host != "web-01" {
					t.Errorf("trimmed host = %q, want web-01", prep.Targets[0].Host)
				}
			}
		})
	}
}

func TestFormatPerfdataSeriesLabel(t *testing.T) {
	tests := []struct {
		name   string
		target perfdataBatchTarget
		metric string
		want   string
	}{
		{"custom label wins", perfdataBatchTarget{Host: "web-01", Service: "HTTP", Label: "  Edge RTT  "}, "rta", "Edge RTT"},
		{"host service and metric", perfdataBatchTarget{Host: "web-01", Service: "HTTP"}, "time", "web-01 / HTTP (time)"},
		{"host and service no metric", perfdataBatchTarget{Host: "web-01", Service: "HTTP"}, "", "web-01 / HTTP"},
		{"host and metric", perfdataBatchTarget{Host: "web-01"}, "rta", "web-01 (rta)"},
		{"host only", perfdataBatchTarget{Host: "web-01"}, "", "web-01"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatPerfdataSeriesLabel(tc.target, tc.metric); got != tc.want {
				t.Errorf("formatPerfdataSeriesLabel = %q, want %q", got, tc.want)
			}
		})
	}
}
