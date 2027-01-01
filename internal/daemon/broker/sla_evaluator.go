// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/sla"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

const (
	defaultSLAEvalInterval = time.Minute
	slaLeaseKey            = "broker-sla-evaluator"
	slaLeaseTTL            = 30 * time.Second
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
// host/service that defines sla_target > 0, emitting passive check results to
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
// configured sla_target object over its sla_window and sla_period, and submits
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
	todayStart := now.Truncate(24 * time.Hour)
	yesterdayStart := todayStart.Add(-24 * time.Hour)

	var results []sla.Compliance
	var newRollups []store.SLADailyRollup

	for _, t := range targets {
		win, err := sla.ResolveWindow(t.Window, now)
		if err != nil {
			continue
		}
		// 1. Roll up yesterday if not yet stored (keeps annual SLAs exact past 90-day pruning).
		existingYesterday, yErr := d.store.ListSLADailyRollups(ctx, t.HostName, t.ServiceDesc, yesterdayStart, yesterdayStart)
		if yErr != nil {
			d.logger.Warn("list yesterday sla rollups failed", "host", t.HostName, "service", t.ServiceDesc, "err", yErr)
		}
		hasYesterday := false
		for _, r := range existingYesterday {
			if r.ObjectType == t.ObjectType && r.TimePeriod == t.Period {
				hasYesterday = true
				break
			}
		}
		if !hasYesterday {
			yAvail, err := d.measureOneObject(ctx, t, sla.Period{From: yesterdayStart, To: todayStart}, tpEval)
			if err == nil && yAvail != nil {
				rl := sla.RollupFromAvailability(yesterdayStart, t.Period, *yAvail)
				newRollups = append(newRollups, store.SLADailyRollup{
					Day: rl.Day, ObjectType: rl.ObjectType, HostName: rl.HostName,
					ServiceDesc: rl.ServiceDesc, TimePeriod: rl.TimePeriod,
					TotalSeconds: rl.TotalSeconds, AvailableSeconds: rl.AvailableSeconds,
					UnplannedDowntimeSeconds: rl.UnplannedDowntimeSeconds,
					ScheduledDowntimeSeconds: rl.ScheduledDowntimeSeconds,
					IndeterminateSeconds:     rl.IndeterminateSeconds, Transitions: rl.Transitions,
				})
			}
		}

		// 2. Combine stored historical full-day rollups with live leading/trailing partial days.
		var measured sla.Availability
		firstFullDay := win.From.UTC().Truncate(24 * time.Hour)
		if firstFullDay.Before(win.From.UTC()) {
			firstFullDay = firstFullDay.Add(24 * time.Hour)
		}
		var matched []sla.DailyRollup
		var lastRolledDay time.Time
		if firstFullDay.Before(todayStart) {
			rollups, rErr := d.store.ListSLADailyRollups(ctx, t.HostName, t.ServiceDesc, firstFullDay, yesterdayStart)
			if rErr != nil {
				d.logger.Warn("list sla rollups failed", "host", t.HostName, "service", t.ServiceDesc, "err", rErr)
			}
			for _, r := range rollups {
				if r.ObjectType != t.ObjectType || r.TimePeriod != t.Period {
					continue
				}
				if r.Day.Before(firstFullDay) || !r.Day.Before(todayStart) {
					continue
				}
				matched = append(matched, sla.DailyRollup{
					Day: r.Day, ObjectType: r.ObjectType, HostName: r.HostName,
					ServiceDesc: r.ServiceDesc, TimePeriod: r.TimePeriod,
					TotalSeconds: r.TotalSeconds, AvailableSeconds: r.AvailableSeconds,
					UnplannedDowntimeSeconds: r.UnplannedDowntimeSeconds,
					ScheduledDowntimeSeconds: r.ScheduledDowntimeSeconds,
					IndeterminateSeconds:     r.IndeterminateSeconds, Transitions: r.Transitions,
				})
				if r.Day.After(lastRolledDay) {
					lastRolledDay = r.Day
				}
			}
		}

		if len(matched) > 0 {
			if matched[0].Day.After(win.From) {
				if leadAvail, err := d.measureOneObject(ctx, t, sla.Period{From: win.From, To: matched[0].Day}, tpEval); err == nil && leadAvail != nil {
					matched = append([]sla.DailyRollup{sla.RollupFromAvailability(win.From.Truncate(24*time.Hour), t.Period, *leadAvail)}, matched...)
				}
			}
			liveFrom := lastRolledDay.Add(24 * time.Hour)
			if liveFrom.Before(win.From) {
				liveFrom = win.From
			}
			var liveAvail *sla.Availability
			if now.After(liveFrom) {
				if la, laErr := d.measureOneObject(ctx, t, sla.Period{From: liveFrom, To: now}, tpEval); laErr == nil {
					liveAvail = la
				}
			}
			measured = sla.MergeRollupsAndLive(sla.Object{Type: t.ObjectType, HostName: t.HostName, ServiceDesc: t.ServiceDesc}, matched, liveAvail)
		} else {
			a, err := d.measureOneObject(ctx, t, win, tpEval)
			if err != nil || a == nil {
				continue
			}
			measured = *a
		}

		key := sla.Object{Type: t.ObjectType, HostName: t.HostName, ServiceDesc: t.ServiceDesc}
		evalRes := sla.EvaluateCompliance(win, []sla.Availability{measured}, map[sla.Object]sla.Target{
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

	if len(newRollups) > 0 {
		if upErr := d.store.UpsertSLADailyRollups(ctx, newRollups); upErr != nil {
			d.logger.Warn("upsert SLA daily rollups failed", "count", len(newRollups), "err", upErr)
		}
	}
	return results, nil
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
		if s.SLATarget > 0 && s.CustomVars["_SLA_MANAGED"] != "1" {
			targets = append(targets, slaObjectConfig{
				ObjectType: domain.ObjectService, HostName: s.HostName, ServiceDesc: s.Description,
				TargetPct: s.SLATarget, WarningMargin: s.SLAWarningMargin,
				Window: s.SLAWindow, Period: s.SLAPeriod,
			})
		}
	}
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
