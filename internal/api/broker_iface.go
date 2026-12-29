// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"reflect"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// CommandRouter routes operator commands and passive checks to cluster daemons.
type CommandRouter interface {
	SendCommand(ctx context.Context, cmd domain.ExternalCommand) error
	SubmitPassive(ctx context.Context, req rpc.PassiveCheckRequest) error
}

// GlobalCommandRouter broadcasts cluster-wide commands across all active Schedulers.
type GlobalCommandRouter interface {
	SendGlobalCommand(ctx context.Context, cmd domain.ExternalCommand) error
}

// TopologyBroker reads cluster daemon topology and dependency graph edges.
type TopologyBroker interface {
	GetTopology(ctx context.Context) (rpc.TopologySnapshot, error)
	GetEdges(ctx context.Context) ([]graph.Edge, error)
}

// ConfigBroker reads compiled configuration objects and triggers Arbiter reloads.
type ConfigBroker interface {
	GetConfigObjects(ctx context.Context) (map[string]any, error)
	TriggerReload(ctx context.Context) (rpc.ReloadResponse, error)
}

// ConfigFileBroker manages editable .cfg files via the active Arbiter.
type ConfigFileBroker interface {
	ListConfigFiles(ctx context.Context) ([]domain.ConfigFileEntry, error)
	GetConfigFile(ctx context.Context, relPath string) (*domain.ConfigFileEntry, error)
	SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error)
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
