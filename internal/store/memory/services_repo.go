// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Store) upsertServiceLocked(svc domain.ServiceStatus, epoch, seq int64) {
	s.upsertServiceWithPreparedLocked(svc, epoch, seq, nil)
}

func (s *Store) upsertServiceWithPreparedLocked(svc domain.ServiceStatus, epoch, seq int64, prep *preparedOutput) {
	k := svc.Key()
	if prev, ok := s.serviceFences[k]; ok && !allowFencedUpdate(prev, epoch, seq) {
		return
	}
	if svc.UpdatedAt.IsZero() {
		svc.UpdatedAt = time.Now().UTC()
	}
	stored := *svc.Clone()
	var p preparedOutput
	if prep != nil {
		p = *prep
	} else {
		p = prepareServiceOutput(stored)
	}

	if len(stored.Output) >= outputcodec.MinCompactOutputBytes {
		c := p.outCompact
		if !p.hasOutCompact {
			c = outputcodec.CompactWithMin(stored.Output, stored.HostName, outputcodec.MinCompactOutputBytes)
		}
		s.svcOutputs[k] = c
		stored.Output = ""
	} else {
		delete(s.svcOutputs, k)
	}

	if p.longUnchanged {
		if p.longSHA256 != "" && s.svcLongHashes[k] == p.longSHA256 {
			if _, compacted := s.svcLongOutputs[k]; compacted {
				stored.LongOutput = ""
			} else if existing, ok := s.services[k]; ok {
				stored.LongOutput = existing.LongOutput
			} else {
				stored.LongOutput = ""
			}
		} else {
			delete(s.svcLongOutputs, k)
			delete(s.svcLongHashes, k)
			stored.LongOutput = ""
		}
	} else if stored.LongOutput == "" {
		delete(s.svcLongOutputs, k)
		delete(s.svcLongHashes, k)
	} else {
		longHash := p.longSHA256
		if longHash == "" {
			longHash = outputcodec.SHA256Hex(stored.LongOutput)
		}
		s.svcLongHashes[k] = longHash
		if len(stored.LongOutput) >= outputcodec.MinCompactBytes {
			c := p.longCompact
			if !p.hasLongCompact {
				c = outputcodec.Compact(stored.LongOutput, stored.HostName)
			}
			s.svcLongOutputs[k] = c
			stored.LongOutput = ""
		} else {
			delete(s.svcLongOutputs, k)
		}
	}

	s.services[k] = stored
	s.serviceFences[k] = nextFenceMark(s.serviceFences[k], epoch, seq)
}

func (s *Store) UpsertServiceStatus(_ context.Context, svc domain.ServiceStatus) error {
	prep := prepareServiceOutput(svc)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upsertServiceWithPreparedLocked(svc, 0, 0, &prep)
	return nil
}

func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.SyncSchedulerStateFenced(ctx, schedulerName, 0, hosts, services)
}

func (s *Store) SyncSchedulerStateFenced(_ context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	hostPreps := make([]preparedOutput, len(hosts))
	for i, h := range hosts {
		hostPreps[i] = prepareHostOutput(h)
	}
	svcPreps := make([]preparedOutput, len(services))
	for i, svc := range services {
		svcPreps[i] = prepareServiceOutput(svc)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncSchedulerStateWithPrepsLocked(schedulerName, epoch, 0, hosts, hostPreps, services, svcPreps)
}

func (s *Store) syncSchedulerStateWithPrepsLocked(schedulerName string, epoch, brokSeq int64, hosts []domain.HostStatus, hostPreps []preparedOutput, services []domain.ServiceStatus, svcPreps []preparedOutput) error {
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
	for i, h := range hosts {
		h.SchedulerName = schedulerName
		keepH[h.Name] = true
		var prep *preparedOutput
		if i < len(hostPreps) {
			prep = &hostPreps[i]
		}
		s.upsertHostWithPreparedLocked(h, epoch, brokSeq, prep)
	}
	keepS := make(map[domain.ServiceKey]bool, len(services))
	for i, svc := range services {
		svc.SchedulerName = schedulerName
		keepS[svc.Key()] = true
		var prep *preparedOutput
		if i < len(svcPreps) {
			prep = &svcPreps[i]
		}
		s.upsertServiceWithPreparedLocked(svc, epoch, brokSeq, prep)
	}
	if schedulerName != "" {
		for k, h := range s.hosts {
			if h.SchedulerName == schedulerName && !keepH[k] && s.hostFences[k].epoch <= epoch {
				delete(s.hosts, k)
				delete(s.hostFences, k)
				delete(s.hostLongOutputs, k)
				delete(s.hostLongHashes, k)
				delete(s.hostOutputs, k)
			}
		}
		for k, svc := range s.services {
			if svc.SchedulerName == schedulerName && !keepS[k] && s.serviceFences[k].epoch <= epoch {
				delete(s.services, k)
				delete(s.serviceFences, k)
				delete(s.svcLongOutputs, k)
				delete(s.svcLongHashes, k)
				delete(s.svcOutputs, k)
			}
		}
		if epoch > 0 {
			cur, ok := s.brokCursors[schedulerName]
			if !ok || epoch > cur.SchedulerEpoch {
				s.brokCursors[schedulerName] = store.BrokCursor{
					SchedulerName:  schedulerName,
					SchedulerEpoch: epoch,
					LastSeq:        brokSeq,
					UpdatedAt:      time.Now().UTC(),
				}
			} else if epoch == cur.SchedulerEpoch && brokSeq > cur.LastSeq {
				cur.LastSeq = brokSeq
				cur.UpdatedAt = time.Now().UTC()
				s.brokCursors[schedulerName] = cur
			}
		}
	}
	return nil
}

func normalizeServiceSort(sortBy string) string {
	switch sortBy {
	case "impact", "state":
		return sortBy
	default:
		return "name"
	}
}

type serviceCursor struct {
	Sort        string `json:"s"`
	Impact      int    `json:"i"`
	State       int    `json:"t"`
	HostName    string `json:"h"`
	Description string `json:"d"`
}

func encodeServiceCursor(sortBy string, svc domain.ServiceStatus) string {
	b, err := json.Marshal(serviceCursor{
		Sort:        normalizeServiceSort(sortBy),
		Impact:      int(svc.EffectiveBusinessImpact),
		State:       int(svc.State),
		HostName:    svc.HostName,
		Description: svc.Description,
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeServiceCursor(raw, sortBy string) (serviceCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return serviceCursor{}, store.ErrValidation
	}
	var c serviceCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return serviceCursor{}, store.ErrValidation
	}
	if normalizeServiceSort(c.Sort) != normalizeServiceSort(sortBy) {
		return serviceCursor{}, store.ErrValidation
	}
	return c, nil
}

func serviceStateSeverity(st domain.ServiceState) int {
	switch st {
	case domain.ServiceCritical:
		return 4
	case domain.ServiceWarning:
		return 3
	case domain.ServiceUnknown:
		return 2
	case domain.ServiceOK:
		return 1
	default:
		return 0
	}
}

func serviceAfterCursor(svc domain.ServiceStatus, cur serviceCursor, sortKey string) bool {
	keyAfter := svc.HostName > cur.HostName || (svc.HostName == cur.HostName && svc.Description > cur.Description)
	switch sortKey {
	case "impact":
		bi := int(svc.EffectiveBusinessImpact)
		st := int(svc.State)
		return bi < cur.Impact || (bi == cur.Impact && st < cur.State) || (bi == cur.Impact && st == cur.State && keyAfter)
	case "state":
		bi := int(svc.EffectiveBusinessImpact)
		sev := serviceStateSeverity(svc.State)
		curSev := serviceStateSeverity(domain.ServiceState(cur.State))
		return sev < curSev || (sev == curSev && bi < cur.Impact) || (sev == curSev && bi == cur.Impact && keyAfter)
	default:
		return keyAfter
	}
}

func (s *Store) filterServicesLocked(f store.ServiceFilter) []domain.ServiceStatus {
	q := strings.ToLower(f.Query)
	sortKey := normalizeServiceSort(f.Sort)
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
		k := svc.Key()
		output := s.materializeServiceOutputLocked(k, svc.Output)
		if q != "" && !strings.Contains(strings.ToLower(svc.HostName+" "+svc.Description+" "+output), q) {
			continue
		}
		cp := *svc.Clone()
		cp.Output = output
		if f.OmitLongOutput {
			cp.LongOutput = ""
		} else if c, ok := s.svcLongOutputs[k]; ok {
			cp.LongOutput = c.String()
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		switch sortKey {
		case "impact":
			if out[i].EffectiveBusinessImpact != out[j].EffectiveBusinessImpact {
				return out[i].EffectiveBusinessImpact > out[j].EffectiveBusinessImpact
			}
			if out[i].State != out[j].State {
				return out[i].State > out[j].State
			}
		case "state":
			si := serviceStateSeverity(out[i].State)
			sj := serviceStateSeverity(out[j].State)
			if si != sj {
				return si > sj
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

func (s *Store) ListServicesKeyset(_ context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, string, int, error) {
	sortKey := normalizeServiceSort(f.Sort)
	var (
		hasCursor bool
		cur       serviceCursor
		err       error
	)
	if f.Cursor != "" {
		cur, err = decodeServiceCursor(f.Cursor, sortKey)
		if err != nil {
			return nil, "", 0, err
		}
		hasCursor = true
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	all := s.filterServicesLocked(f)
	total := len(all)
	if total == 0 {
		return nil, "", 0, nil
	}
	var filtered []domain.ServiceStatus
	if hasCursor {
		for _, svc := range all {
			if serviceAfterCursor(svc, cur, sortKey) {
				filtered = append(filtered, svc)
			}
		}
	} else {
		filtered = all
	}
	var nextCursor string
	if f.Limit > 0 && len(filtered) > f.Limit {
		filtered = filtered[:f.Limit]
		nextCursor = encodeServiceCursor(sortKey, filtered[len(filtered)-1])
	}
	return filtered, nextCursor, total, nil
}

func (s *Store) GetService(_ context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	svc, ok := s.services[domain.ServiceKey{HostName: hostName, Description: desc}]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := s.materializeServiceLocked(svc, false)
	return &cp, nil
}

func (s *Store) listRootProblemsLocked(limit int) []store.ProblemSummary {
	if limit <= 0 {
		limit = 1000
	}
	out := []store.ProblemSummary{}
	for _, h := range s.hosts {
		if !h.State.IsProblem() || !h.IsProblem {
			continue
		}
		var impacts []string
		if len(h.Impacts) > 0 {
			impacts = append([]string(nil), h.Impacts...)
		}
		out = append(out, store.ProblemSummary{
			ObjectType: domain.ObjectHost, HostName: h.Name, State: h.State.String(),
			StateType: h.StateType, Output: s.materializeHostOutputLocked(h.Name, h.Output), BusinessImpact: h.BusinessImpact,
			EffectiveBusinessImpact: h.EffectiveBusinessImpact, Acknowledged: h.Acknowledged,
			InDowntime: h.InDowntime, Flapping: h.Flapping, Impacts: impacts,
			ProblemStartedAt: h.ProblemStartedAt, LastCheck: h.LastCheck, Realm: h.Realm,
		})
	}
	for _, svc := range s.services {
		if !svc.State.IsProblem() || !svc.IsProblem {
			continue
		}
		var impacts []string
		if len(svc.Impacts) > 0 {
			impacts = append([]string(nil), svc.Impacts...)
		}
		out = append(out, store.ProblemSummary{
			ObjectType: domain.ObjectService, HostName: svc.HostName, ServiceDesc: svc.Description,
			State: svc.State.String(), StateType: svc.StateType, Output: s.materializeServiceOutputLocked(svc.Key(), svc.Output),
			BusinessImpact: svc.BusinessImpact, EffectiveBusinessImpact: svc.EffectiveBusinessImpact,
			Acknowledged: svc.Acknowledged, InDowntime: svc.InDowntime, Flapping: svc.Flapping,
			Impacts: impacts, ProblemStartedAt: svc.ProblemStartedAt, LastCheck: svc.LastCheck, Realm: svc.Realm,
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
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (s *Store) ListRootProblems(_ context.Context) ([]store.ProblemSummary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listRootProblemsLocked(1000), nil
}

func (s *Store) GetOverview(_ context.Context) (store.OverviewStats, error) {
	stats := store.OverviewStats{
		HostsByState:    map[string]int{"UP": 0, "DOWN": 0, "UNREACHABLE": 0, "PENDING": 0},
		ServicesByState: map[string]int{"OK": 0, "WARNING": 0, "CRITICAL": 0, "UNKNOWN": 0, "PENDING": 0},
		StorageBackend:  "In-Memory",
		TopImpacts:      []store.ProblemSummary{},
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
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
	probs := s.listRootProblemsLocked(10)
	if probs != nil {
		stats.TopImpacts = probs
	}
	return stats, nil
}
