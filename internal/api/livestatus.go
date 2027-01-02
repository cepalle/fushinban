// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/livestatus"
	"github.com/cepalle/fushinban/internal/store"
)

// lsResult aliases the shared Livestatus Result so HTTP responses retain
// the exact {columns, rows, count, duration_ms} JSON shape.
type lsResult = livestatus.Result

// operatorLivestatusStore enforces the non-admin operator secret redaction boundary
// (custom_vars, $USERn$ macros, and secret CLI flags / !args on check_command and
// event_handler) BEFORE Livestatus evaluates any Filter/Stats clauses, preventing
// blind filter oracles while preserving operational outputs for operators.
type operatorLivestatusStore struct {
	livestatus.QueryStore
}

func (o operatorLivestatusStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	hosts, err := o.QueryStore.ListHosts(ctx, f)
	if err != nil || f.StatesOnly {
		return hosts, err
	}
	return redactHostsForRole(hosts, "operator"), nil
}

func (o operatorLivestatusStore) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	h, err := o.QueryStore.GetHost(ctx, name)
	if err != nil || h == nil {
		return h, err
	}
	redacted := redactHostForRole(*h, "operator")
	return &redacted, nil
}

func (o operatorLivestatusStore) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	hosts, err := o.QueryStore.GetHostsByNames(ctx, names, omitLongOutput)
	if err != nil {
		return nil, err
	}
	return redactHostsForRole(hosts, "operator"), nil
}

func (o operatorLivestatusStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	svcs, err := o.QueryStore.ListServices(ctx, f)
	if err != nil || f.StatesOnly {
		return svcs, err
	}
	return redactServicesForRole(svcs, "operator"), nil
}

func (o operatorLivestatusStore) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	svc, err := o.QueryStore.GetService(ctx, hostName, desc)
	if err != nil || svc == nil {
		return svc, err
	}
	redacted := redactServiceForRole(*svc, "operator")
	return &redacted, nil
}

func (o operatorLivestatusStore) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	svcs, err := o.QueryStore.GetServicesByKeys(ctx, keys, omitLongOutput)
	if err != nil {
		return nil, err
	}
	return redactServicesForRole(svcs, "operator"), nil
}

// livestatusStore gives the Livestatus engine the state from the store and the configuration in
// force.
type livestatusStore struct {
	livestatus.QueryStore
	server *Server
}

// Catalog implements livestatus.CatalogProvider.
func (l livestatusStore) Catalog(ctx context.Context) (*catalog.Catalog, error) {
	return l.server.configCatalog(ctx)
}

// apiStateSnapshotReader bridges Server.stateCache to livestatus.StateSnapshotReader
// so summary-only Livestatus queries reuse the cached fleet StateSummary snapshot.
type apiStateSnapshotReader struct {
	server *Server
}

func (r apiStateSnapshotReader) StateSnapshot(ctx context.Context) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	snap, err := r.server.stateCache.load(ctx, r.server.stateStore, r.server.nowTime().UTC())
	if err != nil {
		return nil, nil, err
	}
	return snap.hosts, snap.services, nil
}

// livestatusStore returns what the queries of a role run against.
func (s *Server) livestatusStore(role string) livestatus.QueryStore {
	return livestatusStore{QueryStore: queryStoreFor(s.store, role), server: s}
}

func queryStoreFor(st livestatus.QueryStore, role string) livestatus.QueryStore {
	if st != nil && isOperatorRole(role) {
		return operatorLivestatusStore{QueryStore: st}
	}
	return st
}

// livestatusCommandError gives the refusals of a command the status the engine answers with.
func livestatusCommandError(err error) error {
	if errors.Is(err, errOutOfScope) || errors.Is(err, errAdminCommand) {
		return &livestatus.QueryError{Code: http.StatusForbidden, Message: err.Error()}
	}
	return err
}

// ExecuteLivestatus delegates Livestatus query execution to the shared
// internal/livestatus engine.
func ExecuteLivestatus(ctx context.Context, st store.Store, raw string) (lsResult, error) {
	return livestatus.Execute(ctx, st, raw)
}

// ExecuteLivestatusWithRole executes a Livestatus query with caller-role secret redaction.
func ExecuteLivestatusWithRole(ctx context.Context, st livestatus.QueryStore, role, raw string) (lsResult, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	return livestatus.ExecuteWithOptions(ctx, queryStoreFor(st, role), raw, livestatus.ExecuteOptions{Role: role})
}
