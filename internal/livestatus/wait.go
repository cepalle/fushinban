// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"net/http"
	"strings"
	"time"
)

const (
	waitInitialInterval = 250 * time.Millisecond
	waitMaxInterval     = 500 * time.Millisecond
	maxWaitPolls        = 60
	maxConcurrentWaits  = 64
)

var waitSem = make(chan struct{}, maxConcurrentWaits)

func waitForLivestatusCondition(ctx context.Context, st QueryStore, q parsedQuery, col *recordCollector, redactViewer bool) error {
	if !q.hasWait || len(q.waitConditions) == 0 {
		return nil
	}
	select {
	case waitSem <- struct{}{}:
		defer func() { <-waitSem }()
	default:
		return &QueryError{Code: http.StatusTooManyRequests, Message: "too many concurrent Livestatus Wait queries"}
	}
	cond := compoundFilter{op: "and", nodes: q.waitConditions}
	hostName, svcDesc, hasSvc := strings.Cut(q.waitObject, ";")
	hostName = strings.TrimSpace(hostName)
	svcDesc = strings.TrimSpace(svcDesc)
	if hostName == "" {
		return nil
	}
	check := func() (bool, error) {
		if hasSvc && svcDesc != "" {
			if !col.scope.AllowsService(hostName, svcDesc) {
				return true, nil // do not leak existence/timing of hidden objects
			}
			s, err := st.GetService(ctx, hostName, svcDesc)
			if err != nil {
				return false, err
			}
			if s == nil {
				return false, nil
			}
			rec := serviceRecord(*s, false)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			return cond.match(rec), nil
		}
		if !col.scope.AllowsHost(hostName) {
			return true, nil
		}
		h, err := st.GetHost(ctx, hostName)
		if err != nil {
			return false, err
		}
		if h == nil {
			return false, nil
		}
		rec := hostRecord(*h, false)
		if redactViewer {
			redactRecordSecrets(rec)
		}
		return cond.match(rec), nil
	}

	if matched, err := check(); err != nil || matched {
		return err
	}
	timeout := defaultWaitTimeout
	if q.hasWaitTimeout {
		timeout = q.waitTimeout
	}
	if timeout <= 0 {
		return nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	// Backoff 250ms -> 250ms -> 500ms (aligned on 500ms boundaries, capped at maxWaitPolls)
	// to prevent 100ms DB polling DoS while preserving sub-second responsiveness.
	pollDelay := waitInitialInterval
	pollTimer := time.NewTimer(pollDelay)
	defer pollTimer.Stop()
	for polls := 0; polls < maxWaitPolls; polls++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case <-pollTimer.C:
			if matched, err := check(); err != nil || matched {
				return err
			}
			if polls >= 1 {
				pollDelay = waitMaxInterval
			}
			pollTimer.Reset(pollDelay)
		}
	}
	return nil
}
