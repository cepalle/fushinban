// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	maintenancePrefix  = "maintenance:"
	maintenanceAuthor  = "system"
	maintenanceComment = "this downtime was automatically scheduled through a maintenance_period or a maintenance_check_command"
	// maintenanceHorizon bounds the downtime of a period that does not end: it is prolonged later.
	maintenanceHorizon = 8 * 24 * time.Hour
)

type maintenanceRun struct {
	id  string
	end time.Time
}

// scheduleMaintenanceLocked puts in downtime, once a minute, the objects whose maintenance_period
// begins. A downtime that an operator cancels does not come back before the next one.
func (d *Daemon) scheduleMaintenanceLocked(fx *effects) {
	minute := fx.now.Unix() / 60
	if minute == d.lastMaintenanceMinute {
		return
	}
	d.lastMaintenanceMinute = minute
	for period, objects := range d.maintenanceObjects {
		if !d.periods.IsActive(period, fx.now) {
			continue
		}
		end := d.periods.ActiveUntil(period, fx.now, maintenanceHorizon)
		for _, key := range objects {
			d.maintainLocked(key, end, fx)
		}
	}
}

func (d *Daemon) maintainLocked(key checkKey, end time.Time, fx *effects) {
	if _, ok := d.statusLocked(key); !ok {
		return
	}
	if run, known := d.maintenance[key]; known && fx.now.Before(run.end) {
		if !end.After(run.end) || run.end.Sub(fx.now) > maintenanceHorizon/2 {
			return
		}
		d.maintenance[key] = maintenanceRun{id: run.id, end: end}
		if dt, ok := d.downtimes[run.id]; ok && !dt.Cancelled {
			dt.EndTime = end
			d.putDowntimeLocked(dt)
			fx.publish(domain.BrokDowntime, dt)
		}
		return
	}
	dt := domain.Downtime{
		ID:          fmt.Sprintf("%s%s:%d", maintenancePrefix, key, end.Unix()),
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		Author:      maintenanceAuthor,
		Comment:     maintenanceComment,
		StartTime:   fx.now,
		EndTime:     end,
		Fixed:       true,
		CreatedAt:   fx.now,
		TriggerID:   int64(d.ids.next(fx.now)),
	}
	d.maintenance[key] = maintenanceRun{id: dt.ID, end: end}
	d.putDowntimeLocked(dt)
}

// adoptMaintenanceLocked recognizes the downtimes made by maintenance periods and checks among those that
// were just loaded.
func (d *Daemon) adoptMaintenanceLocked() {
	d.lastMaintenanceMinute = 0
	for id, dt := range d.downtimes {
		if strings.HasPrefix(id, maintenancePrefix) && !dt.Cancelled {
			d.maintenance[downtimeKey(&dt)] = maintenanceRun{id: id, end: dt.EndTime}
		}
	}
}

// maintenanceObjects lists the objects that each maintenance_period is for.
func maintenanceObjects(c *precompiledSlice) map[string][]checkKey {
	out := make(map[string][]checkKey)
	add := func(period string, key checkKey) {
		if period != "" && c.periods.Has(period) {
			out[period] = append(out[period], key)
		}
	}
	for name, h := range c.hostCfg {
		add(h.MaintenancePeriod, hostCheckKey(name))
	}
	for k, s := range c.svcCfg {
		add(s.MaintenancePeriod, serviceCheckKey(k))
	}
	return out
}
