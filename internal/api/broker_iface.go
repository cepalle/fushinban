// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"reflect"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/rpc"
)

// CommandRouter routes operator commands and passive checks to cluster daemons.
type CommandRouter interface {
	SendCommand(ctx context.Context, cmd domain.ExternalCommand) error
	SubmitPassive(ctx context.Context, req rpc.PassiveCheckRequest) error
}

// TopologyBroker reads cluster daemon topology and dependency graph edges.
type TopologyBroker interface {
	GetTopology(ctx context.Context) (rpc.TopologySnapshot, error)
	GetEdges(ctx context.Context) ([]graph.Edge, error)
}

// DaemonResyncBroker is an optional interface implemented by brokers (such as *broker.Daemon)
// that support triggering an immediate targeted config push to a single satellite daemon.
type DaemonResyncBroker interface {
	ResyncDaemon(ctx context.Context, name string) (rpc.ResyncDaemonResponse, error)
}

// ConfigBroker reads compiled configuration objects and triggers Arbiter reloads.
type ConfigBroker interface {
	ConfigObjectsJSON(ctx context.Context) ([]byte, error)
	TriggerReload(ctx context.Context) (rpc.ReloadResponse, error)
}

// ConfigFileBroker manages editable .cfg files via the active Arbiter.
type ConfigFileBroker interface {
	ListConfigFiles(ctx context.Context) ([]domain.ConfigFileEntry, error)
	GetConfigFile(ctx context.Context, relPath string) (*domain.ConfigFileEntry, error)
	SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error)
	SaveConfigFiles(ctx context.Context, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error)
	DeleteConfigFile(ctx context.Context, relPath string) error
}

// SHAProtectedConfigFileBroker is an optional extension of ConfigFileBroker
// forwarding author and expected SHA-256 preconditions to the active Arbiter.
type SHAProtectedConfigFileBroker interface {
	DeleteConfigFileExpected(ctx context.Context, relPath, author, expectedSHA256 string) error
}

// DeleteConfigFileRequestBroker is implemented by *broker.Daemon to forward
// full DeleteConfigFileRequest preconditions (path, author, expected_sha256, leader_epoch).
type DeleteConfigFileRequestBroker interface {
	DeleteConfigFileWithRequest(ctx context.Context, req rpc.DeleteConfigFileRequest) error
}

// BulkConfigFileBroker is an optional extension of ConfigFileBroker returning
// config file entries together with their contents in a single RPC round-trip.
type BulkConfigFileBroker interface {
	ListConfigFilesWithContent(ctx context.Context) ([]domain.ConfigFileEntry, error)
}

// StructuredConfigError is an optional error interface allowing broker/arbiter
// clients to surface HTTP status codes and structured validation issues cleanly.
type StructuredConfigError interface {
	error
	HTTPStatusCode() int
	ErrorCode() string
	ValidationIssues() []config.ValidationIssue
}

// DiscoveryRuleProvider fetches compiled network discovery rules from the Arbiter.
type DiscoveryRuleProvider interface {
	GetDiscoveryRules(ctx context.Context) ([]domain.DiscoveryRule, error)
}

// EventSubscriber exposes live Broker stream events for SSE fan-out.
type EventSubscriber interface {
	Subscribe() (<-chan domain.StreamEvent, func())
}

// RecurringDowntimeMaterializer is an optional interface implemented by brokers
// that run a background recurring maintenance schedule reconciler and can be
// woken asynchronously without blocking HTTP handlers.
type RecurringDowntimeMaterializer interface {
	TriggerRecurringDowntimeAsync()
}

// BrokerReadiness is an optional interface implemented by brokers that expose
// explicit readiness checks for /readyz.
type BrokerReadiness interface {
	Ready(ctx context.Context) error
}

// BrokerDropMetrics is an optional interface implemented by brokers exposing
// what they dropped or skipped, and how late their data is, for /metrics.
type BrokerDropMetrics interface {
	DroppedPublish() int64
	DroppedDispatch() int64
	DroppedLocalSSE() int64
	DeadLettered() int64
	UnknownBroks() int64
	IngestLag() time.Duration
}

// BrokerBackend is the composite consumer-owned broker contract satisfied by
// broker implementations (e.g., *broker.Daemon).
type BrokerBackend interface {
	CommandRouter
	TopologyBroker
	ConfigBroker
	EventSubscriber
}

// isNilInterface safely detects both untyped nil and typed-nil pointers passed
// through interface options (e.g., typed nil pointer assigned to BrokerBackend).
func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
