// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/collectors"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/store"
)

func (s *Server) collectorRunStore() store.CollectorRunStore {
	if cs, ok := any(s.store).(store.CollectorRunStore); ok {
		return cs
	}
	return nil
}

func (s *Server) effectiveDiscoveryPolicy() netguard.Policy {
	if s.discoveryPolicy.AllowLoopback || s.discoveryPolicy.AllowPrivate || s.discoveryPolicy.AllowLinkLocal ||
		len(s.discoveryPolicy.AllowedCIDRs) > 0 || len(s.discoveryPolicy.DeniedCIDRs) > 0 ||
		len(s.discoveryPolicy.AllowedSchemes) > 0 || s.discoveryPolicy.RequireHTTPS ||
		s.discoveryPolicy.DialTimeout > 0 {
		return s.discoveryPolicy
	}
	return netguard.DefaultStrictPolicy()
}

func (s *Server) collectorsRegistry() *collectors.Registry {
	if s.collectorReg != nil {
		return s.collectorReg
	}
	pol := s.effectiveDiscoveryPolicy()
	reg := collectors.NewDefaultRegistry(pol)
	reg.HTTPClient = netguard.NewHTTPClient(pol, 30*time.Second, false)
	return reg
}

func (s *Server) loadCompiledSourcesAndRules(ctx context.Context) ([]domain.CollectorSource, []domain.DiscoveryRule, error) {
	if s.config == nil {
		return nil, nil, nil
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil {
		return nil, nil, err
	}
	var parsed struct {
		Sources []domain.CollectorSource `json:"collector_sources"`
		Rules   []domain.DiscoveryRule   `json:"discovery_rules"`
	}
	if err := json.Unmarshal(snap.adminBody, &parsed); err != nil {
		return nil, nil, err
	}
	return parsed.Sources, parsed.Rules, nil
}

// handleListSources lists compiled `define fushinban_source` collectors paired with their last run status.
func (s *Server) handleListSources(w http.ResponseWriter, r *http.Request) {
	sources, _, err := s.loadCompiledSourcesAndRules(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "load collector sources failed", err)
		return
	}
	cs := s.collectorRunStore()
	type sourceView struct {
		Source  domain.CollectorSource `json:"source"`
		LastRun *store.CollectorRun    `json:"last_run,omitempty"`
	}
	out := make([]sourceView, 0, len(sources))
	for _, src := range sources {
		sv := sourceView{Source: src}
		if cs != nil {
			if runs, rErr := cs.ListCollectorRuns(r.Context(), src.Name, 1); rErr == nil && len(runs) > 0 {
				cp := runs[0]
				sv.LastRun = &cp
			}
		}
		out = append(out, sv)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleListCollectorRuns returns historical executions of scheduled collectors.
func (s *Server) handleListCollectorRuns(w http.ResponseWriter, r *http.Request) {
	cs := s.collectorRunStore()
	if cs == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "collector run store is not available")
		return
	}
	sourceName := strings.TrimSpace(r.URL.Query().Get("source"))
	limit, err := parseLimitParamMax(r, 50, 200)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	runs, err := cs.ListCollectorRuns(r.Context(), sourceName, limit)
	if err != nil {
		s.writeInternalError(w, r, "list collector runs failed", err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(runs))
}

// loadWholeConfig fails when a file cannot be read: a source would propose its hosts a second time.
func loadWholeConfig(ctx context.Context, cf ConfigFileBroker) (map[string]string, error) {
	entries, err := cf.ListConfigFiles(ctx)
	if err != nil {
		return nil, err
	}
	files := make(map[string]string, len(entries))
	for _, f := range entries {
		entry, err := cf.GetConfigFile(ctx, f.Path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", f.Path, err)
		}
		if entry != nil {
			files[f.Path] = entry.Content
		}
	}
	return files, nil
}

// handleRunSource triggers an immediate sync for one named `define fushinban_source`,
// persists its CollectorRun, and stages a Lot 4 ConfigDraft when additions/changes exist.
func (s *Server) handleRunSource(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "source name is required")
		return
	}
	sources, rules, err := s.loadCompiledSourcesAndRules(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "load collector sources failed", err)
		return
	}
	var target *domain.CollectorSource
	for i := range sources {
		if strings.EqualFold(sources[i].Name, name) {
			target = &sources[i]
			break
		}
	}
	if target == nil {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "collector source not found")
		return
	}

	reg := s.collectorsRegistry()
	col, err := reg.For(target.SourceType)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "unsupported_source_type", err.Error())
		return
	}

	files := make(map[string]string)
	if cf := s.configFileClient(); cf != nil {
		loaded, lErr := loadWholeConfig(r.Context(), cf)
		if lErr != nil {
			s.writeBadGatewayError(w, r, "load the current configuration failed", lErr)
			return
		}
		files = loaded
	}

	actor := currentActor(r)
	outcome, syncErr := collectors.SyncSource(r.Context(), *target, col, files, rules, actor)
	if ds := s.configDraftStore(); ds != nil {
		if err := collectors.SaveDraft(r.Context(), ds, target.Name, &outcome); err != nil {
			s.logger.Warn("save collector draft failed", "source", target.Name, "err", err)
		}
	}
	if cs := s.collectorRunStore(); cs != nil {
		if saveErr := cs.SaveCollectorRun(r.Context(), outcome.Run); saveErr != nil {
			s.logger.Warn("save collector run failed", "source", target.Name, "err", saveErr)
		}
	}
	s.audit(r.Context(), actor, "RUN_COLLECTOR_SOURCE", target.Name, mustJSON(map[string]any{
		"status": outcome.Run.Status, "added": outcome.Run.AddedCount,
		"changed": outcome.Run.ChangedCount, "missing": outcome.Run.MissingCount,
		"draft_id": outcome.Run.DraftID,
	}))
	if syncErr != nil {
		writeProblemReq(w, r, http.StatusBadGateway, "collector_sync_failed", syncErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

// handleHostAnalyze runs the single-host SNMP/WinRM analyzer to propose disks,
// services, interfaces, recommended monitoring packs, and ready-to-stage .cfg.
func (s *Server) handleHostAnalyze(w http.ResponseWriter, r *http.Request) {
	var req collectors.HostAnalyzeRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	pol := s.effectiveDiscoveryPolicy()
	var httpClient *http.Client
	if reg := s.collectorsRegistry(); reg != nil {
		httpClient = reg.HTTPClient
	}
	res, err := collectors.AnalyzeHost(r.Context(), req, httpClient, pol)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadGateway, "host_analyze_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
