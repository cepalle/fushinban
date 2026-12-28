// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"github.com/cepalle/shinken-go/internal/domain"
)

// PeerEndpoint describes a reachable daemon peer.
type PeerEndpoint struct {
	Name    string            `json:"name"`
	Role    domain.DaemonRole `json:"role"`
	Realm   string            `json:"realm"`
	Address string            `json:"address"`
	Port    int               `json:"port"`
	Scheme  string            `json:"scheme,omitempty"` // "http" (default) or "https"
	Spare   bool              `json:"spare"`
	Active  bool              `json:"active"`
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
	SchedulerName string   `json:"scheduler_name"`
	HostNames     []string `json:"host_names"`
}

// PingResponse reports daemon liveness, config hash, and counters.
type PingResponse struct {
	Info       domain.DaemonInfo  `json:"info"`
	ConfigHash string             `json:"config_hash"`
	Stats      domain.DaemonStats `json:"stats"`
}

// PushConfigRequest delivers a config slice (for Schedulers) and peer directory (for all satellites).
type PushConfigRequest struct {
	ConfigHash string                   `json:"config_hash"`
	Active     bool                     `json:"active"`
	Slice      *domain.RealmConfigSlice `json:"slice,omitempty"`
	Peers      PeerDirectory            `json:"peers"`
}

// LeaseChecksRequest requests up to Max due checks from a Scheduler.
type LeaseChecksRequest struct {
	PollerName string `json:"poller_name"`
	Realm      string `json:"realm"`
	Max        int    `json:"max"`
}

type LeaseChecksResponse struct {
	Checks []domain.CheckRequest `json:"checks"`
}

type SubmitResultsRequest struct {
	PollerName string               `json:"poller_name"`
	Results    []domain.CheckResult `json:"results"`
}

type LeaseActionsRequest struct {
	ReactionnerName string `json:"reactionner_name"`
	Realm           string `json:"realm"`
	Max             int    `json:"max"`
}

type LeaseActionsResponse struct {
	Actions []domain.NotificationRequest `json:"actions"`
}

type SubmitActionResultsRequest struct {
	ReactionnerName string                      `json:"reactionner_name"`
	Results         []domain.NotificationResult `json:"results"`
}

type BrokBatchResponse struct {
	Broks   []domain.Brok `json:"broks"`
	LastSeq uint64        `json:"last_seq"`
	Reset   bool          `json:"reset"`
}

type PassiveCheckRequest struct {
	HostName    string `json:"host_name"`
	ServiceDesc string `json:"service_desc,omitempty"`
	ExitCode    int    `json:"exit_code"`
	Output      string `json:"output"`
	PerfdataRaw string `json:"perfdata_raw,omitempty"`
	Author      string `json:"author,omitempty"`
}

type TopologySnapshot struct {
	ConfigHash string              `json:"config_hash"`
	Source     string              `json:"source"`
	Realms     []domain.Realm      `json:"realms"`
	Daemons    []domain.DaemonInfo `json:"daemons"`
	Counts     map[string]int      `json:"counts,omitempty"`
}

type ReloadResponse struct {
	OK         bool   `json:"ok"`
	ConfigHash string `json:"config_hash,omitempty"`
	Message    string `json:"message,omitempty"`
}

// ConfigFilesResponse lists .cfg files managed by the Arbiter.
type ConfigFilesResponse struct {
	Files []domain.ConfigFileEntry `json:"files"`
}

// SaveConfigFileRequest validates and atomically writes a .cfg file on the Arbiter.
type SaveConfigFileRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Author  string `json:"author,omitempty"`
	Message string `json:"message,omitempty"`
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
