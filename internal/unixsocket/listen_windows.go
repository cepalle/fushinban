// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

// Package unixsocket opens the Unix domain sockets that local tools connect to.
package unixsocket

import (
	"context"
	"errors"
	"net"
)

// Listen always fails: the tools that use these sockets do not exist on Windows.
func Listen(context.Context, string) (net.Listener, error) {
	return nil, errors.New("unix sockets are not supported on Windows")
}
