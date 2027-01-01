// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// downtimeBook holds the downtimes of hosts, services and contacts. Guarded by Daemon.mu.
type downtimeBook struct {
	downtimes     map[string]domain.Downtime
	downtimesPeak int
	// downtimeDepth counts the downtimes in force for each object that has some.
	downtimeDepth map[checkKey]int
	// waitingFlexible are the objects whose next problem may start a downtime.
	waitingFlexible map[checkKey]bool
	// downtimesDirty marks structural changes (add/cancel/prune/adopt) requiring depth refresh
	// even when advanceDowntimes returns zero state transitions.
	downtimesDirty bool
	// nextDowntimePurge is the earliest time at which an inactive downtime reaches endedDowntimeMemory.
	nextDowntimePurge time.Time
	// maintenance is the downtime that the maintenance_period of an object last made.
	maintenance           map[checkKey]maintenanceRun
	lastMaintenanceMinute int64

	contactDowntimes          map[string]domain.ContactDowntime
	contactDowntimesByContact map[string]map[string]struct{}
}

func newDowntimeBook() downtimeBook {
	return downtimeBook{
		downtimes:                 make(map[string]domain.Downtime),
		maintenance:               make(map[checkKey]maintenanceRun),
		downtimeDepth:             make(map[checkKey]int),
		contactDowntimes:          make(map[string]domain.ContactDowntime),
		contactDowntimesByContact: make(map[string]map[string]struct{}),
	}
}

func (b *downtimeBook) putDowntimeLocked(dt domain.Downtime) {
	b.downtimes[dt.ID] = dt
	b.downtimesPeak = max(b.downtimesPeak, len(b.downtimes))
	b.downtimesDirty = true
}

func (b *downtimeBook) putContactDowntimeLocked(cd domain.ContactDowntime) {
	b.contactDowntimes[cd.ID] = cd
	ids := b.contactDowntimesByContact[cd.ContactName]
	if ids == nil {
		ids = make(map[string]struct{}, 1)
		b.contactDowntimesByContact[cd.ContactName] = ids
	}
	ids[cd.ID] = struct{}{}
}

func (b *downtimeBook) deleteContactDowntimeLocked(id string) {
	cd, ok := b.contactDowntimes[id]
	if !ok {
		return
	}
	delete(b.contactDowntimes, id)
	if ids := b.contactDowntimesByContact[cd.ContactName]; ids != nil {
		delete(ids, id)
		if len(ids) == 0 {
			delete(b.contactDowntimesByContact, cd.ContactName)
		}
	}
}

// findDowntimeLocked returns the downtime ref designates, by its ID or by its number.
func (b *downtimeBook) findDowntimeLocked(ref string) (domain.Downtime, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return domain.Downtime{}, fmt.Errorf("%w: downtime id is required", domain.ErrValidation)
	}
	if dt, ok := b.downtimes[ref]; ok {
		return dt, nil
	}
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil && n > 0 {
		for _, dt := range b.downtimes {
			if dt.Number() == n {
				return dt, nil
			}
		}
	}
	return domain.Downtime{}, fmt.Errorf("%w: unknown downtime %q", ErrNotFound, ref)
}

// findContactDowntimeLocked does the same for a contact downtime.
func (b *downtimeBook) findContactDowntimeLocked(ref string) (domain.ContactDowntime, bool) {
	if cd, ok := b.contactDowntimes[ref]; ok {
		return cd, true
	}
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil {
		for _, cd := range b.contactDowntimes {
			if cd.Number() == n {
				return cd, true
			}
		}
	}
	return domain.ContactDowntime{}, false
}

func (d *Daemon) scheduleDowntimesLocked(cmd *domain.ExternalCommand, targets []checkKey, fx *effects) error {
	start, end, err := commandWindow(cmd, fx.now)
	if err != nil {
		return err
	}
	model := domain.Downtime{
		Author:    cmd.Author,
		Comment:   cmd.Comment,
		StartTime: start,
		EndTime:   end,
		Fixed:     cmd.Fixed == nil || *cmd.Fixed,
		CreatedAt: fx.now,
	}
	if !model.Fixed {
		model.Duration = cmp.Or(max(cmd.Duration, 0), end.Sub(start))
	}
	if ref := strings.TrimSpace(cmd.TriggerID); ref != "" && ref != "0" {
		parent, err := d.findDowntimeLocked(ref)
		if err != nil {
			return err
		}
		model.TriggeredBy = parent.ID
	}

	baseID := commandID(cmd)
	var created []string
	for _, key := range targets {
		dt := model
		dt.ObjectType, dt.HostName, dt.ServiceDesc = key.objectType, key.hostName, key.svcDesc
		switch {
		case cmd.Scope == domain.ScopeObject:
			dt.ID = baseID
		case cmd.Scope == domain.ScopeHostTree && key == hostCheckKey(cmd.HostName):
			dt.ID = baseID
		case cmd.Scope == domain.ScopeHostTree:
			dt.ID = baseID + ":child:" + key.hostName
			dt.Propagated = true
			if cmd.Triggered {
				dt.TriggeredBy = baseID
			}
		case key.isHost():
			dt.ID = baseID + ":host:" + key.hostName
		default:
			dt.ID = baseID + ":svc:" + key.hostName + ":" + key.svcDesc
		}
		if _, known := d.downtimes[dt.ID]; known {
			continue // the command was sent again
		}
		dt.TriggerID = int64(d.ids.next(fx.now))
		d.putDowntimeLocked(dt)
		created = append(created, dt.ID)
	}
	d.refreshDowntimesLocked(fx, true)
	for _, id := range created {
		// Those that started were published on that occasion.
		if dt, ok := d.downtimes[id]; ok && dt.StartedAt == nil {
			fx.publish(domain.BrokDowntime, dt)
		}
	}
	return nil
}

func (d *Daemon) cancelDowntimeLocked(cmd *domain.ExternalCommand, fx *effects) error {
	if err := d.checkOwnedLocked(cmd); err != nil {
		return err
	}
	dt, err := d.findDowntimeLocked(cmd.TargetID)
	if err != nil {
		return err
	}
	if err := d.checkTargetLocked(cmd, downtimeKey(&dt)); err != nil {
		return err
	}
	d.cancelDowntimesLocked([]string{dt.ID}, fx)
	return nil
}

// cancelMatchingDowntimesLocked cancels the downtimes that meet every criterion of the command.
func (d *Daemon) cancelMatchingDowntimesLocked(cmd *domain.ExternalCommand, fx *effects) error {
	if cmd.HostName == "" && cmd.HostGroup == "" && cmd.StartTime == nil && cmd.Comment == "" {
		return fmt.Errorf("%w: which downtimes to cancel is required", domain.ErrValidation)
	}
	if err := d.checkOwnedLocked(cmd); err != nil {
		return err
	}
	var ids []string
	for id, dt := range d.downtimes {
		if (cmd.HostName != "" && dt.HostName != cmd.HostName) ||
			(cmd.HostGroup != "" && !slices.Contains(d.hostCfg[dt.HostName].HostGroups, cmd.HostGroup)) ||
			(cmd.ServiceDesc != "" && dt.ServiceDesc != cmd.ServiceDesc) ||
			(cmd.StartTime != nil && dt.StartTime.Unix() != cmd.StartTime.Unix()) ||
			(cmd.Comment != "" && dt.Comment != cmd.Comment) {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return fmt.Errorf("%w: no downtime matches", ErrNotFound)
	}
	slices.Sort(ids)
	d.cancelDowntimesLocked(ids, fx)
	return nil
}

// cancelDowntimesLocked cancels downtimes and those they trigger.
func (d *Daemon) cancelDowntimesLocked(ids []string, fx *effects) {
	var interrupted []domain.Downtime
	for _, id := range triggeredWith(d.downtimes, ids) {
		dt, ok := d.downtimes[id]
		if !ok || dt.Cancelled {
			continue
		}
		wasActive := dt.Active
		dt.Cancelled, dt.Active = true, false
		d.downtimes[id] = dt
		d.downtimesDirty = true
		fx.publish(domain.BrokDowntime, dt)
		if wasActive {
			interrupted = append(interrupted, dt)
		}
	}
	d.refreshDowntimesLocked(fx, true)
	told := make(map[checkKey]bool)
	for i := range interrupted {
		if key := downtimeKey(&interrupted[i]); d.downtimeDepth[key] == 0 && !told[key] {
			told[key] = true
			d.announceDowntimeLocked(&interrupted[i], domain.NotificationDowntimeCancelled, fx)
		}
	}
}

// announceDowntimeChangesLocked notifies the contacts of the objects that entered or left a
// period of downtime. Downtimes that overlap make a single period.
func (d *Daemon) announceDowntimeChangesLocked(changed []domain.Downtime, depthBefore map[checkKey]int, fx *effects) {
	told := make(map[checkKey]bool)
	for i := range changed {
		key := downtimeKey(&changed[i])
		was, is := depthBefore[key] > 0, d.downtimeDepth[key] > 0
		if was == is || changed[i].Active != is || told[key] {
			continue
		}
		told[key] = true
		typ := domain.NotificationDowntimeEnd
		if is {
			typ = domain.NotificationDowntimeStart
		}
		d.announceDowntimeLocked(&changed[i], typ, fx)
	}
}

func (d *Daemon) announceDowntimeLocked(dt *domain.Downtime, typ domain.NotificationType, fx *effects) {
	d.announceLocked(downtimeKey(dt), announcement{typ: typ, option: "s", author: dt.Author, comment: dt.Comment}, fx)
}

// startsWaitingDowntimeLocked reports whether one of the outcomes is a problem that a flexible
// downtime was waiting for.
func (d *Daemon) startsWaitingDowntimeLocked(outcomes []pendingOutcome) bool {
	if len(d.waitingFlexible) == 0 {
		return false
	}
	return slices.ContainsFunc(outcomes, func(po pendingOutcome) bool {
		return d.waitingFlexible[po.key] && d.hasProblemLocked(po.key)
	})
}

// refreshDowntimesLocked starts and ends the downtimes whose time has come and forgets old ones.
// announce tells whether contacts are notified of it.
func (d *Daemon) refreshDowntimesLocked(fx *effects, announce bool) {
	if len(d.downtimes) > 0 || len(d.downtimeDepth) > 0 {
		changed := advanceDowntimes(d.downtimes, fx.now, d.hasProblemLocked)
		for i := range changed {
			d.downtimes[changed[i].ID] = changed[i]
			fx.publish(domain.BrokDowntime, changed[i])
		}
		purgeDue := !d.nextDowntimePurge.IsZero() && fx.now.After(d.nextDowntimePurge)
		if len(changed) > 0 || d.downtimesDirty || purgeDue {
			before := d.downtimeDepth
			d.updateDowntimeDepthLocked(fx)
			if announce && len(changed) > 0 {
				d.announceDowntimeChangesLocked(changed, before, fx)
			}
		}
	}
	for id, cd := range d.contactDowntimes {
		active := !cd.Cancelled && !fx.now.Before(cd.StartTime) && fx.now.Before(cd.EndTime)
		if active != cd.Active {
			cd.Active = active
			d.contactDowntimes[id] = cd
			fx.publish(domain.BrokContactDowntime, cd)
		}
		if cd.Cancelled || fx.now.After(cd.EndTime.Add(endedDowntimeMemory)) {
			d.deleteContactDowntimeLocked(id)
		}
	}
}

// updateDowntimeDepthLocked carries the downtimes in force over to the status of their objects.
func (d *Daemon) updateDowntimeDepthLocked(fx *effects) {
	depth := make(map[checkKey]int)
	waiting := make(map[checkKey]bool)
	var nextPurge time.Time
	for id, dt := range d.downtimes {
		switch {
		case dt.Active:
			depth[downtimeKey(&dt)]++
		case dt.Cancelled || fx.now.After(dt.ExpiresAt().Add(endedDowntimeMemory)):
			delete(d.downtimes, id)
		default:
			if waitsForProblem(&dt) {
				waiting[downtimeKey(&dt)] = true
			}
			if purgeAt := dt.ExpiresAt().Add(endedDowntimeMemory); nextPurge.IsZero() || purgeAt.Before(nextPurge) {
				nextPurge = purgeAt
			}
		}
	}
	for key := range d.downtimeDepth {
		if _, still := depth[key]; !still {
			d.setDowntimeDepthLocked(key, 0, fx)
		}
	}
	for key, n := range depth {
		d.setDowntimeDepthLocked(key, n, fx)
	}
	d.downtimeDepth, d.waitingFlexible = depth, waiting
	d.downtimesDirty = false
	d.nextDowntimePurge = nextPurge
}

func (d *Daemon) setDowntimeDepthLocked(key checkKey, depth int, fx *effects) {
	st, ok := d.statusLocked(key)
	if !ok || (*st.downtimeDepth == depth && *st.inDowntime == (depth > 0)) {
		return
	}
	*st.downtimeDepth, *st.inDowntime = depth, depth > 0
	d.publishStatusLocked(key, fx)
}

// adoptDowntimesLocked recomputes, without telling anybody, what downtimes make of statuses
// that were just loaded.
func (d *Daemon) adoptDowntimesLocked(fx *effects) {
	d.downtimeDepth = make(map[checkKey]int)
	for _, key := range d.objectsLocked() {
		if st, ok := d.statusLocked(key); ok && (*st.inDowntime || *st.downtimeDepth > 0) {
			d.downtimeDepth[key] = *st.downtimeDepth
		}
	}
	d.downtimesDirty = true
	d.refreshDowntimesLocked(fx, false)
}

func (d *Daemon) scheduleContactDowntimeLocked(cmd *domain.ExternalCommand, fx *effects) error {
	name := strings.TrimSpace(cmd.ContactName)
	if _, ok := d.contacts[name]; !ok {
		return fmt.Errorf("%w: unknown contact %q", ErrNotFound, name)
	}
	start, end, err := commandWindow(cmd, fx.now)
	if err != nil {
		return err
	}
	cd := domain.ContactDowntime{
		ID:          commandID(cmd),
		ContactName: name,
		Author:      cmd.Author,
		Comment:     cmd.Comment,
		StartTime:   start,
		EndTime:     end,
		Active:      !fx.now.Before(start),
		CreatedAt:   fx.now,
	}
	if _, known := d.contactDowntimes[cd.ID]; known {
		return nil // the command was sent again
	}
	d.putContactDowntimeLocked(cd)
	fx.publish(domain.BrokContactDowntime, cd)
	return nil
}

func (d *Daemon) cancelContactDowntimeLocked(cmd *domain.ExternalCommand, fx *effects) error {
	cd, ok := d.findContactDowntimeLocked(strings.TrimSpace(cmd.TargetID))
	if !ok || (cmd.ContactName != "" && cd.ContactName != cmd.ContactName) {
		return fmt.Errorf("%w: unknown contact downtime %q", ErrNotFound, cmd.TargetID)
	}
	cd.Cancelled, cd.Active = true, false
	fx.publish(domain.BrokContactDowntime, cd)
	d.deleteContactDowntimeLocked(cd.ID)
	return nil
}
