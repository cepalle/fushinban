// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"reflect"

	"github.com/cepalle/shinken-go/internal/daemon/broker"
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

// DiscoveryRuleProvider fetches compiled network discovery rules from the Arbiter.
type DiscoveryRuleProvider interface {
	GetDiscoveryRules(ctx context.Context) ([]domain.DiscoveryRule, error)
}

// EventSubscriber exposes live Broker stream events for SSE fan-out.
type EventSubscriber interface {
	Subscribe() (<-chan broker.StreamEvent, func())
}

// BrokerReadiness is an optional interface implemented by brokers that expose
// explicit readiness checks for /readyz.
type BrokerReadiness interface {
	Ready(ctx context.Context) error
}

// BrokerBackend is the composite consumer-owned broker contract automatically
// satisfied by *broker.Daemon.
type BrokerBackend interface {
	CommandRouter
	TopologyBroker
	ConfigBroker
	EventSubscriber
}

// Compile-time checks guaranteeing *broker.Daemon satisfies every consumer interface.
var (
	_ BrokerBackend         = (*broker.Daemon)(nil)
	_ GlobalCommandRouter   = (*broker.Daemon)(nil)
	_ ConfigFileBroker      = (*broker.Daemon)(nil)
	_ DiscoveryRuleProvider = (*broker.Daemon)(nil)
)

// isNilInterface safely detects both untyped nil and typed-nil pointers passed
// through interface options (e.g., Options{Broker: (*broker.Daemon)(nil)}).
func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
