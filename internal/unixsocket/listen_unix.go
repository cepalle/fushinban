// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

// Package unixsocket opens the Unix domain sockets that local tools connect to.
package unixsocket

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// Listen opens a socket that the owner and the group can use. It replaces the socket a previous
// run left at path, but refuses to delete anything else. Closing the listener removes the socket.
func Listen(ctx context.Context, path string) (net.Listener, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("the path of the unix socket is empty")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("unix socket %q: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("unix socket: %w", err)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%q exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove the socket of a previous run: %w", err)
		}
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil { // #nosec G302 -- the group may connect, as with Nagios
		_ = ln.Close()
		return nil, fmt.Errorf("unix socket: %w", err)
	}
	return ln, nil
}
