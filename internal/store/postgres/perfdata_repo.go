// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

func validateFiniteFloatPtr(field string, p *float64) error {
	if p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0)) {
		return fmt.Errorf("%w: perfdata %s must be finite (got %v)", store.ErrValidation, field, *p)
	}
	return nil
}

func validatePerfdataPoints(points []domain.PerfdataPoint) error {
	for _, p := range points {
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := insertPerfdataTx(ctx, tx, points); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type perfdataCopySource struct {
	points []domain.PerfdataPoint
	now    time.Time
	idx    int
	buf    [10]any
}

func (c *perfdataCopySource) Next() bool {
	c.idx++
	return c.idx < len(c.points)
}

func (c *perfdataCopySource) Values() ([]any, error) {
	p := c.points[c.idx]
	ts := p.Time
	if ts.IsZero() {
		ts = c.now
	}
	c.buf[0] = ts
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

func insertPerfdataTx(ctx context.Context, tx pgx.Tx, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	pg := textenc.SanitizeUTF8
	now := time.Now().UTC()
	if len(points) >= 8 {
		src := &perfdataCopySource{points: points, now: now, idx: -1}
		if _, err := tx.CopyFrom(
			ctx,
			pgx.Identifier{"perfdata_points"},
			[]string{"time", "host_name", "service_desc", "metric", "value", "uom", "warn", "crit", "min_val", "max_val"},
			src,
		); err != nil {
			return err
		}
	} else {
		batch := &pgx.Batch{}
		for _, p := range points {
			ts := p.Time
			if ts.IsZero() {
				ts = now
			}
			batch.Queue(`
				INSERT INTO perfdata_points (time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			`, ts, pg(p.HostName), pg(p.ServiceDesc), pg(p.Metric), p.Value, pg(p.UOM), p.Warn, p.Crit, p.Min, p.Max)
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
			return nil, err
		}
		if len(hourly) > 0 {
			return hourly, nil
		}
	}

	rows, err := s.pool.Query(ctx, `
		SELECT time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val
		FROM perfdata_points
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3 AND time >= $4 AND time <= $5
		ORDER BY time ASC
		LIMIT $6
	`, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts+1)
	if err != nil {
		return nil, err
	}
	var out []domain.PerfdataPoint
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.HostName, &p.ServiceDesc, &p.Metric, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(out) <= maxPts {
		return out, nil
	}

	spanSec := to.Sub(from).Seconds()
	if spanSec <= 0 {
		spanSec = 1
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 0.001 {
		bucketSec = 0.001
	}
	dsRows, err := s.pool.Query(ctx, `
		SELECT
			MIN(time)  AS bucket_time,
			AVG(value) AS avg_val,
			MIN(value) AS min_val,
			MAX(value) AS max_val,
			MAX(uom)   AS uom,
			MAX(warn)  AS warn,
			MAX(crit)  AS crit
		FROM perfdata_points
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3
		  AND time >= $4 AND time <= $5
		GROUP BY LEAST($6 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (time - $4::timestamptz)) / $7)::INT))
		ORDER BY 1 ASC
	`, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts, bucketSec)
	if err != nil {
		return nil, err
	}
	defer dsRows.Close()

	downsampled := make([]domain.PerfdataPoint, 0, maxPts)
	for dsRows.Next() {
		var (
			p      domain.PerfdataPoint
			minVal float64
			maxVal float64
		)
		if err := dsRows.Scan(&p.Time, &p.Value, &minVal, &maxVal, &p.UOM, &p.Warn, &p.Crit); err != nil {
			return nil, err
		}
		p.HostName = q.HostName
		p.ServiceDesc = q.ServiceDesc
		p.Metric = q.Metric
		p.Min = &minVal
		p.Max = &maxVal
		downsampled = append(downsampled, p)
	}
	return downsampled, dsRows.Err()
}

// queryPerfdataHourly unions rolled-up perfdata_hourly rows with a live rollup of
// the current open hour from perfdata_points so >24h charts never suffer a 60m tail gap.
// Returns nil if perfdata_hourly has no rows in range so callers can fall back to raw points.
func (s *Store) queryPerfdataHourly(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, maxPts int) ([]domain.PerfdataPoint, error) {
	currentHour := time.Now().UTC().Truncate(time.Hour)
	includeLive := !to.Before(currentHour)
	var rows pgx.Rows
	var err error
	if includeLive {
		rows, err = s.pool.Query(ctx, `
			WITH hourly AS (
				SELECT bucket, host_name, service_desc, metric, avg_val, min_val, max_val, samples, uom, warn, crit, 0 AS is_live
				FROM perfdata_hourly
				WHERE host_name = $1 AND service_desc = $2 AND metric = $3
				  AND bucket >= date_trunc('hour', $4::timestamptz, 'UTC')
				  AND bucket < date_trunc('hour', NOW(), 'UTC')
				  AND bucket <= $5
				UNION ALL
				SELECT
					date_trunc('hour', time, 'UTC') AS bucket,
					host_name,
					service_desc,
					metric,
					AVG(value) AS avg_val,
					MIN(value) AS min_val,
					MAX(value) AS max_val,
					COUNT(*)::INT AS samples,
					MAX(uom) AS uom,
					MAX(warn) AS warn,
					MAX(crit) AS crit,
					1 AS is_live
				FROM perfdata_points
				WHERE host_name = $1 AND service_desc = $2 AND metric = $3
				  AND time >= GREATEST(date_trunc('hour', $4::timestamptz, 'UTC'), date_trunc('hour', NOW(), 'UTC'))
				  AND time <= $5
				GROUP BY date_trunc('hour', time, 'UTC'), host_name, service_desc, metric
			)
			SELECT bucket, host_name, service_desc, metric, avg_val, uom, warn, crit, min_val, max_val, is_live
			FROM hourly
			ORDER BY bucket ASC
			LIMIT $6
		`, hostName, serviceDesc, metric, from, to, maxPts+1)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT bucket, host_name, service_desc, metric, avg_val, uom, warn, crit, min_val, max_val, 0 AS is_live
			FROM perfdata_hourly
			WHERE host_name = $1 AND service_desc = $2 AND metric = $3
			  AND bucket >= date_trunc('hour', $4::timestamptz, 'UTC')
			  AND bucket <= $5
			ORDER BY bucket ASC
			LIMIT $6
		`, hostName, serviceDesc, metric, from, to, maxPts+1)
	}
	if err != nil {
		return nil, err
	}
	var out []domain.PerfdataPoint
	hasClosed := false
	for rows.Next() {
		var (
			p      domain.PerfdataPoint
			isLive int
		)
		if err := rows.Scan(&p.Time, &p.HostName, &p.ServiceDesc, &p.Metric, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max, &isLive); err != nil {
			rows.Close()
			return nil, err
		}
		if isLive == 0 {
			hasClosed = true
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if !hasClosed {
		return nil, nil
	}
	if len(out) <= maxPts {
		return out, nil
	}

	fromBucket := from.UTC().Truncate(time.Hour)
	spanSec := to.Sub(fromBucket).Seconds()
	if spanSec <= 0 {
		spanSec = 3600
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 3600 {
		bucketSec = 3600
	}
	dsRows, err := s.pool.Query(ctx, `
		WITH hourly AS (
			SELECT bucket, avg_val, min_val, max_val, samples, uom, warn, crit
			FROM perfdata_hourly
			WHERE host_name = $1 AND service_desc = $2 AND metric = $3
			  AND bucket >= $4
			  AND bucket < date_trunc('hour', NOW(), 'UTC')
			  AND bucket <= $5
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
			WHERE host_name = $1 AND service_desc = $2 AND metric = $3
			  AND time >= GREATEST($4, date_trunc('hour', NOW(), 'UTC'))
			  AND time <= $5
			GROUP BY date_trunc('hour', time, 'UTC'), host_name, service_desc, metric
		)
		SELECT
			MIN(bucket) AS bucket_time,
			COALESCE(SUM(avg_val * GREATEST(samples, 1)) / NULLIF(SUM(GREATEST(samples, 1)), 0), AVG(avg_val)) AS avg_val,
			MIN(min_val) AS min_val,
			MAX(max_val) AS max_val,
			MAX(uom)     AS uom,
			MAX(warn)    AS warn,
			MAX(crit)    AS crit
		FROM hourly
		GROUP BY LEAST($6 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (bucket - $4::timestamptz)) / $7)::INT))
		ORDER BY 1 ASC
	`, hostName, serviceDesc, metric, fromBucket, to, maxPts, bucketSec)
	if err != nil {
		return nil, err
	}
	defer dsRows.Close()

	downsampled := make([]domain.PerfdataPoint, 0, maxPts)
	for dsRows.Next() {
		var (
			p      domain.PerfdataPoint
			minVal float64
			maxVal float64
		)
		if err := dsRows.Scan(&p.Time, &p.Value, &minVal, &maxVal, &p.UOM, &p.Warn, &p.Crit); err != nil {
			return nil, err
		}
		p.HostName = hostName
		p.ServiceDesc = serviceDesc
		p.Metric = metric
		p.Min = &minVal
		p.Max = &maxVal
		downsampled = append(downsampled, p)
	}
	return downsampled, dsRows.Err()
}

func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric
		FROM perfdata_metric_catalog
		WHERE host_name = $1 AND service_desc = $2
		ORDER BY metric ASC
	`, hostName, serviceDesc)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(out) > 0 {
		return out, nil
	}

	fbRows, err := s.pool.Query(ctx, `
		SELECT DISTINCT metric FROM (
			SELECT metric FROM perfdata_points WHERE host_name = $1 AND service_desc = $2
			UNION
			SELECT metric FROM perfdata_hourly WHERE host_name = $1 AND service_desc = $2
		) metrics
		ORDER BY metric ASC
	`, hostName, serviceDesc)
	if err != nil {
		return nil, err
	}
	defer fbRows.Close()
	for fbRows.Next() {
		var m string
		if err := fbRows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, fbRows.Err()
}
