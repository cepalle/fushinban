// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/extcmd"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/textenc"
)

// routingSnapshot is a fully immutable point-in-time view of Scheduler routing.
// Once published via atomic.Pointer.Store, none of its maps or slices are ever
// mutated; rare runtime overrides/evictions publish a new copy-on-write snapshot.
type routingSnapshot struct {
	hostRoutes    map[string]string // immutable base routes from PushConfig (shared without copying)
	overrides     map[string]string // immutable COW overlay: host -> schedURL ("" means evicted)
	activeScheds  []string          // immutable active scheduler base URLs
	schedEpochs   map[string]int64  // immutable scheduler URL -> highest SchedulerEpoch
	fallbackSched string
}

// buildRoutingSnapshot constructs an immutable routingSnapshot from the active
// scheduler endpoints and base host-to-scheduler route map. hostRoutes is
// retained by reference without copying so large PushConfig tables avoid
// redundant allocations.
func buildRoutingSnapshot(schedulers []rpc.PeerEndpoint, hostRoutes map[string]string) *routingSnapshot {
	seen := make(map[string]struct{}, len(schedulers))
	activeURLs := make([]string, 0, len(schedulers))
	schedEpochs := make(map[string]int64, len(schedulers))
	for _, s := range schedulers {
		if !s.Active {
			continue
		}
		u := s.BaseURL()
		if u == "" {
			continue
		}
		if s.SchedulerEpoch > schedEpochs[u] {
			schedEpochs[u] = s.SchedulerEpoch
		}
		if _, ok := seen[u]; !ok {
			seen[u] = struct{}{}
			activeURLs = append(activeURLs, u)
		}
	}
	snap := &routingSnapshot{
		hostRoutes:   hostRoutes,
		activeScheds: activeURLs,
		schedEpochs:  schedEpochs,
	}
	if len(activeURLs) > 0 {
		snap.fallbackSched = activeURLs[0]
	}
	return snap
}

// resolveHostRoute resolves the owning Scheduler URL for hostName from an
// immutable routingSnapshot, honoring COW overrides/evictions and falling back
// to fallbackSched when no specific route applies.
func resolveHostRoute(snap *routingSnapshot, hostName string) (string, error) {
	if snap != nil {
		if u, ok := snap.overrides[hostName]; ok {
			if u != "" {
				return u, nil
			}
			if snap.fallbackSched != "" {
				return snap.fallbackSched, nil
			}
			return "", fmt.Errorf("no active scheduler available for host %q", hostName)
		}
		if u := snap.hostRoutes[hostName]; u != "" {
			return u, nil
		}
		if snap.fallbackSched != "" {
			return snap.fallbackSched, nil
		}
	}
	return "", fmt.Errorf("no active scheduler available for host %q", hostName)
}

// withRouteOverride returns a new immutable routingSnapshot with hostName
// overridden to schedURL, sharing the immutable hostRoutes, activeScheds, and
// schedEpochs fields. It returns (snap, false) when no change is needed.
func withRouteOverride(snap *routingSnapshot, hostName, schedURL string) (*routingSnapshot, bool) {
	if snap == nil || hostName == "" || schedURL == "" {
		return snap, false
	}
	if cur, ok := snap.overrides[hostName]; ok {
		if cur == schedURL {
			return snap, false
		}
	} else if snap.hostRoutes[hostName] == schedURL {
		return snap, false
	}

	nextOverrides := maps.Clone(snap.overrides)
	if snap.hostRoutes[hostName] == schedURL {
		delete(nextOverrides, hostName)
		if len(nextOverrides) == 0 {
			nextOverrides = nil
		}
	} else {
		if nextOverrides == nil {
			nextOverrides = make(map[string]string, 1)
		}
		nextOverrides[hostName] = schedURL
	}

	return &routingSnapshot{
		hostRoutes:    snap.hostRoutes,
		overrides:     nextOverrides,
		activeScheds:  snap.activeScheds,
		schedEpochs:   snap.schedEpochs,
		fallbackSched: snap.fallbackSched,
	}, true
}

// withoutRouteOverride returns a new immutable routingSnapshot with hostName
// evicted if it currently maps to staleURL (or unconditionally when staleURL is
// empty). It returns (snap, false) when no change is needed.
func withoutRouteOverride(snap *routingSnapshot, hostName, staleURL string) (*routingSnapshot, bool) {
	if snap == nil || hostName == "" {
		return snap, false
	}
	var cur string
	if ov, ok := snap.overrides[hostName]; ok {
		cur = ov
	} else {
		cur = snap.hostRoutes[hostName]
	}
	if cur == "" || (staleURL != "" && cur != staleURL) {
		return snap, false
	}

	nextOverrides := maps.Clone(snap.overrides)
	if snap.hostRoutes[hostName] != "" {
		if nextOverrides == nil {
			nextOverrides = make(map[string]string, 1)
		}
		nextOverrides[hostName] = ""
	} else {
		delete(nextOverrides, hostName)
		if len(nextOverrides) == 0 {
			nextOverrides = nil
		}
	}

	return &routingSnapshot{
		hostRoutes:    snap.hostRoutes,
		overrides:     nextOverrides,
		activeScheds:  snap.activeScheds,
		schedEpochs:   snap.schedEpochs,
		fallbackSched: snap.fallbackSched,
	}, true
}

// commandDisposition classifies the handling outcome for a forwarded command.
type commandDisposition uint8

const (
	dispositionOK commandDisposition = iota
	dispositionDeadLetter
	dispositionRetry
)

func trimCommandLine(line string, stripBOM bool) (string, bool) {
	if stripBOM {
		line = strings.TrimPrefix(line, "\uFEFF")
	}
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", false
	}
	return line, true
}

func normalizeCommandLine(raw []byte, stripBOM bool) (string, bool) {
	return trimCommandLine(textenc.DecodeBytes(raw), stripBOM)
}

func parseCommandLine(raw []byte, stripBOM bool, source string) (line string, cmd domain.ExternalCommand, skip bool, err error) {
	line, ok := normalizeCommandLine(raw, stripBOM)
	if !ok {
		return "", domain.ExternalCommand{}, true, nil
	}
	cmd, err = extcmd.ParseExternalCommand(line, source)
	return line, cmd, false, err
}

func classifyCommandError(err error) commandDisposition {
	if err == nil {
		return dispositionOK
	}
	if isPermanentClientErr(err) {
		return dispositionDeadLetter
	}
	return dispositionRetry
}

func isPermanentClientErr(err error) bool {
	switch rpc.HTTPStatusCode(err) {
	case http.StatusBadRequest,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

func isMisdirectedErr(err error) bool {
	return rpc.IsHTTPStatus(err, http.StatusMisdirectedRequest)
}

func isRetryableRouteErr(err error) bool {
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

func isTransientRouteErr(err error) bool {
	if err == nil {
		return false
	}
	code := rpc.HTTPStatusCode(err)
	return code == 0 || code >= http.StatusInternalServerError ||
		code == http.StatusRequestTimeout || code == http.StatusTooManyRequests
}

func isInvalidStatusErr(err error) bool {
	return rpc.IsHTTPStatus(err, http.StatusBadRequest) ||
		rpc.IsHTTPStatus(err, http.StatusUnprocessableEntity)
}

// receiverRPCErrorStatus maps errors returned by SubmitPassive / ForwardCommand to an
// appropriate HTTP status code on the Receiver RPC server so downstream client/routing
// statuses (400, 404, 409, 421, 422, 503) are preserved instead of masked as 502.
func receiverRPCErrorStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	switch {
	case errors.Is(err, domain.ErrProcessFileSource), errors.Is(err, domain.ErrValidation):
		return http.StatusBadRequest
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, domain.ErrConflict):
		return http.StatusConflict
	}
	switch code := rpc.HTTPStatusCode(err); code {
	case http.StatusBadRequest,
		http.StatusNotFound,
		http.StatusConflict,
		http.StatusMisdirectedRequest,
		http.StatusUnprocessableEntity,
		http.StatusServiceUnavailable:
		return code
	default:
		return http.StatusBadGateway
	}
}

func validatePassiveCheck(req rpc.PassiveCheckRequest) error {
	if strings.TrimSpace(req.HostName) == "" {
		return errors.New("host_name is required")
	}
	if req.ExitCode < 0 || req.ExitCode > 3 {
		return fmt.Errorf("exit_code %d out of range [0..3]", req.ExitCode)
	}
	return nil
}
