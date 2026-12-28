// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

// Store is a thread-safe in-memory implementation of store.Store for fast unit tests.
type Store struct {
	mu            sync.RWMutex
	hosts         map[string]domain.HostStatus
	services      map[domain.ServiceKey]domain.ServiceStatus
	history       []domain.StateHistoryEntry
	perfdata      []domain.PerfdataPoint
	downtimes     map[string]domain.Downtime
	acks          map[string]domain.Acknowledgement
	comments      map[string]domain.Comment
	notifications []store.NotificationLogEntry
	audit         []domain.AuditEntry
	daemons       map[string]domain.DaemonInfo
	snapshots     []domain.ConfigSnapshot
	users         map[string]store.User
	discoveryRuns []domain.DiscoveryRun
	nextID        int64
}

var _ store.Store = (*Store)(nil)

func New() *Store {
	return &Store{
		hosts:     make(map[string]domain.HostStatus),
		services:  make(map[domain.ServiceKey]domain.ServiceStatus),
		downtimes: make(map[string]domain.Downtime),
		acks:      make(map[string]domain.Acknowledgement),
		comments:  make(map[string]domain.Comment),
		daemons:   make(map[string]domain.DaemonInfo),
		users:     make(map[string]store.User),
	}
}

func (s *Store) Ping(context.Context) error { return nil }
func (s *Store) Close()                     {}

func (s *Store) UpsertHostStatus(_ context.Context, h domain.HostStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = time.Now().UTC()
	}
	s.hosts[h.Name] = *h.Clone()
	return nil
}

func (s *Store) UpsertServiceStatus(_ context.Context, svc domain.ServiceStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if svc.UpdatedAt.IsZero() {
		svc.UpdatedAt = time.Now().UTC()
	}
	s.services[svc.Key()] = *svc.Clone()
	return nil
}

func (s *Store) SyncSchedulerState(_ context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	keepH := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		h.SchedulerName = schedulerName
		keepH[h.Name] = true
		s.hosts[h.Name] = *h.Clone()
	}
	keepS := make(map[domain.ServiceKey]bool, len(services))
	for _, svc := range services {
		svc.SchedulerName = schedulerName
		keepS[svc.Key()] = true
		s.services[svc.Key()] = *svc.Clone()
	}
	if schedulerName != "" {
		for k, h := range s.hosts {
			if h.SchedulerName == schedulerName && !keepH[k] {
				delete(s.hosts, k)
			}
		}
		for k, svc := range s.services {
			if svc.SchedulerName == schedulerName && !keepS[k] {
				delete(s.services, k)
			}
		}
	}
	return nil
}

func (s *Store) ListHosts(_ context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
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
		if f.Unhandled && (!h.State.IsProblem() || h.Acknowledged || h.InDowntime) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(h.Name+" "+h.Alias+" "+h.Address+" "+h.Output), q) {
			continue
		}
		out = append(out, *h.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		if f.Sort == "impact" && out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
			return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
		}
		if f.Sort == "state" && out[i].State != out[j].State {
			return out[i].State > out[j].State
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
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

func (s *Store) ListServices(_ context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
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
		if f.Unhandled && (!svc.State.IsProblem() || svc.Acknowledged || svc.InDowntime) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(svc.HostName+" "+svc.Description+" "+svc.Output), q) {
			continue
		}
		out = append(out, *svc.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		if f.Sort == "impact" && out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
			return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
		}
		if out[i].HostName != out[j].HostName {
			return out[i].HostName < out[j].HostName
		}
		return out[i].Description < out[j].Description
	})
	return out, nil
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
	hosts, _ := s.ListHosts(ctx, store.HostFilter{Problem: true})
	services, _ := s.ListServices(ctx, store.ServiceFilter{Problem: true})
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
	}
	s.mu.RLock()
	stats.TotalHosts = len(s.hosts)
	for _, h := range s.hosts {
		stats.HostsByState[h.State.String()]++
		if h.IsProblem {
			stats.RootProblems++
			if !h.Acknowledged && !h.InDowntime {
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
			if !svc.Acknowledged && !svc.InDowntime {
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
	probs, _ := s.ListRootProblems(ctx)
	if len(probs) > 10 {
		probs = probs[:10]
	}
	stats.TopImpacts = probs
	return stats, nil
}

func (s *Store) AppendStateHistory(_ context.Context, entry domain.StateHistoryEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	entry.ID = s.nextID
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	s.history = append(s.history, entry)
	return nil
}

func (s *Store) ListStateHistory(_ context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	var out []domain.StateHistoryEntry
	for i := len(s.history) - 1; i >= 0; i-- {
		e := s.history[i]
		if f.HostName != "" && e.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && e.ServiceDesc != f.ServiceDesc {
			continue
		}
		if f.Query != "" && !strings.Contains(strings.ToLower(e.HostName+" "+e.ServiceDesc+" "+e.Output), strings.ToLower(f.Query)) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Store) AppendNotification(_ context.Context, entry store.NotificationLogEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	entry.ID = s.nextID
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	s.notifications = append(s.notifications, entry)
	return nil
}

func (s *Store) ListNotifications(_ context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	var out []store.NotificationLogEntry
	for i := len(s.notifications) - 1; i >= 0; i-- {
		e := s.notifications[i]
		if f.HostName != "" && e.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && e.ServiceDesc != f.ServiceDesc {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Store) AppendAudit(_ context.Context, actor, action, target string, details json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.audit = append(s.audit, domain.AuditEntry{
		ID: s.nextID, Actor: actor, Action: action, Target: target, Details: details, OccurredAt: time.Now().UTC(),
	})
	return nil
}

func (s *Store) ListAudit(_ context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	var out []domain.AuditEntry
	for i := len(s.audit) - 1; i >= 0; i-- {
		out = append(out, s.audit[i])
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Store) InsertPerfdata(_ context.Context, points []domain.PerfdataPoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.perfdata = append(s.perfdata, points...)
	return nil
}

func (s *Store) QueryPerfdata(_ context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []domain.PerfdataPoint
	for _, p := range s.perfdata {
		if p.HostName != q.HostName || p.ServiceDesc != q.ServiceDesc || p.Metric != q.Metric {
			continue
		}
		if !q.From.IsZero() && p.Time.Before(q.From) {
			continue
		}
		if !q.To.IsZero() && p.Time.After(q.To) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) ListPerfdataMetrics(_ context.Context, hostName, serviceDesc string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]bool)
	var out []string
	for _, p := range s.perfdata {
		if p.HostName == hostName && p.ServiceDesc == serviceDesc && !seen[p.Metric] {
			seen[p.Metric] = true
			out = append(out, p.Metric)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) UpsertDowntime(_ context.Context, d domain.Downtime) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	return out, nil
}

func (s *Store) UpsertAcknowledgement(_ context.Context, a domain.Acknowledgement) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acks[a.ID] = a
	return nil
}

func (s *Store) ListAcknowledgements(_ context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []domain.Acknowledgement
	for _, a := range s.acks {
		if hostName != "" && a.HostName != hostName {
			continue
		}
		if serviceDesc != "" && a.ServiceDesc != serviceDesc {
			continue
		}
		if activeOnly && !a.Active {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Store) UpsertComment(_ context.Context, c domain.Comment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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

func (s *Store) CountUsers(_ context.Context) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.users), nil
}

func (s *Store) CreateUser(_ context.Context, u store.User) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	u.ID = s.nextID
	u.CreatedAt = time.Now().UTC()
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
			if role != "" {
				u.Role = role
			}
			u.DisplayName = displayName
			if passwordHash != "" {
				u.PasswordHash = passwordHash
			}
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
	sort.Slice(snap.Downtimes, func(i, j int) bool { return snap.Downtimes[i].StartTime.After(snap.Downtimes[j].StartTime) })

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
		return snap.Acknowledgements[i].CreatedAt.After(snap.Acknowledgements[j].CreatedAt)
	})

	for _, c := range s.comments {
		if matchHost(c.HostName) {
			snap.Comments = append(snap.Comments, c)
		}
	}
	sort.Slice(snap.Comments, func(i, j int) bool { return snap.Comments[i].CreatedAt.After(snap.Comments[j].CreatedAt) })

	return snap, nil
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

func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	switch b.Type {
	case domain.BrokInitialSync:
		var p domain.InitialSyncPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		_ = s.SyncSchedulerState(ctx, p.SchedulerName, p.Hosts, p.Services)
		for _, d := range p.Downtimes {
			_ = s.UpsertDowntime(ctx, d)
		}
		for _, a := range p.Acknowledgements {
			_ = s.UpsertAcknowledgement(ctx, a)
		}
		for _, c := range p.Comments {
			_ = s.UpsertComment(ctx, c)
		}
	case domain.BrokHostStatus:
		var h domain.HostStatus
		if err := json.Unmarshal(b.Payload, &h); err != nil {
			return err
		}
		return s.UpsertHostStatus(ctx, h)
	case domain.BrokServiceStatus:
		var svc domain.ServiceStatus
		if err := json.Unmarshal(b.Payload, &svc); err != nil {
			return err
		}
		return s.UpsertServiceStatus(ctx, svc)
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		if err := json.Unmarshal(b.Payload, &e); err != nil {
			return err
		}
		return s.AppendStateHistory(ctx, e)
	case domain.BrokPerfdata:
		var p domain.PerfdataBatchPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return s.InsertPerfdata(ctx, p.Points)
	case domain.BrokDowntime:
		var d domain.Downtime
		if err := json.Unmarshal(b.Payload, &d); err != nil {
			return err
		}
		return s.UpsertDowntime(ctx, d)
	case domain.BrokAcknowledgement:
		var a domain.Acknowledgement
		if err := json.Unmarshal(b.Payload, &a); err != nil {
			return err
		}
		return s.UpsertAcknowledgement(ctx, a)
	case domain.BrokComment:
		var c domain.Comment
		if err := json.Unmarshal(b.Payload, &c); err != nil {
			return err
		}
		return s.UpsertComment(ctx, c)
	case domain.BrokCommentDelete:
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return s.DeleteComment(ctx, p.ID)
	case domain.BrokNotification:
		var n store.NotificationLogEntry
		if err := json.Unmarshal(b.Payload, &n); err != nil {
			return err
		}
		return s.AppendNotification(ctx, n)
	case domain.BrokDaemonStatus:
		var d domain.DaemonInfo
		if err := json.Unmarshal(b.Payload, &d); err != nil {
			return err
		}
		return s.UpsertDaemon(ctx, d)
	case domain.BrokConfigSnapshot:
		var snap domain.ConfigSnapshot
		if err := json.Unmarshal(b.Payload, &snap); err != nil {
			return err
		}
		return s.SaveConfigSnapshot(ctx, snap)
	}
	return nil
}

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
