// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func TestBuildLastStateChangesQuery_PushesPredicatesIntoBothArms(t *testing.T) {
	before := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	from := before.Add(-24 * time.Hour)

	t.Run("single host pushes name and host_name before lateral", func(t *testing.T) {
		sql, args, empty := buildLastStateChangesQuery(store.HistoryFilter{
			HostName:  "web-01",
			StateType: "hard",
		}, before)
		if empty {
			t.Fatal("expected non-empty query")
		}
		preLateral, lateral, ok := strings.Cut(sql, "CROSS JOIN LATERAL")
		if !ok {
			t.Fatalf("missing CROSS JOIN LATERAL in %s", sql)
		}
		if !strings.Contains(preLateral, "FROM host_states WHERE name = $1") {
			t.Errorf("expected host_states predicate pushed before lateral, got:\n%s", preLateral)
		}
		if !strings.Contains(preLateral, "FROM service_states WHERE host_name = $2") {
			t.Errorf("expected service_states predicate pushed before lateral, got:\n%s", preLateral)
		}
		if !strings.Contains(lateral, "occurred_at < $3") || !strings.Contains(lateral, "state_type = $4") {
			t.Errorf("expected lateral time & state_type filters, got:\n%s", lateral)
		}
		if len(args) != 4 {
			t.Fatalf("expected 4 args, got %d: %#v", len(args), args)
		}
	})

	t.Run("single service omits host_states arm completely", func(t *testing.T) {
		sql, args, empty := buildLastStateChangesQuery(store.HistoryFilter{
			HostName:    "web-01",
			ServiceDesc: "HTTP",
		}, before)
		if empty {
			t.Fatal("expected non-empty query")
		}
		if strings.Contains(sql, "host_states") {
			t.Errorf("service-specific query must omit host_states arm, got:\n%s", sql)
		}
		if !strings.Contains(sql, "FROM service_states WHERE host_name = $1 AND description = $2") {
			t.Errorf("expected host_name and description pushed into service_states, got:\n%s", sql)
		}
		if len(args) != 3 {
			t.Fatalf("expected 3 args, got %d", len(args))
		}
	})

	t.Run("hosts_only omits service_states arm completely", func(t *testing.T) {
		sql, _, empty := buildLastStateChangesQuery(store.HistoryFilter{
			HostsOnly:    true,
			AllowedHosts: []string{"h1", "h2"},
		}, before)
		if empty {
			t.Fatal("expected non-empty query")
		}
		if strings.Contains(sql, "service_states") {
			t.Errorf("HostsOnly query must omit service_states arm, got:\n%s", sql)
		}
		if !strings.Contains(sql, "FROM host_states WHERE name = ANY($1::text[])") {
			t.Errorf("expected AllowedHosts pushed into host_states, got:\n%s", sql)
		}
	})

	t.Run("service-only scope omits host_states and pushes unnest into service_states", func(t *testing.T) {
		sql, _, empty := buildLastStateChangesQuery(store.HistoryFilter{
			AllowedHosts: []string{},
			AllowedServices: []domain.ServiceKey{
				{HostName: "db-01", Description: "PG"},
				{HostName: "web-01", Description: "HTTP"},
			},
		}, before)
		if empty {
			t.Fatal("expected non-empty query")
		}
		preLateral, _, _ := strings.Cut(sql, "CROSS JOIN LATERAL")
		if strings.Contains(preLateral, "host_states") {
			t.Errorf("service-only scope must omit host_states, got:\n%s", preLateral)
		}
		if !strings.Contains(preLateral, "FROM service_states WHERE ((host_name, description) IN (SELECT * FROM unnest(") {
			t.Errorf("expected unnest visibility predicate in service_states, got:\n%s", preLateral)
		}
	})

	t.Run("host plus service scope pushes predicates into both arms", func(t *testing.T) {
		sql, _, empty := buildLastStateChangesQuery(store.HistoryFilter{
			AllowedHosts: []string{"h1"},
			AllowedServices: []domain.ServiceKey{
				{HostName: "h2", Description: "HTTP"},
			},
			From: &from,
		}, before)
		if empty {
			t.Fatal("expected non-empty query")
		}
		preLateral, lateral, _ := strings.Cut(sql, "CROSS JOIN LATERAL")
		if !strings.Contains(preLateral, "FROM host_states WHERE name = ANY(") {
			t.Errorf("expected host_states ANY filter, got:\n%s", preLateral)
		}
		if !strings.Contains(preLateral, "FROM service_states WHERE (host_name = ANY(") {
			t.Errorf("expected service_states visibility filter, got:\n%s", preLateral)
		}
		if !strings.Contains(lateral, "occurred_at >=") {
			t.Errorf("expected From predicate in lateral, got:\n%s", lateral)
		}
	})

	t.Run("empty restricted scope short-circuits", func(t *testing.T) {
		_, _, empty := buildLastStateChangesQuery(store.HistoryFilter{
			AllowedHosts:    []string{},
			AllowedServices: []domain.ServiceKey{},
		}, before)
		if !empty {
			t.Fatal("expected empty=true for empty restricted scope")
		}
	})

	t.Run("invalid state type short-circuits", func(t *testing.T) {
		_, _, empty := buildLastStateChangesQuery(store.HistoryFilter{
			StateType: "bogus",
		}, before)
		if !empty {
			t.Fatal("expected empty=true for unknown state_type")
		}
	})

	t.Run("from at or after before short-circuits", func(t *testing.T) {
		atBefore := before
		_, _, empty := buildLastStateChangesQuery(store.HistoryFilter{
			From: &atBefore,
		}, before)
		if !empty {
			t.Fatal("expected empty=true when From >= before")
		}
	})
}
