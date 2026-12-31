// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"strings"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/extcmd"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
)

var (
	_ livestatus.QueryStore      = (*LivestatusStore)(nil)
	_ livestatus.CatalogProvider = (*LivestatusStore)(nil)
)

// LivestatusStore gives the Livestatus server the state from the store and the configuration
// from the Arbiter.
type LivestatusStore struct {
	store.Store
	broker *Daemon
}

// LivestatusStore returns what a Livestatus server needs to answer queries.
func (d *Daemon) LivestatusStore() *LivestatusStore {
	return &LivestatusStore{Store: d.store, broker: d}
}

// Catalog implements livestatus.CatalogProvider.
func (ls *LivestatusStore) Catalog(ctx context.Context) (*catalog.Catalog, error) {
	return ls.broker.Catalog(ctx)
}

// LivestatusCommandExecutor returns a callback executing MK-Livestatus COMMAND lines
// via this Broker (restricted to admin and operator roles).
func (d *Daemon) LivestatusCommandExecutor() livestatus.CommandExecutor {
	return func(ctx context.Context, rawCommandLine string, role string) error {
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "admin", "operator":
		default:
			return &livestatus.QueryError{Code: 403, Message: "forbidden: livestatus COMMAND requires admin or operator role"}
		}
		cmd, err := extcmd.ParseExternalCommand(rawCommandLine, "livestatus")
		if err != nil {
			return err
		}
		if cmd.ForArbiter() && !strings.EqualFold(strings.TrimSpace(role), "admin") {
			return &livestatus.QueryError{Code: 403, Message: "forbidden: " + string(cmd.Kind) + " requires the admin role"}
		}
		return d.SendCommand(ctx, cmd)
	}
}
