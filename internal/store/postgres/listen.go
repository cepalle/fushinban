// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// EventChannel is the PostgreSQL LISTEN/NOTIFY channel shared by active-active Brokers.
	EventChannel = "shinken_broks"

	// maxNotifyPayloadBytes stays safely below PostgreSQL's 8000-byte NOTIFY payload limit.
	maxNotifyPayloadBytes = 7500

	initialListenBackoff = 200 * time.Millisecond
	maxListenBackoff     = 5 * time.Second
)

// PublishEvent broadcasts a brok/SSE payload to peer Brokers via PostgreSQL NOTIFY.
// Payloads exceeding PostgreSQL's NOTIFY limit are safely skipped without error.
func (s *Store) PublishEvent(ctx context.Context, payload []byte) error {
	if len(payload) == 0 || len(payload) > maxNotifyPayloadBytes {
		return nil
	}
	_, err := s.pool.Exec(ctx, "SELECT pg_notify('shinken_broks', $1)", string(payload))
	return err
}

// SubscribeEvents opens a dedicated standalone PostgreSQL connection (never pinning
// a pgxpool slot), executes LISTEN shinken_broks, dispatches notifications via a
// bounded non-blocking channel so PG socket reads never stall, and exits cleanly on cancel.
func (s *Store) SubscribeEvents(ctx context.Context, handler func(payload []byte)) error {
	backoff := initialListenBackoff
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := s.listenOnce(ctx, handler, &backoff)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			continue
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxListenBackoff {
			backoff = maxListenBackoff
		}
	}
}

func (s *Store) listenOnce(ctx context.Context, handler func(payload []byte), backoff *time.Duration) error {
	var (
		rawConn *pgx.Conn
		release func()
		err     error
	)
	if s.listenCfg != nil {
		rawConn, err = pgx.ConnectConfig(ctx, s.listenCfg)
		if err != nil {
			return err
		}
		release = func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if !rawConn.IsClosed() {
				_, _ = rawConn.Exec(closeCtx, "UNLISTEN "+EventChannel)
				_ = rawConn.Close(closeCtx)
			}
		}
	} else {
		pooled, acqErr := s.pool.Acquire(ctx)
		if acqErr != nil {
			return acqErr
		}
		rawConn = pooled.Conn()
		release = func() {
			if !rawConn.IsClosed() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if _, uerr := pooled.Exec(cleanupCtx, "UNLISTEN "+EventChannel); uerr != nil {
					_ = rawConn.Close(cleanupCtx)
				}
				cancel()
			}
			pooled.Release()
		}
	}
	defer release()

	if _, err := rawConn.Exec(ctx, "LISTEN "+EventChannel); err != nil {
		return err
	}
	*backoff = initialListenBackoff

	// Decouple handler execution onto a bounded channel so slow local consumers
	// never stall WaitForNotification and back up PostgreSQL's NOTIFY queue.
	var (
		dispatchCh chan []byte
		doneCh     chan struct{}
	)
	if handler != nil {
		dispatchCh = make(chan []byte, 256)
		doneCh = make(chan struct{})
		go func() {
			defer close(doneCh)
			for payload := range dispatchCh {
				handler(payload)
			}
		}()
		defer func() {
			close(dispatchCh)
			<-doneCh
		}()
	}

	for {
		n, err := rawConn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rawConn.Close(closeCtx)
			cancel()
			return err
		}
		if dispatchCh != nil && n != nil {
			select {
			case dispatchCh <- []byte(n.Payload):
			default:
				// Drop excess notifications rather than wedging the PG LISTEN socket.
			}
		}
	}
}
