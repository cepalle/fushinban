// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"crypto/rand"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type maintenanceDoc struct {
	LastRunAt      time.Time `json:"last_run_at"`
	LastRollupHour time.Time `json:"last_rollup_hour"`
	Pruned         int64     `json:"pruned"`
	RolledUp       int64     `json:"rolled_up"`
}

const (
	keptRevisions     = 5
	retentionLeaseKey = "docstore:retention"
	retentionLeaseTTL = 5 * time.Minute
)

// RunRetentionMaintenance implements store.MaintenanceStore. It coordinates cluster-wide via a
// distributed lease so concurrent HA Brokers never stomp rollups, deletes, or metaMaintenance.
// It works in many short transactions: monitoring goes on in between, and a run that is cut short
// is finished by the next one.
func (s *Store) RunRetentionMaintenance(ctx context.Context, policy store.RetentionPolicy) (domain.RetentionStats, error) {
	holder := s.bus.sender + ":" + rand.Text()
	if _, held, err := s.AcquireOrRenewLease(ctx, retentionLeaseKey, holder, retentionLeaseTTL); err != nil {
		return domain.RetentionStats{}, err
	} else if !held {
		return s.GetRetentionStats(ctx)
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = s.ReleaseLease(relCtx, retentionLeaseKey, holder) //nolint:errcheck // best-effort release on defer
	}()
	renew := func() (bool, error) {
		_, held, err := s.AcquireOrRenewLease(ctx, retentionLeaseKey, holder, retentionLeaseTTL)
		return held, err
	}

	policy = store.NormalizeRetentionPolicy(policy)
	now, err := s.databaseTime(ctx)
	if err != nil {
		return domain.RetentionStats{}, err
	}
	daysAgo := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	history, notifications, hourly := daysAgo(policy.HistoryDays), daysAgo(policy.NotificationDays), daysAgo(policy.HourlyRollupDays)
	perfdata, currentHour := daysAgo(policy.PerfdataDays), now.Truncate(time.Hour)

	last, _, err := readJSON[maintenanceDoc](ctx, s.eng, metaTable, metaMaintenance)
	if err != nil {
		return domain.RetentionStats{}, err
	}
	rollFrom, settled := hourly.Truncate(time.Hour), perfdata.Truncate(time.Hour).Add(time.Hour)
	if policy.BackfillRollups {
		settled = rollFrom
	} else if from := last.LastRollupHour.Add(-time.Hour); from.After(rollFrom) {
		rollFrom = from
	}
	rolledUp, err := s.rollUp(ctx, rollFrom, currentHour, settled)
	if err != nil {
		return domain.RetentionStats{}, err
	}

	var pruned int64
	for _, step := range []func() (int64, error){
		func() (int64, error) { return s.dropHours(ctx, perfdataTable, perfdata) },
		func() (int64, error) { return s.dropHours(ctx, hourlyTable, hourly.Add(time.Hour-1)) },
		func() (int64, error) { return s.pruneMetrics(ctx, hourly) },
		func() (int64, error) { return s.dropBefore(ctx, historyTable, history) },
		func() (int64, error) { return s.dropBefore(ctx, notificationTable, notifications) },
		func() (int64, error) { return s.dropBefore(ctx, auditTable, daysAgo(policy.AuditDays)) },
		func() (int64, error) { return s.pruneAlerts(ctx, notifications) },
		func() (int64, error) {
			return pruneDocs(ctx, s, oidcTable, func(st store.OIDCState) bool { return st.ExpiresAt.Before(now) })
		},
		func() (int64, error) {
			return pruneDocs(ctx, s, ticketTable, func(t store.SSETicket) bool { return t.ExpiresAt.Before(now) })
		},
		func() (int64, error) {
			return pruneDocs(ctx, s, discoverTable, func(r domain.DiscoveryRun) bool { return r.StartedAt.Before(history) })
		},
		func() (int64, error) { return s.pruneSnapshots(ctx, history) },
		func() (int64, error) { return s.pruneRevisions(ctx, history) },
		func() (int64, error) { return s.pruneState(ctx, policy) },
	} {
		if held, rerr := renew(); rerr != nil {
			return domain.RetentionStats{}, rerr
		} else if !held {
			return s.GetRetentionStats(ctx)
		}
		n, err := step()
		pruned += n
		if err != nil {
			return domain.RetentionStats{}, err
		}
	}
	if held, rerr := renew(); rerr != nil {
		return domain.RetentionStats{}, rerr
	} else if !held {
		return s.GetRetentionStats(ctx)
	}
	err = s.update(ctx, "", func(u *unit) error {
		finishedAt, err := u.Now(ctx)
		if err != nil {
			return err
		}
		return putJSON(u, metaTable, metaMaintenance, "", maintenanceDoc{finishedAt, currentHour, pruned, rolledUp})
	})
	if err != nil {
		return domain.RetentionStats{}, err
	}
	return s.GetRetentionStats(ctx)
}

// pruneState deletes the operations, accounts and dictionaries that the mirror finds out of date.
func (s *Store) pruneState(ctx context.Context, policy store.RetentionPolicy) (pruned int64, err error) {
	err = s.apply(ctx, func(m *memory.Store) error {
		stats, err := m.RunRetentionMaintenance(ctx, policy)
		pruned = stats.PrunedLastRun
		return err
	})
	return pruned, err
}

// drop deletes a range, a batch at a time.
func (s *Store) drop(ctx context.Context, t Table, r Range) (dropped int64, err error) {
	r.Limit = pruneBatch
	for {
		var n int64
		err := s.eng.Update(ctx, func(tx Tx) (err error) {
			n, err = tx.DeleteRange(ctx, t, r)
			return err
		})
		if err != nil {
			return dropped, err
		}
		if dropped += n; n < pruneBatch {
			return dropped, nil
		}
	}
}

// dropBefore deletes the entries of a log that are older than cutoff.
func (s *Store) dropBefore(ctx context.Context, t Table, cutoff time.Time) (int64, error) {
	return s.drop(ctx, t, Range{
		From: logKey(store.HistoryCursor{OccurredAt: minKeyTime}), To: logKey(store.HistoryCursor{OccurredAt: cutoff}),
	})
}

// dropHours deletes the groups of the hours that were over at cutoff.
func (s *Store) dropHours(ctx context.Context, t Table, cutoff time.Time) (dropped int64, err error) {
	for {
		group, err := s.eng.FirstGroup(ctx, t, "")
		if err != nil || group == "" || group >= hourKey(cutoff) {
			return dropped, err
		}
		n, err := s.drop(ctx, t, Range{Group: group})
		dropped += n
		if err != nil {
			return dropped, err
		}
	}
}

func (s *Store) pruneMetrics(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := s.dropHours(ctx, metricTable, cutoff)
	if n > 0 {
		s.perf.forget()
	}
	return n, err
}

// removeKeys deletes documents, a batch at a time.
func (s *Store) removeKeys(ctx context.Context, t Table, keys []string) error {
	for batch := range slices.Chunk(keys, pruneBatch) {
		if err := s.eng.Update(ctx, func(tx Tx) error { return tx.Delete(ctx, t, batch) }); err != nil {
			return err
		}
	}
	return nil
}

// pruneDocs deletes the documents of a small table that expired selects.
func pruneDocs[T any](ctx context.Context, s *Store, t Table, expired func(T) bool) (int64, error) {
	var keys []string
	err := each(ctx, s.eng, t, Range{}, func(d Doc) (bool, error) {
		v, err := decode[T](t, d.Body)
		if err == nil && expired(v) {
			keys = append(keys, d.Key)
		}
		return true, err
	})
	if err != nil {
		return 0, err
	}
	return int64(len(keys)), s.removeKeys(ctx, t, keys)
}

// pruneSnapshots keeps the latest configuration, however old it is.
func (s *Store) pruneSnapshots(ctx context.Context, cutoff time.Time) (int64, error) {
	latest, err := s.LatestConfigSnapshot(ctx)
	if isNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return pruneDocs(ctx, s, snapshotTable, func(snap domain.ConfigSnapshot) bool {
		return snap.ID < latest.ID && snap.LoadedAt.Before(cutoff)
	})
}

// pruneRevisions keeps the latest revisions of each file, however old they are.
func (s *Store) pruneRevisions(ctx context.Context, cutoff time.Time) (int64, error) {
	byPath := make(map[string][]domain.ConfigRevision)
	err := each(ctx, s.eng, revisionTable, Range{}, func(d Doc) (bool, error) {
		rev, err := decode[domain.ConfigRevision](revisionTable, d.Body)
		// The files themselves are not needed, and may be large.
		byPath[rev.Path] = append(byPath[rev.Path], domain.ConfigRevision{ID: rev.ID, CreatedAt: rev.CreatedAt})
		return true, err
	})
	if err != nil {
		return 0, err
	}
	var keys []string
	for _, revisions := range byPath {
		slices.SortFunc(revisions, latestRevisionFirst)
		for _, rev := range revisions[min(keptRevisions, len(revisions)):] {
			if rev.CreatedAt.Before(cutoff) {
				keys = append(keys, idKey(rev.ID))
			}
		}
	}
	return int64(len(keys)), s.removeKeys(ctx, revisionTable, keys)
}

// GetRetentionStats implements store.MaintenanceStore.
func (s *Store) GetRetentionStats(ctx context.Context) (stats domain.RetentionStats, err error) {
	last, ran, err := readJSON[maintenanceDoc](ctx, s.eng, metaTable, metaMaintenance)
	if err != nil {
		return stats, err
	}
	if ran {
		stats.LastRunAt = &last.LastRunAt
		stats.PrunedLastRun, stats.RolledUpLastRun = last.Pruned, last.RolledUp
	}
	for _, c := range []struct {
		table Table
		rows  *int64
	}{
		{perfdataTable, &stats.PerfdataRows}, {hourlyTable, &stats.HourlyRollupRows}, {historyTable, &stats.HistoryRows},
		{notificationTable, &stats.NotificationRows}, {auditTable, &stats.AuditRows},
	} {
		if *c.rows, err = s.eng.Count(ctx, c.table); err != nil {
			return stats, err
		}
	}
	dictionaries, err := s.ListOutputDictionaryMeta(ctx)
	stats.OutputDictionaryRows = int64(len(dictionaries))
	return stats, err
}
