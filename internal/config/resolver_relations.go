// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// applyExtInfo runs Pass 3.5: merges hostextinfo and serviceextinfo blocks
// onto compiled hosts and services without overwriting explicitly set fields.
func (b *objectBuilder) applyExtInfo() {
	b.applyHostExtInfo()
	b.applyServiceExtInfo()
}

func (b *objectBuilder) applyHostExtInfo() {
	for _, blk := range b.hostExtBlocks {
		targets := b.targetIdx.expand(getList(blk, "host_name"), mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups")))
		if len(targets) == 0 {
			b.addErr("hostextinfo", blk, "hostextinfo matches no hosts")
			continue
		}
		notes := getStr(blk, "notes")
		notesURL := getStr(blk, "notes_url")
		actionURL := getStr(blk, "action_url")
		iconImg := getStr(blk, "icon_image")
		iconAlt := getStr(blk, "icon_image_alt")
		statusMapImg := getStr(blk, "statusmap_image")
		coords2D := getStr(blk, "2d_coords")

		for _, hostName := range targets {
			h := b.cfg.Hosts[hostName]
			if h.Notes == "" && notes != "" {
				h.Notes = notes
			}
			if h.NotesURL == "" && notesURL != "" {
				h.NotesURL = notesURL
			}
			if h.ActionURL == "" && actionURL != "" {
				h.ActionURL = actionURL
			}
			if h.IconImage == "" && iconImg != "" {
				h.IconImage = iconImg
			}
			if h.IconImageAlt == "" && iconAlt != "" {
				h.IconImageAlt = iconAlt
			}
			if h.StatusMapImage == "" && statusMapImg != "" {
				h.StatusMapImage = statusMapImg
			}
			if h.Coords2D == "" && coords2D != "" {
				h.Coords2D = coords2D
			}
			b.cfg.Hosts[hostName] = h
		}
	}
}

func (b *objectBuilder) applyServiceExtInfo() {
	// Lazily build servicesByHost index only if any serviceextinfo uses wildcard "*".
	var servicesByHost map[string][]domain.ServiceKey
	for _, blk := range b.svcExtBlocks {
		desc := getStr(blk, "service_description")
		if desc == "" {
			b.addErr("serviceextinfo", blk, "missing service_description")
			continue
		}
		targets := b.targetIdx.expand(getList(blk, "host_name"), mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups")))
		if len(targets) == 0 {
			b.addErr("serviceextinfo:"+desc, blk, "serviceextinfo matches no hosts")
			continue
		}
		notes := getStr(blk, "notes")
		notesURL := getStr(blk, "notes_url")
		actionURL := getStr(blk, "action_url")
		iconImg := getStr(blk, "icon_image")
		iconAlt := getStr(blk, "icon_image_alt")
		statusMapImg := getStr(blk, "statusmap_image")
		coords2D := getStr(blk, "2d_coords")

		applySvcExt := func(key domain.ServiceKey) {
			svc := b.cfg.Services[key]
			if svc.Notes == "" && notes != "" {
				svc.Notes = notes
			}
			if svc.NotesURL == "" && notesURL != "" {
				svc.NotesURL = notesURL
			}
			if svc.ActionURL == "" && actionURL != "" {
				svc.ActionURL = actionURL
			}
			if svc.IconImage == "" && iconImg != "" {
				svc.IconImage = iconImg
			}
			if svc.IconImageAlt == "" && iconAlt != "" {
				svc.IconImageAlt = iconAlt
			}
			if svc.StatusMapImage == "" && statusMapImg != "" {
				svc.StatusMapImage = statusMapImg
			}
			if svc.Coords2D == "" && coords2D != "" {
				svc.Coords2D = coords2D
			}
			b.cfg.Services[key] = svc
		}

		if desc == "*" && servicesByHost == nil {
			servicesByHost = make(map[string][]domain.ServiceKey, len(b.cfg.Hosts))
			for key := range b.cfg.Services {
				servicesByHost[key.HostName] = append(servicesByHost[key.HostName], key)
			}
		}

		matched := 0
		for _, hostName := range targets {
			if desc == "*" {
				for _, key := range servicesByHost[hostName] {
					applySvcExt(key)
					matched++
				}
				continue
			}
			key := domain.ServiceKey{HostName: hostName, Description: desc}
			if _, ok := b.cfg.Services[key]; ok {
				applySvcExt(key)
				matched++
			}
		}
		if matched == 0 {
			b.addErr("serviceextinfo:"+desc, blk, fmt.Sprintf("serviceextinfo %q matches no services", desc))
		}
	}
}

// buildRelations runs Pass 4: expands host/service dependencies and escalations,
// hoisting block-invariant directives outside inner loops and cloning slices per
// emitted record so generated objects never share mutable backing arrays.
func (b *objectBuilder) buildRelations() {
	b.buildHostDependencies()
	b.buildServiceDependencies()
	b.buildHostEscalations()
	b.buildServiceEscalations()
}

func (b *objectBuilder) buildHostDependencies() {
	for _, blk := range b.hdepBlocks {
		masters := b.targetIdx.expand(getList(blk, "host_name"), mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups")))
		dependents := b.targetIdx.expand(getList(blk, "dependent_host_name"), mergeUniqueLists(getList(blk, "dependent_hostgroup_name"), getList(blk, "dependent_hostgroups")))
		execCrit := getList(blk, "execution_failure_criteria")
		notifCrit := getList(blk, "notification_failure_criteria")
		depPeriod := getStr(blk, "dependency_period")
		inheritsParent := getBool(blk, "inherits_parent", false, func(msg string) { b.addErr("hostdependency", blk, msg) })
		for _, m := range masters {
			for _, d := range dependents {
				if m == d {
					continue
				}
				b.cfg.HostDeps = append(b.cfg.HostDeps, domain.HostDependency{
					HostName:                    m,
					DependentHostName:           d,
					ExecutionFailureCriteria:    cloneStringSlice(execCrit),
					NotificationFailureCriteria: cloneStringSlice(notifCrit),
					DependencyPeriod:            depPeriod,
					InheritsParent:              inheritsParent,
				})
			}
		}
	}
}

func (b *objectBuilder) buildServiceDependencies() {
	for _, blk := range b.sdepBlocks {
		masters := b.targetIdx.expand(getList(blk, "host_name"), mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups")))
		dependents := b.targetIdx.expand(getList(blk, "dependent_host_name"), mergeUniqueLists(getList(blk, "dependent_hostgroup_name"), getList(blk, "dependent_hostgroups")))
		ms := getStr(blk, "service_description")
		ds := getStr(blk, "dependent_service_description")
		execCrit := getList(blk, "execution_failure_criteria")
		notifCrit := getList(blk, "notification_failure_criteria")
		depPeriod := getStr(blk, "dependency_period")
		inheritsParent := getBool(blk, "inherits_parent", false, func(msg string) { b.addErr("servicedependency:"+ms, blk, msg) })
		for _, m := range masters {
			for _, d := range dependents {
				if m == d && ms == ds {
					continue
				}
				b.cfg.ServiceDeps = append(b.cfg.ServiceDeps, domain.ServiceDependency{
					HostName:                    m,
					ServiceDescription:          ms,
					DependentHostName:           d,
					DependentServiceDescription: ds,
					ExecutionFailureCriteria:    cloneStringSlice(execCrit),
					NotificationFailureCriteria: cloneStringSlice(notifCrit),
					DependencyPeriod:            depPeriod,
					InheritsParent:              inheritsParent,
				})
			}
		}
	}
}

func (b *objectBuilder) buildHostEscalations() {
	for _, blk := range b.hescBlocks {
		targets := b.targetIdx.expand(getList(blk, "host_name"), mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups")))
		hescErr := func(msg string) { b.addErr("hostescalation", blk, msg) }
		firstN := parseIntDir(blk, "first_notification", 1, hescErr)
		lastN := parseIntDir(blk, "last_notification", 0, hescErr)
		notifInt := parseDurationDirAny(blk, []string{"notification_interval"}, 30*time.Minute, b.intervalUnit, hescErr)
		escPeriod := getStr(blk, "escalation_period")
		escOpts := getList(blk, "escalation_options")
		contacts := getList(blk, "contacts")
		cgroups := mergeUniqueLists(getList(blk, "contact_groups"), getList(blk, "contactgroups"))
		for _, h := range targets {
			b.cfg.HostEscs = append(b.cfg.HostEscs, domain.HostEscalation{
				HostName:             h,
				FirstNotification:    firstN,
				LastNotification:     lastN,
				NotificationInterval: notifInt,
				EscalationPeriod:     escPeriod,
				EscalationOptions:    cloneStringSlice(escOpts),
				Contacts:             cloneStringSlice(contacts),
				ContactGroups:        cloneStringSlice(cgroups),
			})
		}
	}
}

func (b *objectBuilder) buildServiceEscalations() {
	for _, blk := range b.sescBlocks {
		targets := b.targetIdx.expand(getList(blk, "host_name"), mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups")))
		sd := getStr(blk, "service_description")
		sescErr := func(msg string) { b.addErr("serviceescalation:"+sd, blk, msg) }
		firstN := parseIntDir(blk, "first_notification", 1, sescErr)
		lastN := parseIntDir(blk, "last_notification", 0, sescErr)
		notifInt := parseDurationDirAny(blk, []string{"notification_interval"}, 30*time.Minute, b.intervalUnit, sescErr)
		escPeriod := getStr(blk, "escalation_period")
		escOpts := getList(blk, "escalation_options")
		contacts := getList(blk, "contacts")
		cgroups := mergeUniqueLists(getList(blk, "contact_groups"), getList(blk, "contactgroups"))
		for _, h := range targets {
			b.cfg.ServiceEscs = append(b.cfg.ServiceEscs, domain.ServiceEscalation{
				HostName:             h,
				ServiceDescription:   sd,
				FirstNotification:    firstN,
				LastNotification:     lastN,
				NotificationInterval: notifInt,
				EscalationPeriod:     escPeriod,
				EscalationOptions:    cloneStringSlice(escOpts),
				Contacts:             cloneStringSlice(contacts),
				ContactGroups:        cloneStringSlice(cgroups),
			})
		}
	}
}
