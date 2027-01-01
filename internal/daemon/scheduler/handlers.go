// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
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

func (d *Daemon) checkWaitChan() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.checkWakeCh
}

func (d *Daemon) actionWaitChan() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.actionWakeCh
}

// longPoll returns what lease gives. When that is nothing, it waits for as long as the request
// allows until wakeCh is closed or until nextDueLocked, then tries once more.
func longPoll[T any](d *Daemon, r *http.Request, waitMs int, wakeCh func() <-chan struct{}, lease func() []T, nextDueLocked func(now time.Time) (time.Time, bool)) []T {
	wait := effectiveLongPollWait(r, waitMs)
	if wait <= 0 {
		return lease()
	}
	wake := wakeCh() // before leasing, to miss nothing
	items := lease()
	if len(items) > 0 || !d.activeAtomic.Load() {
		return items
	}
	d.mu.Lock()
	now := d.clk.Now()
	if due, ok := nextDueLocked(now); ok {
		wait = min(wait, due.Sub(now))
	}
	d.mu.Unlock()
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-wake:
		case <-timer.C:
		case <-r.Context().Done():
		}
	}
	if r.Context().Err() != nil || !d.activeAtomic.Load() {
		return items
	}
	return lease()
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
	if err := rpc.DecodeConfig(w, r, &req); err != nil {
		satellite.WriteDecodeError(w, err)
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
	checks := longPoll(d, r, req.WaitMs, d.checkWaitChan, func() []domain.CheckRequest {
		return d.LeaseChecksForRealmAndTags(req.PollerName, req.Realm, req.Tags, req.Max)
	}, func(time.Time) (time.Time, bool) {
		return d.nextCheckDueLocked(normalizeRealmKey(req.Realm), req.Tags)
	})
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
	if req.Replayed {
		d.SubmitReplayedResults(req.Results)
	} else {
		d.SubmitResults(req.Results)
	}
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
	ctx := r.Context()
	actions := longPoll(d, r, req.WaitMs, d.actionWaitChan, func() []domain.NotificationRequest {
		return d.leaseActions(ctx, req)
	}, func(now time.Time) (time.Time, bool) {
		if !d.mayAlertLocked(now) {
			return time.Time{}, false
		}
		return d.alerts.nextDelayedDue(normalizeRealmKey(req.Realm), req.Tags)
	})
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

	var res httpBrokFetchResult
	if after == 0 && r.URL.Query().Get("cold_start") == "1" {
		res = d.fetchBroksInternal(0, limit, true)
	} else {
		// Subscribe to wake channel before checking so no brok commit can race with wait.
		var wakeCh <-chan struct{}
		if wait > 0 && after > 0 {
			wakeCh = d.brokWaitChan()
		}
		res = d.fetchBroksInternal(after, limit, false)
		if wait > 0 && after > 0 && !res.hasInitSync && len(res.batch.Broks) == 0 && !res.batch.Reset && !res.batch.Draining && (d.activeAtomic.Load() || d.draining.Load()) {
			timer := time.NewTimer(wait)
			select {
			case <-wakeCh:
			case <-timer.C:
			case <-r.Context().Done():
			}
			timer.Stop()
			if r.Context().Err() == nil && (d.activeAtomic.Load() || d.draining.Load()) {
				res = d.fetchBroksInternal(after, limit, false)
			}
		}
	}
	legacyBroker := !strings.Contains(r.Header.Get(rpc.CapabilitiesHeader), rpc.CapabilityOutputSidecar)
	if res.hasInitSync {
		if legacyBroker {
			d.materializeInitialSyncPayloadForLegacyBroker(r.Context(), res.initSync.payload)
			if len(res.earlyBroks) > 0 {
				res.earlyBroks = d.materializeBrokBatchForLegacyBroker(r.Context(), rpc.BrokBatchResponse{Broks: res.earlyBroks}).Broks
			}
		}
		rpc.StreamJSON(w, r, d.buildStreamedInitialSyncResponse(res.earlyBroks, res.initSync))
		return
	}
	resp := res.batch
	if legacyBroker {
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
	writeCommandOutcome(w, d.ExecuteCommand(req.ExternalCommand))
}

func writeCommandOutcome(w http.ResponseWriter, err error) {
	if err == nil {
		rpc.WriteOK(w)
		return
	}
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
	writeCommandOutcome(w, d.ExecuteCommand(domain.ExternalCommand{
		Kind:        domain.CmdPassiveCheckResult,
		ObjectType:  objType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
		Author:      req.Author,
		ExitCode:    req.ExitCode,
		Output:      req.Output,
		LongOutput:  req.LongOutput,
		PerfdataRaw: req.PerfdataRaw,
		TimedOut:    req.TimedOut,
		Timestamp:   d.clk.Now(),
	}))
}
