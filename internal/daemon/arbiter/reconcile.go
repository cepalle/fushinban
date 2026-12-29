// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"encoding/json"
	"net/http"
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
	arbiterLeaderLeaseKey     = "arbiter:leader"
	defaultLeaseReleaseTime   = 2 * time.Second
	minFailoverDrainDelay     = 400 * time.Millisecond
	primaryFailbackHysteresis = 2
)

type satState struct {
	cfg              domain.SatelliteConfig
	info             domain.DaemonInfo
	active           bool
	healthy          bool
	everHealthy      bool
	healthyStreak    int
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
	role domain.DaemonRole
	url  string
	req  rpc.PushConfigRequest
}

func (d *Daemon) heartbeatLeaseTTL() time.Duration {
	return max(3*d.opts.HeartbeatInterval, d.opts.LeaseTTL, 15*time.Second)
}

func (d *Daemon) pushTimeout() time.Duration {
	timeout := defaultRPCTimeout
	if d.opts.LeaseTTL > 0 {
		capTimeout := d.opts.LeaseTTL * 2 / 5
		if half := d.opts.LeaseTTL / 2; capTimeout >= half && half > time.Millisecond {
			capTimeout = half - time.Millisecond
		}
		if capTimeout > 0 && capTimeout < timeout {
			timeout = capTimeout
		}
	}
	if timeout < 50*time.Millisecond {
		if d.opts.LeaseTTL > 0 && d.opts.LeaseTTL/2 > 0 && d.opts.LeaseTTL/2 <= 50*time.Millisecond {
			return max(d.opts.LeaseTTL/2-time.Millisecond, time.Millisecond)
		}
		timeout = 50 * time.Millisecond
	}
	return timeout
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
		d.canonicalSyncPending = false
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

func (d *Daemon) waitDrainBarrier(ctx context.Context, delay time.Duration, leaderEpoch int64) bool {
	if delay <= 0 {
		return true
	}
	renewStep := delay
	if d.leaseStore != nil && d.opts.LeaseTTL > 0 {
		if third := d.opts.LeaseTTL / 3; third > 0 && third < renewStep {
			renewStep = third
		}
	}
	deadline := time.Now().Add(delay)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true
		}
		wait := min(remaining, renewStep)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if d.leaseStore != nil && time.Until(deadline) > 0 {
			if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
				return false
			}
		}
	}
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

type pingTarget struct {
	name      string
	url       string
	isArbiter bool
}

type pingOutcome struct {
	name      string
	isArbiter bool
	resp      rpc.PingResponse
	err       error
}

type phase2Plan struct {
	peersHash    string
	lostTo       map[string]map[string]bool
	phase2a      []pushJob
	phase2b      []pushJob
	brokerPushes []pushJob
}

// Reconcile pings every configured satellite, applies spare failover on failures,
// and pushes config slices/peer directories whenever anything changed.
func (d *Daemon) Reconcile(ctx context.Context) {
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()

	active, promotedToLeader := d.reconcileLeadership(ctx)
	if !active {
		return
	}
	if !d.syncCanonicalIfPending(ctx, promotedToLeader) {
		return
	}

	outcomes := d.pingPeers(ctx)
	oldSchedEpoch, leaderEpoch, schedRestarted, failover, demoteJobs := d.applyPingOutcomes(outcomes)
	if !d.executePhase1Demotions(ctx, demoteJobs, leaderEpoch) {
		return
	}

	plan := d.planPhase2Pushes(oldSchedEpoch, leaderEpoch, schedRestarted, failover)
	if len(plan.phase2a) == 0 && len(plan.phase2b) == 0 && len(plan.brokerPushes) == 0 {
		return
	}
	d.executePhase2Pushes(ctx, leaderEpoch, plan)
}

func (d *Daemon) reconcileLeadership(ctx context.Context) (active, promotedToLeader bool) {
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
			d.canonicalSyncPending = false
			d.setActiveLocked(false)
			d.clearPushedMarkersLocked()
			d.mu.Unlock()
			if wasActive {
				d.logger.Info("arbiter stepped down after losing leader lease")
			}
			return false, false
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
		return true, promotedToLeader
	}

	if d.opts.Spare && d.opts.PeerArbiterURL != "" {
		return d.reconcileLegacySpare(ctx)
	}
	if !d.opts.Spare && d.opts.PeerArbiterURL != "" {
		d.reconcileLegacyPrimary(ctx)
	}
	return true, false
}

func (d *Daemon) reconcileLegacySpare(ctx context.Context) (active, promotedToLeader bool) {
	// Legacy Arbiter HA: spare Arbiter monitors primary via PeerArbiterURL and stays standby
	// while primary responds healthy, promoting after MaxMissed failed pings and
	// standing down cleanly once primary responds healthy for primaryFailbackHysteresis ticks.
	pCtx, pCancel := context.WithTimeout(ctx, d.pingTimeout())
	peerResp, peerErr := d.client.Ping(pCtx, d.opts.PeerArbiterURL)
	pCancel()

	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clk.Now()
	if peerErr == nil {
		d.peerMissed = 0
		d.peerHealthy = true
		d.peerHealthyStreak++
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
		if d.active && d.peerHealthyStreak >= primaryFailbackHysteresis {
			d.logger.Info("primary arbiter recovered; standing down spare arbiter", "peer", d.opts.PeerArbiterURL, "healthy_streak", d.peerHealthyStreak)
			d.canonicalSyncPending = false
			d.setActiveLocked(false)
			d.clearPushedMarkersLocked()
		}
		return false, false
	}

	d.peerHealthyStreak = 0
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
	return d.active, promotedToLeader
}

func (d *Daemon) reconcileLegacyPrimary(ctx context.Context) {
	// Legacy Arbiter HA (primary side): when reconnecting after a partition, adopt
	// max(localEpoch, peerEpoch) so satellites never deadlock on 409 Conflicts.
	pCtx, pCancel := context.WithTimeout(ctx, d.pingTimeout())
	peerResp, peerErr := d.client.Ping(pCtx, d.opts.PeerArbiterURL)
	pCancel()

	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clk.Now()
	if peerErr == nil {
		d.peerMissed = 0
		d.peerHealthy = true
		d.peerHealthyStreak++
		d.peerLeaderEpoch = peerResp.LeaderEpoch
		d.peerSchedEpoch = peerResp.SchedulerEpoch
		epochAdopted := false
		if peerResp.LeaderEpoch > d.leaderEpoch.Load() {
			d.leaderEpoch.Store(peerResp.LeaderEpoch)
			epochAdopted = true
		}
		if peerResp.SchedulerEpoch > d.schedulerEpoch.Load() {
			d.schedulerEpoch.Store(peerResp.SchedulerEpoch)
			epochAdopted = true
		}
		if epochAdopted {
			d.logger.Info("primary arbiter adopted higher epoch from peer arbiter",
				"peer", d.opts.PeerArbiterURL,
				"leader_epoch", d.leaderEpoch.Load(),
				"scheduler_epoch", d.schedulerEpoch.Load())
			d.clearPushedMarkersLocked()
		}
		info := peerResp.Info
		info.Healthy = true
		info.LastHeartbeat = now
		info.Stats = peerResp.Stats
		info.Stats.MissedHeartbeats = 0
		d.peerInfo = &info
		d.updatePeerArbiterStateLocked(d.opts.PeerArbiterURL, &peerResp, true, now)
		return
	}
	d.peerHealthyStreak = 0
	d.peerMissed++
	if d.peerMissed >= d.opts.MaxMissed {
		d.peerHealthy = false
		d.updatePeerArbiterStateLocked(d.opts.PeerArbiterURL, nil, false, now)
	}
}

func (d *Daemon) syncCanonicalIfPending(ctx context.Context, promotedToLeader bool) bool {
	if d.canonicalStore == nil {
		return true
	}
	// On leader acquisition (or retry after a transient DB error), sync canonical .cfg
	// files from CanonicalConfigStore before dispatching configuration to satellites.
	// Never push stale local config under the new higher leader epoch if sync fails.
	d.mu.Lock()
	if promotedToLeader {
		d.canonicalSyncPending = true
	}
	syncPending := d.canonicalSyncPending
	d.mu.Unlock()
	if !syncPending {
		return true
	}
	if err := d.syncCanonicalConfigOnTakeover(ctx); err != nil {
		d.logger.Warn("canonical config sync on leader takeover failed; aborting reconcile until next retry", "err", err)
		return false
	}
	d.mu.Lock()
	d.canonicalSyncPending = false
	d.mu.Unlock()
	return true
}

func (d *Daemon) pingPeers(ctx context.Context) []pingOutcome {
	// Snapshot immutable ping targets under RLock to prevent data races with concurrent Reload.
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
	return outcomes
}

func (d *Daemon) applyPingOutcomes(outcomes []pingOutcome) (oldSchedEpoch, leaderEpoch int64, schedRestarted bool, failover failoverTransition, demoteJobs []pushJob) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.clk.Now()
	maxSchedEpoch := d.schedulerEpoch.Load()
	for _, oc := range outcomes {
		if oc.err == nil && oc.resp.SchedulerEpoch > maxSchedEpoch {
			maxSchedEpoch = oc.resp.SchedulerEpoch
		}
		if oc.isArbiter {
			d.applyArbiterOutcomeLocked(oc, now)
			continue
		}
		if d.applySatelliteOutcomeLocked(oc, now) {
			schedRestarted = true
		}
	}

	if maxSchedEpoch < 1 {
		maxSchedEpoch = 1
	}
	d.schedulerEpoch.Store(maxSchedEpoch)
	oldSchedEpoch = maxSchedEpoch
	leaderEpoch = d.leaderEpoch.Load()
	if d.leaseStore == nil && leaderEpoch < 1 {
		leaderEpoch = 1
		d.leaderEpoch.Store(leaderEpoch)
	}

	failover = d.applyFailoverLocked()
	cfg := d.cfg
	hbLeaseTTL := d.heartbeatLeaseTTL()

	// Ordered 2-phase scheduler failover Phase 1:
	// Push Active=false, Drain=true (with LeaderEpoch + old SchedulerEpoch) to reachable
	// demoted Scheduler(s) FIRST so they stop scheduling while keeping GET /rpc/broks alive,
	// wait max(FailoverDrainDelay, 400ms) for Broker to drain remaining broks, then
	// promote replacements (Phase 2a), finalize demotions / losers (Phase 2b), and update Brokers (Phase 2c).
	if len(failover.reachableDemotedScheds) > 0 {
		demotePeers := d.buildPeerDirectoryLocked(d.hostRoutes, leaderEpoch, oldSchedEpoch)
		for _, name := range failover.reachableDemotedScheds {
			sat, ok := d.satellites[name]
			if !ok || !sat.healthy {
				continue
			}
			demoteJobs = append(demoteJobs, pushJob{
				name: sat.cfg.Name,
				role: sat.cfg.Role,
				url:  d.peerBaseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
				req: rpc.PushConfigRequest{
					ConfigHash:        cfg.Hash,
					Active:            false,
					Drain:             true,
					Modules:           cloneModuleNames(sat.cfg.Modules),
					Peers:             demotePeers,
					HeartbeatLeaseTTL: hbLeaseTTL,
					LeaderEpoch:       leaderEpoch,
					SchedulerEpoch:    oldSchedEpoch,
				},
			})
		}
	}
	return oldSchedEpoch, leaderEpoch, schedRestarted, failover, demoteJobs
}

func (d *Daemon) applyArbiterOutcomeLocked(oc pingOutcome, now time.Time) {
	arb, ok := d.arbiters[oc.name]
	if !ok {
		return
	}
	if oc.err != nil {
		arb.healthyStreak = 0
		arb.missed++
		if arb.missed >= d.opts.MaxMissed {
			arb.healthy = false
			arb.active = false
			arb.info.Healthy = false
			arb.info.Active = false
			arb.info.Stats.MissedHeartbeats = arb.missed
		}
		return
	}
	arb.missed = 0
	arb.healthy = true
	arb.everHealthy = true
	arb.healthyStreak++
	arb.active = oc.resp.Info.Active
	arb.configHash = oc.resp.ConfigHash
	arb.leaderEpoch = oc.resp.LeaderEpoch
	arb.schedEpoch = oc.resp.SchedulerEpoch
	if d.leaseStore == nil && !d.opts.Spare && oc.resp.LeaderEpoch > d.leaderEpoch.Load() {
		d.leaderEpoch.Store(oc.resp.LeaderEpoch)
		d.clearPushedMarkersLocked()
	}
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
}

func (d *Daemon) applySatelliteOutcomeLocked(oc pingOutcome, now time.Time) (schedRestarted bool) {
	sat, ok := d.satellites[oc.name]
	if !ok {
		return false
	}
	if oc.err != nil {
		sat.healthyStreak = 0
		sat.missed++
		if sat.missed >= d.opts.MaxMissed {
			if sat.healthy {
				d.logger.Warn("satellite unreachable", "satellite", sat.cfg.Name, "role", sat.cfg.Role, "missed", sat.missed)
			}
			sat.healthy = false
			sat.info.Healthy = false
			sat.info.Stats.MissedHeartbeats = sat.missed
		}
		return false
	}
	wasUnhealthy := !sat.healthy
	restarted := (sat.bootID != "" && oc.resp.BootID != "" && sat.bootID != oc.resp.BootID) ||
		(sat.pushedHash != "" && oc.resp.ConfigHash == "")
	if oc.resp.BootID != "" {
		sat.bootID = oc.resp.BootID
	}
	sat.missed = 0
	sat.healthy = true
	sat.everHealthy = true
	sat.healthyStreak++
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
	return schedRestarted
}

func (d *Daemon) executePhase1Demotions(ctx context.Context, demoteJobs []pushJob, leaderEpoch int64) bool {
	if len(demoteJobs) == 0 {
		return true
	}
	if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
		return false
	}
	demoteOK, demoteErrs := d.executePushJobs(ctx, demoteJobs)
	needDrainWait := false
	for i, job := range demoteJobs {
		if demoteOK[i] {
			needDrainWait = true
			continue
		}
		err := demoteErrs[i]
		status := rpc.HTTPStatusCode(err)
		if rpc.IsHTTPStatus(err, http.StatusConflict) || rpc.IsHTTPStatus(err, http.StatusNotFound) {
			d.logger.Warn("phase 1 drain push rejected by demoted scheduler; continuing after status check",
				"satellite", job.name, "status", status, "err", err)
		} else if status == 0 {
			d.logger.Warn("phase 1 drain push unreachable; proceeding after bounded drain delay",
				"satellite", job.name, "err", err)
			needDrainWait = true
		} else {
			d.logger.Warn("phase 1 drain push failed with unexpected error; proceeding after bounded drain delay",
				"satellite", job.name, "status", status, "err", err)
			needDrainWait = true
		}
	}

	// Drain barrier so demoted Scheduler(s) cease scheduling and Broker's 200ms poll loop
	// finishes draining buffered broks before newly promoted Scheduler(s) take ownership.
	if needDrainWait {
		drainDelay := max(d.opts.FailoverDrainDelay, minFailoverDrainDelay)
		if !d.waitDrainBarrier(ctx, drainDelay, leaderEpoch) {
			return false
		}
	}
	return true
}

func (d *Daemon) planPhase2Pushes(oldSchedEpoch, leaderEpoch int64, schedRestarted bool, failover failoverTransition) phase2Plan {
	d.mu.Lock()
	defer d.mu.Unlock()

	schedEpoch := d.schedulerEpoch.Load()
	if len(failover.demotedScheds) > 0 || len(failover.promotedScheds) > 0 || schedRestarted {
		if schedEpoch <= oldSchedEpoch {
			schedEpoch = oldSchedEpoch + 1
		}
		d.schedulerEpoch.Store(schedEpoch)
	}

	cfg := d.cfg
	hbLeaseTTL := d.heartbeatLeaseTTL()
	activeScheds := d.activeSatellitesByRoleLocked(domain.RoleScheduler)
	plan := buildConsistentDispatchPlan(cfg, activeScheds)
	hostRoutes := make(map[string]string, len(cfg.Hosts))
	newHostOwners := make(map[string]string, len(cfg.Hosts))
	schedURLs := make(map[string]string, len(activeScheds))
	for _, sc := range activeScheds {
		schedURLs[sc.Name] = d.peerBaseURL(sc.Name, sc.Address, sc.Port)
	}
	for owner, slice := range plan {
		u := schedURLs[owner]
		for _, h := range slice.Hosts {
			hostRoutes[h.Name] = u
			newHostOwners[h.Name] = owner
		}
	}
	d.hostRoutes = hostRoutes
	peers := d.buildPeerDirectoryLocked(hostRoutes, leaderEpoch, schedEpoch)
	peersHash := hashPeerDirectory(peers)

	gainedScheds := make(map[string]bool)
	lostScheds := make(map[string]bool)
	lostTo := make(map[string]map[string]bool)
	for host, newOwner := range newHostOwners {
		prevOwner, existed := d.pushedHostOwners[host]
		if !existed || prevOwner != newOwner {
			gainedScheds[newOwner] = true
			if existed && prevOwner != "" && prevOwner != newOwner {
				lostScheds[prevOwner] = true
				if lostTo[prevOwner] == nil {
					lostTo[prevOwner] = make(map[string]bool)
				}
				lostTo[prevOwner][newOwner] = true
			}
		}
	}
	for host, prevOwner := range d.pushedHostOwners {
		if newOwner, exists := newHostOwners[host]; !exists || newOwner != prevOwner {
			if prevOwner != "" {
				lostScheds[prevOwner] = true
			}
		}
	}

	// Demoted Schedulers were only placed into Drain=true in Phase 1, so Phase 2b
	// pushes Active=false, Drain=false with the incremented SchedulerEpoch.
	satNames := make([]string, 0, len(d.satellites))
	for name := range d.satellites {
		satNames = append(satNames, name)
	}
	sort.Strings(satNames)

	out := phase2Plan{peersHash: peersHash, lostTo: lostTo}
	for _, name := range satNames {
		sat := d.satellites[name]
		if !sat.needsPush(cfg.Hash, peersHash, leaderEpoch, schedEpoch) {
			continue
		}
		req := rpc.PushConfigRequest{
			ConfigHash:        cfg.Hash,
			Active:            sat.active,
			Drain:             false,
			Modules:           cloneModuleNames(sat.cfg.Modules),
			Peers:             peers,
			HeartbeatLeaseTTL: hbLeaseTTL,
			LeaderEpoch:       leaderEpoch,
			SchedulerEpoch:    schedEpoch,
		}
		if sat.cfg.Role == domain.RoleScheduler && sat.active {
			if slice, ok := plan[sat.cfg.Name]; ok {
				sl := slice
				req.Slice = &sl
			}
		}
		job := pushJob{
			name: sat.cfg.Name,
			role: sat.cfg.Role,
			url:  d.peerBaseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
			req:  req,
		}
		switch sat.cfg.Role {
		case domain.RoleBroker:
			out.brokerPushes = append(out.brokerPushes, job)
		case domain.RoleScheduler:
			if sat.active && gainedScheds[sat.cfg.Name] && !lostScheds[sat.cfg.Name] {
				out.phase2a = append(out.phase2a, job)
			} else {
				out.phase2b = append(out.phase2b, job)
			}
		default:
			out.phase2b = append(out.phase2b, job)
		}
	}
	return out
}

func (d *Daemon) executePhase2Pushes(ctx context.Context, leaderEpoch int64, plan phase2Plan) {
	failedGainers := make(map[string]bool)

	// Phase 2a: push FIRST to Schedulers that are gaining hosts so they hydrate
	// retained state from Broker before any losing Scheduler issues a Postgres DELETE.
	if len(plan.phase2a) > 0 {
		if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
			return
		}
		ok2a, _ := d.executePushJobs(ctx, plan.phase2a)
		d.recordSucceededPushes(plan.phase2a, ok2a, plan.peersHash)
		for i, ok := range ok2a {
			if !ok {
				failedGainers[plan.phase2a[i].name] = true
			}
		}
	}

	// Phase 2b: push THEN to Schedulers losing hosts or being demoted (Active=false, Drain=false)
	// and other non-broker satellites. Defer a losing Scheduler if any gaining Scheduler
	// receiving its hosts failed in Phase 2a so state is not dropped prematurely.
	if len(plan.phase2b) > 0 {
		var runnable2b []pushJob
		for _, job := range plan.phase2b {
			if job.role == domain.RoleScheduler && len(failedGainers) > 0 {
				blockedBy := ""
				for gainer := range plan.lostTo[job.name] {
					if failedGainers[gainer] {
						blockedBy = gainer
						break
					}
				}
				if blockedBy != "" {
					d.logger.Warn("deferring scheduler push because gaining scheduler failed in phase 2a",
						"scheduler", job.name, "gainer", blockedBy)
					continue
				}
			}
			runnable2b = append(runnable2b, job)
		}
		if len(runnable2b) > 0 {
			if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
				return
			}
			ok2b, _ := d.executePushJobs(ctx, runnable2b)
			d.recordSucceededPushes(runnable2b, ok2b, plan.peersHash)
		}
	}

	// Phase 2c: push to Brokers LAST (after drain completes and all Schedulers synced).
	if len(plan.brokerPushes) > 0 {
		if len(failedGainers) > 0 {
			d.logger.Warn("deferring broker push until failed phase 2a scheduler(s) sync")
			return
		}
		if !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
			return
		}
		okBrk, _ := d.executePushJobs(ctx, plan.brokerPushes)
		d.recordSucceededPushes(plan.brokerPushes, okBrk, plan.peersHash)
	}
}

func (d *Daemon) recordSucceededPushes(jobs []pushJob, succeeded []bool, peersHash string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, p := range jobs {
		if !succeeded[i] {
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
		if p.role == domain.RoleScheduler {
			newOwned := make(map[string]bool)
			if p.req.Active && p.req.Slice != nil {
				for _, h := range p.req.Slice.Hosts {
					newOwned[h.Name] = true
				}
			}
			for host, owner := range d.pushedHostOwners {
				if owner == p.name && !newOwned[host] {
					delete(d.pushedHostOwners, host)
				}
			}
			for host := range newOwned {
				d.pushedHostOwners[host] = p.name
			}
		}
	}
}

func (d *Daemon) executePushJobs(ctx context.Context, jobs []pushJob) ([]bool, []error) {
	succeeded := make([]bool, len(jobs))
	errs := make([]error, len(jobs))
	pushTO := d.pushTimeout()
	var pg errgroup.Group
	pg.SetLimit(16)
	for i, p := range jobs {
		idx, job := i, p
		pg.Go(func() error {
			pCtx, pCancel := context.WithTimeout(ctx, pushTO)
			defer pCancel()
			if err := d.client.PushConfig(pCtx, job.url, job.req); err != nil {
				d.logger.Warn("push config failed", "satellite", job.name, "url", job.url, "err", err)
				errs[idx] = err
				return nil
			}
			succeeded[idx] = true
			return nil
		})
	}
	if err := pg.Wait(); err != nil {
		d.logger.Warn("push jobs wait error", "err", err)
	}
	return succeeded, errs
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
		primaryWantActive := make(map[string]bool)
		for _, m := range members {
			if !m.cfg.Spare {
				primaries = append(primaries, m)
				primaryDown := !m.healthy && (m.everHealthy || m.missed >= d.opts.MaxMissed)
				// Failback hysteresis: a primary that is currently inactive (failed over)
				// must stay healthy for primaryFailbackHysteresis consecutive pings before
				// failing back and demoting the covering spare.
				recovering := m.healthy && !m.active && m.healthyStreak < primaryFailbackHysteresis
				if primaryDown || recovering {
					unhealthyPrimaries++
					primaryWantActive[m.cfg.Name] = false
				} else {
					primaryWantActive[m.cfg.Name] = true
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
				wantActive = primaryWantActive[m.cfg.Name]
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
		if u != peerURL {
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
