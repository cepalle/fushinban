// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
)

const (
	defaultStateFileInterval = 10 * time.Second
	stateFileTimeout         = 30 * time.Second
)

// stateFileModule keeps up to date a file that describes the state of everything monitored. The
// state is read from the store: events only tell that it changed.
type stateFileModule struct {
	name   string
	render func(*nagfmt.State) []byte
	// everyInterval rewrites the file even when nothing changed: status.dat tells that way that
	// monitoring is alive.
	everyInterval bool

	broker    *Daemon
	now       func() time.Time
	version   string
	interval  time.Duration // 0 rewrites the file after each batch of events
	atTheEnd  bool          // writes the file only when the program stops
	startedAt time.Time

	mu       sync.Mutex // guards what follows, and serializes the writes
	activity nagfmt.Activity
	settings nagfmt.Settings
	hash     string // of the configuration the settings come from
	out      outputFile
	written  bool
	dirty    bool

	stop    context.CancelFunc
	stopped chan struct{}
}

func newStatusDatModule() BrokerModule {
	return &stateFileModule{name: "status-dat", render: nagfmt.Status, everyInterval: true, now: time.Now}
}

func newRetentionDatModule() BrokerModule {
	return &stateFileModule{name: "retention-dat", render: nagfmt.Retention, now: time.Now}
}

func (m *stateFileModule) Name() string          { return m.name }
func (m *stateFileModule) NeedsLongOutput() bool { return false }

func (m *stateFileModule) setBroker(d *Daemon) { m.broker = d }

func (m *stateFileModule) Init(ctx context.Context, cfg map[string]any) error {
	if m.broker == nil || m.broker.store == nil {
		return fmt.Errorf("%s module needs a store", m.name)
	}
	interval, err := cfgDuration(cfg, defaultStateFileInterval, "interval", "flush_interval", "status_update_interval", "retention_update_interval")
	if err != nil {
		return err
	}
	if interval < 0 {
		return fmt.Errorf("%s module interval must be >= 0", m.name)
	}
	m.out, err = openOutputFile(cfg, m.name)
	if err != nil {
		return err
	}
	m.version = moduleVersion(cfg)
	m.interval = interval
	m.atTheEnd = cfgString(cfg, "only_at_the_end") == "true"
	m.startedAt = m.now()
	m.stopped = make(chan struct{})
	if interval == 0 || m.atTheEnd {
		close(m.stopped)
		return nil
	}
	var loopCtx context.Context
	loopCtx, m.stop = context.WithCancel(ctx)
	go m.loop(loopCtx)
	return nil
}

func (m *stateFileModule) loop(ctx context.Context) {
	defer close(m.stopped)
	t := time.NewTicker(m.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.mu.Lock()
		var err error
		if m.dirty || m.everyInterval {
			err = m.writeLocked(ctx)
		}
		m.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			m.broker.errors.Add(1)
			m.broker.logger.Warn("broker module could not update its file", "module", m.name, "err", err)
		}
	}
}

func (m *stateFileModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	if len(broks) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirty = true
	if m.withDetails() {
		for i := range broks {
			m.activity.Note(&broks[i])
		}
	}
	if !m.atTheEnd && (m.interval == 0 || !m.written) {
		return m.writeLocked(ctx)
	}
	return nil
}

// writeLocked rewrites the file. After a failure it is still to be done.
func (m *stateFileModule) writeLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, stateFileTimeout)
	defer cancel()
	snapshot, err := m.broker.store.LoadRetention(ctx, nil)
	if err != nil {
		return fmt.Errorf("read the state: %w", err)
	}
	cat, err := m.broker.Catalog(ctx)
	if err != nil {
		return fmt.Errorf("read the configuration: %w", err)
	}
	state := &nagfmt.State{
		Version:           m.version,
		Now:               m.now(),
		StartedAt:         m.startedAt,
		PID:               os.Getpid(),
		Catalog:           cat,
		RetentionSnapshot: snapshot,
	}
	if m.withDetails() {
		if err := m.readSettingsLocked(ctx); err != nil {
			return fmt.Errorf("read the settings: %w", err)
		}
		m.activity.Observe(state)
		state.Activity, state.Settings = &m.activity, m.settings
	}
	if err := m.out.replace(m.render(state)); err != nil {
		return err
	}
	m.written, m.dirty = true, false
	return nil
}

// withDetails reports whether the file tells the settings of objects and the recent activity.
func (m *stateFileModule) withDetails() bool { return m.everyInterval }

func (m *stateFileModule) readSettingsLocked(ctx context.Context) error {
	hash := m.broker.currentConfigHash()
	if m.settings != nil && hash == m.hash {
		return nil
	}
	raw, err := m.broker.compressedConfig(ctx)
	if err != nil || len(raw) == 0 {
		return err
	}
	objects, err := readConfig(raw, catalog.ReadObjects)
	if err != nil {
		return err
	}
	m.settings, m.hash = nagfmt.SettingsOf(objects), hash
	return nil
}

func (m *stateFileModule) Close() error {
	if m.stop != nil {
		m.stop()
	}
	if m.stopped != nil {
		<-m.stopped
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var err error
	if m.dirty && m.out.root != nil {
		ctx, cancel := context.WithTimeout(context.Background(), moduleShutdownWaitLimit)
		defer cancel()
		err = m.writeLocked(ctx)
	}
	return errors.Join(err, m.out.close())
}
