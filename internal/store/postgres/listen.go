// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"time"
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

// SubscribeEvents acquires a dedicated pooled connection, executes LISTEN shinken_broks,
// dispatches incoming notifications to handler, reconnects with exponential backoff on
// transient drops, and exits cleanly when ctx is canceled.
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
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if !conn.Conn().IsClosed() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if _, uerr := conn.Exec(cleanupCtx, "UNLISTEN "+EventChannel); uerr != nil {
				_ = conn.Conn().Close(cleanupCtx)
			}
			cancel()
		}
		conn.Release()
	}()

	if _, err := conn.Exec(ctx, "LISTEN "+EventChannel); err != nil {
		return err
	}
	*backoff = initialListenBackoff

	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.Conn().Close(closeCtx)
			cancel()
			return err
		}
		if handler != nil && n != nil {
			handler([]byte(n.Payload))
		}
	}
}
