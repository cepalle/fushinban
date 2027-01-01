// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"slices"
	"strings"
	"uuid"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
)

// ackBook holds the acknowledgements in force. Guarded by Daemon.mu.
type ackBook struct {
	acks      map[string]domain.Acknowledgement
	acksByObj map[checkKey]map[string]struct{}
}

func newAckBook() ackBook {
	return ackBook{
		acks:      make(map[string]domain.Acknowledgement),
		acksByObj: make(map[checkKey]map[string]struct{}),
	}
}

func ackKey(a *domain.Acknowledgement) checkKey {
	return makeCheckKey(a.ObjectType, a.HostName, a.ServiceDesc)
}

func (b *ackBook) putAckLocked(ack domain.Acknowledgement) {
	b.deleteAckLocked(ack.ID)
	b.acks[ack.ID] = ack
	key := ackKey(&ack)
	ids := b.acksByObj[key]
	if ids == nil {
		ids = make(map[string]struct{}, 1)
		b.acksByObj[key] = ids
	}
	ids[ack.ID] = struct{}{}
}

func (b *ackBook) deleteAckLocked(id string) {
	a, ok := b.acks[id]
	if !ok {
		return
	}
	delete(b.acks, id)
	key := ackKey(&a)
	delete(b.acksByObj[key], id)
	if len(b.acksByObj[key]) == 0 {
		delete(b.acksByObj, key)
	}
}

func (b *ackBook) hasStickyAckLocked(key checkKey) bool {
	for id := range b.acksByObj[key] {
		if b.acks[id].Sticky {
			return true
		}
	}
	return false
}

// ackType is the Nagios code of an acknowledgement: 1 when it ends with the next change of
// state, 2 when it lasts until the recovery.
func ackType(sticky bool) int {
	if sticky {
		return 2
	}
	return 1
}

func (d *Daemon) acknowledgeLocked(cmd *domain.ExternalCommand, key checkKey, st liveStatus, fx *effects) {
	ack := domain.Acknowledgement{
		ID:          uuid.New().String(),
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		Author:      cmd.Author,
		Comment:     cmd.Comment,
		Sticky:      cmd.Sticky,
		Persistent:  cmd.Persistent,
		Notify:      cmd.Notify,
		Active:      true,
		CreatedAt:   fx.now,
	}
	if cmd.ExpiresAt != nil && !cmd.ExpiresAt.IsZero() {
		expiresAt := cmd.ExpiresAt.UTC()
		ack.ExpiresAt = &expiresAt
	}
	d.putAckLocked(ack)
	setAckFields(st, &ack)
	fx.publish(domain.BrokAcknowledgement, ack)
	if cmd.Notify {
		d.notifyLocked(key, fsm.NotificationEvent{
			Type: domain.NotificationAcknowledgement, State: st.state, Output: d.outputLocked(key),
		}, cmd.Author, cmd.Comment, fx)
	}
}

func setAckFields(st liveStatus, ack *domain.Acknowledgement) {
	*st.acknowledged = true
	*st.ackType, *st.ackAuthor, *st.ackComment = ackType(ack.Sticky), ack.Author, ack.Comment
}

func clearAckFields(st liveStatus) {
	*st.acknowledged = false
	*st.ackType, *st.ackAuthor, *st.ackComment = 0, "", ""
}

func allAcks(*domain.Acknowledgement) bool { return true }

func nonStickyAcks(a *domain.Acknowledgement) bool { return !a.Sticky }

// dropAcksLocked ends the acknowledgements of an object that match and returns them.
func (d *Daemon) dropAcksLocked(key checkKey, match func(*domain.Acknowledgement) bool, fx *effects) []domain.Acknowledgement {
	var ids []string
	for id := range d.acksByObj[key] {
		if a := d.acks[id]; match(&a) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	dropped := make([]domain.Acknowledgement, 0, len(ids))
	for _, id := range ids {
		a := d.acks[id]
		a.Active = false
		d.deleteAckLocked(id)
		fx.publish(domain.BrokAcknowledgement, a)
		dropped = append(dropped, a)
	}
	return dropped
}

// endAcksLocked ends the acknowledgements of a problem that is over. The comments of persistent
// ones stay on the object.
func (d *Daemon) endAcksLocked(key checkKey, st liveStatus, fx *effects) {
	for _, a := range d.dropAcksLocked(key, allAcks, fx) {
		if a.Persistent && strings.TrimSpace(a.Comment) != "" {
			d.addCommentLocked(key, a.Author, a.Comment, true, fx)
		}
	}
	clearAckFields(st)
}

// dropNonStickyAcksLocked ends the acknowledgements that a change of problem state ends.
func (d *Daemon) dropNonStickyAcksLocked(key checkKey, st liveStatus, fx *effects) {
	if len(d.dropAcksLocked(key, nonStickyAcks, fx)) == 0 {
		return
	}
	for id := range d.acksByObj[key] {
		if a := d.acks[id]; a.Sticky {
			setAckFields(st, &a)
			return
		}
	}
}

// expireAcksLocked ends the acknowledgements that were given for a limited time.
func (d *Daemon) expireAcksLocked(fx *effects) {
	if len(d.acks) == 0 {
		return
	}
	expired := func(a *domain.Acknowledgement) bool {
		return a.ExpiresAt != nil && !fx.now.Before(*a.ExpiresAt)
	}
	var seen map[checkKey]struct{}
	var keys []checkKey
	for _, a := range d.acks {
		if !expired(&a) {
			continue
		}
		key := ackKey(&a)
		if seen == nil {
			seen = make(map[checkKey]struct{}, 4)
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		d.dropAcksLocked(key, expired, fx)
		if st, ok := d.statusLocked(key); ok && len(d.acksByObj[key]) == 0 {
			clearAckFields(st)
			d.publishStatusLocked(key, fx)
		}
	}
}
