// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	arbiterLeaderLeaseKey   = "arbiter:leader"
	defaultLeaseReleaseTime = 2 * time.Second
	minFailoverDrainDelay   = 400 * time.Millisecond
)

type satState struct {
	cfg              domain.SatelliteConfig
	info             domain.DaemonInfo
	active           bool
	healthy          bool
	missed           int
	bootID           string
	configHash       string
	leaderEpoch      int64
	schedEpoch       int64
	pushed           bool
	pushedHash       string
	pushedPeersHash  string
	pushedActive     bool
	pushedEpoch      int64
	pushedSchedEpoch int64
}

func (s *satState) clearPushed() {
	s.pushed = false
	s.pushedHash = ""
	s.pushedPeersHash = ""
	s.pushedActive = false
	s.pushedEpoch = 0
	s.pushedSchedEpoch = 0
}

func (s *satState) needsPush(cfgHash, peersHash string, leaderEpoch, schedEpoch int64) bool {
	if !s.healthy {
		return false
	}
	if !s.pushed {
		return true
	}
	if s.pushedHash != cfgHash || s.configHash != cfgHash {
		return true
	}
	if s.pushedPeersHash != peersHash {
		return true
	}
	if s.pushedActive != s.active {
		return true
	}
	if s.pushedEpoch != leaderEpoch {
		return true
	}
	if s.pushedSchedEpoch != schedEpoch {
		return true
	}
	return false
}

type failoverTransition struct {
	changed                bool
	demotedScheds          []string
	promotedScheds         []string
	reachableDemotedScheds []string
}

type pushJob struct {
	name string
	url  string
	req  rpc.PushConfigRequest
}

func (d *Daemon) releaseLeaderLease() {
	if d.leaseStore == nil || !d.heldLease.Swap(false) {
		return
	}
	d.mu.Lock()
	d.setActiveLocked(false)
	d.clearPushedMarkersLocked()
	d.mu.Unlock()

	relCtx, cancel := context.WithTimeout(context.Background(), defaultLeaseReleaseTime)
	defer cancel()
	if err := d.leaseStore.ReleaseLease(relCtx, arbiterLeaderLeaseKey, d.opts.Name); err != nil {
		d.logger.Warn("failed to release arbiter leader lease on shutdown", "err", err)
	}
}

func (d *Daemon) verifyLeaderLeaseBeforePush(ctx context.Context, expectedEpoch int64) bool {
	if d.leaseStore == nil {
		return true
	}
	lease, ok, err := d.leaseStore.AcquireOrRenewLease(ctx, arbiterLeaderLeaseKey, d.opts.Name, d.opts.LeaseTTL)
	if err != nil || !ok || lease.Epoch <= 0 {
		if err != nil {
			d.logger.Warn("arbiter leader lease check failed before push; aborting push", "err", err)
		} else {
			d.heldLease.Store(false)
			d.logger.Warn("arbiter lost leader lease before push; aborting push", "expected_epoch", expectedEpoch, "actual_epoch", lease.Epoch)
		}
		d.mu.Lock()
		d.setActiveLocked(false)
		d.clearPushedMarkersLocked()
		d.mu.Unlock()
		return false
	}
	d.heldLease.Store(true)
	d.leaderEpoch.Store(lease.Epoch)
	if expectedEpoch > 0 && lease.Epoch != expectedEpoch {
		d.logger.Warn("arbiter leader lease epoch changed during reconcile; deferring push to next cycle",
			"expected_epoch", expectedEpoch, "actual_epoch", lease.Epoch)
		d.mu.Lock()
		d.clearPushedMarkersLocked()
		d.mu.Unlock()
		return false
	}
	return true
}

func (d *Daemon) pingTimeout() time.Duration {
	timeout := 3 * time.Second
	if d.opts.LeaseTTL > 0 {
		if capTimeout := d.opts.LeaseTTL / 3; capTimeout > 0 && capTimeout < timeout {
			timeout = capTimeout
		}
	}
	if timeout < 50*time.Millisecond {
		timeout = 50 * time.Millisecond
	}
	return timeout
}

func cloneModuleNames(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// Reconcile pings every configured satellite, applies spare failover on failures,
// and pushes config slices/peer directories whenever anything changed.
func (d *Daemon) Reconcile(ctx context.Context) {
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()

	promotedToLeader := false

	// 1. HA Leader Election:
	//    - If a distributed LeaseStore is configured, leadership and leaderEpoch
	//      come strictly from PostgreSQL AcquireOrRenewLease (never fabricated locally).
	//    - Otherwise, preserve legacy PeerArbiterURL spare ping monitoring.
	if d.leaseStore != nil {
		lease, ok, err := d.leaseStore.AcquireOrRenewLease(ctx, arbiterLeaderLeaseKey, d.opts.Name, d.opts.LeaseTTL)
		if err != nil || !ok || lease.Epoch <= 0 {
			if err != nil {
				d.logger.Warn("arbiter leader lease acquisition failed", "err", err)
			} else {
				d.heldLease.Store(false)
			}
			d.mu.Lock()
			wasActive := d.active
			d.setActiveLocked(false)
			d.clearPushedMarkersLocked()
			d.mu.Unlock()
			if wasActive {
				d.logger.Info("arbiter stepped down after losing leader lease")
			}
			return
		}

		d.heldLease.Store(true)
		d.mu.Lock()
		wasActive := d.active
		d.leaderEpoch.Store(lease.Epoch)
		d.setActiveLocked(true)
		if !wasActive {
			promotedToLeader = true
			d.clearPushedMarkersLocked()
			d.logger.Info("arbiter acquired leader lease", "epoch", lease.Epoch)
		}
		d.mu.Unlock()
	} else if d.opts.Spare && d.opts.PeerArbiterURL != "" {
		// Legacy Arbiter HA: spare Arbiter monitors primary via PeerArbiterURL and stays standby
		// while primary responds healthy, promoting after MaxMissed failed pings and
		// standing down cleanly once primary recovers.
		peerResp, peerErr := d.client.Ping(ctx, d.opts.PeerArbiterURL)
		d.mu.Lock()
		now := d.clk.Now()
		if peerErr == nil {
			d.peerMissed = 0
			d.peerHealthy = true
			d.peerLeaderEpoch = peerResp.LeaderEpoch
			d.peerSchedEpoch = peerResp.SchedulerEpoch
			if peerResp.LeaderEpoch > d.leaderEpoch.Load() {
				d.leaderEpoch.Store(peerResp.LeaderEpoch)
			}
			if peerResp.SchedulerEpoch > d.schedulerEpoch.Load() {
				d.schedulerEpoch.Store(peerResp.SchedulerEpoch)
			}
			info := peerResp.Info
			info.Healthy = true
			info.LastHeartbeat = now
			info.Stats = peerResp.Stats
			info.Stats.MissedHeartbeats = 0
			d.peerInfo = &info
			d.updatePeerArbiterStateLocked(d.opts.PeerArbiterURL, &peerResp, true, now)
			if d.active {
				d.logger.Info("primary arbiter recovered; standing down spare arbiter", "peer", d.opts.PeerArbiterURL)
				d.setActiveLocked(false)
				d.clearPushedMarkersLocked()
			}
			d.mu.Unlock()
			return
		}
		d.peerMissed++
		if d.peerMissed >= d.opts.MaxMissed {
			d.peerHealthy = false
			d.updatePeerArbiterStateLocked(d.opts.PeerArbiterURL, nil, false, now)
			if !d.active {
				nextEpoch := d.leaderEpoch.Load() + 1
				d.leaderEpoch.Store(nextEpoch)
				d.logger.Warn("primary arbiter unreachable; promoting spare arbiter to active", "peer", d.opts.PeerArbiterURL, "missed", d.peerMissed, "epoch", nextEpoch)
				d.setActiveLocked(true)
				d.clearPushedMarkersLocked()
				promotedToLeader = true
			}
		}
		isActive := d.active
		d.mu.Unlock()
		if !isActive {
			return
		}
	}

	// On leader acquisition, sync canonical .cfg files from CanonicalConfigStore
	// (or seed the store if empty) before dispatching configuration to satellites.
	if promotedToLeader && d.canonicalStore != nil {
		if err := d.syncCanonicalConfigOnTakeover(ctx); err != nil {
			d.logger.Warn("canonical config sync on leader takeover failed", "err", err)
		}
	}

	// Snapshot immutable ping targets under RLock to prevent data races with concurrent Reload.
	type pingTarget struct {
		name      string
		url       string
		isArbiter bool
	}
	d.mu.RLock()
	targets := make([]pingTarget, 0, len(d.satellites)+len(d.arbiters))
	for _, s := range d.satellites {
		targets = append(targets, pingTarget{
			name: s.cfg.Name,
			url:  d.peerBaseURL(s.cfg.Name, s.cfg.Address, s.cfg.Port),
		})
	}
	for _, a := range d.arbiters {
		peerURL := d.peerBaseURL(a.cfg.Name, a.cfg.Address, a.cfg.Port)
		if d.leaseStore == nil && d.opts.Spare && d.opts.PeerArbiterURL != "" && peerURL == d.opts.PeerArbiterURL {
			continue
		}
		targets = append(targets, pingTarget{
			name:      a.cfg.Name,
			url:       peerURL,
			isArbiter: true,
		})
	}
	d.mu.RUnlock()

	type pingOutcome struct {
		name      string
		isArbiter bool
		resp      rpc.PingResponse
		err       error
	}
	pingTO := d.pingTimeout()
	pingLeaderEpoch := d.leaderEpoch.Load()
	outcomes := make([]pingOutcome, len(targets))
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(32)
	for i, tgt := range targets {
		idx, t := i, tgt
		g.Go(func() error {
			pCtx, pCancel := context.WithTimeout(gCtx, pingTO)
			defer pCancel()
			var (
				resp rpc.PingResponse
				err  error
			)
			if !t.isArbiter && pingLeaderEpoch > 0 {
				pingURL := strings.TrimRight(t.url, "/") + "/rpc/ping?leader_epoch=" + strconv.FormatInt(pingLeaderEpoch, 10)
				err = d.client.GetJSON(pCtx, pingURL, &resp)
			} else {
				resp, err = d.client.Ping(pCtx, t.url)
			}
			outcomes[idx] = pingOutcome{name: t.name, isArbiter: t.isArbiter, resp: resp, err: err}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		d.logger.Warn("ping peers wait error", "err", err)
	}

	d.mu.Lock()
	now := d.clk.Now()
	maxSchedEpoch := d.schedulerEpoch.Load()
	schedRestarted := false
	for _, oc := range outcomes {
		if oc.err == nil && oc.resp.SchedulerEpoch > maxSchedEpoch {
			maxSchedEpoch = oc.resp.SchedulerEpoch
		}
		if oc.isArbiter {
			arb, ok := d.arbiters[oc.name]
			if !ok {
				continue
			}
			if oc.err != nil {
				arb.missed++
				if arb.missed >= d.opts.MaxMissed {
					arb.healthy = false
					arb.active = false
					arb.info.Healthy = false
					arb.info.Active = false
					arb.info.Stats.MissedHeartbeats = arb.missed
				}
				continue
			}
			arb.missed = 0
			arb.healthy = true
			arb.active = oc.resp.Info.Active
			arb.configHash = oc.resp.ConfigHash
			arb.leaderEpoch = oc.resp.LeaderEpoch
			arb.schedEpoch = oc.resp.SchedulerEpoch
			info := oc.resp.Info
			info.Name = arb.cfg.Name
			info.Role = domain.RoleArbiter
			info.Realm = arb.cfg.Realm
			info.Address = arb.cfg.Address
			info.Port = arb.cfg.Port
			info.Spare = arb.cfg.Spare
			info.Healthy = true
			info.LastHeartbeat = now
			info.Stats = oc.resp.Stats
			info.Stats.MissedHeartbeats = 0
			arb.info = info
			continue
		}
		sat, ok := d.satellites[oc.name]
		if !ok {
			continue
		}
		if oc.err != nil {
			sat.missed++
			if sat.missed >= d.opts.MaxMissed {
				if sat.healthy {
					d.logger.Warn("satellite unreachable", "satellite", sat.cfg.Name, "role", sat.cfg.Role, "missed", sat.missed)
				}
				sat.healthy = false
				sat.info.Healthy = false
				sat.info.Stats.MissedHeartbeats = sat.missed
			}
			continue
		}
		wasUnhealthy := !sat.healthy
		restarted := (sat.bootID != "" && oc.resp.BootID != "" && sat.bootID != oc.resp.BootID) ||
			(sat.pushedHash != "" && oc.resp.ConfigHash == "")
		if oc.resp.BootID != "" {
			sat.bootID = oc.resp.BootID
		}
		sat.missed = 0
		sat.healthy = true
		sat.configHash = oc.resp.ConfigHash
		sat.leaderEpoch = oc.resp.LeaderEpoch
		sat.schedEpoch = oc.resp.SchedulerEpoch
		info := oc.resp.Info
		info.Name = sat.cfg.Name
		info.Role = sat.cfg.Role
		info.Realm = sat.cfg.Realm
		info.Address = sat.cfg.Address
		info.Port = sat.cfg.Port
		info.Spare = sat.cfg.Spare
		info.Healthy = true
		info.LastHeartbeat = now
		info.Stats = oc.resp.Stats
		info.Stats.MissedHeartbeats = 0
		sat.info = info
		if wasUnhealthy || restarted {
			if restarted {
				d.logger.Info("detected satellite restart; clearing pushed markers for re-sync",
					"satellite", sat.cfg.Name, "role", sat.cfg.Role, "boot_id", oc.resp.BootID)
				if sat.cfg.Role == domain.RoleScheduler {
					schedRestarted = true
				}
			}
			sat.clearPushed()
		}
	}

	if maxSchedEpoch < 1 {
		maxSchedEpoch = 1
	}
	d.schedulerEpoch.Store(maxSchedEpoch)
	oldSchedEpoch := maxSchedEpoch
	leaderEpoch := d.leaderEpoch.Load()
	if d.leaseStore == nil && leaderEpoch < 1 {
		leaderEpoch = 1
		d.leaderEpoch.Store(leaderEpoch)
	}

	failover := d.applyFailoverLocked()
	cfg := d.cfg

	// Ordered 2-phase scheduler failover Phase 1:
	// Push Active=false, Drain=true (with LeaderEpoch + old SchedulerEpoch) to reachable
	// demoted Scheduler(s) FIRST so they stop scheduling while keeping GET /rpc/broks alive,
	// wait max(FailoverDrainDelay, 400ms) for Broker to drain remaining broks, then
	// finalize demotion (Active=false, Drain=false), bump SchedulerEpoch, and promote replacements.
	var demoteJobs []pushJob
	if len(failover.reachableDemotedScheds) > 0 {
		demotePeers := d.buildPeerDirectoryLocked(d.hostRoutes, leaderEpoch, oldSchedEpoch)
		for _, name := range failover.reachableDemotedScheds {
			sat, ok := d.satellites[name]
			if !ok || !sat.healthy {
				continue
			}
			demoteJobs = append(demoteJobs, pushJob{
				name: sat.cfg.Name,
				url:  d.peerBaseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
				req: rpc.PushConfigRequest{
					ConfigHash:     cfg.Hash,
					Active:         false,
					Drain:          true,
					Modules:        cloneModuleNames(sat.cfg.Modules),
					Peers:          demotePeers,
					LeaderEpoch:    leaderEpoch,
					SchedulerEpoch: oldSchedEpoch,
				},
			})
		}
	}
	d.mu.Unlock()

	if len(demoteJobs) > 0 {
		if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
			return
		}
		_ = d.executePushJobs(ctx, demoteJobs)

		// Drain barrier so demoted Scheduler(s) cease scheduling and Broker's 200ms poll loop
		// finishes draining buffered broks before newly promoted Scheduler(s) take ownership.
		drainDelay := max(d.opts.FailoverDrainDelay, minFailoverDrainDelay)
		timer := time.NewTimer(drainDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

	d.mu.Lock()
	schedEpoch := d.schedulerEpoch.Load()
	if len(failover.demotedScheds) > 0 || len(failover.promotedScheds) > 0 || schedRestarted {
		if schedEpoch <= oldSchedEpoch {
			schedEpoch = oldSchedEpoch + 1
		}
		d.schedulerEpoch.Store(schedEpoch)
	}

	cfg = d.cfg
	activeScheds := d.activeSatellitesByRoleLocked(domain.RoleScheduler)
	plan := buildConsistentDispatchPlan(cfg, activeScheds)
	hostRoutes := make(map[string]string, len(cfg.Hosts))
	schedURLs := make(map[string]string, len(activeScheds))
	for _, sc := range activeScheds {
		schedURLs[sc.Name] = d.peerBaseURL(sc.Name, sc.Address, sc.Port)
	}
	for owner, slice := range plan {
		u := schedURLs[owner]
		for _, h := range slice.Hosts {
			hostRoutes[h.Name] = u
		}
	}
	d.hostRoutes = hostRoutes
	peers := d.buildPeerDirectoryLocked(hostRoutes, leaderEpoch, schedEpoch)
	peersHash := hashPeerDirectory(peers)

	// Demoted Schedulers were only placed into Drain=true in Phase 1, so Phase 2
	// always pushes Active=false, Drain=false with the incremented SchedulerEpoch.
	satNames := make([]string, 0, len(d.satellites))
	for name := range d.satellites {
		satNames = append(satNames, name)
	}
	sort.Strings(satNames)

	var pushes []pushJob
	for _, name := range satNames {
		sat := d.satellites[name]
		if !sat.needsPush(cfg.Hash, peersHash, leaderEpoch, schedEpoch) {
			continue
		}
		req := rpc.PushConfigRequest{
			ConfigHash:     cfg.Hash,
			Active:         sat.active,
			Drain:          false,
			Modules:        cloneModuleNames(sat.cfg.Modules),
			Peers:          peers,
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
		if sat.cfg.Role == domain.RoleScheduler && sat.active {
			if slice, ok := plan[sat.cfg.Name]; ok {
				sl := slice
				req.Slice = &sl
			}
		}
		pushes = append(pushes, pushJob{
			name: sat.cfg.Name,
			url:  d.peerBaseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
			req:  req,
		})
	}
	d.mu.Unlock()

	if len(pushes) == 0 {
		return
	}

	if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
		return
	}
	succeeded := d.executePushJobs(ctx, pushes)

	d.mu.Lock()
	allHealthySynced := true
	for i, p := range pushes {
		if !succeeded[i] {
			allHealthySynced = false
			continue
		}
		if sat, ok := d.satellites[p.name]; ok {
			sat.pushed = true
			sat.configHash = p.req.ConfigHash
			sat.pushedHash = p.req.ConfigHash
			sat.pushedPeersHash = peersHash
			sat.pushedActive = p.req.Active
			sat.pushedEpoch = p.req.LeaderEpoch
			sat.pushedSchedEpoch = p.req.SchedulerEpoch
			sat.info.Active = p.req.Active
			sat.info.ConfigHash = p.req.ConfigHash
		}
	}
	if allHealthySynced {
		d.lastDisHash = cfg.Hash
	}
	d.mu.Unlock()
}

func (d *Daemon) executePushJobs(ctx context.Context, jobs []pushJob) []bool {
	succeeded := make([]bool, len(jobs))
	var pg errgroup.Group
	pg.SetLimit(16)
	for i, p := range jobs {
		idx, job := i, p
		pg.Go(func() error {
			if err := d.client.PushConfig(ctx, job.url, job.req); err != nil {
				d.logger.Warn("push config failed", "satellite", job.name, "url", job.url, "err", err)
				return nil
			}
			succeeded[idx] = true
			return nil
		})
	}
	if err := pg.Wait(); err != nil {
		d.logger.Warn("push jobs wait error", "err", err)
	}
	return succeeded
}

// applyFailoverLocked promotes 1 healthy spare per unhealthy primary in each (role, realm)
// and demotes excess spares when primaries recover.
func (d *Daemon) applyFailoverLocked() failoverTransition {
	var res failoverTransition
	type groupKey struct {
		role  domain.DaemonRole
		realm string
	}
	groups := make(map[groupKey][]*satState)
	for _, sat := range d.satellites {
		k := groupKey{role: sat.cfg.Role, realm: sat.cfg.Realm}
		groups[k] = append(groups[k], sat)
	}
	groupKeys := make([]groupKey, 0, len(groups))
	for k := range groups {
		groupKeys = append(groupKeys, k)
	}
	sort.Slice(groupKeys, func(i, j int) bool {
		if groupKeys[i].role != groupKeys[j].role {
			return groupKeys[i].role < groupKeys[j].role
		}
		return groupKeys[i].realm < groupKeys[j].realm
	})

	for _, k := range groupKeys {
		members := groups[k]
		sort.Slice(members, func(i, j int) bool { return members[i].cfg.Name < members[j].cfg.Name })

		var primaries []*satState
		var healthySpares []*satState
		unhealthyPrimaries := 0
		for _, m := range members {
			if !m.cfg.Spare {
				primaries = append(primaries, m)
				if !m.healthy {
					unhealthyPrimaries++
				}
			} else if m.healthy {
				healthySpares = append(healthySpares, m)
			}
		}

		neededSpares := unhealthyPrimaries
		if len(primaries) == 0 && len(healthySpares) > 0 {
			neededSpares = 1
		}

		// Prefer keeping already-active healthy spares active (hysteresis) to avoid
		// unnecessary churn when scaling down excess spares.
		sort.Slice(healthySpares, func(i, j int) bool {
			if healthySpares[i].active != healthySpares[j].active {
				return healthySpares[i].active
			}
			return healthySpares[i].cfg.Name < healthySpares[j].cfg.Name
		})
		promoteSpares := make(map[string]bool, neededSpares)
		for i := 0; i < len(healthySpares) && i < neededSpares; i++ {
			promoteSpares[healthySpares[i].cfg.Name] = true
		}

		for _, m := range members {
			var wantActive bool
			if !m.cfg.Spare {
				wantActive = m.healthy
			} else {
				wantActive = promoteSpares[m.cfg.Name]
			}
			if m.active != wantActive {
				d.logger.Info("satellite role state changed", "satellite", m.cfg.Name, "role", m.cfg.Role, "realm", m.cfg.Realm, "spare", m.cfg.Spare, "active", wantActive)
				if m.cfg.Role == domain.RoleScheduler {
					if m.active && !wantActive {
						res.demotedScheds = append(res.demotedScheds, m.cfg.Name)
						if m.healthy {
							res.reachableDemotedScheds = append(res.reachableDemotedScheds, m.cfg.Name)
						}
					} else if !m.active && wantActive {
						res.promotedScheds = append(res.promotedScheds, m.cfg.Name)
					}
				}
				m.active = wantActive
				m.info.Active = wantActive
				m.clearPushed()
				res.changed = true
			}
		}
	}
	return res
}

func (d *Daemon) activeSatellitesByRoleLocked(role domain.DaemonRole) []domain.SatelliteConfig {
	var out []domain.SatelliteConfig
	for _, sat := range d.satellites {
		if sat.cfg.Role == role && sat.active && sat.healthy {
			out = append(out, sat.cfg)
		}
	}
	// Fallback on initial boot before first failed ping so config dispatch still knows primaries.
	if len(out) == 0 {
		for _, sat := range d.satellites {
			if sat.cfg.Role == role && !sat.cfg.Spare {
				out = append(out, sat.cfg)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (d *Daemon) updatePeerArbiterStateLocked(peerURL string, resp *rpc.PingResponse, healthy bool, now time.Time) {
	for _, arb := range d.arbiters {
		u := d.peerBaseURL(arb.cfg.Name, arb.cfg.Address, arb.cfg.Port)
		if u != peerURL && (arb.cfg.Spare || !d.opts.Spare) {
			continue
		}
		if !healthy {
			arb.missed = d.peerMissed
			arb.healthy = false
			arb.active = false
			arb.info.Healthy = false
			arb.info.Active = false
			arb.info.Stats.MissedHeartbeats = d.peerMissed
			continue
		}
		arb.missed = 0
		arb.healthy = true
		if resp != nil {
			arb.active = resp.Info.Active
			arb.configHash = resp.ConfigHash
			arb.leaderEpoch = resp.LeaderEpoch
			arb.schedEpoch = resp.SchedulerEpoch
			info := resp.Info
			info.Name = arb.cfg.Name
			info.Role = domain.RoleArbiter
			info.Realm = arb.cfg.Realm
			info.Address = arb.cfg.Address
			info.Port = arb.cfg.Port
			info.Spare = arb.cfg.Spare
			info.Healthy = true
			info.LastHeartbeat = now
			info.Stats = resp.Stats
			info.Stats.MissedHeartbeats = 0
			arb.info = info
		}
	}
}

func (d *Daemon) buildPeerDirectoryLocked(hostRoutes map[string]string, leaderEpoch, schedEpoch int64) rpc.PeerDirectory {
	routesCopy := make(map[string]string, len(hostRoutes))
	for k, v := range hostRoutes {
		routesCopy[k] = v
	}
	dir := rpc.PeerDirectory{
		ArbiterURL: d.peerBaseURL(d.opts.Name, d.opts.Address, d.opts.Port),
		HostRoutes: routesCopy,
	}

	seenArb := map[string]bool{d.opts.Name: true}
	_, selfHost, selfPort := splitPeerAddress(d.opts.Address, d.opts.Port)
	dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
		Name:           d.opts.Name,
		Role:           domain.RoleArbiter,
		Realm:          "All",
		Address:        selfHost,
		Port:           selfPort,
		Scheme:         d.peerEndpointSchemeFor(d.opts.Name, d.opts.Address),
		Spare:          d.opts.Spare,
		Active:         d.active,
		LeaderEpoch:    leaderEpoch,
		SchedulerEpoch: schedEpoch,
	})
	for _, arb := range d.arbiters {
		seenArb[arb.cfg.Name] = true
		_, arbHost, arbPort := splitPeerAddress(arb.cfg.Address, arb.cfg.Port)
		dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
			Name:           arb.cfg.Name,
			Role:           domain.RoleArbiter,
			Realm:          arb.cfg.Realm,
			Address:        arbHost,
			Port:           arbPort,
			Scheme:         d.peerEndpointSchemeFor(arb.cfg.Name, arb.cfg.Address),
			Spare:          arb.cfg.Spare,
			Active:         arb.active && arb.healthy,
			LeaderEpoch:    arb.leaderEpoch,
			SchedulerEpoch: arb.schedEpoch,
		})
	}
	if d.peerInfo != nil && d.peerInfo.Name != "" && !seenArb[d.peerInfo.Name] {
		_, peerHost, peerPort := splitPeerAddress(d.peerInfo.Address, d.peerInfo.Port)
		dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
			Name:           d.peerInfo.Name,
			Role:           domain.RoleArbiter,
			Realm:          d.peerInfo.Realm,
			Address:        peerHost,
			Port:           peerPort,
			Scheme:         d.peerEndpointSchemeFor(d.peerInfo.Name, d.peerInfo.Address),
			Spare:          d.peerInfo.Spare,
			Active:         d.peerHealthy && d.peerInfo.Active,
			LeaderEpoch:    d.peerLeaderEpoch,
			SchedulerEpoch: d.peerSchedEpoch,
		})
	}
	sortPeerEndpoints(dir.Arbiters)

	var activeBrokers []*satState
	for _, sat := range d.satellites {
		_, satHost, satPort := splitPeerAddress(sat.cfg.Address, sat.cfg.Port)
		ep := rpc.PeerEndpoint{
			Name:           sat.cfg.Name,
			Role:           sat.cfg.Role,
			Realm:          sat.cfg.Realm,
			Address:        satHost,
			Port:           satPort,
			Scheme:         d.peerEndpointSchemeFor(sat.cfg.Name, sat.cfg.Address),
			Spare:          sat.cfg.Spare,
			Active:         sat.active && sat.healthy,
			Modules:        cloneModuleNames(sat.cfg.Modules),
			LeaderEpoch:    leaderEpoch,
			SchedulerEpoch: schedEpoch,
		}
		switch sat.cfg.Role {
		case domain.RoleScheduler:
			dir.Schedulers = append(dir.Schedulers, ep)
		case domain.RolePoller:
			dir.Pollers = append(dir.Pollers, ep)
		case domain.RoleReactionner:
			dir.Reactionners = append(dir.Reactionners, ep)
		case domain.RoleBroker:
			dir.Brokers = append(dir.Brokers, ep)
			if sat.active && sat.healthy {
				activeBrokers = append(activeBrokers, sat)
			}
		case domain.RoleReceiver:
			dir.Receivers = append(dir.Receivers, ep)
		}
	}
	sortPeerEndpoints(dir.Schedulers)
	sortPeerEndpoints(dir.Pollers)
	sortPeerEndpoints(dir.Reactionners)
	sortPeerEndpoints(dir.Brokers)
	sortPeerEndpoints(dir.Receivers)

	if len(activeBrokers) > 0 {
		sort.Slice(activeBrokers, func(i, j int) bool { return activeBrokers[i].cfg.Name < activeBrokers[j].cfg.Name })
		dir.BrokerURL = d.peerBaseURL(activeBrokers[0].cfg.Name, activeBrokers[0].cfg.Address, activeBrokers[0].cfg.Port)
	}
	return dir
}

func sortPeerEndpoints(eps []rpc.PeerEndpoint) {
	if len(eps) < 2 {
		return
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].Name < eps[j].Name })
}

func hashPeerDirectory(dir rpc.PeerDirectory) string {
	raw, err := json.Marshal(dir)
	if err != nil {
		return ""
	}
	return sha256Hex(raw)
}

func detachReconcileContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), defaultRPCTimeout)
}

func (d *Daemon) scheme() string {
	if d.opts.TLS.Enabled() {
		return "https"
	}
	return "http"
}

func splitPeerAddress(address string, port int) (explicitScheme, host string, resolvedPort int) {
	addr := strings.TrimSpace(address)
	resolvedPort = port
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		if u, err := url.Parse(addr); err == nil && u.Hostname() != "" {
			explicitScheme = strings.ToLower(u.Scheme)
			host = u.Hostname()
			if ps := u.Port(); ps != "" {
				if p, convErr := strconv.Atoi(ps); convErr == nil && p > 0 {
					resolvedPort = p
				}
			}
			return explicitScheme, host, resolvedPort
		}
		if strings.HasPrefix(addr, "https://") {
			return "https", addr, resolvedPort
		}
		return "http", addr, resolvedPort
	}
	return "", addr, resolvedPort
}

func (d *Daemon) peerSchemeFor(name, address string) string {
	explicitScheme, _, _ := splitPeerAddress(address, 0)
	if explicitScheme != "" {
		return explicitScheme
	}
	if d.peerSchemes != nil {
		if s, ok := d.peerSchemes[name]; ok && (s == "http" || s == "https") {
			return s
		}
	}
	return d.scheme()
}

func (d *Daemon) peerEndpointSchemeFor(name, address string) string {
	explicitScheme, _, _ := splitPeerAddress(address, 0)
	if explicitScheme != "" {
		return explicitScheme
	}
	if d.peerSchemes != nil {
		if s, ok := d.peerSchemes[name]; ok && (s == "http" || s == "https") {
			return s
		}
	}
	if d.opts.TLS.Enabled() {
		return "https"
	}
	return ""
}

func (d *Daemon) peerBaseURL(name, address string, port int) string {
	explicitScheme, host, resolvedPort := splitPeerAddress(address, port)
	scheme := explicitScheme
	if scheme == "" {
		scheme = d.peerSchemeFor(name, address)
	}
	return rpc.FormatBaseURLWithScheme(scheme, host, resolvedPort)
}
