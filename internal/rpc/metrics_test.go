// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestMetricsHandler(t *testing.T) {
	info := func() domain.DaemonInfo {
		return domain.DaemonInfo{Name: "s1", Role: domain.RoleScheduler, Realm: "All", Active: true,
			Stats: domain.DaemonStats{ActionsQueued: 5, AlertsHeld: 4, AlertsUnconfirmed: 2, ActionsSent: 12345678}}
	}
	get := func(h http.Handler, header, value string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = "203.0.113.9:1234"
		if header != "" {
			req.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	h := MetricsHandler("rpc-secret", AuthOptions{MetricsToken: "scrape"}, info)

	for _, tc := range []struct{ header, value string }{{"Authorization", "Bearer scrape"}, {"X-Metrics-Token", "scrape"}, {TokenHeader, "rpc-secret"}} {
		rec := get(h, tc.header, tc.value)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d", tc.header, rec.Code)
		}
		for _, want := range []string{
			`fushinban_daemon_info{name="s1",role="scheduler",realm="All",version=""} 1`,
			`fushinban_active{role="scheduler"} 1`,
			`fushinban_alerts_waiting{role="scheduler"} 5`,
			`fushinban_alerts_held{role="scheduler"} 4`,
			`fushinban_alerts_unconfirmed_total{role="scheduler"} 2`,
			`fushinban_alerts_sent_total{role="scheduler"} 12345678`,
		} {
			if !strings.Contains(rec.Body.String(), want+"\n") {
				t.Errorf("missing %q in:\n%s", want, rec.Body.String())
			}
		}
		if strings.Contains(rec.Body.String(), "fushinban_ingest_lag_seconds") {
			t.Error("a scheduler has no ingestion lag")
		}
		for _, rtMetric := range []string{
			"# TYPE go_goroutines gauge\n",
			"go_goroutines ",
			"go_memstats_alloc_bytes ",
			"go_gc_cycles_total ",
		} {
			if !strings.Contains(rec.Body.String(), rtMetric) {
				t.Errorf("missing runtime metric %q in:\n%s", rtMetric, rec.Body.String())
			}
		}
	}
	for _, tc := range []struct{ header, value string }{{"", ""}, {"Authorization", "Bearer wrong"}, {"X-Metrics-Token", "rpc"}} {
		if rec := get(h, tc.header, tc.value); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %q: got %d, want 401", tc.header, tc.value, rec.Code)
		}
	}
	// Without a metrics token, an empty one must not open the door.
	if rec := get(MetricsHandler("rpc-secret", AuthOptions{}, info), "X-Metrics-Token", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no metrics token configured: got %d, want 401", rec.Code)
	}
}

func TestFormatMetrics_SlidingWindowTelemetry(t *testing.T) {
	pollerOut := FormatMetrics(domain.DaemonInfo{
		Name: "p1", Role: domain.RolePoller, Realm: "All", Active: true,
		Stats: domain.DaemonStats{
			ExecP95Ms:   42.5,
			ExecP955mMs: 55.25,
			Timeouts1m:  2,
			MaxSlots:    64,
		},
	})
	for _, want := range []string{
		`fushinban_check_exec_p95_ms{role="poller"} 42.5`,
		`fushinban_check_exec_p95_5m_ms{role="poller"} 55.25`,
		`fushinban_check_timeouts_1m{role="poller"} 2`,
		`fushinban_poller_max_slots{role="poller"} 64`,
	} {
		if !strings.Contains(pollerOut, want+"\n") {
			t.Errorf("missing poller metric %q in:\n%s", want, pollerOut)
		}
	}

	schedOut := FormatMetrics(domain.DaemonInfo{
		Name: "s1", Role: domain.RoleScheduler, Realm: "All", Active: true,
		Stats: domain.DaemonStats{
			LatencyP95Ms:   18.75,
			LatencyP955mMs: 22.5,
			OverdueChecks:  7,
		},
	})
	for _, want := range []string{
		`fushinban_check_latency_p95_ms{role="scheduler"} 18.75`,
		`fushinban_check_latency_p95_5m_ms{role="scheduler"} 22.5`,
		`fushinban_overdue_checks{role="scheduler"} 7`,
	} {
		if !strings.Contains(schedOut, want+"\n") {
			t.Errorf("missing scheduler metric %q in:\n%s", want, schedOut)
		}
	}
}
