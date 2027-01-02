// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
	"github.com/cepalle/fushinban/internal/redact"
)

const (
	maxGroupDowntimeTargets = 5000
	groupDowntimeWorkers    = 8
)

// GroupDowntimeRequest schedules a maintenance window in one call for all
// in-scope objects of a hostgroup, servicegroup, or realm.
type GroupDowntimeRequest struct {
	TargetType      string     `json:"target_type"`
	TargetName      string     `json:"target_name"`
	IncludeServices bool       `json:"include_services,omitempty"`
	StartTime       *time.Time `json:"start_time,omitempty"`
	EndTime         *time.Time `json:"end_time,omitempty"`
	Fixed           *bool      `json:"fixed,omitempty"`
	Duration        int64      `json:"duration,omitempty"`
	Comment         string     `json:"comment"`
	Propagate       bool       `json:"propagate,omitempty"`
}

// GroupDowntimeResponse reports the outcome of a group-scoped downtime request.
type GroupDowntimeResponse struct {
	TargetType string `json:"target_type"`
	TargetName string `json:"target_name"`
	Scheduled  int    `json:"scheduled"`
	Failed     int    `json:"failed"`
	Denied     int    `json:"denied"`
}

type normalizedGroupDowntimeRequest struct {
	TargetType      string
	TargetName      string
	IncludeServices bool
	StartTime       time.Time
	EndTime         time.Time
	Fixed           bool
	Duration        time.Duration
	Comment         string
	Propagate       bool
}

type groupDowntimeTarget struct {
	ObjectType  domain.ObjectType
	HostName    string
	ServiceDesc string
}

type groupDowntimePlan struct {
	TargetType   string
	TargetName   string
	Commands     []domain.ExternalCommand
	Denied       int
	TotalMatched int
}

// validateGroupDowntimeRequest validates and normalizes a group downtime request.
func validateGroupDowntimeRequest(req GroupDowntimeRequest, now time.Time) (normalizedGroupDowntimeRequest, string, error) {
	targetType := strings.ToLower(strings.TrimSpace(req.TargetType))
	switch targetType {
	case domain.RecurringTargetHostgroup, domain.RecurringTargetServicegroup, domain.RecurringTargetRealm:
	default:
		return normalizedGroupDowntimeRequest{}, "invalid_input",
			fmt.Errorf("%w: target_type must be hostgroup, servicegroup, or realm", domain.ErrValidation)
	}
	targetName := strings.TrimSpace(req.TargetName)
	if targetName == "" {
		return normalizedGroupDowntimeRequest{}, "invalid_input",
			fmt.Errorf("%w: target_name is required", domain.ErrValidation)
	}
	comment := strings.TrimSpace(req.Comment)
	if comment == "" {
		return normalizedGroupDowntimeRequest{}, "invalid_input",
			fmt.Errorf("%w: comment is required", domain.ErrValidation)
	}
	if req.Duration < 0 {
		return normalizedGroupDowntimeRequest{}, "invalid_input",
			fmt.Errorf("%w: duration must be non-negative", domain.ErrValidation)
	}

	nowUTC := now.UTC()
	start := nowUTC
	if req.StartTime != nil {
		start = req.StartTime.UTC()
	}
	end := start.Add(defaultDowntimeMinutes * time.Minute)
	if req.EndTime != nil {
		end = req.EndTime.UTC()
	}
	if !end.After(start) {
		return normalizedGroupDowntimeRequest{}, "invalid_time_range",
			fmt.Errorf("%w: end_time must be after start_time", domain.ErrValidation)
	}

	fixed := req.Fixed == nil || *req.Fixed
	var dur time.Duration
	if !fixed {
		if req.Duration > 0 {
			dur = time.Duration(req.Duration) * time.Second
		} else {
			dur = end.Sub(start)
		}
	}

	includeServices := req.IncludeServices && targetType != domain.RecurringTargetServicegroup
	propagate := req.Propagate && targetType != domain.RecurringTargetServicegroup

	return normalizedGroupDowntimeRequest{
		TargetType:      targetType,
		TargetName:      targetName,
		IncludeServices: includeServices,
		StartTime:       start,
		EndTime:         end,
		Fixed:           fixed,
		Duration:        dur,
		Comment:         comment,
		Propagate:       propagate,
	}, "", nil
}

func scopeAllowsDowntimeTarget(scope *catalog.Scope, objType domain.ObjectType, hostName, serviceDesc string) bool {
	if scope == nil {
		return false
	}
	return scope.AllowsCommand(domain.ExternalCommand{
		Kind:        domain.CmdScheduleDowntime,
		Scope:       domain.ScopeObject,
		ObjectType:  objType,
		HostName:    hostName,
		ServiceDesc: serviceDesc,
	})
}

func buildParentToChildrenMap(hosts []domain.HostStatus) map[string][]string {
	children := make(map[string][]string)
	for i := range hosts {
		h := &hosts[i]
		for _, parent := range h.Parents {
			if parent == "" || parent == h.Name {
				continue
			}
			children[parent] = append(children[parent], h.Name)
		}
	}
	for p := range children {
		slices.Sort(children[p])
		children[p] = slices.Compact(children[p])
	}
	return children
}

// resolveGroupDowntimePlan resolves every matching target of req within the caller's
// visible contact scope (never exposing hidden out-of-scope tenants in Denied or via
// parent->child traversal), optionally propagates across host parent->child links
// (cycle-safe and stopping at visibility/scope boundaries), and builds ready-to-dispatch
// ExternalCommands.
func resolveGroupDowntimePlan(
	req normalizedGroupDowntimeRequest,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	scope *catalog.Scope,
	now time.Time,
) groupDowntimePlan {
	plan := groupDowntimePlan{
		TargetType: req.TargetType,
		TargetName: req.TargetName,
	}
	if scope == nil {
		return plan
	}

	var (
		allowed []groupDowntimeTarget
		denied  int
	)

	switch req.TargetType {
	case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
		directHosts := collectDirectHosts(req.TargetType, req.TargetName, hosts, cat)
		inScopeHosts := make(map[string]struct{}, len(directHosts))
		visibleMatchedHosts := make(map[string]struct{}, len(directHosts))

		for _, hName := range directHosts {
			// Filter to caller's visible scope first so hidden tenant members never leak into Denied.
			if !scope.AllowsHost(hName) {
				continue
			}
			visibleMatchedHosts[hName] = struct{}{}
			if scopeAllowsDowntimeTarget(scope, domain.ObjectHost, hName, "") {
				inScopeHosts[hName] = struct{}{}
				allowed = append(allowed, groupDowntimeTarget{
					ObjectType: domain.ObjectHost,
					HostName:   hName,
				})
			} else {
				denied++
			}
		}

		// Host-to-child-hosts propagation: cycle-safe BFS starting ONLY from
		// in-scope matched hosts, never traversing or counting hidden out-of-scope hosts.
		if req.Propagate && len(inScopeHosts) > 0 {
			childrenOf := buildParentToChildrenMap(hosts)
			visited := make(map[string]struct{}, len(visibleMatchedHosts))
			queue := make([]string, 0, len(inScopeHosts))
			for _, hName := range directHosts {
				if _, vis := visibleMatchedHosts[hName]; !vis {
					continue
				}
				visited[hName] = struct{}{}
				if _, ok := inScopeHosts[hName]; ok {
					queue = append(queue, hName)
				}
			}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				for _, child := range childrenOf[cur] {
					if _, seen := visited[child]; seen {
						continue
					}
					if !scope.AllowsHost(child) {
						continue
					}
					visited[child] = struct{}{}
					visibleMatchedHosts[child] = struct{}{}
					if scopeAllowsDowntimeTarget(scope, domain.ObjectHost, child, "") {
						inScopeHosts[child] = struct{}{}
						allowed = append(allowed, groupDowntimeTarget{
							ObjectType: domain.ObjectHost,
							HostName:   child,
						})
						queue = append(queue, child)
					} else {
						denied++
					}
				}
			}
		}

		if req.IncludeServices {
			seenSvc := make(map[domain.ServiceKey]struct{})
			for i := range services {
				s := &services[i]
				// Filter to caller's visible scope first so hidden tenant services never leak into Denied.
				if !scope.AllowsService(s.HostName, s.Description) {
					continue
				}
				_, onMatchedHost := visibleMatchedHosts[s.HostName]
				inTargetRealm := req.TargetType == domain.RecurringTargetRealm && inRealm(s.Realm, req.TargetName)
				if !onMatchedHost && !inTargetRealm {
					continue
				}
				k := s.Key()
				if _, dup := seenSvc[k]; dup {
					continue
				}
				seenSvc[k] = struct{}{}
				if scopeAllowsDowntimeTarget(scope, domain.ObjectService, s.HostName, s.Description) {
					allowed = append(allowed, groupDowntimeTarget{
						ObjectType:  domain.ObjectService,
						HostName:    s.HostName,
						ServiceDesc: s.Description,
					})
				} else {
					denied++
				}
			}
		}

	case domain.RecurringTargetServicegroup:
		matchedServices := collectServiceGroupMembers(req.TargetName, services, cat)
		for _, k := range matchedServices {
			// Filter to caller's visible scope first so hidden tenant members never leak into Denied.
			if !scope.AllowsService(k.HostName, k.Description) {
				continue
			}
			if scopeAllowsDowntimeTarget(scope, domain.ObjectService, k.HostName, k.Description) {
				allowed = append(allowed, groupDowntimeTarget{
					ObjectType:  domain.ObjectService,
					HostName:    k.HostName,
					ServiceDesc: k.Description,
				})
			} else {
				denied++
			}
		}
	}

	slices.SortFunc(allowed, func(a, b groupDowntimeTarget) int {
		return cmp.Or(
			cmp.Compare(string(a.ObjectType), string(b.ObjectType)),
			cmp.Compare(a.HostName, b.HostName),
			cmp.Compare(a.ServiceDesc, b.ServiceDesc),
		)
	})

	plan.Denied = denied
	plan.TotalMatched = len(allowed) + denied
	if len(allowed) == 0 {
		return plan
	}

	nowUTC := now.UTC()
	plan.Commands = make([]domain.ExternalCommand, 0, len(allowed))
	for _, tgt := range allowed {
		startCopy := req.StartTime
		endCopy := req.EndTime
		fixedCopy := req.Fixed
		plan.Commands = append(plan.Commands, domain.ExternalCommand{
			Kind:        domain.CmdScheduleDowntime,
			Scope:       domain.ScopeObject,
			ObjectType:  tgt.ObjectType,
			HostName:    tgt.HostName,
			ServiceDesc: tgt.ServiceDesc,
			Comment:     req.Comment,
			StartTime:   &startCopy,
			EndTime:     &endCopy,
			Fixed:       &fixedCopy,
			Duration:    req.Duration,
			Timestamp:   nowUTC,
		})
	}
	return plan
}

func collectDirectHosts(targetType, targetName string, hosts []domain.HostStatus, cat *catalog.Catalog) []string {
	set := make(map[string]struct{})
	switch targetType {
	case domain.RecurringTargetHostgroup:
		for i := range hosts {
			if slices.Contains(hosts[i].HostGroups, targetName) {
				set[hosts[i].Name] = struct{}{}
			}
		}
		if cat != nil {
			for _, g := range cat.HostGroups() {
				if g.Name == targetName {
					for _, m := range g.Members {
						if m != "" {
							set[m] = struct{}{}
						}
					}
					break
				}
			}
		}
	case domain.RecurringTargetRealm:
		for i := range hosts {
			if inRealm(hosts[i].Realm, targetName) {
				set[hosts[i].Name] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func collectServiceGroupMembers(targetName string, services []domain.ServiceStatus, cat *catalog.Catalog) []domain.ServiceKey {
	set := make(map[domain.ServiceKey]struct{})
	for i := range services {
		if slices.Contains(services[i].ServiceGroups, targetName) {
			set[services[i].Key()] = struct{}{}
		}
	}
	if cat != nil {
		for _, g := range cat.ServiceGroups() {
			if g.Name == targetName {
				for _, m := range g.Members {
					if m.HostName != "" && m.Description != "" {
						set[m] = struct{}{}
					}
				}
				break
			}
		}
	}
	out := make([]domain.ServiceKey, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b domain.ServiceKey) int {
		return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
	})
	return out
}

// --- Pure helpers for Recurring Maintenance Schedules ---

// RecurringDowntimeRequest creates or updates a recurring maintenance schedule.
type RecurringDowntimeRequest struct {
	Name            string `json:"name"`
	TargetType      string `json:"target_type"`
	HostName        string `json:"host_name,omitempty"`
	ServiceDesc     string `json:"service_desc,omitempty"`
	TargetName      string `json:"target_name,omitempty"`
	IncludeServices bool   `json:"include_services,omitempty"`
	ScheduleKind    string `json:"schedule_kind"`
	Weekdays        []int  `json:"weekdays,omitempty"`
	DayOfMonth      int    `json:"day_of_month,omitempty"`
	StartHour       int    `json:"start_hour"`
	StartMinute     int    `json:"start_minute"`
	DurationMinutes int    `json:"duration_minutes"`
	Timezone        string `json:"timezone,omitempty"`
	Fixed           *bool  `json:"fixed,omitempty"`
	Comment         string `json:"comment,omitempty"`
	Enabled         *bool  `json:"enabled,omitempty"`
}

// RecurringDowntimePreviewRequest computes upcoming occurrences for a candidate schedule.
type RecurringDowntimePreviewRequest struct {
	ScheduleKind    string `json:"schedule_kind"`
	Weekdays        []int  `json:"weekdays,omitempty"`
	DayOfMonth      int    `json:"day_of_month,omitempty"`
	StartHour       int    `json:"start_hour"`
	StartMinute     int    `json:"start_minute"`
	DurationMinutes int    `json:"duration_minutes"`
	Timezone        string `json:"timezone,omitempty"`
	Count           int    `json:"count,omitempty"`
}

// RecurringDowntimeOccurrence is one previewed {start_time, end_time} maintenance window.
type RecurringDowntimeOccurrence struct {
	StartTime time.Time `json:"start_time"`
	EndTime   time.Time `json:"end_time"`
}

// RecurringDowntimePreviewResponse returns upcoming preview windows for a schedule.
type RecurringDowntimePreviewResponse struct {
	Timezone    string                        `json:"timezone"`
	Occurrences []RecurringDowntimeOccurrence `json:"occurrences"`
}

func normalizeRecurringCreate(req RecurringDowntimeRequest, id, author string, now time.Time) (domain.RecurringDowntime, error) {
	tz := strings.TrimSpace(req.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	fixed := req.Fixed == nil || *req.Fixed
	enabled := req.Enabled == nil || *req.Enabled
	nowUTC := now.UTC()

	rec := domain.RecurringDowntime{
		ID:              id,
		Name:            req.Name,
		TargetType:      req.TargetType,
		HostName:        req.HostName,
		ServiceDesc:     req.ServiceDesc,
		TargetName:      req.TargetName,
		IncludeServices: req.IncludeServices,
		ScheduleKind:    req.ScheduleKind,
		Weekdays:        req.Weekdays,
		DayOfMonth:      req.DayOfMonth,
		StartHour:       req.StartHour,
		StartMinute:     req.StartMinute,
		DurationMinutes: req.DurationMinutes,
		Timezone:        tz,
		Fixed:           fixed,
		Comment:         req.Comment,
		Author:          author,
		Enabled:         enabled,
		CreatedAt:       nowUTC,
		UpdatedAt:       nowUTC,
	}
	return downtime.NormalizeRecurringDowntime(rec)
}

func normalizeRecurringUpdate(existing domain.RecurringDowntime, req RecurringDowntimeRequest, now time.Time) (domain.RecurringDowntime, error) {
	tz := strings.TrimSpace(req.Timezone)
	if tz == "" {
		tz = cmp.Or(strings.TrimSpace(existing.Timezone), "UTC")
	}
	fixed := existing.Fixed
	if req.Fixed != nil {
		fixed = *req.Fixed
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	nowUTC := now.UTC()

	rec := domain.RecurringDowntime{
		ID:              existing.ID,
		Name:            req.Name,
		TargetType:      req.TargetType,
		HostName:        req.HostName,
		ServiceDesc:     req.ServiceDesc,
		TargetName:      req.TargetName,
		IncludeServices: req.IncludeServices,
		ScheduleKind:    req.ScheduleKind,
		Weekdays:        req.Weekdays,
		DayOfMonth:      req.DayOfMonth,
		StartHour:       req.StartHour,
		StartMinute:     req.StartMinute,
		DurationMinutes: req.DurationMinutes,
		Timezone:        tz,
		Fixed:           fixed,
		Comment:         req.Comment,
		Author:          existing.Author,
		Enabled:         enabled,
		CreatedAt:       existing.CreatedAt,
		UpdatedAt:       nowUTC,
	}
	return downtime.NormalizeRecurringDowntime(rec)
}

func previewRecurringSchedule(req RecurringDowntimePreviewRequest, now time.Time) (RecurringDowntimePreviewResponse, error) {
	tz := strings.TrimSpace(req.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	count := req.Count
	if count <= 0 {
		count = downtime.DefaultPreviewCount
	}
	if count > downtime.MaxPreviewCount {
		count = downtime.MaxPreviewCount
	}
	spec := downtime.ScheduleSpec{
		ScheduleKind:    req.ScheduleKind,
		Weekdays:        req.Weekdays,
		DayOfMonth:      req.DayOfMonth,
		StartHour:       req.StartHour,
		StartMinute:     req.StartMinute,
		DurationMinutes: req.DurationMinutes,
		Timezone:        tz,
	}
	starts, err := downtime.NextOccurrencesForSpec(spec, now, count)
	if err != nil {
		return RecurringDowntimePreviewResponse{}, err
	}
	dur := time.Duration(req.DurationMinutes) * time.Minute
	occurrences := make([]RecurringDowntimeOccurrence, len(starts))
	for i, s := range starts {
		occurrences[i] = RecurringDowntimeOccurrence{
			StartTime: s,
			EndTime:   s.Add(dur),
		}
	}
	return RecurringDowntimePreviewResponse{
		Timezone:    tz,
		Occurrences: occurrences,
	}, nil
}

func recurringNeedsInventoryForScope(r domain.RecurringDowntime) bool {
	return r.TargetType == domain.RecurringTargetHostgroup ||
		r.TargetType == domain.RecurringTargetServicegroup ||
		r.TargetType == domain.RecurringTargetRealm
}

func recurringNeedsInventoryForTargets(r domain.RecurringDowntime) bool {
	return recurringNeedsInventoryForScope(r) ||
		(r.TargetType == domain.RecurringTargetHost && r.IncludeServices)
}

// resolveRecurringTargets expands a recurring schedule into its deduplicated,
// deterministically sorted unbounded target list for save-time ceiling checks
// and immediate materialization / obsolete-window reconciliation.
func resolveRecurringTargets(
	r domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
) []groupDowntimeTarget {
	var targets []groupDowntimeTarget
	switch r.TargetType {
	case domain.RecurringTargetHost:
		if r.HostName == "" {
			return nil
		}
		targets = append(targets, groupDowntimeTarget{ObjectType: domain.ObjectHost, HostName: r.HostName})
		if r.IncludeServices {
			seen := make(map[string]struct{})
			for i := range services {
				if services[i].HostName == r.HostName {
					if _, dup := seen[services[i].Description]; !dup {
						seen[services[i].Description] = struct{}{}
						targets = append(targets, groupDowntimeTarget{
							ObjectType:  domain.ObjectService,
							HostName:    services[i].HostName,
							ServiceDesc: services[i].Description,
						})
					}
				}
			}
		}
	case domain.RecurringTargetService:
		if r.HostName == "" || r.ServiceDesc == "" {
			return nil
		}
		targets = append(targets, groupDowntimeTarget{
			ObjectType:  domain.ObjectService,
			HostName:    r.HostName,
			ServiceDesc: r.ServiceDesc,
		})
	case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
		directHosts := collectDirectHosts(r.TargetType, r.TargetName, hosts, cat)
		hostSet := make(map[string]struct{}, len(directHosts))
		for _, h := range directHosts {
			hostSet[h] = struct{}{}
			targets = append(targets, groupDowntimeTarget{ObjectType: domain.ObjectHost, HostName: h})
		}
		if r.IncludeServices {
			seenSvc := make(map[domain.ServiceKey]struct{})
			for i := range services {
				s := &services[i]
				_, onHost := hostSet[s.HostName]
				inTargetRealm := r.TargetType == domain.RecurringTargetRealm && inRealm(s.Realm, r.TargetName)
				if !onHost && !inTargetRealm {
					continue
				}
				k := s.Key()
				if _, dup := seenSvc[k]; !dup {
					seenSvc[k] = struct{}{}
					targets = append(targets, groupDowntimeTarget{
						ObjectType:  domain.ObjectService,
						HostName:    s.HostName,
						ServiceDesc: s.Description,
					})
				}
			}
		}
	case domain.RecurringTargetServicegroup:
		for _, k := range collectServiceGroupMembers(r.TargetName, services, cat) {
			targets = append(targets, groupDowntimeTarget{
				ObjectType:  domain.ObjectService,
				HostName:    k.HostName,
				ServiceDesc: k.Description,
			})
		}
	}
	slices.SortFunc(targets, func(a, b groupDowntimeTarget) int {
		return cmp.Or(
			cmp.Compare(string(a.ObjectType), string(b.ObjectType)),
			cmp.Compare(a.HostName, b.HostName),
			cmp.Compare(a.ServiceDesc, b.ServiceDesc),
		)
	})
	return targets
}

// canViewRecurringDowntime reports whether a caller with scope may see schedule r.
// A scoped caller sees a group/realm schedule iff at least one object in that group/realm
// falls within their contact scope.
func canViewRecurringDowntime(
	r domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	scope *catalog.Scope,
) bool {
	if scope == nil {
		return false
	}
	if scope.Unrestricted() {
		return true
	}
	switch r.TargetType {
	case domain.RecurringTargetHost:
		return scope.AllowsHost(r.HostName)
	case domain.RecurringTargetService:
		return scope.AllowsService(r.HostName, r.ServiceDesc)
	case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
		directHosts := collectDirectHosts(r.TargetType, r.TargetName, hosts, cat)
		for _, hName := range directHosts {
			if scope.AllowsHost(hName) {
				return true
			}
		}
		if r.IncludeServices {
			hostSet := make(map[string]struct{}, len(directHosts))
			for _, h := range directHosts {
				hostSet[h] = struct{}{}
			}
			for i := range services {
				s := &services[i]
				_, onHost := hostSet[s.HostName]
				inTargetRealm := r.TargetType == domain.RecurringTargetRealm && inRealm(s.Realm, r.TargetName)
				if (onHost || inTargetRealm) && scope.AllowsService(s.HostName, s.Description) {
					return true
				}
			}
		}
		return false
	case domain.RecurringTargetServicegroup:
		for _, k := range collectServiceGroupMembers(r.TargetName, services, cat) {
			if scope.AllowsService(k.HostName, k.Description) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// canManageRecurringDowntime enforces strict write authorization for creating,
// updating, or deleting a recurring maintenance schedule.
// Because the Broker materializes recurring schedules cluster-wide, a contact-scoped
// operator is permitted to manage a schedule ONLY when EVERY matching object of that
// schedule lies strictly inside their commandable contact scope (zero out-of-scope
// targets, and non-empty match for group/realm targets).
func canManageRecurringDowntime(
	r domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	scope *catalog.Scope,
) bool {
	if scope == nil {
		return false
	}
	if scope.Unrestricted() {
		return true
	}
	switch r.TargetType {
	case domain.RecurringTargetHost:
		if r.IncludeServices {
			return scope.AllowsCommand(domain.ExternalCommand{
				Kind:       domain.CmdScheduleDowntime,
				Scope:      domain.ScopeHost,
				ObjectType: "",
				HostName:   r.HostName,
			})
		}
		return scopeAllowsDowntimeTarget(scope, domain.ObjectHost, r.HostName, "")
	case domain.RecurringTargetService:
		return scopeAllowsDowntimeTarget(scope, domain.ObjectService, r.HostName, r.ServiceDesc)
	case domain.RecurringTargetHostgroup, domain.RecurringTargetRealm:
		directHosts := collectDirectHosts(r.TargetType, r.TargetName, hosts, cat)
		if len(directHosts) == 0 {
			return false
		}
		hostSet := make(map[string]struct{}, len(directHosts))
		for _, hName := range directHosts {
			hostSet[hName] = struct{}{}
			if !scopeAllowsDowntimeTarget(scope, domain.ObjectHost, hName, "") {
				return false
			}
		}
		if r.IncludeServices {
			for i := range services {
				s := &services[i]
				_, onHost := hostSet[s.HostName]
				inTargetRealm := r.TargetType == domain.RecurringTargetRealm && inRealm(s.Realm, r.TargetName)
				if (onHost || inTargetRealm) && !scopeAllowsDowntimeTarget(scope, domain.ObjectService, s.HostName, s.Description) {
					return false
				}
			}
		}
		return true
	case domain.RecurringTargetServicegroup:
		members := collectServiceGroupMembers(r.TargetName, services, cat)
		if len(members) == 0 {
			return false
		}
		for _, k := range members {
			if !scopeAllowsDowntimeTarget(scope, domain.ObjectService, k.HostName, k.Description) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func attachNextOccurrences(r domain.RecurringDowntime, now time.Time) domain.RecurringDowntime {
	if !r.Enabled {
		r.NextOccurrences = nil
		return r
	}
	occ, err := downtime.NextOccurrences(r, now, downtime.DefaultPreviewCount)
	if err != nil {
		r.NextOccurrences = nil
		return r
	}
	r.NextOccurrences = occ
	return r
}

func redactRecurringDowntimesForRole(items []domain.RecurringDowntime, role string) []domain.RecurringDowntime {
	return redactSliceForRole(items, role, func(item domain.RecurringDowntime, _ string) domain.RecurringDowntime {
		if item.Comment != "" {
			item.Comment = redact.SecretOutputString(item.Comment)
		}
		return item
	})
}

type immediateMaterializeItem struct {
	Command  domain.ExternalCommand
	Downtime domain.Downtime
}

type immediateMaterializePlan struct {
	Items        []immediateMaterializeItem
	CandidateIDs []string
	TotalTargets int
}

// buildImmediateMaterializeCandidates computes candidate commands, downtime rows,
// and exact candidate IDs for direct GetDowntimesByIDs lookup when the API server
// is backed by a CommandRouter that does not implement RecurringDowntimeMaterializer.
func buildImmediateMaterializeCandidates(
	r domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	now time.Time,
) immediateMaterializePlan {
	if !r.Enabled {
		return immediateMaterializePlan{}
	}
	nowUTC := now.UTC()
	windows, err := downtime.MaterializeWindow(r, nowUTC, downtime.DefaultMaterializeHorizon)
	if err != nil || len(windows) == 0 {
		return immediateMaterializePlan{}
	}

	targets := resolveRecurringTargets(r, hosts, services, cat)
	totalTargets := len(targets)
	if totalTargets == 0 {
		return immediateMaterializePlan{}
	}
	if len(targets) > maxGroupDowntimeTargets {
		targets = targets[:maxGroupDowntimeTargets]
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

	planned := make(map[string]struct{})
	plan := immediateMaterializePlan{TotalTargets: totalTargets}
	for _, w := range windows {
		start := w.StartTime.UTC()
		end := w.EndTime.UTC()
		var dur time.Duration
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
			plan.CandidateIDs = append(plan.CandidateIDs, dtID)
			fixed := r.Fixed
			sCopy := start
			eCopy := end
			plan.Items = append(plan.Items, immediateMaterializeItem{
				Command: domain.ExternalCommand{
					Kind:        domain.CmdScheduleDowntime,
					Scope:       domain.ScopeObject,
					ObjectType:  tgt.ObjectType,
					HostName:    tgt.HostName,
					ServiceDesc: tgt.ServiceDesc,
					Author:      author,
					Comment:     comment,
					StartTime:   &sCopy,
					EndTime:     &eCopy,
					Fixed:       &fixed,
					Duration:    dur,
					TargetID:    dtID,
					Timestamp:   nowUTC,
				},
				Downtime: domain.Downtime{
					ID:          dtID,
					ObjectType:  tgt.ObjectType,
					HostName:    tgt.HostName,
					ServiceDesc: tgt.ServiceDesc,
					Author:      author,
					Comment:     comment,
					StartTime:   sCopy,
					EndTime:     eCopy,
					Fixed:       fixed,
					Duration:    dur,
					Active:      fixed && !nowUTC.Before(sCopy) && nowUTC.Before(eCopy),
					Cancelled:   false,
					CreatedAt:   nowUTC,
				},
			})
		}
	}
	return plan
}

// filterExistingImmediateItems drops every candidate whose ID already exists in
// existing (active, expired, or cancelled) so existing rec: rows are never overwritten.
func filterExistingImmediateItems(
	items []immediateMaterializeItem,
	existing map[string]domain.Downtime,
) []immediateMaterializeItem {
	if len(items) == 0 || len(existing) == 0 {
		return items
	}
	out := make([]immediateMaterializeItem, 0, len(items))
	for i := range items {
		if _, exists := existing[items[i].Downtime.ID]; exists {
			continue
		}
		out = append(out, items[i])
	}
	return out
}

// buildPlannedRecurringDowntimeMap returns the map of currently planned concrete
// downtimes (within the 48h horizon) for an enabled schedule r, or nil when disabled.
func buildPlannedRecurringDowntimeMap(
	r domain.RecurringDowntime,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
	cat *catalog.Catalog,
	now time.Time,
) map[string]domain.Downtime {
	if !r.Enabled {
		return nil
	}
	cand := buildImmediateMaterializeCandidates(r, hosts, services, cat, now)
	if len(cand.Items) == 0 {
		return nil
	}
	out := make(map[string]domain.Downtime, len(cand.Items))
	for i := range cand.Items {
		dt := cand.Items[i].Downtime
		out[dt.ID] = dt
	}
	return out
}

// selectObsoleteRecurringDowntimes picks every future or currently active non-cancelled
// materialized downtime belonging to a schedule that is no longer present (or no longer
// matches target/timing/mode) in planned. Passing planned == nil selects all active/future
// non-cancelled downtimes (used on schedule pause or deletion).
func selectObsoleteRecurringDowntimes(
	existing []domain.Downtime,
	planned map[string]domain.Downtime,
	now time.Time,
) []domain.Downtime {
	nowUTC := now.UTC()
	var toCancel []domain.Downtime
	for i := range existing {
		dt := existing[i]
		if dt.Cancelled || !dt.ExpiresAt().After(nowUTC) {
			continue
		}
		if p, ok := planned[dt.ID]; ok &&
			p.ObjectType == dt.ObjectType &&
			p.HostName == dt.HostName &&
			p.ServiceDesc == dt.ServiceDesc &&
			p.StartTime.Equal(dt.StartTime) &&
			p.EndTime.Equal(dt.EndTime) &&
			p.Fixed == dt.Fixed {
			continue
		}
		toCancel = append(toCancel, dt)
	}
	return toCancel
}

// buildCancelDowntimeCommand builds the DEL_HOST_DOWNTIME or DEL_SVC_DOWNTIME
// ExternalCommand for cancelling a materialized downtime on its owning Scheduler.
func buildCancelDowntimeCommand(dt domain.Downtime, actor string, now time.Time) domain.ExternalCommand {
	objType := dt.ObjectType
	if objType == "" {
		if dt.ServiceDesc != "" {
			objType = domain.ObjectService
		} else {
			objType = domain.ObjectHost
		}
	}
	rawName := "DEL_HOST_DOWNTIME"
	if objType == domain.ObjectService {
		rawName = "DEL_SVC_DOWNTIME"
	}
	return domain.ExternalCommand{
		Kind:        domain.CmdCancelDowntime,
		Scope:       domain.ScopeObject,
		ObjectType:  objType,
		HostName:    dt.HostName,
		ServiceDesc: dt.ServiceDesc,
		Author:      actor,
		TargetID:    dt.ID,
		Timestamp:   now.UTC(),
		Raw:         rawName + ";" + dt.ID,
	}
}
