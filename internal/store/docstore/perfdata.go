// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/lru"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// A measurement has for key the hash of its series, which is a metric of a host or service,
// followed by its time. Receiving it twice changes nothing. Its group is the hour, to sum up and to
// delete by hour. The names of the metrics are in metricTable.

func seriesKey(host, desc, metric string) string { return hashKey(host, desc, metric) }

func objectKey(host, desc string) string { return hashKey(host, desc) }

const (
	hasWarn byte = 1 << iota
	hasCrit
	hasMin
	hasMax
)

func encodePoint(p *domain.PerfdataPoint) []byte {
	out := make([]byte, 1, 9+4*8+len(p.UOM))
	out = binary.LittleEndian.AppendUint64(out, math.Float64bits(p.Value))
	for i, v := range []*float64{p.Warn, p.Crit, p.Min, p.Max} {
		if v != nil {
			out[0] |= 1 << i
			out = binary.LittleEndian.AppendUint64(out, math.Float64bits(*v))
		}
	}
	return append(out, p.UOM...)
}

var errTruncated = errors.New("read a measurement: truncated document")

func decodePoint(key string, body []byte) (domain.PerfdataPoint, error) {
	p := domain.PerfdataPoint{}
	if len(key) != hashSize+8 || len(body) < 9 {
		return p, errTruncated
	}
	flags, rest := body[0], body[1:]
	next := func() float64 {
		v := math.Float64frombits(binary.LittleEndian.Uint64(rest))
		rest = rest[8:]
		return v
	}
	p.Time, p.Value = readTimeKey(key[hashSize:]), next()
	for _, f := range []struct {
		flag  byte
		field **float64
	}{{hasWarn, &p.Warn}, {hasCrit, &p.Crit}, {hasMin, &p.Min}, {hasMax, &p.Max}} {
		if flags&f.flag != 0 {
			if len(rest) < 8 {
				return p, errTruncated
			}
			*f.field = new(next())
		}
	}
	p.UOM = string(rest)
	return p, nil
}

func encodeHour(h *memory.HourlyPoint) []byte {
	return append(binary.AppendUvarint(nil, uint64(h.Samples)), encodePoint(&h.PerfdataPoint)...) //nolint:gosec // a count
}

func decodeHour(key string, body []byte) (h memory.HourlyPoint, err error) {
	samples, n := binary.Uvarint(body)
	if n <= 0 {
		return h, errTruncated
	}
	h.Samples = int(samples) //nolint:gosec // written by encodeHour
	h.PerfdataPoint, err = decodePoint(key, body[n:])
	return h, err
}

type metricDoc struct {
	HostName    string    `json:"host_name"`
	ServiceDesc string    `json:"service_desc,omitempty"`
	Metric      string    `json:"metric"`
	LastSeen    time.Time `json:"last_seen"`
}

// metricRefresh is how old the last time a metric was seen may be in the database.
const (
	metricRefresh         = 12 * time.Hour
	maxMetricCacheEntries = 100_000
)

// metricCache remembers which metrics are in the database, and when each was last seen, as the
// keys of their documents and the group they are in.
type metricCache struct {
	mu   sync.Mutex
	seen *lru.Cache[string, string]
}

func (c *metricCache) remember(seen map[string]string) {
	if len(seen) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = lru.New[string, string](maxMetricCacheEntries)
	}
	for key, group := range seen {
		c.seen.Put(key, group)
	}
}

func (c *metricCache) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = nil
}

// stale returns the metrics whose last time is worth writing.
func (c *metricCache) stale(metrics map[string]metricDoc) (keys []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, m := range metrics {
		var (
			group string
			ok    bool
		)
		if c.seen != nil {
			group, ok = c.seen.Get(key)
		}
		if !ok || m.LastSeen.Sub(readTimeKey(group)) > metricRefresh {
			keys = append(keys, key)
		}
	}
	return keys
}

// writePerfdata writes measurements, and returns the metrics to remember once they are committed.
func (s *Store) writePerfdata(ctx context.Context, u *unit, points []domain.PerfdataPoint) (map[string]string, error) {
	if len(points) == 0 {
		return nil, nil
	}
	metrics := make(map[string]metricDoc)
	for i := range points {
		p := &points[i]
		u.put(perfdataTable, Doc{
			Key: seriesKey(p.HostName, p.ServiceDesc, p.Metric) + timeKey(p.Time), Group: hourKey(p.Time), Body: encodePoint(p),
		})
		key := objectKey(p.HostName, p.ServiceDesc) + hashKey(p.Metric)
		if m, ok := metrics[key]; !ok || p.Time.After(m.LastSeen) {
			metrics[key] = metricDoc{p.HostName, p.ServiceDesc, p.Metric, p.Time.UTC()}
		}
	}
	stale := s.perf.stale(metrics)
	if err := u.load(ctx, metricTable, stale...); err != nil {
		return nil, err
	}
	seen := make(map[string]string, len(stale))
	for _, key := range stale {
		m := metrics[key]
		held, exists, err := getJSON[metricDoc](ctx, u, metricTable, key)
		if err != nil {
			return nil, err
		}
		if exists && !m.LastSeen.After(held.LastSeen) {
			seen[key] = hourKey(held.LastSeen)
			continue
		}
		seen[key] = hourKey(m.LastSeen)
		if err := putJSON(u, metricTable, key, seen[key], m); err != nil {
			return nil, err
		}
	}
	return seen, nil
}

// InsertPerfdata implements store.PerfdataStore.
func (s *Store) InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return ctx.Err()
	}
	return s.apply(ctx, func(m *memory.Store) error { return m.InsertPerfdata(ctx, points) })
}

// ListPerfdataMetrics implements store.PerfdataStore.
func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	object := objectKey(hostName, serviceDesc)
	docs, err := readAll[metricDoc](ctx, s.eng, metricTable, Range{
		From: object + strings.Repeat("\x00", hashSize), To: object + strings.Repeat("\xff", hashSize),
	})
	var out []string
	for _, d := range docs {
		out = append(out, d.Metric)
	}
	slices.Sort(out)
	return out, err
}

func readSeries[T any](ctx context.Context, r Reader, t Table, series string, from, to time.Time, decode func(string, []byte) (T, error)) ([]T, error) {
	var out []T
	err := each(ctx, r, t, Range{From: series + timeKey(from), To: series + timeKey(to.Add(1))}, func(d Doc) (bool, error) {
		v, err := decode(d.Key, d.Body)
		out = append(out, v)
		return true, err
	})
	return out, err
}

// QueryPerfdata implements store.PerfdataStore.
func (s *Store) QueryPerfdata(ctx context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	now := time.Now().UTC()
	if q.To.IsZero() {
		q.To = now
	}
	if q.From.IsZero() {
		q.From = q.To.Add(-time.Hour)
	}
	series, from := seriesKey(q.HostName, q.ServiceDesc, q.Metric), q.From
	var hours []memory.HourlyPoint
	if q.To.Sub(q.From) > 24*time.Hour {
		var err error
		if hours, err = readSeries(ctx, s.eng, hourlyTable, series, q.From.Truncate(time.Hour), q.To, decodeHour); err != nil {
			return nil, err
		}
		for i := range hours {
			hours[i].HostName, hours[i].ServiceDesc, hours[i].Metric = q.HostName, q.ServiceDesc, q.Metric
		}
		// The hours that are over are summed up already: only the current one is missing.
		if thisHour := now.Truncate(time.Hour); len(hours) > 0 && hours[0].Time.Before(thisHour) && from.Before(thisHour) {
			from = thisHour
		}
	}
	var points []domain.PerfdataPoint
	if !from.After(q.To) {
		var err error
		if points, err = readSeries(ctx, s.eng, perfdataTable, series, from, q.To, decodePoint); err != nil {
			return nil, err
		}
	}
	return memory.QueryMetric(ctx, q, points, hours)
}

// EachRawPerfdata implements store.RawPerfdataReader, streaming raw perfdata samples directly
// from perfdataTable without hourly rollup substitution or downsampling.
func (s *Store) EachRawPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []domain.PerfdataPoint) error) error {
	series := seriesKey(hostName, serviceDesc, metric)
	rng := Range{
		From: series + timeKey(minKeyTime),
		To:   series + timeKey(maxKeyTime),
	}
	if !from.IsZero() {
		rng.From = series + timeKey(from.UTC())
	}
	if !to.IsZero() {
		rng.To = series + timeKey(to.UTC().Add(1))
	}
	const batchSize = 1000
	batch := make([]domain.PerfdataPoint, 0, batchSize)
	err := each(ctx, s.eng, perfdataTable, rng, func(d Doc) (bool, error) {
		p, err := decodePoint(d.Key, d.Body)
		if err != nil {
			return false, err
		}
		p.HostName = hostName
		p.ServiceDesc = serviceDesc
		p.Metric = metric
		batch = append(batch, p)
		if len(batch) >= batchSize {
			if err := fn(batch); err != nil {
				return false, err
			}
			batch = batch[:0]
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// EachHourlyPerfdata implements store.HourlyPerfdataCopier.
func (s *Store) EachHourlyPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []store.HourlyPerfdataBucket) error) error {
	series := seriesKey(hostName, serviceDesc, metric)
	rng := Range{
		From: series + timeKey(minKeyTime),
		To:   series + timeKey(maxKeyTime),
	}
	if !from.IsZero() {
		rng.From = series + timeKey(from.UTC().Truncate(time.Hour))
	}
	if !to.IsZero() {
		rng.To = series + timeKey(to.UTC().Add(1))
	}
	const batchSize = 500
	batch := make([]store.HourlyPerfdataBucket, 0, batchSize)
	err := each(ctx, s.eng, hourlyTable, rng, func(d Doc) (bool, error) {
		h, err := decodeHour(d.Key, d.Body)
		if err != nil {
			return false, err
		}
		minVal, maxVal := h.Value, h.Value
		if h.Min != nil {
			minVal = *h.Min
		}
		if h.Max != nil {
			maxVal = *h.Max
		}
		batch = append(batch, store.HourlyPerfdataBucket{
			Bucket:      h.Time.UTC(),
			HostName:    hostName,
			ServiceDesc: serviceDesc,
			Metric:      metric,
			AvgVal:      h.Value,
			MinVal:      minVal,
			MaxVal:      maxVal,
			Samples:     max(h.Samples, 1),
			UOM:         h.UOM,
			Warn:        h.Warn,
			Crit:        h.Crit,
		})
		if len(batch) >= batchSize {
			if err := fn(batch); err != nil {
				return false, err
			}
			batch = batch[:0]
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// UpsertHourlyPerfdata implements store.HourlyPerfdataCopier.
func (s *Store) UpsertHourlyPerfdata(ctx context.Context, buckets []store.HourlyPerfdataBucket) error {
	if len(buckets) == 0 {
		return ctx.Err()
	}
	// Group by hour bucket and update hourlyTable + metricTable cleanly.
	byGroup := make(map[string]map[string]memory.HourlyPoint)
	metrics := make(map[string]metricDoc)
	for _, hb := range buckets {
		bkt := hb.Bucket.UTC().Truncate(time.Hour)
		group := hourKey(bkt)
		key := seriesKey(hb.HostName, hb.ServiceDesc, hb.Metric) + timeKey(bkt)
		minV, maxV := hb.MinVal, hb.MaxVal
		hp := memory.HourlyPoint{
			PerfdataPoint: domain.PerfdataPoint{
				Time:        bkt,
				HostName:    hb.HostName,
				ServiceDesc: hb.ServiceDesc,
				Metric:      hb.Metric,
				Value:       hb.AvgVal,
				UOM:         hb.UOM,
				Warn:        hb.Warn,
				Crit:        hb.Crit,
				Min:         &minV,
				Max:         &maxV,
			},
			Samples: max(hb.Samples, 1),
		}
		if byGroup[group] == nil {
			byGroup[group] = make(map[string]memory.HourlyPoint)
		}
		byGroup[group][key] = hp
		mKey := objectKey(hb.HostName, hb.ServiceDesc) + hashKey(hb.Metric)
		if m, ok := metrics[mKey]; !ok || bkt.After(m.LastSeen) {
			metrics[mKey] = metricDoc{hb.HostName, hb.ServiceDesc, hb.Metric, bkt}
		}
	}
	for group, hours := range byGroup {
		if _, err := s.writeHours(ctx, group, hours, false); err != nil {
			return err
		}
	}
	stale := s.perf.stale(metrics)
	if len(stale) == 0 {
		return nil
	}
	var seen map[string]string
	err := s.update(ctx, "", func(u *unit) error {
		if err := u.load(ctx, metricTable, stale...); err != nil {
			return err
		}
		seen = make(map[string]string, len(stale))
		for _, key := range stale {
			m := metrics[key]
			held, exists, err := getJSON[metricDoc](ctx, u, metricTable, key)
			if err != nil {
				return err
			}
			if exists && !m.LastSeen.After(held.LastSeen) {
				seen[key] = hourKey(held.LastSeen)
				continue
			}
			seen[key] = hourKey(m.LastSeen)
			if err := putJSON(u, metricTable, key, seen[key], m); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.perf.remember(seen)
	}
	return err
}

// rollUp sums up hour by hour the measurements taken from a time until another. An hour before
// settled may be missing measurements that were deleted: what it holds already is kept.
func (s *Store) rollUp(ctx context.Context, from, until, settled time.Time) (written int64, err error) {
	for group := hourKey(from); ; {
		if group, err = s.eng.FirstGroup(ctx, perfdataTable, group); err != nil || group == "" || group >= hourKey(until) {
			return written, err
		}
		n, err := s.rollUpHour(ctx, group, readTimeKey(group).Before(settled))
		written += n
		if err != nil {
			return written, err
		}
		group = hourKey(readTimeKey(group).Add(time.Hour))
	}
}

const rollUpBatch = 500

func (s *Store) rollUpHour(ctx context.Context, hour string, settled bool) (written int64, err error) {
	var (
		series  string
		points  []domain.PerfdataPoint
		pending = make(map[string]memory.HourlyPoint, rollUpBatch)
	)
	flush := func() error {
		n, err := s.writeHours(ctx, hour, pending, settled)
		written += n
		clear(pending)
		return err
	}
	finish := func() error {
		for _, h := range memory.RollUp(points) {
			pending[series+timeKey(h.Time)] = h
		}
		points = points[:0]
		if len(pending) < rollUpBatch {
			return nil
		}
		return flush()
	}
	err = each(ctx, s.eng, perfdataTable, Range{Group: hour}, func(d Doc) (bool, error) {
		p, err := decodePoint(d.Key, d.Body)
		if err != nil {
			return false, err
		}
		if d.Key[:hashSize] != series {
			if err := finish(); err != nil {
				return false, err
			}
			series = d.Key[:hashSize]
		}
		points = append(points, p)
		return true, nil
	})
	if err != nil {
		return written, err
	}
	if err := finish(); err != nil {
		return written, err
	}
	return written, flush()
}

func (s *Store) writeHours(ctx context.Context, group string, hours map[string]memory.HourlyPoint, settled bool) (written int64, err error) {
	if len(hours) == 0 {
		return 0, nil
	}
	keys := make([]string, 0, len(hours))
	for key := range hours {
		keys = append(keys, key)
	}
	err = s.update(ctx, "", func(u *unit) error {
		written = 0
		if err := u.load(ctx, hourlyTable, keys...); err != nil {
			return err
		}
		for _, key := range keys {
			next := hours[key]
			raw, exists, err := u.body(ctx, hourlyTable, key)
			if err != nil {
				return err
			}
			if exists {
				held, err := decodeHour(key, raw)
				if err != nil {
					return err
				}
				if settled || !next.Improves(held) {
					continue
				}
			}
			u.put(hourlyTable, Doc{Key: key, Group: group, Body: encodeHour(&next)})
			written++
		}
		return nil
	})
	return written, err
}
