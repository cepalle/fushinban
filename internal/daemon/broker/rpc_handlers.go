// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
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

	rpc.RegisterHealthEndpoints(mux, d.rpcReady)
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

func rejectStaleEpoch(w http.ResponseWriter, curLeader, reqLeader, curSched, reqSched int64) bool {
	if curLeader > 0 && reqLeader <= 0 {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "missing leader epoch"})
		return true
	}
	if reqLeader < curLeader {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return true
	}
	if curSched > 0 && reqSched <= 0 {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "missing scheduler epoch"})
		return true
	}
	if reqSched > 0 && curSched > 0 && reqSched < curSched {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale scheduler epoch"})
		return true
	}
	return false
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeConfig(w, r, &req); err != nil {
		satellite.WriteDecodeError(w, err)
		return
	}
	d.mu.Lock()
	if rejectStaleEpoch(w, d.leaderEpoch.Load(), req.LeaderEpoch, d.maxSchedulerEpochLocked(), req.SchedulerEpoch) {
		d.mu.Unlock()
		return
	}
	satellite.UpdateMaxEpoch(&d.leaderEpoch, req.LeaderEpoch)
	prevHash := d.configHash
	d.active = req.Active
	d.configPushed = true
	d.configHash = req.ConfigHash
	if d.configHash != prevHash || !d.active {
		d.cfgCache = nil
		d.cfgCacheHash = ""
		d.edgesCache = nil
		d.edgesCacheHash = ""
	}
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
			found := slices.Contains(d.arbiterURLs, d.arbiterURL)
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
		if err := d.EnableModules(req.Modules); err != nil { //nolint:contextcheck // modules live as long as the Broker
			d.logger.Warn("some pushed broker modules failed to enable", "modules", req.Modules, "err", err)
		}
	}
	d.useNagiosFiles(req.Files) //nolint:contextcheck // modules live as long as the Broker
	d.signalSchedulersChanged()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleRetention(w http.ResponseWriter, r *http.Request) {
	var req rpc.RetentionRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.LargeBodyLimit()); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var curSchedEpoch int64
	if req.SchedulerName != "" {
		d.mu.RLock()
		curSchedEpoch = d.schedState[req.SchedulerName].schedulerEpoch
		d.mu.RUnlock()
	}
	if rejectStaleEpoch(w, d.leaderEpoch.Load(), req.LeaderEpoch, curSchedEpoch, req.SchedulerEpoch) {
		return
	}
	if req.SchedulerEpoch < 0 {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale scheduler epoch"})
		return
	}
	if d.store == nil {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store not configured"})
		return
	}
	var snap domain.RetentionSnapshot
	var err error
	if strings.Contains(r.Header.Get(rpc.CapabilitiesHeader), rpc.CapabilityOutputSidecar) {
		if cs, ok := d.store.(store.CompactRetentionStore); ok {
			snap, err = cs.LoadRetentionSidecar(r.Context(), req.HostNames)
		} else {
			snap, err = d.store.LoadRetention(r.Context(), req.HostNames)
		}
	} else {
		snap, err = d.store.LoadRetention(r.Context(), req.HostNames)
	}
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
	q := r.URL.Query()
	activeOnly := q.Get("active_only") == "true" || q.Get("active_only") == "1"
	realm := strings.ToLower(strings.TrimSpace(q.Get("realm")))
	if realm == "all" {
		realm = ""
	}
	if dictIDRaw := strings.TrimSpace(q.Get("dict_id")); dictIDRaw != "" {
		parsed, err := strconv.ParseInt(dictIDRaw, 10, 32)
		if err != nil || parsed <= 0 {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid dict_id"})
			return
		}
		ds, ok := d.store.(store.OutputDictionaryStore)
		if !ok {
			rpc.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "dictionary not found"})
			return
		}
		dict, err := ds.GetOutputDictionary(r.Context(), int32(parsed))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				rpc.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "dictionary not found"})
				return
			}
			d.errors.Add(1)
			rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if dict == nil || (realm != "" && !strings.HasPrefix(dict.FamilyKey, "r:"+realm+":")) {
			rpc.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "dictionary not found"})
			return
		}
		rpc.WriteJSONForRequest(w, r, http.StatusOK, rpc.OutputDictionariesResponse{Dictionaries: []outputcodec.Dictionary{*dict}})
		return
	}
	inm := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if inm != "" {
		if ms, ok := d.store.(store.OutputDictionaryMetaStore); ok {
			meta, err := ms.ListOutputDictionaryMeta(r.Context())
			if err != nil {
				d.errors.Add(1)
				rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			meta = filterOutputDicts(meta, realm, activeOnly)
			etag := computeOutputDictsETag(meta)
			if matchIfNoneMatch(inm, etag) {
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	if ds, ok := d.store.(store.OutputDictionaryStore); ok {
		loaded, err := ds.ListOutputDictionaries(r.Context())
		if err != nil {
			d.errors.Add(1)
			rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		loaded = filterOutputDicts(loaded, realm, activeOnly)
		if len(loaded) > 0 {
			dicts = loaded
		}
	}
	etag := computeOutputDictsETag(dicts)
	w.Header().Set("ETag", etag)
	if matchIfNoneMatch(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	rpc.WriteJSONForRequest(w, r, http.StatusOK, rpc.OutputDictionariesResponse{Dictionaries: dicts})
}

func filterOutputDicts(loaded []outputcodec.Dictionary, realm string, activeOnly bool) []outputcodec.Dictionary {
	if realm != "" {
		prefix := "r:" + realm + ":"
		filtered := make([]outputcodec.Dictionary, 0, len(loaded))
		for _, dict := range loaded {
			if strings.HasPrefix(dict.FamilyKey, prefix) {
				filtered = append(filtered, dict)
			}
		}
		loaded = filtered
	}
	if activeOnly && len(loaded) > 0 {
		// loaded is ordered CreatedAt ASC, ID ASC: keep newest dictionary per family_key.
		latest := make(map[string]int, len(loaded))
		for i, dict := range loaded {
			latest[dict.FamilyKey] = i
		}
		active := make([]outputcodec.Dictionary, 0, len(latest))
		for i, dict := range loaded {
			if latest[dict.FamilyKey] == i {
				active = append(active, dict)
			}
		}
		loaded = active
	}
	return loaded
}

func computeOutputDictsETag(dicts []outputcodec.Dictionary) string {
	h := sha256.New()
	var idBuf [4]byte
	for _, dict := range dicts {
		binary.BigEndian.PutUint32(idBuf[:], uint32(dict.ID))
		h.Write(idBuf[:])
		h.Write([]byte{0})
		h.Write([]byte(dict.FamilyKey))
		h.Write([]byte{0})
		h.Write([]byte(dict.ContentSHA256))
		h.Write([]byte{0})
		h.Write([]byte(dict.Kind))
		h.Write([]byte{0})
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

func matchIfNoneMatch(inm, etag string) bool {
	if inm == "" {
		return false
	}
	for candidate := range strings.SplitSeq(inm, ",") {
		c := strings.TrimSpace(candidate)
		if c == etag || c == "*" || strings.TrimPrefix(c, "W/") == etag {
			return true
		}
	}
	return false
}
