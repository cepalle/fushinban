// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/extcmd"
	"github.com/cepalle/fushinban/internal/livestatus"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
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
// via this Broker (restricted to admin and operator roles). Passive check results route
// through SubmitPassive (preferring Receivers), and every executed command is recorded
// in the audit log for parity with REST API commands.
func (d *Daemon) LivestatusCommandExecutor() livestatus.CommandExecutor {
	return func(ctx context.Context, rawCommandLine string, role string) error {
		normRole := strings.ToLower(strings.TrimSpace(role))
		switch normRole {
		case "admin", "operator":
		default:
			return &livestatus.QueryError{Code: 403, Message: "forbidden: livestatus COMMAND requires admin or operator role"}
		}
		cmd, err := extcmd.ParseExternalCommand(rawCommandLine, "livestatus")
		if err != nil {
			return err
		}
		if cmd.ForArbiter() && normRole != "admin" {
			return &livestatus.QueryError{Code: 403, Message: "forbidden: " + string(cmd.Kind) + " requires the admin role"}
		}
		if cmd.Kind == domain.CmdPassiveCheckResult {
			err = d.SubmitPassive(ctx, rpc.PassiveCheckRequest{
				HostName:    cmd.HostName,
				ServiceDesc: cmd.ServiceDesc,
				ExitCode:    cmd.ExitCode,
				Output:      cmd.Output,
				LongOutput:  cmd.LongOutput,
				PerfdataRaw: cmd.PerfdataRaw,
				Author:      cmd.Author,
				TimedOut:    cmd.TimedOut,
			})
		} else {
			err = d.SendCommand(ctx, cmd)
		}
		if err != nil {
			return err
		}
		if d.store != nil {
			target := cmd.HostName
			if cmd.ServiceDesc != "" {
				target = cmd.HostName + "/" + cmd.ServiceDesc
			} else if target == "" {
				target = cmd.TargetID
			}
			if target == "" {
				target = cmd.ContactName
			}
			if target == "" {
				target = "program"
			}
			details, marshalErr := json.Marshal(map[string]any{
				"source":       "livestatus",
				"role":         normRole,
				"kind":         cmd.Kind,
				"object_type":  cmd.ObjectType,
				"host_name":    cmd.HostName,
				"service_desc": cmd.ServiceDesc,
				"command":      cmd.LogLine(),
			})
			if marshalErr != nil {
				d.logger.Warn("failed to marshal livestatus audit details", "kind", cmd.Kind, "target", target, "err", marshalErr)
				details = nil
			}
			if auditErr := d.store.AppendAudit(ctx, "livestatus:"+normRole, "LIVESTATUS_"+strings.ToUpper(string(cmd.Kind)), target, details); auditErr != nil && ctx.Err() == nil {
				d.logger.Warn("audit log append failed for livestatus command", "kind", cmd.Kind, "target", target, "err", auditErr)
			}
		}
		return nil
	}
}
