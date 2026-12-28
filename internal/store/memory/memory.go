// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

const maxNotifyPayloadBytes = 7500

type hourlyKey struct {
	bucket      time.Time
	hostName    string
	serviceDesc string
	metric      string
}

type hourlyBucket struct {
	bucket      time.Time
	hostName    string
	serviceDesc string
	metric      string
	avgVal      float64
	minVal      float64
	maxVal      float64
	samples     int
	uom         string
	warn        *float64
	crit        *float64
}

type metricCatalogKey struct {
	hostName    string
	serviceDesc string
	metric      string
}

type fenceMark struct {
	epoch int64
	seq   int64
}

type brokIdempKey struct {
	source  string
	epoch   int64
	seq     int64
	itemIdx int
}

type perfIdempKey struct {
	timeUnixNano int64
	source       string
	epoch        int64
	seq          int64
	itemIdx      int
}

// Store is a thread-safe in-memory implementation of store.Store and all Wave 1
// coordination, fencing, pagination, canonical config, auth security, and outbox
// interfaces with full behavioral parity against postgres.Store.
type Store struct {
	mu               sync.RWMutex
	hosts            map[string]domain.HostStatus
	hostFences       map[string]fenceMark
	services         map[domain.ServiceKey]domain.ServiceStatus
	serviceFences    map[domain.ServiceKey]fenceMark
	history          []domain.StateHistoryEntry
	historyIdemp     map[brokIdempKey]struct{}
	perfdata         []domain.PerfdataPoint
	perfIdemp        map[perfIdempKey]struct{}
	metricCatalog    map[metricCatalogKey]time.Time
	perfdataHourly   map[hourlyKey]hourlyBucket
	downtimes        map[string]domain.Downtime
	contactDowntimes map[string]domain.ContactDowntime
	acks             map[string]domain.Acknowledgement
	comments         map[string]domain.Comment
	notifications    []store.NotificationLogEntry
	notifIdemp       map[brokIdempKey]struct{}
	audit            []domain.AuditEntry
	daemons          map[string]domain.DaemonInfo
	snapshots        []domain.ConfigSnapshot
	configRevisions  []domain.ConfigRevision
	users            map[string]store.User
	discoveryRuns    []domain.DiscoveryRun
	leases           map[string]store.Lease
	brokCursors      map[string]store.BrokCursor
	canonicalConfigs map[string]store.CanonicalConfigFile
	oidcStates       map[string]store.OIDCState
	outbox           map[string]store.OutboxEntry
	outboxByIdemp    map[string]string
	nextID           int64

	lastRunAt       *time.Time
	lastRollupHour  *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64

	eventMu         sync.RWMutex
	eventSubs       map[uint64]chan []byte
	nextSubID       uint64
	droppedPublish  atomic.Int64
	droppedDispatch atomic.Int64
}

var (
	_ store.Store                   = (*Store)(nil)
	_ store.BrokBatchStore          = (*Store)(nil)
	_ store.LeaseStore              = (*Store)(nil)
	_ store.BrokCursorStore         = (*Store)(nil)
	_ store.FencedStateStore        = (*Store)(nil)
	_ store.PaginatedStateStore     = (*Store)(nil)
	_ store.CanonicalConfigStore    = (*Store)(nil)
	_ store.AuthSecurityStore       = (*Store)(nil)
	_ store.NotificationOutboxStore = (*Store)(nil)
)

func New() *Store {
	return &Store{
		hosts:            make(map[string]domain.HostStatus),
		hostFences:       make(map[string]fenceMark),
		services:         make(map[domain.ServiceKey]domain.ServiceStatus),
		serviceFences:    make(map[domain.ServiceKey]fenceMark),
		historyIdemp:     make(map[brokIdempKey]struct{}),
		perfIdemp:        make(map[perfIdempKey]struct{}),
		metricCatalog:    make(map[metricCatalogKey]time.Time),
		perfdataHourly:   make(map[hourlyKey]hourlyBucket),
		downtimes:        make(map[string]domain.Downtime),
		contactDowntimes: make(map[string]domain.ContactDowntime),
		acks:             make(map[string]domain.Acknowledgement),
		comments:         make(map[string]domain.Comment),
		notifIdemp:       make(map[brokIdempKey]struct{}),
		daemons:          make(map[string]domain.DaemonInfo),
		users:            make(map[string]store.User),
		leases:           make(map[string]store.Lease),
		brokCursors:      make(map[string]store.BrokCursor),
		canonicalConfigs: make(map[string]store.CanonicalConfigFile),
		oidcStates:       make(map[string]store.OIDCState),
		outbox:           make(map[string]store.OutboxEntry),
		outboxByIdemp:    make(map[string]string),
		eventSubs:        make(map[uint64]chan []byte),
	}
}

func (s *Store) Ping(context.Context) error { return nil }
func (s *Store) Close()                     {}
func (s *Store) DroppedPublish() int64      { return s.droppedPublish.Load() }
func (s *Store) DroppedDispatch() int64     { return s.droppedDispatch.Load() }

func allowFencedUpdate(existing fenceMark, epoch, seq int64) bool {
	if epoch > existing.epoch {
		return true
	}
	if epoch < existing.epoch {
		return false
	}
	return seq >= existing.seq || seq == 0
}

func nextFenceMark(existing fenceMark, epoch, seq int64) fenceMark {
	if epoch > existing.epoch {
		return fenceMark{epoch: epoch, seq: seq}
	}
	if seq > 0 {
		return fenceMark{epoch: epoch, seq: seq}
	}
	return fenceMark{epoch: epoch, seq: existing.seq}
}

func (s *Store) upsertHostLocked(h domain.HostStatus, epoch, seq int64) {
	if prev, ok := s.hostFences[h.Name]; ok && !allowFencedUpdate(prev, epoch, seq) {
		return
	}
	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = time.Now().UTC()
	}
	s.hosts[h.Name] = *h.Clone()
	s.hostFences[h.Name] = nextFenceMark(s.hostFences[h.Name], epoch, seq)
}

func (s *Store) upsertServiceLocked(svc domain.ServiceStatus, epoch, seq int64) {
	k := svc.Key()
	if prev, ok := s.serviceFences[k]; ok && !allowFencedUpdate(prev, epoch, seq) {
		return
	}
	if svc.UpdatedAt.IsZero() {
		svc.UpdatedAt = time.Now().UTC()
	}
	s.services[k] = *svc.Clone()
	s.serviceFences[k] = nextFenceMark(s.serviceFences[k], epoch, seq)
}

func (s *Store) UpsertHostStatus(_ context.Context, h domain.HostStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upsertHostLocked(h, 0, 0)
	return nil
}

func (s *Store) UpsertServiceStatus(_ context.Context, svc domain.ServiceStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upsertServiceLocked(svc, 0, 0)
	return nil
}

func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.SyncSchedulerStateFenced(ctx, schedulerName, 0, hosts, services)
}

func (s *Store) SyncSchedulerStateFenced(_ context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncSchedulerStateLocked(schedulerName, epoch, hosts, services)
}

func (s *Store) syncSchedulerStateLocked(schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	if schedulerName != "" && epoch > 0 {
		var maxEpoch int64
		if cur, ok := s.brokCursors[schedulerName]; ok && cur.SchedulerEpoch > maxEpoch {
			maxEpoch = cur.SchedulerEpoch
		}
		for name, h := range s.hosts {
			if h.SchedulerName == schedulerName && s.hostFences[name].epoch > maxEpoch {
				maxEpoch = s.hostFences[name].epoch
			}
		}
		for k, svc := range s.services {
			if svc.SchedulerName == schedulerName && s.serviceFences[k].epoch > maxEpoch {
				maxEpoch = s.serviceFences[k].epoch
			}
		}
		if maxEpoch > epoch {
			return store.ErrStaleEpoch
		}
	}

	keepH := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		h.SchedulerName = schedulerName
		keepH[h.Name] = true
		s.upsertHostLocked(h, epoch, 0)
	}
	keepS := make(map[domain.ServiceKey]bool, len(services))
	for _, svc := range services {
		svc.SchedulerName = schedulerName
		keepS[svc.Key()] = true
		s.upsertServiceLocked(svc, epoch, 0)
	}
	if schedulerName != "" {
		for k, h := range s.hosts {
			if h.SchedulerName == schedulerName && !keepH[k] && s.hostFences[k].epoch <= epoch {
				delete(s.hosts, k)
				delete(s.hostFences, k)
			}
		}
		for k, svc := range s.services {
			if svc.SchedulerName == schedulerName && !keepS[k] && s.serviceFences[k].epoch <= epoch {
				delete(s.services, k)
				delete(s.serviceFences, k)
			}
		}
		if epoch > 0 {
			cur, ok := s.brokCursors[schedulerName]
			if !ok || epoch > cur.SchedulerEpoch {
				s.brokCursors[schedulerName] = store.BrokCursor{
					SchedulerName:  schedulerName,
					SchedulerEpoch: epoch,
					LastSeq:        0,
					UpdatedAt:      time.Now().UTC(),
				}
			}
		}
	}
	return nil
}

func (s *Store) filterHostsLocked(f store.HostFilter) []domain.HostStatus {
	q := strings.ToLower(f.Query)
	var out []domain.HostStatus
	for _, h := range s.hosts {
		if f.State != "" {
			if st, ok := domain.ParseHostState(f.State); ok && h.State != st {
				continue
			}
		}
		if f.Realm != "" && h.Realm != f.Realm {
			continue
		}
		if f.HostGroup != "" && !contains(h.HostGroups, f.HostGroup) {
			continue
		}
		if f.Problem && !h.State.IsProblem() {
			continue
		}
		if f.Unhandled && (!h.IsProblem || !h.State.IsProblem() || h.Acknowledged || h.InDowntime) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(h.Name+" "+h.Alias+" "+h.Address+" "+h.Output), q) {
			continue
		}
		out = append(out, *h.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		switch f.Sort {
		case "impact":
			if out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
				return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
			}
			if out[i].State != out[j].State {
				return out[i].State > out[j].State
			}
		case "state":
			if out[i].State != out[j].State {
				return out[i].State > out[j].State
			}
			if out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
				return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
			}
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Store) ListHosts(_ context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.filterHostsLocked(f)
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return nil, nil
		}
		out = out[f.Offset:]
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (s *Store) ListHostsPage(_ context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	all := s.filterHostsLocked(f)
	total := len(all)
	offset := max(f.Offset, 0)
	if total == 0 || offset >= total {
		return nil, total, nil
	}
	page := all[offset:]
	if f.Limit > 0 && len(page) > f.Limit {
		page = page[:f.Limit]
	}
	return page, total, nil
}

func (s *Store) GetHost(_ context.Context, name string) (*domain.HostStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[name]
	if !ok {
		return nil, store.ErrNotFound
	}
	return h.Clone(), nil
}

func (s *Store) filterServicesLocked(f store.ServiceFilter) []domain.ServiceStatus {
	q := strings.ToLower(f.Query)
	var out []domain.ServiceStatus
	for _, svc := range s.services {
		if f.State != "" {
			if st, ok := domain.ParseServiceState(f.State); ok && svc.State != st {
				continue
			}
		}
		if f.HostName != "" && svc.HostName != f.HostName {
			continue
		}
		if f.Realm != "" && svc.Realm != f.Realm {
			continue
		}
		if f.ServiceGroup != "" && !contains(svc.ServiceGroups, f.ServiceGroup) {
			continue
		}
		if f.BPOnly && svc.BPRule == "" {
			continue
		}
		if f.Problem && !svc.State.IsProblem() {
			continue
		}
		if f.Unhandled && (!svc.IsProblem || !svc.State.IsProblem() || svc.Acknowledged || svc.InDowntime) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(svc.HostName+" "+svc.Description+" "+svc.Output), q) {
			continue
		}
		out = append(out, *svc.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		switch f.Sort {
		case "impact":
			if out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
				return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
			}
			if out[i].State != out[j].State {
				return out[i].State > out[j].State
			}
		case "state":
			if out[i].State != out[j].State {
				return out[i].State > out[j].State
			}
			if out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
				return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
			}
		}
		if out[i].HostName != out[j].HostName {
			return out[i].HostName < out[j].HostName
		}
		return out[i].Description < out[j].Description
	})
	return out
}

func (s *Store) ListServices(_ context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.filterServicesLocked(f)
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return nil, nil
		}
		out = out[f.Offset:]
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (s *Store) ListServicesPage(_ context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	all := s.filterServicesLocked(f)
	total := len(all)
	offset := max(f.Offset, 0)
	if total == 0 || offset >= total {
		return nil, total, nil
	}
	page := all[offset:]
	if f.Limit > 0 && len(page) > f.Limit {
		page = page[:f.Limit]
	}
	return page, total, nil
}

func (s *Store) GetService(_ context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	svc, ok := s.services[domain.ServiceKey{HostName: hostName, Description: desc}]
	if !ok {
		return nil, store.ErrNotFound
	}
	return svc.Clone(), nil
}

func (s *Store) ListRootProblems(ctx context.Context) ([]store.ProblemSummary, error) {
	hosts, err := s.ListHosts(ctx, store.HostFilter{Problem: true})
	if err != nil {
		return nil, err
	}
	services, err := s.ListServices(ctx, store.ServiceFilter{Problem: true})
	if err != nil {
		return nil, err
	}
	var out []store.ProblemSummary
	for _, h := range hosts {
		if !h.IsProblem {
			continue
		}
		out = append(out, store.ProblemSummary{
			ObjectType: domain.ObjectHost, HostName: h.Name, State: h.State.String(),
			StateType: h.StateType, Output: h.Output, BusinessImpact: h.BusinessImpact,
			EffectiveBusinessImpact: h.EffectiveBusinessImpact, Acknowledged: h.Acknowledged,
			InDowntime: h.InDowntime, Flapping: h.Flapping, Impacts: h.Impacts,
			ProblemStartedAt: h.ProblemStartedAt, LastCheck: h.LastCheck, Realm: h.Realm,
		})
	}
	for _, svc := range services {
		if !svc.IsProblem {
			continue
		}
		out = append(out, store.ProblemSummary{
			ObjectType: domain.ObjectService, HostName: svc.HostName, ServiceDesc: svc.Description,
			State: svc.State.String(), StateType: svc.StateType, Output: svc.Output,
			BusinessImpact: svc.BusinessImpact, EffectiveBusinessImpact: svc.EffectiveBusinessImpact,
			Acknowledged: svc.Acknowledged, InDowntime: svc.InDowntime, Flapping: svc.Flapping,
			Impacts: svc.Impacts, ProblemStartedAt: svc.ProblemStartedAt, LastCheck: svc.LastCheck, Realm: svc.Realm,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
			return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
		}
		if out[i].HostName != out[j].HostName {
			return out[i].HostName < out[j].HostName
		}
		return out[i].ServiceDesc < out[j].ServiceDesc
	})
	return out, nil
}

func (s *Store) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	stats := store.OverviewStats{
		HostsByState:    map[string]int{"UP": 0, "DOWN": 0, "UNREACHABLE": 0, "PENDING": 0},
		ServicesByState: map[string]int{"OK": 0, "WARNING": 0, "CRITICAL": 0, "UNKNOWN": 0, "PENDING": 0},
		StorageBackend:  "In-Memory",
	}
	s.mu.RLock()
	stats.TotalHosts = len(s.hosts)
	for _, h := range s.hosts {
		stats.HostsByState[h.State.String()]++
		if h.IsProblem {
			stats.RootProblems++
			if h.State.IsProblem() && !h.Acknowledged && !h.InDowntime {
				stats.UnhandledProblems++
			}
		}
		if h.IsImpact {
			stats.ImpactedNodes++
		}
	}
	stats.TotalServices = len(s.services)
	for _, svc := range s.services {
		stats.ServicesByState[svc.State.String()]++
		if svc.BPRule != "" {
			stats.BPRuleServices++
		}
		if svc.IsProblem {
			stats.RootProblems++
			if svc.State.IsProblem() && !svc.Acknowledged && !svc.InDowntime {
				stats.UnhandledProblems++
			}
		}
		if svc.IsImpact {
			stats.ImpactedNodes++
		}
	}
	stats.DaemonsTotal = len(s.daemons)
	for _, d := range s.daemons {
		if d.Healthy {
			stats.DaemonsHealthy++
		}
	}
	s.mu.RUnlock()
	probs, err := s.ListRootProblems(ctx)
	if err != nil {
		return stats, err
	}
	if len(probs) > 10 {
		probs = probs[:10]
	}
	stats.TopImpacts = probs
	return stats, nil
}

func clampHistoryLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 500 {
		return 500
	}
	return limit
}

func (s *Store) appendStateHistoryLocked(entry domain.StateHistoryEntry, idemp *brokIdempKey) {
	if idemp != nil {
		if _, exists := s.historyIdemp[*idemp]; exists {
			return
		}
		s.historyIdemp[*idemp] = struct{}{}
	}
	s.nextID++
	entry.ID = s.nextID
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	s.history = append(s.history, entry)
}

func (s *Store) AppendStateHistory(_ context.Context, entry domain.StateHistoryEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendStateHistoryLocked(entry, nil)
	return nil
}

func (s *Store) ListStateHistory(_ context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	q := strings.ToLower(f.Query)

	var matched []domain.StateHistoryEntry
	for _, e := range s.history {
		if f.HostName != "" && e.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && e.ServiceDesc != f.ServiceDesc {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.HostName+" "+e.ServiceDesc+" "+e.Output), q) {
			continue
		}
		matched = append(matched, e)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
		return matched[i].ID > matched[j].ID
	})
	if offset >= len(matched) {
		return nil, nil
	}
	out := matched[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) appendNotificationLocked(entry store.NotificationLogEntry, idemp *brokIdempKey) {
	if idemp != nil {
		if _, exists := s.notifIdemp[*idemp]; exists {
			return
		}
		s.notifIdemp[*idemp] = struct{}{}
	}
	s.nextID++
	entry.ID = s.nextID
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	s.notifications = append(s.notifications, entry)
}

func (s *Store) AppendNotification(_ context.Context, entry store.NotificationLogEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendNotificationLocked(entry, nil)
	return nil
}

func (s *Store) ListNotifications(_ context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	q := strings.ToLower(f.Query)

	var matched []store.NotificationLogEntry
	for _, e := range s.notifications {
		if f.HostName != "" && e.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && e.ServiceDesc != f.ServiceDesc {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.HostName+" "+e.ContactName+" "+e.Output), q) {
			continue
		}
		matched = append(matched, e)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
		return matched[i].ID > matched[j].ID
	})
	if offset >= len(matched) {
		return nil, nil
	}
	out := matched[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) AppendAudit(_ context.Context, actor, action, target string, details json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	if len(details) == 0 {
		details = json.RawMessage(`{}`)
	}
	s.audit = append(s.audit, domain.AuditEntry{
		ID: s.nextID, Actor: actor, Action: action, Target: target, Details: append(json.RawMessage(nil), details...), OccurredAt: time.Now().UTC(),
	})
	return nil
}

func (s *Store) ListAudit(_ context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	q := strings.ToLower(f.Query)

	var matched []domain.AuditEntry
	for _, e := range s.audit {
		if q != "" && !strings.Contains(strings.ToLower(e.Actor+" "+e.Action+" "+e.Target), q) {
			continue
		}
		matched = append(matched, e)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
		return matched[i].ID > matched[j].ID
	})
	if offset >= len(matched) {
		return nil, nil
	}
	out := matched[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) insertPerfdataLocked(points []domain.PerfdataPoint, brokSource string, epoch, seq int64, fallbackNow time.Time) {
	for idx, p := range points {
		if p.Time.IsZero() {
			p.Time = fallbackNow
		}
		if brokSource != "" && seq > 0 {
			ik := perfIdempKey{
				timeUnixNano: p.Time.UTC().UnixNano(),
				source:       brokSource,
				epoch:        epoch,
				seq:          seq,
				itemIdx:      idx,
			}
			if _, exists := s.perfIdemp[ik]; exists {
				continue
			}
			s.perfIdemp[ik] = struct{}{}
		}
		s.perfdata = append(s.perfdata, p)
		mk := metricCatalogKey{hostName: p.HostName, serviceDesc: p.ServiceDesc, metric: p.Metric}
		if prev, ok := s.metricCatalog[mk]; !ok || p.Time.After(prev) {
			s.metricCatalog[mk] = p.Time
		}
	}
}

func (s *Store) InsertPerfdata(_ context.Context, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.insertPerfdataLocked(points, "", 0, 0, time.Now().UTC())
	return nil
}

func downsamplePoints(pts []domain.PerfdataPoint, from, to time.Time, maxPts int) []domain.PerfdataPoint {
	if len(pts) <= maxPts || maxPts <= 0 {
		return pts
	}
	spanSec := to.Sub(from).Seconds()
	if spanSec <= 0 {
		spanSec = 1
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 0.001 {
		bucketSec = 0.001
	}

	type agg struct {
		minTime time.Time
		sum     float64
		minVal  float64
		maxVal  float64
		count   int
		uom     string
		warn    *float64
		crit    *float64
		host    string
		svc     string
		metric  string
	}
	buckets := make(map[int]*agg, maxPts)
	for _, p := range pts {
		idx := int(math.Floor(p.Time.Sub(from).Seconds() / bucketSec))
		if idx < 0 {
			idx = 0
		}
		if idx >= maxPts {
			idx = maxPts - 1
		}
		pMin := p.Value
		if p.Min != nil && *p.Min < pMin {
			pMin = *p.Min
		}
		pMax := p.Value
		if p.Max != nil && *p.Max > pMax {
			pMax = *p.Max
		}
		g, ok := buckets[idx]
		if !ok {
			buckets[idx] = &agg{
				minTime: p.Time,
				sum:     p.Value,
				minVal:  pMin,
				maxVal:  pMax,
				count:   1,
				uom:     p.UOM,
				warn:    cloneFloatPtr(p.Warn),
				crit:    cloneFloatPtr(p.Crit),
				host:    p.HostName,
				svc:     p.ServiceDesc,
				metric:  p.Metric,
			}
			continue
		}
		if p.Time.Before(g.minTime) {
			g.minTime = p.Time
		}
		g.sum += p.Value
		if pMin < g.minVal {
			g.minVal = pMin
		}
		if pMax > g.maxVal {
			g.maxVal = pMax
		}
		g.count++
		if p.UOM > g.uom {
			g.uom = p.UOM
		}
		if p.Warn != nil && (g.warn == nil || *p.Warn > *g.warn) {
			g.warn = cloneFloatPtr(p.Warn)
		}
		if p.Crit != nil && (g.crit == nil || *p.Crit > *g.crit) {
			g.crit = cloneFloatPtr(p.Crit)
		}
	}

	indices := make([]int, 0, len(buckets))
	for idx := range buckets {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	out := make([]domain.PerfdataPoint, 0, len(indices))
	for _, idx := range indices {
		g := buckets[idx]
		minV := g.minVal
		maxV := g.maxVal
		out = append(out, domain.PerfdataPoint{
			Time:        g.minTime,
			HostName:    g.host,
			ServiceDesc: g.svc,
			Metric:      g.metric,
			Value:       g.sum / float64(g.count),
			UOM:         g.uom,
			Warn:        g.warn,
			Crit:        g.crit,
			Min:         &minV,
			Max:         &maxV,
		})
	}
	return out
}

func (s *Store) QueryPerfdata(_ context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	maxPts := q.MaxPoints
	if maxPts <= 0 {
		maxPts = 240
	} else if maxPts > 1000 {
		maxPts = 1000
	}
	to := q.To
	if to.IsZero() {
		to = time.Now().UTC()
	}
	from := q.From
	if from.IsZero() {
		from = to.Add(-1 * time.Hour)
	}

	if to.Sub(from) > 24*time.Hour && len(s.perfdataHourly) > 0 {
		fromBucket := from.UTC().Truncate(time.Hour)
		var hourly []domain.PerfdataPoint
		for _, b := range s.perfdataHourly {
			if b.hostName != q.HostName || b.serviceDesc != q.ServiceDesc || b.metric != q.Metric {
				continue
			}
			if b.bucket.Before(fromBucket) || b.bucket.After(to) {
				continue
			}
			minV := b.minVal
			maxV := b.maxVal
			hourly = append(hourly, domain.PerfdataPoint{
				Time:        b.bucket,
				HostName:    b.hostName,
				ServiceDesc: b.serviceDesc,
				Metric:      b.metric,
				Value:       b.avgVal,
				UOM:         b.uom,
				Warn:        cloneFloatPtr(b.warn),
				Crit:        cloneFloatPtr(b.crit),
				Min:         &minV,
				Max:         &maxV,
			})
		}
		if len(hourly) > 0 {
			sort.Slice(hourly, func(i, j int) bool { return hourly[i].Time.Before(hourly[j].Time) })
			if len(hourly) > maxPts {
				hourly = downsamplePoints(hourly, fromBucket, to, maxPts)
			}
			return hourly, nil
		}
	}

	var out []domain.PerfdataPoint
	for _, p := range s.perfdata {
		if p.HostName != q.HostName || p.ServiceDesc != q.ServiceDesc || p.Metric != q.Metric {
			continue
		}
		if p.Time.Before(from) || p.Time.After(to) {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	if len(out) > maxPts {
		out = downsamplePoints(out, from, to, maxPts)
	}
	return out, nil
}

func (s *Store) ListPerfdataMetrics(_ context.Context, hostName, serviceDesc string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]bool)
	var out []string
	for k := range s.metricCatalog {
		if k.hostName == hostName && k.serviceDesc == serviceDesc && !seen[k.metric] {
			seen[k.metric] = true
			out = append(out, k.metric)
		}
	}
	if len(out) == 0 {
		for _, p := range s.perfdata {
			if p.HostName == hostName && p.ServiceDesc == serviceDesc && !seen[p.Metric] {
				seen[p.Metric] = true
				out = append(out, p.Metric)
			}
		}
		for _, b := range s.perfdataHourly {
			if b.hostName == hostName && b.serviceDesc == serviceDesc && !seen[b.metric] {
				seen[b.metric] = true
				out = append(out, b.metric)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) UpsertDowntime(_ context.Context, d domain.Downtime) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	s.downtimes[d.ID] = d
	return nil
}

func (s *Store) ListDowntimes(_ context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().UTC()
	var out []domain.Downtime
	for _, d := range s.downtimes {
		if hostName != "" && d.HostName != hostName {
			continue
		}
		if serviceDesc != "" && d.ServiceDesc != serviceDesc {
			continue
		}
		if activeOnly && (d.Cancelled || !d.EndTime.After(now)) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartTime.Equal(out[j].StartTime) {
			return out[i].StartTime.After(out[j].StartTime)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Store) UpsertAcknowledgement(_ context.Context, a domain.Acknowledgement) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	cp := a
	if a.ExpiresAt != nil {
		t := *a.ExpiresAt
		cp.ExpiresAt = &t
	}
	s.acks[a.ID] = cp
	return nil
}

func (s *Store) ListAcknowledgements(_ context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().UTC()
	var out []domain.Acknowledgement
	for _, a := range s.acks {
		if hostName != "" && a.HostName != hostName {
			continue
		}
		if serviceDesc != "" && a.ServiceDesc != serviceDesc {
			continue
		}
		if activeOnly && (!a.Active || (a.ExpiresAt != nil && !a.ExpiresAt.After(now))) {
			continue
		}
		cp := a
		if a.ExpiresAt != nil {
			t := *a.ExpiresAt
			cp.ExpiresAt = &t
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Store) UpsertComment(_ context.Context, c domain.Comment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	s.comments[c.ID] = c
	return nil
}

func (s *Store) DeleteComment(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.comments, id)
	return nil
}

func (s *Store) ListComments(_ context.Context, hostName, serviceDesc string) ([]domain.Comment, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []domain.Comment
	for _, c := range s.comments {
		if hostName != "" && c.HostName != hostName {
			continue
		}
		if serviceDesc != "" && c.ServiceDesc != serviceDesc {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Store) UpsertDaemon(_ context.Context, d domain.DaemonInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.daemons[d.Name] = d
	return nil
}

func (s *Store) ListDaemons(_ context.Context) ([]domain.DaemonInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.DaemonInfo, 0, len(s.daemons))
	for _, d := range s.daemons {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role < out[j].Role
		}
		if out[i].Realm != out[j].Realm {
			return out[i].Realm < out[j].Realm
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (s *Store) SaveConfigSnapshot(_ context.Context, snap domain.ConfigSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	snap.ID = s.nextID
	if snap.LoadedAt.IsZero() {
		snap.LoadedAt = time.Now().UTC()
	}
	s.snapshots = append(s.snapshots, snap)
	return nil
}

func (s *Store) LatestConfigSnapshot(_ context.Context) (*domain.ConfigSnapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.snapshots) == 0 {
		return nil, store.ErrNotFound
	}
	cp := s.snapshots[len(s.snapshots)-1]
	return &cp, nil
}

// --- AuthStore & AuthSecurityStore ---

func (s *Store) CountUsers(_ context.Context) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.users), nil
}

func (s *Store) CreateUser(_ context.Context, u store.User) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.users[u.Username]; exists {
		return nil, store.ErrConflict
	}
	if u.OIDCIssuer != "" && u.OIDCSubject != "" {
		for _, existing := range s.users {
			if existing.OIDCIssuer == u.OIDCIssuer && existing.OIDCSubject == u.OIDCSubject {
				return nil, store.ErrConflict
			}
		}
	}
	now := time.Now().UTC()
	s.nextID++
	u.ID = s.nextID
	if u.AuthSource == "" {
		u.AuthSource = "local"
	}
	u.TokenVersion = 1
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.Username] = u
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByUsername(_ context.Context, username string) (*store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[username]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByID(_ context.Context, id int64) (*store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.ID == id {
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) UpdateUser(_ context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			bump := false
			if role != "" && role != u.Role {
				u.Role = role
				bump = true
			}
			u.DisplayName = displayName
			if passwordHash != "" {
				u.PasswordHash = passwordHash
				bump = true
			}
			if bump {
				u.TokenVersion++
			}
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) DeleteUser(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			delete(s.users, uname)
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) ListUsers(_ context.Context) ([]store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.User, 0, len(s.users))
	for _, u := range s.users {
		u.PasswordHash = ""
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (s *Store) GetUserTokenVersion(_ context.Context, userID int64) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.ID == userID {
			return u.TokenVersion, nil
		}
	}
	return 0, store.ErrNotFound
}

func (s *Store) BumpUserTokenVersion(_ context.Context, userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uname, u := range s.users {
		if u.ID == userID {
			u.TokenVersion++
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) GetUserByOIDC(_ context.Context, issuer, subject string) (*store.User, error) {
	if issuer == "" || subject == "" {
		return nil, store.ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.OIDCIssuer == issuer && u.OIDCSubject == subject {
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) CreateOIDCUser(_ context.Context, u store.User, issuer, subject string) (*store.User, error) {
	if strings.TrimSpace(u.Username) == "" || strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" {
		return nil, store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.users[u.Username]; exists {
		return nil, store.ErrConflict
	}
	for _, existing := range s.users {
		if existing.OIDCIssuer == issuer && existing.OIDCSubject == subject {
			return nil, store.ErrConflict
		}
	}
	now := time.Now().UTC()
	s.nextID++
	u.ID = s.nextID
	u.AuthSource = "oidc"
	u.OIDCIssuer = issuer
	u.OIDCSubject = subject
	u.TokenVersion = 1
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.Username] = u
	cp := u
	return &cp, nil
}

func (s *Store) SaveOIDCState(_ context.Context, state string, data store.OIDCState) error {
	if strings.TrimSpace(state) == "" {
		return store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oidcStates[state] = data
	return nil
}

func (s *Store) ConsumeOIDCState(_ context.Context, state string) (store.OIDCState, bool, error) {
	if strings.TrimSpace(state) == "" {
		return store.OIDCState{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.oidcStates[state]
	if !ok {
		return store.OIDCState{}, false, nil
	}
	delete(s.oidcStates, state)
	if !data.ExpiresAt.After(time.Now().UTC()) {
		return store.OIDCState{}, false, nil
	}
	return data, true, nil
}

// --- LeaseStore ---

func (s *Store) AcquireOrRenewLease(_ context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" || ttl <= 0 {
		return store.Lease{}, false, store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok {
		lease := store.Lease{Key: key, Holder: holder, Epoch: 1, ExpiresAt: now.Add(ttl)}
		s.leases[key] = lease
		return lease, true, nil
	}
	if existing.Holder == holder {
		epoch := existing.Epoch
		if !existing.ExpiresAt.After(now) {
			epoch++
		}
		lease := store.Lease{Key: key, Holder: holder, Epoch: epoch, ExpiresAt: now.Add(ttl)}
		s.leases[key] = lease
		return lease, true, nil
	}
	if !existing.ExpiresAt.After(now) {
		lease := store.Lease{Key: key, Holder: holder, Epoch: existing.Epoch + 1, ExpiresAt: now.Add(ttl)}
		s.leases[key] = lease
		return lease, true, nil
	}
	return existing, false, nil
}

func (s *Store) ReleaseLease(_ context.Context, key, holder string) error {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" {
		return store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok || existing.Holder != holder || !existing.ExpiresAt.After(now) {
		return store.ErrLeaseNotHeld
	}
	existing.ExpiresAt = now.Add(-time.Second)
	s.leases[key] = existing
	return nil
}

func (s *Store) GetLease(_ context.Context, key string) (*store.Lease, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok || !existing.ExpiresAt.After(now) {
		return nil, store.ErrNotFound
	}
	cp := existing
	return &cp, nil
}

// --- BrokCursorStore ---

func (s *Store) GetBrokCursor(_ context.Context, schedulerName string) (*store.BrokCursor, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cur, ok := s.brokCursors[schedulerName]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cur
	return &cp, nil
}

func (s *Store) saveBrokCursorLocked(cursor store.BrokCursor) error {
	if strings.TrimSpace(cursor.SchedulerName) == "" {
		return store.ErrValidation
	}
	if cursor.UpdatedAt.IsZero() {
		cursor.UpdatedAt = time.Now().UTC()
	}
	if existing, ok := s.brokCursors[cursor.SchedulerName]; ok {
		if cursor.SchedulerEpoch < existing.SchedulerEpoch {
			return store.ErrStaleEpoch
		}
		if cursor.SchedulerEpoch == existing.SchedulerEpoch && cursor.LastSeq < existing.LastSeq {
			cursor.LastSeq = existing.LastSeq
		}
	}
	s.brokCursors[cursor.SchedulerName] = cursor
	return nil
}

func (s *Store) SaveBrokCursor(_ context.Context, cursor store.BrokCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveBrokCursorLocked(cursor)
}

// --- CanonicalConfigStore ---

func (s *Store) ListCanonicalConfigFiles(_ context.Context) ([]store.CanonicalConfigFile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.CanonicalConfigFile, 0, len(s.canonicalConfigs))
	for _, f := range s.canonicalConfigs {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (s *Store) GetCanonicalConfigFile(_ context.Context, path string) (*store.CanonicalConfigFile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f, ok := s.canonicalConfigs[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := f
	return &cp, nil
}

func (s *Store) PutCanonicalConfigFile(_ context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	path := strings.TrimSpace(file.Path)
	if path == "" {
		return nil, store.ErrValidation
	}
	sum := file.SHA256
	if sum == "" {
		h := sha256.Sum256([]byte(file.Content))
		sum = hex.EncodeToString(h[:])
	}
	updatedAt := file.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.canonicalConfigs[path]
	if expectedSHA256 != "" {
		if !exists || existing.SHA256 != expectedSHA256 {
			return nil, store.ErrConflict
		}
	}
	ver := int64(1)
	if exists {
		ver = existing.Version + 1
	}
	saved := store.CanonicalConfigFile{
		Path:      path,
		Content:   file.Content,
		SHA256:    sum,
		Version:   ver,
		UpdatedBy: file.UpdatedBy,
		UpdatedAt: updatedAt,
	}
	s.canonicalConfigs[path] = saved
	cp := saved
	return &cp, nil
}

func (s *Store) DeleteCanonicalConfigFile(_ context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.canonicalConfigs[path]; !ok {
		return store.ErrNotFound
	}
	delete(s.canonicalConfigs, path)
	return nil
}

// --- NotificationOutboxStore ---

func (s *Store) EnqueueOutbox(_ context.Context, entry store.OutboxEntry) error {
	if strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.IdempotencyKey) == "" || strings.TrimSpace(entry.SchedulerName) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	if entry.MaxAttempts <= 0 {
		entry.MaxAttempts = 5
	}
	if entry.Status == "" {
		entry.Status = "pending"
	}
	if entry.NextAttemptAt.IsZero() {
		entry.NextAttemptAt = now
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = now
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.outbox[entry.ID]; exists {
		return nil
	}
	if _, exists := s.outboxByIdemp[entry.IdempotencyKey]; exists {
		return nil
	}
	s.outbox[entry.ID] = cloneOutboxEntry(entry)
	s.outboxByIdemp[entry.IdempotencyKey] = entry.ID
	return nil
}

func (s *Store) MarkOutboxDelivered(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.outbox[id]
	if !ok {
		return store.ErrNotFound
	}
	e.Status = "delivered"
	e.UpdatedAt = time.Now().UTC()
	s.outbox[id] = e
	return nil
}

func (s *Store) MarkOutboxRetry(_ context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	if nextAttempt.IsZero() {
		nextAttempt = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.outbox[id]
	if !ok {
		return store.ErrNotFound
	}
	e.Attempts++
	e.LastError = lastErr
	e.NextAttemptAt = nextAttempt
	if deadLetter || e.Attempts >= e.MaxAttempts {
		e.Status = "dead_letter"
	} else {
		e.Status = "pending"
	}
	e.UpdatedAt = time.Now().UTC()
	s.outbox[id] = e
	return nil
}

func (s *Store) LoadPendingOutbox(_ context.Context, schedulerName string, limit int) ([]store.OutboxEntry, error) {
	limit = clampHistoryLimit(limit)
	now := time.Now().UTC()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []store.OutboxEntry
	for _, e := range s.outbox {
		if e.Status != "pending" {
			continue
		}
		if schedulerName != "" && e.SchedulerName != schedulerName {
			continue
		}
		if e.NextAttemptAt.After(now) {
			continue
		}
		out = append(out, cloneOutboxEntry(e))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].NextAttemptAt.Equal(out[j].NextAttemptAt) {
			return out[i].NextAttemptAt.Before(out[j].NextAttemptAt)
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func cloneOutboxEntry(in store.OutboxEntry) store.OutboxEntry {
	out := in
	if len(in.Request.CommandArgs) > 0 {
		out.Request.CommandArgs = append([]string(nil), in.Request.CommandArgs...)
	}
	return out
}

// --- Discovery, Retention, ContactDowntime, ConfigRevision ---

func (s *Store) SaveDiscoveryRun(_ context.Context, run domain.DiscoveryRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if run.CompletedAt.IsZero() {
		run.CompletedAt = run.StartedAt
	}
	cp := cloneDiscoveryRun(run)
	for i := range s.discoveryRuns {
		if s.discoveryRuns[i].ID == cp.ID {
			s.discoveryRuns[i] = cp
			return nil
		}
	}
	s.discoveryRuns = append(s.discoveryRuns, cp)
	return nil
}

func (s *Store) ListDiscoveryRuns(_ context.Context, limit int) ([]domain.DiscoveryRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	cp := make([]domain.DiscoveryRun, len(s.discoveryRuns))
	for i, run := range s.discoveryRuns {
		cp[i] = cloneDiscoveryRun(run)
	}
	sort.Slice(cp, func(i, j int) bool {
		if !cp[i].StartedAt.Equal(cp[j].StartedAt) {
			return cp[i].StartedAt.After(cp[j].StartedAt)
		}
		return cp[i].ID > cp[j].ID
	})
	if len(cp) > limit {
		cp = cp[:limit]
	}
	return cp, nil
}

func (s *Store) LoadRetention(_ context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var wanted map[string]bool
	if len(hostNames) > 0 {
		wanted = make(map[string]bool, len(hostNames))
		for _, name := range hostNames {
			wanted[name] = true
		}
	}
	matchHost := func(name string) bool {
		return wanted == nil || wanted[name]
	}
	now := time.Now().UTC()
	var snap domain.RetentionSnapshot

	for _, h := range s.hosts {
		if matchHost(h.Name) {
			snap.Hosts = append(snap.Hosts, *h.Clone())
		}
	}
	sort.Slice(snap.Hosts, func(i, j int) bool { return snap.Hosts[i].Name < snap.Hosts[j].Name })

	for _, svc := range s.services {
		if matchHost(svc.HostName) {
			snap.Services = append(snap.Services, *svc.Clone())
		}
	}
	sort.Slice(snap.Services, func(i, j int) bool {
		if snap.Services[i].HostName != snap.Services[j].HostName {
			return snap.Services[i].HostName < snap.Services[j].HostName
		}
		return snap.Services[i].Description < snap.Services[j].Description
	})

	for _, d := range s.downtimes {
		if matchHost(d.HostName) && !d.Cancelled && d.EndTime.After(now) {
			snap.Downtimes = append(snap.Downtimes, d)
		}
	}
	sort.Slice(snap.Downtimes, func(i, j int) bool {
		if !snap.Downtimes[i].StartTime.Equal(snap.Downtimes[j].StartTime) {
			return snap.Downtimes[i].StartTime.After(snap.Downtimes[j].StartTime)
		}
		return snap.Downtimes[i].ID < snap.Downtimes[j].ID
	})

	for _, a := range s.acks {
		if matchHost(a.HostName) && a.Active && (a.ExpiresAt == nil || a.ExpiresAt.After(now)) {
			cp := a
			if a.ExpiresAt != nil {
				t := *a.ExpiresAt
				cp.ExpiresAt = &t
			}
			snap.Acknowledgements = append(snap.Acknowledgements, cp)
		}
	}
	sort.Slice(snap.Acknowledgements, func(i, j int) bool {
		if !snap.Acknowledgements[i].CreatedAt.Equal(snap.Acknowledgements[j].CreatedAt) {
			return snap.Acknowledgements[i].CreatedAt.After(snap.Acknowledgements[j].CreatedAt)
		}
		return snap.Acknowledgements[i].ID < snap.Acknowledgements[j].ID
	})

	for _, c := range s.comments {
		if matchHost(c.HostName) {
			snap.Comments = append(snap.Comments, c)
		}
	}
	sort.Slice(snap.Comments, func(i, j int) bool {
		if !snap.Comments[i].CreatedAt.Equal(snap.Comments[j].CreatedAt) {
			return snap.Comments[i].CreatedAt.After(snap.Comments[j].CreatedAt)
		}
		return snap.Comments[i].ID < snap.Comments[j].ID
	})

	for _, cd := range s.contactDowntimes {
		if !cd.Cancelled && cd.EndTime.After(now) {
			snap.ContactDowntimes = append(snap.ContactDowntimes, cd)
		}
	}
	sort.Slice(snap.ContactDowntimes, func(i, j int) bool {
		if !snap.ContactDowntimes[i].StartTime.Equal(snap.ContactDowntimes[j].StartTime) {
			return snap.ContactDowntimes[i].StartTime.After(snap.ContactDowntimes[j].StartTime)
		}
		return snap.ContactDowntimes[i].ID < snap.ContactDowntimes[j].ID
	})

	return snap, nil
}

func (s *Store) UpsertContactDowntime(_ context.Context, d domain.ContactDowntime) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	s.contactDowntimes[d.ID] = d
	return nil
}

func (s *Store) ListContactDowntimes(_ context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().UTC()
	var out []domain.ContactDowntime
	for _, d := range s.contactDowntimes {
		if contactName != "" && d.ContactName != contactName {
			continue
		}
		if activeOnly && (d.Cancelled || !d.EndTime.After(now)) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartTime.Equal(out[j].StartTime) {
			return out[i].StartTime.After(out[j].StartTime)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Store) SaveConfigRevision(_ context.Context, rev domain.ConfigRevision) (*domain.ConfigRevision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	rev.ID = s.nextID
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	}
	s.configRevisions = append(s.configRevisions, rev)
	cp := rev
	return &cp, nil
}

func (s *Store) ListConfigRevisions(_ context.Context, path string, limit int) ([]domain.ConfigRevision, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	var out []domain.ConfigRevision
	for _, rev := range s.configRevisions {
		if path != "" && rev.Path != path {
			continue
		}
		out = append(out, rev)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) GetConfigRevision(_ context.Context, id int64) (*domain.ConfigRevision, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rev := range s.configRevisions {
		if rev.ID == id {
			cp := rev
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func normalizeRetentionPolicy(policy store.RetentionPolicy) store.RetentionPolicy {
	def := store.DefaultRetentionPolicy()
	if policy.PerfdataDays <= 0 {
		policy.PerfdataDays = def.PerfdataDays
	}
	if policy.HourlyRollupDays <= 0 {
		policy.HourlyRollupDays = def.HourlyRollupDays
	}
	if policy.HistoryDays <= 0 {
		policy.HistoryDays = def.HistoryDays
	}
	if policy.NotificationDays <= 0 {
		policy.NotificationDays = def.NotificationDays
	}
	if policy.AuditDays <= 0 {
		policy.AuditDays = def.AuditDays
	}
	return policy
}

func (s *Store) RunRetentionMaintenance(_ context.Context, policy store.RetentionPolicy) (domain.RetentionStats, error) {
	policy = normalizeRetentionPolicy(policy)
	now := time.Now().UTC()

	perfdataCutoff := now.Add(-time.Duration(policy.PerfdataDays) * 24 * time.Hour)
	hourlyCutoff := now.Add(-time.Duration(policy.HourlyRollupDays) * 24 * time.Hour)
	historyCutoff := now.Add(-time.Duration(policy.HistoryDays) * 24 * time.Hour)
	notifCutoff := now.Add(-time.Duration(policy.NotificationDays) * 24 * time.Hour)
	auditCutoff := now.Add(-time.Duration(policy.AuditDays) * 24 * time.Hour)

	currentHour := now.Truncate(time.Hour)
	safeUpdateBoundary := perfdataCutoff.Truncate(time.Hour).Add(time.Hour)

	s.mu.Lock()
	defer s.mu.Unlock()

	rollupFrom := hourlyCutoff.Truncate(time.Hour)
	if s.lastRollupHour != nil && s.lastRollupHour.After(rollupFrom) {
		rollupFrom = s.lastRollupHour.UTC().Truncate(time.Hour)
	}

	// Step 1: Roll up ONLY complete closed hours (time < currentHour) BEFORE pruning.
	// Never overwrite already-rolled-up buckets older than perfdataCutoff + 1h.
	type agg struct {
		sum     float64
		minVal  float64
		maxVal  float64
		samples int
		uom     string
		warn    *float64
		crit    *float64
	}
	groups := make(map[hourlyKey]*agg)
	if rollupFrom.Before(currentHour) {
		for _, p := range s.perfdata {
			if p.Time.Before(rollupFrom) || !p.Time.Before(currentHour) {
				continue
			}
			k := hourlyKey{
				bucket:      p.Time.UTC().Truncate(time.Hour),
				hostName:    p.HostName,
				serviceDesc: p.ServiceDesc,
				metric:      p.Metric,
			}
			g, ok := groups[k]
			if !ok {
				groups[k] = &agg{
					sum:     p.Value,
					minVal:  p.Value,
					maxVal:  p.Value,
					samples: 1,
					uom:     p.UOM,
					warn:    cloneFloatPtr(p.Warn),
					crit:    cloneFloatPtr(p.Crit),
				}
				continue
			}
			g.sum += p.Value
			if p.Value < g.minVal {
				g.minVal = p.Value
			}
			if p.Value > g.maxVal {
				g.maxVal = p.Value
			}
			g.samples++
			if p.UOM > g.uom {
				g.uom = p.UOM
			}
			if p.Warn != nil && (g.warn == nil || *p.Warn > *g.warn) {
				g.warn = cloneFloatPtr(p.Warn)
			}
			if p.Crit != nil && (g.crit == nil || *p.Crit > *g.crit) {
				g.crit = cloneFloatPtr(p.Crit)
			}
		}
	}
	var rolledUp int64
	for k, g := range groups {
		nextBucket := hourlyBucket{
			bucket:      k.bucket,
			hostName:    k.hostName,
			serviceDesc: k.serviceDesc,
			metric:      k.metric,
			avgVal:      g.sum / float64(g.samples),
			minVal:      g.minVal,
			maxVal:      g.maxVal,
			samples:     g.samples,
			uom:         g.uom,
			warn:        g.warn,
			crit:        g.crit,
		}
		if prev, exists := s.perfdataHourly[k]; exists {
			if k.bucket.Before(safeUpdateBoundary) {
				continue
			}
			if prev.samples == nextBucket.samples && prev.avgVal == nextBucket.avgVal {
				continue
			}
		}
		s.perfdataHourly[k] = nextBucket
		rolledUp++
	}

	// Step 2: Prune rows older than configured TTL cutoffs (matching postgres.Store).
	var pruned int64

	keptPerf := s.perfdata[:0]
	for _, p := range s.perfdata {
		if p.Time.Before(perfdataCutoff) {
			pruned++
			continue
		}
		keptPerf = append(keptPerf, p)
	}
	s.perfdata = keptPerf

	for k := range s.perfdataHourly {
		if k.bucket.Before(hourlyCutoff) {
			delete(s.perfdataHourly, k)
			pruned++
		}
	}

	keptHist := s.history[:0]
	for _, e := range s.history {
		if e.OccurredAt.Before(historyCutoff) {
			pruned++
			continue
		}
		keptHist = append(keptHist, e)
	}
	s.history = keptHist

	keptNotif := s.notifications[:0]
	for _, n := range s.notifications {
		if n.OccurredAt.Before(notifCutoff) {
			pruned++
			continue
		}
		keptNotif = append(keptNotif, n)
	}
	s.notifications = keptNotif

	keptAudit := s.audit[:0]
	for _, a := range s.audit {
		if a.OccurredAt.Before(auditCutoff) {
			pruned++
			continue
		}
		keptAudit = append(keptAudit, a)
	}
	s.audit = keptAudit

	for id, d := range s.downtimes {
		if d.EndTime.Before(historyCutoff) && (d.Cancelled || !d.Active) {
			delete(s.downtimes, id)
			pruned++
		}
	}
	for id, cd := range s.contactDowntimes {
		if cd.EndTime.Before(historyCutoff) && (cd.Cancelled || !cd.Active) {
			delete(s.contactDowntimes, id)
			pruned++
		}
	}
	for id, a := range s.acks {
		if !a.Active && a.CreatedAt.Before(historyCutoff) {
			delete(s.acks, id)
			pruned++
		}
	}
	for stKey, stVal := range s.oidcStates {
		if stVal.ExpiresAt.Before(now) {
			delete(s.oidcStates, stKey)
			pruned++
		}
	}
	for id, ob := range s.outbox {
		if (ob.Status == "delivered" || ob.Status == "dead_letter") && ob.UpdatedAt.Before(notifCutoff) {
			delete(s.outbox, id)
			delete(s.outboxByIdemp, ob.IdempotencyKey)
			pruned++
		}
	}

	runAt := time.Now().UTC()
	s.lastRunAt = &runAt
	if s.lastRollupHour == nil || currentHour.After(*s.lastRollupHour) {
		h := currentHour
		s.lastRollupHour = &h
	}
	s.prunedLastRun = pruned
	s.rolledUpLastRun = rolledUp

	return s.retentionStatsLocked(), nil
}

func (s *Store) GetRetentionStats(_ context.Context) (domain.RetentionStats, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.retentionStatsLocked(), nil
}

func (s *Store) retentionStatsLocked() domain.RetentionStats {
	stats := domain.RetentionStats{
		PerfdataRows:     int64(len(s.perfdata)),
		HourlyRollupRows: int64(len(s.perfdataHourly)),
		HistoryRows:      int64(len(s.history)),
		NotificationRows: int64(len(s.notifications)),
		AuditRows:        int64(len(s.audit)),
		PrunedLastRun:    s.prunedLastRun,
		RolledUpLastRun:  s.rolledUpLastRun,
	}
	if s.lastRunAt != nil {
		t := *s.lastRunAt
		stats.LastRunAt = &t
	}
	return stats
}

// --- EventBus ---

func compactOversizedEnvelope(payload []byte) []byte {
	var meta struct {
		Type   string `json:"type"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		// Non-JSON or malformed oversized payload; fall back to generic resync envelope.
		meta.Type = ""
		meta.Source = ""
	}
	if len(meta.Source) > 128 {
		meta.Source = meta.Source[:128]
	}
	if len(meta.Type) > 64 {
		meta.Type = meta.Type[:64]
	}
	env := struct {
		Type         string `json:"type"`
		Source       string `json:"source"`
		OriginalType string `json:"original_type,omitempty"`
		Truncated    bool   `json:"truncated"`
	}{
		Type:         "resync_object",
		Source:       meta.Source,
		OriginalType: meta.Type,
		Truncated:    true,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return []byte(`{"type":"resync_object","truncated":true}`)
	}
	return b
}

func (s *Store) PublishEvent(ctx context.Context, payload []byte) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if len(payload) == 0 {
		return nil
	}
	outPayload := payload
	if len(payload) > maxNotifyPayloadBytes {
		s.droppedPublish.Add(1)
		outPayload = compactOversizedEnvelope(payload)
	}
	s.eventMu.RLock()
	for _, ch := range s.eventSubs {
		cp := append([]byte(nil), outPayload...)
		select {
		case ch <- cp:
		default:
			s.droppedDispatch.Add(1)
		}
	}
	s.eventMu.RUnlock()
	return nil
}

func (s *Store) SubscribeEvents(ctx context.Context, handler func(payload []byte)) error {
	ch := make(chan []byte, 64)
	s.eventMu.Lock()
	s.nextSubID++
	id := s.nextSubID
	if s.eventSubs == nil {
		s.eventSubs = make(map[uint64]chan []byte)
	}
	s.eventSubs[id] = ch
	s.eventMu.Unlock()

	defer func() {
		s.eventMu.Lock()
		delete(s.eventSubs, id)
		s.eventMu.Unlock()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case payload := <-ch:
			if handler != nil {
				handler(payload)
			}
		}
	}
}

// --- Brok Application & Atomic Batch Ingestion ---

func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	if b.Source != "" && b.Seq > 0 {
		return s.ApplyBroksBatch(ctx, []domain.Brok{b})
	}
	return store.ApplyBrokTo(ctx, s, b)
}

func (s *Store) ApplyInitialSync(_ context.Context, p domain.InitialSyncPayload) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyInitialSyncLocked(p, 0)
}

func (s *Store) applyInitialSyncLocked(p domain.InitialSyncPayload, epoch int64) error {
	if err := s.syncSchedulerStateLocked(p.SchedulerName, epoch, p.Hosts, p.Services); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, d := range p.Downtimes {
		if d.CreatedAt.IsZero() {
			d.CreatedAt = now
		}
		s.downtimes[d.ID] = d
	}
	for _, a := range p.Acknowledgements {
		if a.CreatedAt.IsZero() {
			a.CreatedAt = now
		}
		cp := a
		if a.ExpiresAt != nil {
			t := *a.ExpiresAt
			cp.ExpiresAt = &t
		}
		s.acks[a.ID] = cp
	}
	for _, c := range p.Comments {
		if c.CreatedAt.IsZero() {
			c.CreatedAt = now
		}
		s.comments[c.ID] = c
	}
	for _, cd := range p.ContactDowntimes {
		if cd.CreatedAt.IsZero() {
			cd.CreatedAt = now
		}
		s.contactDowntimes[cd.ID] = cd
	}
	return nil
}

func (s *Store) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	if len(broks) == 0 {
		return nil
	}
	return s.applyBroksBatchAtomic(ctx, "", 0, broks, 0, false)
}

func (s *Store) ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.applyBroksBatchAtomic(ctx, schedulerName, epoch, broks, lastSeq, schedulerName != "")
}

func (s *Store) applyBroksBatchAtomic(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64, updateCursor bool) error {
	// Pre-validate all payloads before mutating state so malformed broks are all-or-nothing
	// (matching PostgreSQL transaction rollback semantics).
	for _, b := range broks {
		if err := validateBrokPayload(b); err != nil {
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if updateCursor {
		if existing, ok := s.brokCursors[schedulerName]; ok && existing.SchedulerEpoch > epoch {
			return store.ErrStaleEpoch
		}
	}

	// Pre-check InitialSync epochs before mutating anything.
	for _, b := range broks {
		if b.Type == domain.BrokInitialSync && epoch > 0 {
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				return err
			}
			if p.SchedulerName != "" {
				if cur, ok := s.brokCursors[p.SchedulerName]; ok && cur.SchedulerEpoch > epoch {
					return store.ErrStaleEpoch
				}
			}
		}
	}

	now := time.Now().UTC()
	for _, b := range broks {
		src := b.Source
		if src == "" {
			src = schedulerName
		}
		target := &lockedBrokTarget{
			s:          s,
			epoch:      epoch,
			brokSource: src,
			brokSeq:    int64(b.Seq),
			brokTime:   b.Timestamp,
			now:        now,
		}
		if err := store.ApplyBrokTo(ctx, target, b); err != nil {
			return err
		}
	}

	if updateCursor {
		if err := s.saveBrokCursorLocked(store.BrokCursor{
			SchedulerName:  schedulerName,
			SchedulerEpoch: epoch,
			LastSeq:        lastSeq,
			UpdatedAt:      time.Now().UTC(),
		}); err != nil {
			return err
		}
	}
	return nil
}

func validateBrokPayload(b domain.Brok) error {
	switch b.Type {
	case domain.BrokInitialSync:
		var p domain.InitialSyncPayload
		return json.Unmarshal(b.Payload, &p)
	case domain.BrokContactDowntime:
		var cd domain.ContactDowntime
		return json.Unmarshal(b.Payload, &cd)
	case domain.BrokHostStatus:
		var h domain.HostStatus
		return json.Unmarshal(b.Payload, &h)
	case domain.BrokServiceStatus:
		var svc domain.ServiceStatus
		return json.Unmarshal(b.Payload, &svc)
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		return json.Unmarshal(b.Payload, &e)
	case domain.BrokPerfdata:
		var p domain.PerfdataBatchPayload
		return json.Unmarshal(b.Payload, &p)
	case domain.BrokDowntime:
		var d domain.Downtime
		return json.Unmarshal(b.Payload, &d)
	case domain.BrokAcknowledgement:
		var a domain.Acknowledgement
		return json.Unmarshal(b.Payload, &a)
	case domain.BrokComment:
		var c domain.Comment
		return json.Unmarshal(b.Payload, &c)
	case domain.BrokCommentDelete:
		var p struct {
			ID string `json:"id"`
		}
		return json.Unmarshal(b.Payload, &p)
	case domain.BrokNotification:
		var n store.NotificationLogEntry
		return json.Unmarshal(b.Payload, &n)
	case domain.BrokDaemonStatus:
		var d domain.DaemonInfo
		return json.Unmarshal(b.Payload, &d)
	case domain.BrokConfigSnapshot:
		var snap domain.ConfigSnapshot
		return json.Unmarshal(b.Payload, &snap)
	default:
		return nil
	}
}

// lockedBrokTarget implements store.BrokTarget and store.InitialSyncApplier while s.mu is held.
type lockedBrokTarget struct {
	s          *Store
	epoch      int64
	brokSource string
	brokSeq    int64
	brokTime   time.Time
	now        time.Time
}

func (t *lockedBrokTarget) idempKey(idx int) *brokIdempKey {
	if t.brokSource != "" && t.brokSeq > 0 {
		return &brokIdempKey{
			source:  t.brokSource,
			epoch:   t.epoch,
			seq:     t.brokSeq,
			itemIdx: idx,
		}
	}
	return nil
}

func (t *lockedBrokTarget) ApplyInitialSync(_ context.Context, p domain.InitialSyncPayload) error {
	return t.s.applyInitialSyncLocked(p, t.epoch)
}

func (t *lockedBrokTarget) UpsertHostStatus(_ context.Context, h domain.HostStatus) error {
	t.s.upsertHostLocked(h, t.epoch, t.brokSeq)
	return nil
}

func (t *lockedBrokTarget) UpsertServiceStatus(_ context.Context, svc domain.ServiceStatus) error {
	t.s.upsertServiceLocked(svc, t.epoch, t.brokSeq)
	return nil
}

func (t *lockedBrokTarget) SyncSchedulerState(_ context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return t.s.syncSchedulerStateLocked(schedulerName, t.epoch, hosts, services)
}

func (t *lockedBrokTarget) AppendStateHistory(_ context.Context, entry domain.StateHistoryEntry) error {
	t.s.appendStateHistoryLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) InsertPerfdata(_ context.Context, points []domain.PerfdataPoint) error {
	fallback := t.brokTime
	if fallback.IsZero() {
		fallback = t.now
	}
	t.s.insertPerfdataLocked(points, t.brokSource, t.epoch, t.brokSeq, fallback)
	return nil
}

func (t *lockedBrokTarget) UpsertDowntime(_ context.Context, d domain.Downtime) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = t.now
	}
	t.s.downtimes[d.ID] = d
	return nil
}

func (t *lockedBrokTarget) UpsertAcknowledgement(_ context.Context, a domain.Acknowledgement) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = t.now
	}
	cp := a
	if a.ExpiresAt != nil {
		ts := *a.ExpiresAt
		cp.ExpiresAt = &ts
	}
	t.s.acks[a.ID] = cp
	return nil
}

func (t *lockedBrokTarget) UpsertComment(_ context.Context, c domain.Comment) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = t.now
	}
	t.s.comments[c.ID] = c
	return nil
}

func (t *lockedBrokTarget) DeleteComment(_ context.Context, id string) error {
	delete(t.s.comments, id)
	return nil
}

func (t *lockedBrokTarget) AppendNotification(_ context.Context, entry store.NotificationLogEntry) error {
	t.s.appendNotificationLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) UpsertDaemon(_ context.Context, d domain.DaemonInfo) error {
	t.s.daemons[d.Name] = d
	return nil
}

func (t *lockedBrokTarget) SaveConfigSnapshot(_ context.Context, snap domain.ConfigSnapshot) error {
	t.s.nextID++
	snap.ID = t.s.nextID
	if snap.LoadedAt.IsZero() {
		snap.LoadedAt = t.now
	}
	t.s.snapshots = append(t.s.snapshots, snap)
	return nil
}

func (t *lockedBrokTarget) UpsertContactDowntime(_ context.Context, d domain.ContactDowntime) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = t.now
	}
	t.s.contactDowntimes[d.ID] = d
	return nil
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneDiscoveryRun(in domain.DiscoveryRun) domain.DiscoveryRun {
	out := in
	if len(in.Ports) > 0 {
		out.Ports = append([]int(nil), in.Ports...)
	}
	if len(in.Results) > 0 {
		out.Results = make([]domain.DiscoveryHostResult, len(in.Results))
		for i, r := range in.Results {
			cp := r
			if len(r.OpenPorts) > 0 {
				cp.OpenPorts = append([]int(nil), r.OpenPorts...)
			}
			if len(r.MatchedRules) > 0 {
				cp.MatchedRules = append([]string(nil), r.MatchedRules...)
			}
			if len(r.SuggestedGroups) > 0 {
				cp.SuggestedGroups = append([]string(nil), r.SuggestedGroups...)
			}
			if len(r.SuggestedService) > 0 {
				cp.SuggestedService = append([]string(nil), r.SuggestedService...)
			}
			out.Results[i] = cp
		}
	}
	return out
}

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
