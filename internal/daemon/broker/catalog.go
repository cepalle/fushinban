// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
)

// catalogCache keeps the parsed form of the last configuration read.
type catalogCache struct {
	mu     sync.Mutex
	raw    []byte
	parsed *catalog.Catalog
	// failure is what the last read led to, and answers for it until retryAt.
	failure error
	retryAt time.Time
}

// catalogRetryDelay keeps an Arbiter that does not answer from slowing down everything that
// needs the configuration.
const catalogRetryDelay = 5 * time.Second

// Catalog returns what is known of the compiled configuration. When no Arbiter answers, the last
// one read remains in force. It is nil, without an error, when there is no Arbiter to ask.
func (d *Daemon) Catalog(ctx context.Context) (*catalog.Catalog, error) {
	c := &d.catalog
	c.mu.Lock()
	failure, waiting := c.failure, time.Now().Before(c.retryAt)
	if waiting && c.parsed != nil {
		defer c.mu.Unlock()
		return c.parsed, nil
	}
	c.mu.Unlock()
	if waiting {
		return nil, failure
	}

	raw, err := d.configObjectsJSON(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			c.failure, c.retryAt = err, time.Now().Add(catalogRetryDelay)
			d.logger.Warn("could not read the configuration from the arbiter", "known", c.parsed != nil, "err", err)
		}
		if c.parsed != nil {
			return c.parsed, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if c.parsed != nil && bytes.Equal(raw, c.raw) {
		return c.parsed, nil
	}
	parsed, err := catalog.Parse(raw)
	if err != nil {
		return nil, err
	}
	c.raw, c.parsed = raw, parsed
	return parsed, nil
}

// settings returns the program-wide directives, those by default when none are known. It accepts
// a nil Daemon, which modules have when they run on their own.
func (d *Daemon) settings(ctx context.Context) domain.GlobalSettings {
	if d == nil {
		return domain.GlobalSettings{}
	}
	cat, _ := d.Catalog(ctx) //nolint:errcheck // already logged; the default settings apply
	return cat.Settings()
}

// configObjectsJSON fetches the compiled configuration from the Arbiter. It is cached per
// configHash as compact JSON, which costs the garbage collector nothing; callers must not modify
// it. It is empty when there is no Arbiter to ask.
func (d *Daemon) configObjectsJSON(ctx context.Context) ([]byte, error) {
	return cachedArbiterGet(
		d, ctx, "cfg:", &d.cfgCacheHash, &d.cfgCache,
		func(v []byte) bool { return len(v) > 0 },
		func(v []byte) []byte { return v }, // immutable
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
}

// GetConfigObjects returns the compiled objects for the Config Browser UI. They are decoded on
// demand so that large object trees are never permanently pinned in Broker RAM.
func (d *Daemon) GetConfigObjects(ctx context.Context) (map[string]any, error) {
	raw, err := d.configObjectsJSON(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}
