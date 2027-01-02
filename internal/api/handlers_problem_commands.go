// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"sync"
)

const (
	problemCommandWorkers   = 8
	maxProblemCommandErrors = 20
)

// handleProblemCommand carries out one command about every root problem a search finds, among
// those the caller may see.
func (s *Server) handleProblemCommand(w http.ResponseWriter, r *http.Request) {
	if !s.ensureCommandsReady(w, r) {
		return
	}
	var req ProblemCommandRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}
	now := s.nowTime().UTC()
	if err := req.validate(now); err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	view, _, ok := s.liveView(w, r)
	if !ok {
		return
	}
	found := selectProblems(view, req.query(outputRedaction(currentRole(r))))
	if len(found) > maxProblemTargets {
		writeProblemReq(w, r, http.StatusBadRequest, "too_many_targets",
			fmt.Sprintf("%d problems match, more than %d: narrow the search", len(found), maxProblemTargets))
		return
	}
	commands, skipped := req.commands(found, now)
	res := ProblemCommandResponse{Matched: len(found), Skipped: skipped, Errors: []string{}}

	ctx, scope, actor := r.Context(), scopeOf(r), currentActor(r)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, problemCommandWorkers)
	for _, cmd := range commands {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			err := s.sendCommand(ctx, scope, actor, cmd)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				res.Succeeded++
				return
			}
			res.Failed++
			if len(res.Errors) < maxProblemCommandErrors {
				_, _, detail, known := classifyCommandError(err, "command failed")
				if !known { // the same words as the answer to a single command; the cause is for the log
					detail = "upstream cluster daemon unavailable"
					s.logger.Warn("problem command", "request_id", RequestIDFromContext(ctx), "host", cmd.HostName, "service", cmd.ServiceDesc, "err", err)
				}
				res.Errors = append(res.Errors, targetLabel(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc)+": "+detail)
			}
		}()
	}
	wg.Wait()
	if res.Succeeded > 0 {
		s.audit(ctx, actor, string(commands[0].Kind), fmt.Sprintf("%d problems", res.Succeeded),
			mustJSON(map[string]any{"request": req, "result": res, "targets": commandTargets(commands)}))
	}
	writeJSON(w, http.StatusOK, res)
}
