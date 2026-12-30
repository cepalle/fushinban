// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package broker

import (
	"context"
	"errors"
)

// ListenAndServeUnix is unsupported on Windows builds; use Dispatch() in tests
// or run on Linux/Unix for the nagios.qh Unix domain socket listener.
func (qh *QueryHandler) ListenAndServeUnix(_ context.Context, _ string) error {
	return errors.New("nagios.qh Unix domain socket query handler is not supported on Windows")
}
