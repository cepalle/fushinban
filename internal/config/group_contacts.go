// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"slices"

	"github.com/cepalle/shinken-go/internal/domain"
)

// notified is who hears of an object.
type notified struct{ contacts, groups []string }

func (n *notified) empty() bool { return len(n.contacts) == 0 && len(n.groups) == 0 }

func (n *notified) add(o notified) {
	n.contacts = mergeUniqueLists(n.contacts, o.contacts)
	n.groups = mergeUniqueLists(n.groups, o.groups)
}

func groupContacts(blk *RawBlock) notified {
	return notified{
		contacts: getList(blk, "contacts"),
		groups:   mergeUniqueLists(getList(blk, "contact_groups"), getList(blk, "contactgroups")),
	}
}

// applyHostGroupContacts adds the contacts of host groups to those of their hosts.
func (b *objectBuilder) applyHostGroupContacts() {
	for _, group := range slices.Sorted(maps.Keys(b.cfg.HostGrp)) {
		hg := b.cfg.HostGrp[group]
		who := notified{hg.Contacts, hg.ContactGroups}
		if who.empty() {
			continue
		}
		for _, name := range hg.Members {
			if h, ok := b.cfg.Hosts[name]; ok {
				n := notified{h.Contacts, h.ContactGroups}
				n.add(who)
				h.Contacts, h.ContactGroups = n.contacts, n.groups
				b.cfg.Hosts[name] = h
			}
		}
	}
}

// applyServiceGroupContacts adds the contacts of service groups to those of their services.
func (b *objectBuilder) applyServiceGroupContacts() {
	for _, group := range slices.Sorted(maps.Keys(b.cfg.ServiceGrp)) {
		sg := b.cfg.ServiceGrp[group]
		who := notified{sg.Contacts, sg.ContactGroups}
		if who.empty() {
			continue
		}
		for _, key := range sg.Members {
			if s, ok := b.cfg.Services[key]; ok {
				n := notified{s.Contacts, s.ContactGroups}
				n.add(who)
				s.Contacts, s.ContactGroups = n.contacts, n.groups
				b.cfg.Services[key] = s
			}
		}
	}
}

// recipientsOf completes the contacts of an escalation with those of the object it is about: all
// of them when the escalation names no one, and those of the lists that begin with "+".
func (t *escalationTerms) recipientsOf(contacts, groups []string) (c, g []string) {
	if len(t.contacts) == 0 && len(t.contactGroups) == 0 {
		return cloneStringSlice(contacts), cloneStringSlice(groups)
	}
	c, g = cloneStringSlice(t.contacts), cloneStringSlice(t.contactGroups)
	if t.addsContacts {
		c = mergeUniqueLists(c, contacts)
	}
	if t.addsGroups {
		g = mergeUniqueLists(g, groups)
	}
	return c, g
}

func (b *objectBuilder) hostEscalation(t *escalationTerms, name string) domain.HostEscalation {
	esc := t.forHost(name)
	h := b.cfg.Hosts[name]
	esc.Contacts, esc.ContactGroups = t.recipientsOf(h.Contacts, h.ContactGroups)
	return esc
}

func (b *objectBuilder) serviceEscalation(t *escalationTerms, key domain.ServiceKey) domain.ServiceEscalation {
	esc := t.forService(key)
	s := b.cfg.Services[key]
	esc.Contacts, esc.ContactGroups = t.recipientsOf(s.Contacts, s.ContactGroups)
	return esc
}
