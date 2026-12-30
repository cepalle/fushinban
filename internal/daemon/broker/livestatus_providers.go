// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/extcmd"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
)

// Compile-time assertions for optional Livestatus provider interfaces.
var (
	_ livestatus.QueryStore             = (*LivestatusStore)(nil)
	_ livestatus.ContactsProvider       = (*LivestatusStore)(nil)
	_ livestatus.ContactGroupsProvider  = (*LivestatusStore)(nil)
	_ livestatus.CommandsProvider       = (*LivestatusStore)(nil)
	_ livestatus.TimePeriodsProvider    = (*LivestatusStore)(nil)
	_ livestatus.ObjectContactsProvider = (*LivestatusStore)(nil)
	_ livestatus.ContactFilter          = (*LivestatusStore)(nil)
	_ livestatus.LogProvider            = (*LivestatusStore)(nil)
	_ livestatus.StatusProvider         = (*LivestatusStore)(nil)
)

type livestatusConfigIndex struct {
	hash          string
	contacts      []domain.Contact
	contactGroups []domain.ContactGroup
	commands      []domain.Command
	timePeriods   []domain.TimePeriod
	hostContacts  map[string]objContactSet
	svcContacts   map[domain.ServiceKey]objContactSet
	groupMembers  map[string]map[string]bool // group name -> member contact names
}

type objContactSet struct {
	contacts      []string
	contactGroups []string
}

// LivestatusStore wraps the Broker's underlying Store and enriches MK-Livestatus
// queries with compiled Arbiter config tables (contacts, contactgroups, commands,
// timeperiods), contact-scoped visibility filtering (AuthUser), dynamic status
// metrics, and merged notification/downtime/comment logs.
type LivestatusStore struct {
	store.Store
	broker *Daemon

	idxMu sync.RWMutex
	idx   *livestatusConfigIndex
}

// LivestatusStore returns a Livestatus QueryStore backed by this Broker and its Store.
func (d *Daemon) LivestatusStore() *LivestatusStore {
	return &LivestatusStore{
		Store:  d.store,
		broker: d,
	}
}

// LivestatusCommandExecutor returns a callback executing MK-Livestatus COMMAND lines
// via this Broker (restricted to admin and operator roles).
func (d *Daemon) LivestatusCommandExecutor() livestatus.CommandExecutor {
	return func(ctx context.Context, rawCommandLine string, role string) error {
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "admin", "operator":
		default:
			return &livestatus.QueryError{Code: 403, Message: "forbidden: livestatus COMMAND requires admin or operator role"}
		}
		cmd, err := extcmd.ParseExternalCommand(rawCommandLine, "livestatus")
		if err != nil {
			return err
		}
		return d.SendCommand(ctx, cmd)
	}
}

func (ls *LivestatusStore) currentConfigHash() string {
	if ls.broker == nil {
		return ""
	}
	ls.broker.mu.RLock()
	h := ls.broker.configHash
	ls.broker.mu.RUnlock()
	return h
}

func decodeConfigSlice[T any](obj map[string]any, key string) []T {
	raw, ok := obj[key]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []T
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

func buildLivestatusConfigIndex(hash string, obj map[string]any) *livestatusConfigIndex {
	contacts := decodeConfigSlice[domain.Contact](obj, "contacts")
	contactGroups := decodeConfigSlice[domain.ContactGroup](obj, "contact_groups")
	commands := decodeConfigSlice[domain.Command](obj, "commands")
	timePeriods := decodeConfigSlice[domain.TimePeriod](obj, "time_periods")
	hosts := decodeConfigSlice[domain.Host](obj, "hosts")
	services := decodeConfigSlice[domain.Service](obj, "services")

	groupMembers := make(map[string]map[string]bool, len(contactGroups))
	for _, cg := range contactGroups {
		set := make(map[string]bool, len(cg.Members))
		for _, m := range cg.Members {
			if m != "" {
				set[m] = true
			}
		}
		groupMembers[cg.Name] = set
	}

	hostContacts := make(map[string]objContactSet, len(hosts))
	for _, h := range hosts {
		hostContacts[h.Name] = objContactSet{
			contacts:      append([]string(nil), h.Contacts...),
			contactGroups: append([]string(nil), h.ContactGroups...),
		}
	}

	svcContacts := make(map[domain.ServiceKey]objContactSet, len(services))
	for _, s := range services {
		svcContacts[s.Key()] = objContactSet{
			contacts:      append([]string(nil), s.Contacts...),
			contactGroups: append([]string(nil), s.ContactGroups...),
		}
	}

	return &livestatusConfigIndex{
		hash:          hash,
		contacts:      contacts,
		contactGroups: contactGroups,
		commands:      commands,
		timePeriods:   timePeriods,
		hostContacts:  hostContacts,
		svcContacts:   svcContacts,
		groupMembers:  groupMembers,
	}
}

func (ls *LivestatusStore) loadIndex(ctx context.Context) (*livestatusConfigIndex, error) {
	if ls.broker == nil {
		return nil, nil
	}
	curHash := ls.currentConfigHash()
	ls.idxMu.RLock()
	cached := ls.idx
	ls.idxMu.RUnlock()
	if cached != nil && curHash != "" && cached.hash == curHash {
		return cached, nil
	}

	obj, err := ls.broker.GetConfigObjects(ctx)
	if err != nil {
		if cached != nil {
			return cached, nil
		}
		return nil, err
	}
	if len(obj) == 0 {
		return cached, nil
	}
	hash := curHash
	if h, ok := obj["hash"].(string); ok && h != "" {
		hash = h
	}
	idx := buildLivestatusConfigIndex(hash, obj)
	ls.idxMu.Lock()
	ls.idx = idx
	ls.idxMu.Unlock()
	return idx, nil
}

func (ls *LivestatusStore) ListContacts(ctx context.Context) ([]domain.Contact, error) {
	idx, err := ls.loadIndex(ctx)
	if err != nil || idx == nil {
		return nil, err
	}
	return idx.contacts, nil
}

func (ls *LivestatusStore) ListContactGroups(ctx context.Context) ([]domain.ContactGroup, error) {
	idx, err := ls.loadIndex(ctx)
	if err != nil || idx == nil {
		return nil, err
	}
	return idx.contactGroups, nil
}

func (ls *LivestatusStore) ListCommands(ctx context.Context) ([]domain.Command, error) {
	idx, err := ls.loadIndex(ctx)
	if err != nil || idx == nil {
		return nil, err
	}
	return idx.commands, nil
}

func (ls *LivestatusStore) ListTimePeriods(ctx context.Context) ([]domain.TimePeriod, error) {
	idx, err := ls.loadIndex(ctx)
	if err != nil || idx == nil {
		return nil, err
	}
	return idx.timePeriods, nil
}

func (ls *LivestatusStore) HostContacts(ctx context.Context, hostName string) (contacts, contactGroups []string) {
	idx, err := ls.loadIndex(ctx)
	if err != nil || idx == nil {
		return nil, nil
	}
	cs := idx.hostContacts[hostName]
	return cs.contacts, cs.contactGroups
}

func (ls *LivestatusStore) ServiceContacts(ctx context.Context, hostName, desc string) (contacts, contactGroups []string) {
	idx, err := ls.loadIndex(ctx)
	if err != nil || idx == nil {
		return nil, nil
	}
	cs := idx.svcContacts[domain.ServiceKey{HostName: hostName, Description: desc}]
	return cs.contacts, cs.contactGroups
}

func contactMatchesSet(contact string, cs objContactSet, groupMembers map[string]map[string]bool) bool {
	for _, c := range cs.contacts {
		if c == contact {
			return true
		}
	}
	for _, cg := range cs.contactGroups {
		if groupMembers[cg][contact] {
			return true
		}
	}
	return false
}

// VisibleObjectsForContact resolves the hosts and services visible to contact
// via direct assignment or contact_groups membership.
func (ls *LivestatusStore) VisibleObjectsForContact(ctx context.Context, contact string) (hosts map[string]bool, services map[domain.ServiceKey]bool, restricted bool, err error) {
	contact = strings.TrimSpace(contact)
	if contact == "" {
		return nil, nil, false, nil
	}
	idx, err := ls.loadIndex(ctx)
	if err != nil {
		return nil, nil, true, err
	}
	if idx == nil {
		return map[string]bool{}, map[domain.ServiceKey]bool{}, true, nil
	}
	hosts = make(map[string]bool)
	services = make(map[domain.ServiceKey]bool)
	for hostName, cs := range idx.hostContacts {
		if contactMatchesSet(contact, cs, idx.groupMembers) {
			hosts[hostName] = true
		}
	}
	for key, cs := range idx.svcContacts {
		if hosts[key.HostName] || contactMatchesSet(contact, cs, idx.groupMembers) {
			services[key] = true
		}
	}
	return hosts, services, true, nil
}

// ProgramStatus returns dynamic cluster/store counters and program flags for the `status` table.
func (ls *LivestatusStore) ProgramStatus(ctx context.Context) (map[string]any, error) {
	out := map[string]any{
		"program_start":                 ls.broker.startedAt.UTC().Unix(),
		"program_version":               ls.broker.opts.Version,
		"enable_notifications":          1,
		"execute_service_checks":        1,
		"execute_host_checks":           1,
		"accept_passive_service_checks": 1,
		"accept_passive_host_checks":    1,
		"enable_event_handlers":         1,
		"enable_flap_detection":         1,
		"process_performance_data":      1,
		"interval_length":               60,
		"last_command_check":            ls.broker.clk.Now().UTC().Unix(),
	}
	if ls.Store != nil {
		if ov, err := ls.Store.GetOverview(ctx); err == nil {
			out["num_hosts"] = ov.TotalHosts
			out["num_services"] = ov.TotalServices
		} else if !errors.Is(err, context.Canceled) {
			return out, err
		}
	}
	return out, nil
}

// ListExtraLogs supplies recent notifications, downtimes, and comments formatted
// as Nagios/Livestatus `log` rows.
func (ls *LivestatusStore) ListExtraLogs(ctx context.Context, limit int) ([]map[string]any, error) {
	if ls.Store == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 1000
	}
	var rows []map[string]any
	if notifs, err := ls.Store.ListNotifications(ctx, store.HistoryFilter{Limit: limit}); err == nil {
		for _, n := range notifs {
			t := n.OccurredAt.UTC().Unix()
			if n.ObjectType == domain.ObjectService || n.ServiceDesc != "" {
				rows = append(rows, map[string]any{
					"time":                t,
					"type":                "SERVICE NOTIFICATION",
					"class":               3,
					"host_name":           n.HostName,
					"service_description": n.ServiceDesc,
					"state":               n.State,
					"state_type":          "HARD",
					"contact_name":        n.ContactName,
					"command_name":        n.CommandName,
					"plugin_output":       n.Output,
					"message":             fmt.Sprintf("[%d] SERVICE NOTIFICATION: %s;%s;%s;%s;%s;%s", t, n.ContactName, n.HostName, n.ServiceDesc, n.NotificationType, n.CommandName, n.Output),
				})
			} else {
				rows = append(rows, map[string]any{
					"time":          t,
					"type":          "HOST NOTIFICATION",
					"class":         3,
					"host_name":     n.HostName,
					"state":         n.State,
					"state_type":    "HARD",
					"contact_name":  n.ContactName,
					"command_name":  n.CommandName,
					"plugin_output": n.Output,
					"message":       fmt.Sprintf("[%d] HOST NOTIFICATION: %s;%s;%s;%s;%s", t, n.ContactName, n.HostName, n.NotificationType, n.CommandName, n.Output),
				})
			}
		}
	}
	if dts, err := ls.Store.ListDowntimes(ctx, "", "", false); err == nil {
		for _, dt := range dts {
			t := dt.CreatedAt.UTC().Unix()
			action := "STARTED"
			if dt.Cancelled {
				action = "CANCELLED"
			} else if !dt.Active {
				action = "STOPPED"
			}
			if dt.ObjectType == domain.ObjectService || dt.ServiceDesc != "" {
				rows = append(rows, map[string]any{
					"time":                t,
					"type":                "SERVICE DOWNTIME ALERT",
					"class":               1,
					"host_name":           dt.HostName,
					"service_description": dt.ServiceDesc,
					"plugin_output":       dt.Comment,
					"message":             fmt.Sprintf("[%d] SERVICE DOWNTIME ALERT: %s;%s;%s;%s", t, dt.HostName, dt.ServiceDesc, action, dt.Comment),
				})
			} else {
				rows = append(rows, map[string]any{
					"time":          t,
					"type":          "HOST DOWNTIME ALERT",
					"class":         1,
					"host_name":     dt.HostName,
					"plugin_output": dt.Comment,
					"message":       fmt.Sprintf("[%d] HOST DOWNTIME ALERT: %s;%s;%s", t, dt.HostName, action, dt.Comment),
				})
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ti, _ := rows[i]["time"].(int64)
		tj, _ := rows[j]["time"].(int64)
		return ti > tj
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}
