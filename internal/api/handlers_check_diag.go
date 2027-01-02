// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/store"
)

// scopedConfigOnDemand implements macro.OnDemandLookup and macro.GroupLookup
// strictly limited to the caller's contact visibility scope so cross-host
// on-demand macros cannot leak out-of-scope objects.
type scopedConfigOnDemand struct {
	objs  *parsedConfigObjects
	scope *catalog.Scope
}

func (l scopedConfigOnDemand) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	if l.objs == nil || (l.scope != nil && !l.scope.AllowsHost(name)) {
		return nil, nil
	}
	return l.objs.hostByName(name), nil
}

func (l scopedConfigOnDemand) LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus) {
	if l.objs == nil || (l.scope != nil && !l.scope.AllowsService(host, desc)) {
		return nil, nil
	}
	return l.objs.serviceByKey(domain.ServiceKey{HostName: host, Description: desc}), nil
}

func (l scopedConfigOnDemand) LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus) {
	if l.objs == nil || name == "" {
		return nil, nil
	}
	l.objs.ensureLookupIndex()
	hg := l.objs.hostGroupsByName[name]
	if hg == nil {
		return nil, nil
	}
	if l.scope == nil || l.scope.Unrestricted() {
		return hg, nil
	}
	members := make([]string, 0, len(hg.Members))
	for _, m := range hg.Members {
		if l.scope.AllowsHost(m) {
			members = append(members, m)
		}
	}
	if len(members) == 0 {
		return nil, nil
	}
	cp := *hg
	cp.Members = members
	return &cp, nil
}

func (l scopedConfigOnDemand) LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus) {
	if l.objs == nil || name == "" {
		return nil, nil
	}
	l.objs.ensureLookupIndex()
	sg := l.objs.svcGroupsByName[name]
	if sg == nil {
		return nil, nil
	}
	if l.scope == nil || l.scope.Unrestricted() {
		return sg, nil
	}
	members := make([]domain.ServiceKey, 0, len(sg.Members))
	for _, m := range sg.Members {
		if l.scope.AllowsService(m.HostName, m.Description) {
			members = append(members, m)
		}
	}
	if len(members) == 0 {
		return nil, nil
	}
	cp := *sg
	cp.Members = members
	return &cp, nil
}

func (s *Server) effectiveCheckTestPolicy() netguard.Policy {
	p := s.checkTestPolicy
	if p.AllowLoopback || p.AllowPrivate || p.AllowLinkLocal ||
		len(p.AllowedCIDRs) > 0 || len(p.DeniedCIDRs) > 0 ||
		len(p.AllowedSchemes) > 0 || p.RequireHTTPS || p.DialTimeout > 0 {
		return p
	}
	return s.effectiveDiscoveryPolicy()
}

func (s *Server) checkTestRunner() *plugins.HybridRunner {
	if s.checkRunner != nil {
		return s.checkRunner
	}
	return plugins.NewHybridRunner(
		plugins.WithAllowExternal(false),
		plugins.WithNetPolicy(s.effectiveCheckTestPolicy()),
	)
}

func (s *Server) loadCheckDiagTarget(
	ctx context.Context,
	hostName, serviceDesc, commandOverride string,
	scope *catalog.Scope,
	isAdmin bool,
) (checkDiagPlan, domain.ObjectType, int, string, string) {
	objType := domain.ObjectHost
	if serviceDesc != "" {
		objType = domain.ObjectService
	}

	var objs *parsedConfigObjects
	if s.config != nil {
		snap, err := s.getConfigSnapshot(ctx)
		if err != nil {
			s.logger.Warn("check diag: get config snapshot failed", "request_id", RequestIDFromContext(ctx), "err", err)
			return checkDiagPlan{}, objType, http.StatusBadGateway, "upstream_unavailable", "upstream cluster daemon unavailable"
		}
		if snap != nil {
			parsed, pErr := snap.parsedObjects()
			if pErr != nil {
				s.logger.Error("check diag: parse config objects failed", "request_id", RequestIDFromContext(ctx), "err", pErr)
				return checkDiagPlan{}, objType, http.StatusInternalServerError, "internal_error", "internal server error"
			}
			objs = parsed
		}
	}

	var (
		hostCfg    *domain.Host
		svcCfg     *domain.Service
		hostStatus *domain.HostStatus
		svcStatus  *domain.ServiceStatus
	)
	if objs != nil {
		objs.ensureLookupIndex()
		hostCfg = objs.hostByName(hostName)
		if serviceDesc != "" {
			svcCfg = objs.serviceByKey(domain.ServiceKey{HostName: hostName, Description: serviceDesc})
		}
	}
	if s.stateStore != nil {
		hs, err := s.stateStore.GetHost(ctx, hostName)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.logger.Error("check diag: get host status failed", "request_id", RequestIDFromContext(ctx), "err", err)
			return checkDiagPlan{}, objType, http.StatusInternalServerError, "internal_error", "internal server error"
		}
		hostStatus = hs
		if serviceDesc != "" {
			ss, sErr := s.stateStore.GetService(ctx, hostName, serviceDesc)
			if sErr != nil && !errors.Is(sErr, store.ErrNotFound) {
				s.logger.Error("check diag: get service status failed", "request_id", RequestIDFromContext(ctx), "err", sErr)
				return checkDiagPlan{}, objType, http.StatusInternalServerError, "internal_error", "internal server error"
			}
			svcStatus = ss
		}
	}

	if hostCfg == nil && hostStatus == nil {
		return checkDiagPlan{}, objType, http.StatusNotFound, "not_found", "host not found"
	}
	if serviceDesc != "" && svcCfg == nil && svcStatus == nil {
		return checkDiagPlan{}, objType, http.StatusNotFound, "not_found", "service not found"
	}

	in := checkDiagInput{
		Host:            hostCfg,
		HostStatus:      hostStatus,
		Service:         svcCfg,
		ServiceStatus:   svcStatus,
		CommandOverride: commandOverride,
		Now:             s.nowTime().UTC(),
		IsAdmin:         isAdmin,
		HasBuiltin:      s.checkTestRunner().HasBuiltin,
	}
	if objs != nil {
		in.Commands = objs.commandPtrsByName
		in.CheckMods = objs.checkModsByName
		in.MacroMods = objs.macroModsByName
		in.TimePeriods = objs.tpEval
		in.GlobalSettings = &objs.Settings
		in.UserMacros = objs.UserMacros
		in.OnDemand = scopedConfigOnDemand{objs: objs, scope: scope}
	}

	plan, err := buildCheckDiagPlan(in)
	if err != nil {
		switch {
		case errors.Is(err, errCheckUnknownCommand):
			return checkDiagPlan{}, objType, http.StatusBadRequest, "unknown_command", err.Error()
		case errors.Is(err, errCheckInvalidCmdLine):
			return checkDiagPlan{}, objType, http.StatusBadRequest, "invalid_command_line", "invalid check command line syntax"
		default:
			return checkDiagPlan{}, objType, http.StatusBadRequest, "invalid_input", "invalid check diagnostics request"
		}
	}
	return plan, objType, 0, "", ""
}

// handleCheckInspect resolves the effective check command, macro provenance table,
// and redacted argv for an in-scope host or service without mutating any state.
func (s *Server) handleCheckInspect(w http.ResponseWriter, r *http.Request) {
	if s.config == nil && s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "config broker and state store are not initialized")
		return
	}
	var req CheckInspectRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.HostName = strings.TrimSpace(req.HostName)
	req.ServiceDesc = strings.TrimSpace(req.ServiceDesc)
	req.CommandOverride = strings.TrimSpace(req.CommandOverride)
	if errMsg := validateCheckTargetInput(req.HostName, req.ServiceDesc, req.CommandOverride); errMsg != "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", errMsg)
		return
	}

	// Enforce contact scope BEFORE any existence check (zero existence oracle).
	scope := scopeOf(r)
	if req.ServiceDesc != "" {
		if !scope.AllowsService(req.HostName, req.ServiceDesc) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "service is outside your contact scope")
			return
		}
	} else if !scope.AllowsHost(req.HostName) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "host is outside your contact scope")
		return
	}

	claims := currentClaims(r)
	isAdmin := isAdminRole(currentRole(r))
	if req.CommandOverride != "" && !s.userCanManageConfig(r.Context(), claims) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "command_override requires admin or delegated config editor permissions")
		return
	}

	plan, _, status, code, detail := s.loadCheckDiagTarget(
		r.Context(), req.HostName, req.ServiceDesc, req.CommandOverride, scope, isAdmin,
	)
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	writeJSON(w, http.StatusOK, plan.Inspect)
}

// handleCheckTest runs an admin-only, 100% non-mutating one-shot built-in probe
// with bounded concurrency, <=15s hard timeout, netguard SSRF protection, and
// secret-redacted output and audit logging.
func (s *Server) handleCheckTest(w http.ResponseWriter, r *http.Request) {
	if s.config == nil && s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "config broker and state store are not initialized")
		return
	}
	var req CheckTestRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.HostName = strings.TrimSpace(req.HostName)
	req.ServiceDesc = strings.TrimSpace(req.ServiceDesc)
	req.CommandOverride = strings.TrimSpace(req.CommandOverride)
	if errMsg := validateCheckTargetInput(req.HostName, req.ServiceDesc, req.CommandOverride); errMsg != "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", errMsg)
		return
	}
	if req.TimeoutSec < 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "timeout_sec must be >= 0")
		return
	}

	plan, objType, status, code, detail := s.loadCheckDiagTarget(
		r.Context(), req.HostName, req.ServiceDesc, req.CommandOverride, catalog.Everything(), true,
	)
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	if plan.Inspect.CommandName == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "no_check_command", "target has no check_command configured and no command_override was provided")
		return
	}
	if plan.Inspect.CommandName == "bp_rule" {
		writeProblemReq(w, r, http.StatusBadRequest, "bp_rule_not_testable", "business process rule targets are evaluated by the BP rule engine rather than executed as a check plugin")
		return
	}
	if !plan.Inspect.CanTestBuiltin || len(plan.ExecArgv) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "external_plugin_forbidden", "only built-in builtin://check_* plugins may be executed via this endpoint")
		return
	}

	// Enforce bounded concurrency so live check tests cannot exhaust sockets or CPU.
	if s.checkTestSem != nil {
		select {
		case s.checkTestSem <- struct{}{}:
			defer func() { <-s.checkTestSem }()
		default:
			w.Header().Set("Retry-After", "5")
			writeProblemReq(w, r, http.StatusTooManyRequests, "check_test_busy", "maximum concurrent check tests already running")
			return
		}
	}

	timeout := clampCheckTestTimeout(req.TimeoutSec, plan.CheckTimeout)
	probeCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// Execute strictly via built-in pure-Go HybridRunner (AllowExternal: false) — ZERO state writes.
	res := s.checkTestRunner().ExecuteArgs(probeCtx, plan.ExecArgv, timeout)
	resp := buildCheckTestResponse(plan, objType, res)

	// Record concise secret-free audit log entry.
	actor := currentActor(r)
	target := targetLabel(objType, req.HostName, req.ServiceDesc)
	s.audit(r.Context(), actor, "TEST_CHECK", target, mustJSON(map[string]any{
		"command_name":      resp.CommandName,
		"builtin_plugin":    resp.BuiltinPlugin,
		"exit_code":         resp.ExitCode,
		"state":             resp.State,
		"blocked_by_policy": resp.BlockedByPolicy,
		"duration_ms":       resp.DurationMs,
	}))

	writeJSON(w, http.StatusOK, resp)
}
