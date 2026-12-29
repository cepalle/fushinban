// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"
	"unicode/utf8"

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

// truncateUTF8 truncates s to at most maxRunes valid UTF-8 runes without splitting multibyte sequences.
func truncateUTF8(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func sanitizeTruncateUTF8(s string, maxRunes int) string {
	if !utf8.ValidString(s) {
		var out []rune
		for i := 0; i < len(s) && len(out) < maxRunes; {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				out = append(out, '\uFFFD')
			} else {
				out = append(out, r)
			}
			i += size
		}
		return string(out)
	}
	return truncateUTF8(s, maxRunes)
}

// compactOversizedEnvelope builds a Broker-compatible resync_object batch envelope
// preserving "origin" when a payload exceeds PostgreSQL's NOTIFY size limit so peer
// Brokers fan it out to SSE clients instead of silently dropping the event.
func compactOversizedEnvelope(payload []byte) string {
	var meta struct {
		Origin string `json:"origin"`
		Type   string `json:"type"`
		Source string `json:"source"`
		Event  *struct {
			Type   string `json:"type"`
			Source string `json:"source"`
		} `json:"event,omitempty"`
		Events []struct {
			Type   string `json:"type"`
			Source string `json:"source"`
		} `json:"events,omitempty"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		meta.Origin = ""
		meta.Type = ""
		meta.Source = ""
	}
	origType := meta.Type
	source := meta.Source
	if meta.Event != nil {
		if origType == "" {
			origType = meta.Event.Type
		}
		if source == "" {
			source = meta.Event.Source
		}
	}
	if len(meta.Events) > 0 {
		if origType == "" {
			origType = meta.Events[0].Type
		}
		if source == "" {
			source = meta.Events[0].Source
		}
	}
	origin := sanitizeTruncateUTF8(meta.Origin, 128)
	if origin == "" {
		origin = "unknown"
	}
	source = sanitizeTruncateUTF8(source, 128)
	origType = sanitizeTruncateUTF8(origType, 64)
	type resyncData struct {
		OriginalType string `json:"original_type,omitempty"`
		Truncated    bool   `json:"truncated"`
	}
	type resyncEvent struct {
		Type      string     `json:"type"`
		Source    string     `json:"source"`
		Timestamp time.Time  `json:"timestamp"`
		Data      resyncData `json:"data"`
	}
	env := struct {
		Origin string        `json:"origin"`
		Events []resyncEvent `json:"events"`
	}{
		Origin: origin,
		Events: []resyncEvent{{
			Type:      "resync_object",
			Source:    source,
			Timestamp: time.Now().UTC(),
			Data: resyncData{
				OriginalType: origType,
				Truncated:    true,
			},
		}},
	}
	b, err := json.Marshal(env)
	if err != nil {
		return `{"origin":"unknown","events":[{"type":"resync_object","data":{"truncated":true}}]}`
	}
	return string(b)
}

func syntheticResyncEnvelope(origin, reason string) []byte {
	type resyncData struct {
		Reason    string `json:"reason"`
		Truncated bool   `json:"truncated"`
	}
	type resyncEvent struct {
		Type      string     `json:"type"`
		Source    string     `json:"source"`
		Timestamp time.Time  `json:"timestamp"`
		Data      resyncData `json:"data"`
	}
	b, err := json.Marshal(struct {
		Origin string        `json:"origin"`
		Events []resyncEvent `json:"events"`
	}{
		Origin: origin,
		Events: []resyncEvent{{
			Type:      "resync_object",
			Source:    origin,
			Timestamp: time.Now().UTC(),
			Data: resyncData{
				Reason:    reason,
				Truncated: true,
			},
		}},
	})
	if err != nil {
		return []byte(`{"origin":"local_reconnect","events":[{"type":"resync_object","data":{"truncated":true}}]}`)
	}
	return b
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
	everListened := false
	for {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // clean unsubscribe on context cancellation
		}
		err := s.listenOnce(ctx, handler, &backoff, &everListened)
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

func (s *Store) listenOnce(ctx context.Context, handler func(payload []byte), backoff *time.Duration, everListened *bool) error {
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
	isReconnect := *everListened
	*everListened = true
	listenStart := time.Now()

	// Decouple handler execution onto a bounded channel so slow local consumers
	// never stall WaitForNotification and back up PostgreSQL's NOTIFY queue.
	var (
		dispatchCh    chan []byte
		doneCh        chan struct{}
		resyncPending atomic.Bool
	)
	if handler != nil {
		dispatchCh = make(chan []byte, 256)
		doneCh = make(chan struct{})
		go func() {
			defer close(doneCh)
			for payload := range dispatchCh {
				handler(payload)
				if resyncPending.Swap(false) {
					handler(syntheticResyncEnvelope("local_reconnect", "dispatch_overflow"))
				}
			}
			if ctx.Err() == nil && resyncPending.Swap(false) {
				handler(syntheticResyncEnvelope("local_reconnect", "dispatch_overflow"))
			}
		}()
		defer func() {
			close(dispatchCh)
			<-doneCh
		}()
		if isReconnect {
			select {
			case dispatchCh <- syntheticResyncEnvelope("local_reconnect", "listen_reconnect"):
			default:
				resyncPending.Store(true)
			}
		}
	}

	for {
		n, err := rawConn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if time.Since(listenStart) >= maxListenBackoff {
				*backoff = initialListenBackoff
			}
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rawConn.Close(closeCtx)
			cancel()
			return err
		}
		*backoff = initialListenBackoff
		if dispatchCh != nil && n != nil {
			select {
			case dispatchCh <- []byte(n.Payload):
			default:
				s.droppedDispatch.Add(1)
				resyncPending.Store(true)
			}
		}
	}
}
