// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// This file has what the mirror answers, or applies: the live state, the operations, the accounts
// and the dictionaries.

func query[T any](ctx context.Context, s *Store, fn func(*memory.Store) (T, error)) (T, error) {
	mem, err := s.state(ctx)
	if err != nil {
		var none T
		return none, err
	}
	return fn(mem)
}

// apply runs a write that only the mirror needs to know about.
func (s *Store) apply(ctx context.Context, fn func(*memory.Store) error) error {
	return s.change(ctx, func(_ *unit, mem *memory.Store) error { return fn(mem) })
}

// ingest runs a write that depends on how far each Scheduler was read, and may move it. leaseKey,
// unless empty, is the lease that the caller must still hold.
func (s *Store) ingest(ctx context.Context, leaseKey string, leaseEpoch int64, fn func(*memory.Store) error) error {
	var before map[string]store.BrokCursor
	still := func(u *unit) error {
		if leaseKey != "" {
			if _, err := verifyLease(ctx, u, leaseKey, leaseEpoch); err != nil {
				return err
			}
		}
		if now, err := readCursors(ctx, u); err != nil {
			return err
		} else if !maps.Equal(now, before) {
			return errOvertaken
		}
		return nil
	}
	preLock := ""
	if leaseKey != "" {
		preLock = lockLease + leaseKey
	}
	return s.changeWithLock(ctx, preLock, func(u *unit, mem *memory.Store) error {
		var leases []store.Lease
		if leaseKey != "" {
			lease, err := verifyLease(ctx, u, leaseKey, leaseEpoch)
			if err != nil {
				return err
			}
			// It was compared with the clock of the database. The mirror would use the local one.
			lease.ExpiresAt = time.Now().Add(time.Hour)
			leases = append(leases, lease)
		}
		var err error
		if before, err = readCursors(ctx, u); err != nil {
			return err
		}
		mem.SetCoordination(leases, slices.Collect(maps.Values(before)))
		if err := fn(mem); err != nil {
			return err
		}
		for _, c := range mem.BrokCursors() {
			if held, ok := before[c.SchedulerName]; !ok || held != c {
				if err := putJSON(u, cursorTable, nameKey(c.SchedulerName), "", c); err != nil {
					return err
				}
			}
		}
		return nil
	}, still)
}

func readCursors(ctx context.Context, r Reader) (map[string]store.BrokCursor, error) {
	cursors, err := readAll[store.BrokCursor](ctx, r, cursorTable, Range{})
	out := make(map[string]store.BrokCursor, len(cursors))
	for _, c := range cursors {
		out[c.SchedulerName] = c
	}
	return out, err
}

// UpsertHostStatus implements store.StateStore.
func (s *Store) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertHostStatus(ctx, h) })
}

// UpsertServiceStatus implements store.StateStore.
func (s *Store) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertServiceStatus(ctx, svc) })
}

// SyncSchedulerState implements store.StateStore.
func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.ingest(ctx, "", 0, func(m *memory.Store) error { return m.SyncSchedulerState(ctx, schedulerName, hosts, services) })
}

// SyncSchedulerStateFenced implements store.FencedStateStore.
func (s *Store) SyncSchedulerStateFenced(ctx context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.ingest(ctx, "", 0, func(m *memory.Store) error {
		return m.SyncSchedulerStateFenced(ctx, schedulerName, epoch, hosts, services)
	})
}

// ApplyInitialSync implements store.InitialSyncApplier.
func (s *Store) ApplyInitialSync(ctx context.Context, p domain.InitialSyncPayload) error {
	return s.ingest(ctx, "", 0, func(m *memory.Store) error { return m.ApplyInitialSync(ctx, p) })
}

// ApplyBrok implements store.Store.
func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	return s.ApplyBroksBatch(ctx, []domain.Brok{b})
}

// ApplyBroksBatch implements store.BrokBatchStore.
func (s *Store) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	if len(broks) == 0 {
		return ctx.Err()
	}
	return s.ingest(ctx, "", 0, func(m *memory.Store) error { return m.ApplyBroksBatch(ctx, broks) })
}

// ApplyBroksBatchWithCursor implements store.BrokBatchStore.
func (s *Store) ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.ApplyBroksBatchFenced(ctx, schedulerName, epoch, "", 0, broks, lastSeq)
}

// ApplyBroksBatchFenced implements store.BrokBatchStore.
func (s *Store) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.ingest(ctx, ingestLeaseKey, ingestLeaseEpoch, func(m *memory.Store) error {
		return m.ApplyBroksBatchFenced(ctx, schedulerName, schedEpoch, ingestLeaseKey, ingestLeaseEpoch, broks, lastSeq)
	})
}

// SaveBrokCursor implements store.BrokCursorStore.
func (s *Store) SaveBrokCursor(ctx context.Context, cursor store.BrokCursor) error {
	return s.ingest(ctx, "", 0, func(m *memory.Store) error { return m.SaveBrokCursor(ctx, cursor) })
}

// GetBrokCursor implements store.BrokCursorStore.
func (s *Store) GetBrokCursor(ctx context.Context, schedulerName string) (*store.BrokCursor, error) {
	return found(readJSON[store.BrokCursor](ctx, s.eng, cursorTable, nameKey(schedulerName)))
}

// found turns the result of a read into what the store returns.
func found[T any](v T, exists bool, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, store.ErrNotFound
	}
	return &v, nil
}

// ListHosts implements store.StateStore.
func (s *Store) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.HostStatus, error) { return m.ListHosts(ctx, f) })
}

// GetHost implements store.StateStore.
func (s *Store) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	return query(ctx, s, func(m *memory.Store) (*domain.HostStatus, error) { return m.GetHost(ctx, name) })
}

// GetHostsByNames implements store.StateStore.
func (s *Store) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.HostStatus, error) {
		return m.GetHostsByNames(ctx, names, omitLongOutput)
	})
}

// ListServices implements store.StateStore.
func (s *Store) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.ServiceStatus, error) { return m.ListServices(ctx, f) })
}

// GetService implements store.StateStore.
func (s *Store) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	return query(ctx, s, func(m *memory.Store) (*domain.ServiceStatus, error) { return m.GetService(ctx, hostName, desc) })
}

// GetServicesByKeys implements store.StateStore.
func (s *Store) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.ServiceStatus, error) {
		return m.GetServicesByKeys(ctx, keys, omitLongOutput)
	})
}

// ListRootProblemsPage implements store.StateStore.
func (s *Store) ListRootProblemsPage(ctx context.Context, f store.ProblemFilter) ([]store.ProblemSummary, int, error) {
	total := 0
	page, err := query(ctx, s, func(m *memory.Store) ([]store.ProblemSummary, error) {
		var page []store.ProblemSummary
		var err error
		page, total, err = m.ListRootProblemsPage(ctx, f)
		return page, err
	})
	return page, total, err
}

// StorageBackend implements store.StorageBackendProvider.
func (s *Store) StorageBackend() string { return s.eng.Name() }

// GetOverview implements store.StateStore.
func (s *Store) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	return query(ctx, s, func(m *memory.Store) (store.OverviewStats, error) {
		daemons, err := s.readDaemons(ctx)
		if err != nil {
			return store.OverviewStats{}, err
		}
		overview, err := m.GetOverview(ctx)
		if err != nil {
			return store.OverviewStats{}, err
		}
		overview.DaemonsTotal = len(daemons)
		overview.DaemonsHealthy = 0
		for _, d := range daemons {
			if d.Healthy {
				overview.DaemonsHealthy++
			}
		}
		overview.StorageBackend = s.StorageBackend()
		return overview, nil
	})
}

// GetScheduleQueueStats implements store.ScheduleQueueStatsStore without hydrating full state copies.
func (s *Store) GetScheduleQueueStats(ctx context.Context) (store.ScheduleQueueStats, error) {
	return query(ctx, s, func(m *memory.Store) (store.ScheduleQueueStats, error) {
		return m.GetScheduleQueueStats(ctx)
	})
}

type page[T any] struct {
	items []T
	next  string
	total int
}

// ListHostsPage implements store.PaginatedStateStore.
func (s *Store) ListHostsPage(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	p, err := query(ctx, s, func(m *memory.Store) (p page[domain.HostStatus], err error) {
		p.items, p.total, err = m.ListHostsPage(ctx, f)
		return p, err
	})
	return p.items, p.total, err
}

// ListServicesPage implements store.PaginatedStateStore.
func (s *Store) ListServicesPage(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, int, error) {
	p, err := query(ctx, s, func(m *memory.Store) (p page[domain.ServiceStatus], err error) {
		p.items, p.total, err = m.ListServicesPage(ctx, f)
		return p, err
	})
	return p.items, p.total, err
}

// ListHostsKeyset implements store.HostKeysetStore.
func (s *Store) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	p, err := query(ctx, s, func(m *memory.Store) (p page[domain.HostStatus], err error) {
		p.items, p.next, p.total, err = m.ListHostsKeyset(ctx, f)
		return p, err
	})
	return p.items, p.next, p.total, err
}

// ListServicesKeyset implements store.ServiceKeysetStore.
func (s *Store) ListServicesKeyset(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, string, int, error) {
	p, err := query(ctx, s, func(m *memory.Store) (p page[domain.ServiceStatus], err error) {
		p.items, p.next, p.total, err = m.ListServicesKeyset(ctx, f)
		return p, err
	})
	return p.items, p.next, p.total, err
}

var _ store.ExportStreamStore = (*Store)(nil)

// StreamHostsExport implements store.ExportStreamStore via a single mirror sync and lock-free snapshot stream.
func (s *Store) StreamHostsExport(
	ctx context.Context,
	f store.HostFilter,
	batchSize, maxRows int,
	onHeader func(truncated bool) error,
	onBatch func([]domain.HostStatus) error,
) error {
	mem, err := s.state(ctx)
	if err != nil {
		return err
	}
	return mem.StreamHostsExport(ctx, f, batchSize, maxRows, onHeader, onBatch)
}

// StreamServicesExport implements store.ExportStreamStore via a single mirror sync and lock-free snapshot stream.
func (s *Store) StreamServicesExport(
	ctx context.Context,
	f store.ServiceFilter,
	batchSize, maxRows int,
	onHeader func(truncated bool) error,
	onBatch func([]domain.ServiceStatus) error,
) error {
	mem, err := s.state(ctx)
	if err != nil {
		return err
	}
	return mem.StreamServicesExport(ctx, f, batchSize, maxRows, onHeader, onBatch)
}

// ListImpactSubgraph implements store.ImpactSubgraphStore.
func (s *Store) ListImpactSubgraph(ctx context.Context, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	type graph struct {
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
	}
	g, err := query(ctx, s, func(m *memory.Store) (g graph, err error) {
		g.hosts, g.services, err = m.ListImpactSubgraph(ctx, root, maxNodes)
		return g, err
	})
	return g.hosts, g.services, err
}

// UpsertDowntime implements store.OperationStore.
func (s *Store) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertDowntime(ctx, d) })
}

// ListDowntimes implements store.OperationStore.
func (s *Store) ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Downtime, error) {
		return m.ListDowntimes(ctx, hostName, serviceDesc, activeOnly)
	})
}

// ListDowntimesFiltered implements store.OperationStore.
func (s *Store) ListDowntimesFiltered(ctx context.Context, f store.DowntimeFilter) ([]domain.Downtime, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Downtime, error) {
		return m.ListDowntimesFiltered(ctx, f)
	})
}

// GetDowntimesByIDs implements store.OperationStore.
func (s *Store) GetDowntimesByIDs(ctx context.Context, ids []string) (map[string]domain.Downtime, error) {
	return query(ctx, s, func(m *memory.Store) (map[string]domain.Downtime, error) {
		return m.GetDowntimesByIDs(ctx, ids)
	})
}

// ListDowntimesByIDPrefix implements store.OperationStore.
func (s *Store) ListDowntimesByIDPrefix(ctx context.Context, prefix string) ([]domain.Downtime, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Downtime, error) {
		return m.ListDowntimesByIDPrefix(ctx, prefix)
	})
}

// UpsertAcknowledgement implements store.OperationStore.
func (s *Store) UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertAcknowledgement(ctx, a) })
}

// ListAcknowledgements implements store.OperationStore.
func (s *Store) ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Acknowledgement, error) {
		return m.ListAcknowledgements(ctx, hostName, serviceDesc, activeOnly)
	})
}

// ListAcknowledgementsFiltered implements store.OperationStore.
func (s *Store) ListAcknowledgementsFiltered(ctx context.Context, f store.AckFilter) ([]domain.Acknowledgement, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Acknowledgement, error) {
		return m.ListAcknowledgementsFiltered(ctx, f)
	})
}

// UpsertComment implements store.OperationStore.
func (s *Store) UpsertComment(ctx context.Context, c domain.Comment) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertComment(ctx, c) })
}

// DeleteComment implements store.OperationStore.
func (s *Store) DeleteComment(ctx context.Context, id string) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.DeleteComment(ctx, id) })
}

// ListComments implements store.OperationStore.
func (s *Store) ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Comment, error) { return m.ListComments(ctx, hostName, serviceDesc) })
}

// ListCommentsFiltered implements store.OperationStore.
func (s *Store) ListCommentsFiltered(ctx context.Context, f store.CommentFilter) ([]domain.Comment, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.Comment, error) { return m.ListCommentsFiltered(ctx, f) })
}

// UpsertContactDowntime implements store.ContactDowntimeStore.
func (s *Store) UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertContactDowntime(ctx, d) })
}

// ListContactDowntimes implements store.ContactDowntimeStore.
func (s *Store) ListContactDowntimes(ctx context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.ContactDowntime, error) {
		return m.ListContactDowntimes(ctx, contactName, activeOnly)
	})
}

// UpsertRuntimeOverride implements store.RuntimeOverrideStore.
func (s *Store) UpsertRuntimeOverride(ctx context.Context, o domain.RuntimeOverride) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.UpsertRuntimeOverride(ctx, o) })
}

// ListObjectOverrides implements store.RuntimeOverrideStore.
func (s *Store) ListObjectOverrides(ctx context.Context, hostNames []string) ([]domain.RuntimeOverride, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.RuntimeOverride, error) { return m.ListObjectOverrides(ctx, hostNames) })
}

// ListProgramOverrides implements store.RuntimeOverrideStore.
func (s *Store) ListProgramOverrides(ctx context.Context) ([]domain.RuntimeOverride, error) {
	return query(ctx, s, func(m *memory.Store) ([]domain.RuntimeOverride, error) { return m.ListProgramOverrides(ctx) })
}

// CountUsers implements store.AuthStore.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	return query(ctx, s, func(m *memory.Store) (int, error) { return m.CountUsers(ctx) })
}

// create runs a write that gives identifiers.
func (s *Store) create(ctx context.Context, fn func(*memory.Store) (*store.User, error)) (created *store.User, err error) {
	err = s.change(ctx, func(u *unit, m *memory.Store) error {
		last, err := lastID(ctx, u)
		if err != nil {
			return err
		}
		m.ReserveIDs(last)
		if created, err = fn(m); err != nil {
			return err
		}
		return putJSON(u, metaTable, metaSequence, "", m.ReserveIDs(0))
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// CreateUser implements store.AuthStore.
func (s *Store) CreateUser(ctx context.Context, user store.User) (*store.User, error) {
	return s.create(ctx, func(m *memory.Store) (*store.User, error) { return m.CreateUser(ctx, user) })
}

// CreateOIDCUser implements store.AuthSecurityStore.
func (s *Store) CreateOIDCUser(ctx context.Context, user store.User, issuer, subject string) (*store.User, error) {
	return s.create(ctx, func(m *memory.Store) (*store.User, error) { return m.CreateOIDCUser(ctx, user, issuer, subject) })
}

// GetUserByUsername implements store.AuthStore.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*store.User, error) {
	return query(ctx, s, func(m *memory.Store) (*store.User, error) { return m.GetUserByUsername(ctx, username) })
}

// GetUserByID implements store.AuthStore.
func (s *Store) GetUserByID(ctx context.Context, id int64) (*store.User, error) {
	return query(ctx, s, func(m *memory.Store) (*store.User, error) { return m.GetUserByID(ctx, id) })
}

// GetUserByOIDC implements store.AuthSecurityStore.
func (s *Store) GetUserByOIDC(ctx context.Context, issuer, subject string) (*store.User, error) {
	return query(ctx, s, func(m *memory.Store) (*store.User, error) { return m.GetUserByOIDC(ctx, issuer, subject) })
}

func (s *Store) updateUser(ctx context.Context, fn func(*memory.Store) (*store.User, error)) (updated *store.User, err error) {
	err = s.apply(ctx, func(m *memory.Store) (err error) {
		updated, err = fn(m)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// UpdateUser implements store.AuthStore.
func (s *Store) UpdateUser(ctx context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	return s.updateUser(ctx, func(m *memory.Store) (*store.User, error) {
		return m.UpdateUser(ctx, id, role, displayName, passwordHash)
	})
}

// SetUserContactName implements store.AuthStore.
func (s *Store) SetUserContactName(ctx context.Context, id int64, contactName string) (*store.User, error) {
	return s.updateUser(ctx, func(m *memory.Store) (*store.User, error) { return m.SetUserContactName(ctx, id, contactName) })
}

// SetUserCanManageConfig implements store.UserDelegationStore.
func (s *Store) SetUserCanManageConfig(ctx context.Context, id int64, allowed bool) (*store.User, error) {
	return s.updateUser(ctx, func(m *memory.Store) (*store.User, error) { return m.SetUserCanManageConfig(ctx, id, allowed) })
}

// DeleteUser implements store.AuthStore.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.DeleteUser(ctx, id) })
}

// ListUsers implements store.AuthStore.
func (s *Store) ListUsers(ctx context.Context) ([]store.User, error) {
	return query(ctx, s, func(m *memory.Store) ([]store.User, error) { return m.ListUsers(ctx) })
}

// GetUserTokenVersion implements store.AuthSecurityStore.
func (s *Store) GetUserTokenVersion(ctx context.Context, userID int64) (int64, error) {
	return query(ctx, s, func(m *memory.Store) (int64, error) { return m.GetUserTokenVersion(ctx, userID) })
}

// BumpUserTokenVersion implements store.AuthSecurityStore.
func (s *Store) BumpUserTokenVersion(ctx context.Context, userID int64) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.BumpUserTokenVersion(ctx, userID) })
}

// SetUserTokenVersion implements store.UserTokenVersionSetter.
func (s *Store) SetUserTokenVersion(ctx context.Context, userID, version int64) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.SetUserTokenVersion(ctx, userID, version) })
}

// SaveOutputDictionary implements store.OutputDictionaryStore.
func (s *Store) SaveOutputDictionary(ctx context.Context, dict outputcodec.Dictionary) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.SaveOutputDictionary(ctx, dict) })
}

// GetOutputDictionary implements store.OutputDictionaryStore. It reads the database and not the
// mirror, because the mirror calls it.
func (s *Store) GetOutputDictionary(ctx context.Context, dictID int32) (*outputcodec.Dictionary, error) {
	key := nameKey(recordID{memory.KindDictionary, memory.DictionaryKey(dictID)}.String())
	bodies, err := s.eng.Get(ctx, recordTable, []string{key})
	if err != nil {
		return nil, err
	}
	body, exists := bodies[key]
	if !exists {
		return nil, store.ErrNotFound
	}
	_, raw, err := decodeRecord(body)
	if err != nil {
		return nil, err
	}
	d, err := memory.ImportDictionary(raw)
	return &d, err
}

// ListOutputDictionaries implements store.OutputDictionaryStore.
func (s *Store) ListOutputDictionaries(ctx context.Context) ([]outputcodec.Dictionary, error) {
	return query(ctx, s, func(m *memory.Store) ([]outputcodec.Dictionary, error) { return m.ListOutputDictionaries(ctx) })
}

// ListOutputDictionaryMeta implements store.OutputDictionaryMetaStore.
func (s *Store) ListOutputDictionaryMeta(ctx context.Context) ([]outputcodec.Dictionary, error) {
	return query(ctx, s, func(m *memory.Store) ([]outputcodec.Dictionary, error) { return m.ListOutputDictionaryMeta(ctx) })
}

// TouchOutputDictionary implements store.OutputDictionaryStore.
func (s *Store) TouchOutputDictionary(ctx context.Context, dictID int32) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.TouchOutputDictionary(ctx, dictID) })
}

// DeleteOutputDictionary implements store.OutputDictionaryStore.
func (s *Store) DeleteOutputDictionary(ctx context.Context, dictID int32) error {
	return s.apply(ctx, func(m *memory.Store) error { return m.DeleteOutputDictionary(ctx, dictID) })
}

// retentionHosts is the greatest number of hosts whose state is read one by one.
const retentionHosts = 200

// LoadRetention implements store.RetentionStore. A Scheduler calls it for its own hosts, so it
// reads them in the database, without a mirror of the whole state.
func (s *Store) LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(ctx, hostNames, (*memory.Store).LoadRetention)
}

// LoadRetentionSidecar implements store.CompactRetentionStore.
func (s *Store) LoadRetentionSidecar(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(ctx, hostNames, (*memory.Store).LoadRetentionSidecar)
}

func (s *Store) loadRetention(
	ctx context.Context, hostNames []string, load func(*memory.Store, context.Context, []string) (domain.RetentionSnapshot, error),
) (domain.RetentionSnapshot, error) {
	groups := map[string]bool{hostGroup(""): true}
	for _, h := range hostNames {
		groups[hostGroup(h)] = true
	}
	all := len(hostNames) == 0
	mem := memory.NewWithOptions(s.memoryOptions(nil)) //nolint:contextcheck // closed below
	defer mem.Close()
	add := func(d Doc) (bool, error) {
		if d.Group == "" || !all && !groups[d.Group] {
			return true, nil
		}
		id, raw, err := decodeRecord(d.Body)
		if err != nil {
			return false, err
		}
		return true, mem.ImportRecord(id.kind, id.key, raw)
	}
	if all || len(groups) > retentionHosts {
		if err := each(ctx, s.eng, recordTable, Range{}, add); err != nil {
			return domain.RetentionSnapshot{}, err
		}
	} else {
		for group := range groups {
			if err := each(ctx, s.eng, recordTable, Range{Group: group}, add); err != nil {
				return domain.RetentionSnapshot{}, err
			}
		}
	}
	return load(mem, ctx, hostNames)
}
