// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"fmt"
	"net/http"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

// shouldFallbackFromReceiver reports whether a Receiver SubmitPassive error should be
// retried against the owning Scheduler directly. Permanent client validation/not-found
// errors (400, 404, 422) from a healthy Receiver are returned directly without a
// redundant Scheduler fallback; routing/transient/gateway errors fall back.
func shouldFallbackFromReceiver(err error) bool {
	if err == nil {
		return false
	}
	switch rpc.HTTPStatusCode(err) {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
		return false
	default:
		return true
	}
}

// classifyHostRouteFailure examines the errors collected after probing every active
// Scheduler for hostName. When every active Scheduler affirmatively responded with HTTP
// 421 Misdirected Request (no transient, 5xx, 409, or transport errors), hostName is not
// owned by any active Scheduler in the cluster and is reported as domain.ErrNotFound.
func classifyHostRouteFailure(hostName string, activeCount int, errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	lastErr := errs[len(errs)-1]
	if activeCount > 0 && len(errs) >= activeCount {
		allMisdirected := true
		for _, err := range errs {
			if !rpc.IsHTTPStatus(err, http.StatusMisdirectedRequest) {
				allMisdirected = false
				break
			}
		}
		if allMisdirected {
			return fmt.Errorf("%w: unknown host %q", domain.ErrNotFound, hostName)
		}
	}
	return lastErr
}
