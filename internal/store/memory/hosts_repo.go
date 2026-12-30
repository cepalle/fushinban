// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

func validateHostStatus(h domain.HostStatus) error {
	if h.State < 0 || h.State > 3 {
		return fmt.Errorf("%w: invalid host state %d", store.ErrValidation, h.State)
	}
	if h.StateType != domain.StateSoft && h.StateType != domain.StateHard {
		return fmt.Errorf("%w: invalid host state_type %d", store.ErrValidation, h.StateType)
	}
	if h.BusinessImpact < 0 || h.BusinessImpact > 5 || h.EffectiveBusinessImpact < 0 || h.EffectiveBusinessImpact > 5 {
		return fmt.Errorf("%w: invalid host business_impact (%d, %d)", store.ErrValidation, h.BusinessImpact, h.EffectiveBusinessImpact)
	}
	return nil
}

func preserveHostColdMetadata(dst *domain.HostStatus, prev domain.HostStatus) {
	cp := prev.Clone()
	dst.Alias = cp.Alias
	dst.Address = cp.Address
	dst.HostGroups = cp.HostGroups
	dst.Parents = cp.Parents
	dst.CheckCommand = cp.CheckCommand
	dst.EventHandler = cp.EventHandler
	dst.EventHandlerEnabled = cp.EventHandlerEnabled
	dst.Notes = cp.Notes
	dst.NotesURL = cp.NotesURL
	dst.ActionURL = cp.ActionURL
	dst.IconImage = cp.IconImage
	dst.IconImageAlt = cp.IconImageAlt
	dst.Coords2D = cp.Coords2D
	dst.CustomVars = cp.CustomVars
}

func (s *Store) upsertHostWithPreparedLocked(h domain.HostStatus, epoch, seq int64, prep *preparedOutput, hotTickOnly bool) {
	if prev, ok := s.hostFences[h.Name]; ok && !allowFencedUpdate(prev, epoch, seq) {
		return
	}
	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = time.Now().UTC()
	}
	stored := *h.Clone()
	if hotTickOnly {
		if existing, exists := s.hosts[stored.Name]; exists {
			preserveHostColdMetadata(&stored, existing)
		}
	}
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

func (s *Store) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if err := validateHostStatus(h); err != nil {
		return err
	}
	for attempt := range 2 {
		prep := s.prepareHostOutput(h)
		needDict := prep.hasLongStored && len(prep.longStored.blob) > 0 && prep.longStored.dictID > 0
		s.stateMu.Lock()
		if needDict {
			s.dictMu.RLock()
			if _, ok := s.outputDicts[prep.longStored.dictID]; !ok {
				s.dictMu.RUnlock()
				s.stateMu.Unlock()
				if s.outputCodec != nil {
					s.outputCodec.EvictDictionary(prep.longStored.dictID)
				}
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, prep.longStored.dictID)
			}
		}
		s.upsertHostWithPreparedLocked(h, 0, 0, &prep, false)
		if needDict {
			s.dictMu.RUnlock()
		}
		s.stateMu.Unlock()
		return nil
	}
	return store.ErrLongOutputDesync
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

func (s *Store) selectHostsPage(ctx context.Context, f store.HostFilter, hasCursor bool, cur hostCursor) (out []domain.HostStatus, total int, hasMore bool) {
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

	s.stateMu.RLock()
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
		if !f.SkipCount {
			total++
		}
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
	if f.SkipCount {
		total = -1
	}
	if len(stubs) == 0 {
		s.stateMu.RUnlock()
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
		s.stateMu.RUnlock()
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
	s.stateMu.RUnlock()

	for i := range pendingLong {
		if i < len(out) && pendingLong[i].isStored() {
			out[i].LongOutput = s.decodeStoredLong(ctx, pendingLong[i])
		}
	}
	return out, total, hasMore
}

func (s *Store) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	out, _, _ := s.selectHostsPage(ctx, f, false, hostCursor{})
	return out, nil
}

func (s *Store) ListHostsPage(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, 0, err
	}
	f.SkipCount = false
	out, total, _ := s.selectHostsPage(ctx, f, false, hostCursor{})
	return out, total, nil
}

func (s *Store) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", 0, err
	}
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
	out, total, hasMore := s.selectHostsPage(ctx, f, hasCursor, cur)
	var nextCursor string
	if hasMore && len(out) > 0 {
		nextCursor = encodeHostCursor(sortKey, out[len(out)-1])
	}
	return out, nextCursor, total, nil
}

func (s *Store) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	h, ok := s.hosts[name]
	if !ok {
		s.stateMu.RUnlock()
		return nil, store.ErrNotFound
	}
	cp := *h.Clone()
	cp.Output = s.materializeHostOutputLocked(name, h.Output)
	sl := s.hostLongOutputs[name]
	s.stateMu.RUnlock()
	if sl.isStored() {
		cp.LongOutput = s.decodeStoredLong(ctx, sl)
	}
	return &cp, nil
}

func (s *Store) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	uniq := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, n := range names {
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		uniq = append(uniq, n)
	}
	sort.Strings(uniq)

	s.stateMu.RLock()
	out := make([]domain.HostStatus, 0, len(uniq))
	var pendingLong []storedLongOutput
	if !omitLongOutput {
		pendingLong = make([]storedLongOutput, 0, len(uniq))
	}
	for _, name := range uniq {
		h, ok := s.hosts[name]
		if !ok {
			continue
		}
		cp := *h.Clone()
		cp.Output = s.materializeHostOutputLocked(name, h.Output)
		if omitLongOutput {
			cp.LongOutput = ""
		} else {
			sl := s.hostLongOutputs[name]
			if sl.isStored() {
				cp.LongOutput = ""
			}
			pendingLong = append(pendingLong, sl)
		}
		out = append(out, cp)
	}
	s.stateMu.RUnlock()

	for i := range pendingLong {
		if pendingLong[i].isStored() {
			out[i].LongOutput = s.decodeStoredLong(ctx, pendingLong[i])
		}
	}
	return out, nil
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

func (s *Store) ListImpactSubgraph(ctx context.Context, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, nil, err
	}
	if maxNodes <= 0 {
		maxNodes = 200
	} else if maxNodes > 1000 {
		maxNodes = 1000
	}

	s.stateMu.RLock()
	defer s.stateMu.RUnlock()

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
			flagged = append(flagged, s.materializeHostLocked(h))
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
		all = append(all, s.materializeHostLocked(h))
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
			flagged = append(flagged, s.materializeServiceLocked(svc))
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
		all = append(all, s.materializeServiceLocked(svc))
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
				hosts = append(hosts, s.materializeHostLocked(h))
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
				svcs = append(svcs, s.materializeServiceLocked(svc))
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
