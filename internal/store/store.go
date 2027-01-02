// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
)

// Sentinel persistence errors aligned with domain sentinels.
var (
	ErrNotFound     = domain.ErrNotFound
	ErrConflict     = domain.ErrConflict
	ErrValidation   = domain.ErrValidation
	ErrLastAdmin    = errors.New("cannot remove or demote last admin")
	ErrTransient    = errors.New("transient database error")
	ErrStaleEpoch   = errors.New("stale scheduler epoch")
	ErrLeaseNotHeld = errors.New("lease not held")
	// ErrNotOwner is returned when a process records an alert for a host it does not own.
	ErrNotOwner = errors.New("host alerts owned by another process")
	// ErrLongOutputDesync is returned when an unchanged brok references a missing or mismatched
	// long_output baseline or a pruned dictionary, signaling the Broker to request an InitialSync.
	ErrLongOutputDesync = errors.New("long output unchanged hash mismatch or missing dictionary")
)

// IsRetryable reports whether err represents a transient persistence failure
// (connectivity loss, deadlock, serialization conflict, lock timeout, or overload)
// that callers may safely retry with backoff.
func IsRetryable(err error) bool {
	return errors.Is(err, ErrTransient)
}

// ServiceKey aliases domain.ServiceKey for convenience in store callers.
type ServiceKey = domain.ServiceKey

// User represents an authenticated console/API user.
type User struct {
	ID              int64     `json:"id"`
	Username        string    `json:"username"`
	PasswordHash    string    `json:"-"`
	Role            string    `json:"role"` // "admin" | "operator" | "viewer"
	DisplayName     string    `json:"display_name"`
	ContactName     string    `json:"contact_name,omitempty"`
	CanManageConfig bool      `json:"can_manage_config,omitempty"`
	AuthSource      string    `json:"auth_source,omitempty"` // "local" | "oidc"
	OIDCIssuer      string    `json:"oidc_issuer,omitempty"`
	OIDCSubject     string    `json:"oidc_subject,omitempty"`
	TokenVersion    int64     `json:"-"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// HostFilter filters host listings.
type HostFilter struct {
	State                 string
	Realm                 string
	HostGroup             string
	AllowedHosts          []string // nil = no visibility restriction; non-nil = restrict to these hosts
	Problem               bool
	Unhandled             bool
	Flapping              *bool
	InDowntime            *bool
	Acknowledged          *bool
	StateType             string // optional case-insensitive "soft" | "hard"
	ChecksDisabled        *bool  // true = !active_checks_enabled; false = active_checks_enabled
	NotificationsDisabled *bool  // true = !notifications_enabled; false = notifications_enabled
	OmitLongOutput        bool
	// StatesOnly reads what StateSummary keeps, and nothing else. ListHosts and ListServices honour
	// it; the pages, which are short, do not need it. The lists read must not be modified.
	StatesOnly bool
	// CompactExport projects only the 21 fields emitted by host CSV export (skipping unused JSONB
	// columns, long_output blobs, and ack_comment decryption). Returned slices must not be modified.
	CompactExport bool
	// SkipCount skips the exact total COUNT(*) query in keyset pagination, returning total = -1.
	SkipCount bool
	Query     string
	Sort      string
	Cursor    string
	Limit     int
	Offset    int
}

// ServiceFilter filters service listings.
type ServiceFilter struct {
	State                 string
	HostName              string
	Realm                 string
	HostGroup             string
	ServiceGroup          string
	AllowedHosts          []string            // nil = no restriction (unless AllowedServices non-nil)
	AllowedServices       []domain.ServiceKey // nil = no restriction (unless AllowedHosts non-nil)
	BPOnly                bool
	Problem               bool
	Unhandled             bool
	Flapping              *bool
	InDowntime            *bool
	Acknowledged          *bool
	StateType             string // optional case-insensitive "soft" | "hard"
	ChecksDisabled        *bool  // true = !active_checks_enabled; false = active_checks_enabled
	NotificationsDisabled *bool  // true = !notifications_enabled; false = notifications_enabled
	OmitLongOutput        bool
	// StatesOnly does for services what it does in HostFilter.
	StatesOnly bool
	// CompactExport projects only the 22 fields emitted by service CSV export (skipping unused JSONB
	// columns, long_output blobs, and ack_comment decryption). Returned slices must not be modified.
	CompactExport bool
	// SkipCount skips the exact total COUNT(*) query in keyset pagination, returning total = -1.
	SkipCount bool
	Query     string
	Sort      string
	Cursor    string
	Limit     int
	Offset    int
}

// HistoryFilter queries state/notification/audit logs.
type HistoryFilter struct {
	HostName    string
	ServiceDesc string
	// HostsOnly leaves the entries of services out (state_history, notifications).
	HostsOnly bool
	// AllowedHosts and AllowedServices restrict state_history and notifications as they do in
	// ServiceFilter: to what concerns those hosts, their services, and those services.
	AllowedHosts    []string
	AllowedServices []domain.ServiceKey
	State           string     // optional case-insensitive state filter (state_history, notifications)
	StateType       string     // optional case-insensitive "soft" | "hard" filter (state_history)
	From            *time.Time // optional inclusive lower bound on occurred_at
	To              *time.Time // optional inclusive upper bound on occurred_at
	Query           string
	Cursor          string
	Limit           int
	Offset          int
}

// ParseStateTypeFilter parses a HistoryFilter.StateType value ("soft" or "hard",
// case-insensitive) into a domain.StateType.
func ParseStateTypeFilter(raw string) (domain.StateType, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "soft":
		return domain.StateSoft, true
	case "hard":
		return domain.StateHard, true
	default:
		return 0, false
	}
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
	StorageBackend    string           `json:"storage_backend,omitempty"`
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

// NotificationLogEntry aliases domain.NotificationLogEntry so daemons do not need to import store.
type NotificationLogEntry = domain.NotificationLogEntry

// StateStore reads and writes live host and service status rows.
type StateStore interface {
	UpsertHostStatus(ctx context.Context, h domain.HostStatus) error
	UpsertServiceStatus(ctx context.Context, s domain.ServiceStatus) error
	SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error
	ListHosts(ctx context.Context, f HostFilter) ([]domain.HostStatus, error)
	GetHost(ctx context.Context, name string) (*domain.HostStatus, error)
	GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error)
	ListServices(ctx context.Context, f ServiceFilter) ([]domain.ServiceStatus, error)
	GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error)
	GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error)
	// ListRootProblemsPage returns a page of the root problems that match f, in the order of
	// CompareProblems, and how many match in all.
	ListRootProblemsPage(ctx context.Context, f ProblemFilter) ([]ProblemSummary, int, error)
	GetOverview(ctx context.Context) (OverviewStats, error)
}

// HistoryStore reads and appends state transition, notification, and audit entries.
type HistoryStore interface {
	AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error
	ListStateHistory(ctx context.Context, f HistoryFilter) ([]domain.StateHistoryEntry, error)
	// EachStateChange calls fn with every state change that matches f, oldest first. Unlike the
	// lists it has no size limit, and ignores the pagination of f. It stops at the first error
	// of fn, and returns it.
	EachStateChange(ctx context.Context, f HistoryFilter, fn func(*domain.StateHistoryEntry) error) error
	// LastStateChanges returns the last state change before a time of each host and service
	// known at present, among those that match f.
	LastStateChanges(ctx context.Context, f HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error)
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

// DowntimeFilter filters downtime listings, pushing contact-scope visibility
// predicates into the store before any row limit is applied.
type DowntimeFilter struct {
	HostName        string
	ServiceDesc     string
	ActiveOnly      bool
	AllowedHosts    []string            // nil = no restriction (unless AllowedServices non-nil)
	AllowedServices []domain.ServiceKey // nil = no restriction (unless AllowedHosts non-nil)
	Limit           int                 // 0 defaults to DefaultMaxOperationalListRows
}

// CommentFilter filters comment listings, pushing contact-scope visibility
// predicates into the store before any row limit is applied.
type CommentFilter struct {
	HostName        string
	ServiceDesc     string
	AllowedHosts    []string
	AllowedServices []domain.ServiceKey
	Limit           int
}

// AckFilter filters acknowledgement listings, pushing contact-scope visibility
// predicates into the store before any row limit is applied.
type AckFilter struct {
	HostName        string
	ServiceDesc     string
	ActiveOnly      bool
	AllowedHosts    []string
	AllowedServices []domain.ServiceKey
	Limit           int
}

// OperationStore manages downtimes, acknowledgements, and comments.
type OperationStore interface {
	UpsertDowntime(ctx context.Context, d domain.Downtime) error
	ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error)
	ListDowntimesFiltered(ctx context.Context, f DowntimeFilter) ([]domain.Downtime, error)
	// GetDowntimesByIDs fetches downtimes by exact ID without a row cap, including
	// cancelled or ended rows, so recurring materializers never resurrect cancelled occurrences.
	GetDowntimesByIDs(ctx context.Context, ids []string) (map[string]domain.Downtime, error)
	// ListDowntimesByIDPrefix returns all downtimes whose ID starts with prefix without a row cap,
	// ordered by start_time ASC, id ASC (empty prefix returns nil).
	ListDowntimesByIDPrefix(ctx context.Context, prefix string) ([]domain.Downtime, error)
	UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error
	ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error)
	ListAcknowledgementsFiltered(ctx context.Context, f AckFilter) ([]domain.Acknowledgement, error)
	UpsertComment(ctx context.Context, c domain.Comment) error
	DeleteComment(ctx context.Context, id string) error
	ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error)
	ListCommentsFiltered(ctx context.Context, f CommentFilter) ([]domain.Comment, error)
}

// StorageBackendProvider reports the backend display name without running a
// fleet-wide overview query.
type StorageBackendProvider interface {
	StorageBackend() string
}

// DaemonStore tracks live Fushinban daemon topology.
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
	// SetUserContactName binds a user to the contact whose hosts and services they may see.
	SetUserContactName(ctx context.Context, id int64, contactName string) (*User, error)
}

// DiscoveryStore persists network discovery scan runs.
type DiscoveryStore interface {
	SaveDiscoveryRun(ctx context.Context, run domain.DiscoveryRun) error
	ListDiscoveryRuns(ctx context.Context, limit int) ([]domain.DiscoveryRun, error)
}

// RetentionPolicy configures rollup and TTL pruning windows.
type RetentionPolicy struct {
	PerfdataDays     int
	HourlyRollupDays int
	HistoryDays      int
	NotificationDays int
	AuditDays        int
	CommentsDays     int
	OutputDictDays   int
	BackfillRollups  bool
}

// DefaultRetentionPolicy returns sensible production defaults.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{
		PerfdataDays:     7,
		HourlyRollupDays: 90,
		HistoryDays:      90,
		NotificationDays: 90,
		AuditDays:        365,
		CommentsDays:     90,
		OutputDictDays:   DefaultOutputDictDays,
	}
}

// DefaultMemoryRetentionPolicy returns tighter retention defaults suited for in-memory mode.
func DefaultMemoryRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{
		PerfdataDays:     1,
		HourlyRollupDays: 7,
		HistoryDays:      7,
		NotificationDays: 7,
		AuditDays:        30,
		CommentsDays:     7,
		OutputDictDays:   MinOutputDictDays,
	}
}

// ContactDowntimeStore persists contact-level maintenance/vacation windows.
type ContactDowntimeStore interface {
	UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error
	ListContactDowntimes(ctx context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error)
}

// RuntimeOverrideStore persists the settings operators changed at runtime. An older copy of an
// override never replaces a newer one.
type RuntimeOverrideStore interface {
	UpsertRuntimeOverride(ctx context.Context, o domain.RuntimeOverride) error
	// ListProgramOverrides returns the overrides in force for the whole installation.
	ListProgramOverrides(ctx context.Context) ([]domain.RuntimeOverride, error)
	// ListObjectOverrides returns the overrides in force on hosts and on their services.
	ListObjectOverrides(ctx context.Context, hostNames []string) ([]domain.RuntimeOverride, error)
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

// EventBus enables multi-Broker active-active SSE synchronization.
type EventBus interface {
	PublishEvent(ctx context.Context, payload []byte) error
	SubscribeEvents(ctx context.Context, handler func(payload []byte)) error
}

// RetentionStore hydrates Scheduler state after cold restarts or HA spare failover.
type RetentionStore interface {
	LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error)
}

// CompactRetentionStore is optionally implemented by stores that can serve retention snapshots
// with sidecar dictionary-compressed long_output blobs instead of decoding to plaintext.
type CompactRetentionStore interface {
	LoadRetentionSidecar(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error)
}

// Lease represents a distributed HA ownership lease with a monotonic fencing epoch.
type Lease struct {
	Key       string    `json:"key"`
	Holder    string    `json:"holder"`
	Epoch     int64     `json:"epoch"`
	ExpiresAt time.Time `json:"expires_at"`
}

// LeaseStore coordinates single-leader Arbiter election and single-ingestor Broker ownership.
type LeaseStore interface {
	AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (Lease, bool, error)
	ReleaseLease(ctx context.Context, key, holder string) error
	GetLease(ctx context.Context, key string) (*Lease, error)
}

// BrokCursor tracks durable per-scheduler ingestion progress across Broker restarts and failovers.
type BrokCursor struct {
	SchedulerName  string    `json:"scheduler_name"`
	SchedulerEpoch int64     `json:"scheduler_epoch"`
	LastSeq        int64     `json:"last_seq"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// BrokCursorStore persists per-scheduler ingestion cursors.
type BrokCursorStore interface {
	GetBrokCursor(ctx context.Context, schedulerName string) (*BrokCursor, error)
	SaveBrokCursor(ctx context.Context, cursor BrokCursor) error
}

// BrokBatchStore provides transactional bulk brok ingestion with optional cursor advancement and lease fencing.
type BrokBatchStore interface {
	ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error
	ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error
	ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error
}

// FencedStateStore supports epoch-guarded state synchronization to prevent split-brain regression.
type FencedStateStore interface {
	SyncSchedulerStateFenced(ctx context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error
}

// PaginatedStateStore executes SQL/store-side paginated listing + exact total counts without full-table materialization.
type PaginatedStateStore interface {
	ListHostsPage(ctx context.Context, f HostFilter) (items []domain.HostStatus, total int, err error)
	ListServicesPage(ctx context.Context, f ServiceFilter) (items []domain.ServiceStatus, total int, err error)
}

// HostKeysetStore provides O(limit) cursor-based keyset pagination for hosts.
// When f.SkipCount is true, the total count query is skipped and total is returned as -1.
type HostKeysetStore interface {
	ListHostsKeyset(ctx context.Context, f HostFilter) (items []domain.HostStatus, nextCursor string, total int, err error)
}

// ServiceKeysetStore provides O(limit) cursor-based keyset pagination for services.
// When f.SkipCount is true, the total count query is skipped and total is returned as -1.
type ServiceKeysetStore interface {
	ListServicesKeyset(ctx context.Context, f ServiceFilter) (items []domain.ServiceStatus, nextCursor string, total int, err error)
}

// ExportStreamStore is optionally implemented by in-memory / mirrored stores (memory.Store,
// docstore.Store) to stream up to maxRows matching compact rows from a single snapshot pass
// without repeated full-table rescans or holding state locks across sorting or network I/O.
//
// Implementations compute truncated once from the snapshot, invoke onHeader(truncated) before
// streaming rows, and then invoke onBatch(chunk) for each chunk of up to batchSize compact rows
// with no store locks held. Returning an error from either callback stops streaming immediately.
type ExportStreamStore interface {
	StreamHostsExport(ctx context.Context, f HostFilter, batchSize, maxRows int, onHeader func(truncated bool) error, onBatch func([]domain.HostStatus) error) error
	StreamServicesExport(ctx context.Context, f ServiceFilter, batchSize, maxRows int, onHeader func(truncated bool) error, onBatch func([]domain.ServiceStatus) error) error
}

// ExportTruncatedProber is optionally implemented by SQL stores (postgres.Store) to check
// whether more than maxRows matching rows exist via a bounded LIMIT 1 OFFSET maxRows probe
// instead of an unbounded COUNT(*).
type ExportTruncatedProber interface {
	HasMoreHostsThan(ctx context.Context, f HostFilter, maxRows int) (bool, error)
	HasMoreServicesThan(ctx context.Context, f ServiceFilter, maxRows int) (bool, error)
}

// HistoryKeysetStore provides O(limit) cursor-based keyset pagination for history, notification, and audit logs.
type HistoryKeysetStore interface {
	ListStateHistoryKeyset(ctx context.Context, f HistoryFilter) (items []domain.StateHistoryEntry, nextCursor string, err error)
	ListNotificationsKeyset(ctx context.Context, f HistoryFilter) (items []NotificationLogEntry, nextCursor string, err error)
	ListAuditKeyset(ctx context.Context, f HistoryFilter) (items []domain.AuditEntry, nextCursor string, err error)
}

// ImpactSubgraphStore provides bounded impact subgraph queries.
type ImpactSubgraphStore interface {
	ListImpactSubgraph(ctx context.Context, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error)
}

// KeysetStateStore provides O(limit) cursor-based keyset pagination and bounded impact subgraph queries.
type KeysetStateStore interface {
	HostKeysetStore
	ServiceKeysetStore
	HistoryKeysetStore
	ImpactSubgraphStore
}

// CanonicalConfigFile stores a versioned canonical .cfg file shared across HA Arbiters.
type CanonicalConfigFile struct {
	Path      string    `json:"path"`
	Content   string    `json:"content"`
	SHA256    string    `json:"sha256"`
	Version   int64     `json:"version"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CanonicalConfigStore persists canonical .cfg files for active/spare Arbiter consistency.
type CanonicalConfigStore interface {
	ListCanonicalConfigFiles(ctx context.Context) ([]CanonicalConfigFile, error)
	GetCanonicalConfigFile(ctx context.Context, path string) (*CanonicalConfigFile, error)
	PutCanonicalConfigFile(ctx context.Context, file CanonicalConfigFile, expectedSHA256 string) (*CanonicalConfigFile, error)
	PutCanonicalConfigFileFenced(ctx context.Context, file CanonicalConfigFile, expectedSHA256 string, leaseKey string, leaderEpoch int64) (*CanonicalConfigFile, error)
	DeleteCanonicalConfigFile(ctx context.Context, path string) error
	DeleteCanonicalConfigFileFenced(ctx context.Context, path, expectedSHA256, leaseKey string, leaderEpoch int64) error
	SeedCanonicalConfigFiles(ctx context.Context, files []CanonicalConfigFile) (bool, error)
}

// CanonicalConfigBatchStore is optionally implemented by stores that can apply a batch
// of canonical config file upserts and deletes atomically inside a single fenced transaction.
type CanonicalConfigBatchStore interface {
	ApplyCanonicalConfigBatchFenced(ctx context.Context, leaseKey string, leaseEpoch int64, puts []domain.ConfigFileEntry, deletes []string) error
}

// ScheduleQueueStats holds lightweight counts of scheduled checks and active downtimes
// for the Nagios Query Handler (`@core squeuestats`) without hydrating full status rows.
type ScheduleQueueStats struct {
	HostChecks             int
	ServiceChecks          int
	ScheduledDowntimeStart int
	ScheduledDowntimeEnd   int
}

// ScheduleQueueStatsStore is optionally implemented by stores that can compute scheduling
// queue counts directly without loading full host/service/long_output payloads.
type ScheduleQueueStatsStore interface {
	GetScheduleQueueStats(ctx context.Context) (ScheduleQueueStats, error)
}

// AuditEntryWriter is optionally implemented by stores that can persist an audit log entry
// preserving its original OccurredAt timestamp (used by store.Copy).
type AuditEntryWriter interface {
	PutAuditEntry(ctx context.Context, entry domain.AuditEntry) error
}

// UserTokenVersionSetter is optionally implemented by stores that can set a user's
// TokenVersion directly (used by store.Copy so revoked tokens cannot resurrect).
type UserTokenVersionSetter interface {
	SetUserTokenVersion(ctx context.Context, userID, version int64) error
}

// LeaseLister is optionally implemented by stores that can enumerate currently active
// leases (used by store.Copy to detect running daemons before migrating).
type LeaseLister interface {
	ListActiveLeases(ctx context.Context) ([]Lease, error)
}

// FencingEpochAdvancer is optionally implemented by stores that can advance their minimum
// persisted leader and scheduler fencing epochs (used by store.Copy).
type FencingEpochAdvancer interface {
	EnsureMinFencingEpochs(ctx context.Context, minLeaderEpoch, minSchedulerEpoch int64) error
}

// RawPerfdataReader is optionally implemented by stores that can stream raw perfdata samples
// directly without >24h hourly rollup substitution or chart downsampling (used by store.Copy).
type RawPerfdataReader interface {
	EachRawPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []domain.PerfdataPoint) error) error
}

// HourlyPerfdataBucket represents a pre-aggregated 1-hour perfdata rollup bucket.
type HourlyPerfdataBucket struct {
	Bucket      time.Time `json:"bucket"`
	HostName    string    `json:"host_name"`
	ServiceDesc string    `json:"service_desc,omitempty"`
	Metric      string    `json:"metric"`
	AvgVal      float64   `json:"avg_val"`
	MinVal      float64   `json:"min_val"`
	MaxVal      float64   `json:"max_val"`
	Samples     int       `json:"samples"`
	UOM         string    `json:"uom,omitempty"`
	Warn        *float64  `json:"warn,omitempty"`
	Crit        *float64  `json:"crit,omitempty"`
}

// HourlyPerfdataCopier is optionally implemented by stores that can stream and upsert
// pre-aggregated hourly perfdata rollups directly (used by store.Copy).
type HourlyPerfdataCopier interface {
	EachHourlyPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []HourlyPerfdataBucket) error) error
	UpsertHourlyPerfdata(ctx context.Context, buckets []HourlyPerfdataBucket) error
}

// OIDCState holds serializable OIDC authorization flow state for HA multi-Broker SSO.
type OIDCState struct {
	CodeVerifier  string
	Nonce         string
	CookieBinding string
	ExpiresAt     time.Time
}

// SSETicket holds single-use, short-lived SSE stream authentication ticket state for HA Brokers.
type SSETicket struct {
	UserID       int64
	Username     string
	Role         string
	AuthSource   string
	ContactName  string
	TokenVersion int64
	ExpiresAt    time.Time
	SessionExp   time.Time
}

// AuthSecurityStore extends AuthStore with token revocation, immutable OIDC subject binding, HA OIDC state, and SSE tickets.
type AuthSecurityStore interface {
	GetUserTokenVersion(ctx context.Context, userID int64) (int64, error)
	BumpUserTokenVersion(ctx context.Context, userID int64) error
	GetUserByOIDC(ctx context.Context, issuer, subject string) (*User, error)
	CreateOIDCUser(ctx context.Context, u User, issuer, subject string) (*User, error)
	SaveOIDCState(ctx context.Context, state string, data OIDCState) error
	ConsumeOIDCState(ctx context.Context, state string) (OIDCState, bool, error)
	SaveSSETicket(ctx context.Context, ticketHash string, t SSETicket) error
	ConsumeSSETicket(ctx context.Context, ticketHash string) (SSETicket, bool, error)
}

// OutboxEntry is the durable record of one alert.
type OutboxEntry = domain.OutboxEntry

// NotificationOutboxStore is the shared register that keeps alerts from being sent twice.
//
// Every host has at most one owner, and only the owner may record or dispatch alerts for it.
// All methods taking an owner run in one transaction with the ownership check, so an owner
// that was replaced cannot slip in one last alert after its successor read the register.
type NotificationOutboxStore interface {
	// TakeOverAlerts makes owner the only process allowed to alert for the hosts of known, which
	// maps each of them to the term owner remembers, or 0. Either everything succeeds or nothing
	// changes. It returns ErrStaleEpoch when a more recent owner holds any of the hosts.
	TakeOverAlerts(ctx context.Context, owner domain.AlertOwner, known map[string]int64) (domain.AlertTakeover, error)
	// EnqueueOutbox records a pending alert. Recording the same alert twice is a no-op.
	// It returns ErrNotOwner when the host changed hands since the alert was decided.
	EnqueueOutbox(ctx context.Context, ownerID string, entry OutboxEntry) error
	// ClaimOutboxDispatch marks alerts as handed to a Reactionner, recording those that were
	// not recorded yet. Only the granted ones may be sent. In entries, Attempts is the number
	// of the attempt about to start, from 1: each attempt is granted at most once.
	ClaimOutboxDispatch(ctx context.Context, ownerID string, entries []OutboxEntry) (domain.OutboxClaims, error)
	// MarkOutboxDelivered confirms that an alert was sent.
	MarkOutboxDelivered(ctx context.Context, id string) error
	// MarkOutboxRetry puts back an alert whose given attempt is known not to have left.
	MarkOutboxRetry(ctx context.Context, id string, attempt int, lastErr string, nextAttempt time.Time, deadLetter bool) error
	// MarkOutboxUnconfirmed closes an alert whose outcome was lost, without resending it.
	MarkOutboxUnconfirmed(ctx context.Context, id, reason string) error
	// LoadPendingOutboxForHosts returns the alerts of hosts that were never handed over.
	LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]OutboxEntry, error)
	// ExpireForeignDispatches closes, as unconfirmed, the alerts of hosts dispatched more than
	// olderThan ago by a process other than ownerID, and returns them.
	ExpireForeignDispatches(ctx context.Context, ownerID string, hostNames []string, olderThan time.Duration) ([]OutboxEntry, error)
}

// FencingEpochStore exposes the highest fencing epochs ever recorded, so an Arbiter that
// starts from scratch never reuses an epoch handed out before it was restarted.
type FencingEpochStore interface {
	MaxFencingEpochs(ctx context.Context) (leaderEpoch, schedulerEpoch int64, err error)
}

// OutputDictionaryStore persists shared Zstd dictionaries used for cross-check output mutualization.
type OutputDictionaryStore interface {
	SaveOutputDictionary(ctx context.Context, dict outputcodec.Dictionary) error
	GetOutputDictionary(ctx context.Context, dictID int32) (*outputcodec.Dictionary, error)
	ListOutputDictionaries(ctx context.Context) ([]outputcodec.Dictionary, error)
	TouchOutputDictionary(ctx context.Context, dictID int32) error
	DeleteOutputDictionary(ctx context.Context, dictID int32) error
}

// OutputDictionaryMetaStore optionally lists dictionary metadata without loading DictBytes.
type OutputDictionaryMetaStore interface {
	ListOutputDictionaryMeta(ctx context.Context) ([]outputcodec.Dictionary, error)
}

// OutputCodecProvider exposes the store's shared output codec when available.
type OutputCodecProvider interface {
	OutputCodec() *outputcodec.Codec
}

// SavedView represents an organized, optionally shared supervision view
// (portal, list, event console, or service weather).
type SavedView struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	Kind           string          `json:"kind"` // "portal" | "list" | "events" | "weather"
	Owner          string          `json:"owner"`
	Team           string          `json:"team,omitempty"`
	Shared         bool            `json:"shared"`
	ShareScope     string          `json:"share_scope,omitempty"`  // "private" | "groups" | "all"
	ShareGroups    []string        `json:"share_groups,omitempty"` // contact groups when share_scope == "groups"
	ShareAccess    string          `json:"share_access,omitempty"` // "view" | "edit"
	DefaultForTeam bool            `json:"default_for_team,omitempty"`
	Filters        json.RawMessage `json:"filters"`
	Layout         json.RawMessage `json:"layout"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// NormalizeSavedView fills default share fields while preserving compatibility with Shared.
func NormalizeSavedView(v SavedView) SavedView {
	switch strings.ToLower(strings.TrimSpace(v.ShareScope)) {
	case "all":
		v.ShareScope = "all"
		v.Shared = true
	case "groups":
		v.ShareScope = "groups"
		v.Shared = len(v.ShareGroups) > 0
	case "private":
		v.ShareScope = "private"
		v.Shared = false
	default:
		if v.Shared {
			v.ShareScope = "all"
		} else if len(v.ShareGroups) > 0 {
			v.ShareScope = "groups"
		} else {
			v.ShareScope = "private"
		}
	}
	if strings.EqualFold(strings.TrimSpace(v.ShareAccess), "edit") {
		v.ShareAccess = "edit"
	} else {
		v.ShareAccess = "view"
	}
	if len(v.Filters) == 0 {
		v.Filters = json.RawMessage(`{}`)
	}
	if len(v.Layout) == 0 {
		v.Layout = json.RawMessage(`{}`)
	}
	return v
}

// ValidateSavedViewKind reports whether kind is a supported saved view type.
func ValidateSavedViewKind(kind string) bool {
	switch kind {
	case "portal", "list", "events", "weather":
		return true
	default:
		return false
	}
}

// ValidateShareScope reports whether scope is private, groups, or all.
func ValidateShareScope(scope string) bool {
	switch scope {
	case "private", "groups", "all":
		return true
	default:
		return false
	}
}

// ValidateShareAccess reports whether access is view or edit.
func ValidateShareAccess(access string) bool {
	switch access {
	case "view", "edit":
		return true
	default:
		return false
	}
}

// SavedViewStore persists user-owned and team-shared portals/views.
type SavedViewStore interface {
	ListSavedViews(ctx context.Context, owner string, includeShared bool) ([]SavedView, error)
	GetSavedView(ctx context.Context, id string) (*SavedView, error)
	SaveSavedView(ctx context.Context, v SavedView) (*SavedView, error)
	DeleteSavedView(ctx context.Context, id string) error
}

// UserDelegationStore persists delegated configuration editing permission on users.
type UserDelegationStore interface {
	SetUserCanManageConfig(ctx context.Context, id int64, allowed bool) (*User, error)
}

// ArbiterStore defines the persistence contract required by the Arbiter daemon
// for HA leader leasing, canonical config storage, fencing epoch recovery, and snapshots.
type ArbiterStore interface {
	LeaseStore
	CanonicalConfigStore
	FencingEpochStore
	ConfigStore
	ConfigRevisionStore
	DaemonStore
	Ping(ctx context.Context) error
	Close()
}

// SchedulerStore defines the persistence contract required by the Scheduler daemon
// for at-most-once alert ownership, notification outbox, fencing epoch recovery, and retention.
type SchedulerStore interface {
	NotificationOutboxStore
	FencingEpochStore
	RetentionStore
	CompactRetentionStore
	Ping(ctx context.Context) error
	Close()
}

// BrokerStore defines the persistence contract required by the Broker daemon
// for fenced brok ingestion, HA ingest leasing, retention serving, SLA/collector scheduling,
// maintenance, and event bus.
type BrokerStore interface {
	StateStore
	HistoryStore
	PerfdataStore
	OperationStore
	DaemonStore
	ConfigStore
	SLARollupStore
	ConfigDraftStore
	CollectorRunStore
	DiscoveryStore
	RetentionStore
	CompactRetentionStore
	ContactDowntimeStore
	RecurringDowntimeStore
	RuntimeOverrideStore
	ConfigRevisionStore
	MaintenanceStore
	EventBus
	LeaseStore
	BrokCursorStore
	BrokBatchStore
	FencedStateStore
	OutputDictionaryStore
	ApplyBrok(ctx context.Context, b domain.Brok) error
	Ping(ctx context.Context) error
	Close()
}

// APIStore defines the persistence contract required by the HTTP API and Web Console
// for keyset/paginated monitoring reads, operations, auth/OIDC/SSE security, and maintenance.
type APIStore interface {
	StateStore
	PaginatedStateStore
	KeysetStateStore
	HistoryStore
	PerfdataStore
	OperationStore
	DaemonStore
	ConfigStore
	AuthStore
	AuthSecurityStore
	UserDelegationStore
	SavedViewStore
	SLARollupStore
	ConfigDraftStore
	CollectorRunStore
	DiscoveryStore
	ContactDowntimeStore
	RecurringDowntimeStore
	RuntimeOverrideStore
	ConfigRevisionStore
	MaintenanceStore
	OutputDictionaryStore
	Ping(ctx context.Context) error
}

// Store aggregates all mandatory persistence, HA coordination, fencing, query,
// security, outbox, and output-dictionary capabilities implemented by
// postgres.Store, memory.Store and docstore.Store.
type Store interface {
	StateStore
	HistoryStore
	PerfdataStore
	OperationStore
	DaemonStore
	ConfigStore
	AuthStore
	UserDelegationStore
	SavedViewStore
	SLARollupStore
	ConfigDraftStore
	CollectorRunStore
	DiscoveryStore
	RetentionStore
	CompactRetentionStore
	ContactDowntimeStore
	RecurringDowntimeStore
	RuntimeOverrideStore
	ConfigRevisionStore
	MaintenanceStore
	EventBus
	BrokBatchStore
	LeaseStore
	BrokCursorStore
	FencedStateStore
	PaginatedStateStore
	KeysetStateStore
	CanonicalConfigStore
	AuthSecurityStore
	NotificationOutboxStore
	FencingEpochStore
	OutputDictionaryStore
	ApplyBrok(ctx context.Context, b domain.Brok) error
	Ping(ctx context.Context) error
	Close()
}

var (
	_ ArbiterStore   = (Store)(nil)
	_ SchedulerStore = (Store)(nil)
	_ BrokerStore    = (Store)(nil)
	_ APIStore       = (Store)(nil)
)
