// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"sort"
	"strings"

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

func (d *Daemon) fetchRetentionFromBrokers(ctx context.Context, req rpc.PushConfigRequest, fullHydrate bool, hostsToHydrate []string) (*domain.RetentionSnapshot, error) {
	brokerURLs := collectBrokerURLs(req.Peers)
	if req.Slice == nil || len(hostsToHydrate) == 0 || len(brokerURLs) == 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	deadline := d.clk.Now().Add(d.opts.HydrationTimeout)
	var lastErr error
	for _, bURL := range brokerURLs {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		remaining := deadline.Sub(d.clk.Now())
		if remaining <= 0 {
			if lastErr == nil {
				lastErr = context.DeadlineExceeded
			}
			break
		}
		attemptTimeout := min(perBrokerHydrationTimeout, remaining)
		fetchCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		snap, err := d.client.FetchRetention(fetchCtx, bURL, rpc.RetentionRequest{
			SchedulerName:  d.opts.Name,
			HostNames:      hostsToHydrate,
			LeaderEpoch:    req.LeaderEpoch,
			SchedulerEpoch: req.SchedulerEpoch,
		})
		cancel()
		if err != nil {
			lastErr = err
			d.logger.Warn("retention hydration failed for broker", "broker_url", bURL, "hosts", len(hostsToHydrate), "err", err)
			continue
		}
		d.logger.Info("hydrated runtime state from broker retention",
			"broker_url", bURL,
			"full", fullHydrate,
			"requested_hosts", len(hostsToHydrate),
			"hosts", len(snap.Hosts),
			"services", len(snap.Services),
			"downtimes", len(snap.Downtimes),
			"contact_downtimes", len(snap.ContactDowntimes),
			"acks", len(snap.Acknowledgements),
			"comments", len(snap.Comments),
		)
		return &snap, nil
	}
	d.statErrors.Add(1)
	return nil, fmt.Errorf("%w: %w", ErrHydrationFailed, lastErr)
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
