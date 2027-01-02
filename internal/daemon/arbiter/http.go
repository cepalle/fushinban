// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	rpc.RegisterHealthEndpoints(mux, nil)
	arbiterOrBroker := []string{string(domain.RoleArbiter), string(domain.RoleBroker)}
	anyAuth := rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions)
	roleAuth := rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, arbiterOrBroker...)

	mux.Handle("GET /rpc/ping", anyAuth(http.HandlerFunc(d.handlePing)))
	mux.Handle("GET /metrics", rpc.MetricsHandler(d.opts.Token, d.opts.AuthOptions, d.Info))
	mux.Handle("GET /rpc/topology", roleAuth(http.HandlerFunc(d.handleTopology)))
	mux.Handle("POST /rpc/daemons/{name}/resync", roleAuth(http.HandlerFunc(d.handleResyncDaemon)))
	mux.Handle("POST /rpc/reload", roleAuth(http.HandlerFunc(d.handleReload)))
	mux.Handle("POST /rpc/command", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions,
		append(arbiterOrBroker, string(domain.RoleReceiver))...)(http.HandlerFunc(d.handleCommand)))
	mux.Handle("GET /rpc/impact-graph", roleAuth(http.HandlerFunc(d.handleImpactGraph)))
	mux.Handle("GET /rpc/config-objects", roleAuth(http.HandlerFunc(d.handleConfigObjects)))
	mux.Handle("GET /rpc/discovery-rules", roleAuth(http.HandlerFunc(d.handleDiscoveryRules)))
	mux.Handle("GET /rpc/files", roleAuth(http.HandlerFunc(d.handleGetFiles)))
	mux.Handle("PUT /rpc/files", roleAuth(http.HandlerFunc(d.handlePutFile)))
	mux.Handle("POST /rpc/files", roleAuth(http.HandlerFunc(d.handleChangeFiles)))
	mux.Handle("DELETE /rpc/files", roleAuth(http.HandlerFunc(d.handleDeleteFile)))
	passiveRoles := []string{string(domain.RolePoller), string(domain.RoleReactionner)}
	mux.Handle("POST /rpc/satellite/checkin", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, passiveRoles...)(http.HandlerFunc(d.handleSatelliteCheckin)))
	return rpc.RequestIDMiddleware(mux)
}

// handleSatelliteCheckin accepts outbound heartbeats from passive DMZ Pollers
// and Reactionners and replies with their active role and active Scheduler peer
// directory so the center never initiates inbound connections toward a DMZ.
func (d *Daemon) handleSatelliteCheckin(w http.ResponseWriter, r *http.Request) {
	var req rpc.SatelliteCheckinRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	name := strings.TrimSpace(req.Info.Name)
	if name == "" {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "satellite name is required"})
		return
	}
	now := d.clk.Now()
	urls := d.peerURLConfig()
	hbLeaseTTL := d.heartbeatLeaseTTL()

	d.mu.Lock()
	if !d.active {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "arbiter is in standby"})
		return
	}
	sat, ok := d.satellites[name]
	if !ok {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "satellite not registered in arbiter configuration"})
		return
	}
	dec := applySatelliteCheckin(*sat, req, now)
	if dec.errMsg != "" {
		d.mu.Unlock()
		rpc.WriteJSON(w, dec.httpStatus, map[string]string{"error": dec.errMsg})
		return
	}
	*sat = dec.state

	satActive := sat.active
	satModules := cloneModuleNames(sat.cfg.Modules)
	selfActive := d.active
	leaderEpoch := d.leaderEpoch.Load()
	schedEpoch := d.schedulerEpoch.Load()
	cfgHash := ""
	if d.cfg != nil {
		cfgHash = d.cfg.Hash
	}

	var (
		peers           rpc.PeerDirectory
		haveCachedPeers bool
		arbsSnap        map[string]satState
		satsSnap        map[string]satState
		hostedRealms    map[string][]string
	)
	if d.peerCache.valid &&
		d.peerCache.cfg == d.cfg &&
		d.peerCache.cfgHash == cfgHash &&
		d.peerCache.leaderEpoch == leaderEpoch &&
		d.peerCache.schedEpoch == schedEpoch &&
		d.peerCache.arbiterActive == selfActive {
		peers = d.peerCache.satellitePeers
		haveCachedPeers = true
	} else {
		arbsSnap = snapshotSatStates(d.arbiters)
		satsSnap = snapshotSatStates(d.satellites)
		hostedRealms = d.placement.hostedRealms
	}
	d.mu.Unlock()

	if dec.event.kind != satPingEventNone {
		d.logPingEvents([]satPingEvent{dec.event})
	}

	if !haveCachedPeers {
		peers = buildPeerDirectory(peerDirInput{
			selfName:       d.opts.Name,
			selfAddress:    d.opts.Address,
			selfPort:       d.opts.Port,
			selfSpare:      d.opts.Spare,
			selfActive:     selfActive,
			urls:           urls,
			arbiters:       arbsSnap,
			satellites:     satsSnap,
			hostedRealms:   hostedRealms,
			leaderEpoch:    leaderEpoch,
			schedulerEpoch: schedEpoch,
		})
	}
	pushCfg := rpc.PushConfigRequest{
		ConfigHash:        cfgHash,
		Active:            satActive,
		Modules:           satModules,
		Peers:             peers,
		HeartbeatLeaseTTL: hbLeaseTTL,
		LeaderEpoch:       leaderEpoch,
		SchedulerEpoch:    schedEpoch,
	}

	rpc.WriteJSON(w, http.StatusOK, rpc.SatelliteCheckinResponse{
		Active: satActive,
		Config: &pushCfg,
	})
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	satellite.WritePing(w, d.Info(), d.leaderEpoch.Load(), d.schedulerEpoch.Load())
}

func (d *Daemon) handleTopology(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, d.Topology())
}

func (d *Daemon) handleResyncDaemon(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	resp, err := d.ResyncDaemon(r.Context(), name)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, ErrDaemonNotFound):
			status = http.StatusNotFound
		case errors.Is(err, ErrDaemonNotResyncable), errors.Is(err, ErrValidation):
			status = http.StatusBadRequest
		case errors.Is(err, errNotActiveLeader):
			status = http.StatusServiceUnavailable
		}
		rpc.WriteJSON(w, status, resp)
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleReload(w http.ResponseWriter, r *http.Request) {
	resp, err := d.Reload(r.Context())
	if err != nil {
		status := http.StatusUnprocessableEntity
		if mapped := configFileErrorStatus(err); mapped != http.StatusInternalServerError {
			status = mapped
		}
		rpc.WriteJSON(w, status, resp)
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleImpactGraph(w http.ResponseWriter, r *http.Request) {
	rpc.StreamJSON(w, r, map[string]any{"edges": d.Edges()})
}

func (d *Daemon) handleConfigObjects(w http.ResponseWriter, r *http.Request) {
	rpc.StreamJSON(w, r, d.ConfigObjects())
}

func (d *Daemon) handleDiscoveryRules(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"rules": d.DiscoveryRules()})
}

func (d *Daemon) handleGetFiles(w http.ResponseWriter, r *http.Request) {
	relPath := r.URL.Query().Get("path")
	if relPath == "" {
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("include_content")))
		includeContent := q == "true" || q == "1"
		var (
			files []domain.ConfigFileEntry
			err   error
		)
		if includeContent {
			files, err = d.ListConfigFilesWithContent()
		} else {
			files, err = d.ListConfigFiles()
		}
		if err != nil {
			rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.ConfigFilesResponse{Files: files})
		return
	}
	entry, err := d.GetConfigFile(relPath)
	if err != nil {
		rpc.WriteJSON(w, configFileErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, entry)
}

func writeConfigFileError(w http.ResponseWriter, err error, fallbackMsg string) {
	status := configFileErrorStatus(err)
	if valErr, ok := errors.AsType[*ValidationError](err); ok {
		rpc.WriteJSON(w, status, rpc.ValidationErrorResponse{
			Error:  valErr.Error(),
			Code:   "validation_failed",
			Issues: valErr.Issues,
		})
		return
	}
	msg := fallbackMsg
	if msg == "" {
		msg = err.Error()
	}
	rpc.WriteJSON(w, status, rpc.ValidationErrorResponse{
		Error: msg,
		Code:  configFileErrorCode(err),
	})
}

func (d *Daemon) handlePutFile(w http.ResponseWriter, r *http.Request) {
	var req rpc.SaveConfigFileRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeBodyLimit()); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	resp, err := d.SaveConfigFile(r.Context(), req)
	if err != nil {
		writeConfigFileError(w, err, resp.Message)
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleChangeFiles(w http.ResponseWriter, r *http.Request) {
	var req rpc.SaveConfigFilesRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeBodyLimit()); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	resp, err := d.SaveConfigFiles(r.Context(), req)
	if err != nil {
		writeConfigFileError(w, err, "")
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	var req rpc.DeleteConfigFileRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil && !errors.Is(err, io.EOF) {
			satellite.WriteDecodeError(w, err)
			return
		}
	}
	if req.Path == "" {
		req.Path = r.URL.Query().Get("path")
	}
	if req.ExpectedSHA256 == "" {
		req.ExpectedSHA256 = r.URL.Query().Get("expected_sha256")
	}
	if req.Author == "" {
		req.Author = r.URL.Query().Get("author")
	}
	if req.DelegatedContact == "" {
		req.DelegatedContact = r.URL.Query().Get("delegated_contact")
	}
	if req.LeaderEpoch == 0 {
		if rawEpoch := strings.TrimSpace(r.URL.Query().Get("leader_epoch")); rawEpoch != "" {
			ep, err := strconv.ParseInt(rawEpoch, 10, 64)
			if err != nil {
				rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid leader_epoch query parameter"})
				return
			}
			req.LeaderEpoch = ep
		}
	}
	resp, err := d.DeleteConfigFileWithRequest(r.Context(), req)
	if err != nil {
		writeConfigFileError(w, err, resp.Message)
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func configFileErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrReadOnly):
		return "read_only"
	case errors.Is(err, ErrForbidden):
		return "delegation_scope_violation"
	case errors.Is(err, errNotActiveLeader):
		return "not_active_leader"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, errInvalidConfigPath):
		return "invalid_path"
	case errors.Is(err, errConfigFileNotFound):
		return "not_found"
	case errors.Is(err, ErrValidation):
		return "validation_failed"
	case errors.Is(err, ErrStoreUnavailable):
		return "canonical_store_error"
	default:
		return "internal_error"
	}
}

func configFileErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrReadOnly), errors.Is(err, ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, errNotActiveLeader), errors.Is(err, ErrConflict):
		return http.StatusConflict
	case errors.Is(err, errInvalidConfigPath):
		return http.StatusBadRequest
	case errors.Is(err, errConfigFileNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrValidation):
		return http.StatusUnprocessableEntity
	case errors.Is(err, ErrStoreUnavailable):
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}
