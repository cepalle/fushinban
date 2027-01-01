// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cepalle/fushinban/internal/collectors"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultCollectorTickInterval = time.Minute
	collectorLeaseKey            = "broker-collector-scheduler"
	collectorLeaseTTL            = 45 * time.Second
)

// runCollectorScheduler periodically runs enabled `define fushinban_source` collectors
// whose interval has elapsed, persisting CollectorRun records and staging Lot 4
// ConfigDraft proposals without ever auto-deleting missing hosts.
func (d *Daemon) runCollectorScheduler(ctx context.Context) {
	ticker := time.NewTicker(defaultCollectorTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.mu.RLock()
			active := d.active
			d.mu.RUnlock()
			if !active {
				continue
			}
			runCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
			if err := d.RunDueCollectorsOnce(runCtx, d.clk.Now().UTC(), nil); err != nil {
				d.logger.Warn("scheduled collector tick failed", "err", err)
			}
			cancel()
		}
	}
}

// RunDueCollectorsOnce checks all compiled `define fushinban_source` objects under a cluster
// lease and runs those due since their last CollectorRun.
func (d *Daemon) RunDueCollectorsOnce(ctx context.Context, now time.Time, reg *collectors.Registry) error {
	if d.store == nil {
		return nil
	}
	if _, acquired, err := d.store.AcquireOrRenewLease(ctx, collectorLeaseKey, d.instanceID, collectorLeaseTTL); err != nil {
		return fmt.Errorf("acquire collector lease: %w", err)
	} else if !acquired {
		return nil
	}

	rawBytes, err := d.ConfigObjectsJSON(ctx)
	if err != nil {
		return err
	}
	var parsed struct {
		Sources []domain.CollectorSource `json:"collector_sources"`
		Rules   []domain.DiscoveryRule   `json:"discovery_rules"`
	}
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		return fmt.Errorf("decode collector sources: %w", err)
	}
	if len(parsed.Sources) == 0 {
		return nil
	}

	// Check which sources are due FIRST before fetching any config files from Arbiter.
	lastCompleted := make(map[string]time.Time, len(parsed.Sources))
	for _, src := range parsed.Sources {
		if !src.Enabled {
			continue
		}
		if prevRuns, rErr := d.store.ListCollectorRuns(ctx, src.Name, 1); rErr == nil && len(prevRuns) > 0 {
			lastCompleted[src.Name] = prevRuns[0].CompletedAt
		}
	}
	due := selectDueCollectorSources(parsed.Sources, lastCompleted, now)
	if len(due) == 0 {
		return nil
	}

	if reg == nil {
		reg = collectors.NewDefaultRegistry(d.opts.DiscoveryPolicy)
		defer reg.Close()
	}

	// The whole configuration, or nothing: a source would propose the hosts of a file that could not
	// be read a second time. Fetch all config files in one bulk RPC (with graceful fallback).
	entries, err := d.ListConfigFilesWithContent(ctx)
	if err != nil {
		return fmt.Errorf("list configuration files: %w", err)
	}
	files := make(map[string]string, len(entries))
	for _, f := range entries {
		files[f.Path] = f.Content
	}

	for _, src := range due {
		col, fErr := reg.For(src.SourceType)
		if fErr != nil {
			continue
		}
		outcome, syncErr := collectors.SyncSource(ctx, src, col, files, parsed.Rules, "collector:"+src.Name)
		if syncErr != nil {
			d.logger.Warn("collector sync returned error", "source", src.Name, "err", syncErr)
		}
		if draftErr := collectors.SaveDraft(ctx, d.store, src.Name, &outcome); draftErr != nil {
			d.logger.Warn("save collector draft failed", "source", src.Name, "err", draftErr)
		}
		if saveErr := d.store.SaveCollectorRun(ctx, outcome.Run); saveErr != nil {
			d.logger.Warn("save collector run failed", "source", src.Name, "err", saveErr)
		}
	}
	return nil
}

// CollectorRunStoreAccessor exposes SaveCollectorRun for compile-time verification.
var _ store.CollectorRunStore = (store.Store)(nil)
