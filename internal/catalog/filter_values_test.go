// SPDX-License-Identifier: AGPL-3.0-or-later

package catalog

import (
	"reflect"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestFilterValues(t *testing.T) {
	c := parse(t, map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}, {Name: "bob"}, {Name: "nobody"}},
		"hosts": []domain.Host{
			{Name: "web-1", Realm: "Europe", Contacts: []string{"alice"}},
			{Name: "web-2", Realm: "Europe"},
			{Name: "db-1", Realm: "US"},
			{Name: "lone"},
		},
		"services": []domain.Service{{HostName: "db-1", Description: "SQL", Contacts: []string{"bob"}}},
		"host_groups": []domain.HostGroup{
			{Name: "web", Members: []string{"web-1", "web-2"}},
			{Name: "db", Members: []string{"db-1"}},
			{Name: "empty"},
		},
		"service_groups": []domain.ServiceGroup{
			{Name: "sql", Members: []domain.ServiceKey{{HostName: "db-1", Description: "SQL"}}},
		},
	})
	for name, tc := range map[string]struct {
		scope *Scope
		want  FilterValues
	}{
		"everything": {Everything(), FilterValues{[]string{"Europe", "US"}, []string{"db", "empty", "web"}, []string{"sql"}}},
		"a host":     {c.ScopeFor("alice"), FilterValues{[]string{"Europe"}, []string{"web"}, []string{}}},
		"a service":  {c.ScopeFor("bob"), FilterValues{[]string{"US"}, []string{}, []string{"sql"}}},
		"nothing":    {c.ScopeFor("nobody"), FilterValues{[]string{}, []string{}, []string{}}},
		"no scope":   {nil, FilterValues{[]string{}, []string{}, []string{}}},
	} {
		// Call twice to exercise both cold computation and cached lookup.
		for range 2 {
			if got := c.FilterValues(tc.scope); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: %+v, want %+v", name, got, tc.want)
			}
		}
	}
	var none *Catalog
	if got := none.FilterValues(Everything()); got.Realms == nil || got.HostGroups == nil || got.ServiceGroups == nil {
		t.Errorf("nil catalog: %+v", got)
	}
}
