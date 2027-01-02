// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/url"
	"testing"

	"github.com/cepalle/fushinban/internal/catalog"
)

func TestParseHostListFilter_Facets(t *testing.T) {
	q := url.Values{
		"state":                  {"DOWN"},
		"realm":                  {"eu-west"},
		"hostgroup":              {"prod"},
		"flapping":               {"TRUE"},
		"in_downtime":            {"false"},
		"acknowledged":           {"1"},
		"state_type":             {"SoFt"},
		"checks_disabled":        {"0"},
		"notifications_disabled": {"true"},
	}
	f, err := parseHostListFilter(q, catalog.Everything(), true)
	if err != nil {
		t.Fatalf("parseHostListFilter: %v", err)
	}
	if f.State != "DOWN" || f.Realm != "eu-west" || f.HostGroup != "prod" {
		t.Fatalf("base fields mismatch: %+v", f)
	}
	if f.Flapping == nil || !*f.Flapping ||
		f.InDowntime == nil || *f.InDowntime ||
		f.Acknowledged == nil || !*f.Acknowledged ||
		f.StateType != "soft" ||
		f.ChecksDisabled == nil || *f.ChecksDisabled ||
		f.NotificationsDisabled == nil || !*f.NotificationsDisabled {
		t.Fatalf("parsed facets mismatch: %+v", f)
	}
}

func TestParseServiceListFilter_HostGroupAndValidation(t *testing.T) {
	q := url.Values{
		"hostgroup":    {"web-tier"},
		"servicegroup": {"http-svcs"},
		"state_type":   {"HARD"},
	}
	f, err := parseServiceListFilter(q, catalog.Everything(), true)
	if err != nil {
		t.Fatalf("parseServiceListFilter: %v", err)
	}
	if f.HostGroup != "web-tier" || f.ServiceGroup != "http-svcs" || f.StateType != "hard" {
		t.Fatalf("service filter mismatch: %+v", f)
	}

	invalidCases := []struct {
		name  string
		query url.Values
	}{
		{"bad_flapping", url.Values{"flapping": {"yes"}}},
		{"bad_in_downtime", url.Values{"in_downtime": {"2"}}},
		{"bad_acknowledged", url.Values{"acknowledged": {"nope"}}},
		{"bad_checks_disabled", url.Values{"checks_disabled": {"on"}}},
		{"bad_notifications_disabled", url.Values{"notifications_disabled": {"off"}}},
		{"bad_state_type", url.Values{"state_type": {"medium"}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseHostListFilter(tc.query, catalog.Everything(), true); err == nil {
				t.Fatalf("expected parseHostListFilter error for %v", tc.query)
			}
			if _, err := parseServiceListFilter(tc.query, catalog.Everything(), true); err == nil {
				t.Fatalf("expected parseServiceListFilter error for %v", tc.query)
			}
		})
	}
}
