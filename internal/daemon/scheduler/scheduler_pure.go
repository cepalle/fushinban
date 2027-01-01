// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// Pure functional decision helpers extracted from lock-held scheduler methods.
// None of these functions acquire locks, mutate inputs, record metrics, or log.

type freshnessEvalInput struct {
	now                  time.Time
	activatedAt          time.Time
	startedAt            time.Time
	freshHosts           []string
	freshSvcs            []domain.ServiceKey
	hostCfg              map[string]domain.Host
	hosts                map[string]*domain.HostStatus
	svcCfg               map[domain.ServiceKey]domain.Service
	svcs                 map[domain.ServiceKey]*domain.ServiceStatus
	lastFreshnessTrigger map[checkKey]time.Time
	queuedKeys           map[checkKey]*scheduledItem
	leased               map[checkKey]int          // O(1) active lease counts maintained by checkQueue
	inflight             map[string]*inflightLease // legacy fallback when leased is nil
}

type freshnessCandidate struct {
	key   checkKey
	realm string
}

// evaluateFreshnessCandidates decides which hosts and services are due for an active
// freshness check. It performs zero heap allocations when no candidate is stale or when
// in.leased is supplied directly.
func evaluateFreshnessCandidates(in *freshnessEvalInput) []freshnessCandidate {
	if in == nil || (len(in.freshHosts) == 0 && len(in.freshSvcs) == 0) {
		return nil
	}
	baseRef := in.activatedAt
	if baseRef.IsZero() {
		baseRef = in.startedAt
	}

	var (
		inflightBuilt bool
		inflightKeys  map[checkKey]struct{}
		due           []freshnessCandidate
	)
	isLeased := func(key checkKey) bool {
		if in.leased != nil {
			return in.leased[key] > 0
		}
		if len(in.inflight) == 0 {
			return false
		}
		if !inflightBuilt {
			inflightBuilt = true
			inflightKeys = buildInflightKeySet(in.inflight)
		}
		_, ok := inflightKeys[key]
		return ok
	}

	for _, name := range in.freshHosts {
		cfg, okC := in.hostCfg[name]
		st, okS := in.hosts[name]
		if !okC || !okS || st == nil || cfg.BPRule != "" || !cfg.CheckFreshness || cfg.FreshnessThreshold <= 0 || cfg.CheckCommand == "" {
			continue
		}
		key := makeCheckKey(domain.ObjectHost, name, "")
		if !freshnessStaleAndUnthrottled(in.now, baseRef, st.LastCheck, cfg.FreshnessThreshold, key, in.lastFreshnessTrigger, in.queuedKeys) {
			continue
		}
		if isLeased(key) {
			continue
		}
		due = append(due, freshnessCandidate{key: key, realm: cfg.Realm})
	}

	for _, sk := range in.freshSvcs {
		cfg, okC := in.svcCfg[sk]
		st, okS := in.svcs[sk]
		if !okC || !okS || st == nil || cfg.BPRule != "" || !cfg.CheckFreshness || cfg.FreshnessThreshold <= 0 || cfg.CheckCommand == "" {
			continue
		}
		key := makeCheckKey(domain.ObjectService, sk.HostName, sk.Description)
		if !freshnessStaleAndUnthrottled(in.now, baseRef, st.LastCheck, cfg.FreshnessThreshold, key, in.lastFreshnessTrigger, in.queuedKeys) {
			continue
		}
		if isLeased(key) {
			continue
		}
		due = append(due, freshnessCandidate{key: key, realm: cfg.Realm})
	}

	return due
}

func freshnessStaleAndUnthrottled(
	now, baseRef time.Time,
	lastCheck *time.Time,
	threshold time.Duration,
	key checkKey,
	lastTrigger map[checkKey]time.Time,
	queued map[checkKey]*scheduledItem,
) bool {
	ref := baseRef
	if lastCheck != nil && !lastCheck.IsZero() {
		ref = *lastCheck
	}
	if now.Sub(ref) <= threshold {
		return false
	}
	if last, ok := lastTrigger[key]; ok && now.Sub(last) < threshold {
		return false
	}
	if q, ok := queued[key]; ok && q != nil && !q.dueAt.After(now) {
		return false
	}
	return true
}

func buildInflightKeySet(inflight map[string]*inflightLease) map[checkKey]struct{} {
	keys := make(map[checkKey]struct{}, len(inflight))
	for _, lease := range inflight {
		if lease == nil {
			continue
		}
		keys[makeCheckKey(lease.req.ObjectType, lease.req.HostName, lease.req.ServiceDesc)] = struct{}{}
	}
	return keys
}

// hostTermFromMap returns the positive ownership term for host, or -1 when unknown.
func hostTermFromMap(terms map[string]int64, host string) int64 {
	if term := terms[host]; term > 0 {
		return term
	}
	return -1
}

type claimReconcileInput struct {
	batch       []*queuedAlert
	claims      domain.OutboxClaims
	claimErr    error
	steppedDown bool
	ctxCanceled bool
	now         time.Time
	ownedTerms  map[string]int64
}

type claimRequeue struct {
	alert        *queuedAlert
	notBefore    time.Time
	hasNotBefore bool
}

type claimOutcomePlan struct {
	handOver       []*queuedAlert
	requeue        []claimRequeue
	registerOps    []registerOp
	alreadyHandled []*queuedAlert
	markDisowned   bool
	recordClaimErr bool
}

// planClaimOutcomes computes the post-claim reconciliation plan for a popped alert batch
// without mutating daemon state, alert structs, metrics, or logging.
func planClaimOutcomes(in *claimReconcileInput) claimOutcomePlan {
	var plan claimOutcomePlan
	if in == nil || len(in.batch) == 0 {
		if in != nil && in.claimErr != nil && !errors.Is(in.claimErr, errRegisterUnavailable) {
			plan.recordClaimErr = true
		}
		return plan
	}
	if in.claimErr != nil {
		// The register may have granted the claim without managing to tell. It does not matter:
		// nothing was handed over, and the next claim is for the next attempt.
		plan.recordClaimErr = !errors.Is(in.claimErr, errRegisterUnavailable)
		if !in.steppedDown {
			plan.requeue = make([]claimRequeue, 0, len(in.batch))
			for _, a := range in.batch {
				if a != nil {
					plan.requeue = append(plan.requeue, claimRequeue{alert: a})
				}
			}
		}
		return plan
	}

	granted := stringSet(in.claims.Granted)
	notOwned := stringSet(in.claims.NotOwned)
	for _, a := range in.batch {
		if a == nil {
			continue
		}
		id := a.id()
		switch {
		case granted[id] && in.steppedDown:
			// Whoever owns the host now finds it pending again.
			plan.registerOps = append(plan.registerOps, registerOp{
				kind:        opRetry,
				id:          id,
				attempt:     a.entry.Attempts,
				reason:      "scheduler stepped down",
				nextAttempt: in.now,
			})
		case granted[id] && in.ctxCanceled:
			// The Reactionner hung up before getting the answer.
			plan.requeue = append(plan.requeue, claimRequeue{alert: a})
		case granted[id]:
			plan.handOver = append(plan.handOver, a)
		case notOwned[id] && !in.steppedDown && a.entry.HostTerm == hostTermFromMap(in.ownedTerms, a.entry.Request.HostName):
			// Either this Scheduler is being replaced, and it is about to be told so, or it
			// gets the host back with a new term.
			plan.markDisowned = true
			plan.requeue = append(plan.requeue, claimRequeue{
				alert:        a,
				notBefore:    in.now.Add(notOwnedRetryDelay),
				hasNotBefore: true,
			})
		default:
			plan.alreadyHandled = append(plan.alreadyHandled, a)
		}
	}
	return plan
}

// resultMatchesLease reports whether res answers lease, guarding against request-ID reuse
// across restarts while allowing up to clockSkew backward drift on the Poller's clock.
func resultMatchesLease(res *domain.CheckResult, lease *inflightLease, clockSkew time.Duration) bool {
	return lease != nil &&
		lease.req.ObjectType == res.ObjectType &&
		lease.req.HostName == res.HostName &&
		lease.req.ServiceDesc == res.ServiceDesc &&
		!res.CheckTime.Before(lease.leasedAt.Add(-clockSkew))
}

// partitionReplayedResults splits replayed check results into onTime (passive checks or
// active checks backed by a matching live lease) and late (stale/unleased active checks
// whose state must not overwrite current status and only perfdata should be retained).
// Non-host ObjectType values are normalized to ObjectService. Neither results nor inflight
// is mutated.
func partitionReplayedResults(results []domain.CheckResult, inflight map[string]*inflightLease, clockSkew time.Duration) (onTime, late []domain.CheckResult) {
	for _, res := range results {
		if res.ObjectType != domain.ObjectHost {
			res.ObjectType = domain.ObjectService
		}
		if res.Passive || resultMatchesLease(&res, inflight[res.RequestID], clockSkew) {
			onTime = append(onTime, res)
		} else {
			late = append(late, res)
		}
	}
	return onTime, late
}

// computeHostTopoDepth computes the topological parent depth of every host in hostCfg
// (0 for root hosts without in-slice parents, 1+max(parent depth) for descendants).
// Cycles are broken safely without recursing infinitely.
func computeHostTopoDepth(sortedHosts []string, hostCfg map[string]domain.Host) map[string]int {
	if len(sortedHosts) == 0 {
		return nil
	}
	depth := make(map[string]int, len(sortedHosts))
	visiting := make(map[string]bool)
	var visit func(name string) int
	visit = func(name string) int {
		if d, ok := depth[name]; ok {
			return d
		}
		if visiting[name] {
			return 0
		}
		visiting[name] = true
		maxParent := -1
		if cfg, ok := hostCfg[name]; ok {
			for _, p := range cfg.Parents {
				if p == name {
					continue
				}
				if _, exists := hostCfg[p]; !exists {
					continue
				}
				if pd := visit(p); pd > maxParent {
					maxParent = pd
				}
			}
		}
		delete(visiting, name)
		d := maxParent + 1
		depth[name] = d
		return d
	}
	for _, name := range sortedHosts {
		visit(name)
	}
	return depth
}

// sortUnplannedChecks orders initial/unplanned checks so hosts run before services and
// parent hosts run before their children (ascending topological depth, deterministic name tie-break).
func sortUnplannedChecks(unplanned []checkKey, hostDepth map[string]int) {
	slices.SortFunc(unplanned, func(a, b checkKey) int {
		aHost, bHost := a.isHost(), b.isHost()
		if aHost != bHost {
			if aHost {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(hostDepth[a.hostName], hostDepth[b.hostName]),
			cmp.Compare(a.hostName, b.hostName),
			cmp.Compare(a.svcDesc, b.svcDesc),
		)
	})
}

// hasPendingActiveParent reports whether hostName cannot yet be distinguished between
// DOWN and UNREACHABLE because every parent is either already in a problem state or is
// still PENDING with an active check scheduled in an active check period (with at least
// one parent still PENDING).
func hasPendingActiveParent(
	hostName string,
	hostCfg map[string]domain.Host,
	hosts map[string]*domain.HostStatus,
	activePeriod func(string) bool,
) bool {
	cfg, ok := hostCfg[hostName]
	if !ok || len(cfg.Parents) == 0 {
		return false
	}
	hasPending := false
	for _, parent := range cfg.Parents {
		if parent == hostName {
			continue
		}
		pCfg, okC := hostCfg[parent]
		pSt, okS := hosts[parent]
		if !okC || !okS || pSt == nil {
			return false
		}
		if pSt.State.IsProblem() {
			continue
		}
		if pSt.State == domain.HostPending && pSt.ActiveChecksEnabled && pCfg.CheckCommand != "" &&
			(activePeriod == nil || activePeriod(pCfg.CheckPeriod)) {
			hasPending = true
			continue
		}
		// At least one parent is already UP (or passive/inactive), so the host is reachable or parent won't run.
		return false
	}
	return hasPending
}
