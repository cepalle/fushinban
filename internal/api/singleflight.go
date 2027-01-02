// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"time"

	"golang.org/x/sync/singleflight"
)

// doSingleflight deduplicates concurrent calls sharing key under g with a
// detached singleflightQueryTimeout so one cancelled caller cannot poison
// sibling waiters, while still respecting each caller's own ctx cancellation.
func doSingleflight[T any](ctx context.Context, g *singleflight.Group, key string, fn func(context.Context) (T, error)) (T, error) {
	return doSingleflightWithTimeout(ctx, g, key, singleflightQueryTimeout, fn)
}

// doSingleflightWithTimeout behaves like doSingleflight with a caller-specified timeout
// for long-running analytical reports (such as multi-target SLA compliance).
func doSingleflightWithTimeout[T any](ctx context.Context, g *singleflight.Group, key string, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ch := g.DoChan(key, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		return fn(sfCtx)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			var zero T
			return zero, res.Err
		}
		v, _ := res.Val.(T)
		return v, nil
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}
