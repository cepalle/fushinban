// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

func (s *Store) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	return mapPGError(upsertDowntimeExec(ctx, s.pool.Exec, s.crypto, d))
}

func upsertDowntimeExec(ctx context.Context, execFn execFunc, box *cryptobox.Box, d domain.Downtime) error {
	d, err := store.PrepareDowntime(d, time.Now().UTC())
	if err != nil {
		return err
	}
	comment, err := box.EncryptWithAAD(textenc.SanitizeUTF8(d.Comment), "downtimes|"+textenc.SanitizeUTF8(d.ID)+"|comment")
	if err != nil {
		return err
	}
	var expiresAt *time.Time
	if end := d.ExpiresAt(); !end.Equal(d.EndTime) {
		expiresAt = &end
	}
	pg := textenc.SanitizeUTF8
	_, err = execFn(ctx, `
		INSERT INTO downtimes (
			id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at,
			fixed, duration_ns, trigger_id, triggered_by, started_at, propagated, expires_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		ON CONFLICT (id) DO UPDATE SET
			active=EXCLUDED.active, cancelled=EXCLUDED.cancelled,
			start_time=EXCLUDED.start_time, end_time=EXCLUDED.end_time, comment=EXCLUDED.comment,
			fixed=EXCLUDED.fixed, duration_ns=EXCLUDED.duration_ns, trigger_id=EXCLUDED.trigger_id,
			triggered_by=EXCLUDED.triggered_by, started_at=EXCLUDED.started_at,
			propagated=EXCLUDED.propagated, expires_at=EXCLUDED.expires_at
	`, pg(d.ID), string(d.ObjectType), pg(d.HostName), pg(d.ServiceDesc), pg(d.Author), comment, d.StartTime, d.EndTime, d.Active, d.Cancelled, d.CreatedAt,
		d.Fixed, int64(d.Duration), d.TriggerID, pg(d.TriggeredBy), d.StartedAt, d.Propagated, expiresAt)
	return mapPGError(err)
}

const (
	downtimeSelectSQL = `
		SELECT id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at,
			fixed, duration_ns, trigger_id, triggered_by, started_at, propagated
		FROM downtimes`
	// downtimePendingSQL keeps the downtimes that are running or still to come.
	downtimePendingSQL = "cancelled = FALSE AND COALESCE(expires_at, end_time) > NOW()"
)

func scanDowntimes(rows pgx.Rows, box *cryptobox.Box, out []domain.Downtime) ([]domain.Downtime, error) {
	defer rows.Close()
	for rows.Next() {
		var d domain.Downtime
		var obj string
		if err := rows.Scan(&d.ID, &obj, &d.HostName, &d.ServiceDesc, &d.Author, &d.Comment, &d.StartTime, &d.EndTime, &d.Active, &d.Cancelled, &d.CreatedAt,
			&d.Fixed, &d.Duration, &d.TriggerID, &d.TriggeredBy, &d.StartedAt, &d.Propagated); err != nil {
			return nil, mapPGError(err)
		}
		d.Comment = box.DecryptOrPlaceholder(d.Comment, "downtimes|"+d.ID+"|comment")
		d.ObjectType = domain.ObjectType(obj)
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error) {
	return s.ListDowntimesFiltered(ctx, store.DowntimeFilter{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ActiveOnly:  activeOnly,
	})
}

func (s *Store) ListDowntimesFiltered(ctx context.Context, f store.DowntimeFilter) ([]domain.Downtime, error) {
	sql, args, empty := buildDowntimesQuery(f)
	if empty {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	return scanDowntimes(rows, s.crypto, nil)
}

func (s *Store) GetDowntimesByIDs(ctx context.Context, ids []string) (map[string]domain.Downtime, error) {
	out := make(map[string]domain.Downtime)
	if len(ids) == 0 {
		return out, nil
	}
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			clean = append(clean, textenc.SanitizeUTF8(id))
		}
	}
	if len(clean) == 0 {
		return out, nil
	}
	for chunk := range slices.Chunk(sortedUnique(clean), retentionHostChunkSize) {
		rows, err := s.pool.Query(ctx, downtimeSelectSQL+" WHERE id = ANY($1::text[])", chunk)
		if err != nil {
			return nil, mapPGError(err)
		}
		batch, err := scanDowntimes(rows, s.crypto, nil)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			out[batch[i].ID] = batch[i]
		}
	}
	return out, nil
}

func (s *Store) ListDowntimesByIDPrefix(ctx context.Context, prefix string) ([]domain.Downtime, error) {
	if prefix == "" {
		return nil, nil
	}
	pattern := escapeLikePrefix(textenc.SanitizeUTF8(prefix))
	rows, err := s.pool.Query(ctx, downtimeSelectSQL+` WHERE id LIKE $1 ESCAPE '\' ORDER BY start_time ASC, id ASC`, pattern)
	if err != nil {
		return nil, mapPGError(err)
	}
	return scanDowntimes(rows, s.crypto, nil)
}

func (s *Store) UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error {
	return mapPGError(upsertAcknowledgementExec(ctx, s.pool.Exec, s.crypto, a))
}

func upsertAcknowledgementExec(ctx context.Context, execFn execFunc, box *cryptobox.Box, a domain.Acknowledgement) error {
	created := a.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	comment, err := box.EncryptWithAAD(pg(a.Comment), "acknowledgements|"+pg(a.ID)+"|comment")
	if err != nil {
		return err
	}
	_, err = execFn(ctx, `
		INSERT INTO acknowledgements (id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (id) DO UPDATE SET active=EXCLUDED.active, comment=EXCLUDED.comment, expires_at=EXCLUDED.expires_at
	`, pg(a.ID), string(a.ObjectType), pg(a.HostName), pg(a.ServiceDesc), pg(a.Author), comment, a.Sticky, a.Persistent, a.Notify, a.Active, created, a.ExpiresAt)
	return mapPGError(err)
}

func (s *Store) ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	return s.ListAcknowledgementsFiltered(ctx, store.AckFilter{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ActiveOnly:  activeOnly,
	})
}

func (s *Store) ListAcknowledgementsFiltered(ctx context.Context, f store.AckFilter) ([]domain.Acknowledgement, error) {
	sql, args, empty := buildAcknowledgementsQuery(f)
	if empty {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []domain.Acknowledgement
	for rows.Next() {
		var a domain.Acknowledgement
		var obj string
		if err := rows.Scan(&a.ID, &obj, &a.HostName, &a.ServiceDesc, &a.Author, &a.Comment, &a.Sticky, &a.Persistent, &a.Notify, &a.Active, &a.CreatedAt, &a.ExpiresAt); err != nil {
			return nil, mapPGError(err)
		}
		a.Comment = s.crypto.DecryptOrPlaceholder(a.Comment, "acknowledgements|"+a.ID+"|comment")
		a.ObjectType = domain.ObjectType(obj)
		out = append(out, a)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) UpsertComment(ctx context.Context, c domain.Comment) error {
	return mapPGError(upsertCommentExec(ctx, s.pool.Exec, s.crypto, c))
}

func upsertCommentExec(ctx context.Context, execFn execFunc, box *cryptobox.Box, c domain.Comment) error {
	created := c.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	content, err := box.EncryptWithAAD(pg(c.Content), "comments|"+pg(c.ID)+"|content")
	if err != nil {
		return err
	}
	_, err = execFn(ctx, `
		INSERT INTO comments (id, object_type, host_name, service_desc, author, content, persistent, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (id) DO UPDATE SET content=EXCLUDED.content, persistent=EXCLUDED.persistent
	`, pg(c.ID), string(c.ObjectType), pg(c.HostName), pg(c.ServiceDesc), pg(c.Author), content, c.Persistent, created)
	return mapPGError(err)
}

func (s *Store) DeleteComment(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM comments WHERE id = $1", textenc.SanitizeUTF8(id))
	return mapPGError(err)
}

func (s *Store) ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error) {
	return s.ListCommentsFiltered(ctx, store.CommentFilter{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
	})
}

func (s *Store) ListCommentsFiltered(ctx context.Context, f store.CommentFilter) ([]domain.Comment, error) {
	sql, args, empty := buildCommentsQuery(f)
	if empty {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []domain.Comment
	for rows.Next() {
		var c domain.Comment
		var obj string
		if err := rows.Scan(&c.ID, &obj, &c.HostName, &c.ServiceDesc, &c.Author, &c.Content, &c.Persistent, &c.CreatedAt); err != nil {
			return nil, mapPGError(err)
		}
		c.Content = s.crypto.DecryptOrPlaceholder(c.Content, "comments|"+c.ID+"|content")
		c.ObjectType = domain.ObjectType(obj)
		out = append(out, c)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error {
	return mapPGError(upsertDaemonExec(ctx, s.pool.Exec, d))
}

func upsertDaemonExec(ctx context.Context, execFn execFunc, d domain.DaemonInfo) error {
	_, err := execFn(ctx, `
		INSERT INTO daemons (name, role, realm, address, port, spare, active, healthy, config_hash, version, last_heartbeat, started_at, stats)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (name) DO UPDATE SET
			role=EXCLUDED.role, realm=EXCLUDED.realm, address=EXCLUDED.address, port=EXCLUDED.port,
			spare=EXCLUDED.spare, active=EXCLUDED.active, healthy=EXCLUDED.healthy,
			config_hash=EXCLUDED.config_hash, version=EXCLUDED.version,
			last_heartbeat=EXCLUDED.last_heartbeat, started_at=EXCLUDED.started_at, stats=EXCLUDED.stats
	`, d.Name, string(d.Role), d.Realm, d.Address, d.Port, d.Spare, d.Active, d.Healthy, d.ConfigHash, d.Version, d.LastHeartbeat, d.StartedAt, mustJSON(d.Stats, "{}"))
	return mapPGError(err)
}

func (s *Store) ListDaemons(ctx context.Context) ([]domain.DaemonInfo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT name, role, realm, address, port, spare, active, healthy, config_hash, version, last_heartbeat, started_at, stats
		FROM daemons ORDER BY role ASC, realm ASC, name ASC
	`)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []domain.DaemonInfo
	for rows.Next() {
		var d domain.DaemonInfo
		var role string
		var statsRaw []byte
		if err := rows.Scan(&d.Name, &role, &d.Realm, &d.Address, &d.Port, &d.Spare, &d.Active, &d.Healthy, &d.ConfigHash, &d.Version, &d.LastHeartbeat, &d.StartedAt, &statsRaw); err != nil {
			return nil, mapPGError(err)
		}
		d.Role = domain.DaemonRole(role)
		if err := unmarshalJSONB(statsRaw, &d.Stats); err != nil {
			return nil, fmt.Errorf("decode daemon %s stats: %w", d.Name, err)
		}
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error {
	return mapPGError(saveConfigSnapshotExec(ctx, s.pool.Exec, s.crypto, snap))
}

func saveConfigSnapshotExec(ctx context.Context, execFn execFunc, box *cryptobox.Box, snap domain.ConfigSnapshot) error {
	loaded := snap.LoadedAt
	if loaded.IsZero() {
		loaded = time.Now().UTC()
	}
	raw := snap.RawSummary
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	encRaw, err := box.EncryptJSONWithAAD(raw, "config_snapshots|"+snap.Hash+"|raw_summary")
	if err != nil {
		return err
	}
	_, err = execFn(ctx, `
		INSERT INTO config_snapshots (hash, source, loaded_at, host_count, service_count, command_count, contact_count, realm_count, raw_summary)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
	`, snap.Hash, snap.Source, loaded, snap.HostCount, snap.ServiceCount, snap.CommandCount, snap.ContactCount, snap.RealmCount, encRaw)
	return mapPGError(err)
}

func (s *Store) LatestConfigSnapshot(ctx context.Context) (*domain.ConfigSnapshot, error) {
	var snap domain.ConfigSnapshot
	err := s.pool.QueryRow(ctx, `
		SELECT id, hash, source, loaded_at, host_count, service_count, command_count, contact_count, realm_count, raw_summary
		FROM config_snapshots ORDER BY loaded_at DESC, id DESC LIMIT 1
	`).Scan(&snap.ID, &snap.Hash, &snap.Source, &snap.LoadedAt, &snap.HostCount, &snap.ServiceCount, &snap.CommandCount, &snap.ContactCount, &snap.RealmCount, &snap.RawSummary)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	dec, err := s.crypto.DecryptJSONWithAAD(snap.RawSummary, "config_snapshots|"+snap.Hash+"|raw_summary")
	if err != nil {
		return nil, fmt.Errorf("decrypt config snapshot %d: %w", snap.ID, err)
	}
	snap.RawSummary = dec
	return &snap, nil
}

func (s *Store) SaveDiscoveryRun(ctx context.Context, run domain.DiscoveryRun) error {
	started := run.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	completed := run.CompletedAt
	if completed.IsZero() {
		completed = started
	}
	pg := textenc.SanitizeUTF8
	cleanID := pg(run.ID)
	encCfg, err := s.crypto.EncryptWithAAD(pg(run.GeneratedCfg), "discovery_runs|"+cleanID+"|generated_cfg")
	if err != nil {
		return err
	}
	encResults, err := s.crypto.EncryptJSONWithAAD(json.RawMessage(mustJSON(run.Results, "[]")), "discovery_runs|"+cleanID+"|results")
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO discovery_runs (id, targets, ports, triggered_by, started_at, completed_at, hosts_found, results, generated_cfg)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (id) DO UPDATE SET
			targets=EXCLUDED.targets,
			ports=EXCLUDED.ports,
			triggered_by=EXCLUDED.triggered_by,
			started_at=EXCLUDED.started_at,
			completed_at=EXCLUDED.completed_at,
			hosts_found=EXCLUDED.hosts_found,
			results=EXCLUDED.results,
			generated_cfg=EXCLUDED.generated_cfg
	`, pg(run.ID), pg(run.Targets), mustJSON(run.Ports, "[]"), pg(run.TriggeredBy), started, completed, run.HostsFound, encResults, encCfg)
	return mapPGError(err)
}

func (s *Store) ListDiscoveryRuns(ctx context.Context, limit int) ([]domain.DiscoveryRun, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, targets, ports, triggered_by, started_at, completed_at, hosts_found, results, generated_cfg
		FROM discovery_runs
		ORDER BY started_at DESC, id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []domain.DiscoveryRun
	for rows.Next() {
		var run domain.DiscoveryRun
		var portsRaw, resultsRaw []byte
		if err := rows.Scan(&run.ID, &run.Targets, &portsRaw, &run.TriggeredBy, &run.StartedAt, &run.CompletedAt, &run.HostsFound, &resultsRaw, &run.GeneratedCfg); err != nil {
			return nil, mapPGError(err)
		}
		if err := unmarshalJSONB(portsRaw, &run.Ports); err != nil {
			return nil, fmt.Errorf("decode discovery run %s ports: %w", run.ID, err)
		}
		decResults, err := s.crypto.DecryptJSONWithAADOrLegacy(resultsRaw, "discovery_runs|"+run.ID+"|results")
		if err != nil {
			return nil, fmt.Errorf("decrypt discovery run %s results: %w", run.ID, err)
		}
		if err := unmarshalJSONB(decResults, &run.Results); err != nil {
			return nil, fmt.Errorf("decode discovery run %s results: %w", run.ID, err)
		}
		decCfg, err := s.crypto.DecryptWithAADOrLegacy(run.GeneratedCfg, "discovery_runs|"+run.ID+"|generated_cfg")
		if err != nil {
			return nil, fmt.Errorf("decrypt discovery run %s cfg: %w", run.ID, err)
		}
		run.GeneratedCfg = decCfg
		out = append(out, run)
	}
	return out, mapPGError(rows.Err())
}

// LoadRetention hydrates a Scheduler's full state snapshot across 6 tables inside a single
// RepeatableRead read-only transaction to eliminate torn snapshots under concurrent writes.
func (s *Store) LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(ctx, hostNames, false)
}

// LoadRetentionSidecar behaves like LoadRetention but returns dictionary-compressed long_output
// sidecar blobs without decoding them to plaintext, eliminating failover CPU/RAM spikes.
func (s *Store) LoadRetentionSidecar(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(ctx, hostNames, true)
}

const (
	retentionLoadStatementTimeout = "120s"
	retentionHostChunkSize        = 2000
)

func buildRetentionHostChunks(hostNames []string) [][]string {
	if len(hostNames) == 0 {
		return [][]string{nil}
	}
	cleanHosts := sortedUnique(hostNames)
	chunks := make([][]string, 0, (len(cleanHosts)+retentionHostChunkSize-1)/retentionHostChunkSize)
	for start := 0; start < len(cleanHosts); start += retentionHostChunkSize {
		end := min(start+retentionHostChunkSize, len(cleanHosts))
		chunks = append(chunks, cleanHosts[start:end])
	}
	return chunks
}

func (s *Store) loadRetention(ctx context.Context, hostNames []string, sidecar bool) (domain.RetentionSnapshot, error) {
	var snap domain.RetentionSnapshot
	hostChunks := buildRetentionHostChunks(hostNames)

	err := s.inReadOnlyTx(ctx, func(tx pgx.Tx) error {
		// Large failover hydrations may scan tens of thousands of hosts/services; grant a
		// dedicated transaction-local timeout so normal 30s API limits do not abort recovery.
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+retentionLoadStatementTimeout+"'"); err != nil {
			return err
		}
		var err error
		if snap.Hosts, snap.HostLongSidecars, err = s.loadRetentionHostsTx(ctx, tx, hostChunks, sidecar); err != nil {
			return err
		}
		if snap.Services, snap.ServiceLongSidecars, err = s.loadRetentionServicesTx(ctx, tx, hostChunks, sidecar); err != nil {
			return err
		}
		if snap.Downtimes, err = s.loadRetentionDowntimesTx(ctx, tx, hostChunks); err != nil {
			return err
		}
		if snap.Acknowledgements, err = s.loadRetentionAcknowledgementsTx(ctx, tx, hostChunks); err != nil {
			return err
		}
		if snap.Comments, err = s.loadRetentionCommentsTx(ctx, tx, hostChunks); err != nil {
			return err
		}
		if snap.ContactDowntimes, err = s.loadRetentionContactDowntimesTx(ctx, tx); err != nil {
			return err
		}
		snap.Overrides, err = s.loadRetentionOverridesTx(ctx, tx, hostChunks)
		return err
	})
	return snap, err
}

func (s *Store) loadRetentionHostsTx(ctx context.Context, tx pgx.Tx, hostChunks [][]string, sidecar bool) ([]domain.HostStatus, []domain.LongOutputSidecar, error) {
	var (
		hosts       []domain.HostStatus
		sidecars    []domain.LongOutputSidecar
		hasSidecars bool
	)
	for _, chunk := range hostChunks {
		var (
			rows pgx.Rows
			err  error
		)
		if len(chunk) > 0 {
			rows, err = tx.Query(ctx, "SELECT "+hostSelectCols+hostFromSQL+" WHERE hs.name = ANY($1) ORDER BY hs.name ASC", chunk)
		} else {
			rows, err = tx.Query(ctx, "SELECT "+hostSelectCols+hostFromSQL+" ORDER BY hs.name ASC")
		}
		if err != nil {
			return nil, nil, err
		}
		chunkRaw, err := scanRows(rows, scanHostRawWithBox(s.crypto))
		if err != nil {
			return nil, nil, err
		}
		if len(chunkRaw) == 0 {
			continue
		}
		if sidecar {
			base := len(hosts)
			hosts = append(hosts, make([]domain.HostStatus, len(chunkRaw))...)
			if hasSidecars {
				sidecars = append(sidecars, make([]domain.LongOutputSidecar, len(chunkRaw))...)
			}
			for i := range chunkRaw {
				hosts[base+i] = chunkRaw[i].host
				if len(chunkRaw[i].blob) > 0 {
					if !hasSidecars {
						hasSidecars = true
						sidecars = make([]domain.LongOutputSidecar, len(hosts))
					}
					sidecars[base+i] = domain.LongOutputSidecar{
						Mode:   domain.BrokLongOutputZstd,
						DictID: chunkRaw[i].dictID,
						SHA256: chunkRaw[i].sha,
						Blob:   chunkRaw[i].blob,
					}
				}
				chunkRaw[i].blob = nil
			}
			continue
		}
		chunkHosts, err := hydrateHostsLongOutputs(ctx, tx, s.outputCodec, chunkRaw)
		if err != nil {
			return nil, nil, err
		}
		hosts = append(hosts, chunkHosts...)
	}
	return hosts, sidecars, nil
}

func (s *Store) loadRetentionServicesTx(ctx context.Context, tx pgx.Tx, hostChunks [][]string, sidecar bool) ([]domain.ServiceStatus, []domain.LongOutputSidecar, error) {
	var (
		svcs        []domain.ServiceStatus
		sidecars    []domain.LongOutputSidecar
		hasSidecars bool
	)
	for _, chunk := range hostChunks {
		var (
			rows pgx.Rows
			err  error
		)
		if len(chunk) > 0 {
			rows, err = tx.Query(ctx, "SELECT "+serviceSelectCols+serviceFromSQL+" WHERE ss.host_name = ANY($1) ORDER BY ss.host_name ASC, ss.description ASC", chunk)
		} else {
			rows, err = tx.Query(ctx, "SELECT "+serviceSelectCols+serviceFromSQL+" ORDER BY ss.host_name ASC, ss.description ASC")
		}
		if err != nil {
			return nil, nil, err
		}
		chunkRaw, err := scanRows(rows, scanServiceRawWithBox(s.crypto))
		if err != nil {
			return nil, nil, err
		}
		if len(chunkRaw) == 0 {
			continue
		}
		if sidecar {
			base := len(svcs)
			svcs = append(svcs, make([]domain.ServiceStatus, len(chunkRaw))...)
			if hasSidecars {
				sidecars = append(sidecars, make([]domain.LongOutputSidecar, len(chunkRaw))...)
			}
			for i := range chunkRaw {
				svcs[base+i] = chunkRaw[i].svc
				if len(chunkRaw[i].blob) > 0 {
					if !hasSidecars {
						hasSidecars = true
						sidecars = make([]domain.LongOutputSidecar, len(svcs))
					}
					sidecars[base+i] = domain.LongOutputSidecar{
						Mode:   domain.BrokLongOutputZstd,
						DictID: chunkRaw[i].dictID,
						SHA256: chunkRaw[i].sha,
						Blob:   chunkRaw[i].blob,
					}
				}
				chunkRaw[i].blob = nil
			}
			continue
		}
		chunkSvcs, err := hydrateServicesLongOutputs(ctx, tx, s.outputCodec, chunkRaw)
		if err != nil {
			return nil, nil, err
		}
		svcs = append(svcs, chunkSvcs...)
	}
	return svcs, sidecars, nil
}

func (s *Store) loadRetentionDowntimesTx(ctx context.Context, tx pgx.Tx, hostChunks [][]string) ([]domain.Downtime, error) {
	var out []domain.Downtime
	for _, chunk := range hostChunks {
		var (
			rows pgx.Rows
			err  error
		)
		if len(chunk) > 0 {
			rows, err = tx.Query(ctx, downtimeSelectSQL+" WHERE "+downtimePendingSQL+" AND host_name = ANY($1) ORDER BY start_time DESC, id ASC", chunk)
		} else {
			rows, err = tx.Query(ctx, downtimeSelectSQL+" WHERE "+downtimePendingSQL+" ORDER BY start_time DESC, id ASC")
		}
		if err != nil {
			return nil, err
		}
		if out, err = scanDowntimes(rows, s.crypto, out); err != nil {
			return nil, err
		}
	}
	if len(hostChunks) > 1 && len(out) > 1 {
		sort.Slice(out, func(i, j int) bool {
			if !out[i].StartTime.Equal(out[j].StartTime) {
				return out[i].StartTime.After(out[j].StartTime)
			}
			return out[i].ID < out[j].ID
		})
	}
	return out, nil
}

func (s *Store) loadRetentionAcknowledgementsTx(ctx context.Context, tx pgx.Tx, hostChunks [][]string) ([]domain.Acknowledgement, error) {
	var out []domain.Acknowledgement
	for _, chunk := range hostChunks {
		var (
			rows pgx.Rows
			err  error
		)
		if len(chunk) > 0 {
			rows, err = tx.Query(ctx, `
				SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at
				FROM acknowledgements
				WHERE active = TRUE AND (expires_at IS NULL OR expires_at > NOW()) AND host_name = ANY($1)
				ORDER BY created_at DESC, id ASC
			`, chunk)
		} else {
			rows, err = tx.Query(ctx, `
				SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at
				FROM acknowledgements
				WHERE active = TRUE AND (expires_at IS NULL OR expires_at > NOW())
				ORDER BY created_at DESC, id ASC
			`)
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a domain.Acknowledgement
			var obj string
			if scanErr := rows.Scan(&a.ID, &obj, &a.HostName, &a.ServiceDesc, &a.Author, &a.Comment, &a.Sticky, &a.Persistent, &a.Notify, &a.Active, &a.CreatedAt, &a.ExpiresAt); scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			a.Comment = s.crypto.DecryptOrPlaceholder(a.Comment, "acknowledgements|"+a.ID+"|comment")
			a.ObjectType = domain.ObjectType(obj)
			out = append(out, a)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if len(hostChunks) > 1 && len(out) > 1 {
		sort.Slice(out, func(i, j int) bool {
			if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
				return out[i].CreatedAt.After(out[j].CreatedAt)
			}
			return out[i].ID < out[j].ID
		})
	}
	return out, nil
}

func (s *Store) loadRetentionCommentsTx(ctx context.Context, tx pgx.Tx, hostChunks [][]string) ([]domain.Comment, error) {
	var out []domain.Comment
	for _, chunk := range hostChunks {
		var (
			rows pgx.Rows
			err  error
		)
		if len(chunk) > 0 {
			rows, err = tx.Query(ctx, `
				SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at
				FROM comments
				WHERE host_name = ANY($1)
				ORDER BY created_at DESC, id ASC
			`, chunk)
		} else {
			rows, err = tx.Query(ctx, `
				SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at
				FROM comments
				ORDER BY created_at DESC, id ASC
			`)
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c domain.Comment
			var obj string
			if scanErr := rows.Scan(&c.ID, &obj, &c.HostName, &c.ServiceDesc, &c.Author, &c.Content, &c.Persistent, &c.CreatedAt); scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			c.Content = s.crypto.DecryptOrPlaceholder(c.Content, "comments|"+c.ID+"|content")
			c.ObjectType = domain.ObjectType(obj)
			out = append(out, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if len(hostChunks) > 1 && len(out) > 1 {
		sort.Slice(out, func(i, j int) bool {
			if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
				return out[i].CreatedAt.After(out[j].CreatedAt)
			}
			return out[i].ID < out[j].ID
		})
	}
	return out, nil
}

func (s *Store) loadRetentionContactDowntimesTx(ctx context.Context, tx pgx.Tx) ([]domain.ContactDowntime, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at
		FROM contact_downtimes
		WHERE cancelled = FALSE AND end_time > NOW()
		ORDER BY start_time DESC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ContactDowntime
	for rows.Next() {
		var cd domain.ContactDowntime
		if scanErr := rows.Scan(&cd.ID, &cd.ContactName, &cd.Author, &cd.Comment, &cd.StartTime, &cd.EndTime, &cd.Active, &cd.Cancelled, &cd.CreatedAt); scanErr != nil {
			return nil, scanErr
		}
		cd.Comment = s.crypto.DecryptOrPlaceholder(cd.Comment, "contact_downtimes|"+cd.ID+"|comment")
		out = append(out, cd)
	}
	return out, rows.Err()
}

func (s *Store) loadRetentionOverridesTx(ctx context.Context, tx pgx.Tx, hostChunks [][]string) ([]domain.RuntimeOverride, error) {
	var (
		out []domain.RuntimeOverride
		err error
	)
	for _, chunk := range hostChunks {
		sql, args := overrideSelectSQL+" WHERE NOT removed AND host_name <> ''", []any(nil)
		if len(chunk) > 0 {
			sql, args = sql+" AND host_name = ANY($1)", []any{chunk}
		}
		if out, err = queryOverrides(ctx, tx, out, sql, args...); err != nil {
			return nil, err
		}
	}
	// The overrides of contacts and of the whole installation belong to every Scheduler.
	return queryOverrides(ctx, tx, out, overrideSelectSQL+" WHERE NOT removed AND host_name = ''")
}

const overrideSelectSQL = `
	SELECT scope, host_name, service_desc, contact_name, attribute, value, author, removed, updated_at
	FROM runtime_overrides`

func queryOverrides(ctx context.Context, q rowQuerier, out []domain.RuntimeOverride, sql string, args ...any) ([]domain.RuntimeOverride, error) {
	rows, err := q.Query(ctx, sql+" ORDER BY scope, host_name, service_desc, contact_name, attribute", args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var o domain.RuntimeOverride
		if err := rows.Scan(&o.Scope, &o.HostName, &o.ServiceDesc, &o.ContactName, &o.Attribute, &o.Value, &o.Author, &o.Removed, &o.UpdatedAt); err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, o)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) ListProgramOverrides(ctx context.Context) ([]domain.RuntimeOverride, error) {
	return queryOverrides(ctx, s.pool, nil, overrideSelectSQL+" WHERE NOT removed AND scope = $1", string(domain.ScopeProgram))
}

func (s *Store) ListObjectOverrides(ctx context.Context, hostNames []string) (out []domain.RuntimeOverride, err error) {
	for chunk := range slices.Chunk(sortedUnique(hostNames), retentionHostChunkSize) {
		if out, err = queryOverrides(ctx, s.pool, out, overrideSelectSQL+" WHERE NOT removed AND host_name = ANY($1)", chunk); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) UpsertRuntimeOverride(ctx context.Context, o domain.RuntimeOverride) error {
	return upsertRuntimeOverrideExec(ctx, s.pool.Exec, o)
}

func upsertRuntimeOverrideExec(ctx context.Context, execFn execFunc, o domain.RuntimeOverride) error {
	o, err := store.PrepareOverride(o, time.Now().UTC())
	if err != nil {
		return err
	}
	pg := textenc.SanitizeUTF8
	_, err = execFn(ctx, `
		INSERT INTO runtime_overrides (scope, host_name, service_desc, contact_name, attribute, value, author, removed, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (scope, host_name, service_desc, contact_name, attribute) DO UPDATE SET
			value=EXCLUDED.value, author=EXCLUDED.author, removed=EXCLUDED.removed, updated_at=EXCLUDED.updated_at
		WHERE EXCLUDED.updated_at >= runtime_overrides.updated_at
	`, string(o.Scope), pg(o.HostName), pg(o.ServiceDesc), pg(o.ContactName), pg(string(o.Attribute)), pg(o.Value), pg(o.Author), o.Removed, o.UpdatedAt)
	return mapPGError(err)
}

func (s *Store) UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error {
	return mapPGError(upsertContactDowntimeExec(ctx, s.pool.Exec, s.crypto, d))
}

func upsertContactDowntimeExec(ctx context.Context, execFn execFunc, box *cryptobox.Box, d domain.ContactDowntime) error {
	if !d.EndTime.After(d.StartTime) {
		return fmt.Errorf("%w: contact downtime end_time must be after start_time", store.ErrValidation)
	}
	created := d.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	comment, err := box.EncryptWithAAD(pg(d.Comment), "contact_downtimes|"+pg(d.ID)+"|comment")
	if err != nil {
		return err
	}
	_, err = execFn(ctx, `
		INSERT INTO contact_downtimes (id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (id) DO UPDATE SET
			contact_name=EXCLUDED.contact_name,
			author=EXCLUDED.author,
			comment=EXCLUDED.comment,
			start_time=EXCLUDED.start_time,
			end_time=EXCLUDED.end_time,
			active=EXCLUDED.active,
			cancelled=EXCLUDED.cancelled
	`, pg(d.ID), pg(d.ContactName), pg(d.Author), comment, d.StartTime, d.EndTime, d.Active, d.Cancelled, created)
	return mapPGError(err)
}

func (s *Store) ListContactDowntimes(ctx context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if contactName != "" {
		conds = append(conds, "contact_name = "+arg(textenc.SanitizeUTF8(contactName)))
	}
	if activeOnly {
		conds = append(conds, "cancelled = FALSE AND end_time > NOW()")
	}
	sql := "SELECT id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at FROM contact_downtimes"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY start_time DESC, id ASC LIMIT " + arg(store.DefaultMaxOperationalListRows)

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []domain.ContactDowntime
	for rows.Next() {
		var d domain.ContactDowntime
		if err := rows.Scan(&d.ID, &d.ContactName, &d.Author, &d.Comment, &d.StartTime, &d.EndTime, &d.Active, &d.Cancelled, &d.CreatedAt); err != nil {
			return nil, mapPGError(err)
		}
		d.Comment = s.crypto.DecryptOrPlaceholder(d.Comment, "contact_downtimes|"+d.ID+"|comment")
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) SaveConfigRevision(ctx context.Context, rev domain.ConfigRevision) (*domain.ConfigRevision, error) {
	created := rev.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	plainContent := pg(rev.Content)
	plainPrev := pg(rev.PreviousContent)

	var out domain.ConfigRevision
	if s.crypto.Enabled() {
		var id int64
		if err := s.pool.QueryRow(ctx, "SELECT nextval(pg_get_serial_sequence('config_revisions', 'id'))").Scan(&id); err != nil {
			return nil, mapPGError(err)
		}
		idStr := strconv.FormatInt(id, 10)
		encContent, err := s.crypto.EncryptWithAAD(plainContent, "config_revisions|"+idStr+"|content")
		if err != nil {
			return nil, err
		}
		encPrev, err := s.crypto.EncryptWithAAD(plainPrev, "config_revisions|"+idStr+"|previous_content")
		if err != nil {
			return nil, err
		}
		err = s.pool.QueryRow(ctx, `
			INSERT INTO config_revisions (id, path, content, previous_content, author, message, sha256, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
			RETURNING id, path, content, previous_content, author, message, sha256, created_at
		`, id, pg(rev.Path), encContent, encPrev, pg(rev.Author), pg(rev.Message), pg(rev.SHA256), created).Scan(
			&out.ID, &out.Path, &out.Content, &out.PreviousContent, &out.Author, &out.Message, &out.SHA256, &out.CreatedAt,
		)
		if err != nil {
			return nil, mapPGError(err)
		}
	} else {
		encContent, err := s.crypto.EncryptWithAAD(plainContent, "")
		if err != nil {
			return nil, err
		}
		encPrev, err := s.crypto.EncryptWithAAD(plainPrev, "")
		if err != nil {
			return nil, err
		}
		err = s.pool.QueryRow(ctx, `
			INSERT INTO config_revisions (path, content, previous_content, author, message, sha256, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			RETURNING id, path, content, previous_content, author, message, sha256, created_at
		`, pg(rev.Path), encContent, encPrev, pg(rev.Author), pg(rev.Message), pg(rev.SHA256), created).Scan(
			&out.ID, &out.Path, &out.Content, &out.PreviousContent, &out.Author, &out.Message, &out.SHA256, &out.CreatedAt,
		)
		if err != nil {
			return nil, mapPGError(err)
		}
	}
	out.Content = plainContent
	out.PreviousContent = plainPrev
	return &out, nil
}

func (s *Store) ListConfigRevisions(ctx context.Context, path string, limit int) ([]domain.ConfigRevision, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	var (
		rows pgx.Rows
		err  error
	)
	if path != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, path, content, previous_content, author, message, sha256, created_at
			FROM config_revisions
			WHERE path = $1
			ORDER BY created_at DESC, id DESC
			LIMIT $2
		`, textenc.SanitizeUTF8(path), limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, path, content, previous_content, author, message, sha256, created_at
			FROM config_revisions
			ORDER BY created_at DESC, id DESC
			LIMIT $1
		`, limit)
	}
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []domain.ConfigRevision
	for rows.Next() {
		var rev domain.ConfigRevision
		if err := rows.Scan(&rev.ID, &rev.Path, &rev.Content, &rev.PreviousContent, &rev.Author, &rev.Message, &rev.SHA256, &rev.CreatedAt); err != nil {
			return nil, mapPGError(err)
		}
		idStr := strconv.FormatInt(rev.ID, 10)
		if dec, err := s.crypto.DecryptWithAADOrLegacy(rev.Content, "config_revisions|"+idStr+"|content"); err != nil {
			return nil, fmt.Errorf("decrypt config revision %d content: %w", rev.ID, err)
		} else {
			rev.Content = dec
		}
		if dec, err := s.crypto.DecryptWithAADOrLegacy(rev.PreviousContent, "config_revisions|"+idStr+"|previous_content"); err != nil {
			return nil, fmt.Errorf("decrypt config revision %d previous content: %w", rev.ID, err)
		} else {
			rev.PreviousContent = dec
		}
		out = append(out, rev)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) GetConfigRevision(ctx context.Context, id int64) (*domain.ConfigRevision, error) {
	var rev domain.ConfigRevision
	err := s.pool.QueryRow(ctx, `
		SELECT id, path, content, previous_content, author, message, sha256, created_at
		FROM config_revisions
		WHERE id = $1
	`, id).Scan(&rev.ID, &rev.Path, &rev.Content, &rev.PreviousContent, &rev.Author, &rev.Message, &rev.SHA256, &rev.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	idStr := strconv.FormatInt(rev.ID, 10)
	if dec, err := s.crypto.DecryptWithAADOrLegacy(rev.Content, "config_revisions|"+idStr+"|content"); err != nil {
		return nil, fmt.Errorf("decrypt config revision %d content: %w", rev.ID, err)
	} else {
		rev.Content = dec
	}
	if dec, err := s.crypto.DecryptWithAADOrLegacy(rev.PreviousContent, "config_revisions|"+idStr+"|previous_content"); err != nil {
		return nil, fmt.Errorf("decrypt config revision %d previous content: %w", rev.ID, err)
	} else {
		rev.PreviousContent = dec
	}
	return &rev, nil
}
