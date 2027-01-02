// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
)

const defaultSLAEvalChunkSize = 200

var canonicalWindowRefTime = time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC)

// canonicalSLAWindowKey normalizes SLA window specs so equivalent rolling or calendar
// windows (e.g. "" and "30d", "24h" and "1d", "day" and "today") sort contiguously.
func canonicalSLAWindowKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		s = "30d"
	}
	switch s {
	case "day", "today":
		return "cal:day"
	case "week", "month", "quarter", "year":
		return "cal:" + s
	}
	if p, err := sla.ResolveWindow(s, canonicalWindowRefTime); err == nil {
		return fmt.Sprintf("dur:%020d", p.To.Sub(p.From))
	}
	return "raw:" + s
}

// compareSLAEvalTarget defines the Broker SLA evaluation order: all hosts before all
// services (preventing mixed host/service history scans), grouped contiguously by
// canonical (Window, Period) so per-batch checkpoint advancement makes strict forward
// progress without restarting completed batches.
func compareSLAEvalTarget(a, b sla.ConfiguredTarget) int {
	return cmp.Or(
		cmp.Compare(a.ObjectType, b.ObjectType),
		cmp.Compare(canonicalSLAWindowKey(a.Window), canonicalSLAWindowKey(b.Window)),
		cmp.Compare(a.Period, b.Period),
		cmp.Compare(a.HostName, b.HostName),
		cmp.Compare(a.ServiceDesc, b.ServiceDesc),
	)
}

// orderSLATargetsForEval returns a copy of targets sorted in compareSLAEvalTarget order.
func orderSLATargetsForEval(targets []sla.ConfiguredTarget) []sla.ConfiguredTarget {
	if len(targets) == 0 {
		return nil
	}
	out := slices.Clone(targets)
	slices.SortFunc(out, compareSLAEvalTarget)
	return out
}

// rotateSLATargets rotates sorted targets so evaluation resumes at resumeAt
// (the first target >= resumeAt in CompareConfiguredTargets order) and wraps
// around to cover the full slice deterministically.
func rotateSLATargets(targets []sla.ConfiguredTarget, resumeAt sla.ConfiguredTarget) []sla.ConfiguredTarget {
	return rotateSLATargetsBy(targets, resumeAt, sla.CompareConfiguredTargets)
}

// rotateSLATargetsBy rotates targets (sorted under cmpFn) so evaluation resumes at
// the first target >= resumeAt under cmpFn and wraps around deterministically.
func rotateSLATargetsBy(
	targets []sla.ConfiguredTarget,
	resumeAt sla.ConfiguredTarget,
	cmpFn func(a, b sla.ConfiguredTarget) int,
) []sla.ConfiguredTarget {
	if len(targets) == 0 {
		return nil
	}
	if resumeAt == (sla.ConfiguredTarget{}) {
		return targets
	}
	first, _ := slices.BinarySearchFunc(targets, resumeAt, cmpFn)
	if first <= 0 || first >= len(targets) {
		return targets
	}
	out := make([]sla.ConfiguredTarget, 0, len(targets))
	out = append(out, targets[first:]...)
	out = append(out, targets[:first]...)
	return out
}

// chunkSLATargets partitions targets into contiguous chunks of at most chunkSize.
func chunkSLATargets(targets []sla.ConfiguredTarget, chunkSize int) [][]sla.ConfiguredTarget {
	if len(targets) == 0 {
		return nil
	}
	if chunkSize <= 0 {
		chunkSize = defaultSLAEvalChunkSize
	}
	chunks := make([][]sla.ConfiguredTarget, 0, (len(targets)+chunkSize-1)/chunkSize)
	for start := 0; start < len(targets); start += chunkSize {
		end := min(start+chunkSize, len(targets))
		chunks = append(chunks, targets[start:end])
	}
	return chunks
}

// chunkSLATargetsByType partitions targets into homogeneous chunks of at most
// chunkSize where every chunk contains strictly hosts OR strictly services so host
// chunks always query state history with HostsOnly=true and never pull service rows.
func chunkSLATargetsByType(targets []sla.ConfiguredTarget, chunkSize int) [][]sla.ConfiguredTarget {
	if len(targets) == 0 {
		return nil
	}
	if chunkSize <= 0 {
		chunkSize = defaultSLAEvalChunkSize
	}
	chunks := make([][]sla.ConfiguredTarget, 0, (len(targets)+chunkSize-1)/chunkSize)
	start := 0
	for i := 1; i < len(targets); i++ {
		if targets[i].ObjectType != targets[start].ObjectType || i-start >= chunkSize {
			chunks = append(chunks, targets[start:i])
			start = i
		}
	}
	chunks = append(chunks, targets[start:])
	return chunks
}

// planRunRollupQuery computes the single union daily-rollup query range across all
// targets in an SLA evaluation run so daily rollups are loaded once per run instead
// of once per 200-target chunk.
func planRunRollupQuery(targets []sla.ConfiguredTarget, now time.Time) (hostName, serviceDesc string, from, to time.Time, ok bool) {
	if len(targets) == 0 {
		return "", "", time.Time{}, time.Time{}, false
	}
	sameHost := targets[0].HostName
	for _, t := range targets[1:] {
		if t.HostName != sameHost {
			sameHost = ""
			break
		}
	}
	hostName = sameHost
	if len(targets) == 1 {
		serviceDesc = targets[0].ServiceDesc
	}

	seenWin := make(map[string]struct{})
	for _, t := range targets {
		wKey := canonicalSLAWindowKey(t.Window)
		if _, dup := seenWin[wKey]; dup {
			continue
		}
		seenWin[wKey] = struct{}{}
		win, err := sla.ResolveWindow(t.Window, now)
		if err != nil {
			continue
		}
		qFrom, qTo, hasQ := sla.RollupQueryRange(win, now, true)
		if !hasQ {
			continue
		}
		if !ok {
			ok = true
			from, to = qFrom, qTo
		} else {
			if qFrom.Before(from) {
				from = qFrom
			}
			if qTo.After(to) {
				to = qTo
			}
		}
	}
	return hostName, serviceDesc, from, to, ok
}

// indexSLARollupsByObject indexes preloaded daily rollups by SLA Object in O(R).
func indexSLARollupsByObject(rollups []sla.DailyRollup) map[sla.Object][]sla.DailyRollup {
	if len(rollups) == 0 {
		return nil
	}
	byObj := make(map[sla.Object][]sla.DailyRollup)
	for _, r := range rollups {
		o := sla.Object{Type: r.ObjectType, HostName: r.HostName, ServiceDesc: r.ServiceDesc}
		byObj[o] = append(byObj[o], r)
	}
	return byObj
}

// selectSLARollupsForTargets extracts only the preloaded daily rollups belonging to targets.
func selectSLARollupsForTargets(byObj map[sla.Object][]sla.DailyRollup, targets []sla.ConfiguredTarget) []sla.DailyRollup {
	if len(byObj) == 0 || len(targets) == 0 {
		return nil
	}
	var out []sla.DailyRollup
	for _, t := range targets {
		if rs := byObj[t.Object()]; len(rs) > 0 {
			out = append(out, rs...)
		}
	}
	return out
}

// orderBatchesByChunk sorts batches by the earliest index of any member target in chunk
// so completed batches form a contiguous prefix of chunk and per-batch resumption never
// restarts earlier completed batches.
func orderBatchesByChunk(batches []sla.ComplianceBatch, chunk []sla.ConfiguredTarget) []sla.ComplianceBatch {
	if len(batches) <= 1 {
		return batches
	}
	pos := make(map[sla.Object]int, len(chunk))
	for i, t := range chunk {
		pos[t.Object()] = i
	}
	firstPos := func(b sla.ComplianceBatch) int {
		best := len(chunk)
		for _, t := range b.Targets {
			if idx, ok := pos[t.Object()]; ok && idx < best {
				best = idx
			}
		}
		return best
	}
	out := slices.Clone(batches)
	slices.SortFunc(out, func(a, b sla.ComplianceBatch) int {
		return cmp.Compare(firstPos(a), firstPos(b))
	})
	return out
}

// firstChunkTargetInBatch returns the earliest target in chunk belonging to batch so
// resuming after an interrupted batch starts cleanly at that batch.
func firstChunkTargetInBatch(chunk []sla.ConfiguredTarget, batch sla.ComplianceBatch) sla.ConfiguredTarget {
	if len(batch.Targets) == 0 {
		if len(chunk) > 0 {
			return chunk[0]
		}
		return sla.ConfiguredTarget{}
	}
	inBatch := make(map[sla.Object]struct{}, len(batch.Targets))
	for _, t := range batch.Targets {
		inBatch[t.Object()] = struct{}{}
	}
	for _, t := range chunk {
		if _, ok := inBatch[t.Object()]; ok {
			return t
		}
	}
	return batch.Targets[0]
}

// filterResolvableSLATargets keeps targets whose Window resolves cleanly at now.
func filterResolvableSLATargets(targets []sla.ConfiguredTarget, now time.Time) []sla.ConfiguredTarget {
	out := make([]sla.ConfiguredTarget, 0, len(targets))
	for _, t := range targets {
		if _, err := sla.ResolveWindow(t.Window, now); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out
}

// buildBrokerSLADowntimeFilter constructs a scoped DowntimeFilter covering the
// exact hosts and services in plan so fleet-wide row caps never drop target
// maintenance windows.
func buildBrokerSLADowntimeFilter(plan sla.ComplianceBatchPlan) store.DowntimeFilter {
	allowedHosts := plan.HostNames
	if allowedHosts == nil {
		allowedHosts = []string{}
	}
	allowedServices := plan.ServiceKeys
	if allowedServices == nil {
		allowedServices = []domain.ServiceKey{}
	}
	return store.DowntimeFilter{
		ActiveOnly:      false,
		AllowedHosts:    allowedHosts,
		AllowedServices: allowedServices,
	}
}

// buildBrokerSLASegmentHistoryFilter builds a narrow HistoryFilter targeting
// only the objects participating in a coalesced SLA segment.
func buildBrokerSLASegmentHistoryFilter(objs []sla.Object, seg sla.Period) store.HistoryFilter {
	f := store.HistoryFilter{
		StateType: "hard",
		From:      &seg.From,
		To:        &seg.To,
	}
	if len(objs) == 1 {
		obj := objs[0]
		f.HostName = obj.HostName
		if obj.Type == domain.ObjectService {
			f.ServiceDesc = obj.ServiceDesc
		} else {
			f.HostsOnly = true
		}
		return f
	}
	allowedHosts := make([]string, 0)
	allowedServices := make([]domain.ServiceKey, 0)
	for _, obj := range objs {
		switch obj.Type {
		case domain.ObjectHost:
			allowedHosts = append(allowedHosts, obj.HostName)
		case domain.ObjectService:
			allowedServices = append(allowedServices, domain.ServiceKey{HostName: obj.HostName, Description: obj.ServiceDesc})
		default:
		}
	}
	f.AllowedHosts = allowedHosts
	f.AllowedServices = allowedServices
	f.HostsOnly = len(allowedHosts) > 0 && len(allowedServices) == 0
	return f
}
