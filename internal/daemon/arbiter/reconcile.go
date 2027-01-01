// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	arbiterLeaderLeaseKey   = "arbiter:leader"
	defaultLeaseReleaseTime = 2 * time.Second
	minFailoverDrainDelay   = 400 * time.Millisecond
	minPushTimeout          = 20 * time.Second
	maxPushTimeout          = 60 * time.Second
)

func (d *Daemon) peerURLConfig() peerURLConfig {
	return peerURLConfig{
		tlsEnabled:  d.opts.TLS.Enabled(),
		peerSchemes: d.peerSchemes,
	}
}

func (d *Daemon) peerBaseURL(name, address string, port int) string {
	return d.peerURLConfig().baseURL(name, address, port)
}

func (d *Daemon) heartbeatLeaseTTL() time.Duration {
	return max(3*d.opts.HeartbeatInterval, d.opts.LeaseTTL, 15*time.Second)
}

func (d *Daemon) pushTimeout() time.Duration {
	timeout := min(max(minPushTimeout, 2*d.opts.LeaseTTL), maxPushTimeout)
	return timeout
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

func (d *Daemon) detachReconcileContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), max(defaultRPCTimeout, d.pushTimeout()))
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
		}
		d.mu.Unlock()
		if promotedToLeader {
			d.logger.Info("arbiter acquired leader lease", "epoch", lease.Epoch)
		}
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
		if s.cfg.Passive {
			continue // passive DMZ satellites check in outbound via POST /rpc/satellite/checkin
		}
		targets = append(targets, pingTarget{
			name:        s.cfg.Name,
			url:         d.peerBaseURL(s.cfg.Name, s.cfg.Address, s.cfg.Port),
			dataTimeout: s.cfg.DataTimeout,
		})
	}
	for _, a := range d.arbiters {
		targets = append(targets, pingTarget{
			name:        a.cfg.Name,
			url:         d.peerBaseURL(a.cfg.Name, a.cfg.Address, a.cfg.Port),
			isArbiter:   true,
			dataTimeout: a.cfg.DataTimeout,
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
			pCtx, pCancel := context.WithTimeout(gCtx, effectiveSatelliteTimeout(pingTO, t.dataTimeout))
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

func (d *Daemon) applyArbiterOutcomeLocked(oc pingOutcome, now time.Time) {
	arb, ok := d.arbiters[oc.name]
	if !ok {
		return
	}
	res := applyArbiterPingOutcome(*arb, oc, d.opts.MaxMissed, now)
	*arb = res.state
	if d.leaseStore == nil && res.seenLeaderEpoch > d.leaderEpoch.Load() {
		d.leaderEpoch.Store(res.seenLeaderEpoch)
		d.clearPushedMarkersLocked()
	}
}

func (d *Daemon) applyPingOutcomes(outcomes []pingOutcome) (leaderEpoch int64, failover failoverTransition, demoteJobs []pushJob) {
	now := d.clk.Now()
	hbLeaseTTL := d.heartbeatLeaseTTL()
	urls := d.peerURLConfig()

	var (
		pingEvents     []satPingEvent
		failoverEvents []roleChangeEvent
		demoteSnap     struct {
			cfgHash        string
			selfActive     bool
			schedulerEpoch int64
			arbiters       map[string]satState
			satellites     map[string]satState
			hostedRealms   map[string][]string
		}
	)

	d.mu.Lock()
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
		if sat, ok := d.satellites[oc.name]; ok {
			res := applySatellitePingOutcome(*sat, oc, d.opts.MaxMissed, now)
			*sat = res.state
			if res.event.kind != satPingEventNone {
				pingEvents = append(pingEvents, res.event)
			}
		}
	}
	d.schedulerEpoch.Store(schedEpoch)
	if d.leaseStore == nil && seenLeaderEpoch > d.leaderEpoch.Load() {
		// Without a database, only the satellites remember how far a previous Arbiter counted.
		d.leaderEpoch.Store(seenLeaderEpoch)
	}
	leaderEpoch = d.leaderEpoch.Load()

	// Expire passive DMZ satellites whose outbound check-in heartbeat has gone stale.
	passiveExpiry := max(time.Duration(d.opts.MaxMissed)*d.opts.HeartbeatInterval, 15*time.Second)
	for _, sat := range d.satellites {
		if !sat.cfg.Passive {
			continue
		}
		limit := passiveExpiry
		if sat.cfg.DataTimeout > limit {
			limit = sat.cfg.DataTimeout
		}
		if sat.healthy && !sat.info.LastHeartbeat.IsZero() && now.Sub(sat.info.LastHeartbeat) > limit {
			sat.healthy = false
			sat.healthyStreak = 0
			sat.missed = d.opts.MaxMissed
		}
	}

	satsSnap := snapshotSatStates(d.satellites)
	nextSats, failover, failoverEvents := evaluateFailover(satsSnap, d.cfg, d.opts.MaxMissed)
	for _, ev := range failoverEvents {
		if sat, ok := d.satellites[ev.name]; ok {
			*sat = nextSats[ev.name]
		}
	}

	if len(failover.reachableDemotedScheds) > 0 {
		demoteSnap.cfgHash = d.cfg.Hash
		demoteSnap.selfActive = d.active
		demoteSnap.schedulerEpoch = schedEpoch
		demoteSnap.arbiters = snapshotSatStates(d.arbiters)
		demoteSnap.satellites = nextSats
		demoteSnap.hostedRealms = d.placement.hostedRealms
	}
	d.mu.Unlock()

	d.logPingEvents(pingEvents)
	d.logRoleChangeEvents(failoverEvents)

	// Ordered 2-phase scheduler failover Phase 1:
	// Push Active=false, Drain=true (with LeaderEpoch + old SchedulerEpoch) to reachable
	// demoted Scheduler(s) FIRST so they stop scheduling while keeping GET /rpc/broks alive,
	// wait max(FailoverDrainDelay, 400ms) for Broker to drain remaining broks, then
	// promote replacements (Phase 2a), finalize demotions / losers (Phase 2b), and update Brokers (Phase 2c).
	if len(failover.reachableDemotedScheds) > 0 {
		demotePeers := buildPeerDirectory(peerDirInput{
			selfName:       d.opts.Name,
			selfAddress:    d.opts.Address,
			selfPort:       d.opts.Port,
			selfSpare:      d.opts.Spare,
			selfActive:     demoteSnap.selfActive,
			urls:           urls,
			arbiters:       demoteSnap.arbiters,
			satellites:     demoteSnap.satellites,
			hostedRealms:   demoteSnap.hostedRealms,
			leaderEpoch:    leaderEpoch,
			schedulerEpoch: demoteSnap.schedulerEpoch,
		})
		demoteJobs = buildPhase1DemoteJobs(
			failover.reachableDemotedScheds,
			demoteSnap.satellites,
			demoteSnap.cfgHash,
			demotePeers,
			hbLeaseTTL,
			leaderEpoch,
			urls,
		)
	}
	return leaderEpoch, failover, demoteJobs
}

func (d *Daemon) logPingEvents(events []satPingEvent) {
	for _, ev := range events {
		switch ev.kind {
		case satPingEventUnreachable:
			d.logger.Warn("satellite unreachable", "satellite", ev.satellite, "role", ev.role, "missed", ev.missed)
		case satPingEventRestarted:
			d.logger.Info("detected satellite restart; clearing pushed markers for re-sync",
				"satellite", ev.satellite, "role", ev.role, "boot_id", ev.bootID)
		case satPingEventNone:
		}
	}
}

func (d *Daemon) logRoleChangeEvents(events []roleChangeEvent) {
	for _, ev := range events {
		d.logger.Info("satellite role state changed",
			"satellite", ev.name, "role", ev.role, "realm", ev.realm, "spare", ev.spare, "active", ev.active)
	}
}

func (d *Daemon) assignEpochsLocked(failover failoverTransition) {
	curEpoch := d.schedulerEpoch.Load()
	res := assignSchedulerEpochsAt(snapshotSatStates(d.satellites), curEpoch, failover, d.clk.Now(), d.opts.HeartbeatInterval)
	for name, ep := range res.updated {
		if sat, ok := d.satellites[name]; ok {
			nextSat := res.satellites[name]
			sat.epoch = ep
			sat.needsConfig = false
			sat.needsConfigStreak = nextSat.needsConfigStreak
			sat.needsConfigRetryAt = nextSat.needsConfigRetryAt
		}
	}
	if res.schedulerEpoch != curEpoch {
		d.schedulerEpoch.Store(res.schedulerEpoch)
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

type phase2Snapshot struct {
	cfg            *config.CompiledConfig
	active         bool
	schedEpoch     int64
	satellites     map[string]satState
	arbiters       map[string]satState
	prevHostOwners map[string]string
	placement      hostPlacement
	peerCache      peerDirCache
}

func (d *Daemon) snapshotPhase2State(assignEpochs bool, failover failoverTransition) phase2Snapshot {
	d.mu.Lock()
	defer d.mu.Unlock()

	if assignEpochs {
		d.assignEpochsLocked(failover)
	}
	if !d.active {
		return phase2Snapshot{}
	}
	return phase2Snapshot{
		cfg:            d.cfg,
		active:         d.active,
		schedEpoch:     d.schedulerEpoch.Load(),
		satellites:     snapshotSatStates(d.satellites),
		arbiters:       snapshotSatStates(d.arbiters),
		prevHostOwners: d.pushedHostOwners,
		placement:      d.placement,
		peerCache:      d.peerCache,
	}
}

func (d *Daemon) commitPhase2Caches(
	cfg *config.CompiledConfig,
	leaderEpoch int64,
	schedEpoch int64,
	arbActive bool,
	placementHit bool,
	nextPlacement hostPlacement,
	peerCacheHit bool,
	placementScheds []string,
	peers peerDirBundle,
) (committed, retry bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if !d.active || d.leaderEpoch.Load() != leaderEpoch {
		// Background lease renewer stepped us down or lease epoch changed while computing outside the lock.
		return false, false
	}
	if d.cfg != cfg {
		// Concurrent Reload swapped d.cfg while computing outside the lock; retry with new cfg.
		return false, true
	}
	if !placementHit {
		d.placement = nextPlacement
	}
	if !peerCacheHit {
		d.peerCache = peerDirCache{
			valid:              true,
			cfg:                cfg,
			cfgHash:            cfg.Hash,
			leaderEpoch:        leaderEpoch,
			schedEpoch:         schedEpoch,
			arbiterActive:      arbActive,
			activeScheds:       placementScheds,
			hostRoutes:         peers.hostRoutes,
			fullPeers:          peers.fullPeers,
			satellitePeers:     peers.satellitePeers,
			fullPeersHash:      peers.fullPeersHash,
			satellitePeersHash: peers.satellitePeersHash,
			schedulerPeersHash: peers.schedulerPeersHash,
			hashComputations:   d.peerCache.hashComputations + 1,
		}
	}
	return true, false
}

func (d *Daemon) planPhase2Pushes(leaderEpoch int64, failover failoverTransition) phase2Plan {
	hbLeaseTTL := d.heartbeatLeaseTTL()
	urls := d.peerURLConfig()

	epochsAssigned := false
	for {
		snap := d.snapshotPhase2State(!epochsAssigned, failover)
		epochsAssigned = true
		if !snap.active || snap.cfg == nil {
			return phase2Plan{}
		}

		// Compute placement, peer directory, JSON hashes, host ownership diff, dispatch slices,
		// and push job classification completely OUTSIDE d.mu.
		activeScheds := activeSatellitesByRole(snap.satellites, snap.cfg, domain.RoleScheduler)
		nextPlacement, dispatchWarnings, placementHit := computeHostPlacement(snap.cfg, snap.placement, activeScheds)
		placementScheds := slices.Clone(nextPlacement.schedulers)

		satellitePeers := buildPeerDirectory(peerDirInput{
			selfName:       d.opts.Name,
			selfAddress:    d.opts.Address,
			selfPort:       d.opts.Port,
			selfSpare:      d.opts.Spare,
			selfActive:     snap.active,
			urls:           urls,
			arbiters:       snap.arbiters,
			satellites:     snap.satellites,
			hostedRealms:   nextPlacement.hostedRealms,
			leaderEpoch:    leaderEpoch,
			schedulerEpoch: snap.schedEpoch,
		})

		peerCacheHit := peerDirCacheMatches(
			snap.peerCache,
			snap.cfg,
			leaderEpoch,
			snap.schedEpoch,
			snap.active,
			placementScheds,
			satellitePeers,
		)

		var peers peerDirBundle
		if peerCacheHit {
			peers = peerDirBundleFromCache(snap.peerCache)
		} else {
			peers = computePeerDirBundle(satellitePeers, nextPlacement.owners, activeScheds, urls)
		}

		plan := planPhase2Jobs(phase2PlanInput{
			cfg:            snap.cfg,
			satellites:     snap.satellites,
			activeScheds:   activeScheds,
			prevHostOwners: snap.prevHostOwners,
			newHostOwners:  nextPlacement.owners,
			peers:          peers,
			hbLeaseTTL:     hbLeaseTTL,
			leaderEpoch:    leaderEpoch,
			schedEpoch:     snap.schedEpoch,
			singleInstance: d.opts.SingleInstance,
			urls:           urls,
		})

		if placementHit && peerCacheHit {
			return plan
		}

		committed, retry := d.commitPhase2Caches(
			snap.cfg,
			leaderEpoch,
			snap.schedEpoch,
			snap.active,
			placementHit,
			nextPlacement,
			peerCacheHit,
			placementScheds,
			peers,
		)
		if retry {
			continue
		}
		if !committed {
			return phase2Plan{}
		}
		if !placementHit {
			d.logDispatchWarnings(dispatchWarnings)
		}
		return plan
	}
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
		runnable2b, deferred := filterRunnablePhase2b(plan.phase2b, plan.lostTo, failedGainers)
		for _, def := range deferred {
			d.logger.Warn("deferring scheduler push because gaining scheduler failed in phase 2a",
				"scheduler", def.scheduler, "gainer", def.gainer)
			allOK = false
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
			pCtx, pCancel := context.WithTimeout(ctx, effectiveSatelliteTimeout(pushTO, job.dataTimeout))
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
