// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

// PeerState encapsulates the thread-safe configuration, leader/scheduler fencing epochs,
// active scheduler peer list, and out-of-order prune serialization shared by worker
// satellites (Poller and Reactionner).
type PeerState struct {
	mu             sync.RWMutex
	active         bool
	configured     bool
	configHash     string
	configGen      uint64
	schedulers     []rpc.PeerEndpoint
	leaderEpoch    atomic.Int64
	schedulerEpoch atomic.Int64
	pruneMu        sync.Mutex
	prunedGen      uint64
}

// CheckLeaderEpoch reports whether reqLeaderEpoch is acceptable given curLeader.
// Once a satellite has observed a positive leader epoch, legacy zero epochs and
// strictly older epochs are rejected.
func CheckLeaderEpoch(curLeader, reqLeaderEpoch int64) bool {
	if curLeader > 0 && reqLeaderEpoch <= 0 {
		return false
	}
	return reqLeaderEpoch >= curLeader
}

// LeaderEpoch returns the highest observed leader fencing epoch.
func (p *PeerState) LeaderEpoch() int64 { return p.leaderEpoch.Load() }

// SchedulerEpoch returns the highest observed scheduler fencing epoch.
func (p *PeerState) SchedulerEpoch() int64 { return p.schedulerEpoch.Load() }

// SetLeaderEpoch advances the leader fencing epoch monotonically.
func (p *PeerState) SetLeaderEpoch(epoch int64) int64 {
	return UpdateMaxEpoch(&p.leaderEpoch, epoch)
}

// SetSchedulerEpoch advances the scheduler fencing epoch monotonically.
func (p *PeerState) SetSchedulerEpoch(epoch int64) int64 {
	return UpdateMaxEpoch(&p.schedulerEpoch, epoch)
}

// Snapshot returns the current active flag and configuration hash.
func (p *PeerState) Snapshot() (active bool, configHash string) {
	p.mu.RLock()
	active, configHash = p.active, p.configHash
	p.mu.RUnlock()
	return active, configHash
}

// ActivePollTargets returns the base URLs of active schedulers eligible for realm.
func (p *PeerState) ActivePollTargets(realm string) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return ActivePollTargets(p.active, p.schedulers, realm)
}

// ConfiguredActiveURLs returns whether configuration has been pushed and the set
// of active scheduler base URLs.
func (p *PeerState) ConfiguredActiveURLs() (configured bool, activeURLs map[string]bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	configured = p.configured
	activeURLs = make(map[string]bool, len(p.schedulers))
	if p.active {
		for _, s := range p.schedulers {
			if s.Active {
				activeURLs[s.BaseURL()] = true
			}
		}
	}
	return configured, activeURLs
}

// EpochsForSchedulerURL resolves the leader and scheduler epochs for schedURL.
func (p *PeerState) EpochsForSchedulerURL(schedURL string) (leaderEpoch, schedEpoch int64) {
	leaderEpoch = p.leaderEpoch.Load()
	p.mu.RLock()
	leaderEpoch, schedEpoch = EpochsForSchedulerURL(leaderEpoch, p.schedulers, schedURL)
	p.mu.RUnlock()
	return leaderEpoch, schedEpoch
}

// ApplyConfig applies a pushed or pulled PushConfigRequest with leader-epoch monotonicity.
// If pruneFn is non-nil, it is invoked outside p.mu in strictly monotonic configGen order.
func (p *PeerState) ApplyConfig(req rpc.PushConfigRequest, pruneFn func(map[string]bool)) bool {
	maxSchedEpoch, activeURLs := ExtractActiveSchedulerTargets(req)

	p.mu.Lock()
	if !CheckLeaderEpoch(p.leaderEpoch.Load(), req.LeaderEpoch) {
		p.mu.Unlock()
		return false
	}
	UpdateMaxEpoch(&p.leaderEpoch, req.LeaderEpoch)
	UpdateMaxEpoch(&p.schedulerEpoch, maxSchedEpoch)
	p.active = req.Active
	p.configured = true
	p.configHash = req.ConfigHash
	p.schedulers = slices.Clone(req.Peers.Schedulers)
	p.configGen++
	gen := p.configGen
	p.mu.Unlock()

	if pruneFn != nil {
		PruneIfLatest(&p.pruneMu, &p.prunedGen, gen, pruneFn, activeURLs)
	}
	return true
}

// WritePing writes the standard daemon RPC ping response.
func WritePing(w http.ResponseWriter, info domain.DaemonInfo, leaderEpoch, schedulerEpoch int64) {
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		LeaderEpoch:    leaderEpoch,
		SchedulerEpoch: schedulerEpoch,
	})
}

// HandlePushConfig decodes a PushConfigRequest, enforces leader-epoch monotonicity via apply,
// and writes the standard 200/409/413/400 JSON response.
func HandlePushConfig(w http.ResponseWriter, r *http.Request, apply func(rpc.PushConfigRequest) bool) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeConfig(w, r, &req); err != nil {
		WriteDecodeError(w, err)
		return
	}
	if !apply(req) {
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// NewWorkerMux creates the standard HTTP RPC mux for Poller and Reactionner satellites.
func NewWorkerMux(handlePing, handlePushConfig http.HandlerFunc, extra ...func(*http.ServeMux)) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", handlePing)
	mux.HandleFunc("POST /rpc/config", handlePushConfig)
	for _, fn := range extra {
		if fn != nil {
			fn(mux)
		}
	}
	return mux
}
