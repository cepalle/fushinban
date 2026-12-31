// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// escalationTerms are what every kind of escalation says.
type escalationTerms struct {
	first, last   int
	interval      time.Duration
	period        string
	options       []string
	contacts      []string
	contactGroups []string
	time          domain.EscalationTime
}

// readEscalation reads the terms of an escalation. ownInterval is the interval of the definitions
// that do not set it, 0 to keep that of the host or service.
func (b *objectBuilder) readEscalation(blk *RawBlock, ownInterval time.Duration, onErr func(msg string)) escalationTerms {
	units := func(key string) time.Duration {
		return parseDurationDirAny(blk, []string{key}, 0, b.intervalUnit, onErr)
	}
	t := escalationTerms{
		first:         parseIntDir(blk, "first_notification", 1, onErr),
		last:          parseIntDir(blk, "last_notification", 0, onErr),
		interval:      ownInterval,
		period:        getStr(blk, "escalation_period"),
		options:       getList(blk, "escalation_options"),
		contacts:      getList(blk, "contacts"),
		contactGroups: mergeUniqueLists(getList(blk, "contact_groups"), getList(blk, "contactgroups")),
		time: domain.EscalationTime{
			FirstNotificationTime: units("first_notification_time"),
			LastNotificationTime:  units("last_notification_time"),
		},
	}
	switch getStr(blk, "notification_interval") {
	case "":
		t.time.KeepsInterval = ownInterval == 0
	case "-1":
		t.interval, t.time.KeepsInterval = 0, true
	default:
		t.interval = parseDurationDirAny(blk, []string{"notification_interval"}, ownInterval, b.intervalUnit, onErr)
	}
	if t.time.TimeBased() {
		t.first, t.last = 1, 0
	}
	return t
}

func (t *escalationTerms) forHost(name string) domain.HostEscalation {
	return domain.HostEscalation{
		HostName:             name,
		FirstNotification:    t.first,
		LastNotification:     t.last,
		NotificationInterval: t.interval,
		EscalationPeriod:     t.period,
		EscalationOptions:    cloneStringSlice(t.options),
		Contacts:             cloneStringSlice(t.contacts),
		ContactGroups:        cloneStringSlice(t.contactGroups),
		EscalationTime:       t.time,
	}
}

func (t *escalationTerms) forService(key domain.ServiceKey) domain.ServiceEscalation {
	return domain.ServiceEscalation{
		HostName:             key.HostName,
		ServiceDescription:   key.Description,
		FirstNotification:    t.first,
		LastNotification:     t.last,
		NotificationInterval: t.interval,
		EscalationPeriod:     t.period,
		EscalationOptions:    cloneStringSlice(t.options),
		Contacts:             cloneStringSlice(t.contacts),
		ContactGroups:        cloneStringSlice(t.contactGroups),
		EscalationTime:       t.time,
	}
}

// restrictTo returns the terms with the options that mean something for a kind of object. ok is
// false when none is left.
func (t escalationTerms) restrictTo(valid map[string]bool) (out escalationTerms, ok bool) {
	if len(t.options) == 0 {
		return t, true
	}
	t.options = slices.DeleteFunc(slices.Clone(t.options), func(o string) bool { return !valid[strings.ToLower(o)] })
	return t, len(t.options) > 0
}

// buildNamedEscalations expands the escalation objects of Shinken, that hosts and services name in
// their escalations directive.
func (b *objectBuilder) buildNamedEscalations() {
	byName := make(map[string]escalationTerms, len(b.escBlocks))
	for _, blk := range b.escBlocks {
		name := getStr(blk, "escalation_name")
		obj := "escalation:" + name
		if name == "" {
			b.addErr("escalation", blk, "missing escalation_name")
			continue
		}
		if _, dup := byName[name]; dup {
			b.addErr(obj, blk, fmt.Sprintf("duplicate escalation %q", name))
			continue
		}
		t := b.readEscalation(blk, 0, func(msg string) { b.addErr(obj, blk, msg) })
		t.time.Name = name
		for _, o := range t.options {
			if o = strings.ToLower(o); !validHostEscOpts[o] && !validServiceEscOpts[o] {
				b.addErr(obj, blk, fmt.Sprintf("invalid escalation_options option %q", o))
			}
		}
		byName[name] = t
	}
	lookup := func(object, name string) (escalationTerms, bool) {
		t, ok := byName[name]
		if !ok {
			b.issues = append(b.issues, ValidationIssue{Severity: "error", Object: object, Message: fmt.Sprintf("unknown escalation %q", name)})
		}
		return t, ok
	}
	for _, host := range slices.Sorted(maps.Keys(b.hostEscalations)) {
		for _, name := range b.hostEscalations[host] {
			if t, ok := lookup("host:"+host, name); ok {
				if t, ok = t.restrictTo(validHostEscOpts); ok {
					b.cfg.HostEscs = append(b.cfg.HostEscs, t.forHost(host))
				}
			}
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(b.serviceEscalations), compareServiceKeys) {
		for _, name := range b.serviceEscalations[key] {
			if t, ok := lookup("service:"+key.String(), name); ok {
				if t, ok = t.restrictTo(validServiceEscOpts); ok {
					b.cfg.ServiceEscs = append(b.cfg.ServiceEscs, t.forService(key))
				}
			}
		}
	}
}

// buildServiceMasters turns the service_dependencies directives, "host,service,host,service", into
// dependencies. An empty host is that of the service.
func (b *objectBuilder) buildServiceMasters() {
	for _, key := range slices.SortedFunc(maps.Keys(b.serviceMasters), compareServiceKeys) {
		items := b.serviceMasters[key]
		if len(items) == 1 {
			items = []string{"", items[0]}
		}
		if len(items)%2 != 0 {
			b.issues = append(b.issues, ValidationIssue{
				Severity: "error", Object: "service:" + key.String(),
				Message: fmt.Sprintf("invalid service_dependencies %q (expected \"host,service,host,service\")", strings.Join(items, ",")),
			})
			continue
		}
		for pair := range slices.Chunk(items, 2) {
			b.cfg.ServiceDeps = append(b.cfg.ServiceDeps, domain.ServiceDependency{
				HostName:                    defaultStr(pair[0], key.HostName),
				ServiceDescription:          pair[1],
				DependentHostName:           key.HostName,
				DependentServiceDescription: key.Description,
				NotificationFailureCriteria: []string{"u", "c", "w"},
				InheritsParent:              true,
			})
		}
	}
}
