// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func (d *Daemon) pollTopology(ctx context.Context) {
	if d.store == nil || d.isStandby() || len(d.arbiterCandidates()) == 0 {
		return
	}
	d.mu.RLock()
	saved := d.savedConfig
	d.mu.RUnlock()

	rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	arbURL, err := d.verifiedArbiterForTopology(rpcCtx)
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Debug("topology poll skipped: no active arbiter", "err", err)
		}
		return
	}

	topo, err := d.client.GetTopology(rpcCtx, arbURL)
	if err != nil {
		d.invalidateArbiterVerification()
		if len(d.arbiterCandidates()) > 1 {
			if retryURL, retryErr := d.activeArbiterURL(rpcCtx); retryErr == nil && retryURL != arbURL {
				topo, err = d.client.GetTopology(rpcCtx, retryURL)
			}
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
		}
		return
	}

	d.topoSynced.Store(true)
	for _, dm := range topo.Daemons {
		if err := d.store.UpsertDaemon(ctx, dm); err != nil && ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Warn("upsert daemon failed", "daemon_name", dm.Name, "role", dm.Role, "err", err)
		}
	}
	if topo.ConfigHash != "" && topo.ConfigHash != saved {
		if saved == "" {
			if latest, lErr := d.store.LatestConfigSnapshot(ctx); lErr == nil && latest != nil && latest.Hash != "" {
				saved = latest.Hash
				d.mu.Lock()
				if d.savedConfig == "" {
					d.savedConfig = latest.Hash
				}
				d.mu.Unlock()
			}
		}
	}
	if topo.ConfigHash != "" && topo.ConfigHash != saved {
		raw, marshalErr := json.Marshal(topo.Counts)
		if marshalErr != nil {
			d.logger.Warn("marshal topology counts failed", "hash", topo.ConfigHash, "err", marshalErr)
			raw = json.RawMessage(`{}`)
		}
		snap := domain.ConfigSnapshot{
			Hash:         topo.ConfigHash,
			Source:       topo.Source,
			LoadedAt:     d.clk.Now(),
			HostCount:    topo.Counts["hosts"],
			ServiceCount: topo.Counts["services"],
			CommandCount: topo.Counts["commands"],
			ContactCount: topo.Counts["contacts"],
			RealmCount:   topo.Counts["realms"],
			RawSummary:   raw,
		}
		if err := d.store.SaveConfigSnapshot(ctx, snap); err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Warn("save config snapshot failed", "hash", topo.ConfigHash, "err", err)
			}
		} else {
			d.mu.Lock()
			d.savedConfig = topo.ConfigHash
			d.mu.Unlock()
		}
	}
}

func isRetryableRouteErr(err error) bool {
	code := rpc.HTTPStatusCode(err)
	return code == http.StatusMisdirectedRequest ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusConflict
}

func (d *Daemon) schedulerEpochForURL(targetURL string) int64 {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, s := range d.schedulers {
		if s.BaseURL() == targetURL {
			if ep := d.schedState[s.Name].schedulerEpoch; ep > 0 {
				return ep
			}
			return s.SchedulerEpoch
		}
	}
	return 0
}

func (d *Daemon) activeSchedulerURLs() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	seen := make(map[string]bool, len(d.schedulers))
	var urls []string
	for _, s := range d.schedulers {
		if !s.Active {
			continue
		}
		u := s.BaseURL()
		if u != "" && !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return urls
}

func (d *Daemon) evictHostRoute(hostName, staleURL string) {
	if hostName == "" {
		return
	}
	d.mu.Lock()
	if cur, ok := d.hostRoutes[hostName]; ok && (staleURL == "" || cur == staleURL) {
		delete(d.hostRoutes, hostName)
	}
	d.mu.Unlock()
}

func (d *Daemon) updateHostRoute(hostName, schedURL string) {
	if hostName == "" || schedURL == "" {
		return
	}
	d.mu.Lock()
	if d.hostRoutes == nil {
		d.hostRoutes = make(map[string]string)
	}
	d.hostRoutes[hostName] = schedURL
	d.mu.Unlock()
}

func (d *Daemon) postCommandToScheduler(ctx context.Context, targetURL string, cmd domain.ExternalCommand) error {
	req := rpc.CommandRequest{
		ExternalCommand: cmd,
		LeaderEpoch:     d.leaderEpoch.Load(),
		SchedulerEpoch:  d.schedulerEpochForURL(targetURL),
	}
	return d.client.SendCommandRequest(ctx, targetURL, req)
}

// SendCommand routes an operator command to the owning Scheduler, evicting stale
// host routes and retrying alternate active Schedulers on HTTP 421, 503, or 409.
// Global commands (contact/hostgroup downtimes) and hostless cancel/delete commands
// are broadcast across all active Schedulers.
func (d *Daemon) SendCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	switch cmd.Kind {
	case domain.CmdScheduleContactDowntime, domain.CmdCancelContactDowntime, domain.CmdScheduleHostgroupDowntime:
		return d.SendGlobalCommand(ctx, cmd)
	case domain.CmdCancelDowntime:
		if strings.TrimSpace(cmd.HostName) == "" {
			return d.broadcastCommand(ctx, cmd, true)
		}
	case domain.CmdDeleteComment:
		if strings.TrimSpace(cmd.HostName) == "" {
			return d.broadcastCommand(ctx, cmd, false)
		}
	default:
	}
	targetURL, err := d.schedulerForHost(cmd.HostName)
	if err != nil {
		return err
	}
	err = d.postCommandToScheduler(ctx, targetURL, cmd)
	if err == nil || !isRetryableRouteErr(err) {
		return err
	}

	d.evictHostRoute(cmd.HostName, targetURL)
	lastErr := err
	for _, alt := range d.activeSchedulerURLs() {
		if alt == "" || alt == targetURL {
			continue
		}
		if altErr := d.postCommandToScheduler(ctx, alt, cmd); altErr == nil {
			d.updateHostRoute(cmd.HostName, alt)
			return nil
		} else {
			lastErr = altErr
		}
	}
	return lastErr
}

// SendGlobalCommand broadcasts a cluster-wide command (such as contact downtimes
// or hostgroup downtimes) to every active Scheduler so all realms enforce the change consistently.
func (d *Daemon) SendGlobalCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	if (cmd.Kind == domain.CmdScheduleContactDowntime || cmd.Kind == domain.CmdScheduleHostgroupDowntime) &&
		strings.TrimSpace(cmd.TargetID) == "" {
		cmd.TargetID = uuid.NewString()
	}
	return d.broadcastCommand(ctx, cmd, false)
}

func (d *Daemon) broadcastCommand(ctx context.Context, cmd domain.ExternalCommand, anySuccess bool) error {
	urls := d.activeSchedulerURLs()
	if len(urls) == 0 {
		return fmt.Errorf("no active scheduler available")
	}
	var (
		mu        sync.Mutex
		errs      []error
		succeeded bool
		g         errgroup.Group
	)
	g.SetLimit(16)
	for _, u := range urls {
		targetURL := u
		g.Go(func() error {
			if err := d.postCommandToScheduler(ctx, targetURL, cmd); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			} else {
				mu.Lock()
				succeeded = true
				mu.Unlock()
			}
			return nil
		})
	}
	if waitErr := g.Wait(); waitErr != nil {
		errs = append(errs, waitErr)
	}
	if anySuccess && succeeded {
		return nil
	}
	return errors.Join(errs...)
}

// SubmitPassive routes a passive check via a Receiver if available, else directly to
// the owning Scheduler with HTTP 421, 503, and 409 route eviction and retry.
func (d *Daemon) SubmitPassive(ctx context.Context, req rpc.PassiveCheckRequest) error {
	if req.LeaderEpoch == 0 {
		req.LeaderEpoch = d.leaderEpoch.Load()
	}
	d.mu.RLock()
	receivers := append([]rpc.PeerEndpoint(nil), d.receivers...)
	d.mu.RUnlock()
	var lastRecvErr error
	for _, rv := range receivers {
		if !rv.Active || rv.BaseURL() == "" {
			continue
		}
		if err := d.client.SubmitPassive(ctx, rv.BaseURL(), req); err == nil {
			return nil
		} else {
			lastRecvErr = err
		}
	}
	targetURL, err := d.schedulerForHost(req.HostName)
	if err != nil {
		if lastRecvErr != nil {
			return errors.Join(lastRecvErr, err)
		}
		return err
	}
	if req.SchedulerEpoch == 0 {
		req.SchedulerEpoch = d.schedulerEpochForURL(targetURL)
	}
	err = d.client.SubmitPassive(ctx, targetURL, req)
	if err == nil || !isRetryableRouteErr(err) {
		return err
	}

	d.evictHostRoute(req.HostName, targetURL)
	lastErr := err
	for _, alt := range d.activeSchedulerURLs() {
		if alt == "" || alt == targetURL {
			continue
		}
		altReq := req
		altReq.SchedulerEpoch = d.schedulerEpochForURL(alt)
		if altErr := d.client.SubmitPassive(ctx, alt, altReq); altErr == nil {
			d.updateHostRoute(req.HostName, alt)
			return nil
		} else {
			lastErr = altErr
		}
	}
	return lastErr
}

// GetTopology fetches live cluster topology from the active Arbiter (falling back to Store).
func (d *Daemon) GetTopology(ctx context.Context) (rpc.TopologySnapshot, error) {
	if len(d.arbiterCandidates()) > 0 {
		var topo rpc.TopologySnapshot
		if err := d.withArbiter(ctx, func(arbURL string) error {
			var callErr error
			topo, callErr = d.client.GetTopology(ctx, arbURL)
			return callErr
		}); err == nil {
			return topo, nil
		}
	}
	if d.store == nil {
		return rpc.TopologySnapshot{}, fmt.Errorf("store not configured")
	}
	daemons, err := d.store.ListDaemons(ctx)
	if err != nil {
		return rpc.TopologySnapshot{}, err
	}
	snap, snapErr := d.store.LatestConfigSnapshot(ctx)
	if snapErr != nil && !errors.Is(snapErr, store.ErrNotFound) {
		d.logger.Warn("load latest config snapshot failed during topology fallback", "err", snapErr)
	}
	out := rpc.TopologySnapshot{
		Realms:  []domain.Realm{},
		Daemons: daemons,
	}
	if snap != nil {
		out.ConfigHash = snap.Hash
		out.Source = snap.Source
	}
	return out, nil
}

func cachedArbiterGet[T any](
	d *Daemon,
	ctx context.Context,
	sfPrefix string,
	cacheHash *string,
	cacheVal *T,
	isPresent func(T) bool,
	cloneFn func(T) T,
	emptyVal T,
	fetch func(ctx context.Context, arbURL string) (T, error),
) (T, error) {
	if len(d.arbiterCandidates()) == 0 {
		return emptyVal, nil
	}
	if ctx == nil {
		ctx = context.Background() //nolint:contextcheck // defensive fallback for nil caller context
	}
	d.mu.RLock()
	curHash := d.configHash
	hasCached := curHash != "" && curHash == *cacheHash && isPresent(*cacheVal)
	var rawCached T
	if hasCached {
		rawCached = *cacheVal
	}
	d.mu.RUnlock()
	if hasCached {
		return cloneFn(rawCached), nil
	}

	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}

	ch := d.sfGroup.DoChan(sfPrefix+curHash, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var val T
		if err := d.withArbiter(sfCtx, func(arbURL string) error {
			var err error
			val, err = fetch(sfCtx, arbURL)
			return err
		}); err != nil {
			return nil, err
		}
		if curHash != "" {
			d.mu.Lock()
			if d.configHash == curHash {
				*cacheHash = curHash
				*cacheVal = cloneFn(val)
			}
			d.mu.Unlock()
		}
		return val, nil
	})
	select {
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			var zero T
			return zero, res.Err
		}
		return cloneFn(res.Val.(T)), nil
	}
}

// GetEdges fetches compiled dependency edges from Arbiter, cached per configHash
// with singleflight deduplication and a detached RPC context.
func (d *Daemon) GetEdges(ctx context.Context) ([]graph.Edge, error) {
	return cachedArbiterGet(
		d, ctx, "edges:", &d.edgesCacheHash, &d.edgesCache,
		func(v []graph.Edge) bool { return v != nil },
		slices.Clone[[]graph.Edge],
		nil,
		func(sfCtx context.Context, arbURL string) ([]graph.Edge, error) {
			var body struct {
				Edges []graph.Edge `json:"edges"`
			}
			if err := d.client.GetJSON(sfCtx, arbURL+"/rpc/impact-graph", &body); err != nil {
				return nil, err
			}
			return body.Edges, nil
		},
	)
}

// GetConfigObjects fetches compiled objects from Arbiter for the Config Browser UI.
// Cached per configHash as compact raw JSON bytes (zero GC pointers) and unmarshaled
// on demand so large object trees are never permanently pinned in Broker RAM.
func (d *Daemon) GetConfigObjects(ctx context.Context) (map[string]any, error) {
	if len(d.arbiterCandidates()) == 0 {
		return map[string]any{}, nil
	}
	raw, err := cachedArbiterGet(
		d, ctx, "cfg:", &d.cfgCacheHash, &d.cfgCache,
		func(v []byte) bool { return len(v) > 0 },
		func(v []byte) []byte { return v }, // immutable compact JSON bytes
		nil,
		func(sfCtx context.Context, arbURL string) ([]byte, error) {
			var msg json.RawMessage
			if err := d.client.GetJSON(sfCtx, arbURL+"/rpc/config-objects", &msg); err != nil {
				return nil, err
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, msg); err != nil {
				return nil, err
			}
			b := bytes.Clone(compact.Bytes())
			if len(b) == 0 || (b[0] != '{' && !bytes.Equal(b, []byte("null"))) {
				var check map[string]any
				if err := json.Unmarshal(b, &check); err != nil {
					return nil, err
				}
			}
			return b, nil
		},
	)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetDiscoveryRules fetches compiled discovery rules from Arbiter.
func (d *Daemon) GetDiscoveryRules(ctx context.Context) ([]domain.DiscoveryRule, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, nil
	}
	var body struct {
		Rules []domain.DiscoveryRule `json:"rules"`
	}
	if err := d.withArbiter(ctx, func(arbURL string) error {
		return d.client.GetJSON(ctx, arbURL+"/rpc/discovery-rules", &body)
	}); err != nil {
		return nil, err
	}
	return body.Rules, nil
}

// TriggerReload instructs the active Arbiter to hot-reload configuration.
func (d *Daemon) TriggerReload(ctx context.Context) (rpc.ReloadResponse, error) {
	if len(d.arbiterCandidates()) == 0 {
		return rpc.ReloadResponse{OK: false, Message: "arbiter URL not configured"}, fmt.Errorf("arbiter URL not configured")
	}
	var resp rpc.ReloadResponse
	err := d.withArbiter(ctx, func(arbURL string) error {
		var callErr error
		resp, callErr = d.client.TriggerReload(ctx, arbURL)
		return callErr
	})
	return resp, err
}

// ListConfigFiles lists editable .cfg files managed by the active Arbiter.
func (d *Daemon) ListConfigFiles(ctx context.Context) ([]domain.ConfigFileEntry, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, fmt.Errorf("arbiter URL not configured")
	}
	var body rpc.ConfigFilesResponse
	if err := d.withArbiter(ctx, func(arbURL string) error {
		return d.client.GetJSON(ctx, arbURL+"/rpc/files", &body)
	}); err != nil {
		return nil, err
	}
	return body.Files, nil
}

// GetConfigFile retrieves a single editable .cfg file from the active Arbiter.
func (d *Daemon) GetConfigFile(ctx context.Context, relPath string) (*domain.ConfigFileEntry, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, fmt.Errorf("arbiter URL not configured")
	}
	var entry domain.ConfigFileEntry
	if err := d.withArbiter(ctx, func(arbURL string) error {
		target := arbURL + "/rpc/files?path=" + url.QueryEscape(relPath)
		return d.client.GetJSON(ctx, target, &entry)
	}); err != nil {
		return nil, err
	}
	return &entry, nil
}

// SaveConfigFile validates and atomically writes a .cfg file on the active Arbiter.
func (d *Daemon) SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	if len(d.arbiterCandidates()) == 0 {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: "arbiter URL not configured"}, fmt.Errorf("arbiter URL not configured")
	}
	var resp rpc.SaveConfigFileResponse
	err := d.withArbiter(ctx, func(arbURL string) error {
		return d.client.PutJSON(ctx, arbURL+"/rpc/files", req, &resp)
	})
	return resp, err
}

// DeleteConfigFile removes a .cfg file on the active Arbiter after staging validation.
func (d *Daemon) DeleteConfigFile(ctx context.Context, relPath string) error {
	return d.DeleteConfigFileWithRequest(ctx, rpc.DeleteConfigFileRequest{Path: relPath})
}

// DeleteConfigFileWithRequest removes a .cfg file on the active Arbiter while
// forwarding ExpectedSHA256, Author, and LeaderEpoch for optimistic concurrency fencing.
func (d *Daemon) DeleteConfigFileWithRequest(ctx context.Context, req rpc.DeleteConfigFileRequest) error {
	if len(d.arbiterCandidates()) == 0 {
		return fmt.Errorf("arbiter URL not configured")
	}
	q := url.Values{}
	q.Set("path", req.Path)
	if req.ExpectedSHA256 != "" {
		q.Set("expected_sha256", req.ExpectedSHA256)
	}
	if req.Author != "" {
		q.Set("author", req.Author)
	}
	if req.LeaderEpoch > 0 {
		q.Set("leader_epoch", strconv.FormatInt(req.LeaderEpoch, 10))
	}
	return d.withArbiter(ctx, func(arbURL string) error {
		target := arbURL + "/rpc/files?" + q.Encode()
		return d.client.DeleteJSON(ctx, target, nil)
	})
}

func (d *Daemon) arbiterCandidates() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return mergeArbiterURLs(nil, d.arbiterURL, d.arbiterURLs...)
}

func (d *Daemon) invalidateArbiterVerification() {
	d.mu.Lock()
	d.arbiterVerifiedAt = time.Time{}
	d.mu.Unlock()
}

// activeArbiterURL probes configured Arbiter candidates concurrently with a short
// bounded timeout and selects the active Arbiter (Info.Active == true) reporting the
// highest LeaderEpoch (breaking ties by candidate list order).
func (d *Daemon) activeArbiterURL(ctx context.Context) (string, error) {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return "", fmt.Errorf("arbiter URL not configured")
	}

	if len(candidates) == 1 {
		u := candidates[0]
		probeCtx, cancel := context.WithTimeout(ctx, arbiterProbeTimeout)
		resp, err := d.client.Ping(probeCtx, u)
		cancel()
		if err != nil {
			d.invalidateArbiterVerification()
			return "", fmt.Errorf("no active arbiter available: %w", err)
		}
		if resp.Info.Active {
			d.mu.Lock()
			d.arbiterURL = u
			d.arbiterVerifiedAt = d.clk.Now()
			d.mu.Unlock()
			return u, nil
		}
		d.invalidateArbiterVerification()
		return "", fmt.Errorf("no active arbiter available (all reachable arbiters are in standby)")
	}

	type probeResult struct {
		url    string
		active bool
		epoch  int64
		err    error
	}
	results := make([]probeResult, len(candidates))
	probeCtx, cancel := context.WithTimeout(ctx, arbiterProbeTimeout)
	defer cancel()

	var wg sync.WaitGroup
	for i, u := range candidates {
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()
			resp, err := d.client.Ping(probeCtx, target)
			results[idx] = probeResult{
				url:    target,
				active: err == nil && resp.Info.Active,
				epoch:  resp.LeaderEpoch,
				err:    err,
			}
		}(i, u)
	}
	wg.Wait()

	var (
		bestURL    string
		bestEpoch  int64
		hasBest    bool
		lastErr    error
		sawStandby bool
	)
	for _, res := range results {
		if res.err != nil {
			lastErr = res.err
			continue
		}
		if !res.active {
			sawStandby = true
			continue
		}
		if !hasBest || res.epoch > bestEpoch {
			hasBest = true
			bestURL = res.url
			bestEpoch = res.epoch
		}
	}

	if hasBest {
		d.mu.Lock()
		d.arbiterURL = bestURL
		d.arbiterVerifiedAt = d.clk.Now()
		d.mu.Unlock()
		return bestURL, nil
	}

	d.invalidateArbiterVerification()
	if sawStandby && lastErr == nil {
		return "", fmt.Errorf("no active arbiter available (all reachable arbiters are in standby)")
	}
	if lastErr != nil {
		return "", fmt.Errorf("no active arbiter available: %w", lastErr)
	}
	return "", fmt.Errorf("no active arbiter available")
}

func (d *Daemon) verifiedArbiterForTopology(ctx context.Context) (string, error) {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return "", fmt.Errorf("arbiter URL not configured")
	}
	arbURL, err := d.activeArbiterURL(ctx)
	if err == nil {
		return arbURL, nil
	}
	if len(candidates) == 1 && isHTTP404(err) {
		return candidates[0], nil
	}
	return "", err
}

func (d *Daemon) withArbiter(ctx context.Context, fn func(arbURL string) error) error {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return fmt.Errorf("arbiter URL not configured")
	}

	d.mu.RLock()
	cached := d.arbiterURL
	verifiedAt := d.arbiterVerifiedAt
	verifyTTL := d.arbiterVerifyTTL
	d.mu.RUnlock()

	if cached != "" && !verifiedAt.IsZero() && d.clk.Now().Sub(verifiedAt) < verifyTTL {
		if err := fn(cached); err == nil {
			return nil
		}
		d.invalidateArbiterVerification()
	}

	arbURL, err := d.activeArbiterURL(ctx)
	if err != nil {
		if len(candidates) == 1 && isHTTP404(err) {
			return fn(candidates[0])
		}
		return err
	}

	if err := fn(arbURL); err != nil {
		d.invalidateArbiterVerification()
		return err
	}
	return nil
}

func isHTTP404(err error) bool {
	return rpc.IsHTTPStatus(err, http.StatusNotFound)
}

func mergeArbiterURLs(existing []string, primary string, extras ...string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	add(primary)
	for _, u := range existing {
		add(u)
	}
	for _, u := range extras {
		add(u)
	}
	return out
}

func (d *Daemon) schedulerForHost(hostName string) (string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if u, ok := d.hostRoutes[hostName]; ok && u != "" {
		return u, nil
	}
	for _, s := range d.schedulers {
		if s.Active {
			return s.BaseURL(), nil
		}
	}
	return "", fmt.Errorf("no active scheduler available for host %q", hostName)
}
