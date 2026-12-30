// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

// contactScope represents the set of hosts and services visible to a non-admin
// user bound to a Nagios/Shinken contact_name. A nil *contactScope means
// unrestricted visibility (admin users, or non-admin users without contact_name).
type contactScope struct {
	ContactName     string
	HostSet         map[string]bool
	ServiceSet      map[domain.ServiceKey]bool
	AllowedHosts    []string            // Always non-nil so stores enforce filtering even when empty.
	AllowedServices []domain.ServiceKey // Always non-nil so stores enforce filtering even when empty.
}

func newEmptyContactScope(contactName string) *contactScope {
	return &contactScope{
		ContactName:     contactName,
		HostSet:         make(map[string]bool),
		ServiceSet:      make(map[domain.ServiceKey]bool),
		AllowedHosts:    []string{},
		AllowedServices: []domain.ServiceKey{},
	}
}

func (c *contactScope) allowsHost(hostName string) bool {
	if c == nil {
		return true
	}
	return c.HostSet[hostName]
}

func (c *contactScope) allowsService(hostName, desc string) bool {
	if c == nil {
		return true
	}
	return c.ServiceSet[domain.ServiceKey{HostName: hostName, Description: desc}]
}

func (c *contactScope) allowsTarget(objType domain.ObjectType, hostName, serviceDesc string) bool {
	if c == nil {
		return true
	}
	if objType == domain.ObjectService || serviceDesc != "" {
		return c.allowsService(hostName, serviceDesc)
	}
	return c.allowsHost(hostName)
}

func (c *contactScope) allowsStreamEvent(evType string, raw []byte) bool {
	if c == nil {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(evType)) {
	case "daemon", "topology", "config_reloaded":
		return true
	}
	var env struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	if len(env.Data) == 0 {
		return false
	}
	var payload struct {
		Name        string `json:"name"`
		HostName    string `json:"host_name"`
		Description string `json:"description"`
		ServiceDesc string `json:"service_desc"`
		ObjectType  string `json:"object_type"`
		ContactName string `json:"contact_name"`
	}
	if err := json.Unmarshal(env.Data, &payload); err != nil {
		return false
	}
	if payload.ContactName != "" && payload.HostName == "" && payload.Name == "" {
		return strings.EqualFold(payload.ContactName, c.ContactName)
	}
	host := payload.HostName
	if host == "" {
		host = payload.Name
	}
	svc := payload.ServiceDesc
	if svc == "" {
		svc = payload.Description
	}
	if host == "" {
		return false
	}
	if svc != "" || strings.EqualFold(payload.ObjectType, "service") {
		return c.allowsService(host, svc)
	}
	return c.allowsHost(host)
}

// contactScopeIndex holds compact, read-only configuration tables extracted once
// per configSnapshot so RBAC scope resolution and Livestatus config tables never
// re-unmarshal the entire compiled config JSON on every request.
type contactScopeIndex struct {
	hosts         []hostContactEntry
	services      []serviceContactEntry
	contacts      []domain.Contact
	contactGroups []domain.ContactGroup
	commands      []domain.Command
	timePeriods   []domain.TimePeriod

	hostByName   map[string]hostContactEntry
	serviceByKey map[domain.ServiceKey]serviceContactEntry
	groupsByUser map[string]map[string]bool
	groupMembers map[string]map[string]bool
}

type hostContactEntry struct {
	Name          string   `json:"name"`
	Contacts      []string `json:"contacts"`
	ContactGroups []string `json:"contact_groups"`
}

type serviceContactEntry struct {
	HostName      string   `json:"host_name"`
	Description   string   `json:"description"`
	Contacts      []string `json:"contacts"`
	ContactGroups []string `json:"contact_groups"`
}

func decodeConfigSlice[T any](raw any) []T {
	if raw == nil {
		return nil
	}
	if typed, ok := raw.([]T); ok {
		out := make([]T, len(typed))
		copy(out, typed)
		return out
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []T
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

func extractContactScopeIndex(objs map[string]any) *contactScopeIndex {
	idx := &contactScopeIndex{
		hostByName:   make(map[string]hostContactEntry),
		serviceByKey: make(map[domain.ServiceKey]serviceContactEntry),
		groupsByUser: make(map[string]map[string]bool),
		groupMembers: make(map[string]map[string]bool),
	}
	if objs == nil {
		return idx
	}

	idx.contacts = decodeConfigSlice[domain.Contact](objs["contacts"])
	idx.contactGroups = decodeConfigSlice[domain.ContactGroup](objs["contact_groups"])
	idx.commands = decodeConfigSlice[domain.Command](objs["commands"])
	idx.timePeriods = decodeConfigSlice[domain.TimePeriod](objs["time_periods"])

	addGroupMember := func(groupName, member string) {
		g := strings.TrimSpace(groupName)
		m := strings.TrimSpace(member)
		if g == "" || m == "" {
			return
		}
		if idx.groupMembers[g] == nil {
			idx.groupMembers[g] = make(map[string]bool)
		}
		idx.groupMembers[g][m] = true
		if idx.groupsByUser[m] == nil {
			idx.groupsByUser[m] = make(map[string]bool)
		}
		idx.groupsByUser[m][g] = true
	}

	for _, cg := range idx.contactGroups {
		for _, m := range cg.Members {
			addGroupMember(cg.Name, m)
		}
	}
	for _, c := range idx.contacts {
		for _, g := range c.ContactGroups {
			addGroupMember(g, c.Name)
		}
	}

	if rawHosts, ok := objs["hosts"].([]domain.Host); ok {
		idx.hosts = make([]hostContactEntry, 0, len(rawHosts))
		for _, h := range rawHosts {
			e := hostContactEntry{
				Name:          h.Name,
				Contacts:      append([]string(nil), h.Contacts...),
				ContactGroups: append([]string(nil), h.ContactGroups...),
			}
			idx.hosts = append(idx.hosts, e)
			idx.hostByName[e.Name] = e
		}
	} else {
		for _, e := range decodeConfigSlice[hostContactEntry](objs["hosts"]) {
			if e.Name == "" {
				continue
			}
			idx.hosts = append(idx.hosts, e)
			idx.hostByName[e.Name] = e
		}
	}

	if rawSvcs, ok := objs["services"].([]domain.Service); ok {
		idx.services = make([]serviceContactEntry, 0, len(rawSvcs))
		for _, s := range rawSvcs {
			e := serviceContactEntry{
				HostName:      s.HostName,
				Description:   s.Description,
				Contacts:      append([]string(nil), s.Contacts...),
				ContactGroups: append([]string(nil), s.ContactGroups...),
			}
			idx.services = append(idx.services, e)
			idx.serviceByKey[domain.ServiceKey{HostName: e.HostName, Description: e.Description}] = e
		}
	} else {
		for _, e := range decodeConfigSlice[serviceContactEntry](objs["services"]) {
			if e.HostName == "" || e.Description == "" {
				continue
			}
			idx.services = append(idx.services, e)
			idx.serviceByKey[domain.ServiceKey{HostName: e.HostName, Description: e.Description}] = e
		}
	}

	return idx
}

func contactMatches(contactName string, userGroups map[string]bool, directContacts, groups []string) bool {
	for _, c := range directContacts {
		if strings.EqualFold(strings.TrimSpace(c), contactName) {
			return true
		}
	}
	for _, g := range groups {
		if userGroups[strings.TrimSpace(g)] {
			return true
		}
	}
	return false
}

func (idx *contactScopeIndex) userGroupsFor(contactName string) map[string]bool {
	target := strings.TrimSpace(contactName)
	if idx == nil || target == "" {
		return nil
	}
	if groups, ok := idx.groupsByUser[target]; ok {
		return groups
	}
	var merged map[string]bool
	for user, groups := range idx.groupsByUser {
		if strings.EqualFold(user, target) {
			if merged == nil {
				merged = make(map[string]bool, len(groups))
			}
			for g := range groups {
				merged[g] = true
			}
		}
	}
	return merged
}

func (idx *contactScopeIndex) resolve(contactName string) *contactScope {
	target := strings.TrimSpace(contactName)
	scope := newEmptyContactScope(target)
	if idx == nil || target == "" {
		return scope
	}
	userGroups := idx.userGroupsFor(target)

	for _, h := range idx.hosts {
		if contactMatches(target, userGroups, h.Contacts, h.ContactGroups) {
			scope.HostSet[h.Name] = true
		}
	}
	for _, s := range idx.services {
		contacts := s.Contacts
		groups := s.ContactGroups
		if len(contacts) == 0 && len(groups) == 0 {
			if h, ok := idx.hostByName[s.HostName]; ok {
				contacts = h.Contacts
				groups = h.ContactGroups
			}
		}
		if contactMatches(target, userGroups, contacts, groups) {
			scope.ServiceSet[domain.ServiceKey{HostName: s.HostName, Description: s.Description}] = true
		}
	}

	scope.AllowedHosts = make([]string, 0, len(scope.HostSet))
	for h := range scope.HostSet {
		scope.AllowedHosts = append(scope.AllowedHosts, h)
	}
	sort.Strings(scope.AllowedHosts)

	scope.AllowedServices = make([]domain.ServiceKey, 0, len(scope.ServiceSet))
	for sk := range scope.ServiceSet {
		scope.AllowedServices = append(scope.AllowedServices, sk)
	}
	sort.Slice(scope.AllowedServices, func(i, j int) bool {
		if scope.AllowedServices[i].HostName != scope.AllowedServices[j].HostName {
			return scope.AllowedServices[i].HostName < scope.AllowedServices[j].HostName
		}
		return scope.AllowedServices[i].Description < scope.AllowedServices[j].Description
	})

	return scope
}

func (s *Server) currentContactName(ctx context.Context, claims *Claims) (string, error) {
	if claims == nil || isAdminRole(claims.Role) {
		return "", nil
	}
	if s.authStore != nil && claims.Sub > 0 {
		u, err := s.authStore.GetUserByID(ctx, claims.Sub)
		if err == nil && u != nil {
			return strings.TrimSpace(u.ContactName), nil
		}
	}
	return strings.TrimSpace(claims.ContactName), nil
}

// resolveContactScope resolves the host/service visibility scope for the authenticated
// request caller. Returns (nil, nil) when the caller is admin or has no contact_name.
func (s *Server) resolveContactScope(ctx context.Context, claims *Claims) (*contactScope, error) {
	if claims == nil || isAdminRole(claims.Role) {
		return nil, nil
	}
	contactName, err := s.currentContactName(ctx, claims)
	if err != nil {
		return nil, err
	}
	if contactName == "" {
		return nil, nil
	}
	if s.config == nil {
		// Fail closed: never expose unrestricted monitoring data when a scoped user's
		// config source is unavailable.
		return newEmptyContactScope(contactName), nil
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snap.scopeIndex.resolve(contactName), nil
}

func (s *Server) requireContactScope(w http.ResponseWriter, r *http.Request) (*contactScope, bool) {
	scope, err := s.resolveContactScope(r.Context(), currentClaims(r))
	if err != nil {
		s.writeBadGatewayError(w, r, "failed to resolve contact visibility scope", err)
		return nil, false
	}
	return scope, true
}

func filterHostsByScope(hosts []domain.HostStatus, scope *contactScope) []domain.HostStatus {
	if scope == nil || len(hosts) == 0 {
		return hosts
	}
	out := make([]domain.HostStatus, 0, len(hosts))
	for _, h := range hosts {
		if scope.allowsHost(h.Name) {
			out = append(out, h)
		}
	}
	return out
}

func filterServicesByScope(svcs []domain.ServiceStatus, scope *contactScope) []domain.ServiceStatus {
	if scope == nil || len(svcs) == 0 {
		return svcs
	}
	out := make([]domain.ServiceStatus, 0, len(svcs))
	for _, svc := range svcs {
		if scope.allowsService(svc.HostName, svc.Description) {
			out = append(out, svc)
		}
	}
	return out
}

func filterProblemsByScope(probs []store.ProblemSummary, scope *contactScope) []store.ProblemSummary {
	if scope == nil || len(probs) == 0 {
		return probs
	}
	out := make([]store.ProblemSummary, 0, len(probs))
	for _, p := range probs {
		if scope.allowsTarget(p.ObjectType, p.HostName, p.ServiceDesc) {
			out = append(out, p)
		}
	}
	return out
}

func filterConfigObjectsByScope(adminBody []byte, scope *contactScope) (map[string]any, bool) {
	if scope == nil {
		return nil, false
	}
	var parsed map[string]any
	if err := json.Unmarshal(adminBody, &parsed); err != nil {
		return nil, false
	}
	if rawHosts, ok := parsed["hosts"].([]any); ok {
		kept := make([]any, 0, len(rawHosts))
		for _, item := range rawHosts {
			if m, ok := item.(map[string]any); ok {
				if name, ok := m["name"].(string); ok && scope.allowsHost(name) {
					kept = append(kept, item)
				}
			}
		}
		parsed["hosts"] = kept
	}
	if rawSvcs, ok := parsed["services"].([]any); ok {
		kept := make([]any, 0, len(rawSvcs))
		for _, item := range rawSvcs {
			if m, ok := item.(map[string]any); ok {
				host, _ := m["host_name"].(string)
				desc, _ := m["description"].(string)
				if scope.allowsService(host, desc) {
					kept = append(kept, item)
				}
			}
		}
		parsed["services"] = kept
	}
	if counts, ok := parsed["counts"].(map[string]any); ok {
		if hs, ok := parsed["hosts"].([]any); ok {
			counts["hosts"] = len(hs)
		}
		if ss, ok := parsed["services"].([]any); ok {
			counts["services"] = len(ss)
		}
		parsed["counts"] = counts
	}
	return parsed, true
}
