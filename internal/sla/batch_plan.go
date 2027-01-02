// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"cmp"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// BatchKey groups SLA targets that share the exact same resolved evaluation
// window and time period so their raw-history reads can be batched together.
type BatchKey struct {
	From       time.Time
	To         time.Time
	TimePeriod string
}

// ComplianceBatch is a deterministic group of SLA targets sharing a single
// resolved Window and TimePeriod.
type ComplianceBatch struct {
	Window     Period
	TimePeriod string
	Targets    []ConfiguredTarget
}

// ComplianceBatchPlan groups configured SLA targets into deterministic batches
// by (resolvedWindow, timePeriod), computes the union daily-rollup query range,
// and lists the exact hosts and services whose state must be fetched.
type ComplianceBatchPlan struct {
	Batches        []ComplianceBatch
	HasRollupQuery bool
	RollupFrom     time.Time
	RollupTo       time.Time
	HostNames      []string
	ServiceKeys    []domain.ServiceKey
}

// SegmentTask describes a single raw-history segment [Segment.From, Segment.To)
// shared by one or more SLA objects inside a ComplianceBatch.
// BurnOnly is true when the task exists solely to measure exact trailing-24h
// burn rates for live windows whose availability is already fully covered by
// persisted daily rollups (for example at exact UTC midnight).
type SegmentTask struct {
	Segment     Period
	Objects     []Object
	HasHosts    bool
	HasServices bool
	BurnOnly    bool
}

// TargetWindowPlan pairs a ConfiguredTarget with its planned rollup/segment partition.
type TargetWindowPlan struct {
	Target ConfiguredTarget
	Plan   WindowPlan
}

// BatchExecutionPlan holds per-target WindowPlans and the deduplicated raw-history
// SegmentTasks required to evaluate every target in a ComplianceBatch.
type BatchExecutionPlan struct {
	TargetPlans []TargetWindowPlan
	Tasks       []SegmentTask
}

// PlanComplianceBatches groups targets by (resolvedWindow, timePeriod) and derives
// the union rollup range and distinct host/service sets needed for batched read-only queries.
func PlanComplianceBatches(
	targets []ConfiguredTarget,
	defaultPeriod Period,
	explicitRange bool,
	now time.Time,
) ComplianceBatchPlan {
	return PlanComplianceBatchesWithOptions(targets, defaultPeriod, explicitRange, false, now)
}

// PlanComplianceBatchesWithOptions groups targets by (resolvedWindow, timePeriod) and derives
// the union rollup range (supporting Broker backfill mode when includeBackfill is true)
// and distinct host/service sets needed for batched queries.
func PlanComplianceBatchesWithOptions(
	targets []ConfiguredTarget,
	defaultPeriod Period,
	explicitRange bool,
	includeBackfill bool,
	now time.Time,
) ComplianceBatchPlan {
	var plan ComplianceBatchPlan
	if len(targets) == 0 {
		return plan
	}

	byKey := make(map[BatchKey]*ComplianceBatch)
	hostSet := make(map[string]struct{})
	svcSet := make(map[domain.ServiceKey]struct{})

	for _, ct := range targets {
		win := defaultPeriod
		if !explicitRange {
			if resolved, err := ResolveWindow(ct.Window, now); err == nil {
				win = resolved
			}
		}
		win = Period{From: win.From.UTC(), To: win.To.UTC()}
		key := BatchKey{From: win.From, To: win.To, TimePeriod: ct.Period}
		batch := byKey[key]
		if batch == nil {
			batch = &ComplianceBatch{Window: win, TimePeriod: ct.Period}
			byKey[key] = batch
		}
		batch.Targets = append(batch.Targets, ct)

		switch ct.ObjectType {
		case domain.ObjectHost:
			hostSet[ct.HostName] = struct{}{}
		case domain.ObjectService:
			svcSet[domain.ServiceKey{HostName: ct.HostName, Description: ct.ServiceDesc}] = struct{}{}
		default:
		}
	}

	plan.Batches = make([]ComplianceBatch, 0, len(byKey))
	for _, b := range byKey {
		slices.SortFunc(b.Targets, CompareConfiguredTargets)
		plan.Batches = append(plan.Batches, *b)
	}
	slices.SortFunc(plan.Batches, func(a, b ComplianceBatch) int {
		return cmp.Or(
			a.Window.From.Compare(b.Window.From),
			a.Window.To.Compare(b.Window.To),
			cmp.Compare(a.TimePeriod, b.TimePeriod),
		)
	})

	for _, b := range plan.Batches {
		qFrom, qTo, ok := RollupQueryRange(b.Window, now, includeBackfill)
		if !ok {
			continue
		}
		if !plan.HasRollupQuery {
			plan.HasRollupQuery = true
			plan.RollupFrom = qFrom
			plan.RollupTo = qTo
		} else {
			if qFrom.Before(plan.RollupFrom) {
				plan.RollupFrom = qFrom
			}
			if qTo.After(plan.RollupTo) {
				plan.RollupTo = qTo
			}
		}
	}

	if len(hostSet) > 0 {
		plan.HostNames = make([]string, 0, len(hostSet))
		for h := range hostSet {
			plan.HostNames = append(plan.HostNames, h)
		}
		slices.Sort(plan.HostNames)
	}
	if len(svcSet) > 0 {
		plan.ServiceKeys = make([]domain.ServiceKey, 0, len(svcSet))
		for k := range svcSet {
			plan.ServiceKeys = append(plan.ServiceKeys, k)
		}
		slices.SortFunc(plan.ServiceKeys, func(a, b domain.ServiceKey) int {
			return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
		})
	}
	return plan
}

// PlanBatchSegments partitions every target in batch against stored daily rollups
// and coalesces identical raw-history segments across all targets in the batch (read-only mode).
func PlanBatchSegments(batch ComplianceBatch, now time.Time, stored []DailyRollup) BatchExecutionPlan {
	return PlanBatchSegmentsWithBackfill(batch, now, stored, false)
}

// PlanBatchSegmentsWithBackfill partitions every target in batch against stored daily
// rollups and coalesces identical raw-history segments (including missing daily backfill
// days when includeBackfill is true) across all targets in the batch.
func PlanBatchSegmentsWithBackfill(batch ComplianceBatch, now time.Time, stored []DailyRollup, includeBackfill bool) BatchExecutionPlan {
	byObj := make(map[Object][]DailyRollup)
	for _, r := range stored {
		if r.TimePeriod != batch.TimePeriod {
			continue
		}
		o := Object{Type: r.ObjectType, HostName: r.HostName, ServiceDesc: r.ServiceDesc}
		byObj[o] = append(byObj[o], r)
	}

	exec := BatchExecutionPlan{
		TargetPlans: make([]TargetWindowPlan, 0, len(batch.Targets)),
	}
	segObjs := make(map[Period][]Object)
	segSeen := make(map[Period]map[Object]struct{})
	addSeg := func(seg Period, obj Object) {
		norm := Period{From: seg.From.UTC(), To: seg.To.UTC()}
		seen := segSeen[norm]
		if seen == nil {
			seen = make(map[Object]struct{})
			segSeen[norm] = seen
		}
		if _, dup := seen[obj]; dup {
			return
		}
		seen[obj] = struct{}{}
		segObjs[norm] = append(segObjs[norm], obj)
	}

	for _, ct := range batch.Targets {
		obj := ct.Object()
		wp := PlanWindowRollups(batch.Window, now, byObj[obj], obj, batch.TimePeriod, includeBackfill)
		exec.TargetPlans = append(exec.TargetPlans, TargetWindowPlan{Target: ct, Plan: wp})
		for _, day := range wp.MissingRollupDays {
			addSeg(Period{From: day, To: day.Add(fullDay)}, obj)
		}
		if wp.LeadSegment != nil {
			addSeg(*wp.LeadSegment, obj)
		}
		for _, gap := range wp.GapSegments {
			addSeg(gap, obj)
		}
		if wp.LiveSegment != nil {
			addSeg(*wp.LiveSegment, obj)
		}
	}

	exec.Tasks = make([]SegmentTask, 0, len(segObjs))
	for seg, objs := range segObjs {
		slices.SortFunc(objs, Object.compare)
		var hasHosts, hasServices bool
		for _, o := range objs {
			switch o.Type {
			case domain.ObjectHost:
				hasHosts = true
			case domain.ObjectService:
				hasServices = true
			default:
			}
		}
		exec.Tasks = append(exec.Tasks, SegmentTask{
			Segment:     seg,
			Objects:     objs,
			HasHosts:    hasHosts,
			HasServices: hasServices,
		})
	}
	slices.SortFunc(exec.Tasks, func(a, b SegmentTask) int {
		return cmp.Or(a.Segment.From.Compare(b.Segment.From), a.Segment.To.Compare(b.Segment.To))
	})

	// For live burn-rate windows (e.g. exact UTC midnight when yesterday's daily
	// rollup is already persisted and LiveSegment is nil), ensure every target in
	// the batch still gets exact raw-history burn-rate coverage over [refEnd-24h, refEnd)
	// without ever prorating daily rollups.
	if refEnd, isLive := BurnRateReferenceTime(batch.Window, now); isLive {
		covered := make(map[Object]struct{}, len(batch.Targets))
		for _, task := range exec.Tasks {
			if task.Segment.From.Before(refEnd) && !task.Segment.To.Before(refEnd) {
				for _, o := range task.Objects {
					covered[o] = struct{}{}
				}
			}
		}
		var missing []Object
		for _, ct := range batch.Targets {
			o := ct.Object()
			if _, ok := covered[o]; !ok {
				missing = append(missing, o)
			}
		}
		if len(missing) > 0 {
			slices.SortFunc(missing, Object.compare)
			var hasHosts, hasServices bool
			for _, o := range missing {
				switch o.Type {
				case domain.ObjectHost:
					hasHosts = true
				case domain.ObjectService:
					hasServices = true
				default:
				}
			}
			exec.Tasks = append(exec.Tasks, SegmentTask{
				Segment:     Period{From: refEnd.Add(-24 * time.Hour), To: refEnd},
				Objects:     missing,
				HasHosts:    hasHosts,
				HasServices: hasServices,
				BurnOnly:    true,
			})
		}
	}
	return exec
}

// AssembleBatchCompliance merges stored rollups and batched segment measurements
// into a ComplianceResult for batch.
func AssembleBatchCompliance(
	batch ComplianceBatch,
	exec BatchExecutionPlan,
	measured map[Period]map[Object]Availability,
	warningMargin float64,
) ComplianceResult {
	res, _ := AssembleBatchComplianceWithRollups(batch, exec, measured, warningMargin)
	return res
}

// AssembleBatchComplianceWithRollups merges stored rollups and batched segment
// measurements into a ComplianceResult and collects every newly computed backfill
// daily rollup so the Broker evaluator can persist them in batches.
func AssembleBatchComplianceWithRollups(
	batch ComplianceBatch,
	exec BatchExecutionPlan,
	measured map[Period]map[Object]Availability,
	warningMargin float64,
) (ComplianceResult, []DailyRollup) {
	return AssembleBatchComplianceWithFailures(batch, exec, measured, nil, warningMargin)
}

// AssembleBatchComplianceWithFailures merges stored rollups and batched segment
// measurements into a ComplianceResult while skipping every target that depends on
// any segment present in failed (so transient store errors never emit partial-window
// false SLA breaches). Completed backfill rollups from unaffected segments are still
// collected for persistence.
func AssembleBatchComplianceWithFailures(
	batch ComplianceBatch,
	exec BatchExecutionPlan,
	measured map[Period]map[Object]Availability,
	failed map[Period]error,
	warningMargin float64,
) (ComplianceResult, []DailyRollup) {
	availabilities := make([]Availability, 0, len(exec.TargetPlans))
	targetMap := make(map[Object]Target, len(exec.TargetPlans))
	var newRollups []DailyRollup

	for _, tp := range exec.TargetPlans {
		obj := tp.Target.Object()
		targetMap[obj] = tp.Target.Target()
		avail, backfilled, err := ExecuteRollupPlan(obj, batch.TimePeriod, tp.Plan, func(seg Period) (*Availability, error) {
			norm := Period{From: seg.From.UTC(), To: seg.To.UTC()}
			if failed != nil {
				if segErr := failed[norm]; segErr != nil {
					return nil, segErr
				}
			}
			if byObj := measured[norm]; byObj != nil {
				if a, ok := byObj[obj]; ok {
					cp := a
					return &cp, nil
				}
			}
			return nil, nil
		})
		if len(backfilled) > 0 {
			newRollups = append(newRollups, backfilled...)
		}
		if err != nil || avail == nil {
			continue
		}
		availabilities = append(availabilities, *avail)
	}
	return EvaluateCompliance(batch.Window, availabilities, targetMap, 0, warningMargin), newRollups
}
