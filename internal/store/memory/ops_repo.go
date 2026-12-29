// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"bytes"
	"context"
	"sort"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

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
	return s.loadRetention(hostNames, false)
}

// LoadRetentionSidecar returns dictionary-compressed long_output sidecars without decoding to plaintext.
func (s *Store) LoadRetentionSidecar(_ context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(hostNames, true)
}

func (s *Store) loadRetention(hostNames []string, sidecar bool) (domain.RetentionSnapshot, error) {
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
			if sidecar {
				snap.Hosts = append(snap.Hosts, s.materializeHostLocked(h, true))
			} else {
				snap.Hosts = append(snap.Hosts, s.materializeHostLocked(h, false))
			}
		}
	}
	sort.Slice(snap.Hosts, func(i, j int) bool { return snap.Hosts[i].Name < snap.Hosts[j].Name })
	if sidecar && len(snap.Hosts) > 0 {
		var hSC []domain.LongOutputSidecar
		for i, h := range snap.Hosts {
			if sl, ok := s.hostLongOutputs[h.Name]; ok {
				if len(sl.blob) > 0 {
					if hSC == nil {
						hSC = make([]domain.LongOutputSidecar, len(snap.Hosts))
					}
					hSC[i] = domain.LongOutputSidecar{
						Mode:   domain.BrokLongOutputZstd,
						DictID: sl.dictID,
						SHA256: sl.sha256,
						Blob:   bytes.Clone(sl.blob),
					}
				} else if sl.compact.IsCompacted() {
					snap.Hosts[i].LongOutput = sl.compact.String()
				}
			} else if orig, ok := s.hosts[h.Name]; ok && orig.LongOutput != "" {
				snap.Hosts[i].LongOutput = orig.LongOutput
			}
		}
		snap.HostLongSidecars = hSC
	}

	for _, svc := range s.services {
		if matchHost(svc.HostName) {
			if sidecar {
				snap.Services = append(snap.Services, s.materializeServiceLocked(svc, true))
			} else {
				snap.Services = append(snap.Services, s.materializeServiceLocked(svc, false))
			}
		}
	}
	sort.Slice(snap.Services, func(i, j int) bool {
		if snap.Services[i].HostName != snap.Services[j].HostName {
			return snap.Services[i].HostName < snap.Services[j].HostName
		}
		return snap.Services[i].Description < snap.Services[j].Description
	})
	if sidecar && len(snap.Services) > 0 {
		var sSC []domain.LongOutputSidecar
		for i, svc := range snap.Services {
			if sl, ok := s.svcLongOutputs[svc.Key()]; ok {
				if len(sl.blob) > 0 {
					if sSC == nil {
						sSC = make([]domain.LongOutputSidecar, len(snap.Services))
					}
					sSC[i] = domain.LongOutputSidecar{
						Mode:   domain.BrokLongOutputZstd,
						DictID: sl.dictID,
						SHA256: sl.sha256,
						Blob:   bytes.Clone(sl.blob),
					}
				} else if sl.compact.IsCompacted() {
					snap.Services[i].LongOutput = sl.compact.String()
				}
			} else if orig, ok := s.services[svc.Key()]; ok && orig.LongOutput != "" {
				snap.Services[i].LongOutput = orig.LongOutput
			}
		}
		snap.ServiceLongSidecars = sSC
	}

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
