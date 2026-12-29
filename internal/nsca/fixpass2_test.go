// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFixPass2_ReplayRollbackOnOnCheckError(t *testing.T) {
	var attempts atomic.Int32
	srv := NewServer(Options{
		Password:   "rb-secret",
		Encryption: EncryptXOR,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, _ Packet) error {
			if attempts.Add(1) == 1 {
				return errors.New("transient downstream error")
			}
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	pkt := Packet{
		HostName:     "retry-host",
		ServiceDesc:  "CPU",
		ReturnCode:   2,
		PluginOutput: "CRIT",
		Timestamp:    time.Now().UTC().Truncate(time.Second),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := Send(ctx, addr, "rb-secret", EncryptXOR, pkt); err != nil {
		t.Fatalf("first Send failed: %v", err)
	}
	waitUntil := time.Now().Add(2 * time.Second)
	for attempts.Load() < 1 && time.Now().Before(waitUntil) {
		time.Sleep(5 * time.Millisecond)
	}
	// Retry identical packet after transient OnCheck failure; must succeed.
	if err := Send(ctx, addr, "rb-secret", EncryptXOR, pkt); err != nil {
		t.Fatalf("retry Send failed: %v", err)
	}
	waitUntil = time.Now().Add(2 * time.Second)
	for srv.Stats().Accepted < 1 && time.Now().Before(waitUntil) {
		time.Sleep(5 * time.Millisecond)
	}
	st := srv.Stats()
	if attempts.Load() != 2 || st.Accepted != 1 || st.Replayed != 0 {
		t.Fatalf("expected rollback allowing retry (attempts=2 accepted=1 replayed=0), got attempts=%d stats=%+v", attempts.Load(), st)
	}
}

func TestFixPass2_CopyNullTerminatedUTF8Safe(t *testing.T) {
	// Boundary cuts right inside multi-byte UTF-8 sequences (2-byte é, 3-byte €, 4-byte emoji).
	input := "a" + "é" + "€" + "😀"
	for bufLen := 2; bufLen <= len(input)+2; bufLen++ {
		dst := make([]byte, bufLen)
		copyNullTerminated(dst, input)
		nul := bytes.IndexByte(dst, 0)
		if nul < 0 {
			t.Fatalf("bufLen=%d: missing NUL terminator", bufLen)
		}
		got := dst[:nul]
		if !utf8.Valid(got) {
			t.Fatalf("bufLen=%d: truncated mid-rune: %x", bufLen, got)
		}
		if !bytes.HasPrefix([]byte(input), got) {
			t.Fatalf("bufLen=%d: got %q is not prefix of %q", bufLen, got, input)
		}
	}
}

func TestFixPass2_SendBatchWithTLSChunksAtMaxPackets(t *testing.T) {
	var received atomic.Int64
	srv := NewServer(Options{
		Password:   "chunk-secret",
		Encryption: EncryptXOR,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, _ Packet) error {
			received.Add(1)
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	total := DefaultMaxPacketsPerConn + 5
	now := time.Now().UTC().Truncate(time.Second)
	batch := make([]Packet, total)
	for i := range total {
		batch[i] = Packet{
			HostName:     "chunk-host",
			ServiceDesc:  "SVC",
			ReturnCode:   i % 4,
			PluginOutput: "msg-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String(),
			Timestamp:    now,
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := SendBatchWithTLS(ctx, addr, "chunk-secret", EncryptXOR, nil, batch); err != nil {
		t.Fatalf("SendBatchWithTLS failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for received.Load() < int64(total) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	st := srv.Stats()
	if received.Load() != int64(total) || st.TotalConnections < 2 {
		t.Fatalf("expected %d packets across >=2 connections, got received=%d stats=%+v", total, received.Load(), st)
	}
}
