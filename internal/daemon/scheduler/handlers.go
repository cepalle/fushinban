// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/satellite"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	maxCheckResultsBodyBytes int64 = 16 << 20
	maxRPCLongPollWait             = 5 * time.Second
)

// Handler returns the authenticated HTTP RPC handler for this Scheduler, including
// unauthenticated /healthz and /readyz probes (returning 200 OK for healthy active and
// standby spare Schedulers alike).
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}
	pollerOnly := []string{string(domain.RolePoller)}
	reactionnerOnly := []string{string(domain.RoleReactionner)}
	brokerOnly := []string{string(domain.RoleBroker)}
	cmdRoles := []string{string(domain.RoleBroker), string(domain.RoleReceiver), string(domain.RoleArbiter)}

	rpc.RegisterHealthEndpoints(mux, nil)
	mux.Handle("GET /rpc/ping", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions)(http.HandlerFunc(d.handlePing)))
	mux.Handle("GET /metrics", rpc.MetricsHandler(d.opts.Token, d.opts.AuthOptions, d.Info))
	mux.Handle("POST /rpc/config", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, arbiterOnly...)(http.HandlerFunc(d.handlePushConfig)))
	mux.Handle("POST /rpc/checks/lease", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, pollerOnly...)(http.HandlerFunc(d.handleLeaseChecks)))
	mux.Handle("POST /rpc/checks/results", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, pollerOnly...)(http.HandlerFunc(d.handleSubmitResults)))
	mux.Handle("POST /rpc/actions/lease", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, reactionnerOnly...)(http.HandlerFunc(d.handleLeaseActions)))
	mux.Handle("POST /rpc/actions/results", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, reactionnerOnly...)(http.HandlerFunc(d.handleSubmitActionResults)))
	mux.Handle("GET /rpc/broks", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, brokerOnly...)(http.HandlerFunc(d.handleFetchBroks)))
	mux.Handle("POST /rpc/command", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, cmdRoles...)(http.HandlerFunc(d.handleCommand)))
	mux.Handle("POST /rpc/passive", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, cmdRoles...)(http.HandlerFunc(d.handlePassive)))
	return rpc.RequestIDMiddleware(mux)
}

func (d *Daemon) rejectIfInactive(w http.ResponseWriter) bool {
	if d.activeAtomic.Load() {
		return false
	}
	rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": ErrInactive.Error()})
	return true
}

func (d *Daemon) rejectIfStaleRequestEpoch(w http.ResponseWriter, leaderEpoch, schedEpoch int64) bool {
	if cur := d.leaderEpoch.Load(); leaderEpoch < cur || (cur > 0 && leaderEpoch <= 0) {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": ErrStaleEpoch.Error()})
		return true
	}
	if cur := d.schedulerEpoch.Load(); schedEpoch < cur || (cur > 0 && schedEpoch <= 0) {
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
	curLeader := d.leaderEpoch.Load()
	rawEpoch := strings.TrimSpace(r.URL.Query().Get("leader_epoch"))
	if rawEpoch == "" {
		return curLeader == 0
	}
	epoch, err := strconv.ParseInt(rawEpoch, 10, 64)
	if err != nil || epoch < curLeader || (curLeader > 0 && epoch <= 0) {
		return false
	}
	return true
}

type discardResponseWriter struct{}

func (discardResponseWriter) Header() http.Header         { return http.Header{} }
func (discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponseWriter) WriteHeader(int)             {}

func effectiveLongPollWait(r *http.Request, waitMs int) time.Duration {
	if d := rpc.ParseWaitParam(r, maxRPCLongPollWait); d > 0 {
		return d
	}
	if waitMs <= 0 {
		return 0
	}
	d := time.Duration(waitMs) * time.Millisecond
	if d > maxRPCLongPollWait {
		return maxRPCLongPollWait
	}
	return d
}

func (d *Daemon) handlePing(w http.ResponseWriter, r *http.Request) {
	// Only a verified Arbiter carrying leader_epoch >= current may refresh the watchdog contact.
	if d.isVerifiedArbiterPing(r) {
		d.touchArbiterContact()
	}
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		NeedsConfig:    d.needsConfig.Load(),
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		BootID:         d.bootID,
		Draining:       d.draining.Load(),
		LeaderEpoch:    max(d.leaderEpoch.Load(), d.recordedLeaderEpoch.Load()),
		SchedulerEpoch: max(d.schedulerEpoch.Load(), d.recordedSchedulerEpoch.Load()),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := d.applyConfig(r.Context(), req); err != nil {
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
	checks := d.LeaseChecksForRealmAndTags(req.PollerName, req.Realm, req.Tags, req.Max)
	if wait := effectiveLongPollWait(r, req.WaitMs); len(checks) == 0 && wait > 0 && d.activeAtomic.Load() {
		reqRK := normalizeRealmKey(req.Realm)
		d.mu.Lock()
		ch := d.checkWakeCh
		if ch == nil {
			ch = make(chan struct{})
			d.checkWakeCh = ch
		}
		nextDue, hasDue := d.nextDueTimeLocked(reqRK)
		now := d.clk.Now()
		d.mu.Unlock()

		sleepFor := wait
		if hasDue {
			if delta := nextDue.Sub(now); delta <= 0 {
				sleepFor = 0
			} else if delta < sleepFor {
				sleepFor = delta
			}
		}
		if sleepFor > 0 {
			timer := time.NewTimer(sleepFor)
			select {
			case <-ch:
			case <-timer.C:
			case <-r.Context().Done():
			}
			timer.Stop()
		}
		if r.Context().Err() == nil && d.activeAtomic.Load() {
			checks = d.LeaseChecksForRealmAndTags(req.PollerName, req.Realm, req.Tags, req.Max)
		}
	}
	rpc.WriteJSONForRequest(w, r, http.StatusOK, rpc.LeaseChecksResponse{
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, maxCheckResultsBodyBytes); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	if d.rejectIfStaleRequestEpoch(w, req.LeaderEpoch, req.SchedulerEpoch) {
		return
	}
	d.SubmitResults(req.Results)
	rpc.WriteOK(w)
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
	actions := d.leaseActions(r.Context(), req)
	if wait := effectiveLongPollWait(r, req.WaitMs); len(actions) == 0 && wait > 0 && d.activeAtomic.Load() {
		d.mu.Lock()
		ch := d.actionWakeCh
		if ch == nil {
			ch = make(chan struct{})
			d.actionWakeCh = ch
		}
		nextDue, hasDue := d.alerts.nextDelayedDue(req.Realm)
		now := d.clk.Now()
		d.mu.Unlock()

		sleepFor := wait
		if hasDue {
			if delta := nextDue.Sub(now); delta <= 0 {
				sleepFor = 0
			} else if delta < sleepFor {
				sleepFor = delta
			}
		}
		if sleepFor > 0 {
			timer := time.NewTimer(sleepFor)
			select {
			case <-ch:
			case <-timer.C:
			case <-r.Context().Done():
			}
			timer.Stop()
		}
		if r.Context().Err() == nil && d.activeAtomic.Load() {
			actions = d.leaseActions(r.Context(), req)
		}
	}
	rpc.WriteJSON(w, http.StatusOK, rpc.LeaseActionsResponse{
		Actions:        actions,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

// handleSubmitActionResults accepts reports whatever the state or the epoch of this Scheduler:
// they are matched to the alerts it handed over, and nobody else could make use of them.
func (d *Daemon) handleSubmitActionResults(w http.ResponseWriter, r *http.Request) {
	var req rpc.SubmitActionResultsRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		v, err := strconv.ParseUint(rawAfter, 10, 64)
		if err != nil {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid after query parameter"})
			return
		}
		after = v
	}
	var limit int
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 0 {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit query parameter"})
			return
		}
		limit = v
	}
	wait := rpc.ParseWaitParam(r, maxRPCLongPollWait)

	var resp rpc.BrokBatchResponse
	if after == 0 && r.URL.Query().Get("cold_start") == "1" {
		resp = d.FetchBroksColdStart(limit)
	} else {
		// Subscribe to wake channel before checking so no brok commit can race with wait.
		var wakeCh <-chan struct{}
		if wait > 0 && after > 0 {
			wakeCh = d.brokWaitChan()
		}
		resp = d.FetchBroks(after, limit)
		if wait > 0 && after > 0 && len(resp.Broks) == 0 && !resp.Reset && !resp.Draining && (d.activeAtomic.Load() || d.draining.Load()) {
			timer := time.NewTimer(wait)
			select {
			case <-wakeCh:
			case <-timer.C:
			case <-r.Context().Done():
			}
			timer.Stop()
			if r.Context().Err() == nil && (d.activeAtomic.Load() || d.draining.Load()) {
				resp = d.FetchBroks(after, limit)
			}
		}
	}
	if !strings.Contains(r.Header.Get(rpc.CapabilitiesHeader), rpc.CapabilityOutputSidecar) {
		resp = d.materializeBrokBatchForLegacyBroker(r.Context(), resp)
	}
	rpc.WriteJSONForRequest(w, r, http.StatusOK, resp)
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
		case errors.Is(err, ErrNotFound):
			status = http.StatusNotFound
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
	if req.ExitCode < 0 || req.ExitCode > 3 {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "exit_code must be between 0 and 3"})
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
		LongOutput:  req.LongOutput,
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
		case errors.Is(err, ErrNotFound):
			status = http.StatusNotFound
		}
		rpc.WriteJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
