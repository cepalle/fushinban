// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"uuid"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const maxBroadcastRPCs = 16

// ErrNoActiveScheduler is returned when a command has nowhere to go.
var ErrNoActiveScheduler = errors.New("no active scheduler available")

// BroadcastCommand sends a command to every scheduler of urls. A scheduler holding none of the
// targets answers 404: that is only an error when all of them do, whereas any other failure means
// that part of the installation did not take the command.
func BroadcastCommand(ctx context.Context, urls []string, cmd domain.ExternalCommand,
	send func(ctx context.Context, url string, cmd domain.ExternalCommand) error) error {
	if len(urls) == 0 {
		return ErrNoActiveScheduler
	}
	cmd = withDowntimeID(cmd)
	var (
		mu       sync.Mutex
		notFound error
		failures []error
		accepted bool
		g        errgroup.Group
	)
	g.SetLimit(maxBroadcastRPCs)
	for _, url := range urls {
		g.Go(func() error {
			err := send(ctx, url, cmd)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				accepted = true
			case rpc.IsHTTPStatus(err, http.StatusNotFound):
				notFound = err
			default:
				failures = append(failures, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if !accepted {
		return notFound
	}
	return nil
}

// withDowntimeID gives a downtime the same identity on every scheduler. The identity comes from
// the content of the command, so that sending it again after a partial failure adds nothing where
// it was already taken.
func withDowntimeID(cmd domain.ExternalCommand) domain.ExternalCommand {
	switch cmd.Normalize().Kind {
	case domain.CmdScheduleDowntime, domain.CmdScheduleContactDowntime:
	default:
		return cmd
	}
	if strings.TrimSpace(cmd.TargetID) != "" {
		return cmd
	}
	content, err := json.Marshal(cmd)
	if err != nil {
		cmd.TargetID = uuid.New().String()
		return cmd
	}
	sum := sha256.Sum256(content)
	id := uuid.UUID(sum[:16])
	id[6] = id[6]&0x0f | 0x80 // version 8: the application defines the content
	id[8] = id[8]&0x3f | 0x80 // variant of RFC 9562
	cmd.TargetID = id.String()
	return cmd
}

// SendProgramCommand has the Arbiter carry out a command about the program. The Schedulers record
// it before: it may be the last thing they do.
func SendProgramCommand(logger *slog.Logger, toSchedulers, toArbiter func() error) error {
	if err := toSchedulers(); err != nil {
		logger.Warn("the schedulers did not record a command about the program", "err", err)
	}
	return toArbiter()
}
