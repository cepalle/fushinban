// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func queryHostsByGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "state", "output", "hostgroup_name", "hostgroup_alias"}
	needsFull := queryNeedsFullRow(q)
	var (
		hosts        []domain.HostStatus
		fromSnapshot bool
		err          error
	)
	if !needsFull && col.hasSnapshot {
		hosts, _, err = col.snapshot()
		fromSnapshot = true
	} else {
		hosts, err = st.ListHosts(ctx, store.HostFilter{
			AllowedHosts:   col.scope.Hosts(),
			Limit:          col.maxRows + 1,
			OmitLongOutput: !queryNeedsLongOutput(q),
			StatesOnly:     !needsFull,
		})
	}
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	unrestricted := col.scope.Unrestricted()
	for i := range hosts {
		h := &hosts[i]
		if fromSnapshot && !unrestricted && !col.scope.AllowsHost(h.Name) {
			continue
		}
		for _, g := range h.HostGroups {
			rec := hostRecord(*h, includeCustomVars)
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
	needsFull := queryNeedsFullRow(q)
	var (
		svcs         []domain.ServiceStatus
		fromSnapshot bool
		err          error
	)
	if !needsFull && col.hasSnapshot {
		_, svcs, err = col.snapshot()
		fromSnapshot = true
	} else {
		svcs, err = st.ListServices(ctx, store.ServiceFilter{
			AllowedHosts:    col.scope.Hosts(),
			AllowedServices: col.scope.Services(),
			Limit:           col.maxRows + 1,
			OmitLongOutput:  !queryNeedsLongOutput(q),
			StatesOnly:      !needsFull,
		})
	}
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	unrestricted := col.scope.Unrestricted()
	for i := range svcs {
		s := &svcs[i]
		if fromSnapshot && !unrestricted && !col.scope.AllowsService(s.HostName, s.Description) {
			continue
		}
		for _, g := range s.ServiceGroups {
			rec := serviceRecord(*s, includeCustomVars)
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
	needsFull := queryNeedsFullRow(q)
	unrestricted := col.scope.Unrestricted()
	var (
		hosts            []domain.HostStatus
		svcs             []domain.ServiceStatus
		hostsFromSnap    bool
		servicesFromSnap bool
		err              error
	)
	if col.hasSnapshot {
		snapHosts, snapSvcs, snapErr := col.snapshot()
		if snapErr != nil {
			return nil, snapErr
		}
		hosts = snapHosts
		hostsFromSnap = true
		if !needsFull {
			svcs = snapSvcs
			servicesFromSnap = true
		}
	}
	if !hostsFromSnap {
		hosts, err = st.ListHosts(ctx, store.HostFilter{
			AllowedHosts:   col.scope.Hosts(),
			Limit:          col.maxRows + 1,
			OmitLongOutput: true,
			StatesOnly:     true,
		})
		if err != nil {
			return nil, err
		}
	}
	groupsByHost := make(map[string][]string, len(hosts))
	for i := range hosts {
		h := &hosts[i]
		if hostsFromSnap && !unrestricted && !col.scope.AllowsHost(h.Name) {
			continue
		}
		groupsByHost[h.Name] = h.HostGroups
	}
	if !servicesFromSnap {
		svcs, err = st.ListServices(ctx, store.ServiceFilter{
			AllowedHosts:    col.scope.Hosts(),
			AllowedServices: col.scope.Services(),
			Limit:           col.maxRows + 1,
			OmitLongOutput:  !queryNeedsLongOutput(q),
			StatesOnly:      !needsFull,
		})
		if err != nil {
			return nil, err
		}
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for i := range svcs {
		s := &svcs[i]
		if servicesFromSnap && !unrestricted && !col.scope.AllowsService(s.HostName, s.Description) {
			continue
		}
		for _, g := range groupsByHost[s.HostName] {
			rec := serviceRecord(*s, includeCustomVars)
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
