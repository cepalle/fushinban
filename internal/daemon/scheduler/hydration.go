// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func collectBrokerURLs(peers rpc.PeerDirectory) []string {
	seen := make(map[string]struct{}, len(peers.Brokers)+1)
	out := make([]string, 0, len(peers.Brokers)+1)
	add := func(raw string) {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}

	add(peers.BrokerURL)

	activeBrokers := make([]rpc.PeerEndpoint, 0, len(peers.Brokers))
	inactiveBrokers := make([]rpc.PeerEndpoint, 0, len(peers.Brokers))
	for _, b := range peers.Brokers {
		if b.Address == "" && b.Port == 0 {
			continue
		}
		if b.Active {
			activeBrokers = append(activeBrokers, b)
		} else {
			inactiveBrokers = append(inactiveBrokers, b)
		}
	}
	sort.Slice(activeBrokers, func(i, j int) bool { return activeBrokers[i].Name < activeBrokers[j].Name })
	sort.Slice(inactiveBrokers, func(i, j int) bool { return inactiveBrokers[i].Name < inactiveBrokers[j].Name })
	for _, b := range activeBrokers {
		add(b.BaseURL())
	}
	for _, b := range inactiveBrokers {
		add(b.BaseURL())
	}
	return out
}

// fetchRetentionFromBrokers retrieves persisted state from configured Brokers using hedged
// parallel probing: Broker-1 is queried immediately; if it fails or does not answer within
// brokerHydrationHedgeDelay (250ms), remaining Brokers are probed concurrently and the first
// successful snapshot cancels all losing in-flight requests.
func (d *Daemon) fetchRetentionFromBrokers(ctx context.Context, req rpc.PushConfigRequest, fullHydrate bool, hostsToHydrate []string) (*domain.RetentionSnapshot, error) {
	brokerURLs := collectBrokerURLs(req.Peers)
	if req.Slice == nil || len(hostsToHydrate) == 0 || len(brokerURLs) == 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	totalTimeout := d.opts.HydrationTimeout
	if totalTimeout <= 0 {
		totalTimeout = defaultHydrationTimeout
	}
	raceCtx, cancelRace := context.WithTimeout(ctx, totalTimeout)
	defer cancelRace()

	retReq := rpc.RetentionRequest{
		SchedulerName:  d.opts.Name,
		HostNames:      hostsToHydrate,
		LeaderEpoch:    req.LeaderEpoch,
		SchedulerEpoch: req.SchedulerEpoch,
	}

	// Fast single-broker path avoids extra goroutine/timer overhead.
	if len(brokerURLs) == 1 {
		attemptTimeout := min(perBrokerHydrationTimeout, totalTimeout)
		fetchCtx, cancel := context.WithTimeout(raceCtx, attemptTimeout)
		snap, err := d.client.FetchRetention(fetchCtx, brokerURLs[0], retReq)
		cancel()
		if err != nil {
			d.logger.Warn("retention hydration failed for broker", "broker_url", brokerURLs[0], "hosts", len(hostsToHydrate), "err", err)
			d.statErrors.Add(1)
			return nil, fmt.Errorf("%w: %w", ErrHydrationFailed, err)
		}
		d.logHydratedRetention(brokerURLs[0], fullHydrate, len(hostsToHydrate), &snap)
		return &snap, nil
	}

	type brokerFetchResult struct {
		url  string
		snap domain.RetentionSnapshot
		err  error
	}

	resCh := make(chan brokerFetchResult, len(brokerURLs))
	launch := func(bURL string) {
		go func(u string) {
			attemptTimeout := min(perBrokerHydrationTimeout, totalTimeout)
			fetchCtx, cancel := context.WithTimeout(raceCtx, attemptTimeout)
			defer cancel()
			snap, err := d.client.FetchRetention(fetchCtx, u, retReq)
			resCh <- brokerFetchResult{url: u, snap: snap, err: err}
		}(bURL)
	}

	// Launch primary broker immediately; hedge remaining brokers after 250ms or immediately on failure.
	launch(brokerURLs[0])
	hedged := false
	pending := 1
	hedgeTimer := time.NewTimer(brokerHydrationHedgeDelay)
	defer hedgeTimer.Stop()

	launchRemaining := func() {
		if hedged {
			return
		}
		hedged = true
		for _, bURL := range brokerURLs[1:] {
			launch(bURL)
			pending++
		}
	}

	var lastErr error
	for pending > 0 {
		if !hedged {
			select {
			case r := <-resCh:
				pending--
				if r.err == nil {
					cancelRace()
					d.logHydratedRetention(r.url, fullHydrate, len(hostsToHydrate), &r.snap)
					return &r.snap, nil
				}
				lastErr = r.err
				d.logger.Warn("retention hydration failed for broker", "broker_url", r.url, "hosts", len(hostsToHydrate), "err", r.err)
				launchRemaining()
			case <-hedgeTimer.C:
				launchRemaining()
			case <-raceCtx.Done():
				lastErr = raceCtx.Err()
				d.statErrors.Add(1)
				return nil, fmt.Errorf("%w: %w", ErrHydrationFailed, lastErr)
			}
			continue
		}

		select {
		case r := <-resCh:
			pending--
			if r.err == nil {
				cancelRace()
				d.logHydratedRetention(r.url, fullHydrate, len(hostsToHydrate), &r.snap)
				return &r.snap, nil
			}
			lastErr = r.err
			d.logger.Warn("retention hydration failed for broker", "broker_url", r.url, "hosts", len(hostsToHydrate), "err", r.err)
		case <-raceCtx.Done():
			if lastErr == nil {
				lastErr = raceCtx.Err()
			}
			d.statErrors.Add(1)
			return nil, fmt.Errorf("%w: %w", ErrHydrationFailed, lastErr)
		}
	}

	if lastErr == nil {
		lastErr = context.DeadlineExceeded
	}
	d.statErrors.Add(1)
	return nil, fmt.Errorf("%w: %w", ErrHydrationFailed, lastErr)
}

func (d *Daemon) logHydratedRetention(brokerURL string, fullHydrate bool, requestedHosts int, snap *domain.RetentionSnapshot) {
	d.logger.Info("hydrated runtime state from broker retention",
		"broker_url", brokerURL,
		"full", fullHydrate,
		"requested_hosts", requestedHosts,
		"hosts", len(snap.Hosts),
		"services", len(snap.Services),
		"downtimes", len(snap.Downtimes),
		"contact_downtimes", len(snap.ContactDowntimes),
		"acks", len(snap.Acknowledgements),
		"comments", len(snap.Comments),
	)
}

func applyRetainedHostFields(dst, src *domain.HostStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = domain.CloneTimePtr(src.LastCheck)
	dst.LastStateChange = domain.CloneTimePtr(src.LastStateChange)
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = domain.CloneTimePtr(src.LastHardStateChange)
	dst.LastNotification = domain.CloneTimePtr(src.LastNotification)
	dst.NotificationNumber = src.NotificationNumber
	dst.ProblemStartedAt = domain.CloneTimePtr(src.ProblemStartedAt)
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = domain.CloneInts(src.StateHistory)
	dst.Acknowledged = src.Acknowledged
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.ActiveChecksEnabled = src.ActiveChecksEnabled
	dst.PassiveChecksEnabled = src.PassiveChecksEnabled
	dst.NotificationsEnabled = src.NotificationsEnabled
	dst.EventHandlerEnabled = src.EventHandlerEnabled
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = domain.ClonePerfMetrics(src.Perfdata)
	dst.PerfdataRaw = src.PerfdataRaw
}

func applyRetainedServiceFields(dst, src *domain.ServiceStatus) {
	dst.State = src.State
	dst.StateType = src.StateType
	dst.Attempt = src.Attempt
	dst.LastCheck = domain.CloneTimePtr(src.LastCheck)
	dst.LastStateChange = domain.CloneTimePtr(src.LastStateChange)
	dst.LastHardState = src.LastHardState
	dst.LastHardStateChange = domain.CloneTimePtr(src.LastHardStateChange)
	dst.LastNotification = domain.CloneTimePtr(src.LastNotification)
	dst.NotificationNumber = src.NotificationNumber
	dst.ProblemStartedAt = domain.CloneTimePtr(src.ProblemStartedAt)
	dst.Flapping = src.Flapping
	dst.PercentStateChange = src.PercentStateChange
	dst.StateHistory = domain.CloneInts(src.StateHistory)
	dst.Acknowledged = src.Acknowledged
	dst.InDowntime = src.InDowntime
	dst.DowntimeDepth = src.DowntimeDepth
	dst.ActiveChecksEnabled = src.ActiveChecksEnabled
	dst.PassiveChecksEnabled = src.PassiveChecksEnabled
	dst.NotificationsEnabled = src.NotificationsEnabled
	dst.EventHandlerEnabled = src.EventHandlerEnabled
	dst.Output = src.Output
	dst.LongOutput = src.LongOutput
	dst.Perfdata = domain.ClonePerfMetrics(src.Perfdata)
	dst.PerfdataRaw = src.PerfdataRaw
}
