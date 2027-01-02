// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/runtimemetrics"
)

type daemonMetric struct {
	name, kind, help string
	roles            []domain.DaemonRole // nil for all
	value            func(domain.DaemonInfo) float64
}

var daemonMetrics = []daemonMetric{
	{"fushinban_active", "gauge", "Whether this daemon is in charge (1) or a spare (0).", nil,
		func(i domain.DaemonInfo) float64 {
			if i.Active {
				return 1
			}
			return 0
		}},
	{"fushinban_start_time_seconds", "gauge", "When this daemon started, in seconds since 1970.", nil,
		func(i domain.DaemonInfo) float64 { return float64(i.StartedAt.Unix()) }},
	{"fushinban_errors_total", "counter", "Errors met by this daemon.", nil,
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.Errors) }},
	{"fushinban_checks_waiting", "gauge", "Checks planned and not started.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.ChecksScheduled) }},
	{"fushinban_checks_running", "gauge", "Checks being run.", []domain.DaemonRole{domain.RoleScheduler, domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.ChecksInFlight) }},
	{"fushinban_checks_done_total", "counter", "Check results received or produced.", []domain.DaemonRole{domain.RoleScheduler, domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.ChecksExecuted) }},
	{"fushinban_alerts_waiting", "gauge", "Alerts and event handlers waiting to be sent.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.ActionsQueued) }},
	{"fushinban_alerts_held", "gauge", "Alerts held back because another scheduler could send them too.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.AlertsHeld) }},
	{"fushinban_alerts_sent_total", "counter", "Alerts and event handlers sent.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleReactionner},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.ActionsSent) }},
	{"fushinban_alerts_unconfirmed_total", "counter", "Alerts that may not have been sent, and were not sent again.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.AlertsUnconfirmed) }},
	{"fushinban_passive_results_total", "counter", "Passive check results received.", []domain.DaemonRole{domain.RoleReceiver},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.PassiveReceived) }},
	{"fushinban_events_emitted_total", "counter", "Events produced for the brokers.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.BroksEmitted) }},
	{"fushinban_events_stored_total", "counter", "Events read from the schedulers and stored.", []domain.DaemonRole{domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.BroksProcessed) }},
	{"fushinban_ingest_lag_seconds", "gauge", "Age of the oldest data shown, because a scheduler or the database does not answer.", []domain.DaemonRole{domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return i.Stats.IngestLagSeconds }},
	{"fushinban_hosts", "gauge", "Hosts known by this daemon.", []domain.DaemonRole{domain.RoleArbiter, domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.HostCount) }},
	{"fushinban_services", "gauge", "Services known by this daemon.", []domain.DaemonRole{domain.RoleArbiter, domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.ServiceCount) }},
	{"fushinban_output_dict_count", "gauge", "Number of cached output mutualization dictionaries.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputDictCount) }},
	{"fushinban_output_encode_dict_total", "counter", "Long outputs compressed using a shared family dictionary.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputEncodeDictTotal) }},
	{"fushinban_output_encode_standalone_total", "counter", "Long outputs compressed using standalone Zstd.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputEncodeStandaloneTotal) }},
	{"fushinban_output_bytes_in_total", "counter", "Uncompressed long output bytes fed to the codec.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputBytesInTotal) }},
	{"fushinban_output_bytes_out_total", "counter", "Compressed long output bytes emitted by the codec.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputBytesOutTotal) }},
	{"fushinban_output_dict_train_total", "counter", "Successful output dictionary trainings.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputDictTrainTotal) }},
	{"fushinban_output_dict_train_failures_total", "counter", "Failed output dictionary trainings.", []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OutputDictTrainFailures) }},
	{"fushinban_rpc_bytes_sent_total", "counter", "Compressed RPC wire bytes sent by this daemon.", nil,
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.BytesSent) }},
	{"fushinban_rpc_bytes_received_total", "counter", "Compressed RPC wire bytes received by this daemon.", nil,
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.BytesReceived) }},
	{"fushinban_rpc_raw_bytes_sent_total", "counter", "Uncompressed RPC payload bytes produced before compression.", nil,
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.RawBytesSent) }},
	{"fushinban_spool_pending_results", "gauge", "Check results queued in the local outage spool awaiting replay.", []domain.DaemonRole{domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.SpoolPending) }},
	{"fushinban_check_exec_p95_ms", "gauge", "1-minute sliding-window p95 check execution duration in milliseconds.", []domain.DaemonRole{domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return i.Stats.ExecP95Ms }},
	{"fushinban_check_exec_p95_5m_ms", "gauge", "5-minute sliding-window p95 check execution duration in milliseconds.", []domain.DaemonRole{domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return i.Stats.ExecP955mMs }},
	{"fushinban_check_timeouts_1m", "gauge", "Check plugin timeouts observed in the last 1 minute.", []domain.DaemonRole{domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.Timeouts1m) }},
	{"fushinban_poller_max_slots", "gauge", "Configured maximum concurrent external plugin execution slots on this poller.", []domain.DaemonRole{domain.RolePoller},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.MaxSlots) }},
	{"fushinban_check_latency_p95_ms", "gauge", "1-minute sliding-window p95 check scheduling lag in milliseconds.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return i.Stats.LatencyP95Ms }},
	{"fushinban_check_latency_p95_5m_ms", "gauge", "5-minute sliding-window p95 check scheduling lag in milliseconds.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return i.Stats.LatencyP955mMs }},
	{"fushinban_overdue_checks", "gauge", "Queued active checks currently past their scheduled execution time.", []domain.DaemonRole{domain.RoleScheduler},
		func(i domain.DaemonInfo) float64 { return float64(i.Stats.OverdueChecks) }},
}

// FormatMetrics writes what a daemon knows about itself in the Prometheus text format.
func FormatMetrics(info domain.DaemonInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP fushinban_daemon_info Name, role and version of this daemon.\n# TYPE fushinban_daemon_info gauge\nfushinban_daemon_info{name=%q,role=%q,realm=%q,version=%q} 1\n",
		info.Name, info.Role, info.Realm, info.Version)
	for _, m := range daemonMetrics {
		if m.roles != nil && !slices.Contains(m.roles, info.Role) {
			continue
		}
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n%s{role=%q} %s\n", m.name, m.help, m.name, m.kind, m.name, info.Role,
			strconv.FormatFloat(m.value(info), 'f', -1, 64))
	}
	runtimemetrics.WritePrometheus(&b)
	return b.String()
}

// MetricsHandler serves GET /metrics from the memory of a daemon, so that it answers when the
// database does not. It accepts the metrics token, or the credentials of another daemon.
func MetricsHandler(token string, opts AuthOptions, info func() domain.DaemonInfo) http.Handler {
	serve := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(FormatMetrics(info()))) //nolint:errcheck // the scraper went away
	})
	asDaemon := DaemonAuthMiddleware(token, opts)(serve)
	if opts.MetricsToken == "" {
		return asDaemon
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.RequireMTLS && !hasVerifiedMTLS(r) {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "mTLS client certificate required"})
			return
		}
		if ValidMetricsToken(r, opts.MetricsToken) {
			serve.ServeHTTP(w, r)
			return
		}
		asDaemon.ServeHTTP(w, r)
	})
}

// ValidMetricsToken reports whether the request carries the metrics token, as a bearer token or
// in the X-Metrics-Token header.
func ValidMetricsToken(r *http.Request, want string) bool {
	got := ""
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		got = strings.TrimSpace(auth[7:])
	}
	if got == "" {
		got = strings.TrimSpace(r.Header.Get("X-Metrics-Token"))
	}
	gotHash, wantHash := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return want != "" && subtle.ConstantTimeCompare(gotHash[:], wantHash[:]) == 1
}
