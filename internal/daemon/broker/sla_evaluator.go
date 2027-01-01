// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"cmp"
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

type slaObjectConfig struct {
	ObjectType    domain.ObjectType
	HostName      string
	ServiceDesc   string
	TargetPct     float64
	WarningMargin float64
	Window        string
	Period        string
}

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
	first, _ := slices.BinarySearchFunc(targets, d.slaNext, compareSLATargets)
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

		key := sla.Object{Type: t.ObjectType, HostName: t.HostName, ServiceDesc: t.ServiceDesc}
		evalRes := sla.EvaluateCompliance(win, []sla.Availability{*measured}, map[sla.Object]sla.Target{
			key: {
				ObjectType: t.ObjectType, HostName: t.HostName, ServiceDesc: t.ServiceDesc,
				TargetPct: t.TargetPct, WarningMargin: t.WarningMargin, Window: t.Window, Period: t.Period,
			},
		}, 0, sla.DefaultWarningMarginPct)
		if len(evalRes.Items) == 0 {
			continue
		}
		comp := evalRes.Items[0]
		results = append(results, comp)

		// 3. Submit passive check result to the synthesized SLA service on the Scheduler.
		exitCode := 0
		prefix := "SLA OK"
		switch comp.Status {
		case sla.ComplianceMet:
			// Keep default OK exitCode/prefix.
		case sla.ComplianceWarning:
			exitCode = 1
			prefix = "SLA WARNING"
		case sla.ComplianceBreached:
			exitCode = 2
			prefix = "SLA CRITICAL"
		}
		winLabel := t.Window
		if winLabel == "" {
			winLabel = "30d"
		}
		output := fmt.Sprintf("%s - %.2f%% availability vs %.2f%% target (%s window, budget remaining: %.0fs)",
			prefix, comp.ActualPct, comp.TargetPct, winLabel, comp.DowntimeBudgetRemainingSecs)
		perf := fmt.Sprintf("availability=%.2f%%;%.2f:;%.2f:;0;100 budget_remaining=%.0fs;;; unplanned_downtime=%.0fs;;;0",
			comp.ActualPct, comp.WarningThresholdPct, comp.TargetPct, comp.DowntimeBudgetRemainingSecs, comp.UnplannedDowntimeSeconds)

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
func (d *Daemon) measureSLA(ctx context.Context, t slaObjectConfig, win sla.Period, now time.Time, tpEval *timeperiod.Evaluator) (*sla.Availability, []store.SLADailyRollup, error) {
	const day = 24 * time.Hour
	today := now.UTC().Truncate(day)
	yesterday := today.Add(-day)
	firstFullDay := win.From.UTC().Truncate(day)
	if firstFullDay.Before(win.From.UTC()) {
		firstFullDay = firstFullDay.Add(day)
	}
	from := firstFullDay
	if yesterday.Before(from) {
		from = yesterday
	}
	stored, err := d.store.ListSLADailyRollups(ctx, t.HostName, t.ServiceDesc, from, yesterday)
	if err != nil {
		return nil, nil, fmt.Errorf("list rollups: %w", err)
	}
	byDay := make(map[int64]sla.DailyRollup, len(stored))
	firstRolled := yesterday
	for _, r := range stored {
		if r.ObjectType != t.ObjectType || r.TimePeriod != t.Period {
			continue
		}
		byDay[r.Day.Unix()] = sla.DailyRollup(r)
		if r.Day.Before(firstRolled) {
			firstRolled = r.Day
		}
	}

	var added []store.SLADailyRollup
	for at := firstRolled; at.Before(today); at = at.Add(day) {
		if _, ok := byDay[at.Unix()]; ok {
			continue
		}
		a, err := d.measureOneObject(ctx, t, sla.Period{From: at, To: at.Add(day)}, tpEval)
		if err != nil {
			return nil, added, err
		}
		if a == nil {
			return nil, added, nil // the object has no state yet
		}
		r := sla.RollupFromAvailability(at, t.Period, *a)
		byDay[at.Unix()] = r
		added = append(added, store.SLADailyRollup(r))
	}

	// What no rollup covers: the part of the window before the first one, and today.
	o := sla.Object{Type: t.ObjectType, HostName: t.HostName, ServiceDesc: t.ServiceDesc}
	var days []sla.DailyRollup
	rolledFrom := max(firstRolled.Unix(), firstFullDay.Unix())
	if leadTo := time.Unix(min(rolledFrom, today.Unix()), 0).UTC(); win.From.Before(leadTo) {
		lead, err := d.measureOneObject(ctx, t, sla.Period{From: win.From, To: leadTo}, tpEval)
		if err != nil {
			return nil, added, err
		}
		if lead != nil {
			days = append(days, sla.RollupFromAvailability(win.From.UTC().Truncate(day), t.Period, *lead))
		}
	}
	for at := rolledFrom; at < today.Unix(); at += int64(day / time.Second) {
		days = append(days, byDay[at])
	}
	liveFrom := today
	if win.From.After(liveFrom) {
		liveFrom = win.From
	}
	var live *sla.Availability
	if now.After(liveFrom) {
		if live, err = d.measureOneObject(ctx, t, sla.Period{From: liveFrom, To: now}, tpEval); err != nil {
			return nil, added, err
		}
	}
	if len(days) == 0 && live == nil {
		return nil, added, nil
	}
	measured := sla.MergeRollupsAndLive(o, days, live)
	return &measured, added, nil
}

func compareSLATargets(a, b slaObjectConfig) int {
	return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.ServiceDesc, b.ServiceDesc), cmp.Compare(a.ObjectType, b.ObjectType))
}

func (d *Daemon) loadSLATargetConfigs(ctx context.Context) ([]slaObjectConfig, *timeperiod.Evaluator, error) {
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
	var targets []slaObjectConfig
	for _, h := range parsed.Hosts {
		if h.SLATarget > 0 {
			targets = append(targets, slaObjectConfig{
				ObjectType: domain.ObjectHost, HostName: h.Name,
				TargetPct: h.SLATarget, WarningMargin: h.SLAWarningMargin,
				Window: h.SLAWindow, Period: h.SLAPeriod,
			})
		}
	}
	for _, s := range parsed.Services {
		if s.SLATarget > 0 && s.CustomVars[config.VarSLAManaged] != "1" {
			targets = append(targets, slaObjectConfig{
				ObjectType: domain.ObjectService, HostName: s.HostName, ServiceDesc: s.Description,
				TargetPct: s.SLATarget, WarningMargin: s.SLAWarningMargin,
				Window: s.SLAWindow, Period: s.SLAPeriod,
			})
		}
	}
	slices.SortFunc(targets, compareSLATargets)
	return targets, timeperiod.NewEvaluator(parsed.TimePeriods), nil
}

func (d *Daemon) measureOneObject(ctx context.Context, t slaObjectConfig, p sla.Period, tpEval *timeperiod.Evaluator) (*sla.Availability, error) {
	meter := sla.NewMeter(p, false)
	if t.Period != "" && tpEval != nil {
		meter.Within(sla.Parts(tpEval, t.Period, p))
	}
	dts, err := d.store.ListDowntimes(ctx, t.HostName, t.ServiceDesc, false)
	if err != nil {
		return nil, err
	}
	o := sla.Object{Type: t.ObjectType, HostName: t.HostName, ServiceDesc: t.ServiceDesc}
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
