// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// OutboxOwnerLostReason is recorded on alerts whose Scheduler disappeared before it
// reported whether they were sent.
const OutboxOwnerLostReason = "the scheduler that sent this alert stopped before confirming it"

const defaultOutboxMaxAttempts = 5

// MaxTakeoverPending bounds the pending alerts returned by TakeOverAlerts. The others are found
// by LoadPendingOutboxForHosts.
const MaxTakeoverPending = 1000

// NormalizeOutboxEntry validates e and fills the defaults every implementation shares.
func NormalizeOutboxEntry(e *OutboxEntry, now time.Time) error {
	if strings.TrimSpace(e.ID) == "" || strings.TrimSpace(e.IdempotencyKey) == "" || strings.TrimSpace(e.SchedulerName) == "" {
		return ErrValidation
	}
	if e.MaxAttempts <= 0 {
		e.MaxAttempts = defaultOutboxMaxAttempts
	}
	if e.Status == "" {
		e.Status = domain.OutboxPending
	}
	for _, ts := range []*time.Time{&e.NextAttemptAt, &e.CreatedAt, &e.UpdatedAt} {
		if ts.IsZero() {
			*ts = now
		}
	}
	return nil
}
