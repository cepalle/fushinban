// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/cepalle/fushinban/internal/rpc"
)

func TestIsSpoolableSubmitError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{name: "network/transport error", err: errors.New("dial tcp: refused"), want: true},
		{name: "408 timeout", err: &rpc.HTTPError{StatusCode: http.StatusRequestTimeout}, want: true},
		{name: "409 conflict (epoch/failover transition)", err: &rpc.HTTPError{StatusCode: http.StatusConflict}, want: true},
		{name: "429 too many requests", err: &rpc.HTTPError{StatusCode: http.StatusTooManyRequests}, want: true},
		{name: "503 service unavailable", err: &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable}, want: true},
		{name: "400 bad request", err: &rpc.HTTPError{StatusCode: http.StatusBadRequest}, want: false},
		{name: "401 unauthorized", err: &rpc.HTTPError{StatusCode: http.StatusUnauthorized}, want: false},
		{name: "403 forbidden", err: &rpc.HTTPError{StatusCode: http.StatusForbidden}, want: false},
		{name: "404 not found", err: &rpc.HTTPError{StatusCode: http.StatusNotFound}, want: false},
		{name: "413 too large", err: &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge}, want: false},
		{name: "422 unprocessable entity", err: &rpc.HTTPError{StatusCode: http.StatusUnprocessableEntity}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSpoolableSubmitError(tc.err); got != tc.want {
				t.Fatalf("isSpoolableSubmitError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsPermanentSpooledError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{name: "transport error", err: errors.New("eof"), want: false},
		{name: "400 bad request", err: &rpc.HTTPError{StatusCode: http.StatusBadRequest}, want: true},
		{name: "401 unauthorized", err: &rpc.HTTPError{StatusCode: http.StatusUnauthorized}, want: true},
		{name: "403 forbidden", err: &rpc.HTTPError{StatusCode: http.StatusForbidden}, want: true},
		{name: "404 not found", err: &rpc.HTTPError{StatusCode: http.StatusNotFound}, want: true},
		{name: "422 unprocessable entity", err: &rpc.HTTPError{StatusCode: http.StatusUnprocessableEntity}, want: true},
		{name: "409 conflict is retryable", err: &rpc.HTTPError{StatusCode: http.StatusConflict}, want: false},
		{name: "413 handled separately", err: &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge}, want: false},
		{name: "429 too many requests", err: &rpc.HTTPError{StatusCode: http.StatusTooManyRequests}, want: false},
		{name: "500 internal error", err: &rpc.HTTPError{StatusCode: http.StatusInternalServerError}, want: false},
		{name: "503 unavailable", err: &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPermanentSpooledError(tc.err); got != tc.want {
				t.Fatalf("isPermanentSpooledError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestResolveReplayTargets(t *testing.T) {
	tests := []struct {
		name          string
		origSchedURL  string
		activeTargets []string
		want          []string
	}{
		{
			name:          "original scheduler still active keeps single target",
			origSchedURL:  "http://sched-1:7768",
			activeTargets: []string{"http://sched-1:7768", "http://sched-2:7768"},
			want:          []string{"http://sched-1:7768"},
		},
		{
			name:          "replaced scheduler fans out to all active schedulers",
			origSchedURL:  "http://sched-dead:7768",
			activeTargets: []string{"http://sched-2:7768", "http://sched-3:7768"},
			want:          []string{"http://sched-2:7768", "http://sched-3:7768"},
		},
		{
			name:          "no active targets known falls back to original scheduler",
			origSchedURL:  "http://sched-1:7768",
			activeTargets: nil,
			want:          []string{"http://sched-1:7768"},
		},
		{
			name:          "empty original scheduler with active targets fans out to active",
			origSchedURL:  "",
			activeTargets: []string{"http://sched-2:7768"},
			want:          []string{"http://sched-2:7768"},
		},
		{
			name:          "empty original and empty active returns nil",
			origSchedURL:  "",
			activeTargets: nil,
			want:          nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			activeCopy := slices.Clone(tc.activeTargets)
			got := resolveReplayTargets(tc.origSchedURL, tc.activeTargets)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("resolveReplayTargets = %v, want %v", got, tc.want)
			}
			// Mutating returned slice must not mutate caller's activeTargets.
			if len(got) > 0 {
				got[0] = "mutated"
			}
			if !slices.Equal(tc.activeTargets, activeCopy) {
				t.Fatalf("activeTargets mutated through returned slice")
			}
		})
	}
}

func TestClassifyReplaySubmitError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		batchLen int
		want     replaySubmitAction
	}{
		{
			name:     "nil error is done",
			err:      nil,
			batchLen: 4,
			want:     replayDone,
		},
		{
			name:     "413 with multiple items bisects",
			err:      &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge},
			batchLen: 2,
			want:     replayBisect,
		},
		{
			name:     "413 with single item quarantines",
			err:      &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge},
			batchLen: 1,
			want:     replayQuarantine,
		},
		{
			name:     "413 with zero batchLen quarantines safely",
			err:      &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge},
			batchLen: 0,
			want:     replayQuarantine,
		},
		{
			name:     "400 bad request quarantines",
			err:      &rpc.HTTPError{StatusCode: http.StatusBadRequest},
			batchLen: 5,
			want:     replayQuarantine,
		},
		{
			name:     "401 unauthorized quarantines",
			err:      &rpc.HTTPError{StatusCode: http.StatusUnauthorized},
			batchLen: 3,
			want:     replayQuarantine,
		},
		{
			name:     "403 forbidden quarantines",
			err:      &rpc.HTTPError{StatusCode: http.StatusForbidden},
			batchLen: 3,
			want:     replayQuarantine,
		},
		{
			name:     "404 not found quarantines",
			err:      &rpc.HTTPError{StatusCode: http.StatusNotFound},
			batchLen: 3,
			want:     replayQuarantine,
		},
		{
			name:     "422 unprocessable entity quarantines",
			err:      &rpc.HTTPError{StatusCode: http.StatusUnprocessableEntity},
			batchLen: 3,
			want:     replayQuarantine,
		},
		{
			name:     "409 conflict retries",
			err:      &rpc.HTTPError{StatusCode: http.StatusConflict},
			batchLen: 3,
			want:     replayRetry,
		},
		{
			name:     "503 unavailable retries",
			err:      &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable},
			batchLen: 3,
			want:     replayRetry,
		},
		{
			name:     "network error retries",
			err:      errors.New("i/o timeout"),
			batchLen: 3,
			want:     replayRetry,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyReplaySubmitError(tc.err, tc.batchLen); got != tc.want {
				t.Fatalf("classifyReplaySubmitError(%v, %d) = %v, want %v", tc.err, tc.batchLen, got, tc.want)
			}
		})
	}
}
