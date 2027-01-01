// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const defaultStateSnapshotTTL = 5 * time.Second

// liveStateSnapshot caches lightweight host and service states (without long outputs)
// for a few seconds, shared across all callers via singleflight so Weather and
// wildcard BP rule previews never scan 250,000 services on every HTTP request.
type liveStateSnapshot struct {
	hosts     []domain.HostStatus
	services  []domain.ServiceStatus
	fetchedAt time.Time
}

type stateSnapshotCache struct {
	ttl time.Duration
	sf  singleflight.Group
	mu  sync.RWMutex
	cur *liveStateSnapshot
}

func (c *stateSnapshotCache) load(ctx context.Context, st store.StateStore, now time.Time) (*liveStateSnapshot, error) {
	ttl := c.ttl
	if ttl <= 0 {
		ttl = defaultStateSnapshotTTL
	}
	c.mu.RLock()
	cur := c.cur
	c.mu.RUnlock()
	if cur != nil && now.Sub(cur.fetchedAt) < ttl {
		return cur, nil
	}

	ch := c.sf.DoChan("snapshot", func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightQueryTimeout)
		defer cancel()
		var (
			hosts []domain.HostStatus
			svcs  []domain.ServiceStatus
		)
		g, gCtx := errgroup.WithContext(sfCtx)
		g.Go(func() (err error) {
			hosts, err = st.ListHosts(gCtx, store.HostFilter{OmitLongOutput: true})
			return err
		})
		g.Go(func() (err error) {
			svcs, err = st.ListServices(gCtx, store.ServiceFilter{OmitLongOutput: true})
			return err
		})
		if err := g.Wait(); err != nil {
			return nil, err
		}
		snap := &liveStateSnapshot{hosts: hosts, services: svcs, fetchedAt: now}
		c.mu.Lock()
		c.cur = snap
		c.mu.Unlock()
		return snap, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*liveStateSnapshot), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// parsedConfigObjects caches lazily-unmarshaled typed sub-collections from an
// immutable configSnapshot so handlers (SLA, BP rule preview, collector sources,
// object schema) never re-unmarshal snap.adminBody on every HTTP request.
type parsedConfigObjects struct {
	Hosts            []domain.Host            `json:"hosts"`
	Services         []domain.Service         `json:"services"`
	HostGroups       []domain.HostGroup       `json:"host_groups"`
	ServiceGroups    []domain.ServiceGroup    `json:"service_groups"`
	TimePeriods      []domain.TimePeriod      `json:"time_periods"`
	Realms           []domain.Realm           `json:"realms"`
	CollectorSources []domain.CollectorSource `json:"collector_sources"`
	DiscoveryRules   []domain.DiscoveryRule   `json:"discovery_rules"`

	tpEval *timeperiod.Evaluator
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
		parsed.tpEval = timeperiod.NewEvaluator(parsed.TimePeriods)
		c.objects = &parsed
	})
	return c.objects, c.objectsErr
}
