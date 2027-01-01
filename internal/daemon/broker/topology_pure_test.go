// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"errors"
	"net/http"
	"testing"

	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestShouldFallbackFromReceiver(t *testing.T) {
	httpErr := func(code int) error { return &rpc.HTTPError{StatusCode: code, Body: http.StatusText(code)} }
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"400 bad request stays direct", httpErr(http.StatusBadRequest), false},
		{"404 not found stays direct", httpErr(http.StatusNotFound), false},
		{"422 unprocessable stays direct", httpErr(http.StatusUnprocessableEntity), false},
		{"421 misdirected falls back", httpErr(http.StatusMisdirectedRequest), true},
		{"409 stale epoch falls back", httpErr(http.StatusConflict), true},
		{"502 bad gateway falls back", httpErr(http.StatusBadGateway), true},
		{"503 unavailable falls back", httpErr(http.StatusServiceUnavailable), true},
		{"transport error falls back", errors.New("connection refused"), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldFallbackFromReceiver(tc.err); got != tc.want {
				t.Fatalf("shouldFallbackFromReceiver(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestClassifyHostRouteFailure(t *testing.T) {
	err421 := &rpc.HTTPError{StatusCode: http.StatusMisdirectedRequest, Body: `{"error":"host not owned"}`}
	err503 := &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable, Body: `{"error":"inactive"}`}
	errNet := errors.New("dial tcp: connection refused")

	t.Run("all active schedulers returned 421 maps to ErrNotFound", func(t *testing.T) {
		got := satellite.ClassifyHostRouteFailure("ghost-host", 2, []error{err421, err421})
		if !errors.Is(got, domain.ErrNotFound) {
			t.Fatalf("got %v, want domain.ErrNotFound", got)
		}
	})

	t.Run("mixed 421 and 503 preserves 503", func(t *testing.T) {
		got := satellite.ClassifyHostRouteFailure("moving-host", 2, []error{err421, err503})
		if errors.Is(got, domain.ErrNotFound) || !rpc.IsHTTPStatus(got, http.StatusServiceUnavailable) {
			t.Fatalf("got %v, want 503 HTTPError", got)
		}
	})

	t.Run("mixed 421 and transport error preserves transport error", func(t *testing.T) {
		got := satellite.ClassifyHostRouteFailure("moving-host", 2, []error{err421, errNet})
		if errors.Is(got, domain.ErrNotFound) || !errors.Is(got, errNet) {
			t.Fatalf("got %v, want %v", got, errNet)
		}
	})

	t.Run("incomplete probe count does not map to ErrNotFound", func(t *testing.T) {
		got := satellite.ClassifyHostRouteFailure("ghost-host", 2, []error{err421})
		if errors.Is(got, domain.ErrNotFound) || !rpc.IsHTTPStatus(got, http.StatusMisdirectedRequest) {
			t.Fatalf("got %v, want 421 HTTPError", got)
		}
	})

	t.Run("zero errors returns nil", func(t *testing.T) {
		if got := satellite.ClassifyHostRouteFailure("ghost-host", 1, nil); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})
}
