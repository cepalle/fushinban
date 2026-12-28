// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"

	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
)

// lsResult aliases the shared Livestatus Result so HTTP responses retain
// the exact {columns, rows, count, duration_ms} JSON shape.
type lsResult = livestatus.Result

// ExecuteLivestatus delegates Livestatus query execution to the shared
// internal/livestatus engine.
func ExecuteLivestatus(ctx context.Context, st store.Store, raw string) (lsResult, error) {
	return livestatus.Execute(ctx, st, raw)
}

// ExecuteLivestatusWithRole executes a Livestatus query with caller-role secret redaction.
func ExecuteLivestatusWithRole(ctx context.Context, st livestatus.QueryStore, role, raw string) (lsResult, error) {
	return livestatus.ExecuteWithOptions(ctx, st, raw, livestatus.ExecuteOptions{Role: role})
}
