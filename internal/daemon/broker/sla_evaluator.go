// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const (
	defaultSLAEvalInterval = time.Minute
	slaLeaseKey            = "broker-sla-evaluator"
	slaLeaseTTL            = 35 * time.Second // the time of a run, and the time to save it
	slaSaveTimeout         = 5 * time.Second
	slaRollupBatch         = 200
)

// SLAPassiveSubmitter submits synthesized SLA check results to the Scheduler.
type SLAPassiveSubmitter func(ctx context.Context, req rpc.PassiveCheckRequest) error

// runSLAEvaluator periodically computes daily SLA rollups and evaluates every
// host/service that defines fushinban_sla_target > 0, emitting passive check results to
// the synthesized "SLA" / "SLA: <service>" service on the Scheduler.
func (d *Daemon) runSLAEvaluator(ctx context.Context) {
	ticker := time.NewTicker(defaultSLAEvalInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.mu.RLock()
			active := d.active
			d.mu.RUnlock()
			if !active {
				continue
			}
			evalCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			if _, err := d.EvaluateSLAOnce(evalCtx, d.clk.Now().UTC(), nil); err != nil {
				d.logger.Warn("periodic SLA evaluation failed", "err", err)
			}
			cancel()
		}
	}
}

// EvaluateSLAOnce computes daily rollups for completed days, evaluates every
// configured fushinban_sla_target object over its fushinban_sla_window and fushinban_sla_period, and submits
// passive check results (0=OK, 1=WARNING, 2=CRITICAL) to the Scheduler so all
// notifications, escalations, acks, downtimes, and at-most-once guarantees come
// from the existing Scheduler engine.
func (d *Daemon) EvaluateSLAOnce(ctx context.Context, now time.Time, submit SLAPassiveSubmitter) ([]sla.Compliance, error) {
	if d.store == nil {
		return nil, nil
	}
	// Coordinate via lease so only one active Broker evaluates & emits SLA checks.
	if _, acquired, err := d.store.AcquireOrRenewLease(ctx, slaLeaseKey, d.instanceID, slaLeaseTTL); err != nil {
		return nil, fmt.Errorf("acquire sla evaluator lease: %w", err)
	} else if !acquired {
		return nil, nil
	}

	targets, tpEval, err := d.loadSLATargetConfigs(ctx)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	if submit == nil {
		submit = d.SubmitPassive
	}

	now = now.UTC()

	var results []sla.Compliance
	var newRollups []store.SLADailyRollup
	// The rollups are kept even when the time of this run is over: the next one starts from them.
	saveRollups := func() {
		if len(newRollups) == 0 {
			return
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), slaSaveTimeout)
		defer cancel()
		if upErr := d.store.UpsertSLADailyRollups(saveCtx, newRollups); upErr != nil {
			d.logger.Warn("upsert SLA daily rollups failed", "count", len(newRollups), "err", upErr)
		}
		newRollups = newRollups[:0]
	}
	defer saveRollups()

	// A run that lacks time goes on at the next one where it stopped.
	first, _ := slices.BinarySearchFunc(targets, d.slaNext, sla.CompareConfiguredTargets)
	for n := range targets {
		t := targets[(first+n)%len(targets)]
		win, err := sla.ResolveWindow(t.Window, now)
		if err != nil {
			continue
		}
		measured, rollups, err := d.measureSLA(ctx, t, win, now, tpEval)
		if ctx.Err() != nil {
			// A measure that was cut is not a measure.
			d.slaNext = t
			d.logger.Info("not enough time to evaluate every SLA, going on at the next run", "evaluated", n, "total", len(targets))
			break
		}
		if newRollups = append(newRollups, rollups...); len(newRollups) >= slaRollupBatch {
			saveRollups()
		}
		if err != nil {
			d.logger.Warn("measure SLA failed", "host", t.HostName, "service", t.ServiceDesc, "err", err)
			continue
		}
		if measured == nil {
			continue
		}

		key := t.Object()
		evalRes := sla.EvaluateCompliance(win, []sla.Availability{*measured}, map[sla.Object]sla.Target{
			key: t.Target(),
		}, 0, sla.DefaultWarningMarginPct)
		if len(evalRes.Items) == 0 {
			continue
		}
		comp := evalRes.Items[0]
		results = append(results, comp)

		// Submit passive check result to the synthesized SLA service on the Scheduler.
		exitCode, output, perf := sla.FormatPassiveCheck(t, comp)
		if subErr := submit(ctx, rpc.PassiveCheckRequest{
			HostName:    t.HostName,
			ServiceDesc: sla.SLAServiceDescription(t.ServiceDesc),
			ExitCode:    exitCode,
			Output:      output,
			PerfdataRaw: perf,
			Author:      "sla-evaluator",
		}); subErr != nil {
			d.logger.Warn("submit passive SLA check failed", "host", t.HostName, "service", t.ServiceDesc, "err", subErr)
		}
	}

	return results, nil
}

// measureSLA measures an object over a window: completed days come from their rollup, the rest from
// the history. It also returns the rollups of the completed days that had none, so that a long SLA
// stays exact once the history of these days is pruned: yesterday, and the days that no Broker rolled
// up.
func (d *Daemon) measureSLA(ctx context.Context, t sla.ConfiguredTarget, win sla.Period, now time.Time, tpEval *timeperiod.Evaluator) (*sla.Availability, []store.SLADailyRollup, error) {
	queryFrom, queryTo, _ := sla.RollupQueryRange(win, now, true)
	stored, err := d.store.ListSLADailyRollups(ctx, t.HostName, t.ServiceDesc, queryFrom, queryTo)
	if err != nil {
		return nil, nil, fmt.Errorf("list rollups: %w", err)
	}
	storedRollups := make([]sla.DailyRollup, len(stored))
	for i, r := range stored {
		storedRollups[i] = sla.DailyRollup(r)
	}

	obj := t.Object()
	plan := sla.PlanWindowRollups(win, now, storedRollups, obj, t.Period, true)

	var added []store.SLADailyRollup
	var days []sla.DailyRollup
	for _, day := range plan.MissingRollupDays {
		a, err := d.measureOneObject(ctx, t, sla.Period{From: day, To: day.Add(24 * time.Hour)}, tpEval)
		if err != nil {
			return nil, added, err
		}
		if a == nil {
			return nil, added, nil // the object has no state yet
		}
		r := sla.RollupFromAvailability(day, t.Period, *a)
		added = append(added, store.SLADailyRollup(r))
		if !day.Before(plan.WindowFullStart) && day.Before(plan.WindowFullEnd) {
			days = append(days, r)
		}
	}

	if plan.LeadSegment != nil {
		lead, err := d.measureOneObject(ctx, t, *plan.LeadSegment, tpEval)
		if err != nil {
			return nil, added, err
		}
		if lead != nil {
			days = append(days, sla.RollupFromAvailability(plan.LeadSegment.From, t.Period, *lead))
		}
	}

	days = append(days, plan.CoveredRollups...)

	for _, gap := range plan.GapSegments {
		g, err := d.measureOneObject(ctx, t, gap, tpEval)
		if err != nil {
			return nil, added, err
		}
		if g != nil {
			days = append(days, sla.RollupFromAvailability(gap.From, t.Period, *g))
		}
	}

	var live *sla.Availability
	if plan.LiveSegment != nil {
		if live, err = d.measureOneObject(ctx, t, *plan.LiveSegment, tpEval); err != nil {
			return nil, added, err
		}
	}
	if len(days) == 0 && live == nil {
		return nil, added, nil
	}
	measured := sla.MergeRollupsAndLive(obj, days, live)
	return &measured, added, nil
}

func (d *Daemon) loadSLATargetConfigs(ctx context.Context) ([]sla.ConfiguredTarget, *timeperiod.Evaluator, error) {
	rawBytes, err := d.ConfigObjectsJSON(ctx)
	if err != nil {
		return nil, nil, err
	}
	var parsed struct {
		Hosts       []domain.Host       `json:"hosts"`
		Services    []domain.Service    `json:"services"`
		TimePeriods []domain.TimePeriod `json:"time_periods"`
	}
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		return nil, nil, err
	}
	targets := sla.ExtractConfiguredTargets(parsed.Hosts, parsed.Services, "", "", "", "", config.VarSLAManaged)
	return targets, timeperiod.NewEvaluator(parsed.TimePeriods), nil
}

func (d *Daemon) measureOneObject(ctx context.Context, t sla.ConfiguredTarget, p sla.Period, tpEval *timeperiod.Evaluator) (*sla.Availability, error) {
	meter := sla.NewMeter(p, false)
	if t.Period != "" && tpEval != nil {
		meter.Within(sla.Parts(tpEval, t.Period, p))
	}
	dts, err := d.store.ListDowntimes(ctx, t.HostName, t.ServiceDesc, false)
	if err != nil {
		return nil, err
	}
	o := t.Object()
	if t.ObjectType == domain.ObjectHost {
		h, err := d.store.GetHost(ctx, t.HostName)
		if err != nil || h == nil {
			return nil, err
		}
		meter.Track(o, h.LastHardState.String(), h.LastHardStateChange, dts)
	} else {
		svc, err := d.store.GetService(ctx, t.HostName, t.ServiceDesc)
		if err != nil || svc == nil {
			return nil, err
		}
		meter.Track(o, svc.LastHardState.String(), svc.LastHardStateChange, dts)
	}
	earlier := store.HistoryFilter{HostName: t.HostName, ServiceDesc: t.ServiceDesc, StateType: "hard"}
	if initChanges, err := d.store.LastStateChanges(ctx, earlier, p.From); err == nil {
		for i := range initChanges {
			meter.Observe(&initChanges[i])
		}
	}
	f := store.HistoryFilter{
		HostName: t.HostName, ServiceDesc: t.ServiceDesc, StateType: "hard",
		From: &p.From, To: &p.To,
	}
	if err := d.store.EachStateChange(ctx, f, func(e *domain.StateHistoryEntry) error {
		meter.Observe(e)
		return nil
	}); err != nil {
		return nil, err
	}
	rep := meter.Report()
	if len(rep) == 0 {
		return nil, nil
	}
	return &rep[0], nil
}
