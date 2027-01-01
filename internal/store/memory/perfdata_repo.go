// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
)

func secondsBetween(a, b time.Time) float64 {
	return float64(b.Unix()-a.Unix()) + float64(b.Nanosecond()-a.Nanosecond())/1e9
}

func (s *Store) insertPerfdataLocked(points []domain.PerfdataPoint, brokSource string, epoch, seq int64) error {
	if err := store.ValidatePerfdataPoints(points); err != nil {
		return err
	}
	if s.opts.Sink != nil {
		s.opts.Sink.Perfdata(points, Origin{Source: brokSource, Epoch: epoch, Seq: seq})
		return nil
	}
	for idx, p := range points {
		p.Time = p.Time.UTC()
		if brokSource != "" && seq > 0 {
			ik := perfIdempKey{
				timeUnixNano: p.Time.UnixNano(),
				source:       brokSource,
				epoch:        epoch,
				seq:          seq,
				itemIdx:      idx,
			}
			if _, exists := s.perfIdemp[ik]; exists {
				continue
			}
			s.perfIdemp[ik] = struct{}{}
		}
		sk := domain.ServiceKey{HostName: p.HostName, Description: p.ServiceDesc}
		byMetric := s.perfSeries[sk]
		if byMetric == nil {
			byMetric = make(map[string][]storedPerfPoint)
			s.perfSeries[sk] = byMetric
		}
		byMetric[p.Metric] = append(byMetric[p.Metric], toStoredPerfPoint(p))
		s.perfdataCount++
		catByMetric := s.metricCatalog[sk]
		if catByMetric == nil {
			catByMetric = make(map[string]time.Time)
			s.metricCatalog[sk] = catByMetric
		}
		if prev, ok := catByMetric[p.Metric]; !ok || p.Time.After(prev) {
			catByMetric[p.Metric] = p.Time
		}
	}
	observeMapPeak(len(s.perfSeries), &s.peakPerfSeries)
	observeMapPeak(len(s.perfIdemp), &s.peakPerfIdemp)
	observeMapPeak(len(s.metricCatalog), &s.peakMetricCatalog)

	if s.opts.MaxPerfdataPoints > 0 && s.perfdataCount > int64(s.opts.MaxPerfdataPoints) {
		s.evictExcessPerfdataLocked()
	}
	return nil
}

// quickselectInt64 returns the k-th smallest element of a in O(len(a)) average time
// using 3-way (Dutch National Flag) partitioning so duplicate timestamps stay linear.
func quickselectInt64(a []int64, k int) int64 {
	lo, hi := 0, len(a)-1
	for lo < hi {
		mid := lo + (hi-lo)/2
		// Median-of-three pivot selection.
		if a[mid] < a[lo] {
			a[lo], a[mid] = a[mid], a[lo]
		}
		if a[hi] < a[lo] {
			a[lo], a[hi] = a[hi], a[lo]
		}
		if a[hi] < a[mid] {
			a[mid], a[hi] = a[hi], a[mid]
		}
		pivot := a[mid]
		lt, i, gt := lo, lo, hi
		for i <= gt {
			if a[i] < pivot {
				a[lt], a[i] = a[i], a[lt]
				lt++
				i++
			} else if a[i] > pivot {
				a[i], a[gt] = a[gt], a[i]
				gt--
			} else {
				i++
			}
		}
		if k < lt {
			hi = lt - 1
		} else if k > gt {
			lo = gt + 1
		} else {
			return pivot
		}
	}
	return a[lo]
}

func (s *Store) evictExcessPerfdataLocked() {
	maxPts := int64(s.opts.MaxPerfdataPoints)
	if maxPts <= 0 || s.perfdataCount <= maxPts {
		return
	}
	target := maxPts
	if maxPts >= 1000 {
		target = maxPts - maxPts/20
	}
	toDrop := s.perfdataCount - target
	if toDrop <= 0 {
		return
	}
	if toDrop >= s.perfdataCount {
		clear(s.perfSeries)
		clear(s.perfIdemp)
		s.perfdataCount = 0
		s.pruneOrphanMetricCatalogLocked(nil)
		return
	}

	const (
		exactThreshold = 4096
		sampleCap      = 2048
	)

	var (
		cutoffNano int64
		tieDrop    int
	)
	if s.perfdataCount <= exactThreshold {
		ts := make([]int64, 0, s.perfdataCount)
		for _, byMetric := range s.perfSeries {
			for _, series := range byMetric {
				for _, sp := range series {
					ts = append(ts, sp.timeUnixNano)
				}
			}
		}
		cutoffNano = quickselectInt64(ts, int(toDrop))
		strictOlder := 0
		for _, v := range ts {
			if v < cutoffNano {
				strictOlder++
			}
		}
		tieDrop = max(int(toDrop)-strictOlder, 0)
	} else {
		// Bounded strided sampling avoids allocating and sorting 500k timestamps under perfMu.
		stride := max(s.perfdataCount/sampleCap, 1)
		samples := make([]int64, 0, sampleCap+16)
		var seen int64
		for _, byMetric := range s.perfSeries {
			for _, series := range byMetric {
				for _, sp := range series {
					if seen%stride == 0 {
						samples = append(samples, sp.timeUnixNano)
					}
					seen++
				}
			}
		}
		idx := min(max(int(int64(len(samples))*toDrop/s.perfdataCount), 0), len(samples)-1)
		cutoffNano = quickselectInt64(samples, idx)
		// Allow dropping ties at cutoffNano up to toDrop.
		tieDrop = int(toDrop)
	}

	var dropped int64
	var emptied []metricCatalogKey
	for sk, byMetric := range s.perfSeries {
		for metric, series := range byMetric {
			kept, pn := compactSlice(series, func(sp storedPerfPoint) bool {
				if sp.timeUnixNano < cutoffNano {
					return false
				}
				if sp.timeUnixNano == cutoffNano && tieDrop > 0 {
					tieDrop--
					return false
				}
				return true
			})
			dropped += pn
			if len(kept) == 0 {
				delete(byMetric, metric)
				emptied = append(emptied, metricCatalogKey{
					hostName:    sk.HostName,
					serviceDesc: sk.Description,
					metric:      metric,
				})
			} else {
				byMetric[metric] = kept
			}
		}
		if len(byMetric) == 0 {
			delete(s.perfSeries, sk)
		}
	}
	s.perfdataCount -= dropped
	if s.perfdataCount < 0 {
		s.perfdataCount = 0
	}

	// If sampled cutoff undershot target due to timestamp skew, trim oldest prefix from
	// series deterministically until s.perfdataCount <= target.
	for s.perfdataCount > maxPts && len(s.perfSeries) > 0 {
		stillNeed := s.perfdataCount - target
		if stillNeed <= 0 {
			break
		}
		var passDropped int64
		for sk, byMetric := range s.perfSeries {
			for metric, series := range byMetric {
				if stillNeed <= 0 {
					break
				}
				// Trim up to ceil(len(series)*stillNeed/perfdataCount) oldest points from each series.
				n := len(series)
				if n == 0 {
					delete(byMetric, metric)
					continue
				}
				dropN := max(int(int64(n)*stillNeed/max(s.perfdataCount, 1)), 1)
				if dropN > n {
					dropN = n
				}
				if int64(dropN) > stillNeed {
					dropN = int(stillNeed)
				}
				if dropN >= n {
					delete(byMetric, metric)
					emptied = append(emptied, metricCatalogKey{
						hostName:    sk.HostName,
						serviceDesc: sk.Description,
						metric:      metric,
					})
				} else {
					kept := make([]storedPerfPoint, n-dropN)
					copy(kept, series[dropN:])
					byMetric[metric] = kept
				}
				passDropped += int64(dropN)
				stillNeed -= int64(dropN)
			}
			if len(byMetric) == 0 {
				delete(s.perfSeries, sk)
			}
			if stillNeed <= 0 {
				break
			}
		}
		s.perfdataCount -= passDropped
		if passDropped == 0 {
			break
		}
	}
	if s.perfdataCount < 0 {
		s.perfdataCount = 0
	}

	for ik := range s.perfIdemp {
		if ik.timeUnixNano < cutoffNano {
			delete(s.perfIdemp, ik)
		}
	}
	if len(emptied) > 0 {
		s.pruneOrphanMetricCatalogLocked(emptied)
	}
}

// pruneOrphanMetricCatalogLocked removes metricCatalog entries that have no remaining
// raw points in s.perfSeries and no remaining buckets in s.perfdataHourly.
// Passing candidates == nil checks the entire catalog (after a full perfSeries clear).
func (s *Store) pruneOrphanMetricCatalogLocked(candidates []metricCatalogKey) {
	if len(s.metricCatalog) == 0 {
		return
	}
	observeMapPeak(len(s.metricCatalog), &s.peakMetricCatalog)

	if candidates == nil {
		if s.perfdataHourlyCount == 0 {
			clear(s.metricCatalog)
			s.metricCatalog = shrinkMapIfSparse(s.metricCatalog, &s.peakMetricCatalog)
			return
		}
		for sk, byMetric := range s.metricCatalog {
			hourlyByMetric := s.perfdataHourly[sk]
			for metric := range byMetric {
				if len(hourlyByMetric[metric]) == 0 {
					delete(byMetric, metric)
				}
			}
			if len(byMetric) == 0 {
				delete(s.metricCatalog, sk)
			}
		}
		s.metricCatalog = shrinkMapIfSparse(s.metricCatalog, &s.peakMetricCatalog)
		return
	}

	for _, mk := range candidates {
		sk := domain.ServiceKey{HostName: mk.hostName, Description: mk.serviceDesc}
		byMetric := s.metricCatalog[sk]
		if byMetric == nil {
			continue
		}
		if _, inCat := byMetric[mk.metric]; !inCat {
			continue
		}
		if len(s.perfSeries[sk][mk.metric]) > 0 || len(s.perfdataHourly[sk][mk.metric]) > 0 {
			continue
		}
		delete(byMetric, mk.metric)
		if len(byMetric) == 0 {
			delete(s.metricCatalog, sk)
		}
	}
	s.metricCatalog = shrinkMapIfSparse(s.metricCatalog, &s.peakMetricCatalog)
}

func (s *Store) InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if len(points) == 0 {
		return nil
	}
	s.perfMu.Lock()
	defer s.perfMu.Unlock()
	return s.insertPerfdataLocked(points, "", 0, 0)
}

func downsampleStoredPoints(series []storedPerfPoint, hostName, serviceDesc, metric string, from, to time.Time, maxPts int) []domain.PerfdataPoint {
	spanSec := secondsBetween(from, to)
	if spanSec <= 0 {
		spanSec = 1
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 0.001 {
		bucketSec = 0.001
	}

	type agg struct {
		minTime time.Time
		sum     float64
		minVal  float64
		maxVal  float64
		count   int
		uom     string
		warn    float64
		crit    float64
		flags   uint8
	}
	buckets := make([]agg, maxPts)
	for _, sp := range series {
		pt := time.Unix(0, sp.timeUnixNano).UTC()
		if pt.Before(from) || pt.After(to) {
			continue
		}
		idx := max(int(math.Floor(secondsBetween(from, pt)/bucketSec)), 0)
		if idx >= maxPts {
			idx = maxPts - 1
		}
		// Use actual sample values (not Nagios metric range bounds) to match PostgreSQL MIN/MAX(value).
		g := &buckets[idx]
		if g.count == 0 {
			*g = agg{
				minTime: pt,
				sum:     sp.value,
				minVal:  sp.value,
				maxVal:  sp.value,
				count:   1,
				uom:     sp.uom,
				warn:    sp.warn,
				crit:    sp.crit,
				flags:   sp.flags & (perfHasWarn | perfHasCrit),
			}
			continue
		}
		if pt.Before(g.minTime) {
			g.minTime = pt
		}
		g.sum += sp.value
		if sp.value < g.minVal {
			g.minVal = sp.value
		}
		if sp.value > g.maxVal {
			g.maxVal = sp.value
		}
		g.count++
		if sp.uom > g.uom {
			g.uom = sp.uom
		}
		if sp.flags&perfHasWarn != 0 && (g.flags&perfHasWarn == 0 || sp.warn > g.warn) {
			g.warn = sp.warn
			g.flags |= perfHasWarn
		}
		if sp.flags&perfHasCrit != 0 && (g.flags&perfHasCrit == 0 || sp.crit > g.crit) {
			g.crit = sp.crit
			g.flags |= perfHasCrit
		}
	}

	nonEmpty := 0
	for i := range buckets {
		if buckets[i].count > 0 {
			nonEmpty++
		}
	}
	out := make([]domain.PerfdataPoint, 0, nonEmpty)
	for i := range buckets {
		g := &buckets[i]
		if g.count == 0 {
			continue
		}
		minV := g.minVal
		maxV := g.maxVal
		pt := domain.PerfdataPoint{
			Time:        g.minTime,
			HostName:    hostName,
			ServiceDesc: serviceDesc,
			Metric:      metric,
			Value:       g.sum / float64(g.count),
			UOM:         g.uom,
			Min:         &minV,
			Max:         &maxV,
		}
		if g.flags&perfHasWarn != 0 {
			v := g.warn
			pt.Warn = &v
		}
		if g.flags&perfHasCrit != 0 {
			v := g.crit
			pt.Crit = &v
		}
		out = append(out, pt)
	}
	return out
}

// downsampleHourlyBuckets aggregates hourly buckets using sample-weighted average,
// MIN(min_val), and MAX(max_val) to match postgres.Store.queryPerfdataHourly.
func downsampleHourlyBuckets(bucketsIn []hourlyBucket, from, to time.Time, maxPts int) []domain.PerfdataPoint {
	spanSec := secondsBetween(from, to)
	if spanSec <= 0 {
		spanSec = 3600
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 3600 {
		bucketSec = 3600
	}

	type agg struct {
		minTime     time.Time
		weightedSum float64
		weight      int
		minVal      float64
		maxVal      float64
		uom         string
		warn        float64
		crit        float64
		flags       uint8
		host        string
		svc         string
		metric      string
	}
	groups := make([]agg, maxPts)
	for _, b := range bucketsIn {
		idx := max(int(math.Floor(secondsBetween(from, b.bucket)/bucketSec)), 0)
		if idx >= maxPts {
			idx = maxPts - 1
		}
		w := max(b.samples, 1)
		g := &groups[idx]
		if g.weight == 0 {
			*g = agg{
				minTime:     b.bucket,
				weightedSum: b.avgVal * float64(w),
				weight:      w,
				minVal:      b.minVal,
				maxVal:      b.maxVal,
				uom:         b.uom,
				warn:        b.warn,
				crit:        b.crit,
				flags:       b.flags & (perfHasWarn | perfHasCrit),
				host:        b.hostName,
				svc:         b.serviceDesc,
				metric:      b.metric,
			}
			continue
		}
		if b.bucket.Before(g.minTime) {
			g.minTime = b.bucket
		}
		g.weightedSum += b.avgVal * float64(w)
		g.weight += w
		if b.minVal < g.minVal {
			g.minVal = b.minVal
		}
		if b.maxVal > g.maxVal {
			g.maxVal = b.maxVal
		}
		if b.uom > g.uom {
			g.uom = b.uom
		}
		if b.flags&perfHasWarn != 0 && (g.flags&perfHasWarn == 0 || b.warn > g.warn) {
			g.warn = b.warn
			g.flags |= perfHasWarn
		}
		if b.flags&perfHasCrit != 0 && (g.flags&perfHasCrit == 0 || b.crit > g.crit) {
			g.crit = b.crit
			g.flags |= perfHasCrit
		}
	}

	nonEmpty := 0
	for i := range groups {
		if groups[i].weight > 0 {
			nonEmpty++
		}
	}
	out := make([]domain.PerfdataPoint, 0, nonEmpty)
	for i := range groups {
		g := &groups[i]
		if g.weight == 0 {
			continue
		}
		minV := g.minVal
		maxV := g.maxVal
		pt := domain.PerfdataPoint{
			Time:        g.minTime,
			HostName:    g.host,
			ServiceDesc: g.svc,
			Metric:      g.metric,
			Value:       g.weightedSum / float64(g.weight),
			UOM:         g.uom,
			Min:         &minV,
			Max:         &maxV,
		}
		if g.flags&perfHasWarn != 0 {
			v := g.warn
			pt.Warn = &v
		}
		if g.flags&perfHasCrit != 0 {
			v := g.crit
			pt.Crit = &v
		}
		out = append(out, pt)
	}
	return out
}

func (s *Store) QueryPerfdata(ctx context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.perfMu.RLock()
	defer s.perfMu.RUnlock()

	maxPts := q.MaxPoints
	if maxPts <= 0 {
		maxPts = 240
	} else if maxPts > 1000 {
		maxPts = 1000
	}
	now := time.Now().UTC()
	to := q.To
	if to.IsZero() {
		to = now
	}
	from := q.From
	if from.IsZero() {
		from = to.Add(-1 * time.Hour)
	}

	sk := domain.ServiceKey{HostName: q.HostName, Description: q.ServiceDesc}
	if secondsBetween(from, to) > 86400 {
		if metricHours := s.perfdataHourly[sk][q.Metric]; len(metricHours) > 0 {
			fromBucket := from.UTC().Truncate(time.Hour)
			currentHour := now.Truncate(time.Hour)
			var buckets []hourlyBucket
			hasClosed := false
			for _, b := range metricHours {
				if b.bucket.Before(fromBucket) || !b.bucket.Before(currentHour) || b.bucket.After(to) {
					continue
				}
				buckets = append(buckets, b)
				hasClosed = true
			}

			if hasClosed {
				// Union live current open-hour rollup from raw perfdata ONLY when to >= currentHour.
				if !to.Before(currentHour) {
					liveStart := currentHour
					if fromBucket.After(liveStart) {
						liveStart = fromBucket
					}
					var liveAgg *hourlyBucket
					liveSum := 0.0
					series := s.perfSeries[sk][q.Metric]
					for _, sp := range series {
						pt := time.Unix(0, sp.timeUnixNano).UTC()
						if pt.Before(liveStart) || pt.After(to) {
							continue
						}
						bktTime := pt.Truncate(time.Hour)
						if liveAgg == nil {
							liveAgg = &hourlyBucket{
								bucket:      bktTime,
								hostName:    q.HostName,
								serviceDesc: q.ServiceDesc,
								metric:      q.Metric,
								minVal:      sp.value,
								maxVal:      sp.value,
								samples:     1,
								uom:         sp.uom,
								warn:        sp.warn,
								crit:        sp.crit,
								flags:       sp.flags & (perfHasWarn | perfHasCrit),
							}
							liveSum = sp.value
							continue
						}
						liveSum += sp.value
						if sp.value < liveAgg.minVal {
							liveAgg.minVal = sp.value
						}
						if sp.value > liveAgg.maxVal {
							liveAgg.maxVal = sp.value
						}
						liveAgg.samples++
						if sp.uom > liveAgg.uom {
							liveAgg.uom = sp.uom
						}
						if sp.flags&perfHasWarn != 0 && (liveAgg.flags&perfHasWarn == 0 || sp.warn > liveAgg.warn) {
							liveAgg.warn = sp.warn
							liveAgg.flags |= perfHasWarn
						}
						if sp.flags&perfHasCrit != 0 && (liveAgg.flags&perfHasCrit == 0 || sp.crit > liveAgg.crit) {
							liveAgg.crit = sp.crit
							liveAgg.flags |= perfHasCrit
						}
					}
					if liveAgg != nil {
						liveAgg.avgVal = liveSum / float64(liveAgg.samples)
						buckets = append(buckets, *liveAgg)
					}
				}

				sort.Slice(buckets, func(i, j int) bool { return buckets[i].bucket.Before(buckets[j].bucket) })
				if len(buckets) > maxPts {
					return downsampleHourlyBuckets(buckets, fromBucket, to, maxPts), nil
				}
				out := make([]domain.PerfdataPoint, len(buckets))
				for i, b := range buckets {
					minV := b.minVal
					maxV := b.maxVal
					pt := domain.PerfdataPoint{
						Time:        b.bucket,
						HostName:    b.hostName,
						ServiceDesc: b.serviceDesc,
						Metric:      b.metric,
						Value:       b.avgVal,
						UOM:         b.uom,
						Min:         &minV,
						Max:         &maxV,
					}
					if b.flags&perfHasWarn != 0 {
						v := b.warn
						pt.Warn = &v
					}
					if b.flags&perfHasCrit != 0 {
						v := b.crit
						pt.Crit = &v
					}
					out[i] = pt
				}
				return out, nil
			}
		}
	}

	series := s.perfSeries[sk][q.Metric]
	if len(series) == 0 {
		return nil, nil
	}
	matching := 0
	for _, sp := range series {
		pt := time.Unix(0, sp.timeUnixNano).UTC()
		if pt.Before(from) || pt.After(to) {
			continue
		}
		matching++
	}
	if matching == 0 {
		return nil, nil
	}
	// Avoid cloning/converting all raw points when downsampling is required.
	if matching > maxPts {
		return downsampleStoredPoints(series, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts), nil
	}
	out := make([]domain.PerfdataPoint, 0, matching)
	for _, sp := range series {
		pt := time.Unix(0, sp.timeUnixNano).UTC()
		if pt.Before(from) || pt.After(to) {
			continue
		}
		out = append(out, sp.toDomain(q.HostName, q.ServiceDesc, q.Metric))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.perfMu.RLock()
	defer s.perfMu.RUnlock()
	byMetric := s.metricCatalog[domain.ServiceKey{HostName: hostName, Description: serviceDesc}]
	if len(byMetric) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(byMetric))
	for m := range byMetric {
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

// EachRawPerfdata implements store.RawPerfdataReader, streaming raw perfdata points
// in bounded batches without triggering >24h hourly rollups or chart downsampling.
func (s *Store) EachRawPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []domain.PerfdataPoint) error) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.perfMu.RLock()
	src := s.perfSeries[domain.ServiceKey{HostName: hostName, Description: serviceDesc}][metric]
	var matched []storedPerfPoint
	for _, sp := range src {
		pt := time.Unix(0, sp.timeUnixNano).UTC()
		if (!from.IsZero() && pt.Before(from)) || (!to.IsZero() && pt.After(to)) {
			continue
		}
		matched = append(matched, sp)
	}
	s.perfMu.RUnlock()
	if len(matched) == 0 {
		return nil
	}
	slices.SortFunc(matched, func(a, b storedPerfPoint) int {
		if a.timeUnixNano < b.timeUnixNano {
			return -1
		}
		if a.timeUnixNano > b.timeUnixNano {
			return 1
		}
		return 0
	})
	const batchSize = 1000
	batch := make([]domain.PerfdataPoint, 0, min(len(matched), batchSize))
	for _, sp := range matched {
		batch = append(batch, sp.toDomain(hostName, serviceDesc, metric))
		if len(batch) >= batchSize {
			if err := fn(batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// EachHourlyPerfdata implements store.HourlyPerfdataCopier.
func (s *Store) EachHourlyPerfdata(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, fn func(batch []store.HourlyPerfdataBucket) error) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.perfMu.RLock()
	byBucket := s.perfdataHourly[domain.ServiceKey{HostName: hostName, Description: serviceDesc}][metric]
	var matched []hourlyBucket
	for _, b := range byBucket {
		if (!from.IsZero() && b.bucket.Before(from.UTC().Truncate(time.Hour))) || (!to.IsZero() && b.bucket.After(to)) {
			continue
		}
		matched = append(matched, b)
	}
	s.perfMu.RUnlock()
	if len(matched) == 0 {
		return nil
	}
	slices.SortFunc(matched, func(a, b hourlyBucket) int { return a.bucket.Compare(b.bucket) })
	const batchSize = 500
	batch := make([]store.HourlyPerfdataBucket, 0, min(len(matched), batchSize))
	for _, b := range matched {
		hb := store.HourlyPerfdataBucket{
			Bucket:      b.bucket,
			HostName:    b.hostName,
			ServiceDesc: b.serviceDesc,
			Metric:      b.metric,
			AvgVal:      b.avgVal,
			MinVal:      b.minVal,
			MaxVal:      b.maxVal,
			Samples:     b.samples,
			UOM:         b.uom,
		}
		if b.flags&perfHasWarn != 0 {
			v := b.warn
			hb.Warn = &v
		}
		if b.flags&perfHasCrit != 0 {
			v := b.crit
			hb.Crit = &v
		}
		batch = append(batch, hb)
		if len(batch) >= batchSize {
			if err := fn(batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// UpsertHourlyPerfdata implements store.HourlyPerfdataCopier.
func (s *Store) UpsertHourlyPerfdata(ctx context.Context, buckets []store.HourlyPerfdataBucket) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if len(buckets) == 0 {
		return nil
	}
	s.perfMu.Lock()
	defer s.perfMu.Unlock()
	for _, hb := range buckets {
		bkt := hb.Bucket.UTC().Truncate(time.Hour)
		sk := domain.ServiceKey{HostName: hb.HostName, Description: hb.ServiceDesc}
		byMetric := s.perfdataHourly[sk]
		if byMetric == nil {
			byMetric = make(map[string]map[time.Time]hourlyBucket)
			s.perfdataHourly[sk] = byMetric
		}
		byBucket := byMetric[hb.Metric]
		if byBucket == nil {
			byBucket = make(map[time.Time]hourlyBucket)
			byMetric[hb.Metric] = byBucket
		}
		b := hourlyBucket{
			bucket:      bkt,
			hostName:    hb.HostName,
			serviceDesc: hb.ServiceDesc,
			metric:      hb.Metric,
			avgVal:      hb.AvgVal,
			minVal:      hb.MinVal,
			maxVal:      hb.MaxVal,
			samples:     max(hb.Samples, 1),
			uom:         hb.UOM,
		}
		if hb.Warn != nil {
			b.warn = *hb.Warn
			b.flags |= perfHasWarn
		}
		if hb.Crit != nil {
			b.crit = *hb.Crit
			b.flags |= perfHasCrit
		}
		if prev, exists := byBucket[bkt]; exists {
			if !b.improves(prev) {
				continue
			}
		} else {
			s.perfdataHourlyCount++
		}
		byBucket[bkt] = b
		catByMetric := s.metricCatalog[sk]
		if catByMetric == nil {
			catByMetric = make(map[string]time.Time)
			s.metricCatalog[sk] = catByMetric
		}
		if prev, ok := catByMetric[hb.Metric]; !ok || bkt.After(prev) {
			catByMetric[hb.Metric] = bkt
		}
	}
	observeMapPeak(len(s.perfdataHourly), &s.peakPerfdataHourly)
	observeMapPeak(len(s.metricCatalog), &s.peakMetricCatalog)
	return nil
}

func normalizeRetentionPolicy(policy store.RetentionPolicy) store.RetentionPolicy {
	return store.NormalizeRetentionPolicy(policy)
}

// staleOverrides returns the overrides older than cutoff that no longer serve: those taken back
// and those of hosts that are gone.
func (s *Store) staleOverrides(cutoff time.Time) []domain.RuntimeOverride {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	var out []domain.RuntimeOverride
	for _, o := range s.overrides {
		if !o.UpdatedAt.Before(cutoff) {
			continue
		}
		_, known := s.hosts[o.HostName]
		if o.Removed || (o.HostName != "" && !known) {
			out = append(out, o)
		}
	}
	return out
}

// hourlyAgg sums up the points of one metric during one hour.
type hourlyAgg struct {
	sum     float64
	minVal  float64
	maxVal  float64
	samples int
	uom     string
	warn    float64
	crit    float64
	flags   uint8
}

func (g hourlyAgg) with(sp storedPerfPoint) hourlyAgg {
	if g.samples == 0 {
		return hourlyAgg{
			sum: sp.value, minVal: sp.value, maxVal: sp.value, samples: 1, uom: sp.uom,
			warn: sp.warn, crit: sp.crit, flags: sp.flags & (perfHasWarn | perfHasCrit),
		}
	}
	g.sum += sp.value
	g.minVal = min(g.minVal, sp.value)
	g.maxVal = max(g.maxVal, sp.value)
	g.samples++
	g.uom = max(g.uom, sp.uom)
	if sp.flags&perfHasWarn != 0 && (g.flags&perfHasWarn == 0 || sp.warn > g.warn) {
		g.warn = sp.warn
		g.flags |= perfHasWarn
	}
	if sp.flags&perfHasCrit != 0 && (g.flags&perfHasCrit == 0 || sp.crit > g.crit) {
		g.crit = sp.crit
		g.flags |= perfHasCrit
	}
	return g
}

func (g hourlyAgg) bucket(at time.Time, sk domain.ServiceKey, metric string) hourlyBucket {
	return hourlyBucket{
		bucket: at, hostName: sk.HostName, serviceDesc: sk.Description, metric: metric,
		avgVal: g.sum / float64(g.samples), minVal: g.minVal, maxVal: g.maxVal, samples: g.samples,
		uom: g.uom, warn: g.warn, crit: g.crit, flags: g.flags,
	}
}

// improves tells whether b, computed later, says more than prev about the same hour.
func (b hourlyBucket) improves(prev hourlyBucket) bool {
	return b.samples > prev.samples || (b.samples == prev.samples && b.avgVal != prev.avgVal)
}

func (s *Store) RunRetentionMaintenance(ctx context.Context, policy store.RetentionPolicy) (domain.RetentionStats, error) {
	if err := checkCtx(ctx); err != nil {
		return domain.RetentionStats{}, err
	}
	policy = normalizeRetentionPolicy(policy)
	now := time.Now().UTC()

	perfdataCutoff := now.Add(-time.Duration(policy.PerfdataDays) * 24 * time.Hour)
	hourlyCutoff := now.Add(-time.Duration(policy.HourlyRollupDays) * 24 * time.Hour)
	historyCutoff := now.Add(-time.Duration(policy.HistoryDays) * 24 * time.Hour)
	notifCutoff := now.Add(-time.Duration(policy.NotificationDays) * 24 * time.Hour)
	auditCutoff := now.Add(-time.Duration(policy.AuditDays) * 24 * time.Hour)
	commentsCutoff := now.Add(-time.Duration(policy.CommentsDays) * 24 * time.Hour)
	currentHour := now.Truncate(time.Hour)

	// 1. Perfdata rollup + pruning under perfMu ONLY (never blocks live stateMu reads/writes).
	s.perfMu.Lock()
	rolledUp := s.rollupPerfdataLocked(policy, currentHour, perfdataCutoff, hourlyCutoff)
	pruned := s.prunePerfdataLocked(perfdataCutoff, hourlyCutoff)
	s.perfMu.Unlock()

	// 2. Append-only history/notifications/audit pruning under histMu ONLY.
	s.histMu.Lock()
	pruned += s.pruneHistoryLocked(historyCutoff, notifCutoff, auditCutoff)
	s.histMu.Unlock()

	// 3. Outbox & latest alert state pruning under outboxMu ONLY.
	s.outboxMu.Lock()
	observeMapPeak(len(s.outbox), &s.peakOutbox)
	observeMapPeak(len(s.outboxByIdemp), &s.peakOutboxByIdemp)
	observeMapPeak(len(s.outboxDispatch), &s.peakOutboxDispatch)
	observeMapPeak(len(s.alertLatestState), &s.peakAlertLatestState)
	pruned += s.pruneOutboxLocked(notifCutoff)
	s.outbox = shrinkMapIfSparse(s.outbox, &s.peakOutbox)
	s.outboxByIdemp = shrinkMapIfSparse(s.outboxByIdemp, &s.peakOutboxByIdemp)
	s.outboxDispatch = shrinkMapIfSparse(s.outboxDispatch, &s.peakOutboxDispatch)
	s.alertLatestState = shrinkMapIfSparse(s.alertLatestState, &s.peakAlertLatestState)
	s.outboxMu.Unlock()

	// 4. Operational, auth ticket, comment, discovery, snapshot & config revision pruning under opsMu ONLY.
	staleOverrides := s.staleOverrides(historyCutoff)
	s.opsMu.Lock()
	pruned += s.pruneOpsLocked(now, historyCutoff, commentsCutoff, staleOverrides)
	s.opsMu.Unlock()

	// 5. Prune stale unreferenced output dictionaries under brief stateMu.RLock -> dictMu.Lock.
	dictCutoff := now.AddDate(0, 0, -policy.OutputDictDays)
	maxAgeCutoff := now.AddDate(0, 0, -90)
	s.dictMu.RLock()
	hasDicts := len(s.outputDicts) > 0 || s.peakOutputDicts >= minShrinkMapPeak
	s.dictMu.RUnlock()
	if hasDicts {
		s.stateMu.RLock()
		s.dictMu.Lock()
		dictPruned, evictedIDs := s.pruneDictsLocked(dictCutoff, maxAgeCutoff)
		s.dictMu.Unlock()
		s.stateMu.RUnlock()
		pruned += dictPruned
		if s.outputCodec != nil {
			for _, id := range evictedIDs {
				s.outputCodec.EvictDictionary(id)
			}
		}
	}

	runAt := time.Now().UTC()
	s.perfMu.Lock()
	s.lastRunAt = &runAt
	if s.lastRollupHour == nil || currentHour.After(*s.lastRollupHour) {
		h := currentHour
		s.lastRollupHour = &h
	}
	s.prunedLastRun = pruned
	s.rolledUpLastRun = rolledUp
	s.perfMu.Unlock()

	return s.GetRetentionStats(ctx)
}

func (s *Store) rollupPerfdataLocked(policy store.RetentionPolicy, currentHour, perfdataCutoff, hourlyCutoff time.Time) int64 {
	observeMapPeak(len(s.perfSeries), &s.peakPerfSeries)
	observeMapPeak(len(s.perfIdemp), &s.peakPerfIdemp)
	observeMapPeak(len(s.metricCatalog), &s.peakMetricCatalog)
	observeMapPeak(len(s.perfdataHourly), &s.peakPerfdataHourly)

	safeUpdateBoundary := perfdataCutoff.Truncate(time.Hour).Add(time.Hour)
	rollupFrom := hourlyCutoff.Truncate(time.Hour)
	if policy.BackfillRollups {
		safeUpdateBoundary = rollupFrom
	} else if s.lastRollupHour != nil {
		incFrom := s.lastRollupHour.UTC().Truncate(time.Hour).Add(-time.Hour)
		if incFrom.After(rollupFrom) {
			rollupFrom = incFrom
		}
	}

	var rolledUp int64
	if rollupFrom.Before(currentHour) {
		// Aggregate series by series with a single reused hour map instead of one cluster-wide map.
		seriesBuckets := make(map[time.Time]hourlyAgg)
		for sk, byMetric := range s.perfSeries {
			for metric, series := range byMetric {
				clear(seriesBuckets)
				for _, sp := range series {
					pt := time.Unix(0, sp.timeUnixNano).UTC()
					if pt.Before(rollupFrom) || !pt.Before(currentHour) {
						continue
					}
					bkt := pt.Truncate(time.Hour)
					seriesBuckets[bkt] = seriesBuckets[bkt].with(sp)
				}
				for bkt, g := range seriesBuckets {
					nextBucket := g.bucket(bkt, sk, metric)
					byMetricHourly := s.perfdataHourly[sk]
					if byMetricHourly != nil {
						if prev, exists := byMetricHourly[metric][bkt]; exists {
							if bkt.Before(safeUpdateBoundary) || !nextBucket.improves(prev) {
								continue
							}
							byMetricHourly[metric][bkt] = nextBucket
							rolledUp++
							continue
						}
					}
					if byMetricHourly == nil {
						byMetricHourly = make(map[string]map[time.Time]hourlyBucket)
						s.perfdataHourly[sk] = byMetricHourly
					}
					byBucket := byMetricHourly[metric]
					if byBucket == nil {
						byBucket = make(map[time.Time]hourlyBucket)
						byMetricHourly[metric] = byBucket
					}
					byBucket[bkt] = nextBucket
					s.perfdataHourlyCount++
					rolledUp++
				}
			}
		}
	}
	observeMapPeak(len(s.perfdataHourly), &s.peakPerfdataHourly)
	return rolledUp
}

func (s *Store) prunePerfdataLocked(perfdataCutoff, hourlyCutoff time.Time) int64 {
	perfCutoffNano := perfdataCutoff.UnixNano()
	var pruned int64
	var perfPruned int64
	for sk, byMetric := range s.perfSeries {
		for metric, series := range byMetric {
			kept, pn := compactSlice(series, func(sp storedPerfPoint) bool {
				return sp.timeUnixNano >= perfCutoffNano
			})
			perfPruned += pn
			if len(kept) == 0 {
				delete(byMetric, metric)
			} else {
				byMetric[metric] = kept
			}
		}
		if len(byMetric) == 0 {
			delete(s.perfSeries, sk)
		}
	}
	s.perfdataCount -= perfPruned
	if s.perfdataCount < 0 {
		s.perfdataCount = 0
	}
	pruned += perfPruned

	for ik := range s.perfIdemp {
		if ik.timeUnixNano < perfCutoffNano {
			delete(s.perfIdemp, ik)
		}
	}

	for sk, byMetric := range s.perfdataHourly {
		for metric, byBucket := range byMetric {
			for bkt := range byBucket {
				if bkt.Before(hourlyCutoff) {
					delete(byBucket, bkt)
					s.perfdataHourlyCount--
					pruned++
				}
			}
			if len(byBucket) == 0 {
				delete(byMetric, metric)
			}
		}
		if len(byMetric) == 0 {
			delete(s.perfdataHourly, sk)
		}
	}
	if s.perfdataHourlyCount < 0 {
		s.perfdataHourlyCount = 0
	}
	if s.opts.MaxHourlyBuckets > 0 && s.perfdataHourlyCount > int64(s.opts.MaxHourlyBuckets) {
		excess := int(s.perfdataHourlyCount - int64(s.opts.MaxHourlyBuckets))
		keys := make([]hourlyKey, 0, s.perfdataHourlyCount)
		for sk, byMetric := range s.perfdataHourly {
			for metric, byBucket := range byMetric {
				for bkt := range byBucket {
					keys = append(keys, hourlyKey{
						bucket:      bkt,
						hostName:    sk.HostName,
						serviceDesc: sk.Description,
						metric:      metric,
					})
				}
			}
		}
		slices.SortFunc(keys, func(a, b hourlyKey) int {
			if cmp := a.bucket.Compare(b.bucket); cmp != 0 {
				return cmp
			}
			if a.hostName != b.hostName {
				if a.hostName < b.hostName {
					return -1
				}
				return 1
			}
			if a.serviceDesc != b.serviceDesc {
				if a.serviceDesc < b.serviceDesc {
					return -1
				}
				return 1
			}
			if a.metric < b.metric {
				return -1
			}
			if a.metric > b.metric {
				return 1
			}
			return 0
		})
		evictedMetrics := make([]metricCatalogKey, 0, excess)
		for i := range excess {
			k := keys[i]
			sk := domain.ServiceKey{HostName: k.hostName, Description: k.serviceDesc}
			if byMetric := s.perfdataHourly[sk]; byMetric != nil {
				if byBucket := byMetric[k.metric]; byBucket != nil {
					delete(byBucket, k.bucket)
					s.perfdataHourlyCount--
					if len(byBucket) == 0 {
						delete(byMetric, k.metric)
					}
				}
				if len(byMetric) == 0 {
					delete(s.perfdataHourly, sk)
				}
			}
			evictedMetrics = append(evictedMetrics, metricCatalogKey{
				hostName:    k.hostName,
				serviceDesc: k.serviceDesc,
				metric:      k.metric,
			})
			pruned++
		}
		s.pruneOrphanMetricCatalogLocked(evictedMetrics)
	}
	for sk, byMetric := range s.metricCatalog {
		for metric, lastSeen := range byMetric {
			if lastSeen.Before(hourlyCutoff) {
				delete(byMetric, metric)
				pruned++
			}
		}
		if len(byMetric) == 0 {
			delete(s.metricCatalog, sk)
		}
	}
	s.perfIdemp = shrinkMapIfSparse(s.perfIdemp, &s.peakPerfIdemp)
	s.perfdataHourly = shrinkMapIfSparse(s.perfdataHourly, &s.peakPerfdataHourly)
	s.perfSeries = shrinkMapIfSparse(s.perfSeries, &s.peakPerfSeries)
	s.metricCatalog = shrinkMapIfSparse(s.metricCatalog, &s.peakMetricCatalog)
	return pruned
}

func (s *Store) pruneHistoryLocked(historyCutoff, notifCutoff, auditCutoff time.Time) int64 {
	observeMapPeak(len(s.historyIdemp), &s.peakHistoryIdemp)
	observeMapPeak(len(s.notifIdemp), &s.peakNotifIdemp)
	var pruned, n int64
	s.history, n = compactSlice(s.history, func(e domain.StateHistoryEntry) bool {
		return !e.OccurredAt.Before(historyCutoff)
	})
	pruned += n
	for ik, occ := range s.historyIdemp {
		if occ.Before(historyCutoff) {
			delete(s.historyIdemp, ik)
		}
	}

	s.notifications, n = compactSlice(s.notifications, func(entry store.NotificationLogEntry) bool {
		return !entry.OccurredAt.Before(notifCutoff)
	})
	pruned += n
	for ik, occ := range s.notifIdemp {
		if occ.Before(notifCutoff) {
			delete(s.notifIdemp, ik)
		}
	}

	s.audit, n = compactSlice(s.audit, func(a domain.AuditEntry) bool {
		return !a.OccurredAt.Before(auditCutoff)
	})
	pruned += n
	s.historyIdemp = shrinkMapIfSparse(s.historyIdemp, &s.peakHistoryIdemp)
	s.notifIdemp = shrinkMapIfSparse(s.notifIdemp, &s.peakNotifIdemp)
	return pruned
}

func (s *Store) pruneOpsLocked(now, historyCutoff, commentsCutoff time.Time, staleOverrides []domain.RuntimeOverride) int64 {
	observeMapPeak(len(s.comments), &s.peakComments)
	observeMapPeak(len(s.overrides), &s.peakOverrides)
	var pruned, n int64
	for _, stale := range staleOverrides {
		if held, ok := s.overrides[stale.Key()]; ok && held.UpdatedAt.Equal(stale.UpdatedAt) {
			delete(s.overrides, stale.Key())
			s.changed(KindOverride, overrideRecordKey(stale.Key()))
			pruned++
		}
	}
	observeMapPeak(len(s.downtimes), &s.peakDowntimes)
	observeMapPeak(len(s.contactDowntimes), &s.peakContactDowntimes)
	observeMapPeak(len(s.acks), &s.peakAcks)
	observeMapPeak(len(s.oidcStates), &s.peakOIDCStates)
	observeMapPeak(len(s.sseTickets), &s.peakSSETickets)
	for id, c := range s.comments {
		if !c.Persistent && c.CreatedAt.Before(commentsCutoff) {
			delete(s.comments, id)
			s.changed(KindComment, id)
			pruned++
		}
	}
	for id, d := range s.downtimes {
		if d.EndTime.Before(historyCutoff) && d.ExpiresAt().Before(historyCutoff) {
			delete(s.downtimes, id)
			s.changed(KindDowntime, id)
			pruned++
		}
	}
	for id, cd := range s.contactDowntimes {
		if cd.EndTime.Before(historyCutoff) {
			delete(s.contactDowntimes, id)
			s.changed(KindContactDowntime, id)
			pruned++
		}
	}
	for id, a := range s.acks {
		if (!a.Active && a.CreatedAt.Before(historyCutoff)) || (a.ExpiresAt != nil && a.ExpiresAt.Before(historyCutoff)) {
			delete(s.acks, id)
			s.changed(KindAcknowledgement, id)
			pruned++
		}
	}
	for stKey, stVal := range s.oidcStates {
		if stVal.ExpiresAt.Before(now) {
			delete(s.oidcStates, stKey)
			pruned++
		}
	}
	for tk, tv := range s.sseTickets {
		if tv.ExpiresAt.Before(now) {
			delete(s.sseTickets, tk)
			pruned++
		}
	}

	s.discoveryRuns, n = compactSlice(s.discoveryRuns, func(r domain.DiscoveryRun) bool {
		return !r.StartedAt.Before(historyCutoff)
	})
	pruned += n

	if len(s.snapshots) > 0 {
		latestIdx := 0
		for i := 1; i < len(s.snapshots); i++ {
			cur := s.snapshots[i]
			best := s.snapshots[latestIdx]
			if cur.LoadedAt.After(best.LoadedAt) || (cur.LoadedAt.Equal(best.LoadedAt) && cur.ID > best.ID) {
				latestIdx = i
			}
		}
		latestID := s.snapshots[latestIdx].ID
		s.snapshots, n = compactSlice(s.snapshots, func(sn domain.ConfigSnapshot) bool {
			return sn.ID == latestID || !sn.LoadedAt.Before(historyCutoff)
		})
		pruned += n
	}

	if len(s.configRevisions) > 0 {
		const keepPerPath = 5
		keepIDs := make(map[int64]struct{}, len(s.configRevisions))
		byPath := make(map[string][]domain.ConfigRevision)
		for _, rev := range s.configRevisions {
			byPath[rev.Path] = append(byPath[rev.Path], rev)
		}
		for _, revs := range byPath {
			sort.Slice(revs, func(i, j int) bool {
				if !revs[i].CreatedAt.Equal(revs[j].CreatedAt) {
					return revs[i].CreatedAt.After(revs[j].CreatedAt)
				}
				return revs[i].ID > revs[j].ID
			})
			for i, rev := range revs {
				if i < keepPerPath || !rev.CreatedAt.Before(historyCutoff) {
					keepIDs[rev.ID] = struct{}{}
				}
			}
		}
		s.configRevisions, n = compactSlice(s.configRevisions, func(rev domain.ConfigRevision) bool {
			_, keep := keepIDs[rev.ID]
			return keep
		})
		pruned += n
	}
	s.comments = shrinkMapIfSparse(s.comments, &s.peakComments)
	s.downtimes = shrinkMapIfSparse(s.downtimes, &s.peakDowntimes)
	s.contactDowntimes = shrinkMapIfSparse(s.contactDowntimes, &s.peakContactDowntimes)
	s.overrides = shrinkMapIfSparse(s.overrides, &s.peakOverrides)
	s.acks = shrinkMapIfSparse(s.acks, &s.peakAcks)
	s.oidcStates = shrinkMapIfSparse(s.oidcStates, &s.peakOIDCStates)
	s.sseTickets = shrinkMapIfSparse(s.sseTickets, &s.peakSSETickets)
	return pruned
}

func (s *Store) pruneDictsLocked(dictCutoff, maxAgeCutoff time.Time) (int64, []int32) {
	referenced := make(map[int32]struct{})
	for _, sl := range s.hostLongOutputs {
		if len(sl.blob) > 0 && sl.dictID > 0 {
			referenced[sl.dictID] = struct{}{}
		}
	}
	for _, sl := range s.svcLongOutputs {
		if len(sl.blob) > 0 && sl.dictID > 0 {
			referenced[sl.dictID] = struct{}{}
		}
	}
	observeMapPeak(len(s.outputDicts), &s.peakOutputDicts)
	newestByFamily := make(map[string]outputcodec.Dictionary)
	for _, d := range s.outputDicts {
		cur, ok := newestByFamily[d.FamilyKey]
		if !ok || d.CreatedAt.After(cur.CreatedAt) || (d.CreatedAt.Equal(cur.CreatedAt) && d.ID > cur.ID) {
			newestByFamily[d.FamilyKey] = d
		}
	}
	var (
		pruned     int64
		evictedIDs []int32
	)
	for id, d := range s.outputDicts {
		if _, ref := referenced[id]; ref {
			continue
		}
		isNewest := newestByFamily[d.FamilyKey].ID == id
		if (d.LastUsedAt.Before(dictCutoff) && !isNewest) || d.LastUsedAt.Before(maxAgeCutoff) {
			delete(s.outputDicts, id)
			s.changed(KindDictionary, DictionaryKey(id))
			evictedIDs = append(evictedIDs, id)
			pruned++
		}
	}
	s.outputDicts = shrinkMapIfSparse(s.outputDicts, &s.peakOutputDicts)
	return pruned, evictedIDs
}

func compactSlice[T any](src []T, keep func(T) bool) ([]T, int64) {
	kept := src[:0]
	var pruned int64
	for _, item := range src {
		if !keep(item) {
			pruned++
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == 0 {
		clear(src)
		return nil, pruned
	}
	if cap(src) > 64 && len(kept)*2 < cap(src) {
		shrunk := make([]T, len(kept))
		copy(shrunk, kept)
		return shrunk, pruned
	}
	clear(src[len(kept):])
	return kept, pruned
}

func (s *Store) GetRetentionStats(ctx context.Context) (domain.RetentionStats, error) {
	if err := checkCtx(ctx); err != nil {
		return domain.RetentionStats{}, err
	}
	var stats domain.RetentionStats

	s.dictMu.RLock()
	stats.OutputDictionaryRows = int64(len(s.outputDicts))
	s.dictMu.RUnlock()

	s.perfMu.RLock()
	stats.PerfdataRows = s.perfdataCount
	stats.HourlyRollupRows = s.perfdataHourlyCount
	stats.PrunedLastRun = s.prunedLastRun
	stats.RolledUpLastRun = s.rolledUpLastRun
	if s.lastRunAt != nil {
		t := *s.lastRunAt
		stats.LastRunAt = &t
	}
	s.perfMu.RUnlock()

	s.histMu.RLock()
	stats.HistoryRows = int64(len(s.history))
	stats.NotificationRows = int64(len(s.notifications))
	stats.AuditRows = int64(len(s.audit))
	s.histMu.RUnlock()

	return stats, nil
}
