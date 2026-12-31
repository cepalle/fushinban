// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"io"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// catalogCache keeps the parsed form of the last configuration read.
type catalogCache struct {
	mu     sync.Mutex
	raw    []byte // compressed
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

	raw, err := d.compressedConfig(ctx)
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
	parsed, err := readConfig(raw, catalog.Read)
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

// compressedConfig fetches the compiled configuration from the Arbiter, and keeps it as long as
// configHash does not change. It stays compressed, fifty times smaller: see readConfig. It is
// empty when there is no Arbiter to ask. Callers must not modify it.
func (d *Daemon) compressedConfig(ctx context.Context) ([]byte, error) {
	return cachedArbiterGet(
		d, ctx, "cfg:", &d.cfgCacheHash, &d.cfgCache,
		func(v []byte) bool { return len(v) > 0 },
		func(v []byte) []byte { return v }, // immutable
		nil,
		func(sfCtx context.Context, arbURL string) ([]byte, error) {
			return d.client.GetCompressed(sfCtx, arbURL+"/rpc/config-objects")
		},
	)
}

func readConfig[T any](compressed []byte, read func(io.Reader) (T, error)) (T, error) {
	r, err := rpc.ReadCompressed(compressed)
	if err != nil {
		var zero T
		return zero, err
	}
	defer func() { _ = r.Close() }()
	return read(r)
}

// ConfigObjectsJSON returns the compiled objects for the Config Browser, null when there is no
// Arbiter to ask.
func (d *Daemon) ConfigObjectsJSON(ctx context.Context) ([]byte, error) {
	raw, err := d.compressedConfig(ctx)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return []byte("null"), nil
	}
	return readConfig(raw, io.ReadAll)
}
