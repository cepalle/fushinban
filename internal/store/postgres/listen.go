// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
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

// DroppedPublish returns the count of oversized payloads that were compacted into
// resync envelopes instead of being published verbatim over PostgreSQL NOTIFY.
func (s *Store) DroppedPublish() int64 {
	return s.droppedPublish.Load()
}

// DroppedDispatch returns the count of incoming LISTEN notifications dropped
// because the local bounded dispatch queue was full.
func (s *Store) DroppedDispatch() int64 {
	return s.droppedDispatch.Load()
}

// compactOversizedEnvelope builds a small resync pointer envelope when a payload
// exceeds PostgreSQL's NOTIFY size limit so peer Brokers know to refresh rather
// than silently missing an event.
func compactOversizedEnvelope(payload []byte) string {
	var meta struct {
		Type   string `json:"type"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		meta.Type = ""
		meta.Source = ""
	}
	if len(meta.Source) > 128 {
		meta.Source = meta.Source[:128]
	}
	if len(meta.Type) > 64 {
		meta.Type = meta.Type[:64]
	}
	env := struct {
		Type         string `json:"type"`
		Source       string `json:"source"`
		OriginalType string `json:"original_type,omitempty"`
		Truncated    bool   `json:"truncated"`
	}{
		Type:         "resync_object",
		Source:       meta.Source,
		OriginalType: meta.Type,
		Truncated:    true,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return `{"type":"resync_object","truncated":true}`
	}
	return string(b)
}

// PublishEvent broadcasts a brok/SSE payload to peer Brokers via PostgreSQL NOTIFY.
// Payloads exceeding PostgreSQL's NOTIFY limit increment DroppedPublish and emit a
// compact resync_object envelope instead of silently dropping the notification.
func (s *Store) PublishEvent(ctx context.Context, payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	msg := string(payload)
	if len(payload) > maxNotifyPayloadBytes {
		s.droppedPublish.Add(1)
		msg = compactOversizedEnvelope(payload)
	}
	_, err := s.pool.Exec(ctx, "SELECT pg_notify($1, $2)", EventChannel, msg)
	return err
}

// SubscribeEvents opens a dedicated standalone PostgreSQL connection (never pinning
// a pgxpool slot), executes LISTEN shinken_broks, dispatches notifications via a
// bounded non-blocking channel so PG socket reads never stall, and exits cleanly on cancel.
func (s *Store) SubscribeEvents(ctx context.Context, handler func(payload []byte)) error {
	backoff := initialListenBackoff
	for {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // clean unsubscribe on context cancellation
		}
		err := s.listenOnce(ctx, handler, &backoff)
		if ctx.Err() != nil {
			return nil //nolint:nilerr // clean unsubscribe on context cancellation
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
				_, _ = rawConn.Exec(closeCtx, "UNLISTEN "+EventChannel) //nolint:errcheck // best-effort UNLISTEN during connection teardown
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
				s.droppedDispatch.Add(1)
			}
		}
	}
}
