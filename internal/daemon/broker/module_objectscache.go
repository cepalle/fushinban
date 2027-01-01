// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
)

// objectsCacheModule writes objects.cache each time the configuration changes.
type objectsCacheModule struct {
	broker  *Daemon
	now     func() time.Time
	version string
	out     outputFile
	hash    string // of the configuration written
}

func newObjectsCacheModule() BrokerModule { return &objectsCacheModule{now: time.Now} }

func (m *objectsCacheModule) Name() string          { return "objects-cache" }
func (m *objectsCacheModule) NeedsLongOutput() bool { return false }

func (m *objectsCacheModule) setBroker(d *Daemon) { m.broker = d }

func (m *objectsCacheModule) Init(ctx context.Context, cfg map[string]any) error {
	if m.broker == nil {
		return errors.New("objects-cache module needs a Broker")
	}
	out, err := openOutputFile(cfg, m.Name())
	if err != nil {
		return err
	}
	m.out, m.version = out, moduleVersion(cfg)
	if err := m.update(ctx); err != nil { // the Arbiter may start later: events will tell
		m.broker.logger.Info("objects-cache waits for the configuration", "err", err)
	}
	return nil
}

func (m *objectsCacheModule) HandleBroks(ctx context.Context, _ []domain.Brok) error {
	if hash := m.broker.currentConfigHash(); hash != "" && hash == m.hash {
		return nil
	}
	return m.update(ctx)
}

func (m *objectsCacheModule) update(ctx context.Context) error {
	hash := m.broker.currentConfigHash()
	raw, err := m.broker.compressedConfig(ctx)
	if err != nil || len(raw) == 0 {
		return err
	}
	objects, err := readConfig(raw, catalog.ReadObjects)
	if err != nil {
		return err
	}
	if err := m.out.replace(nagfmt.Objects(objects, m.version, m.now())); err != nil {
		return err
	}
	m.hash = hash
	return nil
}

func (m *objectsCacheModule) Close() error { return m.out.close() }
