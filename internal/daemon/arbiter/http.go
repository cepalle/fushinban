// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOrBroker := []string{string(domain.RoleArbiter), string(domain.RoleBroker)}

	mux.Handle("GET /rpc/ping", d.wrapAuth(http.HandlerFunc(d.handlePing)))
	mux.Handle("GET /rpc/topology", d.wrapAuth(http.HandlerFunc(d.handleTopology), arbiterOrBroker...))
	mux.Handle("POST /rpc/reload", d.wrapAuth(http.HandlerFunc(d.handleReload), arbiterOrBroker...))
	mux.Handle("GET /rpc/impact-graph", d.wrapAuth(http.HandlerFunc(d.handleImpactGraph), arbiterOrBroker...))
	mux.Handle("GET /rpc/config-objects", d.wrapAuth(http.HandlerFunc(d.handleConfigObjects), arbiterOrBroker...))
	mux.Handle("GET /rpc/discovery-rules", d.wrapAuth(http.HandlerFunc(d.handleDiscoveryRules), arbiterOrBroker...))
	mux.Handle("GET /rpc/files", d.wrapAuth(http.HandlerFunc(d.handleGetFiles), arbiterOrBroker...))
	mux.Handle("PUT /rpc/files", d.wrapAuth(http.HandlerFunc(d.handlePutFile), arbiterOrBroker...))
	mux.Handle("DELETE /rpc/files", d.wrapAuth(http.HandlerFunc(d.handleDeleteFile), arbiterOrBroker...))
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
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	resp, err := d.SaveConfigFile(r.Context(), req)
	if err != nil {
		status := configFileErrorStatus(err)
		var valErr *ValidationError
		if errors.As(err, &valErr) {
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
			if ep, err := strconv.ParseInt(rawEpoch, 10, 64); err == nil {
				req.LeaderEpoch = ep
			}
		}
	}
	resp, err := d.DeleteConfigFileWithRequest(r.Context(), req)
	if err != nil {
		status := configFileErrorStatus(err)
		var valErr *ValidationError
		if errors.As(err, &valErr) {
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
	case errors.Is(err, ErrReadOnly):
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
