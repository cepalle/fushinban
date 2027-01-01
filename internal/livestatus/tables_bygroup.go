// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"

	"github.com/cepalle/fushinban/internal/store"
)

func queryHostsByGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "state", "output", "hostgroup_name", "hostgroup_alias"}
	hosts, err := st.ListHosts(ctx, store.HostFilter{
		AllowedHosts: col.scope.Hosts(), Limit: col.maxRows + 1, OmitLongOutput: !queryNeedsLongOutput(q),
	})
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for _, h := range hosts {
		for _, g := range h.HostGroups {
			rec := hostRecord(h, includeCustomVars)
			rec["hostgroup_name"] = g
			rec["hostgroup_alias"] = g
			contacts.addHost(rec, h.Name)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, sErr := col.append(rec)
			if sErr != nil {
				return nil, sErr
			}
			if stop {
				return defaultCols, nil
			}
		}
	}
	return defaultCols, nil
}

func queryServicesByGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"host_name", "description", "state", "output", "servicegroup_name", "servicegroup_alias"}
	svcs, err := st.ListServices(ctx, store.ServiceFilter{
		AllowedHosts: col.scope.Hosts(), AllowedServices: col.scope.Services(),
		Limit: col.maxRows + 1, OmitLongOutput: !queryNeedsLongOutput(q),
	})
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for _, s := range svcs {
		for _, g := range s.ServiceGroups {
			rec := serviceRecord(s, includeCustomVars)
			rec["servicegroup_name"] = g
			rec["servicegroup_alias"] = g
			contacts.addService(rec, s.HostName, s.Description)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, sErr := col.append(rec)
			if sErr != nil {
				return nil, sErr
			}
			if stop {
				return defaultCols, nil
			}
		}
	}
	return defaultCols, nil
}

func queryServicesByHostGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"host_name", "description", "state", "output", "hostgroup_name", "hostgroup_alias"}
	hosts, err := st.ListHosts(ctx, store.HostFilter{
		AllowedHosts: col.scope.Hosts(), Limit: col.maxRows + 1, OmitLongOutput: true,
	})
	if err != nil {
		return nil, err
	}
	groupsByHost := make(map[string][]string, len(hosts))
	for _, h := range hosts {
		groupsByHost[h.Name] = h.HostGroups
	}
	svcs, err := st.ListServices(ctx, store.ServiceFilter{
		AllowedHosts: col.scope.Hosts(), AllowedServices: col.scope.Services(),
		Limit: col.maxRows + 1, OmitLongOutput: !queryNeedsLongOutput(q),
	})
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for _, s := range svcs {
		for _, g := range groupsByHost[s.HostName] {
			rec := serviceRecord(s, includeCustomVars)
			rec["hostgroup_name"] = g
			rec["hostgroup_alias"] = g
			contacts.addService(rec, s.HostName, s.Description)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, sErr := col.append(rec)
			if sErr != nil {
				return nil, sErr
			}
			if stop {
				return defaultCols, nil
			}
		}
	}
	return defaultCols, nil
}
