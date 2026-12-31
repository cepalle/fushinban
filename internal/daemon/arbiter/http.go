// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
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
	mux.Handle("POST /rpc/reload", roleAuth(http.HandlerFunc(d.handleReload)))
	mux.Handle("POST /rpc/command", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions,
		append(arbiterOrBroker, string(domain.RoleReceiver))...)(http.HandlerFunc(d.handleCommand)))
	mux.Handle("GET /rpc/impact-graph", roleAuth(http.HandlerFunc(d.handleImpactGraph)))
	mux.Handle("GET /rpc/config-objects", roleAuth(http.HandlerFunc(d.handleConfigObjects)))
	mux.Handle("GET /rpc/discovery-rules", roleAuth(http.HandlerFunc(d.handleDiscoveryRules)))
	mux.Handle("GET /rpc/files", roleAuth(http.HandlerFunc(d.handleGetFiles)))
	mux.Handle("PUT /rpc/files", roleAuth(http.HandlerFunc(d.handlePutFile)))
	mux.Handle("DELETE /rpc/files", roleAuth(http.HandlerFunc(d.handleDeleteFile)))
	return rpc.RequestIDMiddleware(mux)
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handleTopology(w http.ResponseWriter, _ *http.Request) {
	rpc.WriteJSON(w, http.StatusOK, d.Topology())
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeBodyLimit()); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	resp, err := d.SaveConfigFile(r.Context(), req)
	if err != nil {
		status := configFileErrorStatus(err)
		if valErr, ok := errors.AsType[*ValidationError](err); ok {
			rpc.WriteJSON(w, status, rpc.ValidationErrorResponse{
				Error:  valErr.Error(),
				Code:   "validation_failed",
				Issues: valErr.Issues,
			})
			return
		}
		code := configFileErrorCode(err)
		rpc.WriteJSON(w, status, rpc.ValidationErrorResponse{
			Error: resp.Message,
			Code:  code,
		})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, resp)
}

func (d *Daemon) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	var req rpc.DeleteConfigFileRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil && !errors.Is(err, io.EOF) {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		status := configFileErrorStatus(err)
		if valErr, ok := errors.AsType[*ValidationError](err); ok {
			rpc.WriteJSON(w, status, rpc.ValidationErrorResponse{
				Error:  valErr.Error(),
				Code:   "validation_failed",
				Issues: valErr.Issues,
			})
			return
		}
		rpc.WriteJSON(w, status, rpc.ValidationErrorResponse{
			Error: resp.Message,
			Code:  configFileErrorCode(err),
		})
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
