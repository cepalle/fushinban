// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package broker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// ListenAndServeUnix listens on a Unix domain socket implementing the Nagios 4
// Query Handler (\0-terminated) protocol until ctx is cancelled.
func (qh *QueryHandler) ListenAndServeUnix(ctx context.Context, sockPath string) error {
	sockPath = strings.TrimSpace(sockPath)
	if sockPath == "" {
		return errors.New("query handler socket path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o750); err != nil {
		return fmt.Errorf("query handler mkdir: %w", err)
	}
	_ = os.Remove(sockPath)

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", sockPath)
	if err != nil {
		return fmt.Errorf("query handler listen unix %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o660)
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go qh.serveConn(ctx, conn)
	}
}
