// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"net/http"
	"slices"

	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/rpc"
)

// Pure functional decision helpers for Poller spooling and replay error classification.
// None of these functions perform I/O, acquire locks, read clocks, use randomness, or log.

type replaySubmitAction uint8

const (
	replayDone replaySubmitAction = iota
	replayBisect
	replayQuarantine
	replayRetry
)

func isSpoolableSubmitError(err error) bool {
	if err == nil {
		return false
	}
	if satellite.IsTransientSubmitError(err) {
		return true
	}
	return rpc.IsHTTPStatus(err, http.StatusConflict)
}

func isPermanentSpooledError(err error) bool {
	switch rpc.HTTPStatusCode(err) {
	case http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// resolveReplayTargets picks the Scheduler URL(s) to replay a spooled batch to.
// When origSchedURL is still among activeTargets (or no active targets are known),
// the batch replays directly to origSchedURL. Otherwise the original Scheduler was
// replaced and the batch fans out across a clone of activeTargets so the new owner
// retains its hosts' results.
func resolveReplayTargets(origSchedURL string, activeTargets []string) []string {
	if len(activeTargets) > 0 && !slices.Contains(activeTargets, origSchedURL) {
		return slices.Clone(activeTargets)
	}
	if origSchedURL == "" {
		return nil
	}
	return []string{origSchedURL}
}

// classifyReplaySubmitError maps a spooled batch submit outcome and batch size to the
// next replay action: done, bisect (HTTP 413 with >1 item), quarantine (single-item 413
// or permanent 4xx), or retry (transient/5xx/409/network failure).
func classifyReplaySubmitError(err error, batchLen int) replaySubmitAction {
	if err == nil {
		return replayDone
	}
	if rpc.IsHTTPStatus(err, http.StatusRequestEntityTooLarge) {
		if batchLen > 1 {
			return replayBisect
		}
		return replayQuarantine
	}
	if isPermanentSpooledError(err) {
		return replayQuarantine
	}
	return replayRetry
}
