// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

func validateFiniteFloatPtr(field string, p *float64) error {
	return store.ValidateFiniteFloatPtr(p, field)
}

func secondsBetween(a, b time.Time) float64 {
	return float64(b.Unix()-a.Unix()) + float64(b.Nanosecond()-a.Nanosecond())/1e9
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

func (s *Store) insertPerfdataLocked(points []domain.PerfdataPoint, brokSource string, epoch, seq int64) error {
	for _, p := range points {
		if err := validatePerfdataPoint(p); err != nil {
			return err
		}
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
			byMetric = make(map[string][]domain.PerfdataPoint)
			s.perfSeries[sk] = byMetric
		}
		byMetric[p.Metric] = append(byMetric[p.Metric], clonePerfdataPoint(p))
		s.perfdataCount++
		mk := metricCatalogKey{hostName: p.HostName, serviceDesc: p.ServiceDesc, metric: p.Metric}
		if prev, ok := s.metricCatalog[mk]; !ok || p.Time.After(prev) {
			s.metricCatalog[mk] = p.Time
		}
	}
	return nil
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

func downsamplePoints(pts []domain.PerfdataPoint, from, to time.Time, maxPts int) []domain.PerfdataPoint {
	if len(pts) <= maxPts || maxPts <= 0 {
		return pts
	}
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
		warn    *float64
		crit    *float64
		host    string
		svc     string
		metric  string
	}
	buckets := make([]agg, maxPts)
	for _, p := range pts {
		idx := int(math.Floor(secondsBetween(from, p.Time) / bucketSec))
		if idx < 0 {
			idx = 0
		}
		if idx >= maxPts {
			idx = maxPts - 1
		}
		// Use actual sample values (not Nagios metric range bounds *p.Min/*p.Max) to match PostgreSQL MIN/MAX(value).
		pMin := p.Value
		pMax := p.Value
		g := &buckets[idx]
		if g.count == 0 {
			*g = agg{
				minTime: p.Time,
				sum:     p.Value,
				minVal:  pMin,
				maxVal:  pMax,
				count:   1,
				uom:     p.UOM,
				warn:    cloneFloatPtr(p.Warn),
				crit:    cloneFloatPtr(p.Crit),
				host:    p.HostName,
				svc:     p.ServiceDesc,
				metric:  p.Metric,
			}
			continue
		}
		if p.Time.Before(g.minTime) {
			g.minTime = p.Time
		}
		g.sum += p.Value
		if pMin < g.minVal {
			g.minVal = pMin
		}
		if pMax > g.maxVal {
			g.maxVal = pMax
		}
		g.count++
		if p.UOM > g.uom {
			g.uom = p.UOM
		}
		if p.Warn != nil && (g.warn == nil || *p.Warn > *g.warn) {
			g.warn = cloneFloatPtr(p.Warn)
		}
		if p.Crit != nil && (g.crit == nil || *p.Crit > *g.crit) {
			g.crit = cloneFloatPtr(p.Crit)
		}
	}

	out := make([]domain.PerfdataPoint, 0, maxPts)
	for i := range buckets {
		g := &buckets[i]
		if g.count == 0 {
			continue
		}
		minV := g.minVal
		maxV := g.maxVal
		out = append(out, domain.PerfdataPoint{
			Time:        g.minTime,
			HostName:    g.host,
			ServiceDesc: g.svc,
			Metric:      g.metric,
			Value:       g.sum / float64(g.count),
			UOM:         g.uom,
			Warn:        g.warn,
			Crit:        g.crit,
			Min:         &minV,
			Max:         &maxV,
		})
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
		warn        *float64
		crit        *float64
		host        string
		svc         string
		metric      string
	}
	groups := make([]agg, maxPts)
	for _, b := range bucketsIn {
		idx := int(math.Floor(secondsBetween(from, b.bucket) / bucketSec))
		if idx < 0 {
			idx = 0
		}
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
				warn:        cloneFloatPtr(b.warn),
				crit:        cloneFloatPtr(b.crit),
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
		if b.warn != nil && (g.warn == nil || *b.warn > *g.warn) {
			g.warn = cloneFloatPtr(b.warn)
		}
		if b.crit != nil && (g.crit == nil || *b.crit > *g.crit) {
			g.crit = cloneFloatPtr(b.crit)
		}
	}

	out := make([]domain.PerfdataPoint, 0, maxPts)
	for i := range groups {
		g := &groups[i]
		if g.weight == 0 {
			continue
		}
		minV := g.minVal
		maxV := g.maxVal
		out = append(out, domain.PerfdataPoint{
			Time:        g.minTime,
			HostName:    g.host,
			ServiceDesc: g.svc,
			Metric:      g.metric,
			Value:       g.weightedSum / float64(g.weight),
			UOM:         g.uom,
			Warn:        g.warn,
			Crit:        g.crit,
			Min:         &minV,
			Max:         &maxV,
		})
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

	if secondsBetween(from, to) > 86400 && len(s.perfdataHourly) > 0 {
		fromBucket := from.UTC().Truncate(time.Hour)
		currentHour := now.Truncate(time.Hour)
		var buckets []hourlyBucket
		hasClosed := false
		for _, b := range s.perfdataHourly {
			if b.hostName != q.HostName || b.serviceDesc != q.ServiceDesc || b.metric != q.Metric {
				continue
			}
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
				series := s.perfSeries[domain.ServiceKey{HostName: q.HostName, Description: q.ServiceDesc}][q.Metric]
				for _, p := range series {
					if p.Time.Before(liveStart) || p.Time.After(to) {
						continue
					}
					bktTime := p.Time.UTC().Truncate(time.Hour)
					if liveAgg == nil {
						liveAgg = &hourlyBucket{
							bucket:      bktTime,
							hostName:    p.HostName,
							serviceDesc: p.ServiceDesc,
							metric:      p.Metric,
							minVal:      p.Value,
							maxVal:      p.Value,
							samples:     1,
							uom:         p.UOM,
							warn:        cloneFloatPtr(p.Warn),
							crit:        cloneFloatPtr(p.Crit),
						}
						liveSum = p.Value
						continue
					}
					liveSum += p.Value
					if p.Value < liveAgg.minVal {
						liveAgg.minVal = p.Value
					}
					if p.Value > liveAgg.maxVal {
						liveAgg.maxVal = p.Value
					}
					liveAgg.samples++
					if p.UOM > liveAgg.uom {
						liveAgg.uom = p.UOM
					}
					if p.Warn != nil && (liveAgg.warn == nil || *p.Warn > *liveAgg.warn) {
						liveAgg.warn = cloneFloatPtr(p.Warn)
					}
					if p.Crit != nil && (liveAgg.crit == nil || *p.Crit > *liveAgg.crit) {
						liveAgg.crit = cloneFloatPtr(p.Crit)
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
				out[i] = domain.PerfdataPoint{
					Time:        b.bucket,
					HostName:    b.hostName,
					ServiceDesc: b.serviceDesc,
					Metric:      b.metric,
					Value:       b.avgVal,
					UOM:         b.uom,
					Warn:        cloneFloatPtr(b.warn),
					Crit:        cloneFloatPtr(b.crit),
					Min:         &minV,
					Max:         &maxV,
				}
			}
			return out, nil
		}
	}

	var out []domain.PerfdataPoint
	series := s.perfSeries[domain.ServiceKey{HostName: q.HostName, Description: q.ServiceDesc}][q.Metric]
	for _, p := range series {
		if p.Time.Before(from) || p.Time.After(to) {
			continue
		}
		out = append(out, clonePerfdataPoint(p))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	if len(out) > maxPts {
		out = downsamplePoints(out, from, to, maxPts)
	}
	return out, nil
}

func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.perfMu.RLock()
	defer s.perfMu.RUnlock()
	var out []string
	for k := range s.metricCatalog {
		if k.hostName == hostName && k.serviceDesc == serviceDesc {
			out = append(out, k.metric)
		}
	}
	sort.Strings(out)
	return out, nil
}

func normalizeRetentionPolicy(policy store.RetentionPolicy) store.RetentionPolicy {
	return store.NormalizeRetentionPolicy(policy)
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
	safeUpdateBoundary := perfdataCutoff.Truncate(time.Hour).Add(time.Hour)

	var rolledUp int64
	var pruned int64

	// 1. Perfdata rollup + pruning under perfMu ONLY (never blocks live stateMu reads/writes).
	s.perfMu.Lock()
	rollupFrom := hourlyCutoff.Truncate(time.Hour)
	if policy.BackfillRollups {
		safeUpdateBoundary = rollupFrom
	} else if s.lastRollupHour != nil {
		incFrom := s.lastRollupHour.UTC().Truncate(time.Hour).Add(-time.Hour)
		if incFrom.After(rollupFrom) {
			rollupFrom = incFrom
		}
	}

	type agg struct {
		sum     float64
		minVal  float64
		maxVal  float64
		samples int
		uom     string
		warn    *float64
		crit    *float64
	}
	groups := make(map[hourlyKey]*agg)
	if rollupFrom.Before(currentHour) {
		for _, byMetric := range s.perfSeries {
			for _, series := range byMetric {
				for _, p := range series {
					if p.Time.Before(rollupFrom) || !p.Time.Before(currentHour) {
						continue
					}
					k := hourlyKey{
						bucket:      p.Time.UTC().Truncate(time.Hour),
						hostName:    p.HostName,
						serviceDesc: p.ServiceDesc,
						metric:      p.Metric,
					}
					g, ok := groups[k]
					if !ok {
						groups[k] = &agg{
							sum:     p.Value,
							minVal:  p.Value,
							maxVal:  p.Value,
							samples: 1,
							uom:     p.UOM,
							warn:    cloneFloatPtr(p.Warn),
							crit:    cloneFloatPtr(p.Crit),
						}
						continue
					}
					g.sum += p.Value
					if p.Value < g.minVal {
						g.minVal = p.Value
					}
					if p.Value > g.maxVal {
						g.maxVal = p.Value
					}
					g.samples++
					if p.UOM > g.uom {
						g.uom = p.UOM
					}
					if p.Warn != nil && (g.warn == nil || *p.Warn > *g.warn) {
						g.warn = cloneFloatPtr(p.Warn)
					}
					if p.Crit != nil && (g.crit == nil || *p.Crit > *g.crit) {
						g.crit = cloneFloatPtr(p.Crit)
					}
				}
			}
		}
	}
	for k, g := range groups {
		nextBucket := hourlyBucket{
			bucket:      k.bucket,
			hostName:    k.hostName,
			serviceDesc: k.serviceDesc,
			metric:      k.metric,
			avgVal:      g.sum / float64(g.samples),
			minVal:      g.minVal,
			maxVal:      g.maxVal,
			samples:     g.samples,
			uom:         g.uom,
			warn:        g.warn,
			crit:        g.crit,
		}
		if prev, exists := s.perfdataHourly[k]; exists {
			if k.bucket.Before(safeUpdateBoundary) {
				continue
			}
			if nextBucket.samples < prev.samples {
				continue
			}
			if prev.samples == nextBucket.samples && prev.avgVal == nextBucket.avgVal {
				continue
			}
		}
		s.perfdataHourly[k] = nextBucket
		rolledUp++
	}

	var perfPruned int64
	for sk, byMetric := range s.perfSeries {
		for metric, series := range byMetric {
			kept, pn := compactSlice(series, func(p domain.PerfdataPoint) bool {
				return !p.Time.Before(perfdataCutoff)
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

	perfCutoffNano := perfdataCutoff.UnixNano()
	for ik := range s.perfIdemp {
		if ik.timeUnixNano < perfCutoffNano {
			delete(s.perfIdemp, ik)
		}
	}

	for k := range s.perfdataHourly {
		if k.bucket.Before(hourlyCutoff) {
			delete(s.perfdataHourly, k)
			pruned++
		}
	}
	for k, lastSeen := range s.metricCatalog {
		if lastSeen.Before(hourlyCutoff) {
			delete(s.metricCatalog, k)
			pruned++
		}
	}
	s.perfMu.Unlock()

	// 2. Append-only history/notifications/audit pruning under histMu ONLY.
	s.histMu.Lock()
	var n int64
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
	s.histMu.Unlock()

	// 3. Outbox & latest alert state pruning under outboxMu ONLY.
	s.outboxMu.Lock()
	pruned += s.pruneOutboxLocked(notifCutoff)
	s.outboxMu.Unlock()

	// 4. Operational, auth ticket, comment, discovery, snapshot & config revision pruning under opsMu ONLY.
	s.opsMu.Lock()
	for id, c := range s.comments {
		if !c.Persistent && c.CreatedAt.Before(commentsCutoff) {
			delete(s.comments, id)
			pruned++
		}
	}
	for id, d := range s.downtimes {
		if d.EndTime.Before(historyCutoff) && (d.Cancelled || !d.Active) {
			delete(s.downtimes, id)
			pruned++
		}
	}
	for id, cd := range s.contactDowntimes {
		if cd.EndTime.Before(historyCutoff) && (cd.Cancelled || !cd.Active) {
			delete(s.contactDowntimes, id)
			pruned++
		}
	}
	for id, a := range s.acks {
		if !a.Active && a.CreatedAt.Before(historyCutoff) {
			delete(s.acks, id)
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
	s.opsMu.Unlock()

	// 5. Prune stale unreferenced output dictionaries under brief stateMu.RLock -> dictMu.Lock.
	dictCutoff := now.AddDate(0, 0, -policy.OutputDictDays)
	maxAgeCutoff := now.AddDate(0, 0, -90)
	s.dictMu.RLock()
	hasDicts := len(s.outputDicts) > 0
	s.dictMu.RUnlock()
	if hasDicts {
		var evictedIDs []int32
		s.stateMu.RLock()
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
		s.dictMu.Lock()
		newestByFamily := make(map[string]outputcodec.Dictionary)
		for _, d := range s.outputDicts {
			cur, ok := newestByFamily[d.FamilyKey]
			if !ok || d.CreatedAt.After(cur.CreatedAt) || (d.CreatedAt.Equal(cur.CreatedAt) && d.ID > cur.ID) {
				newestByFamily[d.FamilyKey] = d
			}
		}
		for id, d := range s.outputDicts {
			if _, ref := referenced[id]; ref {
				continue
			}
			isNewest := newestByFamily[d.FamilyKey].ID == id
			if (d.LastUsedAt.Before(dictCutoff) && !isNewest) || d.LastUsedAt.Before(maxAgeCutoff) {
				delete(s.outputDicts, id)
				evictedIDs = append(evictedIDs, id)
				pruned++
			}
		}
		s.dictMu.Unlock()
		s.stateMu.RUnlock()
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
	stats.HourlyRollupRows = int64(len(s.perfdataHourly))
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
