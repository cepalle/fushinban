// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
)

const maxRecurringMaterializeTargets = 5000

type recurringTargetObject struct {
	ObjectType  domain.ObjectType
	HostName    string
	ServiceDesc string
}

type materializedDowntimeItem struct {
	ScheduleID string
	WindowID   string
	Command    domain.ExternalCommand
	Downtime   domain.Downtime
}

type recurringWindowKey struct {
	scheduleID string
	windowID   string
}

type recurringScheduleSig struct {
	updatedAtUnixNano int64
	configHash        string
	targetType        string
	hostName          string
	serviceDesc       string
	targetName        string
	includeServices   bool
	durationMinutes   int
	fixed             bool
	comment           string
	author            string
}

type dueRecurringSchedule struct {
	Schedule domain.RecurringDowntime
	Windows  []downtime.MaterializedWindow
	Sig      recurringScheduleSig
}

type truncatedRecurringSchedule struct {
	ScheduleID   string
	ScheduleName string
	TargetType   string
	TargetName   string
	TotalTargets int
	Cap          int
}

type recurringCandidatePlan struct {
	Items        []materializedDowntimeItem
	CandidateIDs []string
	Truncated    []truncatedRecurringSchedule
}

func recurringSignatureFor(r domain.RecurringDowntime, configHash string) recurringScheduleSig {
	return recurringScheduleSig{
		updatedAtUnixNano: r.UpdatedAt.UTC().UnixNano(),
		configHash:        configHash,
		targetType:        r.TargetType,
		hostName:          r.HostName,
		serviceDesc:       r.ServiceDesc,
		targetName:        r.TargetName,
		includeServices:   r.IncludeServices,
		durationMinutes:   r.DurationMinutes,
		fixed:             r.Fixed,
		comment:           r.Comment,
		author:            r.Author,
	}
}

// computeDueRecurringSchedules evaluates MaterializeWindow for every enabled
// schedule first, returning only schedules that have at least one due window
// not yet settled for the current schedule revision and config hash.
func computeDueRecurringSchedules(
	schedules []domain.RecurringDowntime,
	settled map[recurringWindowKey]recurringScheduleSig,
	configHash string,
	now time.Time,
	horizon time.Duration,
) (due []dueRecurringSchedule, activeKeys map[recurringWindowKey]struct{}) {
	nowUTC := now.UTC()
	activeKeys = make(map[recurringWindowKey]struct{})
	for i := range schedules {
		r := schedules[i]
		if !r.Enabled {
			continue
		}
		windows, err := downtime.MaterializeWindow(r, nowUTC, horizon)
		if err != nil || len(windows) == 0 {
			continue
		}
		sig := recurringSignatureFor(r, configHash)
		var pending []downtime.MaterializedWindow
		for _, w := range windows {
			k := recurringWindowKey{scheduleID: r.ID, windowID: w.ID}
			activeKeys[k] = struct{}{}
			if prev, ok := settled[k]; ok && prev == sig {
				continue
			}
			pending = append(pending, w)
		}
		if len(pending) > 0 {
			due = append(due, dueRecurringSchedule{
				Schedule: r,
				Windows:  pending,
				Sig:      sig,
			})
		}
	}
	return due, activeKeys
}

// dueSchedulesNeedInventory reports whether any unsettled due schedule requires
// fleet host/service inventory to resolve group, realm, or include_services targets.
func dueSchedulesNeedInventory(due []dueRecurringSchedule) (needHosts, needServices bool) {
	for i := range due {
		r := &due[i].Schedule
		switch r.TargetType {
		case domain.RecurringTargetHost:
			if r.IncludeServices {
				needServices = true
			}
		case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
			needHosts = true
			if r.IncludeServices {
				needServices = true
			}
		case domain.RecurringTargetServicegroup:
			needServices = true
		default:
		}
	}
	return needHosts, needServices
}

// schedulesNeedInventory reports whether any enabled recurring schedule requires
// fleet host/service inventory to resolve group, realm, or include_services targets.
func schedulesNeedInventory(schedules []domain.RecurringDowntime) (needHosts, needServices bool) {
	for i := range schedules {
		r := &schedules[i]
		if !r.Enabled {
			continue
		}
		switch r.TargetType {
		case domain.RecurringTargetHost:
			if r.IncludeServices {
				needServices = true
			}
		case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
			needHosts = true
			if r.IncludeServices {
				needServices = true
			}
		case domain.RecurringTargetServicegroup:
			needServices = true
		default:
		}
	}
	return needHosts, needServices
}

func recurringRealmKey(realm string) string {
	if strings.TrimSpace(realm) == "" {
		return "default"
	}
	return realm
}

func resolveRecurringScheduleTargets(
	r domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
) (targets []recurringTargetObject, totalUnbounded int) {
	switch r.TargetType {
	case domain.RecurringTargetHost:
		if r.HostName == "" {
			return nil, 0
		}
		out := []recurringTargetObject{{ObjectType: domain.ObjectHost, HostName: r.HostName}}
		if r.IncludeServices {
			seen := make(map[string]struct{})
			for i := range services {
				s := &services[i]
				if s.HostName == r.HostName {
					if _, dup := seen[s.Description]; !dup {
						seen[s.Description] = struct{}{}
						out = append(out, recurringTargetObject{
							ObjectType:  domain.ObjectService,
							HostName:    s.HostName,
							ServiceDesc: s.Description,
						})
					}
				}
			}
			sortRecurringTargets(out)
		}
		return capRecurringTargets(out)

	case domain.RecurringTargetService:
		if r.HostName == "" || r.ServiceDesc == "" {
			return nil, 0
		}
		return []recurringTargetObject{{
			ObjectType:  domain.ObjectService,
			HostName:    r.HostName,
			ServiceDesc: r.ServiceDesc,
		}}, 1

	case domain.RecurringTargetHostgroup:
		hostSet := make(map[string]struct{})
		for i := range hosts {
			if slices.Contains(hosts[i].HostGroups, r.TargetName) {
				hostSet[hosts[i].Name] = struct{}{}
			}
		}
		if cat != nil {
			for _, g := range cat.HostGroups() {
				if g.Name == r.TargetName {
					for _, m := range g.Members {
						hostSet[m] = struct{}{}
					}
					break
				}
			}
		}
		return capRecurringTargets(expandHostSetTargetsUnbounded(hostSet, services, r.IncludeServices))

	case domain.RecurringTargetRealm:
		hostSet := make(map[string]struct{})
		for i := range hosts {
			if strings.EqualFold(recurringRealmKey(hosts[i].Realm), r.TargetName) {
				hostSet[hosts[i].Name] = struct{}{}
			}
		}
		out := expandHostSetTargetsUnbounded(hostSet, services, r.IncludeServices)
		if r.IncludeServices {
			seenSvc := make(map[domain.ServiceKey]struct{}, len(out))
			for _, t := range out {
				if t.ObjectType == domain.ObjectService {
					seenSvc[domain.ServiceKey{HostName: t.HostName, Description: t.ServiceDesc}] = struct{}{}
				}
			}
			for i := range services {
				s := &services[i]
				if strings.EqualFold(recurringRealmKey(s.Realm), r.TargetName) {
					k := s.Key()
					if _, ok := seenSvc[k]; !ok {
						seenSvc[k] = struct{}{}
						out = append(out, recurringTargetObject{
							ObjectType:  domain.ObjectService,
							HostName:    s.HostName,
							ServiceDesc: s.Description,
						})
					}
				}
			}
			sortRecurringTargets(out)
		}
		return capRecurringTargets(out)

	case domain.RecurringTargetServicegroup:
		svcSet := make(map[domain.ServiceKey]struct{})
		for i := range services {
			if slices.Contains(services[i].ServiceGroups, r.TargetName) {
				svcSet[services[i].Key()] = struct{}{}
			}
		}
		if cat != nil {
			for _, g := range cat.ServiceGroups() {
				if g.Name == r.TargetName {
					for _, m := range g.Members {
						svcSet[m] = struct{}{}
					}
					break
				}
			}
		}
		out := make([]recurringTargetObject, 0, len(svcSet))
		for k := range svcSet {
			out = append(out, recurringTargetObject{
				ObjectType:  domain.ObjectService,
				HostName:    k.HostName,
				ServiceDesc: k.Description,
			})
		}
		sortRecurringTargets(out)
		return capRecurringTargets(out)

	default:
		return nil, 0
	}
}

func expandHostSetTargetsUnbounded(hostSet map[string]struct{}, services []domain.ServiceStatus, includeServices bool) []recurringTargetObject {
	if len(hostSet) == 0 {
		return nil
	}
	out := make([]recurringTargetObject, 0, len(hostSet))
	for h := range hostSet {
		out = append(out, recurringTargetObject{ObjectType: domain.ObjectHost, HostName: h})
	}
	if includeServices {
		seenSvc := make(map[domain.ServiceKey]struct{})
		for i := range services {
			s := &services[i]
			if _, ok := hostSet[s.HostName]; !ok {
				continue
			}
			k := s.Key()
			if _, dup := seenSvc[k]; !dup {
				seenSvc[k] = struct{}{}
				out = append(out, recurringTargetObject{
					ObjectType:  domain.ObjectService,
					HostName:    s.HostName,
					ServiceDesc: s.Description,
				})
			}
		}
	}
	sortRecurringTargets(out)
	return out
}

func sortRecurringTargets(targets []recurringTargetObject) {
	slices.SortFunc(targets, func(a, b recurringTargetObject) int {
		return cmp.Or(
			cmp.Compare(string(a.ObjectType), string(b.ObjectType)),
			cmp.Compare(a.HostName, b.HostName),
			cmp.Compare(a.ServiceDesc, b.ServiceDesc),
		)
	})
}

func capRecurringTargets(targets []recurringTargetObject) (capped []recurringTargetObject, totalUnbounded int) {
	total := len(targets)
	if total > maxRecurringMaterializeTargets {
		return targets[:maxRecurringMaterializeTargets], total
	}
	return targets, total
}

// planDueRecurringDowntimeCandidates expands unsettled due schedules into concrete
// candidate downtime commands and records, along with the deduplicated IDs needed for
// direct GetDowntimesByIDs lookup and any schedules truncated at the 5,000-target cap.
func planDueRecurringDowntimeCandidates(
	due []dueRecurringSchedule,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	now time.Time,
) recurringCandidatePlan {
	nowUTC := now.UTC()
	planned := make(map[string]struct{})
	var res recurringCandidatePlan

	for i := range due {
		r := due[i].Schedule
		windows := due[i].Windows
		if !r.Enabled || len(windows) == 0 {
			continue
		}
		targets, totalUnbounded := resolveRecurringScheduleTargets(r, hosts, services, cat)
		if totalUnbounded > maxRecurringMaterializeTargets {
			tName := r.TargetName
			if tName == "" {
				tName = r.HostName
			}
			res.Truncated = append(res.Truncated, truncatedRecurringSchedule{
				ScheduleID:   r.ID,
				ScheduleName: r.Name,
				TargetType:   r.TargetType,
				TargetName:   tName,
				TotalTargets: totalUnbounded,
				Cap:          maxRecurringMaterializeTargets,
			})
		}
		if len(targets) == 0 {
			continue
		}
		isSingle := (r.TargetType == domain.RecurringTargetHost && !r.IncludeServices) ||
			r.TargetType == domain.RecurringTargetService

		comment := strings.TrimSpace(r.Comment)
		if comment == "" {
			comment = "Scheduled maintenance: " + r.Name
		}
		author := strings.TrimSpace(r.Author)
		if author == "" {
			author = "recurring-downtime"
		}

		for _, w := range windows {
			start := w.StartTime.UTC()
			end := w.EndTime.UTC()
			dur := time.Duration(0)
			if !r.Fixed {
				dur = end.Sub(start)
			}
			for _, tgt := range targets {
				dtID := w.ID
				if !isSingle {
					dtID = downtime.ObjectOccurrenceID(w.ID, tgt.ObjectType, tgt.HostName, tgt.ServiceDesc)
				}
				if _, dup := planned[dtID]; dup {
					continue
				}
				planned[dtID] = struct{}{}
				res.CandidateIDs = append(res.CandidateIDs, dtID)

				fixed := r.Fixed
				startCopy := start
				endCopy := end
				cmd := domain.ExternalCommand{
					Kind:        domain.CmdScheduleDowntime,
					Scope:       domain.ScopeObject,
					ObjectType:  tgt.ObjectType,
					HostName:    tgt.HostName,
					ServiceDesc: tgt.ServiceDesc,
					Author:      author,
					Comment:     comment,
					StartTime:   &startCopy,
					EndTime:     &endCopy,
					Fixed:       &fixed,
					Duration:    dur,
					TargetID:    dtID,
					Timestamp:   nowUTC,
				}
				dt := domain.Downtime{
					ID:          dtID,
					ObjectType:  tgt.ObjectType,
					HostName:    tgt.HostName,
					ServiceDesc: tgt.ServiceDesc,
					Author:      author,
					Comment:     comment,
					StartTime:   startCopy,
					EndTime:     endCopy,
					Fixed:       fixed,
					Duration:    dur,
					Active:      fixed && !nowUTC.Before(startCopy) && nowUTC.Before(endCopy),
					Cancelled:   false,
					CreatedAt:   nowUTC,
				}
				res.Items = append(res.Items, materializedDowntimeItem{
					ScheduleID: r.ID,
					WindowID:   w.ID,
					Command:    cmd,
					Downtime:   dt,
				})
			}
		}
	}
	return res
}

// filterExistingMaterializedItems drops any candidate whose deterministic ID already
// exists in existing (active, expired, or cancelled), guaranteeing existing rec: rows
// are never overwritten or resurrected.
func filterExistingMaterializedItems(
	candidates []materializedDowntimeItem,
	existing map[string]domain.Downtime,
) []materializedDowntimeItem {
	if len(candidates) == 0 || len(existing) == 0 {
		return candidates
	}
	out := make([]materializedDowntimeItem, 0, len(candidates))
	for i := range candidates {
		if _, exists := existing[candidates[i].Downtime.ID]; exists {
			continue
		}
		out = append(out, candidates[i])
	}
	return out
}

// planRecurringDowntimeMaterialization computes every concrete downtime command
// and downtime record that should be materialized for schedules within [now, now+horizon),
// skipping any deterministic ID already present in existingDowntimeIDs (including cancelled).
func planRecurringDowntimeMaterialization(
	schedules []domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	existingDowntimeIDs map[string]struct{},
	now time.Time,
	horizon time.Duration,
) []materializedDowntimeItem {
	due, _ := computeDueRecurringSchedules(schedules, nil, "", now, horizon)
	if len(due) == 0 {
		return nil
	}
	cand := planDueRecurringDowntimeCandidates(due, hosts, services, cat, now)
	if len(existingDowntimeIDs) == 0 {
		return cand.Items
	}
	existing := make(map[string]domain.Downtime, len(existingDowntimeIDs))
	for id := range existingDowntimeIDs {
		existing[id] = domain.Downtime{ID: id}
	}
	return filterExistingMaterializedItems(cand.Items, existing)
}
