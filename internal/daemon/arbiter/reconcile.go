// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	arbiterLeaderLeaseKey     = "arbiter:leader"
	defaultLeaseReleaseTime   = 2 * time.Second
	minFailoverDrainDelay     = 400 * time.Millisecond
	primaryFailbackHysteresis = 2
	minPushTimeout            = 20 * time.Second
	maxPushTimeout            = 60 * time.Second
)

type peerDirCache struct {
	valid              bool
	cfg                *config.CompiledConfig
	cfgHash            string
	leaderEpoch        int64
	schedEpoch         int64
	arbiterActive      bool
	activeScheds       []string
	hostRoutes         map[string]string
	fullPeers          rpc.PeerDirectory
	satellitePeers     rpc.PeerDirectory
	fullPeersHash      string
	satellitePeersHash string
	schedulerPeersHash string
	hashComputations   int64
}

type satState struct {
	cfg           domain.SatelliteConfig
	info          domain.DaemonInfo
	active        bool
	healthy       bool
	everHealthy   bool
	healthyStreak int
	missed        int
	bootID        string
	configHash    string
	leaderEpoch   int64
	schedEpoch    int64
	needsConfig   bool
	// epoch numbers the last time this Scheduler was given its hosts, or lost them. It is 0
	// until the current leader decides. The other Schedulers keep theirs, so one failover does
	// not make every daemon load its configuration again.
	epoch int64
	// pushed is what the satellite last accepted, nil when that is not known.
	pushed *pushedConfig
}

// pushedConfig sums up a configuration push: a satellite is pushed to again when it changes.
type pushedConfig struct {
	hash        string
	peersHash   string
	active      bool
	sole        bool
	leaderEpoch int64
	schedEpoch  int64
}

func (s *satState) clearPushed() { s.pushed = nil }

func (s *satState) needsPush(want pushedConfig) bool {
	return s.healthy && (s.pushed == nil || *s.pushed != want || s.configHash != want.hash)
}

type failoverTransition struct {
	demotedScheds          []string
	promotedScheds         []string
	reachableDemotedScheds []string
}

type pushJob struct {
	name string
	role domain.DaemonRole
	url  string
	req  rpc.PushConfigRequest
	want pushedConfig
}

func (d *Daemon) heartbeatLeaseTTL() time.Duration {
	return max(3*d.opts.HeartbeatInterval, d.opts.LeaseTTL, 15*time.Second)
}

func (d *Daemon) pushTimeout() time.Duration {
	timeout := max(minPushTimeout, 2*d.opts.LeaseTTL)
	if timeout > maxPushTimeout {
		timeout = maxPushTimeout
	}
	return timeout
}

func (d *Daemon) handleLeaseRenewalFailure(stillHeld bool, actualEpoch int64) {
	if !stillHeld {
		d.heldLease.Store(false)
		d.mu.Lock()
		d.canonicalSyncPending = false
		d.setActiveLocked(false)
		d.clearPushedMarkersLocked()
		d.mu.Unlock()
		return
	}
	d.heldLease.Store(true)
	d.leaderEpoch.Store(actualEpoch)
	d.mu.Lock()
	d.clearPushedMarkersLocked()
	d.mu.Unlock()
}

// startLeaseRenewer keeps the distributed arbiter leader lease renewed in the background
// at LeaseTTL/3 for the duration of an active Reconcile cycle. If renewal ever fails or
// the lease epoch changes, it immediately cancels the returned context so in-flight RPCs
// (including long-running PushConfig transfers) abort cleanly without waiting for pushTimeout.
func (d *Daemon) startLeaseRenewer(ctx context.Context, expectedEpoch int64) (context.Context, func()) {
	if d.leaseStore == nil {
		return ctx, func() {}
	}
	recCtx, cancel := context.WithCancel(ctx)
	interval := max(d.opts.LeaseTTL/3, time.Millisecond)
	renewTimeout := min(max(d.opts.LeaseTTL/2, 20*time.Millisecond), 5*time.Second)

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-recCtx.Done():
				return
			case <-ticker.C:
				rCtx, rCancel := context.WithTimeout(recCtx, renewTimeout)
				lease, ok, err := d.leaseStore.AcquireOrRenewLease(rCtx, arbiterLeaderLeaseKey, d.opts.Name, d.opts.LeaseTTL)
				rCancel()
				if err == nil && ok && lease.Epoch > 0 && (expectedEpoch <= 0 || lease.Epoch == expectedEpoch) {
					d.heldLease.Store(true)
					continue
				}
				// Ignore cancellation triggered by normal Reconcile completion or caller ctx shutdown.
				if recCtx.Err() != nil {
					return
				}
				select {
				case <-stopCh:
					return
				default:
				}
				switch {
				case err != nil:
					d.logger.Warn("background arbiter leader lease renewal failed; canceling reconcile", "err", err)
					d.handleLeaseRenewalFailure(false, 0)
				case !ok || lease.Epoch <= 0:
					d.logger.Warn("background arbiter leader lease lost; canceling reconcile",
						"expected_epoch", expectedEpoch, "actual_epoch", lease.Epoch)
					d.handleLeaseRenewalFailure(false, lease.Epoch)
				default:
					d.logger.Warn("background arbiter leader lease epoch changed; canceling reconcile",
						"expected_epoch", expectedEpoch, "actual_epoch", lease.Epoch)
					d.handleLeaseRenewalFailure(true, lease.Epoch)
				}
				cancel()
				return
			}
		}
	}()

	stop := func() {
		close(stopCh)
		cancel()
		<-doneCh
	}
	return recCtx, stop
}

func (d *Daemon) releaseLeaderLease(ctx context.Context) {
	if d.leaseStore == nil || !d.heldLease.Swap(false) {
		return
	}
	d.mu.Lock()
	d.setActiveLocked(false)
	d.clearPushedMarkersLocked()
	d.mu.Unlock()

	relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLeaseReleaseTime)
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
	hostRoutes   map[string]string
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
	recCtx, stopRenewer := d.startLeaseRenewer(ctx, d.leaderEpoch.Load())
	defer stopRenewer()

	if !d.syncCanonicalIfPending(recCtx, promotedToLeader) {
		return
	}

	outcomes := d.pingPeers(recCtx)
	if recCtx.Err() != nil {
		return
	}
	leaderEpoch, failover, demoteJobs := d.applyPingOutcomes(outcomes)
	if !d.executePhase1Demotions(recCtx, demoteJobs, leaderEpoch) {
		return
	}
	if recCtx.Err() != nil {
		return
	}

	plan := d.planPhase2Pushes(leaderEpoch, failover)
	if recCtx.Err() != nil {
		return
	}
	if len(plan.phase2a) == 0 && len(plan.phase2b) == 0 && len(plan.brokerPushes) == 0 {
		return
	}
	d.executePhase2Pushes(recCtx, leaderEpoch, plan)
}

func (d *Daemon) reconcileLeadership(ctx context.Context) (active, promotedToLeader bool) {
	// HA Leader Election:
	// When a distributed LeaseStore is configured, leadership and leaderEpoch come
	// strictly from AcquireOrRenewLease (never fabricated locally). Standalone single-Arbiter
	// mode (no LeaseStore, Spare=false) is always active.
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
		promotedToLeader = !d.Active()
		if promotedToLeader && !d.seedSchedulerEpoch(ctx) {
			return false, false
		}
		d.mu.Lock()
		d.leaderEpoch.Store(lease.Epoch)
		d.setActiveLocked(true)
		if promotedToLeader {
			d.forgetAssignmentsLocked()
			d.logger.Info("arbiter acquired leader lease", "epoch", lease.Epoch)
		}
		d.mu.Unlock()
		return true, promotedToLeader
	}

	return true, false
}

// seedSchedulerEpoch raises the epoch counter above every epoch ever used for alerts or saved
// state. The counter is only kept in memory: starting again from a lower one would have the
// configuration of this Arbiter refused, or saved state ignored, until it caught up.
func (d *Daemon) seedSchedulerEpoch(ctx context.Context) bool {
	fs, ok := d.opts.Store.(store.FencingEpochStore)
	if !ok {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, d.pingTimeout())
	defer cancel()
	_, recorded, err := fs.MaxFencingEpochs(ctx)
	if err != nil {
		d.logger.Warn("cannot read the recorded scheduler epochs, will retry", "err", err)
		return false
	}
	d.schedulerEpoch.Store(max(d.schedulerEpoch.Load(), recorded))
	return true
}

// forgetAssignmentsLocked is called by a new leader: the previous one may have given the hosts
// to other Schedulers.
func (d *Daemon) forgetAssignmentsLocked() {
	d.clearPushedMarkersLocked()
	for _, sat := range d.satellites {
		sat.epoch = 0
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
		targets = append(targets, pingTarget{
			name:      a.cfg.Name,
			url:       d.peerBaseURL(a.cfg.Name, a.cfg.Address, a.cfg.Port),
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

func (d *Daemon) applyPingOutcomes(outcomes []pingOutcome) (leaderEpoch int64, failover failoverTransition, demoteJobs []pushJob) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.clk.Now()
	schedEpoch, seenLeaderEpoch := d.schedulerEpoch.Load(), int64(1)
	for _, oc := range outcomes {
		if oc.err == nil {
			schedEpoch = max(schedEpoch, oc.resp.SchedulerEpoch)
		}
		if oc.isArbiter {
			d.applyArbiterOutcomeLocked(oc, now)
			continue
		}
		if oc.err == nil {
			seenLeaderEpoch = max(seenLeaderEpoch, oc.resp.LeaderEpoch)
		}
		d.applySatelliteOutcomeLocked(oc, now)
	}
	d.schedulerEpoch.Store(schedEpoch)
	if d.leaseStore == nil && seenLeaderEpoch > d.leaderEpoch.Load() {
		// Without a database, only the satellites remember how far a previous Arbiter counted.
		d.leaderEpoch.Store(seenLeaderEpoch)
	}
	leaderEpoch = d.leaderEpoch.Load()

	failover = d.applyFailoverLocked()
	cfg := d.cfg
	hbLeaseTTL := d.heartbeatLeaseTTL()

	// Ordered 2-phase scheduler failover Phase 1:
	// Push Active=false, Drain=true (with LeaderEpoch + old SchedulerEpoch) to reachable
	// demoted Scheduler(s) FIRST so they stop scheduling while keeping GET /rpc/broks alive,
	// wait max(FailoverDrainDelay, 400ms) for Broker to drain remaining broks, then
	// promote replacements (Phase 2a), finalize demotions / losers (Phase 2b), and update Brokers (Phase 2c).
	if len(failover.reachableDemotedScheds) > 0 {
		demotePeers := d.buildPeerDirectoryLocked(nil, d.placement.hostedRealms, leaderEpoch)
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
					SchedulerEpoch:    max(sat.epoch, sat.schedEpoch, 1),
				},
			})
		}
	}
	return leaderEpoch, failover, demoteJobs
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
	if d.leaseStore == nil && oc.resp.LeaderEpoch > d.leaderEpoch.Load() {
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

func (d *Daemon) applySatelliteOutcomeLocked(oc pingOutcome, now time.Time) {
	sat, ok := d.satellites[oc.name]
	if !ok {
		return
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
		return
	}
	wasUnhealthy := !sat.healthy
	restarted := (sat.bootID != "" && oc.resp.BootID != "" && sat.bootID != oc.resp.BootID) ||
		(sat.pushed != nil && sat.pushed.hash != "" && oc.resp.ConfigHash == "")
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
	sat.needsConfig = oc.resp.NeedsConfig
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
			sat.epoch = 0
		}
		sat.clearPushed()
	}
}

// assignEpochsLocked gives a new epoch to the Schedulers whose hosts change hands, and to those
// that report being out of step: just started, or refused by the database because it knows a
// more recent owner.
func (d *Daemon) assignEpochsLocked(failover failoverTransition) {
	changed := make(map[string]bool)
	for _, name := range slices.Concat(failover.demotedScheds, failover.promotedScheds) {
		changed[name] = true
	}
	next := d.schedulerEpoch.Load() + 1
	for name, sat := range d.satellites {
		if sat.cfg.Role != domain.RoleScheduler {
			continue
		}
		outOfStep := sat.healthy && (sat.epoch == 0 || sat.needsConfig || sat.schedEpoch > sat.epoch)
		if changed[name] || outOfStep {
			sat.epoch = next
			sat.needsConfig = false
			d.schedulerEpoch.Store(next)
		}
	}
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

func (d *Daemon) planPhase2Pushes(leaderEpoch int64, failover failoverTransition) phase2Plan {
	d.mu.Lock()
	d.assignEpochsLocked(failover)
	d.mu.Unlock()

	for {
		d.mu.Lock()
		cfg := d.cfg
		hbLeaseTTL := d.heartbeatLeaseTTL()
		schedEpoch := d.schedulerEpoch.Load()
		activeScheds := d.activeSatellitesByRoleLocked(domain.RoleScheduler)
		newHostOwners, hostedRealms := d.hostPlacementLocked(activeScheds)
		placementScheds := slices.Clone(d.placement.schedulers)
		satellitePeers := d.buildPeerDirectoryLocked(nil, hostedRealms, leaderEpoch)

		cacheHit := d.peerCache.valid &&
			d.peerCache.cfg == cfg &&
			d.peerCache.cfgHash == cfg.Hash &&
			d.peerCache.leaderEpoch == leaderEpoch &&
			d.peerCache.schedEpoch == schedEpoch &&
			d.peerCache.arbiterActive == d.active &&
			slices.Equal(d.peerCache.activeScheds, placementScheds) &&
			peerDirectoriesEqual(d.peerCache.satellitePeers, satellitePeers)

		if !cacheHit {
			schedURLs := make(map[string]string, len(activeScheds))
			for _, sc := range activeScheds {
				schedURLs[sc.Name] = d.peerBaseURL(sc.Name, sc.Address, sc.Port)
			}
			arbActive := d.active
			d.mu.Unlock()

			// Build HostRoutes and compute JSON hashes strictly OUTSIDE d.mu.Lock().
			hostRoutes := make(map[string]string, len(newHostOwners))
			for host, owner := range newHostOwners {
				hostRoutes[host] = schedURLs[owner]
			}
			fullPeers := satellitePeers
			fullPeers.HostRoutes = hostRoutes

			fullPeersHash := hashPeerDirectory(fullPeers)
			satellitePeersHash := hashPeerDirectory(satellitePeers)
			schedulerPeersHash := hashPeerDirectory(schedulerPeers(satellitePeers))

			d.mu.Lock()
			if d.cfg != cfg {
				// Concurrent Reload swapped d.cfg while hashing outside the lock; retry with new cfg.
				d.mu.Unlock()
				continue
			}
			if arbActive && !d.active {
				// Background lease renewer stepped us down while hashing outside the lock.
				d.mu.Unlock()
				return phase2Plan{}
			}
			d.peerCache = peerDirCache{
				valid:              true,
				cfg:                cfg,
				cfgHash:            cfg.Hash,
				leaderEpoch:        leaderEpoch,
				schedEpoch:         schedEpoch,
				arbiterActive:      arbActive,
				activeScheds:       placementScheds,
				hostRoutes:         hostRoutes,
				fullPeers:          fullPeers,
				satellitePeers:     satellitePeers,
				fullPeersHash:      fullPeersHash,
				satellitePeersHash: satellitePeersHash,
				schedulerPeersHash: schedulerPeersHash,
				hashComputations:   d.peerCache.hashComputations + 1,
			}
		}

		hostRoutes := d.peerCache.hostRoutes
		fullPeers := d.peerCache.fullPeers
		satPeers := d.peerCache.satellitePeers
		fullPeersHash := d.peerCache.fullPeersHash
		satellitePeersHash := d.peerCache.satellitePeersHash
		schedulerPeersHash := d.peerCache.schedulerPeersHash
		sole := d.opts.SingleInstance && d.countSchedulersLocked() == 1
		slicesOf := sync.OnceValue(func() map[string]domain.RealmConfigSlice { return cfg.BuildDispatchPlan(activeScheds) })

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

		out := phase2Plan{hostRoutes: hostRoutes, lostTo: lostTo}
		for _, name := range satNames {
			sat := d.satellites[name]
			var (
				rolePeers     rpc.PeerDirectory
				rolePeersHash string
			)
			switch sat.cfg.Role {
			case domain.RoleBroker, domain.RoleReceiver:
				rolePeers = fullPeers
				rolePeersHash = fullPeersHash
			case domain.RoleScheduler:
				rolePeers = satPeers
				rolePeersHash = schedulerPeersHash
			default:
				rolePeers = satPeers
				rolePeersHash = satellitePeersHash
			}
			want := pushedConfig{
				hash:        cfg.Hash,
				peersHash:   rolePeersHash,
				active:      sat.active,
				leaderEpoch: leaderEpoch,
				schedEpoch:  schedEpoch,
			}
			rebalanced := false
			if sat.cfg.Role == domain.RoleScheduler {
				want.schedEpoch, want.sole = sat.epoch, sole
				rebalanced = sat.healthy && (gainedScheds[name] || lostScheds[name])
			}
			if !rebalanced && !sat.needsPush(want) {
				continue
			}
			req := rpc.PushConfigRequest{
				ConfigHash:        cfg.Hash,
				Active:            sat.active,
				Drain:             false,
				Modules:           cloneModuleNames(sat.cfg.Modules),
				Peers:             rolePeers,
				HeartbeatLeaseTTL: hbLeaseTTL,
				LeaderEpoch:       want.leaderEpoch,
				SchedulerEpoch:    want.schedEpoch,
				SoleScheduler:     want.sole,
			}
			if sat.cfg.Role == domain.RoleScheduler && sat.active {
				if slice, ok := slicesOf()[sat.cfg.Name]; ok {
					sl := slice
					req.Slice = &sl
				}
			}
			job := pushJob{
				name: sat.cfg.Name,
				role: sat.cfg.Role,
				url:  d.peerBaseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
				req:  req,
				want: want,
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
		d.mu.Unlock()
		return out
	}
}

func (d *Daemon) countSchedulersLocked() int {
	n := 0
	for _, sat := range d.satellites {
		if sat.cfg.Role == domain.RoleScheduler {
			n++
		}
	}
	return n
}

// schedulerPeers is the part of the directory a Scheduler uses: where to read saved state.
func schedulerPeers(all rpc.PeerDirectory) rpc.PeerDirectory {
	out := rpc.PeerDirectory{BrokerURL: all.BrokerURL, Brokers: slices.Clone(all.Brokers)}
	for i := range out.Brokers {
		out.Brokers[i].LeaderEpoch, out.Brokers[i].SchedulerEpoch = 0, 0
	}
	return out
}

func allSucceeded(flags []bool) bool {
	for _, ok := range flags {
		if !ok {
			return false
		}
	}
	return true
}

func (d *Daemon) executePhase2Pushes(ctx context.Context, leaderEpoch int64, plan phase2Plan) {
	failedGainers := make(map[string]bool)
	allOK := true

	// Phase 2a: push FIRST to Schedulers that are gaining hosts so they hydrate
	// retained state from Broker before any losing Scheduler issues a Postgres DELETE.
	if len(plan.phase2a) > 0 {
		if ctx.Err() != nil || !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
			return
		}
		ok2a, _ := d.executePushJobs(ctx, plan.phase2a)
		if ctx.Err() != nil {
			return
		}
		d.recordSucceededPushes(plan.phase2a, ok2a)
		for i, ok := range ok2a {
			if !ok {
				failedGainers[plan.phase2a[i].name] = true
				allOK = false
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
					allOK = false
					continue
				}
			}
			runnable2b = append(runnable2b, job)
		}
		if len(runnable2b) > 0 {
			if ctx.Err() != nil || !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
				return
			}
			ok2b, _ := d.executePushJobs(ctx, runnable2b)
			if ctx.Err() != nil {
				return
			}
			d.recordSucceededPushes(runnable2b, ok2b)
			if !allSucceeded(ok2b) {
				allOK = false
			}
		}
	}

	// Phase 2c: push to Brokers LAST (after drain completes and all Schedulers synced).
	if len(plan.brokerPushes) > 0 {
		if len(failedGainers) > 0 {
			d.logger.Warn("deferring broker push until failed phase 2a scheduler(s) sync")
			return
		}
		if ctx.Err() != nil || !d.verifyLeaderLeaseBeforePush(ctx, leaderEpoch) {
			return
		}
		okBrk, _ := d.executePushJobs(ctx, plan.brokerPushes)
		if ctx.Err() != nil {
			return
		}
		d.recordSucceededPushes(plan.brokerPushes, okBrk)
		if !allSucceeded(okBrk) {
			allOK = false
		}
	}

	if allOK && plan.hostRoutes != nil && ctx.Err() == nil {
		d.mu.Lock()
		if d.active {
			d.hostRoutes = plan.hostRoutes
		}
		d.mu.Unlock()
	}
}

func (d *Daemon) recordSucceededPushes(jobs []pushJob, succeeded []bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.active {
		return
	}
	for i, p := range jobs {
		if !succeeded[i] {
			continue
		}
		if sat, ok := d.satellites[p.name]; ok {
			sat.pushed = &p.want
			sat.configHash = p.req.ConfigHash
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
// and demotes excess spares when primaries recover. Schedulers that nobody can replace keep
// their role even when they do not answer: they may well be working, and taking their hosts
// away would only stop them.
func (d *Daemon) applyFailoverLocked() failoverTransition {
	var res failoverTransition
	want := make(map[string]bool, len(d.satellites))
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
			if m.cfg.Spare {
				want[m.cfg.Name] = promoteSpares[m.cfg.Name]
			} else {
				want[m.cfg.Name] = primaryWantActive[m.cfg.Name]
			}
		}
	}

	for _, k := range groupKeys {
		// Compute schedulerLeft per realm-pool: never demote a realm's sole Scheduler
		// just because a disjoint sibling realm's Scheduler is alive. Only demote when
		// another healthy Scheduler exists in the same realm or an ancestor realm.
		if k.role == domain.RoleScheduler && !d.hasServingSchedulerLocked(k.realm, func(sat *satState) bool {
			return sat.healthy && want[sat.cfg.Name]
		}) {
			continue
		}
		for _, m := range groups[k] {
			wantActive := want[m.cfg.Name]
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
			}
		}
	}
	return res
}

func (d *Daemon) normalizedRealmLocked(realm string) string {
	if realm != "" {
		return realm
	}
	if d.cfg != nil && d.cfg.DefaultRealm != "" {
		return d.cfg.DefaultRealm
	}
	return "All"
}

// realmAncestorsLocked returns realm itself plus all ancestor realms reachable via
// realm_members (and the built-in catch-all "All" realm, matching config.CompiledConfig dispatch).
func (d *Daemon) realmAncestorsLocked(realm string) map[string]bool {
	defaultRealm := "All"
	if d.cfg != nil && d.cfg.DefaultRealm != "" {
		defaultRealm = d.cfg.DefaultRealm
	}
	target := d.normalizedRealmLocked(realm)
	ancestors := map[string]bool{target: true}
	if d.cfg == nil {
		ancestors["All"] = true
		return ancestors
	}
	parents := make(map[string][]string, len(d.cfg.Realms))
	for parent, r := range d.cfg.Realms {
		for _, child := range r.RealmMembers {
			parents[child] = append(parents[child], parent)
		}
	}
	for queue := []string{target}; len(queue) > 0; queue = queue[1:] {
		cur := queue[0]
		for _, p := range parents[cur] {
			if !ancestors[p] {
				ancestors[p] = true
				queue = append(queue, p)
			}
		}
	}
	if strings.EqualFold(defaultRealm, "All") {
		ancestors[defaultRealm] = true
	}
	ancestors["All"] = true
	return ancestors
}

func (d *Daemon) hasServingSchedulerLocked(realm string, eligible func(*satState) bool) bool {
	ancestors := d.realmAncestorsLocked(realm)
	for _, sat := range d.satellites {
		if sat.cfg.Role != domain.RoleScheduler || !eligible(sat) {
			continue
		}
		if ancestors[d.normalizedRealmLocked(sat.cfg.Realm)] {
			return true
		}
	}
	return false
}

func (d *Daemon) activeSatellitesByRoleLocked(role domain.DaemonRole) []domain.SatelliteConfig {
	var out []domain.SatelliteConfig
	for _, sat := range d.satellites {
		if sat.cfg.Role == role && sat.active && sat.healthy {
			out = append(out, sat.cfg)
		}
	}
	if role == domain.RoleScheduler {
		// Retain any active-but-unreachable Scheduler whose realm has no healthy active
		// serving Scheduler in its own realm or an ancestor realm, so its hosts remain
		// routed to it instead of going unassigned during an Arbiter-only partition.
		for _, sat := range d.satellites {
			if sat.cfg.Role == role && sat.active && !sat.healthy &&
				!d.hasServingSchedulerLocked(sat.cfg.Realm, func(s *satState) bool { return s.active && s.healthy }) {
				out = append(out, sat.cfg)
			}
		}
	} else if len(out) == 0 {
		// Before the first answers, or when none answers and nobody can replace them.
		for _, sat := range d.satellites {
			if sat.cfg.Role == role && sat.active {
				out = append(out, sat.cfg)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (d *Daemon) buildPeerDirectoryLocked(hostRoutes map[string]string, hostedRealms map[string][]string, leaderEpoch int64) rpc.PeerDirectory {
	schedEpoch := d.schedulerEpoch.Load()
	var routesCopy map[string]string
	if len(hostRoutes) > 0 {
		routesCopy = make(map[string]string, len(hostRoutes))
		for k, v := range hostRoutes {
			routesCopy[k] = v
		}
	}
	dir := rpc.PeerDirectory{
		ArbiterURL: d.peerBaseURL(d.opts.Name, d.opts.Address, d.opts.Port),
		HostRoutes: routesCopy,
	}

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
			// One that nobody replaces stays the one to ask, even if the Arbiter cannot reach it.
			ep.Active = sat.active && (sat.healthy || sat.everHealthy)
			ep.SchedulerEpoch = sat.epoch
			if hr := hostedRealms[sat.cfg.Name]; len(hr) > 0 {
				ep.HostedRealms = slices.Clone(hr)
			}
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
		case domain.RoleArbiter:
			// Peer arbiters are tracked in d.arbiters and populated above.
		default:
			// Ignore unknown roles.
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

func peerDirectoriesEqual(a, b rpc.PeerDirectory) bool {
	return a.ArbiterURL == b.ArbiterURL &&
		a.BrokerURL == b.BrokerURL &&
		peerEndpointSlicesEqual(a.Arbiters, b.Arbiters) &&
		peerEndpointSlicesEqual(a.Schedulers, b.Schedulers) &&
		peerEndpointSlicesEqual(a.Pollers, b.Pollers) &&
		peerEndpointSlicesEqual(a.Reactionners, b.Reactionners) &&
		peerEndpointSlicesEqual(a.Brokers, b.Brokers) &&
		peerEndpointSlicesEqual(a.Receivers, b.Receivers)
}

func peerEndpointSlicesEqual(a, b []rpc.PeerEndpoint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !peerEndpointsEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func peerEndpointsEqual(a, b rpc.PeerEndpoint) bool {
	return a.Name == b.Name &&
		a.Role == b.Role &&
		a.Realm == b.Realm &&
		a.Address == b.Address &&
		a.Port == b.Port &&
		a.Scheme == b.Scheme &&
		a.Spare == b.Spare &&
		a.Active == b.Active &&
		a.LeaderEpoch == b.LeaderEpoch &&
		a.SchedulerEpoch == b.SchedulerEpoch &&
		slices.Equal(a.HostedRealms, b.HostedRealms) &&
		slices.Equal(a.Modules, b.Modules)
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

func (d *Daemon) detachReconcileContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), max(defaultRPCTimeout, d.pushTimeout()))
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
