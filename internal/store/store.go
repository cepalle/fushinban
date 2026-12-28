// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("record not found")

// User represents an authenticated console/API user.
type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"` // "admin" | "operator" | "viewer"
	DisplayName  string    `json:"display_name"`
	CreatedAt    time.Time `json:"created_at"`
}

// HostFilter filters host listings.
type HostFilter struct {
	State     string
	Realm     string
	HostGroup string
	Problem   bool
	Unhandled bool
	Query     string
	Sort      string
}

// ServiceFilter filters service listings.
type ServiceFilter struct {
	State        string
	HostName     string
	Realm        string
	ServiceGroup string
	BPOnly       bool
	Problem      bool
	Unhandled    bool
	Query        string
	Sort         string
}

// HistoryFilter queries state/notification/audit logs.
type HistoryFilter struct {
	HostName    string
	ServiceDesc string
	Query       string
	Limit       int
	Offset      int
}

// PerfdataQuery queries time-series samples for a host or service metric.
type PerfdataQuery struct {
	HostName    string
	ServiceDesc string
	Metric      string
	From        time.Time
	To          time.Time
	MaxPoints   int
}

// OverviewStats aggregates tactical monitoring metrics for the dashboard.
type OverviewStats struct {
	HostsByState      map[string]int   `json:"hosts_by_state"`
	ServicesByState   map[string]int   `json:"services_by_state"`
	TotalHosts        int              `json:"total_hosts"`
	TotalServices     int              `json:"total_services"`
	UnhandledProblems int              `json:"unhandled_problems"`
	RootProblems      int              `json:"root_problems"`
	ImpactedNodes     int              `json:"impacted_nodes"`
	BPRuleServices    int              `json:"bp_rule_services"`
	DaemonsTotal      int              `json:"daemons_total"`
	DaemonsHealthy    int              `json:"daemons_healthy"`
	TopImpacts        []ProblemSummary `json:"top_impacts"`
}

// ProblemSummary represents a root problem sorted by EffectiveBusinessImpact.
type ProblemSummary struct {
	ObjectType              domain.ObjectType     `json:"object_type"`
	HostName                string                `json:"host_name"`
	ServiceDesc             string                `json:"service_desc,omitempty"`
	State                   string                `json:"state"`
	StateType               domain.StateType      `json:"state_type"`
	Output                  string                `json:"output"`
	BusinessImpact          domain.BusinessImpact `json:"business_impact"`
	EffectiveBusinessImpact domain.BusinessImpact `json:"effective_business_impact"`
	Acknowledged            bool                  `json:"acknowledged"`
	InDowntime              bool                  `json:"in_downtime"`
	Flapping                bool                  `json:"flapping"`
	Impacts                 []string              `json:"impacts,omitempty"`
	ProblemStartedAt        *time.Time            `json:"problem_started_at,omitempty"`
	LastCheck               *time.Time            `json:"last_check,omitempty"`
	Realm                   string                `json:"realm"`
}

// NotificationLogEntry records a dispatched alert.
type NotificationLogEntry struct {
	ID               int64             `json:"id"`
	ObjectType       domain.ObjectType `json:"object_type"`
	HostName         string            `json:"host_name"`
	ServiceDesc      string            `json:"service_desc,omitempty"`
	NotificationType string            `json:"notification_type"`
	State            string            `json:"state"`
	ContactName      string            `json:"contact_name"`
	CommandName      string            `json:"command_name"`
	Output           string            `json:"output"`
	Success          bool              `json:"success"`
	OccurredAt       time.Time         `json:"occurred_at"`
}

// StateStore reads and writes live host and service status rows.
type StateStore interface {
	UpsertHostStatus(ctx context.Context, h domain.HostStatus) error
	UpsertServiceStatus(ctx context.Context, s domain.ServiceStatus) error
	SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error
	ListHosts(ctx context.Context, f HostFilter) ([]domain.HostStatus, error)
	GetHost(ctx context.Context, name string) (*domain.HostStatus, error)
	ListServices(ctx context.Context, f ServiceFilter) ([]domain.ServiceStatus, error)
	GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error)
	ListRootProblems(ctx context.Context) ([]ProblemSummary, error)
	GetOverview(ctx context.Context) (OverviewStats, error)
}

// HistoryStore reads and appends state transition, notification, and audit entries.
type HistoryStore interface {
	AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error
	ListStateHistory(ctx context.Context, f HistoryFilter) ([]domain.StateHistoryEntry, error)
	AppendNotification(ctx context.Context, entry NotificationLogEntry) error
	ListNotifications(ctx context.Context, f HistoryFilter) ([]NotificationLogEntry, error)
	AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error
	ListAudit(ctx context.Context, f HistoryFilter) ([]domain.AuditEntry, error)
}

// PerfdataStore reads and writes time-series performance metrics.
type PerfdataStore interface {
	InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error
	QueryPerfdata(ctx context.Context, q PerfdataQuery) ([]domain.PerfdataPoint, error)
	ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error)
}

// OperationStore manages downtimes, acknowledgements, and comments.
type OperationStore interface {
	UpsertDowntime(ctx context.Context, d domain.Downtime) error
	ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error)
	UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error
	ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error)
	UpsertComment(ctx context.Context, c domain.Comment) error
	DeleteComment(ctx context.Context, id string) error
	ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error)
}

// DaemonStore tracks live Shinken daemon topology.
type DaemonStore interface {
	UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error
	ListDaemons(ctx context.Context) ([]domain.DaemonInfo, error)
}

// ConfigStore persists configuration snapshot history.
type ConfigStore interface {
	SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error
	LatestConfigSnapshot(ctx context.Context) (*domain.ConfigSnapshot, error)
}

// AuthStore manages console/API user accounts.
type AuthStore interface {
	CountUsers(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, u User) (*User, error)
	GetUserByUsername(ctx context.Context, username string) (*User, error)
	GetUserByID(ctx context.Context, id int64) (*User, error)
	UpdateUser(ctx context.Context, id int64, role, displayName, passwordHash string) (*User, error)
	DeleteUser(ctx context.Context, id int64) error
	ListUsers(ctx context.Context) ([]User, error)
}

// DiscoveryStore persists network discovery scan runs.
type DiscoveryStore interface {
	SaveDiscoveryRun(ctx context.Context, run domain.DiscoveryRun) error
	ListDiscoveryRuns(ctx context.Context, limit int) ([]domain.DiscoveryRun, error)
}

// RetentionPolicy configures PostgreSQL rollup and TTL pruning windows.
type RetentionPolicy struct {
	PerfdataDays     int
	HourlyRollupDays int
	HistoryDays      int
	NotificationDays int
	AuditDays        int
}

// DefaultRetentionPolicy returns sensible production defaults.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{
		PerfdataDays:     7,
		HourlyRollupDays: 90,
		HistoryDays:      90,
		NotificationDays: 90,
		AuditDays:        365,
	}
}

// ContactDowntimeStore persists contact-level maintenance/vacation windows.
type ContactDowntimeStore interface {
	UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error
	ListContactDowntimes(ctx context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error)
}

// ConfigRevisionStore tracks historical .cfg edits for diff and rollback.
type ConfigRevisionStore interface {
	SaveConfigRevision(ctx context.Context, rev domain.ConfigRevision) (*domain.ConfigRevision, error)
	ListConfigRevisions(ctx context.Context, path string, limit int) ([]domain.ConfigRevision, error)
	GetConfigRevision(ctx context.Context, id int64) (*domain.ConfigRevision, error)
}

// MaintenanceStore manages hourly perfdata rollups and TTL pruning.
type MaintenanceStore interface {
	RunRetentionMaintenance(ctx context.Context, policy RetentionPolicy) (domain.RetentionStats, error)
	GetRetentionStats(ctx context.Context) (domain.RetentionStats, error)
}

// EventBus enables multi-Broker active-active SSE synchronization via PostgreSQL LISTEN/NOTIFY.
type EventBus interface {
	PublishEvent(ctx context.Context, payload []byte) error
	SubscribeEvents(ctx context.Context, handler func(payload []byte)) error
}

// RetentionStore hydrates Scheduler state after cold restarts or HA spare failover.
type RetentionStore interface {
	LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error)
}

// Store aggregates all persistence capabilities required by Broker and API.
type Store interface {
	StateStore
	HistoryStore
	PerfdataStore
	OperationStore
	DaemonStore
	ConfigStore
	AuthStore
	DiscoveryStore
	RetentionStore
	ContactDowntimeStore
	ConfigRevisionStore
	MaintenanceStore
	EventBus
	ApplyBrok(ctx context.Context, b domain.Brok) error
	Ping(ctx context.Context) error
	Close()
}
