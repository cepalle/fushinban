// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/memlimit"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	// What waits for a slow module, for a Broker of 1 GiB.
	moduleQueueCap          = 256
	moduleMaxQueuedBytes    = int64(32 << 20)
	moduleShutdownWaitLimit = 2 * time.Second
	moduleFinishLimit       = time.Second
)

// BrokerModule is the pluggable extension interface for Broker event consumers
// (e.g. Graphite, InfluxDB, custom audit sinks, or Shinken-compatible broker modules).
type BrokerModule interface {
	Name() string
	Init(ctx context.Context, cfg map[string]any) error
	HandleBroks(ctx context.Context, broks []domain.Brok) error
	Close() error
}

// brokerAwareModule is implemented by the built-in modules that need the state or the
// configuration known to the Broker. setBroker is called before Init.
type brokerAwareModule interface {
	setBroker(d *Daemon)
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

type queuedModuleBatch struct {
	broks []domain.Brok
	bytes int64
}

func moduleBatchApproxBytes(broks []domain.Brok) int64 {
	var total int64
	for i := range broks {
		total += int64(len(broks[i].Payload)+len(broks[i].LongOutputBlob)+len(broks[i].LongOutputSHA256)+len(broks[i].Source)) + 128
	}
	return total
}

type moduleRunner struct {
	name           string
	mod            BrokerModule
	queue          chan queuedModuleBatch
	queuedBytes    atomic.Int64
	maxQueuedBytes int64
	dropped        atomic.Int64
	stop           context.CancelFunc
	done           chan struct{}
}

func (r *moduleRunner) byteLimit() int64 {
	if r.maxQueuedBytes > 0 {
		return r.maxQueuedBytes
	}
	return memlimit.Scale(moduleMaxQueuedBytes)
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
			r.finish(logger, errCounter) //nolint:contextcheck // what is left is written after the end
			return
		case item := <-r.queue:
			r.queuedBytes.Add(-item.bytes)
			if len(item.broks) == 0 {
				continue
			}
			r.safeHandle(ctx, item.broks, logger, errCounter)
		}
	}
}

// finish gives the module what still waits: the last lines of a log tell why the program stopped.
func (r *moduleRunner) finish(logger *slog.Logger, errCounter *atomic.Int64) {
	ctx, cancel := context.WithTimeout(context.Background(), moduleFinishLimit)
	defer cancel()
	for ctx.Err() == nil {
		select {
		case item := <-r.queue:
			r.queuedBytes.Add(-item.bytes)
			if len(item.broks) > 0 {
				r.safeHandle(ctx, item.broks, logger, errCounter)
			}
		default:
			return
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
func (d *Daemon) RegisterModule(mod BrokerModule) error { return d.registerModule(mod, nil) }

// removeModule stops a module, and waits until it has closed what it uses.
func (d *Daemon) removeModule(name string) {
	d.modMu.Lock()
	runner := d.modules[name]
	delete(d.modules, name)
	d.modMu.Unlock()
	if runner == nil {
		return
	}
	runner.stop()
	select {
	case <-runner.done:
	case <-time.After(moduleShutdownWaitLimit):
		d.logger.Warn("timed out waiting for a broker module to stop", "module", name)
	}
}

// registerModule starts a module with cfg or, when it is nil, with the configuration that the
// options hold for its name.
func (d *Daemon) registerModule(mod BrokerModule, cfg map[string]any) error {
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
	if cfg == nil {
		cfg = d.moduleConfigLocked(name)
	}
	d.modMu.Unlock()

	if aware, ok := mod.(brokerAwareModule); ok {
		aware.setBroker(d)
	}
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

	runCtx, stop := context.WithCancel(d.modCtx)
	runner := &moduleRunner{
		name:           name,
		mod:            mod,
		stop:           stop,
		queue:          make(chan queuedModuleBatch, memlimit.Scale(moduleQueueCap)),
		maxQueuedBytes: memlimit.Scale(moduleMaxQueuedBytes),
		done:           make(chan struct{}),
	}
	d.modules[name] = runner
	go runner.run(runCtx, d.logger, &d.errors)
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
		maps.Copy(out, cfg)
		return out
	}
	// Case-insensitive fallback lookup.
	for k, cfg := range d.opts.ModuleConfigs {
		if strings.EqualFold(strings.TrimSpace(k), name) {
			maps.Copy(out, cfg)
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

// dispatchModules fans out a deep-cloned (and sidecar-materialized) brok batch non-blockingly
// to every registered BrokerModule's bounded queue so slow/failing/mutating modules never block
// brok ingestion, corrupt sibling modules, or emit opaque compressed blobs.
func (d *Daemon) dispatchModules(broks []domain.Brok) {
	if len(broks) == 0 {
		return
	}
	d.modMu.RLock()
	if d.modClosed || len(d.modules) == 0 {
		d.modMu.RUnlock()
		return
	}
	runners := make([]*moduleRunner, 0, len(d.modules))
	for _, r := range d.modules {
		runners = append(runners, r)
	}
	d.modMu.RUnlock()

	materialized := d.materializeBroksForModules(broks)
	batchBytes := moduleBatchApproxBytes(materialized)

	d.modMu.RLock()
	closed := d.modClosed
	d.modMu.RUnlock()
	if closed {
		return
	}
	for ri, r := range runners {
		limit := r.byteLimit()
		if newQueued := r.queuedBytes.Add(batchBytes); newQueued > limit {
			r.queuedBytes.Add(-batchBytes)
			r.dropped.Add(1)
			d.dispatchDropped.Add(1)
			d.logger.Warn("broker module byte budget exceeded, dropping brok batch",
				"module", r.name, "count", len(materialized), "batch_bytes", batchBytes, "queued_bytes", newQueued-batchBytes)
			continue
		}
		var batch []domain.Brok
		if ri == len(runners)-1 && len(materialized) > 0 && &materialized[0] != &broks[0] {
			// Last module can take ownership of the freshly materialized slice without re-cloning.
			batch = materialized
		} else {
			batch = make([]domain.Brok, len(materialized))
			for i, b := range materialized {
				batch[i] = b.Clone()
			}
		}
		select {
		case r.queue <- queuedModuleBatch{broks: batch, bytes: batchBytes}:
		default:
			r.queuedBytes.Add(-batchBytes)
			r.dropped.Add(1)
			d.dispatchDropped.Add(1)
			d.logger.Warn("broker module queue full, dropping brok batch", "module", r.name, "count", len(batch))
		}
	}
}

func (d *Daemon) materializeBroksForModules(broks []domain.Brok) []domain.Brok {
	needs := false
	for i := range broks {
		if broks[i].LongOutputMode != "" || broks[i].Type == domain.BrokInitialSync {
			needs = true
			break
		}
	}
	if !needs {
		return broks
	}
	var codecProvider store.OutputCodecProvider
	if cp, ok := d.store.(store.OutputCodecProvider); ok {
		codecProvider = cp
	}
	out := make([]domain.Brok, len(broks))
	for i, b := range broks {
		cp := b.Clone()
		if cp.Type == domain.BrokInitialSync {
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(cp.Payload, &p); err == nil && (len(p.HostLongSidecars) > 0 || len(p.ServiceLongSidecars) > 0) {
				if codecProvider != nil && codecProvider.OutputCodec() != nil {
					codec := codecProvider.OutputCodec()
					for idx, sc := range p.HostLongSidecars {
						if idx < len(p.Hosts) && sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 {
							if plain, derr := codec.Decode(d.modCtx, sc.DictID, sc.Blob); derr == nil {
								p.Hosts[idx].LongOutput = plain
							}
						}
					}
					for idx, sc := range p.ServiceLongSidecars {
						if idx < len(p.Services) && sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 {
							if plain, derr := codec.Decode(d.modCtx, sc.DictID, sc.Blob); derr == nil {
								p.Services[idx].LongOutput = plain
							}
						}
					}
				}
				p.HostLongSidecars = nil
				p.ServiceLongSidecars = nil
				if raw, merr := json.Marshal(p); merr == nil {
					cp.Payload = raw
				}
			}
			out[i] = cp
			continue
		}
		if cp.LongOutputMode == "" {
			out[i] = cp
			continue
		}
		var plain string
		var ok bool
		var decodedHost *domain.HostStatus
		var decodedSvc *domain.ServiceStatus
		if cp.LongOutputMode == domain.BrokLongOutputZstd && len(cp.LongOutputBlob) > 0 && codecProvider != nil && codecProvider.OutputCodec() != nil {
			if dec, derr := codecProvider.OutputCodec().Decode(d.modCtx, cp.LongOutputDictID, cp.LongOutputBlob); derr == nil {
				plain = dec
				ok = true
			}
		} else if cp.LongOutputMode == domain.BrokLongOutputUnchanged && d.store != nil {
			switch cp.Type {
			case domain.BrokHostStatus:
				var h domain.HostStatus
				if err := json.Unmarshal(cp.Payload, &h); err == nil {
					decodedHost = &h
					if stored, gerr := d.store.GetHost(d.modCtx, h.Name); gerr == nil && stored != nil {
						plain = stored.LongOutput
						ok = true
					}
				}
			case domain.BrokServiceStatus:
				var s domain.ServiceStatus
				if err := json.Unmarshal(cp.Payload, &s); err == nil {
					decodedSvc = &s
					if stored, gerr := d.store.GetService(d.modCtx, s.HostName, s.Description); gerr == nil && stored != nil {
						plain = stored.LongOutput
						ok = true
					}
				}
			default:
			}
		}
		if ok {
			switch cp.Type {
			case domain.BrokHostStatus:
				if decodedHost == nil {
					var h domain.HostStatus
					if err := json.Unmarshal(cp.Payload, &h); err == nil {
						decodedHost = &h
					}
				}
				if decodedHost != nil {
					decodedHost.LongOutput = plain
					if raw, merr := json.Marshal(decodedHost); merr == nil {
						cp.Payload = raw
					}
				}
			case domain.BrokServiceStatus:
				if decodedSvc == nil {
					var s domain.ServiceStatus
					if err := json.Unmarshal(cp.Payload, &s); err == nil {
						decodedSvc = &s
					}
				}
				if decodedSvc != nil {
					decodedSvc.LongOutput = plain
					if raw, merr := json.Marshal(decodedSvc); merr == nil {
						cp.Payload = raw
					}
				}
			default:
			}
		}
		cp.LongOutputMode = ""
		cp.LongOutputDictID = 0
		cp.LongOutputSHA256 = ""
		cp.LongOutputBlob = nil
		out[i] = cp
	}
	return out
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
