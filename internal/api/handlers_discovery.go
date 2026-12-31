// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/discovery"
	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	maxDiscoveryTargetsLen = 2048
	maxDiscoveryProbeMs    = 5000
	maxDiscoveryTotalDur   = 30 * time.Second
)

func (s *Server) handleDiscoveryScan(w http.ResponseWriter, r *http.Request) {
	if s.discoveryStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	var req struct {
		Targets   string `json:"targets"`
		Ports     []int  `json:"ports"`
		TimeoutMs int    `json:"timeout_ms"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.Targets = strings.TrimSpace(req.Targets)
	if req.Targets == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "targets is required")
		return
	}
	if len(req.Targets) > maxDiscoveryTargetsLen {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", fmt.Sprintf("targets exceeds maximum length of %d characters", maxDiscoveryTargetsLen))
		return
	}
	if len(req.Ports) > discovery.MaxPorts {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", fmt.Sprintf("ports count exceeds maximum of %d", discovery.MaxPorts))
		return
	}
	if req.TimeoutMs < 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "timeout_ms must be >= 0")
		return
	}
	var timeout time.Duration
	if req.TimeoutMs > 0 {
		if req.TimeoutMs > maxDiscoveryProbeMs {
			req.TimeoutMs = maxDiscoveryProbeMs
		}
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}

	// Enforce bounded concurrent scans so callers cannot exhaust sockets or CPU.
	select {
	case s.discoverySem <- struct{}{}:
		defer func() { <-s.discoverySem }()
	default:
		w.Header().Set("Retry-After", "5")
		writeProblemReq(w, r, http.StatusTooManyRequests, "discovery_busy", "maximum concurrent discovery scans already running")
		return
	}

	var rules []domain.DiscoveryRule
	if s.discoveryRules != nil {
		fetched, err := s.discoveryRules.GetDiscoveryRules(r.Context())
		if err != nil {
			s.logger.Warn("failed to fetch discovery rules from broker; scanning without rules", "request_id", RequestIDFromContext(r.Context()), "err", err)
		} else {
			rules = fetched
		}
	}

	actor := currentActor(r)
	scanCtx, cancel := context.WithTimeout(r.Context(), maxDiscoveryTotalDur)
	defer cancel()

	scanner := s.discoveryScanner
	if scanner == nil {
		scanner = discovery.NewScanner(discovery.ScannerOptions{})
	}
	run, err := scanner.Scan(scanCtx, discovery.ScanRequest{
		Targets:     req.Targets,
		Ports:       req.Ports,
		Timeout:     timeout,
		Rules:       rules,
		TriggeredBy: actor,
	})
	if err != nil {
		if errors.Is(err, discovery.ErrScanConcurrencyLimit) {
			w.Header().Set("Retry-After", "5")
			writeProblemReq(w, r, http.StatusTooManyRequests, "discovery_busy", "maximum concurrent discovery scans already running")
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeProblemReq(w, r, http.StatusGatewayTimeout, "scan_timeout", "discovery scan timed out")
			return
		}
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_scan", err.Error())
		return
	}

	run.Ports = nonNilSlice(run.Ports)
	run.Results = nonNilSlice(run.Results)

	if err := s.discoveryStore.SaveDiscoveryRun(r.Context(), run); err != nil {
		s.writeInternalError(w, r, "save discovery run failed", err)
		return
	}
	s.audit(r.Context(), actor, "DISCOVERY_SCAN", req.Targets, mustJSON(map[string]any{
		"run_id":      run.ID,
		"ports":       run.Ports,
		"hosts_found": run.HostsFound,
	}))
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleListDiscoveryRuns(w http.ResponseWriter, r *http.Request) {
	if s.discoveryStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	runs, err := s.discoveryStore.ListDiscoveryRuns(r.Context(), 50)
	if err != nil {
		s.writeInternalError(w, r, "list discovery runs failed", err)
		return
	}
	for i := range runs {
		runs[i].Ports = nonNilSlice(runs[i].Ports)
		runs[i].Results = nonNilSlice(runs[i].Results)
	}
	writeJSON(w, http.StatusOK, nonNilSlice(runs))
}

func (s *Server) handleListDiscoveryRules(w http.ResponseWriter, r *http.Request) {
	var rules []domain.DiscoveryRule
	if s.discoveryRules != nil {
		fetched, err := s.discoveryRules.GetDiscoveryRules(r.Context())
		if err != nil {
			s.writeBadGatewayError(w, r, "failed to fetch discovery rules", err)
			return
		}
		rules = fetched
	}
	writeJSON(w, http.StatusOK, nonNilSlice(rules))
}

func (s *Server) handleDiscoveryAnalyze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Assets       []discovery.InventoryAsset `json:"assets"`
		OmitDefaults bool                       `json:"omit_defaults"`
		Save         bool                       `json:"save"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	var rules []domain.DiscoveryRule
	if s.discoveryRules != nil {
		if fetched, err := s.discoveryRules.GetDiscoveryRules(r.Context()); err == nil {
			rules = fetched
		}
	}
	actor := currentActor(r)
	run, err := discovery.AnalyzeInventory(discovery.AnalyzeRequest{
		Assets:       req.Assets,
		Rules:        rules,
		TriggeredBy:  actor,
		OmitDefaults: req.OmitDefaults,
	})
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_inventory", err.Error())
		return
	}
	run.Ports = nonNilSlice(run.Ports)
	run.Results = nonNilSlice(run.Results)
	if req.Save && s.discoveryStore != nil {
		if err := s.discoveryStore.SaveDiscoveryRun(r.Context(), run); err != nil {
			s.writeInternalError(w, r, "save inventory discovery run failed", err)
			return
		}
	}
	s.audit(r.Context(), actor, "DISCOVERY_ANALYZE", fmt.Sprintf("%d assets", len(req.Assets)), mustJSON(map[string]any{
		"run_id":      run.ID,
		"hosts_found": run.HostsFound,
	}))
	writeJSON(w, http.StatusOK, run)
}
