// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
	"github.com/cepalle/fushinban/internal/store"
)

// handleGroupDowntime schedules a maintenance window in one call for all in-scope
// objects matching a hostgroup, servicegroup, or realm (with optional service
// inclusion and parent->child host propagation).
func (s *Server) handleGroupDowntime(w http.ResponseWriter, r *http.Request) {
	if !s.ensureCommandsReady(w, r) {
		return
	}
	var req GroupDowntimeRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}
	now := s.nowTime().UTC()
	norm, errCode, err := validateGroupDowntimeRequest(req, now)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, errCode, err.Error())
		return
	}
	view, _, ok := s.liveView(w, r)
	if !ok {
		return
	}
	cat, _ := s.configCatalog(r.Context()) //nolint:errcheck // liveView remains authoritative fallback when config catalog unavailable
	scope := scopeOf(r)

	plan := resolveGroupDowntimePlan(norm, view.hosts, view.services, cat, scope, now)
	// For contact-scoped callers, enforce scope visibility BEFORE 404 so nonexistent
	// and out-of-scope group/realm names return the exact same 403 response (no oracle).
	if !scope.Unrestricted() && len(plan.Commands) == 0 {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "no matching objects within your contact scope")
		return
	}
	if plan.TotalMatched == 0 {
		writeProblemReq(w, r, http.StatusNotFound, "not_found",
			fmt.Sprintf("%s %q was not found or has no matching objects", norm.TargetType, norm.TargetName))
		return
	}
	if len(plan.Commands) == 0 {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "no matching objects within your contact scope")
		return
	}
	if len(plan.Commands) > maxGroupDowntimeTargets {
		writeProblemReq(w, r, http.StatusBadRequest, "too_many_targets",
			fmt.Sprintf("%d targets match, more than %d: narrow the target", len(plan.Commands), maxGroupDowntimeTargets))
		return
	}

	res := GroupDowntimeResponse{
		TargetType: plan.TargetType,
		TargetName: plan.TargetName,
		Denied:     plan.Denied,
	}

	ctx, actor := r.Context(), currentActor(r)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, groupDowntimeWorkers)
	for _, cmd := range plan.Commands {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			sendErr := s.sendCommand(ctx, scope, actor, cmd)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case sendErr == nil:
				res.Scheduled++
			case errors.Is(sendErr, errOutOfScope), errors.Is(sendErr, errAdminCommand):
				res.Denied++
			default:
				res.Failed++
				s.logger.Warn("group downtime command failed",
					"request_id", RequestIDFromContext(ctx),
					"target_type", norm.TargetType,
					"target_name", norm.TargetName,
					"host", cmd.HostName,
					"service", cmd.ServiceDesc,
					"err", sendErr,
				)
			}
		}()
	}
	wg.Wait()

	if res.Scheduled > 0 || res.Failed > 0 {
		s.audit(ctx, actor, "SCHEDULE_GROUP_DOWNTIME", norm.TargetType+":"+norm.TargetName, mustJSON(map[string]any{
			"target_type":      norm.TargetType,
			"target_name":      norm.TargetName,
			"include_services": norm.IncludeServices,
			"propagate":        norm.Propagate,
			"start_time":       norm.StartTime,
			"end_time":         norm.EndTime,
			"fixed":            norm.Fixed,
			"duration":         int64(norm.Duration.Seconds()),
			"scheduled":        res.Scheduled,
			"failed":           res.Failed,
			"denied":           res.Denied,
			"targets":          commandTargets(plan.Commands),
		}))
	}
	writeJSON(w, http.StatusOK, res)
}

// --- First-Class Recurring Maintenance Schedules ---

func (s *Server) ensureRecurringDowntimeStore(w http.ResponseWriter, r *http.Request) bool {
	if s.recurringDTStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "recurring downtime store is not available")
		return false
	}
	return true
}

func (s *Server) loadInventoryForScope(ctx context.Context) ([]domain.HostStatus, []domain.ServiceStatus, *catalog.Catalog, error) {
	var (
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
	)
	if s.stateStore != nil {
		snap, err := s.stateCache.load(ctx, s.stateStore, s.nowTime().UTC())
		if err != nil {
			return nil, nil, nil, err
		}
		hosts = snap.hosts
		services = snap.services
	}
	cat, _ := s.configCatalog(ctx) //nolint:errcheck // live host/service inventory remains authoritative fallback
	return hosts, services, cat, nil
}

func (s *Server) handleListRecurringDowntimes(w http.ResponseWriter, r *http.Request) {
	if !s.ensureRecurringDowntimeStore(w, r) {
		return
	}
	items, err := s.recurringDTStore.ListRecurringDowntimes(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "list recurring downtimes failed", err)
		return
	}

	scope := scopeOf(r)
	var (
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
		cat      *catalog.Catalog
	)
	if !scope.Unrestricted() {
		needsInv := false
		for i := range items {
			if recurringNeedsInventoryForScope(items[i]) {
				needsInv = true
				break
			}
		}
		if needsInv {
			hosts, services, cat, err = s.loadInventoryForScope(r.Context())
			if err != nil {
				s.writeInternalError(w, r, "load live state for recurring downtimes failed", err)
				return
			}
		}
	}

	now := s.nowTime().UTC()
	visible := make([]domain.RecurringDowntime, 0, len(items))
	for i := range items {
		if canViewRecurringDowntime(items[i], hosts, services, cat, scope) {
			visible = append(visible, attachNextOccurrences(items[i], now))
		}
	}
	visible = redactRecurringDowntimesForRole(visible, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(visible))
}

func (s *Server) handleCreateRecurringDowntime(w http.ResponseWriter, r *http.Request) {
	if !s.ensureRecurringDowntimeStore(w, r) {
		return
	}
	var req RecurringDowntimeRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}

	now := s.nowTime().UTC()
	actor := currentActor(r)
	rec, err := normalizeRecurringCreate(req, "rd-"+uuid.New().String(), actor, now)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}

	scope := scopeOf(r)
	var (
		hosts     []domain.HostStatus
		services  []domain.ServiceStatus
		cat       *catalog.Catalog
		invLoaded bool
	)
	loadInv := func(ctx context.Context) bool {
		if invLoaded {
			return true
		}
		var loadErr error
		hosts, services, cat, loadErr = s.loadInventoryForScope(ctx)
		if loadErr != nil {
			s.writeInternalError(w, r, "load live state for recurring downtime validation failed", loadErr)
			return false
		}
		invLoaded = true
		return true
	}

	if !scope.Unrestricted() {
		if recurringNeedsInventoryForScope(rec) && !loadInv(r.Context()) {
			return
		}
		if !canManageRecurringDowntime(rec, hosts, services, cat, scope) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
			return
		}
	}

	// Enforce the 5,000-target ceiling on save (matching POST /api/v1/downtimes/group).
	if recurringNeedsInventoryForTargets(rec) {
		if !loadInv(r.Context()) {
			return
		}
		targets := resolveRecurringTargets(rec, hosts, services, cat)
		if len(targets) > maxGroupDowntimeTargets {
			writeProblemReq(w, r, http.StatusBadRequest, "too_many_targets",
				fmt.Sprintf("%d targets match, more than %d: narrow the target", len(targets), maxGroupDowntimeTargets))
			return
		}
	}

	if err := s.recurringDTStore.UpsertRecurringDowntime(r.Context(), rec); err != nil {
		if errors.Is(err, store.ErrValidation) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
			return
		}
		s.writeInternalError(w, r, "create recurring downtime failed", err)
		return
	}

	s.audit(r.Context(), actor, "CREATE_RECURRING_DOWNTIME", rec.ID, mustJSON(map[string]any{
		"name":             rec.Name,
		"target_type":      rec.TargetType,
		"host_name":        rec.HostName,
		"service_desc":     rec.ServiceDesc,
		"target_name":      rec.TargetName,
		"include_services": rec.IncludeServices,
		"schedule_kind":    rec.ScheduleKind,
		"timezone":         rec.Timezone,
		"duration_minutes": rec.DurationMinutes,
		"enabled":          rec.Enabled,
	}))

	// Best-effort immediate materialization if any upcoming window falls within the 48h horizon.
	if rec.Enabled {
		s.triggerImmediateMaterialize(r.Context(), rec)
	}

	writeJSON(w, http.StatusCreated, attachNextOccurrences(rec, now))
}

func (s *Server) handleUpdateRecurringDowntime(w http.ResponseWriter, r *http.Request) {
	if !s.ensureRecurringDowntimeStore(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "recurring downtime id is required")
		return
	}
	existing, err := s.recurringDTStore.GetRecurringDowntime(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "recurring downtime not found")
			return
		}
		s.writeInternalError(w, r, "get recurring downtime failed", err)
		return
	}

	scope := scopeOf(r)
	var (
		hosts     []domain.HostStatus
		services  []domain.ServiceStatus
		cat       *catalog.Catalog
		invLoaded bool
	)
	loadInv := func(ctx context.Context) bool {
		if invLoaded {
			return true
		}
		var loadErr error
		hosts, services, cat, loadErr = s.loadInventoryForScope(ctx)
		if loadErr != nil {
			s.writeInternalError(w, r, "load live state for scope validation failed", loadErr)
			return false
		}
		invLoaded = true
		return true
	}

	// Strict scope check on the EXISTING (old) target before accepting any mutation.
	if !scope.Unrestricted() {
		if recurringNeedsInventoryForScope(*existing) && !loadInv(r.Context()) {
			return
		}
		if !canManageRecurringDowntime(*existing, hosts, services, cat, scope) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
			return
		}
	}

	var req RecurringDowntimeRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}

	now := s.nowTime().UTC()
	updated, err := normalizeRecurringUpdate(*existing, req, now)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}

	// Strict scope check on the NEW target as well.
	if !scope.Unrestricted() {
		if recurringNeedsInventoryForScope(updated) && !loadInv(r.Context()) {
			return
		}
		if !canManageRecurringDowntime(updated, hosts, services, cat, scope) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
			return
		}
	}

	// Enforce the 5,000-target ceiling on update (matching POST /api/v1/downtimes/group).
	if recurringNeedsInventoryForTargets(updated) {
		if !loadInv(r.Context()) {
			return
		}
		targets := resolveRecurringTargets(updated, hosts, services, cat)
		if len(targets) > maxGroupDowntimeTargets {
			writeProblemReq(w, r, http.StatusBadRequest, "too_many_targets",
				fmt.Sprintf("%d targets match, more than %d: narrow the target", len(targets), maxGroupDowntimeTargets))
			return
		}
	}

	if err := s.recurringDTStore.UpsertRecurringDowntime(r.Context(), updated); err != nil {
		if errors.Is(err, store.ErrValidation) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
			return
		}
		s.writeInternalError(w, r, "update recurring downtime failed", err)
		return
	}

	actor := currentActor(r)
	s.audit(r.Context(), actor, "UPDATE_RECURRING_DOWNTIME", updated.ID, mustJSON(map[string]any{
		"name":             updated.Name,
		"target_type":      updated.TargetType,
		"host_name":        updated.HostName,
		"service_desc":     updated.ServiceDesc,
		"target_name":      updated.TargetName,
		"include_services": updated.IncludeServices,
		"schedule_kind":    updated.ScheduleKind,
		"timezone":         updated.Timezone,
		"duration_minutes": updated.DurationMinutes,
		"enabled":          updated.Enabled,
	}))

	// Cancel any active/future materialized windows from this schedule that are no longer
	// in its updated planned set (or all of them when paused via enabled: false).
	var planned map[string]domain.Downtime
	if updated.Enabled {
		planned = buildPlannedRecurringDowntimeMap(updated, hosts, services, cat, now)
	}
	s.cancelObsoleteRecurringDowntimes(r.Context(), updated.ID, planned, actor, now)

	if updated.Enabled {
		s.triggerImmediateMaterialize(r.Context(), updated)
	}

	writeJSON(w, http.StatusOK, attachNextOccurrences(updated, now))
}

func (s *Server) handleDeleteRecurringDowntime(w http.ResponseWriter, r *http.Request) {
	if !s.ensureRecurringDowntimeStore(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "recurring downtime id is required")
		return
	}
	existing, err := s.recurringDTStore.GetRecurringDowntime(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "recurring downtime not found")
			return
		}
		s.writeInternalError(w, r, "get recurring downtime failed", err)
		return
	}

	scope := scopeOf(r)
	if !scope.Unrestricted() {
		var (
			hosts    []domain.HostStatus
			services []domain.ServiceStatus
			cat      *catalog.Catalog
		)
		if recurringNeedsInventoryForScope(*existing) {
			hosts, services, cat, err = s.loadInventoryForScope(r.Context())
			if err != nil {
				s.writeInternalError(w, r, "load live state for scope validation failed", err)
				return
			}
		}
		if !canManageRecurringDowntime(*existing, hosts, services, cat, scope) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
			return
		}
	}

	if err := s.recurringDTStore.DeleteRecurringDowntime(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "recurring downtime not found")
			return
		}
		s.writeInternalError(w, r, "delete recurring downtime failed", err)
		return
	}

	actor := currentActor(r)
	s.audit(r.Context(), actor, "DELETE_RECURRING_DOWNTIME", id, mustJSON(map[string]any{
		"name":        existing.Name,
		"target_type": existing.TargetType,
		"host_name":   existing.HostName,
		"target_name": existing.TargetName,
	}))

	// Cancel all active/future non-cancelled materialized windows previously created by this schedule.
	s.cancelObsoleteRecurringDowntimes(r.Context(), id, nil, actor, s.nowTime().UTC())

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePreviewRecurringDowntime(w http.ResponseWriter, r *http.Request) {
	var req RecurringDowntimePreviewRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}
	resp, err := previewRecurringSchedule(req, s.nowTime().UTC())
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// cancelObsoleteRecurringDowntimes finds all active/future non-cancelled rec:<scheduleID>:*
// downtimes not matching planned (or all of them when planned is nil, on pause/delete),
// dispatches DEL_HOST_DOWNTIME / DEL_SVC_DOWNTIME to the scheduler, and marks them cancelled
// in the store.
func (s *Server) cancelObsoleteRecurringDowntimes(
	ctx context.Context,
	scheduleID string,
	planned map[string]domain.Downtime,
	actor string,
	now time.Time,
) {
	if s.opStore == nil {
		return
	}
	existing, err := s.opStore.ListDowntimesByIDPrefix(ctx, downtime.ScheduleIDPrefix(scheduleID))
	if err != nil {
		s.logger.Warn("list recurring schedule downtimes for cancellation failed", "id", scheduleID, "err", err)
		return
	}
	toCancel := selectObsoleteRecurringDowntimes(existing, planned, now)
	if len(toCancel) == 0 {
		return
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, min(len(toCancel), groupDowntimeWorkers))
	for i := range toCancel {
		dt := toCancel[i]
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			if s.commands != nil {
				cmd := buildCancelDowntimeCommand(dt, actor, now)
				if err := s.dispatchCommand(ctx, cmd); err != nil {
					s.logger.Warn("cancel obsolete recurring downtime command failed",
						"schedule_id", scheduleID,
						"downtime_id", dt.ID,
						"host", dt.HostName,
						"service", dt.ServiceDesc,
						"err", err,
					)
				}
			}
			cancelled := dt
			cancelled.Cancelled = true
			cancelled.Active = false
			if err := s.opStore.UpsertDowntime(ctx, cancelled); err != nil {
				s.logger.Warn("persist cancelled obsolete recurring downtime failed",
					"schedule_id", scheduleID,
					"downtime_id", dt.ID,
					"err", err,
				)
			}
		}()
	}
	wg.Wait()
}

// triggerImmediateMaterialize wakes the Broker's background materializer loop
// asynchronously without blocking the HTTP request. When no background
// RecurringDowntimeMaterializer is wired (e.g., standalone/stub test servers),
// it falls back to direct GetDowntimesByIDs-checked materialization.
func (s *Server) triggerImmediateMaterialize(ctx context.Context, rec domain.RecurringDowntime) {
	if s.recurringMaterializer != nil {
		s.recurringMaterializer.TriggerRecurringDowntimeAsync()
		return
	}
	if s.commands == nil {
		return
	}

	var (
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
		cat      *catalog.Catalog
	)
	if recurringNeedsInventoryForTargets(rec) {
		var err error
		hosts, services, cat, err = s.loadInventoryForScope(ctx)
		if err != nil {
			s.logger.Warn("load inventory for immediate recurring materialization failed", "id", rec.ID, "err", err)
			return
		}
	}

	candPlan := buildImmediateMaterializeCandidates(rec, hosts, services, cat, s.nowTime().UTC())
	if candPlan.TotalTargets > maxGroupDowntimeTargets {
		s.logger.Warn("recurring downtime schedule exceeded target cap; truncating fallback materialization",
			"schedule_id", rec.ID,
			"total_targets", candPlan.TotalTargets,
			"cap", maxGroupDowntimeTargets,
		)
	}
	if len(candPlan.Items) == 0 {
		return
	}

	var existing map[string]domain.Downtime
	if s.opStore != nil && len(candPlan.CandidateIDs) > 0 {
		var err error
		existing, err = s.opStore.GetDowntimesByIDs(ctx, candPlan.CandidateIDs)
		if err != nil {
			s.logger.Warn("lookup existing recurring downtimes failed; skipping fallback materialization", "id", rec.ID, "err", err)
			return
		}
	}

	items := filterExistingImmediateItems(candPlan.Items, existing)
	for i := range items {
		item := &items[i]
		if err := s.dispatchCommand(ctx, item.Command); err != nil {
			s.logger.Warn("immediate recurring downtime dispatch failed", "id", rec.ID, "downtime_id", item.Downtime.ID, "err", err)
			continue
		}
		if s.opStore != nil {
			if err := s.opStore.UpsertDowntime(ctx, item.Downtime); err != nil {
				s.logger.Warn("persist immediate recurring downtime failed", "id", rec.ID, "downtime_id", item.Downtime.ID, "err", err)
			}
		}
	}
}
