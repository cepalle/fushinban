// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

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

// slaConfigCache caches extracted SLA targets and compiled timeperiods keyed by
// configHash (falling back to compressed config bytes when no hash is pushed) so
// the 60s SLA loop never re-unmarshals 250k config objects when config is unchanged.
type slaConfigCache struct {
	mu      sync.Mutex
	loaded  bool
	hash    string
	raw     []byte
	targets []sla.ConfiguredTarget
	tpEval  *timeperiod.Evaluator
}

func (c *slaConfigCache) reset() {
	c.mu.Lock()
	c.loaded = false
	c.hash = ""
	c.raw = nil
	c.targets = nil
	c.tpEval = nil
	c.mu.Unlock()
}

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

type brokerSLAPreloadedState struct {
	hostsByName    map[string]domain.HostStatus
	servicesByKey  map[domain.ServiceKey]domain.ServiceStatus
	downtimesByObj map[sla.Object][]domain.Downtime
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

	// Filter resolvable targets once, order hosts before services grouped by canonical
	// (Window, Period), rotate from where the previous run stopped, and partition into
	// homogeneous host-only / service-only chunks so host chunks never pull service history.
	validAll := filterResolvableSLATargets(targets, now)
	if len(validAll) == 0 {
		d.slaNext = sla.ConfiguredTarget{}
		return nil, nil
	}
	ordered := orderSLATargetsForEval(validAll)
	rotated := rotateSLATargetsBy(ordered, d.slaNext, compareSLAEvalTarget)
	chunks := chunkSLATargetsByType(rotated, d.slaChunkSize)

	// Preload daily rollups ONCE per run (never once per 200-target chunk) and index by object.
	var rollupsByObj map[sla.Object][]sla.DailyRollup
	if qHost, qSvc, rFrom, rTo, hasRollups := planRunRollupQuery(validAll, now); hasRollups {
		allRollups, rErr := d.store.ListSLADailyRollups(ctx, qHost, qSvc, rFrom, rTo)
		if ctx.Err() != nil {
			d.logger.Info("not enough time to load SLA daily rollups, going on at the next run", "total", len(validAll))
			return nil, nil
		}
		if rErr != nil {
			return nil, fmt.Errorf("load SLA daily rollups: %w", rErr)
		}
		rollupsByObj = indexSLARollupsByObject(allRollups)
	}

	evaluated := 0
	interrupted := false

	for _, chunk := range chunks {
		if ctx.Err() != nil {
			d.slaNext = chunk[0]
			interrupted = true
			d.logger.Info("not enough time to evaluate every SLA, going on at the next run", "evaluated", evaluated, "total", len(validAll))
			break
		}
		batchPlan := sla.PlanComplianceBatchesWithOptions(chunk, sla.Period{}, false, true, now)
		if len(batchPlan.Batches) == 0 {
			continue
		}
		pre, preErr := d.preloadSLAChunkState(ctx, batchPlan)
		if ctx.Err() != nil {
			d.slaNext = chunk[0]
			interrupted = true
			d.logger.Info("not enough time to evaluate every SLA, going on at the next run", "evaluated", evaluated, "total", len(validAll))
			break
		}
		if preErr != nil {
			d.logger.Warn("preload SLA batch state failed", "targets", len(chunk), "err", preErr)
			continue
		}

		orderedBatches := orderBatchesByChunk(batchPlan.Batches, chunk)
		chunkInterrupted := false
		var resumeTarget sla.ConfiguredTarget
		for _, batch := range orderedBatches {
			if ctx.Err() != nil {
				resumeTarget = firstChunkTargetInBatch(chunk, batch)
				chunkInterrupted = true
				break
			}
			batchRollups := selectSLARollupsForTargets(rollupsByObj, batch.Targets)
			exec := sla.PlanBatchSegmentsWithBackfill(batch, now, batchRollups, true)
			refEnd, isLive := sla.BurnRateReferenceTime(batch.Window, now)
			measuredBySeg := make(map[sla.Period]map[sla.Object]sla.Availability, len(exec.Tasks))
			burnByObj := make(map[sla.Object]sla.BurnWindowMeasurements)
			failedSegs := make(map[sla.Period]error)
			for _, task := range exec.Tasks {
				if ctx.Err() != nil {
					resumeTarget = firstChunkTargetInBatch(chunk, batch)
					chunkInterrupted = true
					break
				}
				var burnEnd time.Time
				if isLive && task.Segment.From.Before(refEnd) && !task.Segment.To.Before(refEnd) {
					burnEnd = refEnd
				}
				segMeasured, segBurns, segErr := d.measureSLASegment(ctx, task, batch.TimePeriod, tpEval, burnEnd, &pre)
				if ctx.Err() != nil {
					resumeTarget = firstChunkTargetInBatch(chunk, batch)
					chunkInterrupted = true
					break
				}
				if segErr != nil {
					if !task.BurnOnly {
						normSeg := sla.Period{From: task.Segment.From.UTC(), To: task.Segment.To.UTC()}
						failedSegs[normSeg] = segErr
					}
					d.logger.Warn("measure SLA batch segment failed", "from", task.Segment.From, "to", task.Segment.To, "objects", len(task.Objects), "err", segErr)
					continue
				}
				if !task.BurnOnly && segMeasured != nil {
					measuredBySeg[task.Segment] = segMeasured
				}
				if len(segBurns) > 0 {
					maps.Copy(burnByObj, segBurns)
				}
			}
			if chunkInterrupted {
				break
			}

			compRes, backfilled := sla.AssembleBatchComplianceWithFailures(batch, exec, measuredBySeg, failedSegs, sla.DefaultWarningMarginPct)
			if isLive {
				sla.AttachBurnRates(&compRes, burnByObj, tpEval, now)
			}
			if newRollups = append(newRollups, backfilled...); len(newRollups) >= slaRollupBatch {
				saveRollups()
			}

			targetByObj := make(map[sla.Object]sla.ConfiguredTarget, len(batch.Targets))
			for _, t := range batch.Targets {
				targetByObj[t.Object()] = t
			}
			for _, comp := range compRes.Items {
				results = append(results, comp)
				t, ok := targetByObj[sla.Object{Type: comp.ObjectType, HostName: comp.HostName, ServiceDesc: comp.ServiceDesc}]
				if !ok {
					continue
				}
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
			evaluated += len(batch.Targets)
		}
		if chunkInterrupted {
			d.slaNext = resumeTarget
			interrupted = true
			d.logger.Info("not enough time to evaluate every SLA, going on at the next run", "evaluated", evaluated, "total", len(validAll))
			break
		}
	}

	if !interrupted {
		d.slaNext = sla.ConfiguredTarget{}
	}
	return results, nil
}

func (d *Daemon) preloadSLAChunkState(
	ctx context.Context,
	plan sla.ComplianceBatchPlan,
) (brokerSLAPreloadedState, error) {
	var (
		hosts     []domain.HostStatus
		services  []domain.ServiceStatus
		downtimes []domain.Downtime
	)

	g, gCtx := errgroup.WithContext(ctx)
	if len(plan.HostNames) > 0 {
		g.Go(func() (err error) {
			hosts, err = d.store.ListHosts(gCtx, store.HostFilter{
				AllowedHosts: plan.HostNames,
				StatesOnly:   true,
			})
			return err
		})
	}
	if len(plan.ServiceKeys) > 0 {
		g.Go(func() (err error) {
			services, err = d.store.ListServices(gCtx, store.ServiceFilter{
				AllowedHosts:    []string{},
				AllowedServices: plan.ServiceKeys,
				StatesOnly:      true,
			})
			return err
		})
	}
	g.Go(func() (err error) {
		downtimes, err = d.store.ListDowntimesFiltered(gCtx, buildBrokerSLADowntimeFilter(plan))
		return err
	})
	if err := g.Wait(); err != nil {
		return brokerSLAPreloadedState{}, err
	}

	hostsByName := make(map[string]domain.HostStatus, len(hosts))
	for i := range hosts {
		hostsByName[hosts[i].Name] = hosts[i]
	}
	servicesByKey := make(map[domain.ServiceKey]domain.ServiceStatus, len(services))
	for i := range services {
		servicesByKey[services[i].Key()] = services[i]
	}
	downtimesByObj := make(map[sla.Object][]domain.Downtime)
	for i := range downtimes {
		dt := downtimes[i]
		o := sla.Object{Type: dt.ObjectType, HostName: dt.HostName, ServiceDesc: dt.ServiceDesc}
		downtimesByObj[o] = append(downtimesByObj[o], dt)
	}
	return brokerSLAPreloadedState{
		hostsByName:    hostsByName,
		servicesByKey:  servicesByKey,
		downtimesByObj: downtimesByObj,
	}, nil
}

func (d *Daemon) measureSLASegment(
	ctx context.Context,
	task sla.SegmentTask,
	tpName string,
	tpEval *timeperiod.Evaluator,
	burnEnd time.Time,
	pre *brokerSLAPreloadedState,
) (map[sla.Object]sla.Availability, map[sla.Object]sla.BurnWindowMeasurements, error) {
	var meter *sla.Meter
	if !task.BurnOnly {
		meter = sla.NewMeter(task.Segment, false)
	}
	var burnMeter *sla.BurnWindowMeter
	if !burnEnd.IsZero() {
		burnMeter = sla.NewBurnWindowMeterWithCap(burnEnd, false, len(task.Objects))
	}
	if tpName != "" && tpEval != nil {
		if meter != nil {
			meter.Within(sla.Parts(tpEval, tpName, task.Segment))
		}
		burnMeter.Within(tpEval, tpName)
	}

	tracked := make([]sla.Object, 0, len(task.Objects))
	for _, obj := range task.Objects {
		switch obj.Type {
		case domain.ObjectHost:
			h, ok := pre.hostsByName[obj.HostName]
			if !ok {
				continue
			}
			tracked = append(tracked, obj)
			if meter != nil {
				meter.Track(obj, h.LastHardState.String(), h.LastHardStateChange, pre.downtimesByObj[obj])
			}
			burnMeter.Track(obj, h.LastHardState.String(), h.LastHardStateChange, pre.downtimesByObj[obj])
		case domain.ObjectService:
			svc, ok := pre.servicesByKey[domain.ServiceKey{HostName: obj.HostName, Description: obj.ServiceDesc}]
			if !ok {
				continue
			}
			tracked = append(tracked, obj)
			if meter != nil {
				meter.Track(obj, svc.LastHardState.String(), svc.LastHardStateChange, pre.downtimesByObj[obj])
			}
			burnMeter.Track(obj, svc.LastHardState.String(), svc.LastHardStateChange, pre.downtimesByObj[obj])
		default:
		}
	}
	if len(tracked) == 0 {
		return nil, nil, nil
	}

	// Extend the single history read back to min(seg.From, burnEnd-24h) when
	// measuring live burn rates so 1h/6h/24h windows always use exact raw
	// state transitions with zero extra DB queries and zero rollup proration.
	histSeg := sla.BurnRateHistoryPeriod(task.Segment, burnEnd)
	filter := buildBrokerSLASegmentHistoryFilter(tracked, histSeg)
	earlier := filter
	earlier.From, earlier.To = nil, nil
	initChanges, err := d.store.LastStateChanges(ctx, earlier, histSeg.From)
	if err != nil {
		return nil, nil, err
	}
	for i := range initChanges {
		if meter != nil {
			meter.Observe(&initChanges[i])
		}
		burnMeter.Observe(&initChanges[i])
	}
	if err := d.store.EachStateChange(ctx, filter, func(e *domain.StateHistoryEntry) error {
		if meter != nil {
			meter.Observe(e)
		}
		burnMeter.Observe(e)
		return nil
	}); err != nil {
		return nil, nil, err
	}
	var out map[sla.Object]sla.Availability
	if meter != nil {
		rep := meter.Report()
		out = make(map[sla.Object]sla.Availability, len(rep))
		for i := range rep {
			a := rep[i]
			out[sla.Object{Type: a.ObjectType, HostName: a.HostName, ServiceDesc: a.ServiceDesc}] = a
		}
	}
	return out, burnMeter.Report(), nil
}

func decodeSLATargetConfigs(r io.Reader) ([]sla.ConfiguredTarget, *timeperiod.Evaluator, error) {
	var parsed struct {
		Hosts       []domain.Host       `json:"hosts"`
		Services    []domain.Service    `json:"services"`
		TimePeriods []domain.TimePeriod `json:"time_periods"`
	}
	if err := json.NewDecoder(r).Decode(&parsed); err != nil {
		return nil, nil, err
	}
	targets := sla.ExtractConfiguredTargets(parsed.Hosts, parsed.Services, "", "", "", "", config.VarSLAManaged)
	return targets, timeperiod.NewEvaluator(parsed.TimePeriods), nil
}

func (d *Daemon) loadSLATargetConfigs(ctx context.Context) ([]sla.ConfiguredTarget, *timeperiod.Evaluator, error) {
	curHash := d.currentConfigHash()
	if curHash != "" {
		d.slaCfg.mu.Lock()
		if d.slaCfg.loaded && d.slaCfg.hash == curHash {
			targets, tpEval := d.slaCfg.targets, d.slaCfg.tpEval
			d.slaCfg.mu.Unlock()
			return targets, tpEval, nil
		}
		d.slaCfg.mu.Unlock()
	}

	raw, err := d.compressedConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) == 0 {
		return nil, nil, nil
	}

	d.slaCfg.mu.Lock()
	if d.slaCfg.loaded && ((curHash != "" && d.slaCfg.hash == curHash) || (curHash == "" && bytes.Equal(d.slaCfg.raw, raw))) {
		targets, tpEval := d.slaCfg.targets, d.slaCfg.tpEval
		d.slaCfg.mu.Unlock()
		return targets, tpEval, nil
	}
	d.slaCfg.mu.Unlock()

	type parsedSLA struct {
		targets []sla.ConfiguredTarget
		tpEval  *timeperiod.Evaluator
	}
	parsed, err := readConfig(raw, func(r io.Reader) (parsedSLA, error) {
		targets, tpEval, dErr := decodeSLATargetConfigs(r)
		return parsedSLA{targets: targets, tpEval: tpEval}, dErr
	})
	if err != nil {
		return nil, nil, err
	}

	d.slaCfg.mu.Lock()
	d.slaCfg.loaded = true
	d.slaCfg.hash = curHash
	d.slaCfg.raw = raw
	d.slaCfg.targets = parsed.targets
	d.slaCfg.tpEval = parsed.tpEval
	d.slaCfg.mu.Unlock()
	return parsed.targets, parsed.tpEval, nil
}
