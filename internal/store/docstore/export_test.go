// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// LastStateChangesBoundedForTest exposes lastStateChangesBounded to external
// docstore_test integration tests so tight row-budget fallbacks and truncation
// errors can be exercised against real SQLite/Bolt/Mongo engines.
func (s *Store) LastStateChangesBoundedForTest(
	ctx context.Context,
	f store.HistoryFilter,
	before time.Time,
	lookback time.Duration,
	maxTableRows, maxHostRows int,
) ([]domain.StateHistoryEntry, error) {
	return s.lastStateChangesBounded(ctx, f, before, lookback, maxTableRows, maxHostRows)
}
