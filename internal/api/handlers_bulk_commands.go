// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
)

// handleBulkCommands executes a single operator command across up to 500 explicit targets
// in one rate-limited request, strictly enforcing caller catalog.Scope per target and
// recording a single concise BULK_COMMAND audit event.
func (s *Server) handleBulkCommands(w http.ResponseWriter, r *http.Request) {
	if !s.ensureCommandsReady(w, r) {
		return
	}
	var req BulkCommandRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}

	ctx, scope, actor := r.Context(), scopeOf(r), currentActor(r)
	plan, prob := planBulkCommands(req, scope, s.nowTime().UTC())
	if prob != nil {
		writeProblemReq(w, r, prob.Status, prob.Code, prob.Detail)
		return
	}
	if plan.AllowedCount == 0 {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "all targets are outside your contact scope")
		return
	}

	results := make([]BulkCommandResult, len(plan.Entries))
	var (
		mu        sync.Mutex
		wg        sync.WaitGroup
		succeeded int
		failed    int
		denied    int
	)
	sem := make(chan struct{}, bulkCommandWorkers)

	for i := range plan.Entries {
		entry := plan.Entries[i]
		if !entry.Allowed {
			results[entry.Index] = BulkCommandResult{
				HostName:    entry.Target.HostName,
				ServiceDesc: entry.Target.ServiceDesc,
				Status:      bulkResultStatusDenied,
				Error:       errOutOfScope.Error(),
			}
			mu.Lock()
			denied++
			mu.Unlock()
			continue
		}

		sem <- struct{}{}
		wg.Add(1)
		go func(e bulkCommandPlanEntry) {
			defer func() {
				<-sem
				wg.Done()
			}()
			err := s.sendCommandNoForget(ctx, scope, actor, e.Command)
			if err == nil {
				results[e.Index] = BulkCommandResult{
					HostName:    e.Target.HostName,
					ServiceDesc: e.Target.ServiceDesc,
					Status:      bulkResultStatusOK,
				}
				mu.Lock()
				succeeded++
				mu.Unlock()
				return
			}
			if errors.Is(err, errOutOfScope) {
				results[e.Index] = BulkCommandResult{
					HostName:    e.Target.HostName,
					ServiceDesc: e.Target.ServiceDesc,
					Status:      bulkResultStatusDenied,
					Error:       errOutOfScope.Error(),
				}
				mu.Lock()
				denied++
				mu.Unlock()
				return
			}
			_, _, detail, known := classifyCommandError(err, "command failed")
			if !known {
				detail = "upstream cluster daemon unavailable"
				s.logger.Warn("bulk command target failed",
					"request_id", RequestIDFromContext(ctx),
					"action", plan.Action,
					"host", e.Command.HostName,
					"service", e.Command.ServiceDesc,
					"err", err,
				)
			}
			results[e.Index] = BulkCommandResult{
				HostName:    e.Target.HostName,
				ServiceDesc: e.Target.ServiceDesc,
				Status:      bulkResultStatusFailed,
				Error:       detail,
			}
			mu.Lock()
			failed++
			mu.Unlock()
		}(entry)
	}
	wg.Wait()
	if succeeded > 0 {
		s.forgetCommandCaches()
	}

	res := BulkCommandResponse{
		Action:    plan.Action,
		Requested: len(plan.Entries),
		Succeeded: succeeded,
		Failed:    failed,
		Denied:    denied,
		Results:   nonNilSlice(results),
	}

	s.audit(ctx, actor, "BULK_COMMAND", fmt.Sprintf("%s (%d targets)", plan.Action, res.Requested),
		mustJSON(buildBulkCommandAuditDetails(plan, req, actor, res)))

	writeJSON(w, http.StatusOK, res)
}
