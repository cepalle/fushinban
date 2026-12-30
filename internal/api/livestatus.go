// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/extcmd"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

// lsResult aliases the shared Livestatus Result so HTTP responses retain
// the exact {columns, rows, count, duration_ms} JSON shape.
type lsResult = livestatus.Result

// apiLivestatusStore wraps a QueryStore to enforce:
//   - operator secret redaction BEFORE Livestatus evaluates Filter/Stats clauses,
//   - contact-scoped RBAC visibility (including blocking spoofed AuthUser headers),
//   - optional config providers (`contacts`, `contactgroups`, `commands`, `timeperiods`,
//     object contacts, dynamic `status`, extra notification logs).
type apiLivestatusStore struct {
	livestatus.QueryStore
	history        store.HistoryStore
	role           string
	scope          *contactScope
	scopeIndex     *contactScopeIndex
	statusProvider livestatus.StatusProvider
}

func (a apiLivestatusStore) redactHosts(hosts []domain.HostStatus) []domain.HostStatus {
	if isOperatorRole(a.role) {
		return redactHostsForRole(hosts, "operator")
	}
	return hosts
}

func (a apiLivestatusStore) redactServices(svcs []domain.ServiceStatus) []domain.ServiceStatus {
	if isOperatorRole(a.role) {
		return redactServicesForRole(svcs, "operator")
	}
	return svcs
}

func (a apiLivestatusStore) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	if a.scope != nil {
		f.AllowedHosts = a.scope.AllowedHosts
	}
	hosts, err := a.QueryStore.ListHosts(ctx, f)
	if err != nil {
		return nil, err
	}
	return a.redactHosts(hosts), nil
}

func (a apiLivestatusStore) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	if a.scope != nil && !a.scope.allowsHost(name) {
		return nil, store.ErrNotFound
	}
	h, err := a.QueryStore.GetHost(ctx, name)
	if err != nil || h == nil {
		return h, err
	}
	if isOperatorRole(a.role) {
		redacted := redactHostForRole(*h, "operator")
		return &redacted, nil
	}
	return h, nil
}

func (a apiLivestatusStore) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	if a.scope != nil {
		kept := make([]string, 0, len(names))
		for _, n := range names {
			if a.scope.allowsHost(n) {
				kept = append(kept, n)
			}
		}
		if len(kept) == 0 {
			return []domain.HostStatus{}, nil
		}
		names = kept
	}
	hosts, err := a.QueryStore.GetHostsByNames(ctx, names, omitLongOutput)
	if err != nil {
		return nil, err
	}
	return a.redactHosts(hosts), nil
}

func (a apiLivestatusStore) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	if a.scope != nil {
		f.AllowedHosts = []string{}
		f.AllowedServices = a.scope.AllowedServices
	}
	svcs, err := a.QueryStore.ListServices(ctx, f)
	if err != nil {
		return nil, err
	}
	return a.redactServices(svcs), nil
}

func (a apiLivestatusStore) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	if a.scope != nil && !a.scope.allowsService(hostName, desc) {
		return nil, store.ErrNotFound
	}
	svc, err := a.QueryStore.GetService(ctx, hostName, desc)
	if err != nil || svc == nil {
		return svc, err
	}
	if isOperatorRole(a.role) {
		redacted := redactServiceForRole(*svc, "operator")
		return &redacted, nil
	}
	return svc, nil
}

func (a apiLivestatusStore) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	if a.scope != nil {
		kept := make([]domain.ServiceKey, 0, len(keys))
		for _, sk := range keys {
			if a.scope.allowsService(sk.HostName, sk.Description) {
				kept = append(kept, sk)
			}
		}
		if len(kept) == 0 {
			return []domain.ServiceStatus{}, nil
		}
		keys = kept
	}
	svcs, err := a.QueryStore.GetServicesByKeys(ctx, keys, omitLongOutput)
	if err != nil {
		return nil, err
	}
	return a.redactServices(svcs), nil
}

func (a apiLivestatusStore) ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error) {
	dts, err := a.QueryStore.ListDowntimes(ctx, hostName, serviceDesc, activeOnly)
	if err != nil || a.scope == nil {
		return dts, err
	}
	out := make([]domain.Downtime, 0, len(dts))
	for _, dt := range dts {
		if a.scope.allowsTarget(dt.ObjectType, dt.HostName, dt.ServiceDesc) {
			out = append(out, dt)
		}
	}
	return out, nil
}

func (a apiLivestatusStore) ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error) {
	cmts, err := a.QueryStore.ListComments(ctx, hostName, serviceDesc)
	if err != nil || a.scope == nil {
		return cmts, err
	}
	out := make([]domain.Comment, 0, len(cmts))
	for _, c := range cmts {
		if a.scope.allowsTarget(c.ObjectType, c.HostName, c.ServiceDesc) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (a apiLivestatusStore) ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	acks, err := a.QueryStore.ListAcknowledgements(ctx, hostName, serviceDesc, activeOnly)
	if err != nil || a.scope == nil {
		return acks, err
	}
	out := make([]domain.Acknowledgement, 0, len(acks))
	for _, ack := range acks {
		if a.scope.allowsTarget(ack.ObjectType, ack.HostName, ack.ServiceDesc) {
			out = append(out, ack)
		}
	}
	return out, nil
}

// --- Optional Livestatus provider interfaces ---

func (a apiLivestatusStore) ListContacts(ctx context.Context) ([]domain.Contact, error) {
	if a.scopeIndex != nil {
		if a.scope != nil {
			out := make([]domain.Contact, 0, 1)
			for _, c := range a.scopeIndex.contacts {
				if strings.EqualFold(c.Name, a.scope.ContactName) {
					out = append(out, c)
				}
			}
			return out, nil
		}
		return append([]domain.Contact(nil), a.scopeIndex.contacts...), nil
	}
	if cp, ok := a.QueryStore.(livestatus.ContactsProvider); ok {
		return cp.ListContacts(ctx)
	}
	return nil, nil
}

func (a apiLivestatusStore) ListContactGroups(ctx context.Context) ([]domain.ContactGroup, error) {
	if a.scopeIndex != nil {
		if a.scope != nil {
			groups := a.scopeIndex.userGroupsFor(a.scope.ContactName)
			out := make([]domain.ContactGroup, 0)
			for _, cg := range a.scopeIndex.contactGroups {
				if groups[cg.Name] {
					out = append(out, cg)
				}
			}
			return out, nil
		}
		return append([]domain.ContactGroup(nil), a.scopeIndex.contactGroups...), nil
	}
	if cgp, ok := a.QueryStore.(livestatus.ContactGroupsProvider); ok {
		return cgp.ListContactGroups(ctx)
	}
	return nil, nil
}

func (a apiLivestatusStore) ListCommands(ctx context.Context) ([]domain.Command, error) {
	if a.scopeIndex != nil {
		return append([]domain.Command(nil), a.scopeIndex.commands...), nil
	}
	if cp, ok := a.QueryStore.(livestatus.CommandsProvider); ok {
		return cp.ListCommands(ctx)
	}
	return nil, nil
}

func (a apiLivestatusStore) ListTimePeriods(ctx context.Context) ([]domain.TimePeriod, error) {
	if a.scopeIndex != nil {
		return append([]domain.TimePeriod(nil), a.scopeIndex.timePeriods...), nil
	}
	if tp, ok := a.QueryStore.(livestatus.TimePeriodsProvider); ok {
		return tp.ListTimePeriods(ctx)
	}
	return nil, nil
}

func (a apiLivestatusStore) HostContacts(ctx context.Context, hostName string) ([]string, []string) {
	if a.scopeIndex != nil {
		if h, ok := a.scopeIndex.hostByName[hostName]; ok {
			return append([]string(nil), h.Contacts...), append([]string(nil), h.ContactGroups...)
		}
	}
	if ocp, ok := a.QueryStore.(livestatus.ObjectContactsProvider); ok {
		return ocp.HostContacts(ctx, hostName)
	}
	return nil, nil
}

func (a apiLivestatusStore) ServiceContacts(ctx context.Context, hostName, desc string) ([]string, []string) {
	if a.scopeIndex != nil {
		if s, ok := a.scopeIndex.serviceByKey[domain.ServiceKey{HostName: hostName, Description: desc}]; ok {
			return append([]string(nil), s.Contacts...), append([]string(nil), s.ContactGroups...)
		}
	}
	if ocp, ok := a.QueryStore.(livestatus.ObjectContactsProvider); ok {
		return ocp.ServiceContacts(ctx, hostName, desc)
	}
	return nil, nil
}

func (a apiLivestatusStore) VisibleObjectsForContact(ctx context.Context, contact string) (map[string]bool, map[domain.ServiceKey]bool, bool, error) {
	// Always pin contact-scoped callers to their authenticated scope so a query's
	// AuthUser: header can never widen visibility.
	if a.scope != nil {
		return a.scope.HostSet, a.scope.ServiceSet, true, nil
	}
	if a.scopeIndex != nil && strings.TrimSpace(contact) != "" {
		sc := a.scopeIndex.resolve(contact)
		return sc.HostSet, sc.ServiceSet, true, nil
	}
	if cf, ok := a.QueryStore.(livestatus.ContactFilter); ok {
		return cf.VisibleObjectsForContact(ctx, contact)
	}
	return nil, nil, false, nil
}

func (a apiLivestatusStore) ProgramStatus(ctx context.Context) (map[string]any, error) {
	if a.statusProvider != nil {
		return a.statusProvider.ProgramStatus(ctx)
	}
	if sp, ok := a.QueryStore.(livestatus.StatusProvider); ok {
		return sp.ProgramStatus(ctx)
	}
	return nil, nil
}

func (a apiLivestatusStore) ListExtraLogs(ctx context.Context, limit int) ([]map[string]any, error) {
	if lp, ok := a.QueryStore.(livestatus.LogProvider); ok {
		logs, err := lp.ListExtraLogs(ctx, limit)
		if err != nil || a.scope == nil {
			return logs, err
		}
		out := make([]map[string]any, 0, len(logs))
		for _, rec := range logs {
			host, _ := rec["host_name"].(string)
			svc, _ := rec["service_description"].(string)
			if svc == "" {
				svc, _ = rec["service_desc"].(string)
			}
			if svc != "" && a.scope.allowsService(host, svc) {
				out = append(out, rec)
			} else if svc == "" && host != "" && a.scope.allowsHost(host) {
				out = append(out, rec)
			}
		}
		return out, nil
	}
	if a.history == nil {
		return nil, nil
	}
	notifs, err := a.history.ListNotifications(ctx, store.HistoryFilter{Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(notifs))
	for _, n := range notifs {
		if a.scope != nil && !a.scope.allowsTarget(n.ObjectType, n.HostName, n.ServiceDesc) {
			continue
		}
		kind := "HOST NOTIFICATION"
		if n.ObjectType == domain.ObjectService {
			kind = "SERVICE NOTIFICATION"
		}
		out = append(out, map[string]any{
			"id":                  n.ID,
			"time":                n.OccurredAt.UTC().Unix(),
			"occurred_at":         n.OccurredAt.UTC().Unix(),
			"object_type":         string(n.ObjectType),
			"type":                kind,
			"host_name":           n.HostName,
			"service_desc":        n.ServiceDesc,
			"service_description": n.ServiceDesc,
			"state":               n.State,
			"state_type":          int(domain.StateHard),
			"attempt":             0,
			"output":              n.Output,
			"plugin_output":       n.Output,
			"message":             fmt.Sprintf("%s: %s;%s;%s;%s", kind, n.ContactName, n.HostName, n.State, n.Output),
		})
	}
	return out, nil
}

type apiLivestatusHistoryStore struct {
	apiLivestatusStore
	store.HistoryStore
}

func (a apiLivestatusHistoryStore) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	items, err := a.HistoryStore.ListStateHistory(ctx, f)
	if err != nil || a.scope == nil {
		return items, err
	}
	out := make([]domain.StateHistoryEntry, 0, len(items))
	for _, item := range items {
		if a.scope.allowsTarget(item.ObjectType, item.HostName, item.ServiceDesc) {
			out = append(out, item)
		}
	}
	return out, nil
}

func (a apiLivestatusHistoryStore) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	items, err := a.HistoryStore.ListNotifications(ctx, f)
	if err != nil || a.scope == nil {
		return items, err
	}
	out := make([]store.NotificationLogEntry, 0, len(items))
	for _, item := range items {
		if a.scope.allowsTarget(item.ObjectType, item.HostName, item.ServiceDesc) {
			out = append(out, item)
		}
	}
	return out, nil
}

func wrapAPILivestatusStore(st livestatus.QueryStore, role string, scope *contactScope, scopeIdx *contactScopeIndex) livestatus.QueryStore {
	if st == nil {
		return nil
	}
	var sp livestatus.StatusProvider
	if s, ok := st.(livestatus.StatusProvider); ok {
		sp = s
	}
	hs, hasHistory := st.(store.HistoryStore)
	wrapped := apiLivestatusStore{
		QueryStore:     st,
		history:        hs,
		role:           role,
		scope:          scope,
		scopeIndex:     scopeIdx,
		statusProvider: sp,
	}
	if hasHistory {
		return apiLivestatusHistoryStore{apiLivestatusStore: wrapped, HistoryStore: hs}
	}
	return wrapped
}

// ExecuteLivestatus delegates Livestatus query execution to the shared
// internal/livestatus engine.
func ExecuteLivestatus(ctx context.Context, st store.Store, raw string) (lsResult, error) {
	return livestatus.Execute(ctx, st, raw)
}

// ExecuteLivestatusWithRole executes a Livestatus query with caller-role secret redaction.
func ExecuteLivestatusWithRole(ctx context.Context, st livestatus.QueryStore, role, raw string) (lsResult, error) {
	normRole := strings.ToLower(strings.TrimSpace(role))
	queryStore := wrapAPILivestatusStore(st, normRole, nil, nil)
	return livestatus.ExecuteWithOptions(ctx, queryStore, raw, livestatus.ExecuteOptions{Role: normRole})
}

func (s *Server) executeLivestatusCommand(ctx context.Context, actor string, scope *contactScope, rawLine string) error {
	cmd, err := extcmd.ParseExternalCommand(rawLine, actor)
	if err != nil {
		return err
	}
	cmd.Author = actor
	if scope != nil {
		if cmd.HostName == "" {
			if cmd.Kind != domain.CmdScheduleContactDowntime || !strings.EqualFold(cmd.ContactName, scope.ContactName) {
				return fmt.Errorf("forbidden: contact-scoped user cannot execute global or group command %s", cmd.Kind)
			}
		} else if !scope.allowsTarget(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc) {
			return fmt.Errorf("forbidden: target is outside user contact scope")
		}
	}
	if cmd.Kind == domain.CmdPassiveCheckResult {
		if s.commands == nil {
			return fmt.Errorf("broker is not configured")
		}
		return s.commands.SubmitPassive(ctx, rpc.PassiveCheckRequest{
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			ExitCode:    cmd.ExitCode,
			Output:      cmd.Output,
			LongOutput:  cmd.LongOutput,
			PerfdataRaw: cmd.PerfdataRaw,
			Author:      actor,
		})
	}
	if cmd.Kind == domain.CmdScheduleContactDowntime || cmd.Kind == domain.CmdCancelContactDowntime || cmd.HostName == "" {
		return s.sendGlobalCommand(ctx, cmd)
	}
	if s.commands == nil {
		return fmt.Errorf("broker is not configured")
	}
	return s.commands.SendCommand(ctx, cmd)
}

func hasDifferentAuthUserHeader(raw, expected string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		sep := strings.IndexByte(trimmed, ':')
		if sep <= 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(trimmed[:sep]), "AuthUser") {
			val := strings.TrimSpace(trimmed[sep+1:])
			if val != "" && !strings.EqualFold(val, expected) {
				return true
			}
		}
	}
	return false
}
