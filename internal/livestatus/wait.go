// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"strings"
	"time"
)

func waitForLivestatusCondition(ctx context.Context, st QueryStore, q parsedQuery, col *recordCollector, redactViewer bool) error {
	if !q.hasWait || len(q.waitConditions) == 0 {
		return nil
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
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case <-ticker.C:
			if matched, err := check(); err != nil || matched {
				return err
			}
		}
	}
}
