// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/rpc"
)

// Pure functional helpers for satellite slot budgeting, poll target selection, epoch
// resolution, adaptive idle backoff, and transient error classification.
// None of these functions perform I/O, acquire locks, read clocks, use randomness, or log.

// estimatePoolRoom returns how many jobs a Pool should ask Schedulers for given its
// slot/other limits, running/waiting counts, reserved in-flight leases, and decaying
// share of slot-taking jobs.
func estimatePoolRoom(slots, others, busy, waiting, otherRun, reserved int, recent, recentSlots float64) int {
	freeSlots := JobsPerSlot*slots - busy - waiting
	total := JobsPerSlot*slots + others - busy - waiting - otherRun
	share := 1.0
	if recent > 0 {
		share = max(recentSlots/recent, minSlotShare)
	}
	return min(total, int(float64(freeSlots)/share)) - reserved
}

// LongPollWait returns a bounded long-poll hint derived from pollInterval.
// When pollInterval < 100ms (e.g. fast unit tests), it returns 0 so mock-server tests stay instant.
func LongPollWait(pollInterval time.Duration) time.Duration {
	if pollInterval < 100*time.Millisecond {
		return 0
	}
	return min(pollInterval, 500*time.Millisecond)
}

// AdaptivePollBackoff smoothly expands an idle polling interval up to maxInterval
// after a small number of consecutive idle ticks, resetting immediately to base
// as soon as work is observed.
type AdaptivePollBackoff struct {
	base        time.Duration
	maxInterval time.Duration
	current     time.Duration
	idleTicks   int
	threshold   int
}

// NewAdaptivePollBackoff creates an AdaptivePollBackoff starting at base and capping at maxInterval.
// When maxInterval <= 0, it defaults to min(4*base, 2*time.Second) (never less than base).
func NewAdaptivePollBackoff(base, maxInterval time.Duration) *AdaptivePollBackoff {
	if base <= 0 {
		base = 200 * time.Millisecond
	}
	if maxInterval <= 0 {
		maxInterval = min(4*base, 2*time.Second)
	}
	if maxInterval < base {
		maxInterval = base
	}
	return &AdaptivePollBackoff{
		base:        base,
		maxInterval: maxInterval,
		current:     base,
		threshold:   defaultIdleBackoffThreshold,
	}
}

// Current returns the active poll delay.
func (b *AdaptivePollBackoff) Current() time.Duration {
	return b.current
}

// Reset restores the poll delay immediately to base upon observing work.
func (b *AdaptivePollBackoff) Reset() time.Duration {
	b.idleTicks = 0
	b.current = b.base
	return b.current
}

// RecordIdle notes an idle poll cycle and increases the delay once consecutive
// idle polls reach the threshold, capping smoothly at maxInterval.
func (b *AdaptivePollBackoff) RecordIdle() time.Duration {
	b.idleTicks++
	if b.idleTicks >= b.threshold && b.current < b.maxInterval {
		next := b.current * 2
		if next > b.maxInterval || next <= 0 {
			next = b.maxInterval
		}
		b.current = next
	}
	return b.current
}

// IsTransientSubmitError reports whether err represents a retryable RPC transport
// or server-side failure when submitting check or action results.
func IsTransientSubmitError(err error) bool {
	if err == nil {
		return false
	}
	code := rpc.HTTPStatusCode(err)
	if code == 0 {
		return true
	}
	return code >= http.StatusInternalServerError ||
		code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests
}

// DistributeSlots splits freeSlots across n targets so sum(quotas) <= freeSlots,
// distributing the remainder starting at a rotating round-robin offset so all
// schedulers get fair turns when freeSlots < n. No target gets more than most.
func DistributeSlots(freeSlots, most, n int, offset uint64) []int {
	if freeSlots <= 0 || n <= 0 {
		return nil
	}
	base := freeSlots / n
	rem := freeSlots % n
	start := int(offset % uint64(n))
	quotas := make([]int, n)
	for i := range n {
		idx := (start + i) % n
		q := base
		if i < rem {
			q++
		}
		if most > 0 && q > most {
			q = most
		}
		quotas[idx] = q
	}
	return quotas
}

func schedulerMatchesRealm(s rpc.PeerEndpoint, realm string) bool {
	r := strings.TrimSpace(realm)
	if r == "" || strings.EqualFold(r, "All") {
		return true
	}
	sr := strings.TrimSpace(s.Realm)
	if sr == "" || strings.EqualFold(sr, "All") || strings.EqualFold(sr, r) {
		return true
	}
	for _, hr := range s.HostedRealms {
		h := strings.TrimSpace(hr)
		if strings.EqualFold(h, r) || strings.EqualFold(h, "All") {
			return true
		}
	}
	return false
}

// ActivePollTargets returns the base URLs of active schedulers eligible for realm.
func ActivePollTargets(active bool, schedulers []rpc.PeerEndpoint, realm string) []string {
	if !active || len(schedulers) == 0 {
		return nil
	}
	targets := make([]string, 0, len(schedulers))
	for _, s := range schedulers {
		if !s.Active {
			continue
		}
		if !schedulerMatchesRealm(s, realm) {
			continue
		}
		targets = append(targets, s.BaseURL())
	}
	return targets
}

// EpochsForSchedulerURL resolves the leader and scheduler epochs for schedURL.
func EpochsForSchedulerURL(leaderEpoch int64, schedulers []rpc.PeerEndpoint, schedURL string) (int64, int64) {
	var schedEpoch int64
	for _, s := range schedulers {
		if s.BaseURL() == schedURL {
			schedEpoch = s.SchedulerEpoch
			if s.LeaderEpoch > leaderEpoch {
				leaderEpoch = s.LeaderEpoch
			}
			break
		}
	}
	return leaderEpoch, schedEpoch
}

// ExtractActiveSchedulerTargets computes the highest scheduler epoch and the set of
// active scheduler base URLs from a PushConfigRequest.
func ExtractActiveSchedulerTargets(req rpc.PushConfigRequest) (maxSchedEpoch int64, activeURLs map[string]bool) {
	maxSchedEpoch = req.SchedulerEpoch
	activeURLs = make(map[string]bool, len(req.Peers.Schedulers))
	for _, s := range req.Peers.Schedulers {
		if s.SchedulerEpoch > maxSchedEpoch {
			maxSchedEpoch = s.SchedulerEpoch
		}
		if req.Active && s.Active {
			activeURLs[s.BaseURL()] = true
		}
	}
	return maxSchedEpoch, activeURLs
}
