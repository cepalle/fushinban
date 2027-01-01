// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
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
	// addsContacts and addsGroups keep the contacts of the object besides those of the escalation.
	addsContacts, addsGroups bool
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
		contactGroups: getList(blk, "contact_groups"),
		time: domain.EscalationTime{
			FirstNotificationTime: units("first_notification_time"),
			LastNotificationTime:  units("last_notification_time"),
		},
		addsContacts: blk.addsContacts,
		addsGroups:   blk.addsContactGroups,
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
	addObjErr := func(object, msg string) {
		issue := ValidationIssue{Severity: "error", Object: object, Message: msg}
		if b.cfg.locations != nil {
			if loc, ok := b.cfg.locations[object]; ok {
				issue.File = loc.File
				issue.Line = loc.Line
			}
		}
		b.issues = append(b.issues, issue)
	}
	lookup := func(object, name string) (escalationTerms, bool) {
		t, ok := byName[name]
		if !ok {
			addObjErr(object, fmt.Sprintf("unknown escalation %q", name))
		}
		return t, ok
	}
	limit := maxRelationEdges()
hostEscLoop:
	for _, host := range slices.Sorted(maps.Keys(b.hostEscalations)) {
		for _, name := range b.hostEscalations[host] {
			if t, ok := lookup("host:"+host, name); ok {
				if t, ok = t.restrictTo(validHostEscOpts); ok {
					if len(b.cfg.HostEscs) >= limit {
						addObjErr("host:"+host, fmt.Sprintf("hostescalation expansion exceeds limit of %d entries", limit))
						break hostEscLoop
					}
					b.cfg.HostEscs = append(b.cfg.HostEscs, b.hostEscalation(&t, host))
					if b.cfg.locations != nil {
						if loc, okLoc := b.cfg.locations["host:"+host]; okLoc {
							b.cfg.locations["hostescalation:"+host] = loc
						}
					}
				}
			}
		}
	}
svcEscLoop:
	for _, key := range slices.SortedFunc(maps.Keys(b.serviceEscalations), compareServiceKeys) {
		for _, name := range b.serviceEscalations[key] {
			if t, ok := lookup("service:"+key.String(), name); ok {
				if t, ok = t.restrictTo(validServiceEscOpts); ok {
					if len(b.cfg.ServiceEscs) >= limit {
						addObjErr("service:"+key.String(), fmt.Sprintf("serviceescalation expansion exceeds limit of %d entries", limit))
						break svcEscLoop
					}
					b.cfg.ServiceEscs = append(b.cfg.ServiceEscs, b.serviceEscalation(&t, key))
					if b.cfg.locations != nil {
						if loc, okLoc := b.cfg.locations["service:"+key.String()]; okLoc {
							b.cfg.locations[fmt.Sprintf("serviceescalation:%s/%s", key.HostName, key.Description)] = loc
						}
					}
				}
			}
		}
	}
}

// buildServiceMasters turns the service_dependencies directives, "host,service,host,service", into
// dependencies. An empty host is that of the service.
func (b *objectBuilder) buildServiceMasters() {
	limit := maxRelationEdges()
	for _, key := range slices.SortedFunc(maps.Keys(b.serviceMasters), compareServiceKeys) {
		obj := "service:" + key.String()
		items := b.serviceMasters[key]
		if len(items) == 1 {
			items = []string{"", items[0]}
		}
		if len(items)%2 != 0 {
			issue := ValidationIssue{
				Severity: "error", Object: obj,
				Message: fmt.Sprintf("invalid service_dependencies %q (expected \"host,service,host,service\")", strings.Join(items, ",")),
			}
			if b.cfg.locations != nil {
				if loc, ok := b.cfg.locations[obj]; ok {
					issue.File, issue.Line = loc.File, loc.Line
				}
			}
			b.issues = append(b.issues, issue)
			continue
		}
		for pair := range slices.Chunk(items, 2) {
			if len(b.cfg.ServiceDeps) >= limit {
				issue := ValidationIssue{
					Severity: "error", Object: obj,
					Message: fmt.Sprintf("servicedependency expansion exceeds limit of %d edges", limit),
				}
				if b.cfg.locations != nil {
					if loc, ok := b.cfg.locations[obj]; ok {
						issue.File, issue.Line = loc.File, loc.Line
					}
				}
				b.issues = append(b.issues, issue)
				return
			}
			masterHost := defaultStr(pair[0], key.HostName)
			b.cfg.ServiceDeps = append(b.cfg.ServiceDeps, domain.ServiceDependency{
				HostName:                    masterHost,
				ServiceDescription:          pair[1],
				DependentHostName:           key.HostName,
				DependentServiceDescription: key.Description,
				NotificationFailureCriteria: []string{"u", "c", "w"},
				InheritsParent:              true,
			})
			if b.cfg.locations != nil {
				if loc, ok := b.cfg.locations[obj]; ok {
					b.cfg.locations[fmt.Sprintf("servicedependency:%s/%s->%s/%s", masterHost, pair[1], key.HostName, key.Description)] = loc
				}
			}
		}
	}
}
