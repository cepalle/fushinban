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

func validateServiceStatus(svc domain.ServiceStatus) error {
	if svc.State < 0 || svc.State > 4 {
		return fmt.Errorf("%w: invalid service state %d", store.ErrValidation, svc.State)
	}
	if svc.StateType != domain.StateSoft && svc.StateType != domain.StateHard {
		return fmt.Errorf("%w: invalid service state_type %d", store.ErrValidation, svc.StateType)
	}
	if svc.BusinessImpact < 0 || svc.BusinessImpact > 5 || svc.EffectiveBusinessImpact < 0 || svc.EffectiveBusinessImpact > 5 {
		return fmt.Errorf("%w: invalid service business_impact (%d, %d)", store.ErrValidation, svc.BusinessImpact, svc.EffectiveBusinessImpact)
	}
	return nil
}

func preserveServiceColdMetadata(dst *domain.ServiceStatus, prev domain.ServiceStatus) {
	cp := prev.Clone()
	dst.DisplayName = cp.DisplayName
	dst.ServiceGroups = cp.ServiceGroups
	dst.BPRule = cp.BPRule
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

func (s *Store) upsertServiceWithPreparedLocked(svc domain.ServiceStatus, epoch, seq int64, prep *preparedOutput, hotTickOnly bool) {
	k := svc.Key()
	if prev, ok := s.serviceFences[k]; ok && !allowFencedUpdate(prev, epoch, seq) {
		return
	}
	if svc.UpdatedAt.IsZero() {
		svc.UpdatedAt = time.Now().UTC()
	}
	stored := *svc.Clone()
	if hotTickOnly {
		if existing, exists := s.services[k]; exists {
			preserveServiceColdMetadata(&stored, existing)
		}
	}
	var p preparedOutput
	if prep != nil {
		p = *prep
	} else {
		p = s.prepareServiceOutput(stored)
	}

	if len(stored.Output) >= outputcodec.MinCompactOutputBytes {
		c := p.outCompact
		if !p.hasOutCompact {
			c = outputcodec.CompactWithMin(stored.Output, stored.HostName, outputcodec.MinCompactOutputBytes)
		}
		if c.IsCompacted() {
			s.svcOutputs[k] = c
			stored.Output = ""
		} else {
			delete(s.svcOutputs, k)
		}
	} else {
		delete(s.svcOutputs, k)
	}

	if p.longUnchanged {
		if _, ok := s.svcLongOutputs[k]; ok {
			stored.LongOutput = ""
		} else if existing, ok := s.services[k]; ok {
			stored.LongOutput = existing.LongOutput
		}
	} else if p.hasLongStored {
		s.svcLongHashes[k] = p.longSHA256
		s.svcLongOutputs[k] = p.longStored
		stored.LongOutput = ""
	} else if stored.LongOutput == "" {
		delete(s.svcLongOutputs, k)
		delete(s.svcLongHashes, k)
	} else {
		longHash := p.longSHA256
		if longHash == "" {
			longHash = outputcodec.SHA256Hex(stored.LongOutput)
		}
		s.svcLongHashes[k] = longHash
		delete(s.svcLongOutputs, k)
	}

	s.services[k] = stored
	s.serviceFences[k] = nextFenceMark(s.serviceFences[k], epoch, seq)
}

func (s *Store) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if err := validateServiceStatus(svc); err != nil {
		return err
	}
	for attempt := range 2 {
		prep := s.prepareServiceOutput(svc)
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
		s.upsertServiceWithPreparedLocked(svc, 0, 0, &prep, false)
		if needDict {
			s.dictMu.RUnlock()
		}
		s.stateMu.Unlock()
		return nil
	}
	return store.ErrLongOutputDesync
}

func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.SyncSchedulerStateFenced(ctx, schedulerName, 0, hosts, services)
}

func (s *Store) findMissingPrepsDictIDsLocked(preps ...[]preparedOutput) []int32 {
	var missing []int32
	seen := make(map[int32]struct{})
	for _, list := range preps {
		for _, p := range list {
			if p.hasLongStored && len(p.longStored.blob) > 0 && p.longStored.dictID > 0 {
				id := p.longStored.dictID
				if _, dup := seen[id]; dup {
					continue
				}
				seen[id] = struct{}{}
				if _, ok := s.outputDicts[id]; !ok {
					missing = append(missing, id)
				}
			}
		}
	}
	return missing
}

func (s *Store) SyncSchedulerStateFenced(ctx context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	for _, h := range hosts {
		if err := validateHostStatus(h); err != nil {
			return err
		}
	}
	for _, svc := range services {
		if err := validateServiceStatus(svc); err != nil {
			return err
		}
	}
	for attempt := range 2 {
		hostPreps := make([]preparedOutput, len(hosts))
		for i, h := range hosts {
			hostPreps[i] = s.prepareHostOutput(h)
		}
		svcPreps := make([]preparedOutput, len(services))
		for i, svc := range services {
			svcPreps[i] = s.prepareServiceOutput(svc)
		}
		s.stateMu.Lock()
		s.dictMu.RLock()
		missing := s.findMissingPrepsDictIDsLocked(hostPreps, svcPreps)
		if len(missing) > 0 {
			s.dictMu.RUnlock()
			s.stateMu.Unlock()
			if s.outputCodec != nil {
				for _, id := range missing {
					s.outputCodec.EvictDictionary(id)
				}
			}
			if attempt == 0 {
				continue
			}
			return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, missing[0])
		}
		err := s.syncSchedulerStateWithPrepsLocked(schedulerName, epoch, 0, hosts, hostPreps, services, svcPreps)
		s.dictMu.RUnlock()
		s.stateMu.Unlock()
		return err
	}
	return store.ErrLongOutputDesync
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
		s.upsertHostWithPreparedLocked(h, epoch, brokSeq, prep, false)
	}
	keepS := make(map[domain.ServiceKey]bool, len(services))
	for i, svc := range services {
		svc.SchedulerName = schedulerName
		keepS[svc.Key()] = true
		var prep *preparedOutput
		if i < len(svcPreps) {
			prep = &svcPreps[i]
		}
		s.upsertServiceWithPreparedLocked(svc, epoch, brokSeq, prep, false)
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

type serviceSortStub struct {
	key    domain.ServiceKey
	impact domain.BusinessImpact
	state  domain.ServiceState
	sev    int
}

func (s *Store) selectServicesPage(ctx context.Context, f store.ServiceFilter, hasCursor bool, cur serviceCursor) (out []domain.ServiceStatus, total int, hasMore bool) {
	q := strings.ToLower(f.Query)
	sortKey := normalizeServiceSort(f.Sort)
	var filterState domain.ServiceState
	hasStateFilter := false
	if f.State != "" {
		if st, ok := domain.ParseServiceState(f.State); ok {
			filterState = st
			hasStateFilter = true
		}
	}

	hasScopeFilter := f.AllowedHosts != nil || f.AllowedServices != nil
	var (
		allowedHosts map[string]struct{}
		allowedSvcs  map[domain.ServiceKey]struct{}
	)
	if hasScopeFilter {
		if len(f.AllowedHosts) > 0 {
			allowedHosts = make(map[string]struct{}, len(f.AllowedHosts))
			for _, hn := range f.AllowedHosts {
				allowedHosts[hn] = struct{}{}
			}
		}
		if len(f.AllowedServices) > 0 {
			allowedSvcs = make(map[domain.ServiceKey]struct{}, len(f.AllowedServices))
			for _, sk := range f.AllowedServices {
				allowedSvcs[sk] = struct{}{}
			}
		}
	}

	s.stateMu.RLock()
	stubs := make([]serviceSortStub, 0, min(len(s.services), 1024))
	for k, svc := range s.services {
		if hasScopeFilter {
			_, okH := allowedHosts[k.HostName]
			_, okS := allowedSvcs[k]
			if !okH && !okS {
				continue
			}
		}
		if hasStateFilter && svc.State != filterState {
			continue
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
		if q != "" {
			if !strings.Contains(strings.ToLower(svc.HostName), q) &&
				!strings.Contains(strings.ToLower(svc.Description), q) {
				output := s.materializeServiceOutputLocked(k, svc.Output)
				if !strings.Contains(strings.ToLower(output), q) {
					continue
				}
			}
		}
		if !f.SkipCount {
			total++
		}
		if hasCursor {
			stubSvc := domain.ServiceStatus{
				HostName:                k.HostName,
				Description:             k.Description,
				EffectiveBusinessImpact: svc.EffectiveBusinessImpact,
				State:                   svc.State,
			}
			if !serviceAfterCursor(stubSvc, cur, sortKey) {
				continue
			}
		}
		stubs = append(stubs, serviceSortStub{
			key:    k,
			impact: svc.EffectiveBusinessImpact,
			state:  svc.State,
			sev:    serviceStateSeverity(svc.State),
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
		if stubs[i].key.HostName != stubs[j].key.HostName {
			return stubs[i].key.HostName < stubs[j].key.HostName
		}
		return stubs[i].key.Description < stubs[j].key.Description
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
	out = make([]domain.ServiceStatus, 0, len(selected))
	var pendingLong []storedLongOutput
	if !f.OmitLongOutput {
		pendingLong = make([]storedLongOutput, len(selected))
	}
	for _, st := range selected {
		svc, ok := s.services[st.key]
		if !ok {
			continue
		}
		cp := *svc.Clone()
		cp.Output = s.materializeServiceOutputLocked(st.key, svc.Output)
		if f.OmitLongOutput {
			cp.LongOutput = ""
		} else if sl, ok := s.svcLongOutputs[st.key]; ok && sl.isStored() {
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

func (s *Store) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	out, _, _ := s.selectServicesPage(ctx, f, false, serviceCursor{})
	return out, nil
}

func (s *Store) ListServicesPage(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, int, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, 0, err
	}
	f.SkipCount = false
	out, total, _ := s.selectServicesPage(ctx, f, false, serviceCursor{})
	return out, total, nil
}

func (s *Store) ListServicesKeyset(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, string, int, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", 0, err
	}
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
	out, total, hasMore := s.selectServicesPage(ctx, f, hasCursor, cur)
	var nextCursor string
	if hasMore && len(out) > 0 {
		nextCursor = encodeServiceCursor(sortKey, out[len(out)-1])
	}
	return out, nextCursor, total, nil
}

func (s *Store) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	k := domain.ServiceKey{HostName: hostName, Description: desc}
	s.stateMu.RLock()
	svc, ok := s.services[k]
	if !ok {
		s.stateMu.RUnlock()
		return nil, store.ErrNotFound
	}
	cp := *svc.Clone()
	cp.Output = s.materializeServiceOutputLocked(k, svc.Output)
	sl := s.svcLongOutputs[k]
	s.stateMu.RUnlock()
	if sl.isStored() {
		cp.LongOutput = s.decodeStoredLong(ctx, sl)
	}
	return &cp, nil
}

func (s *Store) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, nil
	}
	uniq := make([]domain.ServiceKey, 0, len(keys))
	seen := make(map[domain.ServiceKey]struct{}, len(keys))
	for _, k := range keys {
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		uniq = append(uniq, k)
	}
	sort.Slice(uniq, func(i, j int) bool {
		if uniq[i].HostName != uniq[j].HostName {
			return uniq[i].HostName < uniq[j].HostName
		}
		return uniq[i].Description < uniq[j].Description
	})

	s.stateMu.RLock()
	out := make([]domain.ServiceStatus, 0, len(uniq))
	var pendingLong []storedLongOutput
	if !omitLongOutput {
		pendingLong = make([]storedLongOutput, 0, len(uniq))
	}
	for _, k := range uniq {
		svc, ok := s.services[k]
		if !ok {
			continue
		}
		cp := *svc.Clone()
		cp.Output = s.materializeServiceOutputLocked(k, svc.Output)
		if omitLongOutput {
			cp.LongOutput = ""
		} else {
			sl := s.svcLongOutputs[k]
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
	if len(out) == 0 {
		return []store.ProblemSummary{}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	res := make([]store.ProblemSummary, len(out))
	copy(res, out)
	return res
}

func (s *Store) ListRootProblems(ctx context.Context) ([]store.ProblemSummary, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.listRootProblemsLocked(1000), nil
}

func (s *Store) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	if err := checkCtx(ctx); err != nil {
		return store.OverviewStats{}, err
	}
	stats := store.OverviewStats{
		HostsByState:    map[string]int{"UP": 0, "DOWN": 0, "UNREACHABLE": 0, "PENDING": 0},
		ServicesByState: map[string]int{"OK": 0, "WARNING": 0, "CRITICAL": 0, "UNKNOWN": 0, "PENDING": 0},
		StorageBackend:  "In-Memory",
		TopImpacts:      []store.ProblemSummary{},
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	var probs []store.ProblemSummary
	stats.TotalHosts = len(s.hosts)
	for _, h := range s.hosts {
		stats.HostsByState[h.State.String()]++
		if h.IsProblem {
			stats.RootProblems++
			if h.State.IsProblem() {
				if !h.Acknowledged && !h.InDowntime {
					stats.UnhandledProblems++
				}
				var impacts []string
				if len(h.Impacts) > 0 {
					impacts = append([]string(nil), h.Impacts...)
				}
				probs = append(probs, store.ProblemSummary{
					ObjectType: domain.ObjectHost, HostName: h.Name, State: h.State.String(),
					StateType: h.StateType, Output: s.materializeHostOutputLocked(h.Name, h.Output), BusinessImpact: h.BusinessImpact,
					EffectiveBusinessImpact: h.EffectiveBusinessImpact, Acknowledged: h.Acknowledged,
					InDowntime: h.InDowntime, Flapping: h.Flapping, Impacts: impacts,
					ProblemStartedAt: h.ProblemStartedAt, LastCheck: h.LastCheck, Realm: h.Realm,
				})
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
			if svc.State.IsProblem() {
				if !svc.Acknowledged && !svc.InDowntime {
					stats.UnhandledProblems++
				}
				var impacts []string
				if len(svc.Impacts) > 0 {
					impacts = append([]string(nil), svc.Impacts...)
				}
				probs = append(probs, store.ProblemSummary{
					ObjectType: domain.ObjectService, HostName: svc.HostName, ServiceDesc: svc.Description,
					State: svc.State.String(), StateType: svc.StateType, Output: s.materializeServiceOutputLocked(svc.Key(), svc.Output),
					BusinessImpact: svc.BusinessImpact, EffectiveBusinessImpact: svc.EffectiveBusinessImpact,
					Acknowledged: svc.Acknowledged, InDowntime: svc.InDowntime, Flapping: svc.Flapping,
					Impacts: impacts, ProblemStartedAt: svc.ProblemStartedAt, LastCheck: svc.LastCheck, Realm: svc.Realm,
				})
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
	if len(probs) > 0 {
		sort.Slice(probs, func(i, j int) bool {
			if probs[i].EffectiveBusinessImpact != probs[j].EffectiveBusinessImpact {
				return probs[i].EffectiveBusinessImpact > probs[j].EffectiveBusinessImpact
			}
			if probs[i].HostName != probs[j].HostName {
				return probs[i].HostName < probs[j].HostName
			}
			return probs[i].ServiceDesc < probs[j].ServiceDesc
		})
		if len(probs) > 10 {
			probs = probs[:10]
		}
		top := make([]store.ProblemSummary, len(probs))
		copy(top, probs)
		stats.TopImpacts = top
	}
	return stats, nil
}
