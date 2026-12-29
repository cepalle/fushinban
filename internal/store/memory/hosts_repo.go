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

func (s *Store) upsertHostLocked(h domain.HostStatus, epoch, seq int64) {
	s.upsertHostWithPreparedLocked(h, epoch, seq, nil)
}

func (s *Store) upsertHostWithPreparedLocked(h domain.HostStatus, epoch, seq int64, prep *preparedOutput) {
	if prev, ok := s.hostFences[h.Name]; ok && !allowFencedUpdate(prev, epoch, seq) {
		return
	}
	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = time.Now().UTC()
	}
	stored := *h.Clone()
	var p preparedOutput
	if prep != nil {
		p = *prep
	} else {
		p = prepareHostOutput(stored)
	}

	if len(stored.Output) >= outputcodec.MinCompactOutputBytes {
		c := p.outCompact
		if !p.hasOutCompact {
			c = outputcodec.CompactWithMin(stored.Output, stored.Name, outputcodec.MinCompactOutputBytes)
		}
		s.hostOutputs[stored.Name] = c
		stored.Output = ""
	} else {
		delete(s.hostOutputs, stored.Name)
	}

	if p.longUnchanged {
		if p.longSHA256 != "" && s.hostLongHashes[stored.Name] == p.longSHA256 {
			if _, compacted := s.hostLongOutputs[stored.Name]; compacted {
				stored.LongOutput = ""
			} else if existing, ok := s.hosts[stored.Name]; ok {
				stored.LongOutput = existing.LongOutput
			} else {
				stored.LongOutput = ""
			}
		} else {
			delete(s.hostLongOutputs, stored.Name)
			delete(s.hostLongHashes, stored.Name)
			stored.LongOutput = ""
		}
	} else if stored.LongOutput == "" {
		delete(s.hostLongOutputs, stored.Name)
		delete(s.hostLongHashes, stored.Name)
	} else {
		longHash := p.longSHA256
		if longHash == "" {
			longHash = outputcodec.SHA256Hex(stored.LongOutput)
		}
		s.hostLongHashes[stored.Name] = longHash
		if len(stored.LongOutput) >= outputcodec.MinCompactBytes {
			c := p.longCompact
			if !p.hasLongCompact {
				c = outputcodec.Compact(stored.LongOutput, stored.Name)
			}
			s.hostLongOutputs[stored.Name] = c
			stored.LongOutput = ""
		} else {
			delete(s.hostLongOutputs, stored.Name)
		}
	}

	s.hosts[stored.Name] = stored
	s.hostFences[stored.Name] = nextFenceMark(s.hostFences[stored.Name], epoch, seq)
}

func (s *Store) UpsertHostStatus(_ context.Context, h domain.HostStatus) error {
	prep := prepareHostOutput(h)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upsertHostWithPreparedLocked(h, 0, 0, &prep)
	return nil
}

func normalizeHostSort(sortBy string) string {
	switch sortBy {
	case "impact", "state":
		return sortBy
	default:
		return "name"
	}
}

type hostCursor struct {
	Sort   string `json:"s"`
	Impact int    `json:"i"`
	State  int    `json:"t"`
	Name   string `json:"n"`
}

func encodeHostCursor(sortBy string, h domain.HostStatus) string {
	b, err := json.Marshal(hostCursor{
		Sort:   normalizeHostSort(sortBy),
		Impact: int(h.EffectiveBusinessImpact),
		State:  int(h.State),
		Name:   h.Name,
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeHostCursor(raw, sortBy string) (hostCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return hostCursor{}, store.ErrValidation
	}
	var c hostCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return hostCursor{}, store.ErrValidation
	}
	if normalizeHostSort(c.Sort) != normalizeHostSort(sortBy) {
		return hostCursor{}, store.ErrValidation
	}
	return c, nil
}

func hostStateSeverity(st domain.HostState) int {
	switch st {
	case domain.HostDown:
		return 3
	case domain.HostUnreachable:
		return 2
	case domain.HostUp:
		return 1
	default:
		return 0
	}
}

func hostAfterCursor(h domain.HostStatus, cur hostCursor, sortKey string) bool {
	switch sortKey {
	case "impact":
		bi := int(h.EffectiveBusinessImpact)
		st := int(h.State)
		return bi < cur.Impact || (bi == cur.Impact && st < cur.State) || (bi == cur.Impact && st == cur.State && h.Name > cur.Name)
	case "state":
		bi := int(h.EffectiveBusinessImpact)
		sev := hostStateSeverity(h.State)
		curSev := hostStateSeverity(domain.HostState(cur.State))
		return sev < curSev || (sev == curSev && bi < cur.Impact) || (sev == curSev && bi == cur.Impact && h.Name > cur.Name)
	default:
		return h.Name > cur.Name
	}
}

func (s *Store) filterHostsLocked(f store.HostFilter) []domain.HostStatus {
	q := strings.ToLower(f.Query)
	sortKey := normalizeHostSort(f.Sort)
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
		output := s.materializeHostOutputLocked(h.Name, h.Output)
		if q != "" && !strings.Contains(strings.ToLower(h.Name+" "+h.Alias+" "+h.Address+" "+output), q) {
			continue
		}
		cp := *h.Clone()
		cp.Output = output
		if f.OmitLongOutput {
			cp.LongOutput = ""
		} else if c, ok := s.hostLongOutputs[h.Name]; ok {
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
			si := hostStateSeverity(out[i].State)
			sj := hostStateSeverity(out[j].State)
			if si != sj {
				return si > sj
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

func (s *Store) ListHostsKeyset(_ context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	sortKey := normalizeHostSort(f.Sort)
	var (
		hasCursor bool
		cur       hostCursor
		err       error
	)
	if f.Cursor != "" {
		cur, err = decodeHostCursor(f.Cursor, sortKey)
		if err != nil {
			return nil, "", 0, err
		}
		hasCursor = true
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	all := s.filterHostsLocked(f)
	total := len(all)
	if total == 0 {
		return nil, "", 0, nil
	}
	var filtered []domain.HostStatus
	if hasCursor {
		for _, h := range all {
			if hostAfterCursor(h, cur, sortKey) {
				filtered = append(filtered, h)
			}
		}
	} else {
		filtered = all
	}
	var nextCursor string
	if f.Limit > 0 && len(filtered) > f.Limit {
		filtered = filtered[:f.Limit]
		nextCursor = encodeHostCursor(sortKey, filtered[len(filtered)-1])
	}
	return filtered, nextCursor, total, nil
}

func (s *Store) GetHost(_ context.Context, name string) (*domain.HostStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[name]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := s.materializeHostLocked(h, false)
	return &cp, nil
}

func parseSubgraphRef(ref string) (hostName, svcDesc string, isSvc bool) {
	trimmed := strings.TrimSpace(ref)
	if strings.HasPrefix(trimmed, "host:") {
		return strings.TrimPrefix(trimmed, "host:"), "", false
	}
	if strings.HasPrefix(trimmed, "service:") {
		trimmed = strings.TrimPrefix(trimmed, "service:")
		if slash := strings.IndexByte(trimmed, '/'); slash >= 0 {
			return trimmed[:slash], trimmed[slash+1:], true
		}
		return trimmed, "", false
	}
	if slash := strings.IndexByte(trimmed, '/'); slash >= 0 {
		return trimmed[:slash], trimmed[slash+1:], true
	}
	return trimmed, "", false
}

func (s *Store) ListImpactSubgraph(_ context.Context, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	if maxNodes <= 0 {
		maxNodes = 200
	} else if maxNodes > 1000 {
		maxNodes = 1000
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	if strings.TrimSpace(root) == "" {
		return s.listTopImpactSubgraphLocked(maxNodes), s.listTopImpactServicesLocked(maxNodes), nil
	}
	return s.listRootedImpactSubgraphLocked(strings.TrimSpace(root), maxNodes)
}

func (s *Store) listTopImpactSubgraphLocked(maxNodes int) []domain.HostStatus {
	var flagged []domain.HostStatus
	for _, h := range s.hosts {
		if h.IsProblem || h.IsImpact {
			flagged = append(flagged, s.materializeHostLocked(h, false))
		}
	}
	sortSubgraphHosts(flagged)
	if len(flagged) > maxNodes {
		return flagged[:maxNodes]
	}
	if len(flagged) > 0 {
		return flagged
	}
	for _, svc := range s.services {
		if svc.IsProblem || svc.IsImpact || svc.BPRule != "" {
			return nil
		}
	}
	all := make([]domain.HostStatus, 0, len(s.hosts))
	for _, h := range s.hosts {
		all = append(all, s.materializeHostLocked(h, false))
	}
	sortSubgraphHosts(all)
	if len(all) > maxNodes {
		return all[:maxNodes]
	}
	return all
}

func (s *Store) listTopImpactServicesLocked(maxNodes int) []domain.ServiceStatus {
	hostCount := len(s.listTopImpactSubgraphLocked(maxNodes))
	remaining := maxNodes - hostCount
	if remaining <= 0 {
		return nil
	}
	var flagged []domain.ServiceStatus
	for _, svc := range s.services {
		if svc.IsProblem || svc.IsImpact || svc.BPRule != "" {
			flagged = append(flagged, s.materializeServiceLocked(svc, false))
		}
	}
	sortSubgraphServices(flagged)
	if len(flagged) > remaining {
		return flagged[:remaining]
	}
	if len(flagged) > 0 {
		return flagged
	}
	for _, h := range s.hosts {
		if h.IsProblem || h.IsImpact {
			return nil
		}
	}
	all := make([]domain.ServiceStatus, 0, len(s.services))
	for _, svc := range s.services {
		all = append(all, s.materializeServiceLocked(svc, false))
	}
	sortSubgraphServices(all)
	if len(all) > remaining {
		return all[:remaining]
	}
	return all
}

func sortSubgraphHosts(list []domain.HostStatus) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].IsProblem != list[j].IsProblem {
			return list[i].IsProblem
		}
		if list[i].EffectiveBusinessImpact != list[j].EffectiveBusinessImpact {
			return list[i].EffectiveBusinessImpact > list[j].EffectiveBusinessImpact
		}
		if list[i].State != list[j].State {
			return list[i].State > list[j].State
		}
		return list[i].Name < list[j].Name
	})
}

func sortSubgraphServices(list []domain.ServiceStatus) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].IsProblem != list[j].IsProblem {
			return list[i].IsProblem
		}
		if list[i].EffectiveBusinessImpact != list[j].EffectiveBusinessImpact {
			return list[i].EffectiveBusinessImpact > list[j].EffectiveBusinessImpact
		}
		if list[i].State != list[j].State {
			return list[i].State > list[j].State
		}
		if list[i].HostName != list[j].HostName {
			return list[i].HostName < list[j].HostName
		}
		return list[i].Description < list[j].Description
	})
}

func (s *Store) listRootedImpactSubgraphLocked(root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	visitedHosts := make(map[string]bool)
	visitedSvcs := make(map[domain.ServiceKey]bool)
	var hostFrontier []string
	var svcFrontier []domain.ServiceKey

	enqueueRef := func(ref string) {
		h, d, isSvc := parseSubgraphRef(ref)
		if h == "" {
			return
		}
		if isSvc {
			k := domain.ServiceKey{HostName: h, Description: d}
			if !visitedSvcs[k] {
				visitedSvcs[k] = true
				svcFrontier = append(svcFrontier, k)
			}
			return
		}
		if !visitedHosts[h] {
			visitedHosts[h] = true
			hostFrontier = append(hostFrontier, h)
		}
	}

	enqueueRef(root)

	var hosts []domain.HostStatus
	var svcs []domain.ServiceStatus

	for (len(hostFrontier) > 0 || len(svcFrontier) > 0) && len(hosts)+len(svcs) < maxNodes {
		if len(hostFrontier) > 0 && len(hosts)+len(svcs) < maxNodes {
			sort.Strings(hostFrontier)
			batch := hostFrontier
			hostFrontier = nil
			var loadedNames []string
			for _, name := range batch {
				if len(hosts)+len(svcs) >= maxNodes {
					break
				}
				h, ok := s.hosts[name]
				if !ok {
					continue
				}
				hosts = append(hosts, s.materializeHostLocked(h, false))
				loadedNames = append(loadedNames, name)
				for _, imp := range h.Impacts {
					enqueueRef(imp)
				}
				for _, sp := range h.SourceProblems {
					enqueueRef(sp)
				}
			}
			if len(loadedNames) > 0 && len(hosts)+len(svcs) < maxNodes {
				loadedSet := make(map[string]bool, len(loadedNames))
				for _, n := range loadedNames {
					loadedSet[n] = true
				}
				var children []string
				for _, h := range s.hosts {
					for _, p := range h.Parents {
						if loadedSet[p] {
							children = append(children, h.Name)
							break
						}
					}
				}
				sort.Strings(children)
				for _, child := range children {
					enqueueRef(child)
				}
			}
		}

		if len(svcFrontier) > 0 && len(hosts)+len(svcs) < maxNodes {
			sort.Slice(svcFrontier, func(i, j int) bool {
				if svcFrontier[i].HostName != svcFrontier[j].HostName {
					return svcFrontier[i].HostName < svcFrontier[j].HostName
				}
				return svcFrontier[i].Description < svcFrontier[j].Description
			})
			batch := svcFrontier
			svcFrontier = nil
			for _, k := range batch {
				if len(hosts)+len(svcs) >= maxNodes {
					break
				}
				svc, ok := s.services[k]
				if !ok {
					continue
				}
				svcs = append(svcs, s.materializeServiceLocked(svc, false))
				for _, imp := range svc.Impacts {
					enqueueRef(imp)
				}
				for _, sp := range svc.SourceProblems {
					enqueueRef(sp)
				}
			}
		}
	}

	return hosts, svcs, nil
}
