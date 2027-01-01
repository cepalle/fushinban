// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/collectors"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	defaultCollectorTickInterval = time.Minute
	collectorLeaseKey            = "broker-collector-scheduler"
	collectorLeaseTTL            = 45 * time.Second
)

// runCollectorScheduler periodically runs enabled `define source` collectors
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

// RunDueCollectorsOnce checks all compiled `define source` objects under a cluster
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
	if reg == nil {
		reg = collectors.NewDefaultRegistry(netguard.DefaultStrictPolicy())
	}

	files := make(map[string]string)
	if entries, lErr := d.ListConfigFiles(ctx); lErr == nil {
		for _, f := range entries {
			if ef, gErr := d.GetConfigFile(ctx, f.Path); gErr == nil && ef != nil {
				files[f.Path] = ef.Content
			}
		}
	}

	for _, src := range parsed.Sources {
		if !src.Enabled {
			continue
		}
		interval := src.Interval
		if interval < time.Minute {
			interval = time.Hour
		}
		if prevRuns, rErr := d.store.ListCollectorRuns(ctx, src.Name, 1); rErr == nil && len(prevRuns) > 0 {
			if now.Sub(prevRuns[0].CompletedAt) < interval {
				continue
			}
		}
		col, fErr := reg.For(src.SourceType)
		if fErr != nil {
			continue
		}
		outcome, syncErr := collectors.SyncSource(ctx, src, col, files, parsed.Rules, "collector:"+src.Name)
		if syncErr != nil {
			d.logger.Warn("collector sync returned error", "source", src.Name, "err", syncErr)
		}
		if saveErr := d.store.SaveCollectorRun(ctx, outcome.Run); saveErr != nil {
			d.logger.Warn("save collector run failed", "source", src.Name, "err", saveErr)
		}
		if outcome.Draft != nil {
			if _, draftErr := d.store.SaveConfigDraft(ctx, *outcome.Draft); draftErr != nil {
				d.logger.Warn("save collector draft failed", "source", src.Name, "err", draftErr)
			}
		}
	}
	return nil
}

// CollectorRunStoreAccessor exposes SaveCollectorRun for compile-time verification.
var _ store.CollectorRunStore = (store.Store)(nil)
