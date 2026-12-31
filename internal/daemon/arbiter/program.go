// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// stopDelay leaves the time to answer.
const stopDelay = time.Second

var errSeparateDaemons = errors.New("the daemons are separate programs: stop them with the service manager")

// handleCommand carries out the external commands about the program itself. RESTART_PROGRAM reads
// the configuration again, which is what it is sent for: nothing else needs a restart.
func (d *Daemon) handleCommand(w http.ResponseWriter, r *http.Request) {
	var cmd domain.ExternalCommand
	if err := rpc.DecodeJSONWithLimit(w, r, &cmd, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var run func(context.Context) error
	switch {
	case !d.Active():
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errNotActiveLeader.Error()})
		return
	case cmd.Kind == domain.CmdRestartProgram:
		run = func(ctx context.Context) error {
			_, err := d.Reload(ctx)
			return err
		}
	case cmd.Kind == domain.CmdShutdownProgram && d.opts.Stop != nil:
		// Whoever sent the command must hear that it was received: otherwise it would send it
		// again when the program is back.
		run = func(context.Context) error {
			time.AfterFunc(stopDelay, d.opts.Stop)
			return nil
		}
	case cmd.Kind == domain.CmdShutdownProgram:
		rpc.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": errSeparateDaemons.Error()})
		return
	default:
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "not a command for the arbiter"})
		return
	}
	if cmd.Kind == domain.CmdShutdownProgram && !cmd.Timestamp.IsZero() && cmd.Timestamp.Before(d.startedAt.Truncate(time.Second)) {
		d.logger.Warn("ignoring a command sent before this program started", "command", cmd.Kind, "sent", cmd.Timestamp)
		rpc.WriteOK(w)
		return
	}
	d.logger.Info("external command", "command", cmd.Kind, "author", cmd.Author, "when", cmd.StartTime)
	if cmd.StartTime != nil {
		if wait := cmd.StartTime.Sub(d.clk.Now()); wait > 0 {
			time.AfterFunc(wait, func() { //nolint:contextcheck // long after the request is over
				if err := run(context.Background()); err != nil {
					d.logger.Error("a command planned for now failed", "command", cmd.Kind, "err", err)
				}
			})
			rpc.WriteOK(w)
			return
		}
	}
	if err := run(r.Context()); err != nil {
		rpc.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteOK(w)
}
