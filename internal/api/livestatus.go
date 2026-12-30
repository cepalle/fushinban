// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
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
	if err != nil {
		return nil, err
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
	if err != nil {
		return nil, err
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

type operatorLivestatusHistoryStore struct {
	operatorLivestatusStore
	store.HistoryStore
}

func wrapOperatorLivestatusStore(st livestatus.QueryStore) livestatus.QueryStore {
	if st == nil {
		return nil
	}
	wrapped := operatorLivestatusStore{QueryStore: st}
	if hs, ok := st.(store.HistoryStore); ok {
		return operatorLivestatusHistoryStore{operatorLivestatusStore: wrapped, HistoryStore: hs}
	}
	return wrapped
}

// ExecuteLivestatus delegates Livestatus query execution to the shared
// internal/livestatus engine.
func ExecuteLivestatus(ctx context.Context, st store.Store, raw string) (lsResult, error) {
	return livestatus.Execute(ctx, st, raw)
}

// ExecuteLivestatusWithRole executes a Livestatus query with caller-role secret redaction.
func ExecuteLivestatusWithRole(ctx context.Context, st livestatus.QueryStore, role, raw string) (lsResult, error) {
	normRole := strings.ToLower(strings.TrimSpace(role))
	queryStore := st
	if isOperatorRole(normRole) {
		queryStore = wrapOperatorLivestatusStore(st)
	}
	return livestatus.ExecuteWithOptions(ctx, queryStore, raw, livestatus.ExecuteOptions{Role: normRole})
}
