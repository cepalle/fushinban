// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// Handler returns the authenticated HTTP RPC handler for this Scheduler.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}
	pollerOnly := []string{string(domain.RolePoller)}
	reactionnerOnly := []string{string(domain.RoleReactionner)}
	brokerOnly := []string{string(domain.RoleBroker)}
	cmdRoles := []string{string(domain.RoleBroker), string(domain.RoleReceiver), string(domain.RoleArbiter)}

	mux.Handle("GET /rpc/ping", d.wrapAuth(http.HandlerFunc(d.handlePing)))
	mux.Handle("POST /rpc/config", d.wrapAuth(http.HandlerFunc(d.handlePushConfig), arbiterOnly...))
	mux.Handle("POST /rpc/checks/lease", d.wrapAuth(http.HandlerFunc(d.handleLeaseChecks), pollerOnly...))
	mux.Handle("POST /rpc/checks/results", d.wrapAuth(http.HandlerFunc(d.handleSubmitResults), pollerOnly...))
	mux.Handle("POST /rpc/actions/lease", d.wrapAuth(http.HandlerFunc(d.handleLeaseActions), reactionnerOnly...))
	mux.Handle("POST /rpc/actions/results", d.wrapAuth(http.HandlerFunc(d.handleSubmitActionResults), reactionnerOnly...))
	mux.Handle("GET /rpc/broks", d.wrapAuth(http.HandlerFunc(d.handleFetchBroks), brokerOnly...))
	mux.Handle("POST /rpc/command", d.wrapAuth(http.HandlerFunc(d.handleCommand), cmdRoles...))
	mux.Handle("POST /rpc/passive", d.wrapAuth(http.HandlerFunc(d.handlePassive), cmdRoles...))
	return rpc.RequestIDMiddleware(mux)
}

func envAllowInsecureRPC() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("SHINKEN_ALLOW_INSECURE_RPC")))
	return v == "1" || v == "true" || v == "yes"
}

func (d *Daemon) wrapAuth(next http.Handler, allowedRoles ...string) http.Handler {
	opts := d.opts.AuthOptions
	if d.opts.Token == "" && len(opts.RoleTokens) == 0 && !opts.RequireMTLS && !opts.AllowInsecure && !opts.AllowLoopback {
		opts.AllowLoopback = true
		if envAllowInsecureRPC() {
			opts.AllowInsecure = true
		}
	}

	enforceRoles := len(allowedRoles) > 0 && (len(opts.RoleTokens) > 0 || opts.RequireMTLS || len(opts.AllowedRoles) > 0)
	if enforceRoles {
		opts.AllowedRoles = allowedRoles
		return rpc.AuthMiddlewareWithOptions(d.opts.Token, opts, next)
	}

	inner := next
	if len(allowedRoles) > 0 {
		roleGuard := rpc.RoleAuthMiddleware(allowedRoles...)(next)
		inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimSpace(r.Header.Get(rpc.RoleHeader)) != "" || (r.TLS != nil && len(r.TLS.VerifiedChains) > 0) {
				roleGuard.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return rpc.AuthMiddlewareWithOptions(d.opts.Token, opts, inner)
}

func (d *Daemon) rejectIfInactive(w http.ResponseWriter) bool {
	if d.activeAtomic.Load() {
		return false
	}
	rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": ErrInactive.Error()})
	return true
}

func (d *Daemon) rejectIfStaleRequestEpoch(w http.ResponseWriter, leaderEpoch, schedEpoch int64) bool {
	if leaderEpoch > 0 && leaderEpoch < d.leaderEpoch.Load() {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": ErrStaleEpoch.Error()})
		return true
	}
	if schedEpoch > 0 && schedEpoch < d.schedulerEpoch.Load() {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": ErrStaleEpoch.Error()})
		return true
	}
	return false
}

var arbiterRoleCheck = rpc.RoleAuthMiddleware(string(domain.RoleArbiter))

func (d *Daemon) isVerifiedArbiterPing(r *http.Request) bool {
	isArbiter := false
	arbiterRoleCheck(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		isArbiter = true
	})).ServeHTTP(discardResponseWriter{}, r)
	if !isArbiter {
		return false
	}
	if rawEpoch := strings.TrimSpace(r.URL.Query().Get("leader_epoch")); rawEpoch != "" {
		epoch, err := strconv.ParseInt(rawEpoch, 10, 64)
		if err != nil || epoch < d.leaderEpoch.Load() {
			return false
		}
	}
	return true
}

type discardResponseWriter struct{}

func (discardResponseWriter) Header() http.Header         { return http.Header{} }
func (discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponseWriter) WriteHeader(int)             {}

func (d *Daemon) handlePing(w http.ResponseWriter, r *http.Request) {
	// Only a verified Arbiter carrying leader_epoch >= current may refresh the watchdog contact.
	if d.isVerifiedArbiterPing(r) {
		d.touchArbiterContact()
	}
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		BootID:         d.bootID,
		Draining:       d.draining.Load(),
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := d.ApplyConfig(req); err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrStaleEpoch):
			status = http.StatusConflict
		case errors.Is(err, ErrHydrationFailed):
			status = http.StatusServiceUnavailable
		}
		rpc.WriteJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"leader_epoch":    d.leaderEpoch.Load(),
		"scheduler_epoch": d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handleLeaseChecks(w http.ResponseWriter, r *http.Request) {
	if d.rejectIfInactive(w) {
		return
	}
	var req rpc.LeaseChecksRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	checks := d.LeaseChecksForRealm(req.PollerName, req.Realm, req.Max)
	rpc.WriteJSON(w, http.StatusOK, rpc.LeaseChecksResponse{
		Checks:         checks,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handleSubmitResults(w http.ResponseWriter, r *http.Request) {
	if d.rejectIfInactive(w) {
		return
	}
	var req rpc.SubmitResultsRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	d.SubmitResults(req.Results)
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleLeaseActions(w http.ResponseWriter, r *http.Request) {
	if d.rejectIfInactive(w) {
		return
	}
	var req rpc.LeaseActionsRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	actions := d.LeaseActionsForRealm(req.ReactionnerName, req.Realm, req.Max)
	rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{
		Actions:        actions,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handleSubmitActionResults(w http.ResponseWriter, r *http.Request) {
	if d.rejectIfInactive(w) {
		return
	}
	var req rpc.SubmitActionResultsRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	d.SubmitActionResults(req.Results)
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleFetchBroks(w http.ResponseWriter, r *http.Request) {
	// Keep GET /rpc/broks serving remaining buffered broks throughout Phase 1 Drain.
	if !d.activeAtomic.Load() && !d.draining.Load() {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": ErrInactive.Error()})
		return
	}
	var after uint64
	if rawAfter := strings.TrimSpace(r.URL.Query().Get("after")); rawAfter != "" {
		if v, err := strconv.ParseUint(rawAfter, 10, 64); err == nil {
			after = v
		}
	}
	var limit int
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		if v, err := strconv.Atoi(rawLimit); err == nil {
			limit = v
		}
	}
	rpc.WriteJSON(w, http.StatusOK, d.FetchBroks(after, limit))
}

func (d *Daemon) handleCommand(w http.ResponseWriter, r *http.Request) {
	if d.rejectIfInactive(w) {
		return
	}
	var req rpc.CommandRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	if err := d.ExecuteCommand(req.ExternalCommand); err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ErrInactive):
			status = http.StatusServiceUnavailable
		case errors.Is(err, ErrHostNotOwned):
			status = http.StatusMisdirectedRequest
		}
		rpc.WriteJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handlePassive(w http.ResponseWriter, r *http.Request) {
	if d.rejectIfInactive(w) {
		return
	}
	var req rpc.PassiveCheckRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	objType := domain.ObjectHost
	if req.ServiceDesc != "" {
		objType = domain.ObjectService
	}
	err := d.ExecuteCommand(domain.ExternalCommand{
		Kind:        domain.CmdPassiveCheckResult,
		ObjectType:  objType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
		Author:      req.Author,
		ExitCode:    req.ExitCode,
		Output:      req.Output,
		PerfdataRaw: req.PerfdataRaw,
		Timestamp:   d.clk.Now(),
	})
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ErrInactive):
			status = http.StatusServiceUnavailable
		case errors.Is(err, ErrHostNotOwned):
			status = http.StatusMisdirectedRequest
		}
		rpc.WriteJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
