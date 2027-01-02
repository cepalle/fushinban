// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"cmp"
	"time"
)

// DaemonRole enumerates the six distributed Fushinban daemon roles.
type DaemonRole string

const (
	RoleArbiter     DaemonRole = "arbiter"
	RoleScheduler   DaemonRole = "scheduler"
	RolePoller      DaemonRole = "poller"
	RoleReactionner DaemonRole = "reactionner"
	RoleBroker      DaemonRole = "broker"
	RoleReceiver    DaemonRole = "receiver"
)

// DaemonStats reports live throughput and health counters for a daemon.
type DaemonStats struct {
	ChecksScheduled  int64 `json:"checks_scheduled,omitempty"`
	ChecksExecuted   int64 `json:"checks_executed,omitempty"`
	ChecksInFlight   int64 `json:"checks_in_flight,omitempty"`
	ExternalInFlight int   `json:"external_in_flight,omitempty"`
	ActionsQueued    int64 `json:"actions_queued,omitempty"`
	ActionsSent      int64 `json:"actions_sent,omitempty"`
	PassiveReceived  int64 `json:"passive_received,omitempty"`
	// AlertsHeld counts queued alerts that wait because another Scheduler could send them too.
	AlertsHeld int64 `json:"alerts_held,omitempty"`
	// AlertsUnconfirmed counts alerts that may not have been sent, and were not sent again.
	AlertsUnconfirmed int64 `json:"alerts_unconfirmed,omitempty"`
	BroksEmitted      int64 `json:"broks_emitted,omitempty"`
	BroksProcessed    int64 `json:"broks_processed,omitempty"`
	// IngestLagSeconds is the age of the data a Broker stores from the Schedulers.
	IngestLagSeconds            float64 `json:"ingest_lag_seconds,omitempty"`
	HostCount                   int     `json:"host_count,omitempty"`
	ServiceCount                int     `json:"service_count,omitempty"`
	AvgExecMs                   float64 `json:"avg_exec_ms,omitempty"`
	ExecP95Ms                   float64 `json:"exec_p95_ms,omitempty"`
	ExecP955mMs                 float64 `json:"exec_p95_5m_ms,omitempty"`
	LatencyP95Ms                float64 `json:"latency_p95_ms,omitempty"`
	LatencyP955mMs              float64 `json:"latency_p95_5m_ms,omitempty"`
	Timeouts1m                  int64   `json:"timeouts_1m,omitempty"`
	MaxSlots                    int     `json:"max_slots,omitempty"`
	OverdueChecks               int64   `json:"overdue_checks,omitempty"`
	Errors                      int64   `json:"errors,omitempty"`
	BytesSent                   int64   `json:"bytes_sent,omitempty"`
	BytesReceived               int64   `json:"bytes_received,omitempty"`
	RawBytesSent                int64   `json:"raw_bytes_sent,omitempty"`
	SpoolPending                int64   `json:"spool_pending,omitempty"`
	MissedHeartbeats            int     `json:"missed_heartbeats,omitempty"`
	OutputDictCount             int     `json:"output_dict_count,omitempty"`
	OutputEncodeDictTotal       int64   `json:"output_encode_dict_total,omitempty"`
	OutputEncodeStandaloneTotal int64   `json:"output_encode_standalone_total,omitempty"`
	OutputBytesInTotal          int64   `json:"output_bytes_in_total,omitempty"`
	OutputBytesOutTotal         int64   `json:"output_bytes_out_total,omitempty"`
	OutputDictTrainTotal        int64   `json:"output_dict_train_total,omitempty"`
	OutputDictTrainFailures     int64   `json:"output_dict_train_failures,omitempty"`
}

// DaemonInfo captures metadata and live state for a Fushinban daemon.
type DaemonInfo struct {
	Name              string      `json:"name"`
	Role              DaemonRole  `json:"role"`
	Realm             string      `json:"realm"`
	Address           string      `json:"address"`
	Port              int         `json:"port"`
	Spare             bool        `json:"spare"`
	Active            bool        `json:"active"`
	Healthy           bool        `json:"healthy"`
	ConfigHash        string      `json:"config_hash"`
	Version           string      `json:"version"`
	LastHeartbeat     time.Time   `json:"last_heartbeat"`
	StartedAt         time.Time   `json:"started_at"`
	Stats             DaemonStats `json:"stats"`
	LastPushError     string      `json:"last_push_error,omitempty"`
	NeedsConfigStreak int         `json:"needs_config_streak,omitempty"`
}

// ProgramIdentity sums up the cluster as the single program that monitoring tools expect: running
// since its first daemon started, in the version of its Arbiter. started is zero when no daemon
// told.
func ProgramIdentity(daemons []DaemonInfo) (started time.Time, version string) {
	for i := range daemons {
		d := &daemons[i]
		if !d.StartedAt.IsZero() && (started.IsZero() || d.StartedAt.Before(started)) {
			started = d.StartedAt
		}
		if d.Version != "" && (version == "" || d.Role == RoleArbiter) {
			version = d.Version
		}
	}
	return started, "fushinban-" + cmp.Or(version, "unknown")
}

// RealmConfigSlice holds the immutable configuration slice pushed by the Arbiter to a Scheduler.
type RealmConfigSlice struct {
	Realm               string                     `json:"realm"`
	SchedulerName       string                     `json:"scheduler_name"`
	ConfigHash          string                     `json:"config_hash"`
	IntervalLength      int                        `json:"interval_length,omitempty"`
	GlobalSettings      GlobalSettings             `json:"global_settings"`
	Hosts               []Host                     `json:"hosts"`
	Services            []Service                  `json:"services"`
	Commands            []Command                  `json:"commands"`
	Contacts            []Contact                  `json:"contacts"`
	ContactGroups       []ContactGroup             `json:"contact_groups"`
	HostGroups          []HostGroup                `json:"host_groups"`
	ServiceGroups       []ServiceGroup             `json:"service_groups"`
	TimePeriods         []TimePeriod               `json:"time_periods"`
	HostDependencies    []HostDependency           `json:"host_dependencies"`
	ServiceDependencies []ServiceDependency        `json:"service_dependencies"`
	HostEscalations     []HostEscalation           `json:"host_escalations"`
	ServiceEscalations  []ServiceEscalation        `json:"service_escalations"`
	CheckModulations    []CheckModulation          `json:"check_modulations,omitempty"`
	ResultModulations   []ResultModulation         `json:"result_modulations,omitempty"`
	BIModulations       []BusinessImpactModulation `json:"business_impact_modulations,omitempty"`
	MacroModulations    []MacroModulation          `json:"macro_modulations,omitempty"`
	DiscoveryRules      []DiscoveryRule            `json:"discovery_rules,omitempty"`
	NotificationWays    []NotificationWay          `json:"notification_ways,omitempty"`
	Triggers            []Trigger                  `json:"triggers,omitempty"`
	UserMacros          map[string]string          `json:"user_macros,omitempty"`
}

// RetentionSnapshot is hydrated by a Scheduler from the Broker or the database on cold start or failover.
// Aliased to InitialSyncPayload so both share one canonical snapshot schema.
type RetentionSnapshot = InitialSyncPayload
