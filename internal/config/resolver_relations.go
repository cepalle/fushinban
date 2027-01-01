// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/bprule"
	"github.com/cepalle/fushinban/internal/domain"
)

// applyExtInfo runs Pass 3.5: merges hostextinfo and serviceextinfo blocks
// onto compiled hosts and services without overwriting explicitly set fields.
func (b *objectBuilder) applyExtInfo() {
	b.applyHostExtInfo()
	b.applyServiceExtInfo()
}

func (b *objectBuilder) applyHostExtInfo() {
	for _, blk := range b.hostExtBlocks {
		targets := b.expandTargets(blk.Type, blk)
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
		coords3D := getStr(blk, "3d_coords")
		vrmlImg := getStr(blk, "vrml_image")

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
			if h.Coords3D == "" && coords3D != "" {
				h.Coords3D = coords3D
			}
			if h.VRMLImage == "" && vrmlImg != "" {
				h.VRMLImage = vrmlImg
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
		targets := b.expandTargets(blk.Type, blk)
		if len(targets) == 0 {
			b.addErr("serviceextinfo:"+desc, blk, "serviceextinfo matches no hosts")
			continue
		}
		notes := getStr(blk, "notes")
		notesURL := getStr(blk, "notes_url")
		actionURL := getStr(blk, "action_url")
		iconImg := getStr(blk, "icon_image")
		iconAlt := getStr(blk, "icon_image_alt")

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
	b.buildServiceMasters()
	b.buildNamedEscalations()
}

// failureCriteria reads when a dependency holds back the "execution" of checks or the
// "notification" of problems. Nagios accepts two names for the directive.
func failureCriteria(blk *RawBlock, what string) []string {
	return mergeUniqueLists(getList(blk, what+"_failure_criteria"), getList(blk, what+"_failure_options"))
}

func (b *objectBuilder) buildHostDependencies() {
	for _, blk := range b.hdepBlocks {
		masters := b.expandTargets(blk.Type, blk)
		dependents := b.expandHosts(blk.Type, blk, "dependent_host_name", "dependent_hostgroup_name", "dependent_hostgroups")
		if len(masters) == 0 || len(dependents) == 0 {
			b.addWarn("hostdependency", blk, "hostdependency matches no master or dependent hosts")
			continue
		}
		if len(masters) > maxRelationEdges() || len(dependents) > maxRelationEdges() || len(masters) > maxRelationEdges()/len(dependents) {
			b.addErr("hostdependency", blk, fmt.Sprintf("hostdependency expansion exceeds limit of %d edges", maxRelationEdges()))
			continue
		}
		execCrit := failureCriteria(blk, "execution")
		notifCrit := failureCriteria(blk, "notification")
		depPeriod := getStr(blk, "dependency_period")
		inheritsParent := getBool(blk, "inherits_parent", false, func(msg string) { b.addErr("hostdependency", blk, msg) })
		for _, m := range masters {
			for _, d := range dependents {
				if m == d {
					continue
				}
				if len(b.cfg.HostDeps) >= maxRelationEdges() {
					b.addErr("hostdependency", blk, fmt.Sprintf("hostdependency expansion exceeds limit of %d edges", maxRelationEdges()))
					return
				}
				b.cfg.HostDeps = append(b.cfg.HostDeps, domain.HostDependency{
					HostName:                    m,
					DependentHostName:           d,
					ExecutionFailureCriteria:    cloneStringSlice(execCrit),
					NotificationFailureCriteria: cloneStringSlice(notifCrit),
					DependencyPeriod:            depPeriod,
					InheritsParent:              inheritsParent,
				})
				b.recordLoc(fmt.Sprintf("hostdependency:%s->%s", m, d), blk)
			}
		}
	}
}

func (b *objectBuilder) buildServiceDependencies() {
	var servicesByHost map[string][]string
	getServicesByHost := func() map[string][]string {
		if servicesByHost == nil {
			servicesByHost = make(map[string][]string, len(b.cfg.Hosts))
			for key := range b.cfg.Services {
				servicesByHost[key.HostName] = append(servicesByHost[key.HostName], key.Description)
			}
			for h := range servicesByHost {
				sort.Strings(servicesByHost[h])
			}
		}
		return servicesByHost
	}

	for _, blk := range b.sdepBlocks {
		execCrit := failureCriteria(blk, "execution")
		notifCrit := failureCriteria(blk, "notification")
		depPeriod := getStr(blk, "dependency_period")
		inheritsParent := getBool(blk, "inherits_parent", false, func(msg string) { b.addErr("servicedependency", blk, msg) })

		masterGroups := mergeUniqueLists(getList(blk, "servicegroup_name"), getList(blk, "servicegroups"))
		depGroups := mergeUniqueLists(getList(blk, "dependent_servicegroup_name"), getList(blk, "dependent_servicegroups"))
		msPatterns := getList(blk, "service_description")
		dsPatterns := getList(blk, "dependent_service_description")

		var masterKeys []domain.ServiceKey
		if len(masterGroups) > 0 {
			masterKeys = b.expandServiceGroupKeys(masterGroups)
		}
		if len(msPatterns) > 0 {
			masters := b.expandTargets(blk.Type, blk)
			if len(masters) == 0 && len(masterKeys) == 0 {
				b.addWarn("servicedependency", blk, "servicedependency matches no master hosts")
				continue
			}
			for _, m := range masters {
				for _, ms := range expandServiceDescriptionsWithMatcher(m, msPatterns, getServicesByHost, b.targetIdx) {
					masterKeys = append(masterKeys, domain.ServiceKey{HostName: m, Description: ms})
				}
			}
		}
		if len(masterKeys) == 0 {
			b.addWarn("servicedependency", blk, "servicedependency matches no master hosts or servicegroups")
			continue
		}

		depHostNames := getList(blk, "dependent_host_name")
		depHostGroups := mergeUniqueLists(getList(blk, "dependent_hostgroup_name"), getList(blk, "dependent_hostgroups"))
		sameHost := len(depHostNames) == 0 && len(depHostGroups) == 0 && len(depGroups) == 0
		var staticDepKeys []domain.ServiceKey
		if len(depGroups) > 0 {
			staticDepKeys = b.expandServiceGroupKeys(depGroups)
		}
		var dependents []string
		if !sameHost && len(dsPatterns) > 0 && (len(depHostNames) > 0 || len(depHostGroups) > 0) {
			dependents = b.expandHosts(blk.Type, blk, "dependent_host_name", "dependent_hostgroup_name", "dependent_hostgroups")
			if len(dependents) == 0 && len(staticDepKeys) == 0 {
				b.addWarn("servicedependency", blk, "servicedependency matches no dependent hosts")
				continue
			}
		}

		rem := maxRelationEdges() - len(b.cfg.ServiceDeps)
		if rem <= 0 {
			b.addErr("servicedependency", blk, fmt.Sprintf("servicedependency expansion exceeds limit of %d edges", maxRelationEdges()))
			return
		}

		for _, mk := range masterKeys {
			var depKeys []domain.ServiceKey
			if len(staticDepKeys) > 0 {
				depKeys = append(depKeys, staticDepKeys...)
			}
			if sameHost && len(dsPatterns) > 0 {
				for _, ds := range expandServiceDescriptionsWithMatcher(mk.HostName, dsPatterns, getServicesByHost, b.targetIdx) {
					depKeys = append(depKeys, domain.ServiceKey{HostName: mk.HostName, Description: ds})
				}
			} else if len(dependents) > 0 && len(dsPatterns) > 0 {
				for _, d := range dependents {
					for _, ds := range expandServiceDescriptionsWithMatcher(d, dsPatterns, getServicesByHost, b.targetIdx) {
						depKeys = append(depKeys, domain.ServiceKey{HostName: d, Description: ds})
					}
				}
			}
			for _, dk := range depKeys {
				if mk == dk {
					continue
				}
				if len(b.cfg.ServiceDeps) >= maxRelationEdges() {
					b.addErr("servicedependency", blk, fmt.Sprintf("servicedependency expansion exceeds limit of %d edges", maxRelationEdges()))
					return
				}
				b.cfg.ServiceDeps = append(b.cfg.ServiceDeps, domain.ServiceDependency{
					HostName:                    mk.HostName,
					ServiceDescription:          mk.Description,
					DependentHostName:           dk.HostName,
					DependentServiceDescription: dk.Description,
					ExecutionFailureCriteria:    cloneStringSlice(execCrit),
					NotificationFailureCriteria: cloneStringSlice(notifCrit),
					DependencyPeriod:            depPeriod,
					InheritsParent:              inheritsParent,
				})
				b.recordLoc(fmt.Sprintf("servicedependency:%s/%s->%s/%s", mk.HostName, mk.Description, dk.HostName, dk.Description), blk)
			}
		}
	}
}

func (b *objectBuilder) expandServiceGroupKeys(patterns []string) []domain.ServiceKey {
	allGroups := make([]string, 0, len(b.cfg.ServiceGrp))
	for gn := range b.cfg.ServiceGrp {
		allGroups = append(allGroups, gn)
	}
	sort.Strings(allGroups)
	included := make(map[domain.ServiceKey]struct{})
	var excluded map[domain.ServiceKey]struct{}
	addMembers := func(members []domain.ServiceKey, neg bool) {
		for _, m := range members {
			if neg {
				if excluded == nil {
					excluded = make(map[domain.ServiceKey]struct{})
				}
				excluded[m] = struct{}{}
				continue
			}
			included[m] = struct{}{}
		}
	}
	for _, raw := range patterns {
		neg := strings.HasPrefix(raw, "!")
		pat := strings.TrimPrefix(raw, "!")
		if pat == "*" {
			for _, gn := range allGroups {
				addMembers(b.cfg.ServiceGrp[gn].Members, neg)
			}
			continue
		}
		if b.targetIdx == nil || !b.targetIdx.useTrueRegexp {
			if sg, ok := b.cfg.ServiceGrp[pat]; ok {
				addMembers(sg.Members, neg)
				continue
			}
		}
		if b.targetIdx != nil && (hasGlobPattern(pat) || (b.targetIdx.useRegexp && hasRegexpMeta(pat)) || b.targetIdx.useTrueRegexp) {
			b.targetIdx.matchPattern(pat, allGroups, func(gn string) {
				addMembers(b.cfg.ServiceGrp[gn].Members, neg)
			})
		}
	}
	out := make([]domain.ServiceKey, 0, len(included))
	for k := range included {
		if _, ex := excluded[k]; !ex {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return compareServiceKeys(out[i], out[j]) < 0 })
	return out
}

func expandServiceDescriptionsWithMatcher(hostName string, patterns []string, getByHost func() map[string][]string, idx *hostTargetIndex) []string {
	if len(patterns) == 0 {
		return nil
	}
	useRegexp := idx != nil && (idx.useRegexp || idx.useTrueRegexp)
	useTrueRegexp := idx != nil && idx.useTrueRegexp
	if !useRegexp && len(patterns) == 1 && !strings.HasPrefix(patterns[0], "!") && !strings.ContainsAny(patterns[0], "*?") {
		return patterns
	}
	hasSpecial := useTrueRegexp
	for _, p := range patterns {
		if strings.HasPrefix(p, "!") || strings.ContainsAny(p, "*?") || (useRegexp && hasRegexpMeta(p)) {
			hasSpecial = true
			break
		}
	}
	if !hasSpecial {
		// Preserve literal lists even when a referenced service is absent so Validate reports it.
		seen := make(map[string]bool, len(patterns))
		out := make([]string, 0, len(patterns))
		for _, p := range patterns {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		return out
	}

	hostSvcs := getByHost()[hostName]
	included := make(map[string]bool, len(hostSvcs))
	var excluded map[string]bool
	addExcl := func(s string) {
		if excluded == nil {
			excluded = make(map[string]bool)
		}
		excluded[s] = true
	}
	for _, raw := range patterns {
		neg := strings.HasPrefix(raw, "!")
		pat := strings.TrimPrefix(raw, "!")
		if pat == "*" {
			for _, s := range hostSvcs {
				if neg {
					addExcl(s)
				} else {
					included[s] = true
				}
			}
			continue
		}
		if hasGlobPattern(pat) || (useRegexp && hasRegexpMeta(pat)) || useTrueRegexp {
			matchedAny := false
			if idx != nil {
				idx.matchPattern(pat, hostSvcs, func(s string) {
					matchedAny = true
					if neg {
						addExcl(s)
					} else {
						included[s] = true
					}
				})
			} else {
				for _, s := range hostSvcs {
					if bprule.MatchGlob(pat, s) {
						matchedAny = true
						if neg {
							addExcl(s)
						} else {
							included[s] = true
						}
					}
				}
			}
			if !matchedAny && useTrueRegexp {
				if neg {
					addExcl(pat)
				} else {
					included[pat] = true
				}
			}
			continue
		}
		if neg {
			addExcl(pat)
		} else {
			included[pat] = true
		}
	}
	out := make([]string, 0, len(included))
	for s := range included {
		if !excluded[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func (b *objectBuilder) buildHostEscalations() {
	for _, blk := range b.hescBlocks {
		targets := b.expandTargets(blk.Type, blk)
		if len(targets) == 0 {
			b.addWarn("hostescalation", blk, "hostescalation matches no hosts")
			continue
		}
		hescErr := func(msg string) { b.addErr("hostescalation", blk, msg) }
		terms := b.readEscalation(blk, 30*time.Minute, hescErr)
		for _, h := range targets {
			if len(b.cfg.HostEscs) >= maxRelationEdges() {
				b.addErr("hostescalation", blk, fmt.Sprintf("hostescalation expansion exceeds limit of %d entries", maxRelationEdges()))
				return
			}
			b.cfg.HostEscs = append(b.cfg.HostEscs, b.hostEscalation(&terms, h))
			b.recordLoc("hostescalation:"+h, blk)
		}
	}
}

func (b *objectBuilder) buildServiceEscalations() {
	var servicesByHost map[string][]string
	getServicesByHost := func() map[string][]string {
		if servicesByHost == nil {
			servicesByHost = make(map[string][]string, len(b.cfg.Hosts))
			for key := range b.cfg.Services {
				servicesByHost[key.HostName] = append(servicesByHost[key.HostName], key.Description)
			}
			for h := range servicesByHost {
				sort.Strings(servicesByHost[h])
			}
		}
		return servicesByHost
	}

	for _, blk := range b.sescBlocks {
		svcGroups := mergeUniqueLists(getList(blk, "servicegroup_name"), getList(blk, "servicegroups"))
		sdPatterns := getList(blk, "service_description")
		rawSD := getStr(blk, "service_description")
		var keys []domain.ServiceKey
		if len(svcGroups) > 0 {
			keys = b.expandServiceGroupKeys(svcGroups)
		}
		if len(sdPatterns) > 0 {
			targets := b.expandTargets(blk.Type, blk)
			if len(targets) == 0 && len(keys) == 0 {
				b.addWarn("serviceescalation:"+rawSD, blk, "serviceescalation matches no hosts")
				continue
			}
			for _, h := range targets {
				for _, sd := range expandServiceDescriptionsWithMatcher(h, sdPatterns, getServicesByHost, b.targetIdx) {
					keys = append(keys, domain.ServiceKey{HostName: h, Description: sd})
				}
			}
		}
		if len(keys) == 0 {
			b.addWarn("serviceescalation:"+rawSD, blk, "serviceescalation matches no hosts or servicegroups")
			continue
		}
		sescErr := func(msg string) { b.addErr("serviceescalation:"+rawSD, blk, msg) }
		terms := b.readEscalation(blk, 30*time.Minute, sescErr)
		seen := make(map[domain.ServiceKey]struct{}, len(keys))
		for _, k := range keys {
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			if len(b.cfg.ServiceEscs) >= maxRelationEdges() {
				b.addErr("serviceescalation:"+rawSD, blk, fmt.Sprintf("serviceescalation expansion exceeds limit of %d entries", maxRelationEdges()))
				return
			}
			b.cfg.ServiceEscs = append(b.cfg.ServiceEscs, b.serviceEscalation(&terms, k))
			b.recordLoc(fmt.Sprintf("serviceescalation:%s/%s", k.HostName, k.Description), blk)
		}
	}
}
