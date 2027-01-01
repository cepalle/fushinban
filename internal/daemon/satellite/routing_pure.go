// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

// IsMisdirectedErr reports whether err is an HTTP 421 Misdirected Request response,
// meaning the contacted Scheduler does not own the target host.
func IsMisdirectedErr(err error) bool {
	return rpc.IsHTTPStatus(err, http.StatusMisdirectedRequest)
}

// IsRetryableRouteErr reports whether a Scheduler routing error should trigger probing
// alternate active Schedulers. Transport errors (code == 0, excluding context.Canceled),
// HTTP 421 (wrong owner), 409 (stale epoch), 502, 503, and 504 are all retryable.
func IsRetryableRouteErr(err error) bool {
	if err == nil {
		return false
	}
	code := rpc.HTTPStatusCode(err)
	if code == 0 {
		return !errors.Is(err, context.Canceled)
	}
	return code == http.StatusMisdirectedRequest ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusConflict ||
		code == http.StatusBadGateway ||
		code == http.StatusGatewayTimeout
}

// ClassifyHostRouteFailure examines errors collected after probing active Schedulers for
// hostName. When every active Scheduler affirmatively responded with HTTP 421 Misdirected
// Request (no transport, 5xx, or 409 failures), hostName is not owned by any active
// Scheduler and is reported as domain.ErrNotFound. Otherwise transient errors take
// precedence over 421s so callers know a Scheduler was temporarily unreachable.
func ClassifyHostRouteFailure(hostName string, activeCount int, errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	var lastTransient error
	allMisdirected := activeCount > 0 && len(errs) >= activeCount
	for _, err := range errs {
		if !IsMisdirectedErr(err) {
			allMisdirected = false
			if IsTransientSubmitError(err) || rpc.HTTPStatusCode(err) == http.StatusConflict {
				lastTransient = err
			}
		}
	}
	if allMisdirected {
		return fmt.Errorf("%w: unknown host %q", domain.ErrNotFound, hostName)
	}
	if lastTransient != nil {
		return lastTransient
	}
	return errs[len(errs)-1]
}
