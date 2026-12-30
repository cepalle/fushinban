// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

// configuredStore is a store that knows a configuration.
type configuredStore struct {
	*memory.Store
	catalog *catalog.Catalog
}

func (s configuredStore) Catalog(context.Context) (*catalog.Catalog, error) { return s.catalog, nil }

// newConfiguredStore holds web-01 (UP, with the service HTTP), web-02 (DOWN) and db-01 (UP).
// alice, of the group ops, looks after web-01.
func newConfiguredStore(t *testing.T) configuredStore {
	t.Helper()
	off := false
	raw, err := json.Marshal(map[string]any{
		"settings":        domain.GlobalSettings{EnableNotifications: &off},
		"interval_length": 30,
		"contacts":        []domain.Contact{{Name: "alice", Alias: "Alice", Email: "alice@example.com"}, {Name: "bob"}},
		"contact_groups":  []domain.ContactGroup{{Name: "ops", Members: []string{"alice"}}, {Name: "dba"}},
		"commands":        []domain.Command{{Name: "check_http", CommandLine: "check_http --password hunter2"}},
		"time_periods":    []domain.TimePeriod{{Name: "24x7", Alias: "Always"}},
		"hosts": []domain.Host{
			{Name: "web-01", ContactGroups: []string{"ops"}}, {Name: "web-02", Contacts: []string{"bob"}}, {Name: "db-01"},
		},
		"services": []domain.Service{{HostName: "web-01", Description: "HTTP", Contacts: []string{"bob"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	st, now := memory.New(), time.Now().UTC()
	for _, h := range []domain.HostStatus{
		{Name: "web-01", State: domain.HostUp, HostGroups: []string{"web"}, LatencyMs: 10, PerfdataRaw: "rta=1.2ms", Output: "OK - alive'n'well\nline2"},
		{Name: "web-02", State: domain.HostDown, HostGroups: []string{"web"}, LatencyMs: 30},
		{Name: "db-01", State: domain.HostUp, HostGroups: []string{"db"}, LatencyMs: 5},
	} {
		h.UpdatedAt = now
		must(t, st.UpsertHostStatus(t.Context(), h))
	}
	must(t, st.UpsertServiceStatus(t.Context(), domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", State: domain.ServiceOK, ServiceGroups: []string{"http"},
		Perfdata: []domain.PerfMetric{{Label: "time", Value: 12.5, UOM: "ms"}}, UpdatedAt: now,
	}))
	return configuredStore{Store: st, catalog: cat}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func query(t *testing.T, st QueryStore, raw string) [][]any {
	t.Helper()
	return queryAs(t, st, ExecuteOptions{Role: "admin"}, raw)
}

func queryAs(t *testing.T, st QueryStore, opts ExecuteOptions, raw string) [][]any {
	t.Helper()
	res, err := ExecuteWithOptions(t.Context(), st, raw, opts)
	if err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	return res.Rows
}
