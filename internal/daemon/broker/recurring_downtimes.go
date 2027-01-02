// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"fmt"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultRecurringDowntimeInterval = time.Minute
	recurringDowntimeHorizon         = downtime.DefaultMaterializeHorizon
	recurringDowntimeLeaseKey        = "broker-recurring-downtime-materializer"
	recurringDowntimeLeaseTTL        = 35 * time.Second
)

// DowntimeCommandSender dispatches synthesized downtime commands to a Scheduler.
type DowntimeCommandSender func(ctx context.Context, cmd domain.ExternalCommand) error

func (d *Daemon) signalRecurringReconcile() {
	if d.recurringCh == nil {
		return
	}
	select {
	case d.recurringCh <- struct{}{}:
	default:
	}
}

// runRecurringDowntimeReconciler materializes upcoming recurring maintenance
// windows on startup (when active), upon activation, and every 60 seconds.
func (d *Daemon) runRecurringDowntimeReconciler(ctx context.Context) {
	tryRun := func() {
		d.mu.RLock()
		standby := d.configPushed && !d.active
		hasScheds := len(d.schedulers) > 0
		d.mu.RUnlock()
		if standby || !hasScheds {
			return
		}
		runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		if _, err := d.ReconcileRecurringDowntimesOnce(runCtx, d.clk.Now().UTC(), nil); err != nil && ctx.Err() == nil {
			d.logger.Warn("periodic recurring downtime reconciliation failed", "err", err)
		}
	}

	// Guarded startup pass when already configured and active.
	tryRun()

	ticker := time.NewTicker(defaultRecurringDowntimeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.recurringCh:
			tryRun()
		case <-ticker.C:
			tryRun()
		}
	}
}

// ReconcileRecurringDowntimesOnce acquires the cluster materializer lease and
// materializes upcoming occurrences within the 48-hour horizon for all enabled
// recurring maintenance schedules, skipping any deterministic occurrence ID
// already stored (including cancelled occurrences).
func (d *Daemon) ReconcileRecurringDowntimesOnce(ctx context.Context, now time.Time, send DowntimeCommandSender) (int, error) {
	if d.store == nil {
		return 0, nil
	}
	d.recurringMu.Lock()
	defer d.recurringMu.Unlock()

	if _, acquired, err := d.store.AcquireOrRenewLease(ctx, recurringDowntimeLeaseKey, d.instanceID, recurringDowntimeLeaseTTL); err != nil {
		return 0, fmt.Errorf("acquire recurring downtime lease: %w", err)
	} else if !acquired {
		return 0, nil
	}

	schedules, err := d.store.ListRecurringDowntimes(ctx)
	if err != nil {
		return 0, fmt.Errorf("list recurring downtimes: %w", err)
	}
	if len(schedules) == 0 {
		clear(d.recurringSettled)
		return 0, nil
	}
	return d.materializeSchedulesLocked(ctx, schedules, now, send, true)
}

// TriggerRecurringDowntimeAsync wakes the background recurring downtime
// reconciler without blocking the caller or acquiring recurringMu.
// It satisfies api.RecurringDowntimeMaterializer.
func (d *Daemon) TriggerRecurringDowntimeAsync() {
	d.signalRecurringReconcile()
}

// MaterializeNow synchronously materializes upcoming occurrences within the
// 48-hour horizon for a single recurring maintenance schedule. Intended for
// deterministic tests and targeted synchronous reconciliation.
func (d *Daemon) MaterializeNow(ctx context.Context, r domain.RecurringDowntime) error {
	if d.store == nil || !r.Enabled {
		return nil
	}
	d.recurringMu.Lock()
	defer d.recurringMu.Unlock()

	_, err := d.materializeSchedulesLocked(ctx, []domain.RecurringDowntime{r}, d.clk.Now().UTC(), nil, false)
	return err
}

func (d *Daemon) materializeSchedulesLocked(
	ctx context.Context,
	schedules []domain.RecurringDowntime,
	now time.Time,
	send DowntimeCommandSender,
	pruneSettled bool,
) (int, error) {
	if send == nil {
		send = d.SendCommand
	}
	if d.recurringSettled == nil {
		d.recurringSettled = make(map[recurringWindowKey]recurringScheduleSig)
	}

	d.mu.RLock()
	configHash := d.configHash
	d.mu.RUnlock()

	due, activeKeys := computeDueRecurringSchedules(schedules, d.recurringSettled, configHash, now, recurringDowntimeHorizon)
	if pruneSettled {
		for k := range d.recurringSettled {
			if _, stillActive := activeKeys[k]; !stillActive {
				delete(d.recurringSettled, k)
			}
		}
	}
	if len(due) == 0 {
		return 0, nil
	}

	needHosts, needServices := dueSchedulesNeedInventory(due)
	var (
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
		cat      *catalog.Catalog
		err      error
	)
	if needHosts {
		hosts, err = d.store.ListHosts(ctx, store.HostFilter{StatesOnly: true})
		if err != nil {
			return 0, fmt.Errorf("list hosts for recurring downtimes: %w", err)
		}
	}
	if needServices {
		services, err = d.store.ListServices(ctx, store.ServiceFilter{StatesOnly: true})
		if err != nil {
			return 0, fmt.Errorf("list services for recurring downtimes: %w", err)
		}
	}
	if needHosts || needServices {
		// Best-effort catalog lookup supplements live status with configured group memberships.
		cat, _ = d.Catalog(ctx) //nolint:errcheck // live host/service status remains authoritative fallback
	}

	candPlan := planDueRecurringDowntimeCandidates(due, hosts, services, cat, now)
	for _, tr := range candPlan.Truncated {
		d.logger.Warn("recurring downtime schedule exceeded target cap; truncating materialization",
			"schedule_id", tr.ScheduleID,
			"schedule_name", tr.ScheduleName,
			"target_type", tr.TargetType,
			"target_name", tr.TargetName,
			"total_targets", tr.TotalTargets,
			"cap", tr.Cap,
		)
	}

	var existing map[string]domain.Downtime
	if len(candPlan.CandidateIDs) > 0 {
		// Direct primary-key lookup (no 5,000-row cap) ensures existing active or
		// cancelled rec: rows are never dropped or resurrected.
		existing, err = d.store.GetDowntimesByIDs(ctx, candPlan.CandidateIDs)
		if err != nil {
			return 0, fmt.Errorf("lookup existing recurring downtimes: %w", err)
		}
	}

	plan := filterExistingMaterializedItems(candPlan.Items, existing)
	materialized := 0
	var failedWindows map[recurringWindowKey]struct{}
	for i := range plan {
		if ctx.Err() != nil {
			return materialized, ctx.Err()
		}
		item := &plan[i]
		wKey := recurringWindowKey{scheduleID: item.ScheduleID, windowID: item.WindowID}
		if err := send(ctx, item.Command); err != nil {
			d.logger.Warn("materialize recurring downtime command failed",
				"downtime_id", item.Downtime.ID,
				"host", item.Downtime.HostName,
				"service", item.Downtime.ServiceDesc,
				"err", err,
			)
			if failedWindows == nil {
				failedWindows = make(map[recurringWindowKey]struct{})
			}
			failedWindows[wKey] = struct{}{}
			continue
		}
		if err := d.store.UpsertDowntime(ctx, item.Downtime); err != nil {
			d.logger.Warn("persist materialized recurring downtime failed",
				"downtime_id", item.Downtime.ID,
				"err", err,
			)
			if failedWindows == nil {
				failedWindows = make(map[recurringWindowKey]struct{})
			}
			failedWindows[wKey] = struct{}{}
		}
		materialized++
	}

	if ctx.Err() == nil {
		for i := range due {
			ds := &due[i]
			for _, w := range ds.Windows {
				k := recurringWindowKey{scheduleID: ds.Schedule.ID, windowID: w.ID}
				if _, failed := failedWindows[k]; !failed {
					d.recurringSettled[k] = ds.Sig
				}
			}
		}
	}
	return materialized, nil
}
