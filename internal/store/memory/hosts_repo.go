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
		p = s.prepareHostOutput(stored)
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
		// Pre-checked for ErrLongOutputDesync in applyBroksBatchAtomic; keep existing intact.
		if _, ok := s.hostLongOutputs[stored.Name]; ok {
			stored.LongOutput = ""
		} else if existing, ok := s.hosts[stored.Name]; ok {
			stored.LongOutput = existing.LongOutput
		}
	} else if p.hasLongStored {
		s.hostLongHashes[stored.Name] = p.longSHA256
		s.hostLongOutputs[stored.Name] = p.longStored
		stored.LongOutput = ""
	} else if stored.LongOutput == "" {
		delete(s.hostLongOutputs, stored.Name)
		delete(s.hostLongHashes, stored.Name)
	} else {
		longHash := p.longSHA256
		if longHash == "" {
			longHash = outputcodec.SHA256Hex(stored.LongOutput)
		}
		s.hostLongHashes[stored.Name] = longHash
		delete(s.hostLongOutputs, stored.Name)
	}

	s.hosts[stored.Name] = stored
	s.hostFences[stored.Name] = nextFenceMark(s.hostFences[stored.Name], epoch, seq)
}

func (s *Store) UpsertHostStatus(_ context.Context, h domain.HostStatus) error {
	prep := s.prepareHostOutput(h)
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

type hostSortStub struct {
	name   string
	impact domain.BusinessImpact
	state  domain.HostState
	sev    int
}

func (s *Store) selectHostsPage(f store.HostFilter, hasCursor bool, cur hostCursor) (out []domain.HostStatus, total int, hasMore bool) {
	q := strings.ToLower(f.Query)
	sortKey := normalizeHostSort(f.Sort)
	var filterState domain.HostState
	hasStateFilter := false
	if f.State != "" {
		if st, ok := domain.ParseHostState(f.State); ok {
			filterState = st
			hasStateFilter = true
		}
	}

	s.mu.RLock()
	stubs := make([]hostSortStub, 0, min(len(s.hosts), 1024))
	for name, h := range s.hosts {
		if hasStateFilter && h.State != filterState {
			continue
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
		if q != "" {
			if !strings.Contains(strings.ToLower(h.Name), q) &&
				!strings.Contains(strings.ToLower(h.Alias), q) &&
				!strings.Contains(strings.ToLower(h.Address), q) {
				output := s.materializeHostOutputLocked(name, h.Output)
				if !strings.Contains(strings.ToLower(output), q) {
					continue
				}
			}
		}
		total++
		if hasCursor {
			stubHost := domain.HostStatus{
				Name:                    name,
				EffectiveBusinessImpact: h.EffectiveBusinessImpact,
				State:                   h.State,
			}
			if !hostAfterCursor(stubHost, cur, sortKey) {
				continue
			}
		}
		stubs = append(stubs, hostSortStub{
			name:   name,
			impact: h.EffectiveBusinessImpact,
			state:  h.State,
			sev:    hostStateSeverity(h.State),
		})
	}
	if len(stubs) == 0 {
		s.mu.RUnlock()
		return nil, total, false
	}
	sort.Slice(stubs, func(i, j int) bool {
		switch sortKey {
		case "impact":
			if stubs[i].impact != stubs[j].impact {
				return stubs[i].impact > stubs[j].impact
			}
			if stubs[i].state != stubs[j].state {
				return stubs[i].state > stubs[j].state
			}
		case "state":
			if stubs[i].sev != stubs[j].sev {
				return stubs[i].sev > stubs[j].sev
			}
			if stubs[i].impact != stubs[j].impact {
				return stubs[i].impact > stubs[j].impact
			}
		}
		return stubs[i].name < stubs[j].name
	})

	start := max(f.Offset, 0)
	if hasCursor {
		start = 0
	}
	if start >= len(stubs) {
		s.mu.RUnlock()
		return nil, total, false
	}
	end := len(stubs)
	if f.Limit > 0 && start+f.Limit < end {
		end = start + f.Limit
		hasMore = true
	}
	selected := stubs[start:end]
	out = make([]domain.HostStatus, 0, len(selected))
	var pendingLong []storedLongOutput
	if !f.OmitLongOutput {
		pendingLong = make([]storedLongOutput, len(selected))
	}
	for _, st := range selected {
		h, ok := s.hosts[st.name]
		if !ok {
			continue
		}
		cp := *h.Clone()
		cp.Output = s.materializeHostOutputLocked(st.name, h.Output)
		if f.OmitLongOutput {
			cp.LongOutput = ""
		} else if sl, ok := s.hostLongOutputs[st.name]; ok && sl.isStored() {
			pendingLong[len(out)] = sl
		}
		out = append(out, cp)
	}
	s.mu.RUnlock()

	for i := range pendingLong {
		if i < len(out) && pendingLong[i].isStored() {
			out[i].LongOutput = s.decodeStoredLong(pendingLong[i])
		}
	}
	return out, total, hasMore
}

func (s *Store) ListHosts(_ context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	out, _, _ := s.selectHostsPage(f, false, hostCursor{})
	return out, nil
}

func (s *Store) ListHostsPage(_ context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	out, total, _ := s.selectHostsPage(f, false, hostCursor{})
	return out, total, nil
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
	out, total, hasMore := s.selectHostsPage(f, hasCursor, cur)
	var nextCursor string
	if hasMore && len(out) > 0 {
		nextCursor = encodeHostCursor(sortKey, out[len(out)-1])
	}
	return out, nextCursor, total, nil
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
		hosts := s.listTopImpactSubgraphLocked(maxNodes)
		return hosts, s.listTopImpactServicesLocked(maxNodes - len(hosts)), nil
	}
	return s.listRootedImpactSubgraphLocked(strings.TrimSpace(root), maxNodes)
}

func (s *Store) listTopImpactSubgraphLocked(maxNodes int) []domain.HostStatus {
	var flagged []domain.HostStatus
	for _, h := range s.hosts {
		if h.IsProblem || h.IsImpact {
			flagged = append(flagged, s.materializeHostLocked(h, true))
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
		all = append(all, s.materializeHostLocked(h, true))
	}
	sortSubgraphHosts(all)
	if len(all) > maxNodes {
		return all[:maxNodes]
	}
	return all
}

func (s *Store) listTopImpactServicesLocked(remaining int) []domain.ServiceStatus {
	if remaining <= 0 {
		return nil
	}
	var flagged []domain.ServiceStatus
	for _, svc := range s.services {
		if svc.IsProblem || svc.IsImpact || svc.BPRule != "" {
			flagged = append(flagged, s.materializeServiceLocked(svc, true))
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
		all = append(all, s.materializeServiceLocked(svc, true))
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
				hosts = append(hosts, s.materializeHostLocked(h, true))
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
				svcs = append(svcs, s.materializeServiceLocked(svc, true))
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
