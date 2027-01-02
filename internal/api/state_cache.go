// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const (
	defaultStateSnapshotTTL = 5 * time.Second
	maxStateSnapshotTTL     = time.Minute
	// snapshotLoadShare is how many times its own load time a snapshot is kept: reading the state
	// never takes more than a quarter of the time, however large the installation.
	snapshotLoadShare = 4
	// commandSettles is how long a command takes, at most, to go through the scheduler and reach
	// the store. What is read meanwhile may not show its effect yet, and is kept settlingTTL only.
	commandSettles = 3 * time.Second
	settlingTTL    = 250 * time.Millisecond
)

// liveStateSnapshot is the state of every host and service, as StateSummary tells it, shared by
// the screens that count, group and compare objects. None of them reads 250,000 services on each
// request. The statuses must not be modified.
type liveStateSnapshot struct {
	hosts     []domain.HostStatus
	services  []domain.ServiceStatus
	fetchedAt time.Time
	// ttl is how long it is served without being read again.
	ttl time.Duration
	// settling tells that it was read right after a command, whose effect it may not show.
	settling bool
	// results keeps what was computed from it, for the next ones who ask for the same thing.
	results resultMemo

	indexOnce sync.Once
	index     *stateIndex
}

// snapshotTTL returns how long a snapshot that took a given time to load is served.
func snapshotTTL(base, took time.Duration) time.Duration {
	if base <= 0 {
		base = defaultStateSnapshotTTL
	}
	return min(max(base, took*snapshotLoadShare), max(base, maxStateSnapshotTTL))
}

type stateSnapshotCache struct {
	ttl        time.Duration
	sf         singleflight.Group
	refreshing atomic.Bool
	mu         sync.RWMutex
	gen        uint64
	cur        *liveStateSnapshot
	// settledAt is when the effect of the last command is in the store for sure.
	settledAt time.Time
}

// load returns the state of the installation. One that has just expired is still served while the
// next one loads, so that those who look at a screen all day never wait for it; who comes back
// after a while waits for a fresh one.
func (c *stateSnapshotCache) load(ctx context.Context, st store.StateStore, now time.Time) (*liveStateSnapshot, error) {
	c.mu.RLock()
	cur := c.cur
	gen := c.gen
	c.mu.RUnlock()
	if cur != nil {
		age := now.Sub(cur.fetchedAt)
		if age < cur.ttl {
			return cur, nil
		}
		if age < 2*cur.ttl && !cur.settling {
			if c.refreshing.CompareAndSwap(false, true) {
				bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightQueryTimeout)
				go func() {
					defer cancel()
					defer c.refreshing.Store(false)
					c.mu.RLock()
					stale := c.gen != gen
					c.mu.RUnlock()
					if stale {
						return
					}
					if _, err := c.reload(bgCtx, st, now); err != nil {
						slog.Warn("refresh of the live state failed", "error", err)
					}
				}()
			}
			return cur, nil
		}
	}
	return c.reload(ctx, st, now)
}

// forget makes the next callers wait for a fresh state: an operator sees the effect of a command
// as soon as it is in the store. A monotonic generation counter and singleflight Forget ensure
// an older in-flight reload cannot overwrite the cache or coalesce post-command callers.
func (c *stateSnapshotCache) forget(now time.Time) {
	c.mu.Lock()
	c.gen++
	c.cur = nil
	c.settledAt = now.Add(commandSettles)
	c.sf.Forget("snapshot")
	c.mu.Unlock()
}

func (c *stateSnapshotCache) reload(ctx context.Context, st store.StateStore, now time.Time) (*liveStateSnapshot, error) {
	return doSingleflight(ctx, &c.sf, "snapshot", func(sfCtx context.Context) (*liveStateSnapshot, error) {
		c.mu.RLock()
		startGen := c.gen
		c.mu.RUnlock()

		started := time.Now()
		snap := &liveStateSnapshot{}
		g, gCtx := errgroup.WithContext(sfCtx)
		g.Go(func() (err error) {
			snap.hosts, err = st.ListHosts(gCtx, store.HostFilter{StatesOnly: true})
			return err
		})
		g.Go(func() (err error) {
			snap.services, err = st.ListServices(gCtx, store.ServiceFilter{StatesOnly: true})
			return err
		})
		if err := g.Wait(); err != nil {
			return nil, err
		}
		took := time.Since(started)
		snap.fetchedAt = now.Add(took)

		c.mu.Lock()
		defer c.mu.Unlock()
		snap.ttl = snapshotTTL(c.ttl, took)
		if snap.settling = now.Before(c.settledAt); snap.settling {
			snap.ttl = min(snap.ttl, snapshotTTL(settlingTTL, took))
		}
		if c.gen == startGen {
			c.cur = snap
		}
		return snap, nil
	})
}

// maxMemoResults bounds the results kept for one snapshot.
const maxMemoResults = 512

// resultMemo keeps what was computed from a snapshot: a wall of screens showing the same dashboard
// costs one computation. It goes away with the snapshot.
type resultMemo struct {
	mu      sync.Mutex
	entries map[memoKey]*memoEntry
}

// memoKey tells apart what two callers may see (scope, whose pointer the catalog keeps as long as
// the configuration) and what they asked for.
type memoKey struct {
	scope *catalog.Scope
	query string
}

type memoEntry struct {
	once  sync.Once
	value any
}

// memoized returns the result kept under key, computing it the first time. The result must not
// be modified.
func memoized[T any](m *resultMemo, key memoKey, compute func() T) T {
	m.mu.Lock()
	e := m.entries[key]
	if e == nil {
		if len(m.entries) >= maxMemoResults {
			m.mu.Unlock()
			return compute()
		}
		if m.entries == nil {
			m.entries = make(map[memoKey]*memoEntry)
		}
		e = &memoEntry{}
		m.entries[key] = e
	}
	m.mu.Unlock()
	e.once.Do(func() { e.value = compute() })
	v, _ := e.value.(T)
	return v
}

// parsedConfigObjects caches lazily-unmarshaled typed sub-collections from an
// immutable configSnapshot so handlers (SLA, BP rule preview, collector sources,
// object schema, check diagnostics) never re-unmarshal snap.adminBody on every HTTP request.
type parsedConfigObjects struct {
	Settings         domain.GlobalSettings      `json:"settings"`
	Hosts            []domain.Host              `json:"hosts"`
	Services         []domain.Service           `json:"services"`
	Commands         []domain.Command           `json:"commands"`
	Contacts         []domain.Contact           `json:"contacts"`
	ContactGroups    []domain.ContactGroup      `json:"contact_groups"`
	NotificationWays []domain.NotificationWay   `json:"notification_ways"`
	HostGroups       []domain.HostGroup         `json:"host_groups"`
	ServiceGroups    []domain.ServiceGroup      `json:"service_groups"`
	HostDeps         []domain.HostDependency    `json:"host_dependencies"`
	ServiceDeps      []domain.ServiceDependency `json:"service_dependencies"`
	HostEscs         []domain.HostEscalation    `json:"host_escalations"`
	ServiceEscs      []domain.ServiceEscalation `json:"service_escalations"`
	TimePeriods      []domain.TimePeriod        `json:"time_periods"`
	Realms           []domain.Realm             `json:"realms"`
	CheckModulations []domain.CheckModulation   `json:"check_modulations"`
	MacroModulations []domain.MacroModulation   `json:"macro_modulations"`
	UserMacros       map[string]string          `json:"user_macros"`
	CollectorSources []domain.CollectorSource   `json:"collector_sources"`
	DiscoveryRules   []domain.DiscoveryRule     `json:"discovery_rules"`

	tpEval *timeperiod.Evaluator

	// Lazily built immutable lookup indexes populated once inside ensureLookupIndex().
	lookupOnce        sync.Once
	hostsByName       map[string]*domain.Host
	servicesByKey     map[domain.ServiceKey]*domain.Service
	commandsByName    map[string]domain.Command
	commandPtrsByName map[string]*domain.Command
	hostGroupsByName  map[string]*domain.HostGroup
	svcGroupsByName   map[string]*domain.ServiceGroup
	contactsByName    map[string]domain.Contact
	cgsByName         map[string]*domain.ContactGroup
	waysByName        map[string]domain.NotificationWay
	checkModsByName   map[string]*domain.CheckModulation
	macroModsByName   map[string]*domain.MacroModulation
	hostEscsByHost    map[string][]domain.HostEscalation
	svcEscsByKey      map[domain.ServiceKey][]domain.ServiceEscalation
}

func (p *parsedConfigObjects) ensureLookupIndex() {
	if p == nil {
		return
	}
	p.lookupOnce.Do(func() {
		p.hostsByName = make(map[string]*domain.Host, len(p.Hosts))
		for i := range p.Hosts {
			p.hostsByName[p.Hosts[i].Name] = &p.Hosts[i]
		}
		p.servicesByKey = make(map[domain.ServiceKey]*domain.Service, len(p.Services))
		for i := range p.Services {
			svc := &p.Services[i]
			p.servicesByKey[domain.ServiceKey{HostName: svc.HostName, Description: svc.Description}] = svc
		}
		p.commandsByName = make(map[string]domain.Command, len(p.Commands))
		p.commandPtrsByName = make(map[string]*domain.Command, len(p.Commands))
		for i := range p.Commands {
			p.commandsByName[p.Commands[i].Name] = p.Commands[i]
			p.commandPtrsByName[p.Commands[i].Name] = &p.Commands[i]
		}
		p.hostGroupsByName = make(map[string]*domain.HostGroup, len(p.HostGroups))
		for i := range p.HostGroups {
			p.hostGroupsByName[p.HostGroups[i].Name] = &p.HostGroups[i]
		}
		p.svcGroupsByName = make(map[string]*domain.ServiceGroup, len(p.ServiceGroups))
		for i := range p.ServiceGroups {
			p.svcGroupsByName[p.ServiceGroups[i].Name] = &p.ServiceGroups[i]
		}
		p.contactsByName = make(map[string]domain.Contact, len(p.Contacts))
		for _, contact := range p.Contacts {
			p.contactsByName[contact.Name] = contact
		}
		p.cgsByName = make(map[string]*domain.ContactGroup, len(p.ContactGroups))
		for i := range p.ContactGroups {
			cg := &p.ContactGroups[i]
			p.cgsByName[cg.Name] = cg
		}
		p.waysByName = make(map[string]domain.NotificationWay, len(p.NotificationWays))
		for _, way := range p.NotificationWays {
			p.waysByName[way.Name] = way
		}
		p.checkModsByName = make(map[string]*domain.CheckModulation, len(p.CheckModulations))
		for i := range p.CheckModulations {
			p.checkModsByName[p.CheckModulations[i].Name] = &p.CheckModulations[i]
		}
		p.macroModsByName = make(map[string]*domain.MacroModulation, len(p.MacroModulations))
		for i := range p.MacroModulations {
			p.macroModsByName[p.MacroModulations[i].Name] = &p.MacroModulations[i]
		}
		if len(p.HostEscs) > 0 {
			p.hostEscsByHost = make(map[string][]domain.HostEscalation)
			for _, esc := range p.HostEscs {
				p.hostEscsByHost[esc.HostName] = append(p.hostEscsByHost[esc.HostName], esc)
			}
		}
		if len(p.ServiceEscs) > 0 {
			p.svcEscsByKey = make(map[domain.ServiceKey][]domain.ServiceEscalation)
			for _, esc := range p.ServiceEscs {
				k := domain.ServiceKey{HostName: esc.HostName, Description: esc.ServiceDescription}
				p.svcEscsByKey[k] = append(p.svcEscsByKey[k], esc)
			}
		}
	})
}

func (p *parsedConfigObjects) hostByName(name string) *domain.Host {
	if p == nil {
		return nil
	}
	p.ensureLookupIndex()
	return p.hostsByName[name]
}

func (p *parsedConfigObjects) serviceByKey(key domain.ServiceKey) *domain.Service {
	if p == nil {
		return nil
	}
	p.ensureLookupIndex()
	return p.servicesByKey[key]
}

func (c *configSnapshot) parsedObjects() (*parsedConfigObjects, error) {
	if c == nil {
		return nil, nil
	}
	c.objectsOnce.Do(func() {
		var parsed parsedConfigObjects
		if err := json.Unmarshal(c.adminBody, &parsed); err != nil {
			c.objectsErr = err
			return
		}
		if len(c.userMacros) > 0 {
			parsed.UserMacros = c.userMacros
		}
		parsed.tpEval = timeperiod.NewEvaluator(parsed.TimePeriods)
		parsed.ensureLookupIndex()
		c.objects = &parsed
	})
	return c.objects, c.objectsErr
}
