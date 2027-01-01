// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"errors"
)

// ErrNoActiveSchedulers is returned by RouteToHost when no active Scheduler targets are configured.
var ErrNoActiveSchedulers = errors.New("no active schedulers available")

// HostRouteTable provides thread-safe host-to-scheduler URL caching for RouteToHost.
type HostRouteTable interface {
	Lookup(hostName string) string
	ActiveURLs() []string
	Evict(hostName, targetURL string)
	Update(hostName, targetURL string)
}

// RouteToHost sends a host-scoped RPC to the cached owning Scheduler for hostName,
// transparently failing over across alternate active Schedulers on retryable routing,
// epoch, gateway, or transport errors. When every active Scheduler responds with HTTP 421
// Misdirected Request, ClassifyHostRouteFailure returns domain.ErrNotFound.
func RouteToHost(
	ctx context.Context,
	table HostRouteTable,
	hostName string,
	evictOnAllRetryable bool,
	send func(ctx context.Context, targetURL string) error,
) error {
	target := ""
	if hostName != "" {
		target = table.Lookup(hostName)
	}
	activeURLs := table.ActiveURLs()
	if target == "" && len(activeURLs) > 0 {
		target = activeURLs[0]
	}
	if target == "" {
		return ErrNoActiveSchedulers
	}

	err := send(ctx, target)
	if err == nil {
		if hostName != "" {
			table.Update(hostName, target)
		}
		return nil
	}
	if !IsRetryableRouteErr(err) || hostName == "" {
		return err
	}
	if evictOnAllRetryable || IsMisdirectedErr(err) {
		table.Evict(hostName, target)
	}

	errs := make([]error, 0, len(activeURLs)+1)
	errs = append(errs, err)
	for _, alt := range activeURLs {
		if alt == target {
			continue
		}
		altErr := send(ctx, alt)
		if altErr == nil {
			table.Update(hostName, alt)
			return nil
		}
		errs = append(errs, altErr)
		if !IsRetryableRouteErr(altErr) {
			return altErr
		}
	}
	return ClassifyHostRouteFailure(hostName, len(activeURLs), errs)
}
