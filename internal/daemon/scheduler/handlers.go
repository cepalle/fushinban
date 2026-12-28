// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// Handler returns the authenticated HTTP RPC handler for this Scheduler.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("POST /rpc/config", d.handlePushConfig)
	mux.HandleFunc("POST /rpc/checks/lease", d.handleLeaseChecks)
	mux.HandleFunc("POST /rpc/checks/results", d.handleSubmitResults)
	mux.HandleFunc("POST /rpc/actions/lease", d.handleLeaseActions)
	mux.HandleFunc("POST /rpc/actions/results", d.handleSubmitActionResults)
	mux.HandleFunc("GET /rpc/broks", d.handleFetchBroks)
	mux.HandleFunc("POST /rpc/command", d.handleCommand)
	mux.HandleFunc("POST /rpc/passive", d.handlePassive)
	return rpc.AuthMiddleware(d.opts.Token, mux)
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

func (d *Daemon) handlePing(w http.ResponseWriter, r *http.Request) {
	// Refresh Arbiter heartbeat contact when pinged by Arbiter (or untagged caller).
	if role := strings.TrimSpace(r.Header.Get(rpc.RoleHeader)); role == "" || strings.EqualFold(role, string(domain.RoleArbiter)) {
		d.touchArbiterContact()
	}
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
	if d.rejectIfInactive(w) {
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.DefaultMaxRPCBodyBytes); err != nil {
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
