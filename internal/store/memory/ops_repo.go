// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func (s *Store) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	d, err := store.PrepareDowntime(d, time.Now().UTC())
	if err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	s.downtimes[d.ID] = d
	s.changed(KindDowntime, d.ID)
	return nil
}

func (s *Store) UpsertRuntimeOverride(ctx context.Context, o domain.RuntimeOverride) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	o, err := store.PrepareOverride(o, time.Now().UTC())
	if err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	s.upsertOverrideLocked(o)
	return nil
}

func (s *Store) upsertOverrideLocked(o domain.RuntimeOverride) {
	if held, ok := s.overrides[o.Key()]; !ok || o.Supersedes(&held) {
		s.overrides[o.Key()] = o
		s.changed(KindOverride, overrideRecordKey(o.Key()))
	}
}

func (s *Store) ListProgramOverrides(ctx context.Context) ([]domain.RuntimeOverride, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	return s.overridesLocked(func(o *domain.RuntimeOverride) bool { return o.Scope == domain.ScopeProgram }), nil
}

func (s *Store) ListObjectOverrides(ctx context.Context, hostNames []string) ([]domain.RuntimeOverride, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	on := make(map[string]bool, len(hostNames))
	for _, name := range hostNames {
		on[name] = true
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	return s.overridesLocked(func(o *domain.RuntimeOverride) bool { return o.Scope == domain.ScopeObject && on[o.HostName] }), nil
}

// overridesLocked returns the overrides in force that keep selects.
func (s *Store) overridesLocked(keep func(*domain.RuntimeOverride) bool) []domain.RuntimeOverride {
	var out []domain.RuntimeOverride
	for _, o := range s.overrides {
		if !o.Removed && keep(&o) {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b domain.RuntimeOverride) int {
		return cmp.Or(
			cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.ServiceDesc, b.ServiceDesc),
			cmp.Compare(a.ContactName, b.ContactName), cmp.Compare(a.Attribute, b.Attribute),
		)
	})
	return out
}

func (s *Store) ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error) {
	return s.ListDowntimesFiltered(ctx, store.DowntimeFilter{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ActiveOnly:  activeOnly,
	})
}

func (s *Store) ListDowntimesFiltered(ctx context.Context, f store.DowntimeFilter) ([]domain.Downtime, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	visible := store.VisibilityOf(f.AllowedHosts, f.AllowedServices)
	limit := store.ClampOperationalListLimit(f.Limit)
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	now := time.Now().UTC()
	var out []domain.Downtime
	for _, d := range s.downtimes {
		if f.HostName != "" && d.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && d.ServiceDesc != f.ServiceDesc {
			continue
		}
		if f.ActiveOnly && (d.Cancelled || !d.ExpiresAt().After(now)) {
			continue
		}
		if !visible.Allows(d.HostName, d.ServiceDesc) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		aPending := !out[i].Cancelled && out[i].ExpiresAt().After(now)
		bPending := !out[j].Cancelled && out[j].ExpiresAt().After(now)
		if aPending != bPending {
			return aPending
		}
		if !out[i].StartTime.Equal(out[j].StartTime) {
			if aPending {
				return out[i].StartTime.Before(out[j].StartTime)
			}
			return out[i].StartTime.After(out[j].StartTime)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return copySlice(out), nil
}

func (s *Store) GetDowntimesByIDs(ctx context.Context, ids []string) (map[string]domain.Downtime, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	out := make(map[string]domain.Downtime)
	if len(ids) == 0 {
		return out, nil
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	for _, id := range ids {
		if d, ok := s.downtimes[id]; ok {
			out[id] = d
		}
	}
	return out, nil
}

func (s *Store) ListDowntimesByIDPrefix(ctx context.Context, prefix string) ([]domain.Downtime, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if prefix == "" {
		return nil, nil
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	var out []domain.Downtime
	for _, d := range s.downtimes {
		if strings.HasPrefix(d.ID, prefix) {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartTime.Equal(out[j].StartTime) {
			return out[i].StartTime.Before(out[j].StartTime)
		}
		return out[i].ID < out[j].ID
	})
	return copySlice(out), nil
}

func (s *Store) UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	cp := a
	if a.ExpiresAt != nil {
		t := *a.ExpiresAt
		cp.ExpiresAt = &t
	}
	s.acks[a.ID] = cp
	s.changed(KindAcknowledgement, a.ID)
	return nil
}

func (s *Store) ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	return s.ListAcknowledgementsFiltered(ctx, store.AckFilter{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
		ActiveOnly:  activeOnly,
	})
}

func (s *Store) ListAcknowledgementsFiltered(ctx context.Context, f store.AckFilter) ([]domain.Acknowledgement, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	visible := store.VisibilityOf(f.AllowedHosts, f.AllowedServices)
	limit := store.ClampOperationalListLimit(f.Limit)
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	now := time.Now().UTC()
	var out []domain.Acknowledgement
	for _, a := range s.acks {
		if f.HostName != "" && a.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && a.ServiceDesc != f.ServiceDesc {
			continue
		}
		if f.ActiveOnly && (!a.Active || (a.ExpiresAt != nil && !a.ExpiresAt.After(now))) {
			continue
		}
		if !visible.Allows(a.HostName, a.ServiceDesc) {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	if len(out) == 0 {
		return nil, nil
	}
	res := make([]domain.Acknowledgement, len(out))
	for i, a := range out {
		if a.ExpiresAt != nil {
			t := *a.ExpiresAt
			a.ExpiresAt = &t
		}
		res[i] = a
	}
	return res, nil
}

func (s *Store) UpsertComment(ctx context.Context, c domain.Comment) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	s.comments[c.ID] = c
	s.changed(KindComment, c.ID)
	return nil
}

func (s *Store) DeleteComment(ctx context.Context, id string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	observeMapPeak(len(s.comments), &s.peakComments)
	delete(s.comments, id)
	s.changed(KindComment, id)
	return nil
}

func (s *Store) ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error) {
	return s.ListCommentsFiltered(ctx, store.CommentFilter{
		HostName:    hostName,
		ServiceDesc: serviceDesc,
	})
}

func (s *Store) ListCommentsFiltered(ctx context.Context, f store.CommentFilter) ([]domain.Comment, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	visible := store.VisibilityOf(f.AllowedHosts, f.AllowedServices)
	limit := store.ClampOperationalListLimit(f.Limit)
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	var out []domain.Comment
	for _, c := range s.comments {
		if f.HostName != "" && c.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && c.ServiceDesc != f.ServiceDesc {
			continue
		}
		if !visible.Allows(c.HostName, c.ServiceDesc) {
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
	if len(out) > limit {
		out = out[:limit]
	}
	return copySlice(out), nil
}

func (s *Store) UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.daemons[d.Name] = d
	return nil
}

func (s *Store) ListDaemons(ctx context.Context) ([]domain.DaemonInfo, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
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

func (s *Store) saveConfigSnapshotLocked(snap domain.ConfigSnapshot, now time.Time) {
	snap.ID = s.nextID.Add(1)
	if snap.LoadedAt.IsZero() {
		snap.LoadedAt = now
	}
	s.snapshots = append(s.snapshots, snap)
	if s.opts.MaxSnapshots > 0 && len(s.snapshots) > s.opts.MaxSnapshots {
		s.snapshots = trimOldestSlice(s.snapshots, s.opts.MaxSnapshots)
	}
}

func (s *Store) SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	s.saveConfigSnapshotLocked(snap, time.Now().UTC())
	return nil
}

func (s *Store) LatestConfigSnapshot(ctx context.Context) (*domain.ConfigSnapshot, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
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

func (s *Store) SaveDiscoveryRun(ctx context.Context, run domain.DiscoveryRun) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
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
	if s.opts.MaxDiscoveryRuns > 0 && len(s.discoveryRuns) > s.opts.MaxDiscoveryRuns {
		for len(s.discoveryRuns) > s.opts.MaxDiscoveryRuns {
			oldestIdx := 0
			for i := 1; i < len(s.discoveryRuns); i++ {
				a, b := s.discoveryRuns[i], s.discoveryRuns[oldestIdx]
				if a.StartedAt.Before(b.StartedAt) || (a.StartedAt.Equal(b.StartedAt) && a.ID < b.ID) {
					oldestIdx = i
				}
			}
			copy(s.discoveryRuns[oldestIdx:], s.discoveryRuns[oldestIdx+1:])
			s.discoveryRuns[len(s.discoveryRuns)-1] = domain.DiscoveryRun{}
			s.discoveryRuns = s.discoveryRuns[:len(s.discoveryRuns)-1]
		}
		if cap(s.discoveryRuns) > s.opts.MaxDiscoveryRuns*2 {
			shrunk := make([]domain.DiscoveryRun, len(s.discoveryRuns), s.opts.MaxDiscoveryRuns)
			copy(shrunk, s.discoveryRuns)
			s.discoveryRuns = shrunk
		}
	}
	return nil
}

func (s *Store) ListDiscoveryRuns(ctx context.Context, limit int) ([]domain.DiscoveryRun, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	if len(s.discoveryRuns) == 0 {
		return nil, nil
	}
	idx := make([]int, len(s.discoveryRuns))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool {
		a, b := s.discoveryRuns[idx[i]], s.discoveryRuns[idx[j]]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.After(b.StartedAt)
		}
		return a.ID > b.ID
	})
	if len(idx) > limit {
		idx = idx[:limit]
	}
	out := make([]domain.DiscoveryRun, len(idx))
	for i, pos := range idx {
		out[i] = cloneDiscoveryRun(s.discoveryRuns[pos])
	}
	return out, nil
}

func (s *Store) LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(ctx, hostNames, false)
}

// LoadRetentionSidecar returns dictionary-compressed long_output sidecars without decoding to plaintext.
func (s *Store) LoadRetentionSidecar(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	return s.loadRetention(ctx, hostNames, true)
}

func (s *Store) loadRetention(ctx context.Context, hostNames []string, sidecar bool) (domain.RetentionSnapshot, error) {
	if err := checkCtx(ctx); err != nil {
		return domain.RetentionSnapshot{}, err
	}
	// Canonical lock order: stateMu -> opsMu so the snapshot across state + ops is atomic.
	s.stateMu.RLock()
	s.opsMu.RLock()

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
			snap.Hosts = append(snap.Hosts, s.materializeHostLocked(h))
		}
	}
	sort.Slice(snap.Hosts, func(i, j int) bool { return snap.Hosts[i].Name < snap.Hosts[j].Name })
	var pendingHostLong []storedLongOutput
	if len(snap.Hosts) > 0 {
		if sidecar {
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
		} else {
			pendingHostLong = make([]storedLongOutput, len(snap.Hosts))
			for i, h := range snap.Hosts {
				if sl, ok := s.hostLongOutputs[h.Name]; ok && sl.isStored() {
					pendingHostLong[i] = sl
				} else if orig, ok := s.hosts[h.Name]; ok {
					snap.Hosts[i].LongOutput = orig.LongOutput
				}
			}
		}
	}

	for _, svc := range s.services {
		if matchHost(svc.HostName) {
			snap.Services = append(snap.Services, s.materializeServiceLocked(svc))
		}
	}
	sort.Slice(snap.Services, func(i, j int) bool {
		if snap.Services[i].HostName != snap.Services[j].HostName {
			return snap.Services[i].HostName < snap.Services[j].HostName
		}
		return snap.Services[i].Description < snap.Services[j].Description
	})
	var pendingSvcLong []storedLongOutput
	if len(snap.Services) > 0 {
		if sidecar {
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
		} else {
			pendingSvcLong = make([]storedLongOutput, len(snap.Services))
			for i, svc := range snap.Services {
				if sl, ok := s.svcLongOutputs[svc.Key()]; ok && sl.isStored() {
					pendingSvcLong[i] = sl
				} else if orig, ok := s.services[svc.Key()]; ok {
					snap.Services[i].LongOutput = orig.LongOutput
				}
			}
		}
	}

	for _, d := range s.downtimes {
		if matchHost(d.HostName) && !d.Cancelled && d.ExpiresAt().After(now) {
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
	// The overrides of contacts and of the whole installation belong to every Scheduler.
	snap.Overrides = s.overridesLocked(func(o *domain.RuntimeOverride) bool {
		return o.HostName == "" || matchHost(o.HostName)
	})

	s.opsMu.RUnlock()
	s.stateMu.RUnlock()

	for i := range pendingHostLong {
		if pendingHostLong[i].isStored() {
			snap.Hosts[i].LongOutput = s.decodeStoredLong(ctx, pendingHostLong[i])
		}
	}
	for i := range pendingSvcLong {
		if pendingSvcLong[i].isStored() {
			snap.Services[i].LongOutput = s.decodeStoredLong(ctx, pendingSvcLong[i])
		}
	}
	return snap, nil
}

func (s *Store) UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if !d.EndTime.After(d.StartTime) {
		return fmt.Errorf("%w: contact downtime end_time must be after start_time", store.ErrValidation)
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	s.contactDowntimes[d.ID] = d
	s.changed(KindContactDowntime, d.ID)
	return nil
}

func (s *Store) ListContactDowntimes(ctx context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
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
	if len(out) > store.DefaultMaxOperationalListRows {
		out = out[:store.DefaultMaxOperationalListRows]
	}
	return copySlice(out), nil
}

func (s *Store) SaveConfigRevision(ctx context.Context, rev domain.ConfigRevision) (*domain.ConfigRevision, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	rev.ID = s.nextID.Add(1)
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	}
	s.configRevisions = append(s.configRevisions, rev)
	if s.opts.MaxConfigRevisions > 0 && len(s.configRevisions) > s.opts.MaxConfigRevisions {
		s.configRevisions = trimOldestSlice(s.configRevisions, s.opts.MaxConfigRevisions)
	}
	cp := rev
	return &cp, nil
}

func (s *Store) ListConfigRevisions(ctx context.Context, path string, limit int) ([]domain.ConfigRevision, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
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
	return copySlice(out), nil
}

func (s *Store) GetConfigRevision(ctx context.Context, id int64) (*domain.ConfigRevision, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	for _, rev := range s.configRevisions {
		if rev.ID == id {
			cp := rev
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}
