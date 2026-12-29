// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/satellite"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}
	schedulerOnly := []string{string(domain.RoleScheduler)}
	dictRoles := []string{string(domain.RoleScheduler), string(domain.RoleBroker)}

	mux.Handle("GET /rpc/ping", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions)(http.HandlerFunc(d.handlePing)))
	mux.Handle("GET /metrics", rpc.MetricsHandler(d.opts.Token, d.opts.AuthOptions, d.Info))
	mux.Handle("POST /rpc/config", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, arbiterOnly...)(http.HandlerFunc(d.handlePushConfig)))
	mux.Handle("POST /rpc/retention", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, schedulerOnly...)(http.HandlerFunc(d.handleRetention)))
	mux.Handle("GET /rpc/output-dicts", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, dictRoles...)(http.HandlerFunc(d.handleOutputDictionaries)))
	return rpc.RequestIDMiddleware(mux)
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	d.mu.RLock()
	maxSchedEpoch := d.maxSchedulerEpochLocked()
	d.mu.RUnlock()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: maxSchedEpoch,
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeMaxRPCBodyBytes); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	d.mu.Lock()
	curLeader := d.leaderEpoch.Load()
	if curLeader > 0 && req.LeaderEpoch <= 0 {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "missing leader epoch"})
		return
	}
	if req.LeaderEpoch < curLeader {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	curMaxSched := d.maxSchedulerEpochLocked()
	if curMaxSched > 0 && req.SchedulerEpoch <= 0 {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "missing scheduler epoch"})
		return
	}
	if req.SchedulerEpoch > 0 && curMaxSched > 0 && req.SchedulerEpoch < curMaxSched {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale scheduler epoch"})
		return
	}
	satellite.UpdateMaxEpoch(&d.leaderEpoch, req.LeaderEpoch)
	d.active = req.Active
	d.configPushed = true
	d.configHash = req.ConfigHash
	d.schedulers = append([]rpc.PeerEndpoint(nil), req.Peers.Schedulers...)
	d.receivers = append([]rpc.PeerEndpoint(nil), req.Peers.Receivers...)
	if len(req.Peers.Arbiters) > 0 {
		var peerArbs []string
		for _, a := range req.Peers.Arbiters {
			peerArbs = append(peerArbs, a.BaseURL())
		}
		primary := strings.TrimRight(strings.TrimSpace(req.Peers.ArbiterURL), "/")
		d.arbiterURLs = mergeArbiterURLs(nil, primary, peerArbs...)
		if primary != "" {
			if primary != d.arbiterURL {
				d.arbiterURL = primary
				d.arbiterVerifiedAt = time.Time{}
			}
		} else if len(d.arbiterURLs) > 0 {
			found := false
			for _, u := range d.arbiterURLs {
				if u == d.arbiterURL {
					found = true
					break
				}
			}
			if !found {
				d.arbiterURL = d.arbiterURLs[0]
				d.arbiterVerifiedAt = time.Time{}
			}
		}
	} else if req.Peers.ArbiterURL != "" {
		newArb := strings.TrimRight(strings.TrimSpace(req.Peers.ArbiterURL), "/")
		if newArb != d.arbiterURL {
			d.arbiterURL = newArb
			d.arbiterVerifiedAt = time.Time{}
		}
		d.arbiterURLs = mergeArbiterURLs(d.arbiterURLs, d.arbiterURL)
	}
	if req.Peers.HostRoutes != nil {
		d.hostRoutes = maps.Clone(req.Peers.HostRoutes)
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
	curLeader := d.leaderEpoch.Load()
	if curLeader > 0 && req.LeaderEpoch == 0 {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "missing leader epoch"})
		return
	}
	if req.LeaderEpoch > 0 && req.LeaderEpoch < curLeader {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	if req.SchedulerName != "" {
		d.mu.RLock()
		curSchedEpoch := d.schedulerEpoch[req.SchedulerName]
		d.mu.RUnlock()
		if curSchedEpoch > 0 && req.SchedulerEpoch == 0 {
			rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "missing scheduler epoch"})
			return
		}
		if req.SchedulerEpoch > 0 && curSchedEpoch > 0 && req.SchedulerEpoch < curSchedEpoch {
			rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale scheduler epoch"})
			return
		}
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
	rpc.WriteJSONForRequest(w, r, http.StatusOK, snap)
}

func (d *Daemon) handleOutputDictionaries(w http.ResponseWriter, r *http.Request) {
	dicts := []outputcodec.Dictionary{}
	if ds, ok := d.store.(store.OutputDictionaryStore); ok {
		loaded, err := ds.ListOutputDictionaries(r.Context())
		if err != nil {
			d.errors.Add(1)
			rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if len(loaded) > 0 {
			dicts = loaded
		}
	}
	rpc.WriteJSONForRequest(w, r, http.StatusOK, rpc.OutputDictionariesResponse{Dictionaries: dicts})
}
