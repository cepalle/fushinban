// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

func validateFiniteFloatPtr(field string, p *float64) error {
	if p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0)) {
		return fmt.Errorf("%w: perfdata %s must be finite (got %v)", store.ErrValidation, field, *p)
	}
	return nil
}

func validatePerfdataPoint(p domain.PerfdataPoint) error {
	if err := store.ValidatePerfdataTimestamp(p.Time); err != nil {
		return err
	}
	if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
		return fmt.Errorf("%w: perfdata value must be finite (got %v)", store.ErrValidation, p.Value)
	}
	if err := validateFiniteFloatPtr("warn", p.Warn); err != nil {
		return err
	}
	if err := validateFiniteFloatPtr("crit", p.Crit); err != nil {
		return err
	}
	if err := validateFiniteFloatPtr("min", p.Min); err != nil {
		return err
	}
	if err := validateFiniteFloatPtr("max", p.Max); err != nil {
		return err
	}
	return nil
}

func validatePerfdataPoints(points []domain.PerfdataPoint) error {
	for _, p := range points {
		if err := validatePerfdataPoint(p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	if err := validatePerfdataPoints(points); err != nil {
		return err
	}
	for attempt := range 2 {
		if err := s.ensurePerfdataPartitionsForPoints(ctx, points); err != nil {
			return err
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return mapPGError(err)
		}
		if err := insertPerfdataTx(ctx, tx, points); err != nil {
			_ = tx.Rollback(ctx)
			if isPartitionMissingError(err) && attempt == 0 {
				s.forgetPartitionDays(collectPerfdataUTCDays(points))
				continue
			}
			return mapPGError(err)
		}
		if err := tx.Commit(ctx); err != nil {
			return mapPGError(err)
		}
		return nil
	}
	return nil
}

type perfdataCopySource struct {
	points []domain.PerfdataPoint
	idx    int
	buf    [10]any
}

func (c *perfdataCopySource) Next() bool {
	c.idx++
	return c.idx < len(c.points)
}

func (c *perfdataCopySource) Values() ([]any, error) {
	p := c.points[c.idx]
	c.buf[0] = p.Time.UTC()
	c.buf[1] = textenc.SanitizeUTF8(p.HostName)
	c.buf[2] = textenc.SanitizeUTF8(p.ServiceDesc)
	c.buf[3] = textenc.SanitizeUTF8(p.Metric)
	c.buf[4] = p.Value
	c.buf[5] = textenc.SanitizeUTF8(p.UOM)
	c.buf[6] = p.Warn
	c.buf[7] = p.Crit
	c.buf[8] = p.Min
	c.buf[9] = p.Max
	return c.buf[:], nil
}

func (c *perfdataCopySource) Err() error { return nil }

// insertPerfdataCopyTx bulk-loads perfdata via PostgreSQL COPY FROM STDIN (tx.CopyFrom)
// and updates perfdata_metric_catalog. Used on the cursor-fenced production ingestion path.
func insertPerfdataCopyTx(ctx context.Context, tx pgx.Tx, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	src := &perfdataCopySource{points: points, idx: -1}
	if _, err := tx.CopyFrom(
		ctx,
		pgx.Identifier{"perfdata_points"},
		[]string{"time", "host_name", "service_desc", "metric", "value", "uom", "warn", "crit", "min_val", "max_val"},
		src,
	); err != nil {
		return err
	}
	return upsertMetricCatalogTx(ctx, tx, points, time.Now().UTC())
}

func insertPerfdataTx(ctx context.Context, tx pgx.Tx, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	if len(points) >= 8 {
		return insertPerfdataCopyTx(ctx, tx, points)
	}
	pg := textenc.SanitizeUTF8
	now := time.Now().UTC()
	batch := &pgx.Batch{}
	for _, p := range points {
		batch.Queue(`
			INSERT INTO perfdata_points (time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		`, p.Time.UTC(), pg(p.HostName), pg(p.ServiceDesc), pg(p.Metric), p.Value, pg(p.UOM), p.Warn, p.Crit, p.Min, p.Max)
	}
	br := tx.SendBatch(ctx, batch)
	for range points {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	if err := br.Close(); err != nil {
		return err
	}
	return upsertMetricCatalogTx(ctx, tx, points, now)
}

type metricCatalogKey struct {
	hostName    string
	serviceDesc string
	metric      string
}

func upsertMetricCatalogTx(ctx context.Context, tx pgx.Tx, points []domain.PerfdataPoint, fallbackNow time.Time) error {
	if len(points) == 0 {
		return nil
	}
	pg := textenc.SanitizeUTF8
	latest := make(map[metricCatalogKey]time.Time, len(points))
	for _, p := range points {
		ts := p.Time
		if ts.IsZero() {
			ts = fallbackNow
		}
		k := metricCatalogKey{
			hostName:    pg(p.HostName),
			serviceDesc: pg(p.ServiceDesc),
			metric:      pg(p.Metric),
		}
		if prev, ok := latest[k]; !ok || ts.After(prev) {
			latest[k] = ts
		}
	}
	keys := make([]metricCatalogKey, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].hostName != keys[j].hostName {
			return keys[i].hostName < keys[j].hostName
		}
		if keys[i].serviceDesc != keys[j].serviceDesc {
			return keys[i].serviceDesc < keys[j].serviceDesc
		}
		return keys[i].metric < keys[j].metric
	})

	hosts := make([]string, len(keys))
	svcs := make([]string, len(keys))
	metrics := make([]string, len(keys))
	seen := make([]time.Time, len(keys))
	for i, k := range keys {
		hosts[i] = k.hostName
		svcs[i] = k.serviceDesc
		metrics[i] = k.metric
		seen[i] = latest[k]
	}

	_, err := tx.Exec(ctx, `
		INSERT INTO perfdata_metric_catalog (host_name, service_desc, metric, last_seen)
		SELECT * FROM UNNEST($1::text[], $2::text[], $3::text[], $4::timestamptz[])
		ON CONFLICT (host_name, service_desc, metric) DO UPDATE
			SET last_seen = GREATEST(perfdata_metric_catalog.last_seen, EXCLUDED.last_seen)
			WHERE perfdata_metric_catalog.last_seen < EXCLUDED.last_seen - INTERVAL '15 minutes'
	`, hosts, svcs, metrics, seen)
	return err
}

func (s *Store) QueryPerfdata(ctx context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	maxPts := q.MaxPoints
	if maxPts <= 0 {
		maxPts = 240
	} else if maxPts > 1000 {
		maxPts = 1000
	}
	to := q.To
	if to.IsZero() {
		to = time.Now().UTC()
	}
	from := q.From
	if from.IsZero() {
		from = to.Add(-1 * time.Hour)
	}
	if to.Sub(from) > 24*time.Hour {
		hourly, err := s.queryPerfdataHourly(ctx, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts)
		if err != nil {
			return nil, mapPGError(err)
		}
		if len(hourly) > 0 {
			return hourly, nil
		}
	}

	spanSec := to.Sub(from).Seconds()
	if spanSec <= 0 {
		spanSec = 1
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 0.001 {
		bucketSec = 0.001
	}

	// Single-pass CTE: scans perfdata_points once (with partition pruning on time >= $4 AND time <= $5),
	// returning exact raw samples when total <= maxPts or time-bucketed AVG/MIN/MAX when total > maxPts.
	rows, err := s.pool.Query(ctx, `
		WITH matched AS (
			SELECT time, value, uom, warn, crit, min_val, max_val
			FROM perfdata_points
			WHERE host_name = $1 AND service_desc = $2 AND metric = $3
			  AND time >= $4 AND time <= $5
		),
		stats AS (
			SELECT COUNT(*) AS total FROM matched
		)
		SELECT m.time, m.value, m.uom, m.warn, m.crit, m.min_val, m.max_val
		FROM matched m, stats
		WHERE stats.total <= $6
		UNION ALL
		SELECT
			MIN(m.time)  AS time,
			AVG(m.value) AS value,
			MAX(m.uom)   AS uom,
			MAX(m.warn)  AS warn,
			MAX(m.crit)  AS crit,
			MIN(m.value) AS min_val,
			MAX(m.value) AS max_val
		FROM matched m, stats
		WHERE stats.total > $6
		GROUP BY LEAST($6 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (m.time - $4::timestamptz)) / $7)::INT))
		ORDER BY 1 ASC
	`, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts, bucketSec)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []domain.PerfdataPoint
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			return nil, err
		}
		p.HostName = q.HostName
		p.ServiceDesc = q.ServiceDesc
		p.Metric = q.Metric
		out = append(out, p)
	}
	return out, mapPGError(rows.Err())
}

// queryPerfdataHourly executes a single-pass CTE over perfdata_hourly, optionally unioning
// a live rollup of the current open hour from perfdata_points ONLY when to >= currentHour.
// Passes explicit UTC currentHour/liveFrom parameters (never NOW()) so PostgreSQL's planner
// statically prunes perfdata_points partitions. Returns nil if perfdata_hourly has no closed
// rows in range so QueryPerfdata falls back cleanly to raw points.
func (s *Store) queryPerfdataHourly(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, maxPts int) ([]domain.PerfdataPoint, error) {
	fromBucket := from.UTC().Truncate(time.Hour)
	currentHour := time.Now().UTC().Truncate(time.Hour)
	includeLive := !to.Before(currentHour)

	spanSec := to.Sub(fromBucket).Seconds()
	if spanSec <= 0 {
		spanSec = 3600
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 3600 {
		bucketSec = 3600
	}

	var (
		rows pgx.Rows
		err  error
	)
	if includeLive {
		liveFrom := currentHour
		if fromBucket.After(liveFrom) {
			liveFrom = fromBucket
		}
		rows, err = s.pool.Query(ctx, `
			WITH closed AS (
				SELECT bucket, avg_val, min_val, max_val, samples, uom, warn, crit
				FROM perfdata_hourly
				WHERE host_name = $1 AND service_desc = $2 AND metric = $3
				  AND bucket >= $4 AND bucket < $5 AND bucket <= $6
			),
			has_closed AS (
				SELECT EXISTS (SELECT 1 FROM closed) AS ok
			),
			hourly AS (
				SELECT bucket, avg_val, min_val, max_val, samples, uom, warn, crit
				FROM closed
				UNION ALL
				SELECT
					date_trunc('hour', time, 'UTC') AS bucket,
					AVG(value) AS avg_val,
					MIN(value) AS min_val,
					MAX(value) AS max_val,
					COUNT(*)::INT AS samples,
					MAX(uom) AS uom,
					MAX(warn) AS warn,
					MAX(crit) AS crit
				FROM perfdata_points
				WHERE (SELECT ok FROM has_closed)
				  AND host_name = $1 AND service_desc = $2 AND metric = $3
				  AND time >= $7 AND time <= $6
				GROUP BY date_trunc('hour', time, 'UTC'), host_name, service_desc, metric
			),
			stats AS (
				SELECT COUNT(*) AS total FROM hourly
			)
			SELECT h.bucket AS time, h.avg_val AS value, h.uom, h.warn, h.crit, h.min_val, h.max_val
			FROM hourly h, stats
			WHERE (SELECT ok FROM has_closed) AND stats.total <= $8
			UNION ALL
			SELECT
				MIN(h.bucket) AS time,
				COALESCE(SUM(h.avg_val * GREATEST(h.samples, 1)) / NULLIF(SUM(GREATEST(h.samples, 1)), 0), AVG(h.avg_val)) AS value,
				MAX(h.uom)     AS uom,
				MAX(h.warn)    AS warn,
				MAX(h.crit)    AS crit,
				MIN(h.min_val) AS min_val,
				MAX(h.max_val) AS max_val
			FROM hourly h, stats
			WHERE (SELECT ok FROM has_closed) AND stats.total > $8
			GROUP BY LEAST($8 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (h.bucket - $4::timestamptz)) / $9)::INT))
			ORDER BY 1 ASC
		`, hostName, serviceDesc, metric, fromBucket, currentHour, to, liveFrom, maxPts, bucketSec)
	} else {
		rows, err = s.pool.Query(ctx, `
			WITH hourly AS (
				SELECT bucket, avg_val, min_val, max_val, samples, uom, warn, crit
				FROM perfdata_hourly
				WHERE host_name = $1 AND service_desc = $2 AND metric = $3
				  AND bucket >= $4 AND bucket < $5 AND bucket <= $6
			),
			stats AS (
				SELECT COUNT(*) AS total FROM hourly
			)
			SELECT h.bucket AS time, h.avg_val AS value, h.uom, h.warn, h.crit, h.min_val, h.max_val
			FROM hourly h, stats
			WHERE stats.total <= $7
			UNION ALL
			SELECT
				MIN(h.bucket) AS time,
				COALESCE(SUM(h.avg_val * GREATEST(h.samples, 1)) / NULLIF(SUM(GREATEST(h.samples, 1)), 0), AVG(h.avg_val)) AS value,
				MAX(h.uom)     AS uom,
				MAX(h.warn)    AS warn,
				MAX(h.crit)    AS crit,
				MIN(h.min_val) AS min_val,
				MAX(h.max_val) AS max_val
			FROM hourly h, stats
			WHERE stats.total > $7
			GROUP BY LEAST($7 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (h.bucket - $4::timestamptz)) / $8)::INT))
			ORDER BY 1 ASC
		`, hostName, serviceDesc, metric, fromBucket, currentHour, to, maxPts, bucketSec)
	}
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []domain.PerfdataPoint
	for rows.Next() {
		var (
			p      domain.PerfdataPoint
			minVal float64
			maxVal float64
		)
		if err := rows.Scan(&p.Time, &p.Value, &p.UOM, &p.Warn, &p.Crit, &minVal, &maxVal); err != nil {
			return nil, err
		}
		p.HostName = hostName
		p.ServiceDesc = serviceDesc
		p.Metric = metric
		p.Min = &minVal
		p.Max = &maxVal
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, mapPGError(err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// ListPerfdataMetrics reads exclusively from the maintained perfdata_metric_catalog
// (never scanning multi-partition perfdata_points or perfdata_hourly on empty results).
func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric
		FROM perfdata_metric_catalog
		WHERE host_name = $1 AND service_desc = $2
		ORDER BY metric ASC
	`, hostName, serviceDesc)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, mapPGError(rows.Err())
}

// EachRawPerfdata implements store.RawPerfdataReader, streaming raw perfdata samples directly
// from perfdata_points without hourly rollup substitution or chart downsampling.
func (s *Store) EachRawPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []domain.PerfdataPoint) error) error {
	if from.IsZero() {
		from = time.Unix(0, 0).UTC()
	} else {
		from = from.UTC()
	}
	if to.IsZero() {
		to = time.Now().UTC().Add(time.Minute)
	} else {
		to = to.UTC()
	}
	rows, err := s.pool.Query(ctx, `
		SELECT time, value, uom, warn, crit, min_val, max_val
		FROM perfdata_points
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3
		  AND time >= $4 AND time <= $5
		ORDER BY time ASC
	`, hostName, serviceDesc, metric, from, to)
	if err != nil {
		return mapPGError(err)
	}
	defer rows.Close()

	const batchSize = 1000
	batch := make([]domain.PerfdataPoint, 0, batchSize)
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			return mapPGError(err)
		}
		p.HostName = hostName
		p.ServiceDesc = serviceDesc
		p.Metric = metric
		batch = append(batch, p)
		if len(batch) >= batchSize {
			if err := fn(batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}
	if err := rows.Err(); err != nil {
		return mapPGError(err)
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// EachHourlyPerfdata implements store.HourlyPerfdataCopier.
func (s *Store) EachHourlyPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []store.HourlyPerfdataBucket) error) error {
	if from.IsZero() {
		from = time.Unix(0, 0).UTC()
	} else {
		from = from.UTC().Truncate(time.Hour)
	}
	if to.IsZero() {
		to = time.Now().UTC().Add(time.Hour)
	} else {
		to = to.UTC()
	}
	rows, err := s.pool.Query(ctx, `
		SELECT bucket, avg_val, min_val, max_val, samples, uom, warn, crit
		FROM perfdata_hourly
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3
		  AND bucket >= $4 AND bucket <= $5
		ORDER BY bucket ASC
	`, hostName, serviceDesc, metric, from, to)
	if err != nil {
		return mapPGError(err)
	}
	defer rows.Close()

	const batchSize = 500
	batch := make([]store.HourlyPerfdataBucket, 0, batchSize)
	for rows.Next() {
		var b store.HourlyPerfdataBucket
		if err := rows.Scan(&b.Bucket, &b.AvgVal, &b.MinVal, &b.MaxVal, &b.Samples, &b.UOM, &b.Warn, &b.Crit); err != nil {
			return mapPGError(err)
		}
		b.HostName = hostName
		b.ServiceDesc = serviceDesc
		b.Metric = metric
		batch = append(batch, b)
		if len(batch) >= batchSize {
			if err := fn(batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}
	if err := rows.Err(); err != nil {
		return mapPGError(err)
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// UpsertHourlyPerfdata implements store.HourlyPerfdataCopier.
func (s *Store) UpsertHourlyPerfdata(ctx context.Context, buckets []store.HourlyPerfdataBucket) error {
	if len(buckets) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mapPGError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	pg := textenc.SanitizeUTF8
	const batchChunk = 500
	ptsForCatalog := make([]domain.PerfdataPoint, len(buckets))
	for i, b := range buckets {
		ptsForCatalog[i] = domain.PerfdataPoint{
			Time:        b.Bucket.UTC(),
			HostName:    b.HostName,
			ServiceDesc: b.ServiceDesc,
			Metric:      b.Metric,
		}
	}
	for start := 0; start < len(buckets); start += batchChunk {
		end := min(start+batchChunk, len(buckets))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			b := buckets[i]
			batch.Queue(`
				INSERT INTO perfdata_hourly (bucket, host_name, service_desc, metric, avg_val, min_val, max_val, samples, uom, warn, crit)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
				ON CONFLICT (bucket, host_name, service_desc, metric) DO UPDATE SET
					avg_val = EXCLUDED.avg_val,
					min_val = EXCLUDED.min_val,
					max_val = EXCLUDED.max_val,
					samples = EXCLUDED.samples,
					uom = EXCLUDED.uom,
					warn = EXCLUDED.warn,
					crit = EXCLUDED.crit
				WHERE EXCLUDED.samples >= perfdata_hourly.samples
			`, b.Bucket.UTC().Truncate(time.Hour), pg(b.HostName), pg(b.ServiceDesc), pg(b.Metric), b.AvgVal, b.MinVal, b.MaxVal, max(b.Samples, 1), pg(b.UOM), b.Warn, b.Crit)
		}
		br := tx.SendBatch(ctx, batch)
		for range end - start {
			if _, execErr := br.Exec(); execErr != nil {
				_ = br.Close()
				return mapPGError(execErr)
			}
		}
		if err := br.Close(); err != nil {
			return mapPGError(err)
		}
	}
	if err := upsertMetricCatalogTx(ctx, tx, ptsForCatalog, time.Now().UTC()); err != nil {
		return mapPGError(err)
	}
	return mapPGError(tx.Commit(ctx))
}
