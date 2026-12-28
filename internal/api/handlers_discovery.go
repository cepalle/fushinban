// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/discovery"
	"github.com/cepalle/shinken-go/internal/domain"
)

type discoveryRuleProvider interface {
	GetDiscoveryRules(context.Context) ([]domain.DiscoveryRule, error)
}

func (s *Server) handleDiscoveryScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Targets   string `json:"targets"`
		Ports     []int  `json:"ports"`
		TimeoutMs int    `json:"timeout_ms"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Targets = strings.TrimSpace(req.Targets)
	if req.Targets == "" {
		writeProblem(w, http.StatusBadRequest, "targets is required")
		return
	}
	if req.TimeoutMs < 0 {
		writeProblem(w, http.StatusBadRequest, "timeout_ms must be >= 0")
		return
	}
	var timeout time.Duration
	if req.TimeoutMs > 0 {
		if req.TimeoutMs > 30000 {
			req.TimeoutMs = 30000
		}
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}

	var rules []domain.DiscoveryRule
	if s.broker != nil {
		if provider, ok := any(s.broker).(discoveryRuleProvider); ok {
			fetched, err := provider.GetDiscoveryRules(r.Context())
			if err != nil {
				s.logger.Warn("failed to fetch discovery rules from broker; scanning without rules", "err", err)
			} else {
				rules = fetched
			}
		}
	}

	actor := ""
	if claims := currentClaims(r); claims != nil {
		actor = claims.Username
	}

	run, err := discovery.Scan(r.Context(), discovery.ScanRequest{
		Targets:     req.Targets,
		Ports:       req.Ports,
		Timeout:     timeout,
		Rules:       rules,
		TriggeredBy: actor,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			writeProblem(w, http.StatusGatewayTimeout, err.Error())
			return
		}
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}

	run.Ports = nonNilSlice(run.Ports)
	run.Results = nonNilSlice(run.Results)

	if err := s.store.SaveDiscoveryRun(r.Context(), run); err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, "DISCOVERY_SCAN", req.Targets, mustJSON(map[string]any{
		"run_id":      run.ID,
		"ports":       run.Ports,
		"hosts_found": run.HostsFound,
	}))
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleListDiscoveryRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.store.ListDiscoveryRuns(r.Context(), 50)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range runs {
		runs[i].Ports = nonNilSlice(runs[i].Ports)
		runs[i].Results = nonNilSlice(runs[i].Results)
	}
	writeJSON(w, http.StatusOK, nonNilSlice(runs))
}
