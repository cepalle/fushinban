//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"errors"
)

// ListenAndServeUnix is unsupported on Windows; use ListenAndServe TCP instead.
func (s *TCPServer) ListenAndServeUnix(_ context.Context, _ string) error {
	return errors.New("livestatus unix domain sockets are not supported on Windows")
}
