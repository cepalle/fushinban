// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"errors"
	"net/http"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("GET /rpc/topology", d.handleTopology)
	mux.HandleFunc("POST /rpc/reload", d.handleReload)
	mux.HandleFunc("GET /rpc/impact-graph", d.handleImpactGraph)
	mux.HandleFunc("GET /rpc/config-objects", d.handleConfigObjects)
	mux.HandleFunc("GET /rpc/discovery-rules", d.handleDiscoveryRules)
	mux.HandleFunc("GET /rpc/files", d.handleGetFiles)
	mux.HandleFunc("PUT /rpc/files", d.handlePutFile)
	mux.HandleFunc("DELETE /rpc/files", d.handleDeleteFile)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	snap := d.snapshot.Load()
	active := d.activeAtomic.Load()
	leaderEpoch := d.leaderEpoch.Load()
	schedEpoch := d.schedulerEpoch.Load()
	info := domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleArbiter,
		Realm:         "All",
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Spare:         d.opts.Spare,
		Active:        active,
		Healthy:       true,
		ConfigHash:    snap.cfg.Hash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			HostCount:    len(snap.cfg.Hosts),
			ServiceCount: len(snap.cfg.Services),
		},
	}
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     snap.cfg.Hash,
		Stats:          info.Stats,
		LeaderEpoch:    leaderEpoch,
		SchedulerEpoch: schedEpoch,
	})
}

func (d *Daemon) handleTopology(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, d.Topology())
}

func (d *Daemon) handleReload(w http.ResponseWriter, r *http.Request) {
	resp, err := d.Reload(r.Context())
	if err != nil {
		rpc.WriteJSON(w, http.StatusUnprocessableEntity, resp)
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleImpactGraph(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"edges": d.Edges()})
}

func (d *Daemon) handleConfigObjects(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, d.ConfigObjects())
}

func (d *Daemon) handleDiscoveryRules(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"rules": d.DiscoveryRules()})
}

func (d *Daemon) handleGetFiles(w http.ResponseWriter, r *http.Request) {
	relPath := r.URL.Query().Get("path")
	if relPath == "" {
		files, err := d.ListConfigFiles()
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

func (d *Daemon) handlePutFile(w http.ResponseWriter, r *http.Request) {
	var req rpc.SaveConfigFileRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	resp, err := d.SaveConfigFile(r.Context(), req)
	if err != nil {
		rpc.WriteJSON(w, configFileErrorStatus(err), map[string]any{
			"ok":      false,
			"path":    resp.Path,
			"error":   resp.Message,
			"message": resp.Message,
		})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	relPath := r.URL.Query().Get("path")
	resp, err := d.DeleteConfigFile(r.Context(), relPath)
	if err != nil {
		rpc.WriteJSON(w, configFileErrorStatus(err), map[string]any{
			"ok":      false,
			"error":   resp.Message,
			"message": resp.Message,
		})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func configFileErrorStatus(err error) int {
	switch {
	case errors.Is(err, errReadOnlyConfig):
		return http.StatusForbidden
	case errors.Is(err, errNotActiveLeader), errors.Is(err, errConfigConflict):
		return http.StatusConflict
	case errors.Is(err, errInvalidConfigPath):
		return http.StatusBadRequest
	case errors.Is(err, errConfigFileNotFound):
		return http.StatusNotFound
	case errors.Is(err, errConfigValidation):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
