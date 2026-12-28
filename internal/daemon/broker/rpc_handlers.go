// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}
	schedulerOnly := []string{string(domain.RoleScheduler)}

	mux.Handle("GET /rpc/ping", d.wrapAuth(http.HandlerFunc(d.handlePing)))
	mux.Handle("POST /rpc/config", d.wrapAuth(http.HandlerFunc(d.handlePushConfig), arbiterOnly...))
	mux.Handle("POST /rpc/retention", d.wrapAuth(http.HandlerFunc(d.handleRetention), schedulerOnly...))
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
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:        info,
		ConfigHash:  info.ConfigHash,
		Stats:       info.Stats,
		LeaderEpoch: d.leaderEpoch.Load(),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	curLeader := d.leaderEpoch.Load()
	if req.LeaderEpoch > 0 && req.LeaderEpoch < curLeader {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	if req.LeaderEpoch > curLeader {
		d.leaderEpoch.Store(req.LeaderEpoch)
	}

	d.mu.Lock()
	d.active = req.Active
	d.configPushed = true
	d.configHash = req.ConfigHash
	d.schedulers = append([]rpc.PeerEndpoint(nil), req.Peers.Schedulers...)
	d.receivers = append([]rpc.PeerEndpoint(nil), req.Peers.Receivers...)
	if req.Peers.ArbiterURL != "" {
		newArb := strings.TrimRight(strings.TrimSpace(req.Peers.ArbiterURL), "/")
		if newArb != d.arbiterURL {
			d.arbiterURL = newArb
			d.arbiterVerifiedAt = time.Time{}
		}
		d.arbiterURLs = mergeArbiterURLs(d.arbiterURLs, d.arbiterURL)
	}
	if len(req.Peers.Arbiters) > 0 {
		var peerArbs []string
		for _, a := range req.Peers.Arbiters {
			peerArbs = append(peerArbs, a.BaseURL())
		}
		d.arbiterURLs = mergeArbiterURLs(d.arbiterURLs, d.arbiterURL, peerArbs...)
	}
	if req.Peers.HostRoutes != nil {
		d.hostRoutes = req.Peers.HostRoutes
	}
	d.mu.Unlock()

	if len(req.Modules) > 0 {
		if err := d.EnableModules(req.Modules); err != nil {
			d.logger.Warn("some pushed broker modules failed to enable", "modules", req.Modules, "err", err)
		}
	}
	d.signalSchedulersChanged()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleRetention(w http.ResponseWriter, r *http.Request) {
	var req rpc.RetentionRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.store == nil {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store not configured"})
		return
	}
	snap, err := d.store.LoadRetention(r.Context(), req.HostNames)
	if err != nil {
		d.errors.Add(1)
		rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	snap.SchedulerName = req.SchedulerName
	rpc.WriteJSON(w, http.StatusOK, snap)
}
