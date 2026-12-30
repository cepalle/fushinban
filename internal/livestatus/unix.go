//go:build !windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// ListenAndServeUnix opens a POSIX Unix domain socket listener at socketPath
// (removing any stale socket file first) and serves MK-Livestatus until ctx is canceled.
func (s *TCPServer) ListenAndServeUnix(ctx context.Context, socketPath string) error {
	if socketPath == "" {
		return fmt.Errorf("livestatus unix socket path is required")
	}
	absPath, err := filepath.Abs(socketPath)
	if err != nil {
		return fmt.Errorf("livestatus unix socket path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o750); err != nil {
		return fmt.Errorf("livestatus unix socket dir: %w", err)
	}
	if info, statErr := os.Lstat(absPath); statErr == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("livestatus unix path %q exists and is not a socket", absPath)
		}
		if rmErr := os.Remove(absPath); rmErr != nil {
			return fmt.Errorf("remove stale livestatus socket %q: %w", absPath, rmErr)
		}
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "unix", absPath)
	if err != nil {
		return fmt.Errorf("listen unix %q: %w", absPath, err)
	}
	_ = os.Chmod(absPath, 0o660)
	defer func() { _ = os.Remove(absPath) }()
	return s.Serve(ctx, ln)
}
