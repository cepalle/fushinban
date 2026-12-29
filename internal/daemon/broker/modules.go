// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	moduleQueueCap          = 256
	moduleShutdownWaitLimit = 2 * time.Second
)

// BrokerModule is the pluggable extension interface for Broker event consumers
// (e.g. Graphite, InfluxDB, custom audit sinks, or Shinken-compatible broker modules).
type BrokerModule interface {
	Name() string
	Init(ctx context.Context, cfg map[string]any) error
	HandleBroks(ctx context.Context, broks []domain.Brok) error
	Close() error
}

var (
	globalModuleFactoriesMu sync.RWMutex
	globalModuleFactories   = make(map[string]func() BrokerModule)
)

// RegisterModuleFactory registers a named BrokerModule factory in the package-level
// registry so SatelliteConfig.Modules / Options.EnabledModules can instantiate it by name.
func RegisterModuleFactory(name string, factory func() BrokerModule) {
	key := normalizeModuleName(name)
	if key == "" || factory == nil {
		return
	}
	globalModuleFactoriesMu.Lock()
	globalModuleFactories[key] = factory
	globalModuleFactoriesMu.Unlock()
}

func lookupGlobalModuleFactory(name string) (func() BrokerModule, bool) {
	key := normalizeModuleName(name)
	globalModuleFactoriesMu.RLock()
	f, ok := globalModuleFactories[key]
	globalModuleFactoriesMu.RUnlock()
	return f, ok
}

func normalizeModuleName(name string) string {
	return strings.TrimSpace(name)
}

type moduleRunner struct {
	name    string
	mod     BrokerModule
	queue   chan []domain.Brok
	dropped atomic.Int64
	done    chan struct{}
}

func (r *moduleRunner) run(ctx context.Context, logger *slog.Logger, errCounter *atomic.Int64) {
	defer close(r.done)
	defer func() {
		if err := r.safeClose(logger, errCounter); err != nil {
			logger.Warn("broker module close failed", "module", r.name, "err", err)
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case batch := <-r.queue:
			if len(batch) == 0 {
				continue
			}
			r.safeHandle(ctx, batch, logger, errCounter)
		}
	}
}

func (r *moduleRunner) safeHandle(ctx context.Context, batch []domain.Brok, logger *slog.Logger, errCounter *atomic.Int64) {
	defer func() {
		if rec := recover(); rec != nil {
			errCounter.Add(1)
			logger.Error("broker module panicked in HandleBroks", "module", r.name, "panic", rec)
		}
	}()
	if err := r.mod.HandleBroks(ctx, batch); err != nil && ctx.Err() == nil {
		errCounter.Add(1)
		logger.Warn("broker module HandleBroks failed", "module", r.name, "count", len(batch), "err", err)
	}
}

func (r *moduleRunner) safeClose(logger *slog.Logger, errCounter *atomic.Int64) (retErr error) {
	defer func() {
		if rec := recover(); rec != nil {
			errCounter.Add(1)
			logger.Error("broker module panicked in Close", "module", r.name, "panic", rec)
			retErr = fmt.Errorf("module %q close panic: %v", r.name, rec)
		}
	}()
	if err := r.mod.Close(); err != nil {
		errCounter.Add(1)
		return err
	}
	return nil
}

func safeInitModule(ctx context.Context, mod BrokerModule, cfg map[string]any) (retErr error) {
	defer func() {
		if rec := recover(); rec != nil {
			retErr = fmt.Errorf("module %q init panic: %v", mod.Name(), rec)
		}
	}()
	return mod.Init(ctx, cfg)
}

// RegisterModuleFactory registers a named BrokerModule factory scoped to this Broker daemon.
// Instance-scoped factories take precedence over the package-level registry.
func (d *Daemon) RegisterModuleFactory(name string, factory func() BrokerModule) {
	key := normalizeModuleName(name)
	if key == "" || factory == nil {
		return
	}
	d.modMu.Lock()
	d.moduleFactories[key] = factory
	d.modMu.Unlock()
}

// RegisterModule initializes and starts a BrokerModule on its own isolated bounded worker queue.
func (d *Daemon) RegisterModule(mod BrokerModule) error {
	if mod == nil {
		return errors.New("broker module is nil")
	}
	name := normalizeModuleName(mod.Name())
	if name == "" {
		return errors.New("broker module name is empty")
	}

	d.modMu.Lock()
	if d.modClosed {
		d.modMu.Unlock()
		return errors.New("broker modules are closed")
	}
	if _, exists := d.modules[name]; exists {
		d.modMu.Unlock()
		return fmt.Errorf("broker module %q already registered", name)
	}
	modCtx := d.modCtx
	cfg := d.moduleConfigLocked(name)
	d.modMu.Unlock()

	if err := safeInitModule(modCtx, mod, cfg); err != nil {
		d.errors.Add(1)
		d.logger.Error("broker module init failed", "module", name, "err", err)
		return err
	}

	d.modMu.Lock()
	defer d.modMu.Unlock()
	if d.modClosed {
		// Daemon shut down while Init was running; close the newly initialized module cleanly.
		tmp := &moduleRunner{name: name, mod: mod}
		if closeErr := tmp.safeClose(d.logger, &d.errors); closeErr != nil {
			d.logger.Warn("broker module close failed", "module", name, "err", closeErr)
		}
		return errors.New("broker modules are closed")
	}
	if _, exists := d.modules[name]; exists {
		tmp := &moduleRunner{name: name, mod: mod}
		if closeErr := tmp.safeClose(d.logger, &d.errors); closeErr != nil {
			d.logger.Warn("broker module close failed", "module", name, "err", closeErr)
		}
		return fmt.Errorf("broker module %q already registered", name)
	}

	runner := &moduleRunner{
		name:  name,
		mod:   mod,
		queue: make(chan []domain.Brok, moduleQueueCap),
		done:  make(chan struct{}),
	}
	d.modules[name] = runner
	go runner.run(d.modCtx, d.logger, &d.errors)
	return nil
}

// EnableModules instantiates, initializes, and starts all named modules from the
// daemon-scoped or package-level factory registry (matching SatelliteConfig.Modules).
// Already-registered module names are skipped idempotently.
func (d *Daemon) EnableModules(names []string) error {
	var errs []error
	for _, raw := range names {
		name := normalizeModuleName(raw)
		if name == "" {
			continue
		}

		d.modMu.RLock()
		if d.modClosed {
			d.modMu.RUnlock()
			errs = append(errs, errors.New("broker modules are closed"))
			break
		}
		if _, already := d.modules[name]; already {
			d.modMu.RUnlock()
			continue
		}
		factory, ok := d.moduleFactories[name]
		d.modMu.RUnlock()

		if !ok {
			factory, ok = lookupGlobalModuleFactory(name)
		}
		if !ok || factory == nil {
			err := fmt.Errorf("unknown broker module %q", name)
			d.errors.Add(1)
			d.logger.Warn("failed to enable broker module", "module", name, "err", err)
			errs = append(errs, err)
			continue
		}

		mod := d.safeConstructModule(name, factory)
		if mod == nil {
			errs = append(errs, fmt.Errorf("broker module factory %q returned nil or panicked", name))
			continue
		}
		if err := d.RegisterModule(mod); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (d *Daemon) safeConstructModule(name string, factory func() BrokerModule) (mod BrokerModule) {
	defer func() {
		if rec := recover(); rec != nil {
			d.errors.Add(1)
			d.logger.Error("broker module factory panicked", "module", name, "panic", rec)
			mod = nil
		}
	}()
	return factory()
}

func (d *Daemon) moduleConfigLocked(name string) map[string]any {
	out := make(map[string]any)
	if len(d.opts.ModuleConfigs) == 0 {
		return out
	}
	if cfg, ok := d.opts.ModuleConfigs[name]; ok {
		for k, v := range cfg {
			out[k] = v
		}
		return out
	}
	// Case-insensitive fallback lookup.
	for k, cfg := range d.opts.ModuleConfigs {
		if strings.EqualFold(strings.TrimSpace(k), name) {
			for ck, cv := range cfg {
				out[ck] = cv
			}
			return out
		}
	}
	return out
}

// Modules returns the sorted names of all currently active registered BrokerModules.
func (d *Daemon) Modules() []string {
	d.modMu.RLock()
	defer d.modMu.RUnlock()
	out := make([]string, 0, len(d.modules))
	for name := range d.modules {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// dispatchModules fans out a deep-cloned brok batch non-blockingly to every registered
// BrokerModule's bounded queue so slow/failing/mutating modules never block or corrupt
// brok ingestion or sibling modules.
func (d *Daemon) dispatchModules(broks []domain.Brok) {
	if len(broks) == 0 {
		return
	}
	d.modMu.RLock()
	if d.modClosed || len(d.modules) == 0 {
		d.modMu.RUnlock()
		return
	}
	for _, r := range d.modules {
		batch := make([]domain.Brok, len(broks))
		for i, b := range broks {
			batch[i] = b.Clone()
		}
		select {
		case r.queue <- batch:
		default:
			r.dropped.Add(1)
			d.dispatchDropped.Add(1)
			d.logger.Warn("broker module queue full, dropping brok batch", "module", r.name, "count", len(batch))
		}
	}
	d.modMu.RUnlock()
}

// CloseModules cancels all BrokerModule worker goroutines and waits for each module's
// Close() method to complete cleanly without leaking a waiter goroutine on timeout.
// Safe to call multiple times.
func (d *Daemon) CloseModules() {
	d.modMu.Lock()
	if d.modClosed {
		d.modMu.Unlock()
		return
	}
	d.modClosed = true
	runners := make([]*moduleRunner, 0, len(d.modules))
	for _, r := range d.modules {
		runners = append(runners, r)
	}
	d.modCancel()
	d.modMu.Unlock()

	if len(runners) == 0 {
		return
	}

	timer := time.NewTimer(moduleShutdownWaitLimit)
	defer timer.Stop()
	for _, r := range runners {
		select {
		case <-r.done:
		case <-timer.C:
			d.logger.Warn("timed out waiting for broker module workers to finish shutdown", "count", len(runners))
			return
		}
	}
}
