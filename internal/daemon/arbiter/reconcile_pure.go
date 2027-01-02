// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

const (
	primaryFailbackHysteresis = 2
	maxNeedsConfigBackoff     = 60 * time.Second
)

func needsConfigBackoff(streak int, base time.Duration) time.Duration {
	if base <= 0 {
		base = 3 * time.Second
	}
	shift := min(max(streak, 1), 5)
	delay := base << shift
	if delay <= 0 || delay > maxNeedsConfigBackoff {
		delay = maxNeedsConfigBackoff
	}
	return delay
}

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
	cfg                domain.SatelliteConfig
	info               domain.DaemonInfo
	active             bool
	healthy            bool
	everHealthy        bool
	healthyStreak      int
	missed             int
	bootID             string
	configHash         string
	leaderEpoch        int64
	schedEpoch         int64
	needsConfig        bool
	needsConfigStreak  int
	needsConfigRetryAt time.Time
	lastPushError      string
	// working is what the satellite last said of itself, where active is what it is meant to be.
	working bool
	// epoch numbers the last time this Scheduler was given its hosts, or lost them. It is 0
	// until the current leader decides. The other Schedulers keep theirs, so one failover does
	// not make every daemon load its configuration again.
	epoch int64
	// pushed is what the satellite last accepted, nil when that is not known.
	pushed *pushedConfig
}

// pushedConfig sums up a configuration push: a satellite is pushed to again when it changes.
// For Schedulers, hostsHash captures the sorted set of host names last successfully pushed
// so a failed Phase 2b push to a losing Scheduler is always retried on the next reconcile
// even after Phase 2a updates pushedHostOwners for the gaining Scheduler.
type pushedConfig struct {
	hash        string
	peersHash   string
	hostsHash   string
	active      bool
	sole        bool
	leaderEpoch int64
	schedEpoch  int64
}

func (s *satState) clearPushed() { s.pushed = nil }

func (s *satState) needsPush(want pushedConfig) bool {
	return s.healthy && (s.pushed == nil || *s.pushed != want || s.configHash != want.hash)
}

// computeSchedulerHostHashes returns a deterministic SHA-256 digest of each scheduler's
// sorted assigned host names. Schedulers with zero assigned hosts map to "".
func computeSchedulerHostHashes(owners map[string]string) map[string]string {
	if len(owners) == 0 {
		return nil
	}
	bySched := make(map[string][]string)
	for host, sched := range owners {
		if sched == "" {
			continue
		}
		bySched[sched] = append(bySched[sched], host)
	}
	out := make(map[string]string, len(bySched))
	for sched, hosts := range bySched {
		slices.Sort(hosts)
		var b strings.Builder
		for i, h := range hosts {
			if i > 0 {
				b.WriteByte(0)
			}
			b.WriteString(h)
		}
		out[sched] = sha256Hex([]byte(b.String()))
	}
	return out
}

// resetSatelliteAssignment clears the pushed-config marker and scheduler epoch on a
// satellite when a newly promoted Arbiter leader takes over.
func resetSatelliteAssignment(prev satState) satState {
	prev.pushed = nil
	prev.epoch = 0
	return prev
}

const maxPushErrorBytes = 512

func sanitizePushError(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), maxPushErrorBytes))
	for _, r := range s {
		if b.Len() >= maxPushErrorBytes {
			break
		}
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// applyPushSucceeded records that a satellite accepted a pushed configuration without
// mutating prev.
func applyPushSucceeded(prev satState, want pushedConfig, req rpc.PushConfigRequest) satState {
	w := want
	prev.pushed = &w
	prev.configHash = req.ConfigHash
	prev.lastPushError = ""
	prev.info.Active = req.Active
	prev.info.ConfigHash = req.ConfigHash
	prev.info.LastPushError = ""
	prev.info.NeedsConfigStreak = prev.needsConfigStreak
	return prev
}

// applyPushFailed records the latest sanitized push error for a satellite without
// mutating prev.
func applyPushFailed(prev satState, errMsg string) satState {
	clean := sanitizePushError(errMsg)
	prev.lastPushError = clean
	prev.info.LastPushError = clean
	prev.info.NeedsConfigStreak = prev.needsConfigStreak
	return prev
}

// prepareTargetResync clears cached push and backoff state on a satellite so an
// immediate targeted config resync executes without waiting for cooldown timers.
func prepareTargetResync(prev satState) satState {
	prev.pushed = nil
	prev.needsConfigRetryAt = time.Time{}
	return prev
}

type failoverTransition struct {
	demotedScheds          []string
	promotedScheds         []string
	reachableDemotedScheds []string
}

type pushJob struct {
	name        string
	role        domain.DaemonRole
	url         string
	dataTimeout time.Duration
	req         rpc.PushConfigRequest
	want        pushedConfig
}

type pingTarget struct {
	name        string
	url         string
	isArbiter   bool
	dataTimeout time.Duration
}

func effectiveSatelliteTimeout(defaultTO, dataTO time.Duration) time.Duration {
	if dataTO > 0 {
		return dataTO
	}
	return defaultTO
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

// peerURLConfig holds immutable scheme resolution configuration for formatting peer URLs.
type peerURLConfig struct {
	tlsEnabled  bool
	peerSchemes map[string]string
}

func (c peerURLConfig) defaultScheme() string {
	if c.tlsEnabled {
		return "https"
	}
	return "http"
}

func (c peerURLConfig) schemeFor(name, address string) string {
	explicitScheme, _, _ := splitPeerAddress(address, 0)
	if explicitScheme != "" {
		return explicitScheme
	}
	if c.peerSchemes != nil {
		if s, ok := c.peerSchemes[name]; ok && (s == "http" || s == "https") {
			return s
		}
	}
	return c.defaultScheme()
}

func (c peerURLConfig) endpointSchemeFor(name, address string) string {
	explicitScheme, _, _ := splitPeerAddress(address, 0)
	if explicitScheme != "" {
		return explicitScheme
	}
	if c.peerSchemes != nil {
		if s, ok := c.peerSchemes[name]; ok && (s == "http" || s == "https") {
			return s
		}
	}
	if c.tlsEnabled {
		return "https"
	}
	return ""
}

func (c peerURLConfig) baseURL(name, address string, port int) string {
	explicitScheme, host, resolvedPort := splitPeerAddress(address, port)
	scheme := explicitScheme
	if scheme == "" {
		scheme = c.schemeFor(name, address)
	}
	return rpc.FormatBaseURLWithScheme(scheme, host, resolvedPort)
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

func cloneModuleNames(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func snapshotSatStates(m map[string]*satState) map[string]satState {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]satState, len(m))
	for k, v := range m {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

// arbiterPingResult is the pure state transition produced by applying a ping outcome to a peer Arbiter.
type arbiterPingResult struct {
	state           satState
	seenLeaderEpoch int64
	seenSchedEpoch  int64
}

func applyArbiterPingOutcome(prev satState, oc pingOutcome, maxMissed int, now time.Time) arbiterPingResult {
	next := prev
	if oc.err != nil {
		next.healthyStreak = 0
		next.missed++
		if next.missed >= maxMissed {
			next.healthy = false
			next.active = false
			next.info.Healthy = false
			next.info.Active = false
			next.info.Stats.MissedHeartbeats = next.missed
		}
		return arbiterPingResult{state: next}
	}

	next.missed = 0
	next.healthy = true
	next.everHealthy = true
	next.healthyStreak++
	next.active = oc.resp.Info.Active
	next.configHash = oc.resp.ConfigHash
	next.leaderEpoch = oc.resp.LeaderEpoch
	next.schedEpoch = oc.resp.SchedulerEpoch
	info := oc.resp.Info
	info.Name = next.cfg.Name
	info.Role = domain.RoleArbiter
	info.Realm = next.cfg.Realm
	info.Address = next.cfg.Address
	info.Port = next.cfg.Port
	info.Spare = next.cfg.Spare
	info.Healthy = true
	info.LastHeartbeat = now
	info.Stats = oc.resp.Stats
	info.Stats.MissedHeartbeats = 0
	info.LastPushError = next.lastPushError
	info.NeedsConfigStreak = next.needsConfigStreak
	next.info = info

	return arbiterPingResult{
		state:           next,
		seenLeaderEpoch: oc.resp.LeaderEpoch,
		seenSchedEpoch:  oc.resp.SchedulerEpoch,
	}
}

type satPingEventKind int

const (
	satPingEventNone satPingEventKind = iota
	satPingEventUnreachable
	satPingEventRestarted
)

type satPingEvent struct {
	kind      satPingEventKind
	satellite string
	role      domain.DaemonRole
	missed    int
	bootID    string
}

// satPingResult is the pure state transition produced by applying a ping outcome to a satellite.
type satPingResult struct {
	state           satState
	event           satPingEvent
	seenLeaderEpoch int64
	seenSchedEpoch  int64
}

func applySatellitePingOutcome(prev satState, oc pingOutcome, maxMissed int, now time.Time) satPingResult {
	next := prev
	if oc.err != nil {
		next.healthyStreak = 0
		next.missed++
		var ev satPingEvent
		if next.missed >= maxMissed {
			if prev.healthy {
				ev = satPingEvent{
					kind:      satPingEventUnreachable,
					satellite: prev.cfg.Name,
					role:      prev.cfg.Role,
					missed:    next.missed,
				}
			}
			next.healthy = false
			next.info.Healthy = false
			next.info.Stats.MissedHeartbeats = next.missed
		}
		return satPingResult{state: next, event: ev}
	}

	wasUnhealthy := !prev.healthy
	restarted := (prev.bootID != "" && oc.resp.BootID != "" && prev.bootID != oc.resp.BootID) ||
		(prev.pushed != nil && prev.pushed.hash != "" && oc.resp.ConfigHash == "")
	if oc.resp.BootID != "" {
		next.bootID = oc.resp.BootID
	}
	next.missed = 0
	next.healthy = true
	next.everHealthy = true
	next.healthyStreak++
	next.configHash = oc.resp.ConfigHash
	next.leaderEpoch = oc.resp.LeaderEpoch
	next.schedEpoch = oc.resp.SchedulerEpoch
	next.needsConfig = oc.resp.NeedsConfig
	if !oc.resp.NeedsConfig || wasUnhealthy || restarted {
		next.needsConfigStreak = 0
		next.needsConfigRetryAt = time.Time{}
	}
	next.working = oc.resp.Info.Active
	info := oc.resp.Info
	info.Name = next.cfg.Name
	info.Role = next.cfg.Role
	info.Realm = next.cfg.Realm
	info.Address = next.cfg.Address
	info.Port = next.cfg.Port
	info.Spare = next.cfg.Spare
	info.Healthy = true
	info.LastHeartbeat = now
	info.Stats = oc.resp.Stats
	info.Stats.MissedHeartbeats = 0
	info.LastPushError = next.lastPushError
	info.NeedsConfigStreak = next.needsConfigStreak
	next.info = info

	var ev satPingEvent
	if wasUnhealthy || restarted {
		if restarted {
			ev = satPingEvent{
				kind:      satPingEventRestarted,
				satellite: prev.cfg.Name,
				role:      prev.cfg.Role,
				bootID:    oc.resp.BootID,
			}
			next.epoch = 0
		}
		next.clearPushed()
	}

	return satPingResult{
		state:           next,
		event:           ev,
		seenLeaderEpoch: oc.resp.LeaderEpoch,
		seenSchedEpoch:  oc.resp.SchedulerEpoch,
	}
}

// checkinDecision is the pure validation and state transition result for a passive
// DMZ Poller or Reactionner outbound check-in.
type checkinDecision struct {
	state      satState
	event      satPingEvent
	httpStatus int
	errMsg     string
}

// applySatelliteCheckin validates a passive DMZ satellite check-in and computes its next
// satState without mutating prev. It enforces passive poller/reactionner eligibility,
// non-empty role match, authoritative prev.cfg field preservation, restart/boot-ID detection,
// and primaryFailbackHysteresis matching evaluateFailover invariants.
func applySatelliteCheckin(prev satState, req rpc.SatelliteCheckinRequest, now time.Time) checkinDecision {
	if !prev.cfg.Passive || (prev.cfg.Role != domain.RolePoller && prev.cfg.Role != domain.RoleReactionner) {
		return checkinDecision{
			state:      prev,
			httpStatus: http.StatusForbidden,
			errMsg:     "satellite is not configured as a passive poller or reactionner",
		}
	}
	if req.Info.Role == "" || req.Info.Role != prev.cfg.Role {
		return checkinDecision{
			state:      prev,
			httpStatus: http.StatusBadRequest,
			errMsg:     "satellite role mismatch",
		}
	}

	next := prev
	wasUnhealthy := !prev.healthy
	var reqBootID string
	if !req.Info.StartedAt.IsZero() {
		reqBootID = req.Info.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	restarted := (prev.bootID != "" && reqBootID != "" && prev.bootID != reqBootID) ||
		(!prev.info.StartedAt.IsZero() && !req.Info.StartedAt.IsZero() && !prev.info.StartedAt.Equal(req.Info.StartedAt)) ||
		(prev.pushed != nil && prev.pushed.hash != "" && req.ConfigHash == "") ||
		(prev.configHash != "" && req.ConfigHash == "")
	if reqBootID != "" {
		next.bootID = reqBootID
	}

	next.healthy = true
	next.everHealthy = true
	next.missed = 0
	next.healthyStreak++
	if !next.cfg.Spare && !next.active && next.healthyStreak >= primaryFailbackHysteresis {
		next.active = true
	}
	next.working = req.Info.Active

	info := req.Info
	info.Name = next.cfg.Name
	info.Role = next.cfg.Role
	info.Realm = next.cfg.Realm
	info.Address = next.cfg.Address
	info.Port = next.cfg.Port
	info.Spare = next.cfg.Spare
	info.Active = next.active
	info.Healthy = true
	info.LastHeartbeat = now
	info.Stats.MissedHeartbeats = 0
	info.LastPushError = next.lastPushError
	info.NeedsConfigStreak = next.needsConfigStreak
	next.info = info
	next.configHash = req.ConfigHash

	var ev satPingEvent
	if wasUnhealthy || restarted {
		if restarted {
			ev = satPingEvent{
				kind:      satPingEventRestarted,
				satellite: prev.cfg.Name,
				role:      prev.cfg.Role,
				bootID:    reqBootID,
			}
		}
		next.clearPushed()
	}

	return checkinDecision{
		state:      next,
		event:      ev,
		httpStatus: http.StatusOK,
	}
}

// expirePassiveSatellites marks passive DMZ satellites unhealthy when their last outbound
// check-in heartbeat is older than max(maxMissed*hbInterval, 15s, sat.cfg.DataTimeout).
// It does not mutate sats and emits deterministic satPingEventUnreachable events sorted by name.
func expirePassiveSatellites(sats map[string]satState, maxMissed int, hbInterval time.Duration, now time.Time) (next map[string]satState, events []satPingEvent) {
	next = maps.Clone(sats)
	if len(sats) == 0 {
		return next, nil
	}

	passiveExpiry := max(time.Duration(maxMissed)*hbInterval, 15*time.Second)
	names := make([]string, 0, len(sats))
	for name := range sats {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		sat := next[name]
		if !sat.cfg.Passive {
			continue
		}
		limit := max(passiveExpiry, sat.cfg.DataTimeout)
		if sat.healthy && !sat.info.LastHeartbeat.IsZero() && now.Sub(sat.info.LastHeartbeat) > limit {
			sat.healthy = false
			sat.healthyStreak = 0
			sat.missed = maxMissed
			sat.info.Healthy = false
			sat.info.Stats.MissedHeartbeats = maxMissed
			next[name] = sat
			events = append(events, satPingEvent{
				kind:      satPingEventUnreachable,
				satellite: sat.cfg.Name,
				role:      sat.cfg.Role,
				missed:    sat.missed,
			})
		}
	}
	return next, events
}

func normalizedRealm(cfg *config.CompiledConfig, realm string) string {
	if realm != "" {
		return realm
	}
	if cfg != nil && cfg.DefaultRealm != "" {
		return cfg.DefaultRealm
	}
	return "All"
}

// realmAncestors returns realm itself plus all ancestor realms reachable via
// realm_members (and the built-in catch-all "All" realm, matching config.CompiledConfig dispatch).
func realmAncestors(cfg *config.CompiledConfig, realm string) map[string]bool {
	defaultRealm := "All"
	if cfg != nil && cfg.DefaultRealm != "" {
		defaultRealm = cfg.DefaultRealm
	}
	target := normalizedRealm(cfg, realm)
	ancestors := map[string]bool{target: true}
	if cfg == nil {
		ancestors["All"] = true
		return ancestors
	}
	parents := make(map[string][]string, len(cfg.Realms))
	for parent, r := range cfg.Realms {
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

func hasServingScheduler(sats map[string]satState, cfg *config.CompiledConfig, realm string, eligible func(satState) bool) bool {
	ancestors := realmAncestors(cfg, realm)
	for _, sat := range sats {
		if sat.cfg.Role != domain.RoleScheduler || !eligible(sat) {
			continue
		}
		if ancestors[normalizedRealm(cfg, sat.cfg.Realm)] {
			return true
		}
	}
	return false
}

type roleChangeEvent struct {
	name   string
	role   domain.DaemonRole
	realm  string
	spare  bool
	active bool
}

// evaluateFailover promotes 1 healthy spare per unhealthy primary in each (role, realm)
// and demotes excess spares when primaries recover. Schedulers that nobody can replace keep
// their role even when they do not answer: they may well be working, and taking their hosts
// away would only stop them.
func evaluateFailover(sats map[string]satState, cfg *config.CompiledConfig, maxMissed int) (next map[string]satState, res failoverTransition, events []roleChangeEvent) {
	next = maps.Clone(sats)
	if len(sats) == 0 {
		return next, res, nil
	}

	want := make(map[string]bool, len(sats))
	type groupKey struct {
		role  domain.DaemonRole
		realm string
	}
	groups := make(map[groupKey][]satState)
	for _, sat := range sats {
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

	uncovered := make(map[groupKey]int)
	for _, k := range groupKeys {
		members := groups[k]
		sort.Slice(members, func(i, j int) bool { return members[i].cfg.Name < members[j].cfg.Name })
		groups[k] = members

		var primaries []satState
		var healthySpares []satState
		unhealthyPrimaries := 0
		primaryWantActive := make(map[string]bool)
		for _, m := range members {
			if !m.cfg.Spare {
				primaries = append(primaries, m)
				primaryDown := !m.healthy && (m.everHealthy || m.missed >= maxMissed)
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
		if neededSpares > len(promoteSpares) {
			uncovered[k] = neededSpares - len(promoteSpares)
		}

		for _, m := range members {
			if m.cfg.Spare {
				want[m.cfg.Name] = promoteSpares[m.cfg.Name]
			} else {
				want[m.cfg.Name] = primaryWantActive[m.cfg.Name]
			}
		}
	}

	// Sub-realm spare inheritance: if a (role, realm) group still has uncovered unhealthy
	// primaries, promote healthy idle spares with ManageSubRealms=true from ancestor realms.
	for _, k := range groupKeys {
		need := uncovered[k]
		if need <= 0 {
			continue
		}
		selfRealm := normalizedRealm(cfg, k.realm)
		ancestors := realmAncestors(cfg, k.realm)
		var candidates []satState
		for _, sat := range sats {
			if sat.cfg.Role != k.role || !sat.cfg.Spare || !sat.healthy || !sat.cfg.ManageSubRealms {
				continue
			}
			if want[sat.cfg.Name] {
				continue
			}
			satRealm := normalizedRealm(cfg, sat.cfg.Realm)
			if satRealm == selfRealm || !ancestors[satRealm] {
				continue
			}
			candidates = append(candidates, sat)
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].active != candidates[j].active {
				return candidates[i].active
			}
			return candidates[i].cfg.Name < candidates[j].cfg.Name
		})
		for i := 0; i < len(candidates) && i < need; i++ {
			want[candidates[i].cfg.Name] = true
		}
	}

	for _, k := range groupKeys {
		// Compute schedulerLeft per realm-pool: never demote a realm's sole Scheduler
		// just because a disjoint sibling realm's Scheduler is alive. Only demote when
		// another healthy Scheduler exists in the same realm or an ancestor realm.
		if k.role == domain.RoleScheduler && !hasServingScheduler(sats, cfg, k.realm, func(sat satState) bool {
			return sat.healthy && want[sat.cfg.Name]
		}) {
			continue
		}
		for _, m := range groups[k] {
			wantActive := want[m.cfg.Name]
			if m.active != wantActive {
				events = append(events, roleChangeEvent{
					name:   m.cfg.Name,
					role:   m.cfg.Role,
					realm:  m.cfg.Realm,
					spare:  m.cfg.Spare,
					active: wantActive,
				})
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
				updated := next[m.cfg.Name]
				updated.active = wantActive
				updated.info.Active = wantActive
				updated.clearPushed()
				next[m.cfg.Name] = updated
			}
		}
	}
	return next, res, events
}

type epochAssignment struct {
	satellites     map[string]satState
	schedulerEpoch int64
	updated        map[string]int64
}

// assignSchedulerEpochs gives a new epoch to the Schedulers whose hosts change hands, and to
// those that report being out of step: just started, or refused by the database because it
// knows a more recent owner.
func assignSchedulerEpochs(sats map[string]satState, currentEpoch int64, failover failoverTransition) epochAssignment {
	return assignSchedulerEpochsAt(sats, currentEpoch, failover, time.Time{}, 0)
}

// assignSchedulerEpochsAt is the time-aware version of assignSchedulerEpochs that applies
// exponential backoff/cooldown when a degraded Scheduler repeatedly returns NeedsConfig: true
// so the Arbiter does not hammer it with full 250k-service config pushes on every heartbeat tick.
func assignSchedulerEpochsAt(sats map[string]satState, currentEpoch int64, failover failoverTransition, now time.Time, baseBackoff time.Duration) epochAssignment {
	changed := make(map[string]bool, len(failover.demotedScheds)+len(failover.promotedScheds))
	for _, name := range failover.demotedScheds {
		changed[name] = true
	}
	for _, name := range failover.promotedScheds {
		changed[name] = true
	}

	next := currentEpoch + 1
	outSats := maps.Clone(sats)
	var updated map[string]int64
	newEpoch := currentEpoch

	for name, sat := range outSats {
		if sat.cfg.Role != domain.RoleScheduler {
			continue
		}
		needsCfgDue := sat.needsConfig && (now.IsZero() || sat.needsConfigRetryAt.IsZero() || !now.Before(sat.needsConfigRetryAt))
		epochReset := sat.epoch == 0 || sat.schedEpoch > sat.epoch
		outOfStep := sat.healthy && (epochReset || needsCfgDue)
		if changed[name] || outOfStep {
			if needsCfgDue && !changed[name] && !epochReset && !now.IsZero() {
				sat.needsConfigStreak++
				sat.needsConfigRetryAt = now.Add(needsConfigBackoff(sat.needsConfigStreak, baseBackoff))
			} else {
				sat.needsConfigStreak = 0
				sat.needsConfigRetryAt = time.Time{}
			}
			sat.info.NeedsConfigStreak = sat.needsConfigStreak
			sat.epoch = next
			sat.needsConfig = false
			outSats[name] = sat
			newEpoch = next
			if updated == nil {
				updated = make(map[string]int64)
			}
			updated[name] = next
		}
	}

	return epochAssignment{
		satellites:     outSats,
		schedulerEpoch: newEpoch,
		updated:        updated,
	}
}

func activeSatellitesByRole(sats map[string]satState, cfg *config.CompiledConfig, role domain.DaemonRole) []domain.SatelliteConfig {
	var out []domain.SatelliteConfig
	for _, sat := range sats {
		if sat.cfg.Role == role && sat.active && sat.healthy {
			out = append(out, sat.cfg)
		}
	}
	if role == domain.RoleScheduler {
		// Retain any active-but-unreachable Scheduler whose realm has no healthy active
		// serving Scheduler in its own realm or an ancestor realm, so its hosts remain
		// routed to it instead of going unassigned during an Arbiter-only partition.
		for _, sat := range sats {
			if sat.cfg.Role == role && sat.active && !sat.healthy &&
				!hasServingScheduler(sats, cfg, sat.cfg.Realm, func(s satState) bool { return s.active && s.healthy }) {
				out = append(out, sat.cfg)
			}
		}
	} else if len(out) == 0 {
		// Before the first answers, or when none answers and nobody can replace them.
		for _, sat := range sats {
			if sat.cfg.Role == role && sat.active {
				out = append(out, sat.cfg)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type peerDirInput struct {
	selfName       string
	selfAddress    string
	selfPort       int
	selfSpare      bool
	selfActive     bool
	urls           peerURLConfig
	arbiters       map[string]satState
	satellites     map[string]satState
	hostRoutes     map[string]string
	hostedRealms   map[string][]string
	leaderEpoch    int64
	schedulerEpoch int64
}

func buildPeerDirectory(in peerDirInput) rpc.PeerDirectory {
	var routesCopy map[string]string
	if len(in.hostRoutes) > 0 {
		routesCopy = make(map[string]string, len(in.hostRoutes))
		maps.Copy(routesCopy, in.hostRoutes)
	}
	dir := rpc.PeerDirectory{
		ArbiterURL: in.urls.baseURL(in.selfName, in.selfAddress, in.selfPort),
		HostRoutes: routesCopy,
	}

	_, selfHost, selfPort := splitPeerAddress(in.selfAddress, in.selfPort)
	dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
		Name:           in.selfName,
		Role:           domain.RoleArbiter,
		Realm:          "All",
		Address:        selfHost,
		Port:           selfPort,
		Scheme:         in.urls.endpointSchemeFor(in.selfName, in.selfAddress),
		Spare:          in.selfSpare,
		Active:         in.selfActive,
		LeaderEpoch:    in.leaderEpoch,
		SchedulerEpoch: in.schedulerEpoch,
	})
	for _, arb := range in.arbiters {
		_, arbHost, arbPort := splitPeerAddress(arb.cfg.Address, arb.cfg.Port)
		dir.Arbiters = append(dir.Arbiters, rpc.PeerEndpoint{
			Name:           arb.cfg.Name,
			Role:           domain.RoleArbiter,
			Realm:          arb.cfg.Realm,
			Address:        arbHost,
			Port:           arbPort,
			Scheme:         in.urls.endpointSchemeFor(arb.cfg.Name, arb.cfg.Address),
			Spare:          arb.cfg.Spare,
			Active:         arb.active && arb.healthy,
			LeaderEpoch:    arb.leaderEpoch,
			SchedulerEpoch: arb.schedEpoch,
		})
	}
	sortPeerEndpoints(dir.Arbiters)

	var activeBrokers []satState
	for _, sat := range in.satellites {
		_, satHost, satPort := splitPeerAddress(sat.cfg.Address, sat.cfg.Port)
		ep := rpc.PeerEndpoint{
			Name:           sat.cfg.Name,
			Role:           sat.cfg.Role,
			Realm:          sat.cfg.Realm,
			Address:        satHost,
			Port:           satPort,
			Scheme:         in.urls.endpointSchemeFor(sat.cfg.Name, sat.cfg.Address),
			Spare:          sat.cfg.Spare,
			Active:         sat.active && sat.healthy,
			Modules:        cloneModuleNames(sat.cfg.Modules),
			LeaderEpoch:    in.leaderEpoch,
			SchedulerEpoch: in.schedulerEpoch,
		}
		switch sat.cfg.Role {
		case domain.RoleScheduler:
			// One that nobody replaces stays the one to ask, even if the Arbiter cannot reach it.
			ep.Active = sat.active && (sat.healthy || sat.everHealthy)
			ep.SchedulerEpoch = sat.epoch
			if hr := in.hostedRealms[sat.cfg.Name]; len(hr) > 0 {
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
			// Peer arbiters are tracked in in.arbiters and populated above.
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
		dir.BrokerURL = in.urls.baseURL(activeBrokers[0].cfg.Name, activeBrokers[0].cfg.Address, activeBrokers[0].cfg.Port)
	}
	return dir
}

func buildPhase1DemoteJobs(
	reachableDemotedScheds []string,
	sats map[string]satState,
	cfgHash string,
	demotePeers rpc.PeerDirectory,
	hbLeaseTTL time.Duration,
	leaderEpoch int64,
	urls peerURLConfig,
) []pushJob {
	if len(reachableDemotedScheds) == 0 {
		return nil
	}
	demoteJobs := make([]pushJob, 0, len(reachableDemotedScheds))
	for _, name := range reachableDemotedScheds {
		sat, ok := sats[name]
		if !ok || !sat.healthy {
			continue
		}
		demoteJobs = append(demoteJobs, pushJob{
			name:        sat.cfg.Name,
			role:        sat.cfg.Role,
			url:         urls.baseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
			dataTimeout: sat.cfg.DataTimeout,
			req: rpc.PushConfigRequest{
				ConfigHash:        cfgHash,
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
	return demoteJobs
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

// schedulerPeers is the part of the directory a Scheduler uses: where to read saved state.
func schedulerPeers(all rpc.PeerDirectory) rpc.PeerDirectory {
	out := rpc.PeerDirectory{BrokerURL: all.BrokerURL, Brokers: slices.Clone(all.Brokers)}
	for i := range out.Brokers {
		out.Brokers[i].LeaderEpoch, out.Brokers[i].SchedulerEpoch = 0, 0
	}
	return out
}

func peerDirCacheMatches(
	cache peerDirCache,
	cfg *config.CompiledConfig,
	leaderEpoch int64,
	schedEpoch int64,
	arbiterActive bool,
	placementScheds []string,
	satellitePeers rpc.PeerDirectory,
) bool {
	return cache.valid &&
		cache.cfg == cfg &&
		cache.cfgHash == cfg.Hash &&
		cache.leaderEpoch == leaderEpoch &&
		cache.schedEpoch == schedEpoch &&
		cache.arbiterActive == arbiterActive &&
		slices.Equal(cache.activeScheds, placementScheds) &&
		peerDirectoriesEqual(cache.satellitePeers, satellitePeers)
}

type peerDirBundle struct {
	hostRoutes         map[string]string
	fullPeers          rpc.PeerDirectory
	satellitePeers     rpc.PeerDirectory
	fullPeersHash      string
	satellitePeersHash string
	schedulerPeersHash string
}

func peerDirBundleFromCache(c peerDirCache) peerDirBundle {
	return peerDirBundle{
		hostRoutes:         c.hostRoutes,
		fullPeers:          c.fullPeers,
		satellitePeers:     c.satellitePeers,
		fullPeersHash:      c.fullPeersHash,
		satellitePeersHash: c.satellitePeersHash,
		schedulerPeersHash: c.schedulerPeersHash,
	}
}

func buildHostRoutes(newHostOwners map[string]string, activeScheds []domain.SatelliteConfig, urls peerURLConfig) map[string]string {
	schedURLs := make(map[string]string, len(activeScheds))
	for _, sc := range activeScheds {
		schedURLs[sc.Name] = urls.baseURL(sc.Name, sc.Address, sc.Port)
	}
	hostRoutes := make(map[string]string, len(newHostOwners))
	for host, owner := range newHostOwners {
		hostRoutes[host] = schedURLs[owner]
	}
	return hostRoutes
}

func computePeerDirBundle(
	satellitePeers rpc.PeerDirectory,
	newHostOwners map[string]string,
	activeScheds []domain.SatelliteConfig,
	urls peerURLConfig,
) peerDirBundle {
	hostRoutes := buildHostRoutes(newHostOwners, activeScheds, urls)
	fullPeers := satellitePeers
	fullPeers.HostRoutes = hostRoutes
	return peerDirBundle{
		hostRoutes:         hostRoutes,
		fullPeers:          fullPeers,
		satellitePeers:     satellitePeers,
		fullPeersHash:      hashPeerDirectory(fullPeers),
		satellitePeersHash: hashPeerDirectory(satellitePeers),
		schedulerPeersHash: hashPeerDirectory(schedulerPeers(satellitePeers)),
	}
}

type hostOwnershipDiff struct {
	gainedScheds map[string]bool
	lostScheds   map[string]bool
	lostTo       map[string]map[string]bool
}

func computeHostOwnershipDiff(prevHostOwners, newHostOwners map[string]string) hostOwnershipDiff {
	var (
		gainedScheds map[string]bool
		lostScheds   map[string]bool
		lostTo       map[string]map[string]bool
	)
	for host, newOwner := range newHostOwners {
		prevOwner, existed := prevHostOwners[host]
		if !existed || prevOwner != newOwner {
			if gainedScheds == nil {
				gainedScheds = make(map[string]bool)
			}
			gainedScheds[newOwner] = true
			if existed && prevOwner != "" && prevOwner != newOwner {
				if lostScheds == nil {
					lostScheds = make(map[string]bool)
				}
				lostScheds[prevOwner] = true
				if lostTo == nil {
					lostTo = make(map[string]map[string]bool)
				}
				if lostTo[prevOwner] == nil {
					lostTo[prevOwner] = make(map[string]bool)
				}
				lostTo[prevOwner][newOwner] = true
			}
		}
	}
	for host, prevOwner := range prevHostOwners {
		if newOwner, exists := newHostOwners[host]; !exists || newOwner != prevOwner {
			if prevOwner != "" {
				if lostScheds == nil {
					lostScheds = make(map[string]bool)
				}
				lostScheds[prevOwner] = true
			}
		}
	}
	return hostOwnershipDiff{
		gainedScheds: gainedScheds,
		lostScheds:   lostScheds,
		lostTo:       lostTo,
	}
}

func countSchedulers(sats map[string]satState) int {
	n := 0
	for _, sat := range sats {
		if sat.cfg.Role == domain.RoleScheduler {
			n++
		}
	}
	return n
}

type phase2PlanInput struct {
	cfg            *config.CompiledConfig
	satellites     map[string]satState
	activeScheds   []domain.SatelliteConfig
	prevHostOwners map[string]string
	newHostOwners  map[string]string
	newHostHashes  map[string]string
	peers          peerDirBundle
	hbLeaseTTL     time.Duration
	leaderEpoch    int64
	schedEpoch     int64
	singleInstance bool
	urls           peerURLConfig
	buildSlices    func() map[string]domain.RealmConfigSlice
}

func planPhase2Jobs(in phase2PlanInput) phase2Plan {
	sole := in.singleInstance && countSchedulers(in.satellites) == 1
	newHostHashes := in.newHostHashes
	if newHostHashes == nil && len(in.newHostOwners) > 0 {
		newHostHashes = computeSchedulerHostHashes(in.newHostOwners)
	}
	slicesFn := in.buildSlices
	if slicesFn == nil {
		slicesFn = func() map[string]domain.RealmConfigSlice {
			return in.cfg.BuildDispatchPlan(in.activeScheds)
		}
	}
	var (
		slicesBuilt bool
		slicesMap   map[string]domain.RealmConfigSlice
	)
	slicesOf := func() map[string]domain.RealmConfigSlice {
		if !slicesBuilt {
			slicesMap = slicesFn()
			slicesBuilt = true
		}
		return slicesMap
	}

	diff := computeHostOwnershipDiff(in.prevHostOwners, in.newHostOwners)

	// Demoted Schedulers were only placed into Drain=true in Phase 1, so Phase 2b
	// pushes Active=false, Drain=false with the incremented SchedulerEpoch.
	satNames := make([]string, 0, len(in.satellites))
	for name := range in.satellites {
		satNames = append(satNames, name)
	}
	sort.Strings(satNames)

	out := phase2Plan{
		hostRoutes: in.peers.hostRoutes,
		lostTo:     diff.lostTo,
	}
	holders := unknownHolders(in.satellites, in.prevHostOwners)
	for _, name := range satNames {
		sat := in.satellites[name]
		if sat.cfg.Passive {
			continue // passive DMZ satellites pull config outbound on /rpc/satellite/checkin
		}
		var (
			rolePeers     rpc.PeerDirectory
			rolePeersHash string
		)
		switch sat.cfg.Role {
		case domain.RoleBroker, domain.RoleReceiver:
			rolePeers = in.peers.fullPeers
			rolePeersHash = in.peers.fullPeersHash
		case domain.RoleScheduler:
			rolePeers = in.peers.satellitePeers
			rolePeersHash = in.peers.schedulerPeersHash
		default:
			rolePeers = in.peers.satellitePeers
			rolePeersHash = in.peers.satellitePeersHash
		}
		want := pushedConfig{
			hash:        in.cfg.Hash,
			peersHash:   rolePeersHash,
			active:      sat.active,
			leaderEpoch: in.leaderEpoch,
			schedEpoch:  in.schedEpoch,
		}
		rebalanced := false
		if sat.cfg.Role == domain.RoleScheduler {
			want.schedEpoch, want.sole = sat.epoch, sole
			if sat.active {
				want.hostsHash = newHostHashes[name]
			}
			rebalanced = sat.healthy && (diff.gainedScheds[name] || diff.lostScheds[name])
		}
		if !rebalanced && !sat.needsPush(want) {
			continue
		}
		req := rpc.PushConfigRequest{
			ConfigHash:        in.cfg.Hash,
			Active:            sat.active,
			Drain:             false,
			Modules:           cloneModuleNames(sat.cfg.Modules),
			Peers:             rolePeers,
			HeartbeatLeaseTTL: in.hbLeaseTTL,
			LeaderEpoch:       want.leaderEpoch,
			SchedulerEpoch:    want.schedEpoch,
			SoleScheduler:     want.sole,
		}
		if sat.cfg.Role == domain.RoleReceiver {
			req.MaxCheckResultFileAge = in.cfg.GlobalSettings.MaxCheckResultFileAge
			req.SNMPTraps = in.cfg.SNMPTrapConfig()
		}
		if sat.cfg.Role == domain.RoleReceiver || sat.cfg.Role == domain.RoleBroker {
			req.Files = in.cfg.FilesInUse()
		}
		if sat.cfg.Role == domain.RoleScheduler && sat.active {
			if slice, ok := slicesOf()[sat.cfg.Name]; ok {
				sl := slice
				req.Slice = &sl
			}
		}
		job := pushJob{
			name:        sat.cfg.Name,
			role:        sat.cfg.Role,
			url:         in.urls.baseURL(sat.cfg.Name, sat.cfg.Address, sat.cfg.Port),
			dataTimeout: sat.cfg.DataTimeout,
			req:         req,
			want:        want,
		}
		switch sat.cfg.Role {
		case domain.RoleBroker:
			out.brokerPushes = append(out.brokerPushes, job)
		case domain.RoleScheduler:
			if sat.active && diff.gainedScheds[name] && !diff.lostScheds[name] && !holders[name] {
				out.phase2a = append(out.phase2a, job)
			} else {
				out.phase2b = append(out.phase2b, job)
			}
		default:
			out.phase2b = append(out.phase2b, job)
		}
	}
	for name := range holders {
		for i := range out.phase2a {
			if out.lostTo == nil {
				out.lostTo = make(map[string]map[string]bool)
			}
			if out.lostTo[name] == nil {
				out.lostTo[name] = make(map[string]bool)
			}
			out.lostTo[name][out.phase2a[i].name] = true
		}
	}
	return out
}

// unknownHolders returns the Schedulers at work with hosts that a previous leader gave them. They
// may lose some to the Schedulers that have none yet, which must read their state first: once a
// Scheduler gives a host up, the Brokers forget it.
func unknownHolders(sats map[string]satState, hostOwners map[string]string) map[string]bool {
	holders := make(map[string]bool)
	for name, sat := range sats {
		if sat.cfg.Role == domain.RoleScheduler && sat.healthy && sat.pushed == nil && sat.working {
			holders[name] = true
		}
	}
	if len(holders) > 0 {
		for _, owner := range hostOwners {
			delete(holders, owner)
		}
	}
	return holders
}

type deferredPush struct {
	scheduler string
	gainer    string
}

func filterRunnablePhase2b(jobs []pushJob, lostTo map[string]map[string]bool, failedGainers map[string]bool) (runnable []pushJob, deferred []deferredPush) {
	for _, job := range jobs {
		if job.role == domain.RoleScheduler && len(failedGainers) > 0 {
			var blockedBy string
			for gainer := range lostTo[job.name] {
				if failedGainers[gainer] && (blockedBy == "" || gainer < blockedBy) {
					blockedBy = gainer
				}
			}
			if blockedBy != "" {
				deferred = append(deferred, deferredPush{scheduler: job.name, gainer: blockedBy})
				continue
			}
		}
		runnable = append(runnable, job)
	}
	return runnable, deferred
}

func allSucceeded(flags []bool) bool {
	for _, ok := range flags {
		if !ok {
			return false
		}
	}
	return true
}
