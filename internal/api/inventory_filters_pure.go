// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/store"
)

func parseOptionalBoolFacet(q url.Values, key string) (*bool, error) {
	raw := strings.TrimSpace(q.Get(key))
	if raw == "" {
		return nil, nil
	}
	switch strings.ToLower(raw) {
	case "true", "1":
		v := true
		return &v, nil
	case "false", "0":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("invalid %s parameter: expected true or false", key)
	}
}

func parseOptionalStateTypeFacet(q url.Values) (string, error) {
	raw := strings.TrimSpace(q.Get("state_type"))
	if raw == "" {
		return "", nil
	}
	if _, ok := store.ParseStateTypeFilter(raw); !ok {
		return "", errors.New("invalid state_type parameter: expected soft or hard")
	}
	return strings.ToLower(raw), nil
}

type parsedInventoryFacets struct {
	Flapping              *bool
	InDowntime            *bool
	Acknowledged          *bool
	StateType             string
	ChecksDisabled        *bool
	NotificationsDisabled *bool
}

func parseInventoryFacets(q url.Values) (parsedInventoryFacets, error) {
	var out parsedInventoryFacets
	var err error
	if out.Flapping, err = parseOptionalBoolFacet(q, "flapping"); err != nil {
		return out, err
	}
	if out.InDowntime, err = parseOptionalBoolFacet(q, "in_downtime"); err != nil {
		return out, err
	}
	if out.Acknowledged, err = parseOptionalBoolFacet(q, "acknowledged"); err != nil {
		return out, err
	}
	if out.StateType, err = parseOptionalStateTypeFacet(q); err != nil {
		return out, err
	}
	if out.ChecksDisabled, err = parseOptionalBoolFacet(q, "checks_disabled"); err != nil {
		return out, err
	}
	if out.NotificationsDisabled, err = parseOptionalBoolFacet(q, "notifications_disabled"); err != nil {
		return out, err
	}
	return out, nil
}

func parseHostListFilter(q url.Values, scope *catalog.Scope, omitLongOutput bool) (store.HostFilter, error) {
	facets, err := parseInventoryFacets(q)
	if err != nil {
		return store.HostFilter{}, err
	}
	return store.HostFilter{
		State:                 q.Get("state"),
		Realm:                 q.Get("realm"),
		HostGroup:             q.Get("hostgroup"),
		Problem:               q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:             q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Flapping:              facets.Flapping,
		InDowntime:            facets.InDowntime,
		Acknowledged:          facets.Acknowledged,
		StateType:             facets.StateType,
		ChecksDisabled:        facets.ChecksDisabled,
		NotificationsDisabled: facets.NotificationsDisabled,
		Query:                 q.Get("q"),
		Sort:                  q.Get("sort"),
		AllowedHosts:          scope.Hosts(),
		OmitLongOutput:        omitLongOutput,
	}, nil
}

func parseServiceListFilter(q url.Values, scope *catalog.Scope, omitLongOutput bool) (store.ServiceFilter, error) {
	facets, err := parseInventoryFacets(q)
	if err != nil {
		return store.ServiceFilter{}, err
	}
	return store.ServiceFilter{
		State:                 q.Get("state"),
		HostName:              q.Get("host"),
		Realm:                 q.Get("realm"),
		HostGroup:             q.Get("hostgroup"),
		ServiceGroup:          q.Get("servicegroup"),
		BPOnly:                q.Get("bp_only") == "true" || q.Get("bp_only") == "1",
		Problem:               q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:             q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Flapping:              facets.Flapping,
		InDowntime:            facets.InDowntime,
		Acknowledged:          facets.Acknowledged,
		StateType:             facets.StateType,
		ChecksDisabled:        facets.ChecksDisabled,
		NotificationsDisabled: facets.NotificationsDisabled,
		Query:                 q.Get("q"),
		Sort:                  q.Get("sort"),
		AllowedHosts:          scope.Hosts(),
		AllowedServices:       scope.Services(),
		OmitLongOutput:        omitLongOutput,
	}, nil
}
