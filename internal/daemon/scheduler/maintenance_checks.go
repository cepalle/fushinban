// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	// maintenanceIntervals is how long a downtime opened by a maintenance check lasts when no
	// later check prolongs or ends it, in intervals of that check.
	maintenanceIntervals = 3

	exitInProduction  = 0
	exitInMaintenance = 2
)

// reconcileMaintenanceChecksLocked plans the maintenance checks of the configuration just loaded.
// Those already planned or running stay as they are.
func (d *Daemon) reconcileMaintenanceChecksLocked(now time.Time) {
	for key := range d.maintenanceChecks.queuedKeys {
		if cfg, ok := d.configLocked(key); !ok || cfg.maintenanceCheck == nil {
			d.maintenanceChecks.removeScheduledItemLocked(key)
		}
	}
	for i, key := range d.maintenanceProbed {
		cfg, _ := d.configLocked(key)
		if d.maintenanceChecks.leased[key] > 0 {
			continue
		}
		due := now.Add(startupDelay(i, len(d.maintenanceProbed), cfg.maintenanceCheck.Interval))
		if item := d.maintenanceChecks.queuedKeys[key]; item != nil && item.dueAt.Before(now.Add(cfg.maintenanceCheck.Interval)) {
			due = item.dueAt
		}
		d.maintenanceChecks.rescheduleItemLocked(key, cfg.route, due)
	}
	for _, lease := range d.maintenanceChecks.inflight {
		if cfg, ok := d.configLocked(lease.key()); ok {
			lease.route = cfg.route
		}
	}
	d.maintenanceChecks.shrinkLocked()
}

// leaseMaintenanceChecksLocked hands to a Poller the maintenance checks that are due, up to limit.
func (d *Daemon) leaseMaintenanceChecksLocked(poller, realmKey string, tags []string, limit int, fx *effects) []domain.CheckRequest {
	d.maintenanceChecks.requeueExpiredCheckLeasesLocked(fx.now)
	var out []domain.CheckRequest
	for len(out) < limit {
		item := d.maintenanceChecks.popDueItemLocked(realmKey, tags, fx.now)
		if item == nil {
			break
		}
		req, ok := d.buildMaintenanceCheckLocked(item, fx)
		if !ok {
			continue
		}
		d.maintenanceChecks.addLeaseLocked(&inflightLease{
			req:      req,
			route:    item.route,
			leasedAt: fx.now,
			deadline: computeLeaseDeadline(fx.now, req.Timeout),
			poller:   poller,
			heapIdx:  -1,
		})
		out = append(out, req)
	}
	return out
}

func (d *Daemon) buildMaintenanceCheckLocked(item *scheduledItem, fx *effects) (domain.CheckRequest, bool) {
	key := item.key
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS || cfg.maintenanceCheck == nil {
		return domain.CheckRequest{}, false
	}
	mc := cfg.maintenanceCheck
	if !*st.activeChecks || !d.executesChecksLocked(key.objectType) {
		d.planMaintenanceCheckLocked(key, &cfg, fx.now)
		return domain.CheckRequest{}, false
	}
	if !d.periods.IsActive(mc.Period, fx.now) {
		if next, ok := d.periods.NextValidTime(mc.Period, fx.now.Add(time.Minute)); ok {
			d.maintenanceChecks.scheduleItemLocked(key, cfg.route, next, false)
		}
		return domain.CheckRequest{}, false
	}
	subject := d.commandSubjectLocked(key, fx.now)
	line, args, found, err := d.resolveCommandStrictLocked(mc.Command, subject.host, subject.hostStatus, subject.service, subject.serviceStatus, "", "", "", "", fx.now)
	if !found || err != nil {
		fx.warn("cannot prepare a maintenance check, trying again later", "object", key.String(), "command", mc.Command, "err", err)
		d.planMaintenanceCheckLocked(key, &cfg, fx.now)
		return domain.CheckRequest{}, false
	}
	timeout := d.globalSettings.ServiceCheckTimeout
	if key.isHost() {
		timeout = d.globalSettings.HostCheckTimeout
	}
	return domain.CheckRequest{
		ID:          d.nextReqID("mnt-"),
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		CommandLine: line,
		CommandArgs: args,
		Env:         d.envMacrosLocked(&subject, nil, message{}, fx.now),
		Timeout:     cmp.Or(max(cfg.checkTimeout, 0), max(timeout, 0)),
		ScheduledAt: item.dueAt,
		Realm:       cfg.realm,
		Scheduler:   d.opts.Name,
	}, true
}

// planMaintenanceCheckLocked plans the next maintenance check of an object.
func (d *Daemon) planMaintenanceCheckLocked(key checkKey, cfg *objectConfig, now time.Time) {
	wait := cfg.maintenanceCheck.Interval
	if now.Before(d.maintenance[key].end) {
		wait = cmp.Or(cfg.maintenanceCheck.RetryInterval, wait)
	}
	d.maintenanceChecks.scheduleItemLocked(key, cfg.route, now.Add(wait), false)
}

// applyMaintenanceCheckLocked opens, prolongs or ends the downtime of an object after its
// maintenance check. Any answer but "in maintenance" means "in production": a command that breaks
// must not silence the object.
func (d *Daemon) applyMaintenanceCheckLocked(res *domain.CheckResult, fx *effects) {
	key := makeCheckKey(res.ObjectType, res.HostName, res.ServiceDesc)
	cfg, ok := d.configLocked(key)
	if !ok || cfg.maintenanceCheck == nil {
		return
	}
	defer d.planMaintenanceCheckLocked(key, &cfg, fx.now)
	switch {
	case res.TimedOut:
		fx.warn("a maintenance check took too long, its result is ignored", "object", key.String())
		return
	case res.ExitCode == exitInMaintenance:
		d.maintainLocked(key, fx.now.Add(maintenanceIntervals*cfg.maintenanceCheck.Interval), fx)
	default:
		if res.ExitCode != exitInProduction {
			fx.warn("a maintenance check must exit with 0 (in production) or 2 (in maintenance)", "object", key.String(), "exit_code", res.ExitCode, "output", res.Output)
		}
		if cfg.maintenancePeriod == "" || !d.periods.IsActive(cfg.maintenancePeriod, fx.now) {
			d.endMaintenanceLocked(key, fx)
		}
	}
	d.refreshDowntimesLocked(fx, true)
}

// endMaintenanceLocked ends now the downtime that a maintenance period or check opened.
func (d *Daemon) endMaintenanceLocked(key checkKey, fx *effects) {
	run, known := d.maintenance[key]
	if !known {
		return
	}
	delete(d.maintenance, key)
	if dt, ok := d.downtimes[run.id]; ok && dt.Active && !dt.Cancelled {
		dt.EndTime = fx.now
		d.putDowntimeLocked(dt)
	}
}

// maintenanceProbed lists the objects that have a maintenance check, in a stable order.
func maintenanceProbed(c *precompiledSlice) []checkKey {
	var out []checkKey
	for _, name := range c.sortedHosts {
		if c.hostCfg[name].MaintenanceCheck != nil {
			out = append(out, hostCheckKey(name))
		}
		for _, desc := range c.hostServices[name] {
			k := domain.ServiceKey{HostName: name, Description: desc}
			if c.svcCfg[k].MaintenanceCheck != nil {
				out = append(out, serviceCheckKey(k))
			}
		}
	}
	return out
}
