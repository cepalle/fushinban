// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
)

const (
	// ProtocolVersion identifies the Fushinban inter-daemon RPC wire protocol version.
	ProtocolVersion = "1"
	// ProtocolVersionHeader carries the RPC wire protocol version on every request.
	ProtocolVersionHeader = "X-Fushinban-RPC-Version"
	// RoleHeader carries the caller daemon role for RPC authorization checks.
	RoleHeader = "X-Fushinban-Role"
	// CapabilitiesHeader advertises optional wire capabilities supported by the caller.
	CapabilitiesHeader = "X-Fushinban-Capabilities"
	// CapabilityOutputSidecar indicates support for dictionary-compressed/unchanged long_output sidecars.
	CapabilityOutputSidecar = "output-sidecar-v1"
)

// PeerEndpoint describes a reachable daemon peer.
type PeerEndpoint struct {
	Name           string            `json:"name"`
	Role           domain.DaemonRole `json:"role"`
	Realm          string            `json:"realm"`
	HostedRealms   []string          `json:"hosted_realms,omitempty"`
	Address        string            `json:"address"`
	Port           int               `json:"port"`
	Scheme         string            `json:"scheme,omitempty"` // "http" (default) or "https"
	Spare          bool              `json:"spare"`
	Active         bool              `json:"active"`
	Modules        []string          `json:"modules,omitempty"`
	LeaderEpoch    int64             `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64             `json:"scheduler_epoch,omitempty"`
}

func (p PeerEndpoint) BaseURL() string {
	return FormatBaseURLWithScheme(p.Scheme, p.Address, p.Port)
}

// PeerDirectory informs satellites of their active peers.
type PeerDirectory struct {
	ArbiterURL   string            `json:"arbiter_url,omitempty"`
	BrokerURL    string            `json:"broker_url,omitempty"`
	Arbiters     []PeerEndpoint    `json:"arbiters,omitempty"`
	Schedulers   []PeerEndpoint    `json:"schedulers,omitempty"`
	Pollers      []PeerEndpoint    `json:"pollers,omitempty"`
	Reactionners []PeerEndpoint    `json:"reactionners,omitempty"`
	Brokers      []PeerEndpoint    `json:"brokers,omitempty"`
	Receivers    []PeerEndpoint    `json:"receivers,omitempty"`
	HostRoutes   map[string]string `json:"host_routes,omitempty"` // hostName -> scheduler base URL
}

// RetentionRequest asks Broker for persisted state for the given host names.
type RetentionRequest struct {
	SchedulerName  string   `json:"scheduler_name"`
	HostNames      []string `json:"host_names"`
	LeaderEpoch    int64    `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64    `json:"scheduler_epoch,omitempty"`
}

// PingResponse reports daemon liveness, config hash, and counters.
type PingResponse struct {
	Info           domain.DaemonInfo  `json:"info"`
	ConfigHash     string             `json:"config_hash"`
	Stats          domain.DaemonStats `json:"stats"`
	BootID         string             `json:"boot_id,omitempty"`
	Draining       bool               `json:"draining,omitempty"`
	LeaderEpoch    int64              `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64              `json:"scheduler_epoch,omitempty"`
	// NeedsConfig asks the Arbiter to assign its hosts again to a Scheduler that lost the right
	// to send their alerts.
	NeedsConfig bool `json:"needs_config,omitempty"`
}

// SatelliteCheckinRequest is sent outbound by a passive DMZ Poller or Reactionner
// to an Arbiter so the center never needs inbound network access to remote sites.
type SatelliteCheckinRequest struct {
	Info       domain.DaemonInfo `json:"info"`
	ConfigHash string            `json:"config_hash,omitempty"`
}

// SatelliteCheckinResponse returns the passive satellite's active role and peer
// directory (Schedulers to pull checks/actions from) over the outbound connection.
type SatelliteCheckinResponse struct {
	Active bool               `json:"active"`
	Config *PushConfigRequest `json:"config,omitempty"`
}

// PushConfigRequest delivers a config slice (for Schedulers) and peer directory (for all satellites).
type PushConfigRequest struct {
	ConfigHash        string                   `json:"config_hash"`
	Active            bool                     `json:"active"`
	Drain             bool                     `json:"drain,omitempty"`
	Modules           []string                 `json:"modules,omitempty"`
	Slice             *domain.RealmConfigSlice `json:"slice,omitempty"`
	Peers             PeerDirectory            `json:"peers"`
	HeartbeatLeaseTTL time.Duration            `json:"heartbeat_lease_ttl,omitempty"`
	LeaderEpoch       int64                    `json:"leader_epoch,omitempty"`
	SchedulerEpoch    int64                    `json:"scheduler_epoch,omitempty"`
	// SoleScheduler guarantees to a Scheduler that no other one can ever send alerts for its
	// hosts, even when the database is unreachable.
	SoleScheduler bool `json:"sole_scheduler,omitempty"`
	// MaxCheckResultFileAge tells a Receiver when a check_result_path file is too old to be used.
	MaxCheckResultFileAge *time.Duration `json:"max_check_result_file_age,omitempty"`
	// SNMPTraps tells a Receiver what to do with the SNMP traps.
	SNMPTraps *domain.SNMPTrapConfig `json:"snmp_traps,omitempty"`
	// Files tells a Broker and a Receiver which files of nagios.cfg to use, nil for none.
	Files *domain.FilesInUse `json:"files,omitempty"`
}

// LeaseChecksRequest requests up to Max due checks from a Scheduler.
type LeaseChecksRequest struct {
	PollerName     string   `json:"poller_name"`
	Realm          string   `json:"realm"`
	Tags           []string `json:"tags,omitempty"`
	Max            int      `json:"max"`
	WaitMs         int      `json:"wait_ms,omitempty"`
	LeaderEpoch    int64    `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64    `json:"scheduler_epoch,omitempty"`
}

type LeaseChecksResponse struct {
	Checks         []domain.CheckRequest `json:"checks"`
	LeaderEpoch    int64                 `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64                 `json:"scheduler_epoch,omitempty"`
}

type SubmitResultsRequest struct {
	PollerName     string               `json:"poller_name"`
	Results        []domain.CheckResult `json:"results"`
	LeaderEpoch    int64                `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64                `json:"scheduler_epoch,omitempty"`
	// Replayed marks results that waited on the disk of the Poller while it could not reach the
	// Scheduler. The Scheduler has given most of these checks again since: it keeps the performance
	// data of such a late result, and not its state.
	Replayed bool `json:"replayed,omitempty"`
}

type LeaseActionsRequest struct {
	ReactionnerName string `json:"reactionner_name"`
	// InstanceID identifies the Reactionner process. A process remembers the alerts it received,
	// so the Scheduler may offer it again an alert it did not hear back about.
	InstanceID     string   `json:"instance_id,omitempty"`
	Realm          string   `json:"realm"`
	Tags           []string `json:"tags,omitempty"`
	Max            int      `json:"max"`
	WaitMs         int      `json:"wait_ms,omitempty"`
	LeaderEpoch    int64    `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64    `json:"scheduler_epoch,omitempty"`
}

type LeaseActionsResponse struct {
	Actions        []domain.NotificationRequest `json:"actions"`
	LeaderEpoch    int64                        `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64                        `json:"scheduler_epoch,omitempty"`
}

type SubmitActionResultsRequest struct {
	ReactionnerName string                      `json:"reactionner_name"`
	Results         []domain.NotificationResult `json:"results"`
	LeaderEpoch     int64                       `json:"leader_epoch,omitempty"`
	SchedulerEpoch  int64                       `json:"scheduler_epoch,omitempty"`
}

// CommandRequest carries an external operator command along with HA fencing epochs.
type CommandRequest struct {
	domain.ExternalCommand
	LeaderEpoch    int64 `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64 `json:"scheduler_epoch,omitempty"`
}

type BrokBatchResponse struct {
	Broks          []domain.Brok `json:"broks"`
	LastSeq        uint64        `json:"last_seq"`
	Reset          bool          `json:"reset"`
	Draining       bool          `json:"draining,omitempty"`
	LeaderEpoch    int64         `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64         `json:"scheduler_epoch,omitempty"`
}

type PassiveCheckRequest struct {
	HostName       string `json:"host_name"`
	ServiceDesc    string `json:"service_desc,omitempty"`
	ExitCode       int    `json:"exit_code"`
	Output         string `json:"output"`
	LongOutput     string `json:"long_output,omitempty"`
	PerfdataRaw    string `json:"perfdata_raw,omitempty"`
	Author         string `json:"author,omitempty"`
	TimedOut       bool   `json:"timed_out,omitempty"`
	LeaderEpoch    int64  `json:"leader_epoch,omitempty"`
	SchedulerEpoch int64  `json:"scheduler_epoch,omitempty"`
}

type TopologySnapshot struct {
	ConfigHash  string              `json:"config_hash"`
	Source      string              `json:"source"`
	Realms      []domain.Realm      `json:"realms"`
	Daemons     []domain.DaemonInfo `json:"daemons"`
	Counts      map[string]int      `json:"counts,omitempty"`
	LeaderEpoch int64               `json:"leader_epoch,omitempty"`
}

type ReloadResponse struct {
	OK         bool   `json:"ok"`
	ConfigHash string `json:"config_hash,omitempty"`
	Message    string `json:"message,omitempty"`
}

// ResyncDaemonResponse reports the outcome of a targeted single-satellite config push.
type ResyncDaemonResponse struct {
	OK         bool              `json:"ok"`
	Daemon     string            `json:"daemon"`
	Role       domain.DaemonRole `json:"role,omitempty"`
	ConfigHash string            `json:"config_hash,omitempty"`
	Message    string            `json:"message,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// ConfigFilesResponse lists .cfg files managed by the Arbiter.
type ConfigFilesResponse struct {
	Files []domain.ConfigFileEntry `json:"files"`
}

// SaveConfigFileRequest validates and atomically writes a .cfg file on the Arbiter.
type SaveConfigFileRequest struct {
	Path             string `json:"path"`
	Content          string `json:"content"`
	Author           string `json:"author,omitempty"`
	Message          string `json:"message,omitempty"`
	ExpectedSHA256   string `json:"expected_sha256,omitempty"`
	LeaderEpoch      int64  `json:"leader_epoch,omitempty"`
	DelegatedContact string `json:"delegated_contact,omitempty"`
}

// DeleteConfigFileRequest validates and deletes a .cfg file on the Arbiter.
type DeleteConfigFileRequest struct {
	Path             string `json:"path"`
	Author           string `json:"author,omitempty"`
	ExpectedSHA256   string `json:"expected_sha256,omitempty"`
	LeaderEpoch      int64  `json:"leader_epoch,omitempty"`
	DelegatedContact string `json:"delegated_contact,omitempty"`
}

// NoFileSHA256 is the expected SHA-256 of a file that must not exist yet.
const NoFileSHA256 = domain.NoFileSHA256

// ConfigFileChange writes or deletes one .cfg file.
type ConfigFileChange struct {
	Path           string `json:"path"`
	Content        string `json:"content,omitempty"`
	Delete         bool   `json:"delete,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// SaveConfigFilesRequest applies several changes together: all of them, or none.
type SaveConfigFilesRequest struct {
	Changes          []ConfigFileChange `json:"changes"`
	Author           string             `json:"author,omitempty"`
	LeaderEpoch      int64              `json:"leader_epoch,omitempty"`
	DelegatedContact string             `json:"delegated_contact,omitempty"`
}

// SavedConfigFile is a file that SaveConfigFilesRequest changed.
type SavedConfigFile struct {
	Path            string `json:"path"`
	SHA256          string `json:"sha256,omitempty"`
	PreviousContent string `json:"previous_content,omitempty"`
	Deleted         bool   `json:"deleted,omitempty"`
}

// SaveConfigFilesResponse lists the files changed, in the order of the request.
type SaveConfigFilesResponse struct {
	Files      []SavedConfigFile `json:"files"`
	ConfigHash string            `json:"config_hash,omitempty"`
	Message    string            `json:"message,omitempty"`
}

// ValidationErrorResponse reports structured validation or conflict failures over RPC.
type ValidationErrorResponse struct {
	Error  string                   `json:"error"`
	Code   string                   `json:"code,omitempty"`
	Issues []domain.ValidationIssue `json:"issues,omitempty"`
}

// SaveConfigFileResponse returns previous content (for revision tracking) and reload result.
type SaveConfigFileResponse struct {
	OK              bool   `json:"ok"`
	Path            string `json:"path"`
	SHA256          string `json:"sha256"`
	PreviousContent string `json:"previous_content"`
	ConfigHash      string `json:"config_hash,omitempty"`
	Message         string `json:"message,omitempty"`
}

// OutputDictionariesResponse returns shared Zstd dictionaries for cross-check output mutualization.
type OutputDictionariesResponse struct {
	Dictionaries []outputcodec.Dictionary `json:"dictionaries"`
}
