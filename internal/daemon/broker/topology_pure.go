// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"net/http"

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
